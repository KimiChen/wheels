//! 采集调度的全栈用例。
//!
//! 链路是真的：**假节点 UDS → 真实 agent 服务端 → mTLS → 主控客户端 → 调度器 → 账本**。
//! 这是 M1 唯一一条把所有部件串起来的用例——前面那些各自只验一段。

use std::sync::Arc;
use std::time::Duration;

use proxy_manager::agent::AgentClient;
use proxy_manager::collect::{acceptance_criteria, NodeCollector, SchedulePolicy, Tick};
use proxy_manager::config::StorageConfig;
use proxy_manager::ledger::runtime;
use proxy_manager::ledger::settle::FirstSnapshot;
use proxy_manager::store::Store;
use proxy_manager_agent::{commands::Executor, config::AgentConfig, server::Server};

use super::fake_node::{FakeNode, TransportFault};
use super::harness::{self, DNS_NAME};
use super::ledger_harness::{Snapshot, NODE, RUNTIME, STARTED_AT_MS};

struct Stack {
    audit_dir: std::path::PathBuf,
    _materials: harness::Materials,
    _dir: tempfile::TempDir,
    node: FakeNode,
    store: Arc<Store>,
    collector: NodeCollector,
}

async fn stack() -> Stack {
    let materials = harness::materials();
    let node = FakeNode::start().await;
    let dir = tempfile::tempdir().unwrap();

    // agent
    let config_toml = format!(
        "node_id = \"{NODE}\"\nlisten = \"127.0.0.1:0\"\nmaterials_dir = \"{}\"\n\n\
         [sockets]\nsnapshot = \"{}\"\nquota = \"{}\"\n",
        materials.agent_dir.display(),
        node.snapshot_socket.display(),
        node.quota_socket.display(),
    );
    let config_path = dir.path().join("agent.toml");
    std::fs::write(&config_path, config_toml).unwrap();
    let agent_config = AgentConfig::load(&config_path).unwrap();
    let server_config = proxy_manager_wire::tls::server_config(&materials.agent_dir).unwrap();
    let hmac =
        proxy_manager_wire::tls::load_hmac_key(&materials.agent_dir.join("hmac.key")).unwrap();
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let endpoint = listener.local_addr().unwrap().to_string();
    tokio::spawn(Server::new(server_config, Executor::new(agent_config), hmac).serve(listener));

    // 主控
    let storage = StorageConfig { path: dir.path().join("pm.db"), busy_timeout_ms: 5_000 };
    let store = Store::open(&storage).await.unwrap();
    store.init_schema().await.unwrap();
    let mut txn = store.begin_immediate().await.unwrap();
    sqlx::query(
        "INSERT INTO nodes(node_id, provider, address, first_snapshot, agent_spki_sha256, \
         quota_enabled, status, created_at, updated_at) \
         VALUES (?, 'plus_v3', 'node-01.example.com:8443', 'baseline', ?, 1, 'active', ?, ?)",
    )
    .bind(NODE)
    .bind("0".repeat(64))
    .bind("2026-09-18T00:00:00Z")
    .bind("2026-09-18T00:00:00Z")
    .execute(txn.conn())
    .await
    .unwrap();
    txn.commit().await.unwrap();

    let client = AgentClient::new(NODE, &endpoint, DNS_NAME, &materials.controller_dir).unwrap();
    let policy = SchedulePolicy {
        target: Duration::from_millis(30),
        minimum: Duration::from_millis(10),
        max_backoff: Duration::from_millis(200),
        max_clock_skew_secs: 120,
    };

    let audit_dir = dir.path().join("audit").join(NODE);
    Stack {
        collector: NodeCollector::new(NODE, client, policy).with_audit_dir(Some(audit_dir.clone())),
        store: Arc::new(store),
        node,
        audit_dir,
        _materials: materials,
        _dir: dir,
    }
}

impl Stack {
    async fn approve(&self, policy: FirstSnapshot) {
        runtime::approve(&self.store, NODE, RUNTIME, STARTED_AT_MS, policy, "用例", "test")
            .await
            .unwrap();
    }

    async fn scalar(&self, sql: &str) -> i64 {
        use sqlx::Row;
        sqlx::query(sql).fetch_one(self.store.readers()).await.unwrap().get(0)
    }

    async fn lifetime_sum(&self) -> u128 {
        use sqlx::Row;
        sqlx::query(
            "SELECT tcp_uplink_bytes, tcp_downlink_bytes, udp_uplink_bytes, udp_downlink_bytes \
             FROM usage_lifetime_totals",
        )
        .fetch_all(self.store.readers())
        .await
        .unwrap()
        .iter()
        .flat_map(|row| {
            (0..4).map(move |i| {
                row.get::<String, _>(i).trim_start_matches('0').parse::<u128>().unwrap_or(0)
            })
        })
        .sum()
    }
}

// ============ 正向全栈 ============

#[tokio::test]
async fn 一次tick走完整条链路() {
    let stack = stack().await;
    stack.approve(FirstSnapshot::Include).await;

    let tick = stack.collector.tick(&stack.store).await;
    assert!(matches!(tick, Tick::Applied { settled: 1, ledger_rows: 2 }), "实际：{tick:?}");
    assert_eq!(stack.lifetime_sum().await, 312, "样例里两个非零身份合计 300 + 12");
    assert_eq!(stack.node.snapshot_requests().await, 1);
}

/// 连续多轮：sequence 递增，差分正确。
#[tokio::test]
async fn 连续多轮采集按差值累计() {
    let stack = stack().await;
    stack.approve(FirstSnapshot::Baseline).await;

    // 第一轮：baseline，不入账。
    assert!(matches!(
        stack.collector.tick(&stack.store).await,
        Tick::Applied { ledger_rows: 0, .. }
    ));

    // 之后每轮给一个身份加 1000。
    for round in 1..=5u64 {
        stack
            .node
            .set_counter("vless-entry-01", "u_example_01", "tcp_uplink_bytes", 100 + round * 1_000)
            .await;
        let tick = stack.collector.tick(&stack.store).await;
        assert!(matches!(tick, Tick::Applied { ledger_rows: 1, .. }), "第 {round} 轮：{tick:?}");
    }
    assert_eq!(stack.lifetime_sum().await, 5_000);
    assert_eq!(stack.scalar("SELECT count(*) FROM usage_ledger").await, 5);
}

/// **先收到、后批准**：批准之前攒下的批次要在一次 tick 里被排空。
#[tokio::test]
async fn 批准之后一次tick排空积压() {
    let stack = stack().await;

    // 批准之前采三轮：每轮都 Deferred，批次留在 pending。
    for round in 1..=3u64 {
        stack
            .node
            .set_counter("vless-entry-01", "u_example_01", "tcp_uplink_bytes", 100 + round * 1_000)
            .await;
        let tick = stack.collector.tick(&stack.store).await;
        assert!(matches!(tick, Tick::Deferred(_)), "第 {round} 轮应当 Deferred：{tick:?}");
    }
    assert_eq!(
        stack.scalar("SELECT count(*) FROM snapshot_batches WHERE status = 'pending'").await,
        3,
        "三份都留着"
    );
    assert_eq!(stack.scalar("SELECT count(*) FROM usage_ledger").await, 0);

    // 批准。下一次 tick 要把积压一次排空：
    // 3 份旧的 + 这一次新采的 = 4 份。
    stack.approve(FirstSnapshot::Baseline).await;
    let tick = stack.collector.tick(&stack.store).await;
    match tick {
        Tick::Applied { settled, .. } => assert_eq!(settled, 4, "积压必须被排空"),
        other => panic!("实际：{other:?}"),
    }
    assert_eq!(
        stack.scalar("SELECT count(*) FROM snapshot_batches WHERE status = 'pending'").await,
        0
    );
    // 首份按 baseline 记 0，之后按差值：1000 + 1000 + 0（第四次没加流量）。
    assert_eq!(stack.lifetime_sum().await, 2_000);
}

/// **已经不再发快照的那一段**：它的积压也要在一次 tick 里被排空。
///
/// 与上一条的区别是全部：上面排的是**当前** runtime 的积压，由这次采集的收据
/// 驱动；这里的旧段永远不会再产生收据，收据驱动的排空**够不到它**。
/// 节点重启换 runtime_id 是部署期的常态，所以这不是边角情形。
#[tokio::test]
async fn 一次tick也排空已不再发快照的runtime的积压() {
    use proxy_manager::ledger::settle;

    /// 一段早就结束的 runtime。
    const DEAD: &str = "fedcba9876543210fedcba9876543210";

    let stack = stack().await;
    stack.approve(FirstSnapshot::Baseline).await;

    // 它的两份快照当时收下了，**当时还没批准**，批次停在 pending。
    let now = time::OffsetDateTime::now_utc();
    for sequence in 1..=2u64 {
        let snapshot = Snapshot::new().runtime(DEAD).sequence(sequence).counter(
            "u_example_01",
            "tcp_uplink_bytes",
            100 + sequence * 1_000,
        );
        settle::receive(&stack.store, NODE, &snapshot.bytes(), now, now, 120)
            .await
            .expect("接收不该失败")
            .expect("回执要留");
    }
    // 运维事后批准它——比当前这段早一小时启动。
    runtime::approve(
        &stack.store,
        NODE,
        DEAD,
        STARTED_AT_MS - 3_600_000,
        FirstSnapshot::Baseline,
        "用例：确认是部署期重启链里的一段",
        "test",
    )
    .await
    .unwrap();
    assert_eq!(
        stack.scalar("SELECT count(*) FROM snapshot_batches WHERE status = 'pending'").await,
        2
    );

    // 节点现在报的是另一个 runtime，旧段不会再出现在任何收据里。
    // 2 份旧的 + 这一次新采的 = 3。旧段那份差值是唯一的账本行。
    let tick = stack.collector.tick(&stack.store).await;
    assert!(matches!(tick, Tick::Applied { settled: 3, ledger_rows: 1 }), "实际：{tick:?}");

    assert_eq!(
        stack.scalar("SELECT count(*) FROM snapshot_batches WHERE status = 'pending'").await,
        0,
        "旧段的积压必须一起排空"
    );
    // 旧段 baseline：首份记 0，第二份记差值 2100 - 1100。
    // 当前这段也是 baseline 且这是它的首份，不产生账本行。
    assert_eq!(stack.scalar("SELECT count(*) FROM usage_ledger").await, 1);
    assert_eq!(stack.lifetime_sum().await, 1_000);
}

// ============ C7：可重试且不得入账 ============

#[tokio::test]
async fn 上游429可重试且不入账() {
    let stack = stack().await;
    stack.approve(FirstSnapshot::Include).await;
    stack.node.push_fault(TransportFault::Status(429)).await;

    let tick = stack.collector.tick(&stack.store).await;
    assert!(matches!(tick, Tick::Retryable(_)), "实际：{tick:?}");
    assert_eq!(stack.scalar("SELECT count(*) FROM usage_ledger").await, 0);
    assert_eq!(stack.scalar("SELECT count(*) FROM snapshot_batches").await, 0, "429 不落回执");

    // 退避之后重试必须成功。
    let tick = stack.collector.tick(&stack.store).await;
    assert!(matches!(tick, Tick::Applied { .. }), "实际：{tick:?}");
}

#[tokio::test]
async fn 响应丢失可重试且不当成空快照() {
    let stack = stack().await;
    stack.approve(FirstSnapshot::Include).await;
    stack.node.push_fault(TransportFault::CloseWithoutResponse).await;

    let tick = stack.collector.tick(&stack.store).await;
    assert!(matches!(tick, Tick::Retryable(_)), "实际：{tick:?}");
    assert_eq!(stack.scalar("SELECT count(*) FROM usage_ledger").await, 0);
    // 节点侧**已经处理过**了——这正是「结果不明」，不是「没发生」。
    assert_eq!(stack.node.snapshot_requests().await, 1);
}

/// 整份拒绝不退避：节点在正常回应，只是内容不可入账。
#[tokio::test]
async fn health不可入账时拒绝而不是重试() {
    let stack = stack().await;
    stack.approve(FirstSnapshot::Include).await;
    stack.node.set_health_bit("counter_overflow", true).await;

    let tick = stack.collector.tick(&stack.store).await;
    assert!(matches!(tick, Tick::Rejected(_)), "实际：{tick:?}");
    assert_eq!(stack.scalar("SELECT count(*) FROM usage_ledger").await, 0);
    // 但回执要留——可审计的拒绝。
    assert_eq!(
        stack.scalar("SELECT count(*) FROM snapshot_batches WHERE status = 'rejected'").await,
        1
    );
}

/// 版本错配在**接收**阶段就被整份拒绝，回执仍然留。
#[tokio::test]
async fn 版本错配留回执但不入账() {
    let stack = stack().await;
    stack.approve(FirstSnapshot::Include).await;
    stack.node.set_schema_version(2).await;

    let tick = stack.collector.tick(&stack.store).await;
    // envelope 仍认得出，所以留了 rejected 回执，settle 时没有 pending 可结算。
    assert!(matches!(tick, Tick::Applied { settled: 0, ledger_rows: 0 }), "实际：{tick:?}");
    assert_eq!(
        stack.scalar("SELECT count(*) FROM snapshot_batches WHERE status = 'rejected'").await,
        1
    );
    assert_eq!(stack.scalar("SELECT count(*) FROM usage_ledger").await, 0);
}

// ============ collected_at 来自签名 ============

/// `collected_at` 取 agent 签名里的时刻，所以 C27 的时钟偏移才看得见。
#[tokio::test]
async fn collected_at来自agent的签名时刻() {
    use sqlx::Row;
    let stack = stack().await;
    stack.approve(FirstSnapshot::Include).await;
    stack.collector.tick(&stack.store).await;

    let row =
        sqlx::query("SELECT collected_at, received_at, time_quality FROM snapshot_batches LIMIT 1")
            .fetch_one(stack.store.readers())
            .await
            .unwrap();
    let collected: String = row.get(0);
    let received: String = row.get(1);
    assert_eq!(row.get::<String, _>(2), "trusted", "本机两端时钟一致，不该回落");
    // 两个时刻都记了，而且不是同一个字段抄两遍。
    assert!(!collected.is_empty() && !received.is_empty());
    let collected =
        time::OffsetDateTime::parse(&collected, &time::format_description::well_known::Rfc3339)
            .unwrap();
    let received =
        time::OffsetDateTime::parse(&received, &time::format_description::well_known::Rfc3339)
            .unwrap();
    assert!((received - collected).abs() < time::Duration::seconds(5));
}

// ============ 四项判据 ============

#[tokio::test]
async fn 连续采集后四项判据全为零() {
    let stack = stack().await;
    stack.approve(FirstSnapshot::Baseline).await;
    for round in 1..=10u64 {
        stack
            .node
            .set_counter("vless-entry-01", "u_example_01", "tcp_uplink_bytes", 100 + round * 500)
            .await;
        stack.collector.tick(&stack.store).await;
    }
    let criteria = acceptance_criteria(&stack.store).await.unwrap();
    assert!(criteria.all_zero(), "实际：{criteria:?}");
}

/// 反向证据：判据统计不是恒为 0。
///
/// 手工往库里塞一条「被拒但标成 applied」的回执——那正是 unhealthy 入账的形态。
/// 没有这一条，上面那条对一个「永远返回全零」的实现同样是绿的。
#[tokio::test]
async fn 判据统计能发现被污染的账本() {
    let stack = stack().await;
    stack.approve(FirstSnapshot::Include).await;
    stack.collector.tick(&stack.store).await;
    assert!(acceptance_criteria(&stack.store).await.unwrap().all_zero());

    let mut txn = stack.store.begin_immediate().await.unwrap();
    sqlx::query(
        "UPDATE snapshot_batches SET reject_reason = '不可入账的 health 位为真' \
         WHERE status = 'applied'",
    )
    .execute(txn.conn())
    .await
    .unwrap();
    txn.commit().await.unwrap();

    let criteria = acceptance_criteria(&stack.store).await.unwrap();
    assert!(!criteria.all_zero(), "被污染的账本必须被发现");
    assert_eq!(criteria.unhealthy_accounted, 1);
}

/// 即使唯一约束丢失，也只能把同一三元组内多余的 applied 算作重复。
#[tokio::test]
async fn 告警汇总区分状态并检测损坏库中的重复入账() {
    use proxy_manager::collect::scheduler::{snapshot_alert_facts, SnapshotAlertFacts};

    let dir = tempfile::tempdir().unwrap();
    let store =
        Store::open(&StorageConfig { path: dir.path().join("damaged.db"), busy_timeout_ms: 5_000 })
            .await
            .unwrap();
    // 故意不用正式 schema：这份损坏库没有批次唯一约束，判据也不能恒报零。
    let mut txn = store.begin_immediate().await.unwrap();
    sqlx::query(
        "CREATE TABLE snapshot_batches (node_id TEXT NOT NULL, runtime_id TEXT NOT NULL, \
         sequence TEXT NOT NULL, status TEXT NOT NULL, reject_reason TEXT, \
         runtime_pk INTEGER, time_quality TEXT NOT NULL)",
    )
    .execute(txn.conn())
    .await
    .unwrap();
    txn.commit().await.unwrap();
    assert_eq!(snapshot_alert_facts(&store).await.unwrap(), SnapshotAlertFacts::default());

    let mut txn = store.begin_immediate().await.unwrap();
    for (node, runtime, sequence, status, reason, runtime_pk, quality) in [
        ("a", "r1", "1", "applied", Some("计数器倒退"), None, "fallback"),
        ("a", "r1", "1", "applied", Some("health 不可入账"), Some(1), "trusted"),
        ("a", "r1", "1", "applied", None, Some(1), "trusted"),
        ("a", "r1", "1", "rejected", Some("计数器倒退"), None, "fallback"),
        ("a", "r1", "2", "applied", None, Some(1), "trusted"),
        ("a", "r1", "2", "pending", Some("计数器倒退"), None, "fallback"),
        ("a", "r1", "3", "rejected", Some("health 不可入账"), None, "trusted"),
        ("a", "r1", "3", "rejected", None, None, "trusted"),
        ("a", "r1", "4", "pending", None, None, "trusted"),
        ("a", "r1", "4", "unknown", None, None, "trusted"),
        ("b", "r1", "1", "applied", None, Some(1), "trusted"),
        ("a", "r2", "1", "applied", None, Some(1), "trusted"),
    ] {
        sqlx::query("INSERT INTO snapshot_batches VALUES (?, ?, ?, ?, ?, ?, ?)")
            .bind(node)
            .bind(runtime)
            .bind(sequence)
            .bind(status)
            .bind(reason)
            .bind(runtime_pk)
            .bind(quality)
            .execute(txn.conn())
            .await
            .unwrap();
    }
    txn.commit().await.unwrap();

    let facts = snapshot_alert_facts(&store).await.unwrap();
    assert_eq!(facts.criteria.counter_regression, 1);
    assert_eq!(facts.criteria.unknown_runtime, 1);
    assert_eq!(facts.criteria.stale_sequence, 2);
    assert_eq!(facts.criteria.unhealthy_accounted, 2);
    assert_eq!(facts.rejected_batches, 3);
    assert_eq!(facts.time_quality_fallback, 3);
    assert_eq!(acceptance_criteria(&store).await.unwrap(), facts.criteria);

    let mut txn = store.begin_immediate().await.unwrap();
    sqlx::query(
        "INSERT INTO snapshot_batches VALUES ('a', 'r1', '1', 'applied', NULL, 1, 'trusted')",
    )
    .execute(txn.conn())
    .await
    .unwrap();
    txn.commit().await.unwrap();
    assert_eq!(acceptance_criteria(&store).await.unwrap().stale_sequence, 3);
}

// ============ 循环与停机 ============

/// 定时循环能跑起来，也能被停下来。
#[tokio::test]
async fn 循环可以被停止信号停下() {
    let stack = stack().await;
    stack.approve(FirstSnapshot::Baseline).await;

    let (tx, rx) = tokio::sync::watch::channel(false);
    let store = stack.store.clone();
    let handle = tokio::spawn(stack.collector.run(store, rx));

    // 等它跑几轮。
    tokio::time::sleep(Duration::from_millis(150)).await;
    assert!(stack.node.snapshot_requests().await >= 2, "循环应当已经采过几轮");

    tx.send(true).unwrap();
    let stopped = tokio::time::timeout(Duration::from_secs(5), handle).await;
    assert!(stopped.is_ok(), "收到停止信号后必须退出循环");
}

// ---- audit_dropped 的旁路记录 ----

/// `audit_dropped` **照常入账**——把审计丢弃算进入账判据，等于让磁盘写满连带
/// 停掉计费，那是节点侧刻意不做的。但它必须留下痕迹：这一位粘滞到 plus 重启，
/// 而 `snapshot_batches` 根本不存它，settle 里只有一条 `tracing::warn!`，
/// 日志一转就没了。
#[tokio::test]
async fn audit_dropped照常入账但会留下一条旁路记录() {
    let stack = stack().await;
    stack.approve(FirstSnapshot::Include).await;
    stack.node.set_health_bit("audit_dropped", true).await;

    let tick = stack.collector.tick(&stack.store).await;
    assert!(matches!(tick, Tick::Applied { .. }), "审计有损不影响入账：{tick:?}");
    assert!(stack.lifetime_sum().await > 0, "流量必须照常记进账本");

    let records = proxy_manager::audit::health::read(&stack.audit_dir).unwrap();
    assert_eq!(records.len(), 1, "{records:?}");
    assert_eq!(records[0].node_id, NODE);
    assert_eq!(records[0].runtime_id, RUNTIME);
    assert!(records[0].audit_dropped);
    assert!(!records[0].at.is_empty(), "要有观察到的时刻");
}

/// 每个 `(node, runtime)` 只记一次。这一位粘滞到重启，所以之后**每一次**采集
/// 都会再看到它——不去重的话这个文件会以每分钟一条的速度长满同样的话，
/// 而那正好把「这里有一个缺口」淹掉。
#[tokio::test]
async fn 同一个runtime的审计缺口只记一次() {
    let stack = stack().await;
    stack.approve(FirstSnapshot::Baseline).await;
    stack.node.set_health_bit("audit_dropped", true).await;

    for round in 1..=3u64 {
        stack
            .node
            .set_counter("vless-entry-01", "u_example_01", "tcp_uplink_bytes", 100 + round * 1_000)
            .await;
        stack.collector.tick(&stack.store).await;
    }
    assert_eq!(proxy_manager::audit::health::read(&stack.audit_dir).unwrap().len(), 1);
}

/// 没有这一位时不留任何记录——空文件与「有缺口」在读取端是两回事。
#[tokio::test]
async fn 没有审计缺口时不写任何东西() {
    let stack = stack().await;
    stack.approve(FirstSnapshot::Include).await;
    stack.collector.tick(&stack.store).await;
    assert!(proxy_manager::audit::health::read(&stack.audit_dir).unwrap().is_empty());
    assert!(
        !stack.audit_dir.join(proxy_manager::audit::health::FILE).exists(),
        "连文件都不该建：一个空文件会被读成「查过了，没缺口」，而实际是「从没查过」"
    );
}

/// 坏行跳过而不是整份失败。这个文件的作用是让缺口可见，
/// 让一行坏数据把整份缺口记录变成不可读，正好是反的。
#[tokio::test]
async fn 一行坏数据不会毁掉整份缺口记录() {
    let stack = stack().await;
    std::fs::create_dir_all(&stack.audit_dir).unwrap();
    let path = stack.audit_dir.join(proxy_manager::audit::health::FILE);
    std::fs::write(&path, "{ 这不是 JSON\n").unwrap();

    proxy_manager::audit::health::note_dropped(
        &stack.audit_dir,
        NODE,
        "r-example",
        "2026-09-19T07:00:00Z",
    )
    .unwrap();
    let records = proxy_manager::audit::health::read(&stack.audit_dir).unwrap();
    assert_eq!(records.len(), 1);
    assert_eq!(records[0].runtime_id, "r-example");
}
