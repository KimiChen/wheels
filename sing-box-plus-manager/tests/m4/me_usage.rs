//! 个人用量读取结算事务维护的永久累计，保留历史窗口与无损字节口径。

use axum::http::StatusCode;
use proxy_manager::api::session::Role;
use proxy_manager::store::{U128Text, U64Text};
use serde_json::Value;

use super::harness::Api;

/// 直接准备累计行，刻意不写账本：接口的查询成本与历史明细行数无关。
/// 结算到永久累计的链路另由真实结算夹具及 M1 的不变量用例验证。
async fn lifetime(
    api: &Api,
    user: Option<i64>,
    node: &str,
    protocol: &str,
    totals: [u128; 4],
) -> i64 {
    let at = "2026-01-01T00:00:00Z";
    let mut txn = api.store.begin_immediate().await.unwrap();
    sqlx::query(
        "INSERT INTO nodes(node_id, provider, address, first_snapshot, agent_spki_sha256, \
         quota_enabled, status, created_at, updated_at) \
         VALUES (?, 'plus_v3', 'node.example.com:8443', 'baseline', ?, 0, 'disabled', ?, ?) \
         ON CONFLICT(node_id) DO NOTHING",
    )
    .bind(node)
    .bind("0".repeat(64))
    .bind(at)
    .bind(at)
    .execute(txn.conn())
    .await
    .unwrap();
    let next: i64 =
        sqlx::query_scalar("SELECT coalesce(max(runtime_pk), 0) + 1 FROM node_runtimes")
            .fetch_one(txn.conn())
            .await
            .unwrap();
    let runtime: i64 = sqlx::query_scalar(
        "INSERT INTO node_runtimes(node_id, runtime_id, started_at_unix_ms, first_snapshot, \
         approval_status, window_state, first_seen_at, last_seen_at) \
         VALUES (?, ?, ?, 'baseline', 'rejected', 'closed', ?, ?) RETURNING runtime_pk",
    )
    .bind(node)
    .bind(format!("{next:032x}"))
    .bind(U64Text::new(next as u64).encode())
    .bind(at)
    .bind(at)
    .fetch_one(txn.conn())
    .await
    .unwrap();
    let service: i64 = sqlx::query_scalar(
        "INSERT INTO runtime_services(runtime_pk, inbound_tag, generation, inbound_type, \
         active, first_seen_at) VALUES (?, 'entry', ?, ?, 0, ?) RETURNING runtime_service_id",
    )
    .bind(runtime)
    .bind(U64Text::new(1).encode())
    .bind(protocol)
    .bind(at)
    .fetch_one(txn.conn())
    .await
    .unwrap();
    let identity: i64 = sqlx::query_scalar(
        "INSERT INTO runtime_identities(runtime_pk, runtime_service_id, identity_name, \
         generation, active, first_seen_at, last_seen_at) \
         VALUES (?, ?, 'slot-01', ?, 0, ?, ?) RETURNING runtime_identity_id",
    )
    .bind(runtime)
    .bind(service)
    .bind(U64Text::new(1).encode())
    .bind(at)
    .bind(at)
    .fetch_one(txn.conn())
    .await
    .unwrap();
    sqlx::query(
        "INSERT INTO usage_lifetime_totals(runtime_identity_id, user_id, tcp_uplink_bytes, \
         tcp_downlink_bytes, udp_uplink_bytes, udp_downlink_bytes, updated_at) \
         VALUES (?, ?, ?, ?, ?, ?, ?)",
    )
    .bind(identity)
    .bind(user)
    .bind(U128Text::new(totals[0]).encode())
    .bind(U128Text::new(totals[1]).encode())
    .bind(U128Text::new(totals[2]).encode())
    .bind(U128Text::new(totals[3]).encode())
    .bind(at)
    .execute(txn.conn())
    .await
    .unwrap();
    txn.commit().await.unwrap();
    identity
}

fn source<'a>(sources: &'a Value, transport: &str) -> &'a Value {
    sources.as_array().unwrap().iter().find(|row| row["transport"] == transport).unwrap()
}

#[tokio::test]
async fn lifetime_usage_keeps_all_runtimes_protocols_and_user_isolation() {
    let api = Api::with_subscription(&[], &["slot-01"]).await;
    let alice = api.user("alice", Role::User, "local").await;
    let bob = api.user("bob", Role::User, "local").await;
    let large = u64::MAX as u128 + 17;

    // 两个同协议历史 runtime 必须相加，不能只保留最新或仍 active 的窗口。
    let first =
        lifetime(&api, Some(alice.user_id), "node-a", "shadowsocks", [large, 1, 2, 3]).await;
    lifetime(&api, Some(alice.user_id), "node-a", "shadowsocks", [8, 9, 10, 11]).await;
    lifetime(&api, Some(alice.user_id), "node-a", "vless", [4, 5, 6, 7]).await;
    lifetime(&api, Some(alice.user_id), "node-b", "hysteria2", [13, 0, 0, 0]).await;
    lifetime(&api, Some(bob.user_id), "node-c", "vless", [99, 0, 0, 0]).await;
    lifetime(&api, None, "node-d", "vless", [777, 0, 0, 0]).await;

    let (status, body, _) = api.get("/api/v1/me/usage", Some(&alice)).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let nodes = body["nodes"].as_array().unwrap();
    assert_eq!(nodes.len(), 2, "不能包含其他用户或无归属累计：{body}");
    assert_eq!(nodes[0]["node_id"], "node-a");
    assert_eq!(nodes[1]["node_id"], "node-b");
    assert_eq!(nodes[0]["total_bytes"], (large + 66).to_string());
    assert_eq!(nodes[1]["total_bytes"], "13");
    assert_eq!(source(&body["sources"], "ss")["total_bytes"], (large + 44).to_string());
    assert_eq!(source(&body["sources"], "vless")["total_bytes"], "22");
    assert_eq!(source(&body["sources"], "hysteria2")["total_bytes"], "13");
    assert_eq!(source(&nodes[0]["sources"], "ss")["label"], "内网");
    assert_eq!(source(&nodes[0]["sources"], "vless")["label"], "公网");

    // 新的已提交累计下一次请求就可见，不引入有过期窗口的接口缓存。
    let mut txn = api.store.begin_immediate().await.unwrap();
    sqlx::query(
        "UPDATE usage_lifetime_totals SET tcp_uplink_bytes = ? WHERE runtime_identity_id = ?",
    )
    .bind(U128Text::new(large + 100).encode())
    .bind(first)
    .execute(txn.conn())
    .await
    .unwrap();
    txn.commit().await.unwrap();
    let (status, updated, _) = api.get("/api/v1/me/usage", Some(&alice)).await;
    assert_eq!(status, StatusCode::OK, "{updated}");
    assert_eq!(updated["nodes"][0]["total_bytes"], (large + 166).to_string());
    let (_, other, _) = api.get("/api/v1/me/usage", Some(&bob)).await;
    assert_eq!(other["nodes"].as_array().unwrap().len(), 1);
    assert_eq!(other["nodes"][0]["node_id"], "node-c");
    assert_eq!(other["nodes"][0]["total_bytes"], "99");
}

#[tokio::test]
async fn lifetime_usage_without_rows_returns_empty_nodes_and_zero_sources() {
    let api = Api::with_subscription(&[], &["slot-01"]).await;
    let user = api.plain_user().await;
    let (status, body, _) = api.get("/api/v1/me/usage", Some(&user)).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert_eq!(body["nodes"], serde_json::json!([]));
    assert_eq!(body["sources"].as_array().unwrap().len(), 2);
    assert!(body["sources"].as_array().unwrap().iter().all(|row| row["total_bytes"] == "0"));
}

#[tokio::test]
async fn lifetime_usage_u128_overflow_fails_without_partial_totals() {
    // 分别覆盖单行四向、同协议跨 runtime、单节点跨协议、跨节点同协议的累加。
    for case in 0..4 {
        let api = Api::new().await;
        let user = api.plain_user().await;
        let directions = if case == 0 { [u128::MAX, 1, 0, 0] } else { [u128::MAX, 0, 0, 0] };
        lifetime(&api, Some(user.user_id), "node-a", "vless", directions).await;
        if case > 0 {
            let node = if case == 3 { "node-b" } else { "node-a" };
            let protocol = if case == 2 { "shadowsocks" } else { "vless" };
            lifetime(&api, Some(user.user_id), node, protocol, [1, 0, 0, 0]).await;
        }
        let (status, body, _) = api.get("/api/v1/me/usage", Some(&user)).await;
        assert_eq!(status, StatusCode::INTERNAL_SERVER_ERROR, "case={case}: {body}");
        assert_eq!(body["error"]["code"], "internal");
        assert!(body.get("nodes").is_none(), "不返回已经溢出的部分结果");
    }
}
