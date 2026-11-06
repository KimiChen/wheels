//! 趋势查询的验收用例（README §6、§4.11）。
//!
//! 账本行由**真实结算**产生，不在用例里直接 INSERT——
//! 否则用例和被测代码会共用同一个键格式化函数，
//! 「结算写的键」与「查询找的键」不一致这件事就永远测不出来。

// `seed_ledger` 住在这里而不是 harness 里：它依赖 `crate::ledger_harness` 与
// `crate::fixtures`，而那两个模块只在 M4 的入口里声明。留在 harness 里，
// M5 就复用不了同一个 harness——共用的东西不该带着只有一个用户的依赖。

use axum::http::StatusCode;
use proxy_manager::api::session::Role;

use crate::harness::Api;

/// 桶键必须与结算侧逐字一致，而且**真的能匹配上**。
///
/// 写第一版时我把 join 写成了不存在的表，又把桶键另写了一份格式化。
/// 两处都编译通过——sqlx 不做编译期 SQL 检查，键的格式更没人管。
/// 表现是图上一条全零的线，看起来像「这段时间没有流量」。
#[tokio::test]
async fn buckets_line_up_with_what_settlement_wrote() {
    let api = Api::new().await;
    let admin = api.user("boss", Role::Admin, "local").await;
    // 1 小时前 4096 字节，3 小时前 1024 字节。
    api.seed_ledger("node-a", &[(3, 1024), (1, 4096)]).await;

    let (status, body, _) = api.get("/api/v1/usage/trend?range=24h", Some(&admin)).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let points = body["points"].as_array().unwrap();
    assert_eq!(points.len(), 24, "24h 应当有 24 个桶");

    let total: u128 =
        points.iter().map(|p| p["total_bytes"].as_str().unwrap().parse::<u128>().unwrap()).sum();
    assert_eq!(total, 5120, "两笔增量都要落进窗口内的桶里，一个都不能丢");

    let non_empty: Vec<&str> = points
        .iter()
        .filter(|p| p["total_bytes"].as_str().unwrap() != "0")
        .map(|p| p["bucket"].as_str().unwrap())
        .collect();
    assert_eq!(non_empty.len(), 2, "两笔增量应当落在两个不同的小时桶：{non_empty:?}");
}

/// 空桶要**显式出现**在结果里。
///
/// 只回传有数据的桶，图表会把 12 点和 15 点画成相邻两根，
/// 中间那段「没有流量」被压没了——而那正是最该看见的东西。
#[tokio::test]
async fn empty_buckets_are_present_not_skipped() {
    let api = Api::new().await;
    let admin = api.user("boss", Role::Admin, "local").await;
    api.seed_ledger("node-a", &[(5, 2048)]).await;

    let (_, body, _) = api.get("/api/v1/usage/trend?range=24h", Some(&admin)).await;
    let points = body["points"].as_array().unwrap();
    assert_eq!(points.len(), 24);
    let zeros = points.iter().filter(|p| p["total_bytes"].as_str().unwrap() == "0").count();
    assert_eq!(zeros, 23, "除了有数据的那个桶，其余 23 个都要以 0 出现");

    // 桶必须按时间**严格递增**且无重复：图表按下标取 x 轴，顺序错了就是画错。
    let keys: Vec<&str> = points.iter().map(|p| p["bucket"].as_str().unwrap()).collect();
    let mut sorted = keys.clone();
    sorted.sort_unstable();
    sorted.dedup();
    assert_eq!(keys, sorted, "桶必须严格递增且不重复");
}

/// 字节字段一律十进制字符串（C3），趋势端点也不例外。
#[tokio::test]
async fn trend_bytes_are_decimal_strings() {
    let api = Api::new().await;
    let admin = api.user("boss", Role::Admin, "local").await;
    api.seed_ledger("node-a", &[(2, 12345)]).await;

    let (_, body, _) = api.get("/api/v1/usage/trend?range=24h", Some(&admin)).await;
    for point in body["points"].as_array().unwrap() {
        for (key, value) in point.as_object().unwrap() {
            if key.ends_with("_bytes") {
                assert!(value.is_string(), "{key} 回了裸数字：前端拿到就会喂进 Number");
            }
        }
    }
    // 口径三元组随事实一起回传：图上的数字是什么口径，不靠口头解释。
    assert!(body["metric_scope"].is_string());
    assert_eq!(body["traffic_estimated"], false);
    assert_eq!(body["time_bucket_estimated"], true);
}

/// 范围上限**在 API 层强制**。前端的下拉框只有三个选项，但下拉框不是边界。
#[tokio::test]
async fn range_cap_is_enforced_server_side() {
    let api = Api::new().await;
    let admin = api.user("boss", Role::Admin, "local").await;

    let (status, body, _) = api.get("/api/v1/usage/trend?range=9000h", Some(&admin)).await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert_eq!(body["error"]["code"], "invalid_request");
    assert_eq!(body["error"]["detail"]["max_hours"], 744);

    let (status, _, _) = api.get("/api/v1/usage/trend?range=nonsense", Some(&admin)).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "认不出的 range 要拒，不能悄悄回默认值");
}

/// 节点筛选走的是真的 join。
///
/// 这条用例的价值在于：SQL 里把表名写错编译器完全不管，
/// 只有真跑一次才知道。第一版我写的 `runtime_windows` 根本不存在。
#[tokio::test]
async fn node_filter_actually_joins() {
    let api = Api::new().await;
    let admin = api.user("boss", Role::Admin, "local").await;
    api.seed_ledger("node-a", &[(1, 777)]).await;

    let (status, body, _) =
        api.get("/api/v1/usage/trend?range=24h&node_id=node-a", Some(&admin)).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let hit: u128 = body["points"]
        .as_array()
        .unwrap()
        .iter()
        .map(|p| p["total_bytes"].as_str().unwrap().parse::<u128>().unwrap())
        .sum();
    assert_eq!(hit, 777);

    let (_, body, _) =
        api.get("/api/v1/usage/trend?range=24h&node_id=node-zzz", Some(&admin)).await;
    let miss: u128 = body["points"]
        .as_array()
        .unwrap()
        .iter()
        .map(|p| p["total_bytes"].as_str().unwrap().parse::<u128>().unwrap())
        .sum();
    assert_eq!(miss, 0, "筛别的节点应当是 0，不是「筛选条件被忽略」");
}

/// 三个范围必须保留完整桶数、起点包含和终点排除，不靠缩短窗口提速。
#[tokio::test]
async fn all_ranges_preserve_the_half_open_window_and_empty_buckets() {
    let api = Api::new().await;
    let admin = api.user("boss", Role::Admin, "local").await;
    api.seed_ledger(
        "node-window",
        &[(721, 1), (720, 2), (169, 4), (168, 8), (25, 16), (24, 32), (1, 64), (0, 128)],
    )
    .await;

    for (range, count, expected) in [("24h", 24, 96_u128), ("7d", 168, 120), ("30d", 720, 126)] {
        for filter in ["", "&node_id=node-window"] {
            let path = format!("/api/v1/usage/trend?range={range}{filter}");
            let (status, body, _) = api.get(&path, Some(&admin)).await;
            assert_eq!(status, StatusCode::OK, "{body}");
            let points = body["points"].as_array().unwrap();
            assert_eq!(points.len(), count, "{path}");
            assert_eq!(points[0]["bucket"], body["start"]);
            assert!(points.iter().all(|point| {
                point["bucket"].as_str().unwrap() < body["end"].as_str().unwrap()
            }));
            let sum: u128 = points
                .iter()
                .map(|point| point["total_bytes"].as_str().unwrap().parse::<u128>().unwrap())
                .sum();
            assert_eq!(sum, expected, "{path}");
        }
    }
}

/// 拆段不能截掉 u64 高位、吞掉跨段进位，或让单节点筛选混入其他节点。
#[tokio::test]
async fn grouped_trend_keeps_all_four_u128_directions_exact() {
    let api = Api::new().await;
    let admin = api.user("boss", Role::Admin, "local").await;
    let first = [u64::MAX, u64::MAX - 1, 9_999_999, 10_000_001];
    let second = [u64::MAX, u64::MAX, 1, u64::MAX];
    api.seed_ledger_directions("node-big-a", None, &[(1, first)]).await;
    api.seed_ledger_directions("node-big-b", None, &[(1, second)]).await;

    // 可选覆盖索引只改变读取路径，不能改变四向大数结果。正常无索引路径由上面的
    // 窗口/节点测试覆盖；这里确认规划器确实不再回账本表取四个字节列。
    let mut txn = api.store.begin_immediate().await.unwrap();
    sqlx::query(proxy_manager::store::schema::TREND_COVER_INDEX_SQL)
        .execute(txn.conn())
        .await
        .unwrap();
    txn.commit().await.unwrap();
    let sums = [
        "l.tcp_uplink_bytes",
        "l.tcp_downlink_bytes",
        "l.udp_uplink_bytes",
        "l.udp_downlink_bytes",
    ]
    .into_iter()
    .map(proxy_manager::store::aggregate::sum_u64_sql)
    .collect::<Vec<_>>()
    .join(", ");
    let plan_sql = format!(
        "EXPLAIN QUERY PLAN SELECT l.hour_bucket, {sums} FROM usage_ledger l \
         WHERE l.hour_bucket >= ? AND l.hour_bucket < ? GROUP BY l.hour_bucket"
    );
    // CREATE INDEX used the writer connection. A real statement refreshes this
    // reader's schema cookie; EXPLAIN only lists VM instructions and does not.
    let mut reader = api.store.readers().acquire().await.unwrap();
    let index_count: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM sqlite_master WHERE type = 'index' \
         AND name = 'idx_usage_ledger_trend_cover' AND tbl_name = 'usage_ledger'",
    )
    .fetch_one(&mut *reader)
    .await
    .unwrap();
    assert_eq!(index_count, 1);
    let plan =
        sqlx::query(&plan_sql).bind("0000").bind("9999").fetch_all(&mut *reader).await.unwrap();
    drop(reader);
    let details: Vec<String> = plan.iter().map(|row| sqlx::Row::get(row, "detail")).collect();
    assert!(
        details
            .iter()
            .any(|detail| detail.contains("USING COVERING INDEX idx_usage_ledger_trend_cover")),
        "{details:?}"
    );

    for (filter, expected) in [
        ("", std::array::from_fn(|i| u128::from(first[i]) + u128::from(second[i]))),
        ("&node_id=node-big-a", first.map(u128::from)),
        ("&node_id=node-big-b", second.map(u128::from)),
        ("&node_id=missing", [0; 4]),
    ] {
        let path = format!("/api/v1/usage/trend?range=24h{filter}");
        let (status, body, _) = api.get(&path, Some(&admin)).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let points = body["points"].as_array().unwrap();
        for (direction, expected) in
            ["tcp_uplink_bytes", "tcp_downlink_bytes", "udp_uplink_bytes", "udp_downlink_bytes"]
                .into_iter()
                .zip(expected)
        {
            let actual: u128 = points
                .iter()
                .map(|point| point[direction].as_str().unwrap().parse::<u128>().unwrap())
                .sum();
            assert_eq!(actual, expected, "{path}: {direction}");
        }
        let total: u128 = points
            .iter()
            .map(|point| point["total_bytes"].as_str().unwrap().parse::<u128>().unwrap())
            .sum();
        assert_eq!(total, expected.iter().sum::<u128>(), "{path}: 四向总和");
    }
}

/// 日粒度回结构化的「未启用」，而不是 404，也不是悄悄按小时返回。
#[tokio::test]
async fn day_grain_says_not_enabled_instead_of_pretending() {
    let api = Api::new().await;
    let admin = api.user("boss", Role::Admin, "local").await;
    let (status, body, _) = api.get("/api/v1/usage/trend?grain=day", Some(&admin)).await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert_eq!(body["error"]["code"], "audit_not_enabled");
    assert!(body["error"]["detail"]["reason"].as_str().unwrap().contains("时区"));
}

/// 趋势是管理面数据，普通用户拿不到。
#[tokio::test]
async fn trend_is_admin_only() {
    let api = Api::new().await;
    let user = api.user("member", Role::User, "local").await;
    let (status, _, _) = api.get("/api/v1/usage/trend", Some(&user)).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
}

/// 统计 SQLite 实际执行的虚拟机指令，区分真正跳过账本扫描与仅返回同一结果。
/// 不向生产缓存植入测试计数器，也不以机器负载敏感的毫秒阈值判定命中。
async fn count_reader_operations(api: &Api) -> std::sync::Arc<std::sync::atomic::AtomicUsize> {
    use std::sync::{atomic::Ordering, Arc};
    let operations = Arc::new(std::sync::atomic::AtomicUsize::new(0));
    let mut readers = Vec::new();
    for _ in 0..4 {
        let mut reader = api.store.readers().acquire().await.unwrap();
        let counter = operations.clone();
        reader.lock_handle().await.unwrap().set_progress_handler(10, move || {
            counter.fetch_add(1, Ordering::Relaxed);
            true
        });
        readers.push(reader);
    }
    drop(readers);
    operations
}

fn trend_total(body: &serde_json::Value) -> u128 {
    body["points"]
        .as_array()
        .unwrap()
        .iter()
        .map(|point| point["total_bytes"].as_str().unwrap().parse::<u128>().unwrap())
        .sum()
}

#[tokio::test]
async fn hot_trend_skips_the_ledger_and_late_settlement_invalidates_only_its_hour() {
    use proxy_manager::ledger::settle;
    use std::sync::atomic::Ordering;

    let api = Api::new().await;
    let admin = api.user("boss", Role::Admin, "local").await;
    let user = api.user("member", Role::User, "local").await;
    // 每个小时都有正常结算版本，且每小时多笔账本，使实际 SQL 工作量有可测差异。
    let points: Vec<_> = (1..=24).flat_map(|hour| [(hour, 1); 8]).collect();
    api.seed_ledger("node-cache", &points).await;
    api.seed_ledger("node-other", &[(12, 300)]).await;
    let operations = count_reader_operations(&api).await;
    let path = "/api/v1/usage/trend?range=24h";
    let (status, cold, _) = api.get(path, Some(&admin)).await;
    assert_eq!(status, StatusCode::OK, "{cold}");
    let cold_ops = operations.swap(0, Ordering::Relaxed);
    let (status, hot, _) = api.get(path, Some(&admin)).await;
    assert_eq!(status, StatusCode::OK, "{hot}");
    let hot_ops = operations.swap(0, Ordering::Relaxed);
    assert_eq!(hot, cold);
    assert_eq!(trend_total(&hot), 492);
    assert!(hot_ops * 3 < cold_ops, "热请求应只读版本：cold={cold_ops}, hot={hot_ops}");

    let node_path = "/api/v1/usage/trend?range=24h&node_id=node-cache";
    let (_, node_before, _) = api.get(node_path, Some(&admin)).await;
    assert_eq!(trend_total(&node_before), 192, "单节点不得命中全部节点的结果");
    let (_, other, _) =
        api.get("/api/v1/usage/trend?range=24h&node_id=node-other", Some(&admin)).await;
    assert_eq!(trend_total(&other), 300);

    // 一笔正常 late 结算补进 12 小时前；不能靠“完成小时永不改变”的假设缓存。
    let at = proxy_manager::ledger::bucket::hour_bucket(time::OffsetDateTime::now_utc())
        - time::Duration::hours(12)
        + time::Duration::minutes(30);
    let snapshot = crate::ledger_harness::Snapshot::new()
        .runtime("a1b2c3d4e5f60718293a4b5c6d7e8f90")
        .sequence(194)
        .counter("u_example_01", "tcp_uplink_bytes", 199)
        .counter("u_example_01", "tcp_downlink_bytes", 0)
        .counter("u_example_01", "udp_uplink_bytes", 0)
        .counter("u_example_01", "udp_downlink_bytes", 0);
    settle::receive(&api.store, "node-cache", &snapshot.bytes(), at, at, 300_000).await.unwrap();
    settle::settle_next(&api.store, "node-cache", "a1b2c3d4e5f60718293a4b5c6d7e8f90")
        .await
        .unwrap();
    operations.store(0, Ordering::Relaxed);
    let (status, changed, _) = api.get(path, Some(&admin)).await;
    assert_eq!(status, StatusCode::OK, "{changed}");
    let changed_ops = operations.swap(0, Ordering::Relaxed);
    assert_eq!(trend_total(&changed), 499);
    assert!(
        changed_ops * 2 < cold_ops,
        "只重算失效的一小时：cold={cold_ops}, changed={changed_ops}"
    );
    let (_, node_after, _) = api.get(node_path, Some(&admin)).await;
    assert_eq!(trend_total(&node_after), 199);
    let (_, other_after, _) =
        api.get("/api/v1/usage/trend?range=24h&node_id=node-other", Some(&admin)).await;
    assert_eq!(trend_total(&other_after), 300);
    let (status, _, _) = api.get(path, Some(&user)).await;
    assert_eq!(status, StatusCode::FORBIDDEN, "热缓存不缓存授权判定");
}

#[tokio::test]
async fn unversioned_history_is_always_read_and_app_states_do_not_share_results() {
    let api = Api::new().await;
    let admin = api.user("boss", Role::Admin, "local").await;
    api.seed_ledger("same-node", &[(1, 11)]).await;
    let path = "/api/v1/usage/trend?range=1h&node_id=same-node";
    let (_, first, _) = api.get(path, Some(&admin)).await;
    assert_eq!(trend_total(&first), 11);

    let other = Api::new().await;
    let other_admin = other.user("boss", Role::Admin, "local").await;
    other.seed_ledger("same-node", &[(1, 22)]).await;
    let (_, separate, _) = other.get(path, Some(&other_admin)).await;
    assert_eq!(trend_total(&separate), 22, "相同节点和版本不得串到另一份库");

    // 兼容手工/旧历史：没有版本号时不复用此前的缓存，也不缓存新读到的结果。
    let mut txn = api.store.begin_immediate().await.unwrap();
    sqlx::query("DELETE FROM rollup_jobs").execute(txn.conn()).await.unwrap();
    txn.commit().await.unwrap();
    let (_, unversioned, _) = api.get(path, Some(&admin)).await;
    assert_eq!(trend_total(&unversioned), 11);
    let mut txn = api.store.begin_immediate().await.unwrap();
    sqlx::query("UPDATE usage_ledger SET tcp_uplink_bytes = '00000000000000000033'")
        .execute(txn.conn())
        .await
        .unwrap();
    txn.commit().await.unwrap();
    let (_, changed, _) = api.get(path, Some(&admin)).await;
    assert_eq!(trend_total(&changed), 33, "没有version的数据每次都须重读");
}

/// 让账本行由**真实结算**产生。
///
/// 直接 `INSERT INTO usage_ledger` 会让用例用上与被测代码同一个格式化函数，
/// 于是「结算写的键」和「查询找的键」不一致这件事永远测不出来。
/// 这里走 `runtime::approve` → `settle::receive` → `settle::settle_next`，
/// 与生产路径完全一致，只是把 `collected_at` 拨到指定的小时。
impl Api {
    pub async fn seed_ledger(&self, node_id: &str, points: &[(i64, u64)]) {
        self.seed_ledger_owned(node_id, None, points).await
    }

    /// 同上，但在**基线结算之后**把 `u_example_01` 认领给某个用户。
    ///
    /// 顺序与生产一致，而且必须一致：槽位是由基线那一次结算登记为 free 的，
    /// 认领只能发生在那之后；而归属只对**认领之后**的增量生效（D14 只追加）。
    /// 先认领再结算基线的写法测不出这件事，反而会把一个错的实现测成对的。
    pub async fn seed_ledger_owned(
        &self,
        node_id: &str,
        owner: Option<i64>,
        points: &[(i64, u64)],
    ) {
        let directions: Vec<_> =
            points.iter().map(|&(hours, bytes)| (hours, [bytes, 0, 0, 0])).collect();
        self.seed_ledger_directions(node_id, owner, &directions).await;
    }

    async fn seed_ledger_directions(
        &self,
        node_id: &str,
        owner: Option<i64>,
        points: &[(i64, [u64; 4])],
    ) {
        use proxy_manager::ledger::runtime;
        use proxy_manager::ledger::settle::{self, FirstSnapshot};

        const RUNTIME: &str = "a1b2c3d4e5f60718293a4b5c6d7e8f90";
        let mut txn = self.store.begin_immediate().await.unwrap();
        sqlx::query(
            "INSERT INTO nodes(node_id, provider, address, first_snapshot, agent_spki_sha256, \
             quota_enabled, status, created_at, updated_at) \
             VALUES (?, 'plus_v3', '203.0.113.9:8443', 'baseline', ?, 1, 'active', ?, ?)",
        )
        .bind(node_id)
        .bind("0".repeat(64))
        .bind("2026-09-18T00:00:00Z")
        .bind("2026-09-18T00:00:00Z")
        .execute(txn.conn())
        .await
        .unwrap();
        txn.commit().await.unwrap();

        runtime::approve(
            &self.store,
            node_id,
            RUNTIME,
            1_700_000_000_000,
            FirstSnapshot::Baseline,
            "用例：已确认是预期的进程窗口",
            "test",
        )
        .await
        .expect("批准 runtime");

        // baseline 策略：首快照只建基线，所以计数器要从 0 起一路累加，
        // 之后每一发的**增量**才是该小时的流量。
        let skew = 5 * 60 * 1000; // 允许的时钟偏差（毫秒）
        let mut cumulative = [0_u64; 4];
        let base = crate::ledger_harness::Snapshot::new().runtime(RUNTIME);
        let schedule = [&[(0_i64, [0_u64; 4])][..], points].concat();
        for (sequence, (hours_ago, delta)) in (1_u64..).zip(schedule) {
            for (sum, delta) in cumulative.iter_mut().zip(delta) {
                *sum = sum.checked_add(delta).expect("夹具累计不得溢出");
            }
            let at = proxy_manager::ledger::bucket::hour_bucket(time::OffsetDateTime::now_utc())
                - time::Duration::hours(hours_ago)
                + time::Duration::minutes(30);
            let mut snapshot = base.clone().sequence(sequence);
            for (field, value) in
                ["tcp_uplink_bytes", "tcp_downlink_bytes", "udp_uplink_bytes", "udp_downlink_bytes"]
                    .into_iter()
                    .zip(cumulative)
            {
                snapshot = snapshot.counter("u_example_01", field, value);
            }
            settle::receive(&self.store, node_id, &snapshot.bytes(), at, at, skew)
                .await
                .expect("接收不该失败");
            settle::settle_next(&self.store, node_id, RUNTIME).await.expect("结算不该 Err");
            if sequence == 1 {
                if let Some(user_id) = owner {
                    let mut txn = self.store.begin_immediate().await.unwrap();
                    let changed = sqlx::query(
                        "UPDATE identity_routes SET user_id = ?, state = 'claimed', \
                         claimed_at = ? WHERE node_id = ? AND identity_name = 'u_example_01' \
                         AND state = 'free'",
                    )
                    .bind(user_id)
                    .bind("2026-09-19T00:00:00Z")
                    .bind(node_id)
                    .execute(txn.conn())
                    .await
                    .unwrap()
                    .rows_affected();
                    txn.commit().await.unwrap();
                    assert_eq!(changed, 1, "槽位应当由基线那一次结算登记为 free");
                }
            }
        }
    }
}

// ============ 个人用量：按来源分 ============

/// **分的是协议，不是「客户端拨了哪个地址」。**
///
/// 入口机做 masquerade，节点只看到入口机；客户端拨的是内网地址还是公网地址
/// 任何地方都没有记录。之所以能当来源用，是因为两份订阅从 2026-09-20 起
/// 各自只提供一种协议（内网 SS、公网 VLESS）。
#[tokio::test]
async fn 个人用量按来源分且标签取自配置() {
    // 必须是带 [subscription] 的夹具：标签取自配置里每个来源的 note，
    // 没有配置时接口只能退回显示协议名——那条兜底另有用例守。
    let api = Api::with_subscription(&[], &["u_example_01"]).await;
    let user = api.user("alice", Role::User, "local").await;
    // 夹具的基线快照把 u_example_01 放在一条 **vless** 入站上。
    api.seed_ledger_owned("node-a", Some(user.user_id), &[(1, 4096)]).await;

    let (status, body, _) = api.get("/api/v1/me/usage", Some(&user)).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let sources = body["sources"].as_array().expect("应当有 sources");

    // 标签来自 server.toml 里每个来源的 note，不是代码里写死的中文。
    let labels: Vec<&str> = sources.iter().map(|s| s["label"].as_str().unwrap()).collect();
    assert!(labels.contains(&"公网"), "{sources:?}");
    assert!(labels.contains(&"内网"), "{sources:?}");

    let by_label = |want: &str| -> u128 {
        sources
            .iter()
            .find(|s| s["label"] == want)
            .and_then(|s| s["total_bytes"].as_str())
            .unwrap()
            .parse()
            .unwrap()
    };
    // 流量全在 vless 那条入站上，于是全部算给走 vless 的那个来源。
    assert_eq!(by_label("公网"), 4096, "{sources:?}");
    assert_eq!(by_label("内网"), 0, "{sources:?}");

    // **两张表说的是同一笔账。** 少算一种协议会让来源那张表的总和小于节点那张，
    // 而页面上两张表并排放着——对不上比没有更糟。
    let nodes: u128 = body["nodes"]
        .as_array()
        .unwrap()
        .iter()
        .map(|n| n["total_bytes"].as_str().unwrap().parse::<u128>().unwrap())
        .sum();
    let total: u128 =
        sources.iter().map(|s| s["total_bytes"].as_str().unwrap().parse::<u128>().unwrap()).sum();
    assert_eq!(total, nodes, "按来源的总和必须等于按节点的总和");

    // 字节一律是字符串（C3）：JSON 数字到了 53 位以上会被静默削掉。
    for source in sources {
        assert!(source["total_bytes"].is_string(), "{source:?}");
    }

    // **每个节点也带同一份来源列表**，而且顺序与配置一致——me.html 的节点卡
    // 按下标绑（`sources.0` / `sources.1`），顺序一乱标签就对错了数字。
    let node = &body["nodes"][0];
    assert_eq!(node["node_id"], "node-a", "{body}");
    let per_node = node["sources"].as_array().expect("节点元素必须带 sources");
    assert_eq!(per_node.len(), 2, "两种拨法就该两条，与这个节点用过几种无关：{node}");
    assert_eq!(per_node[0]["label"], "公网");
    assert_eq!(per_node[1]["label"], "内网");
    assert_eq!(per_node[0]["total_bytes"], "4096");
    assert_eq!(per_node[1]["total_bytes"], "0");
}

/// 认不出的 inbound 类型**不丢**，原样显示协议名。
///
/// 丢了的话来源那张表的总和会小于节点那张，而这正是上一条断言守的东西——
/// 新增一种协议时，先红的应该是这条，不是生产上的一张对不上的表。
#[test]
fn 认不出的协议不映射到任何来源() {
    use proxy_manager::config::Transport;
    assert_eq!(proxy_manager::api::routes::transport_of("shadowsocks"), Some(Transport::Ss));
    assert_eq!(proxy_manager::api::routes::transport_of("vless"), Some(Transport::Vless));
    assert_eq!(proxy_manager::api::routes::transport_of("hysteria2"), None);
}
