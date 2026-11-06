//! 周期性采集调度：把 agent 客户端与入账串成一条定时循环。
//!
//! 顺序是固定的：**先入账 → 再算额度 → 再推送**（C13）。这个模块只做第一步，
//! 额度那两步属于 M2；但顺序已经由结构决定了——调度器不知道配额的存在，
//! 配额只能挂在它后面。
//!
//! **每个节点一条任务**，于是主控侧天然单飞。agent 侧还有一层本地单飞
//! （README §4.2），两层都要：主控重启、或将来 M4 的手动采集端点，
//! 都可能让同一节点同时出现两条在途请求。
//!
//! 自适应频率（§4.5 的提频触发：池将尽 / 需求偏高 / 冷节点探测）**属于 M2**——
//! 那三条判据全都要读额度池。这里只把**机制**做出来（目标周期与下限、
//! 失败退避），触发条件留给 M2 接上。

use std::sync::Arc;
use std::time::Duration;

use time::OffsetDateTime;
use tokio::sync::watch;

use crate::agent::AgentClient;
use crate::ledger::settle::{self, RejectReason, SettleOutcome};
use crate::store::Store;

#[derive(Debug, Clone)]
pub struct SchedulePolicy {
    /// 目标采集周期。
    pub target: Duration,
    /// 提频下限。M2 接上自适应频率之后才会真的用到。
    pub minimum: Duration,
    /// 失败退避上限。
    pub max_backoff: Duration,
    /// 节点时钟偏移容忍上限（C27）。
    pub max_clock_skew_secs: i64,
}

impl SchedulePolicy {
    pub fn from_config(collect: &crate::config::CollectConfig) -> Self {
        SchedulePolicy {
            target: Duration::from_secs(collect.interval_secs as u64),
            minimum: Duration::from_secs(collect.min_interval_secs as u64),
            // 退避上限取目标周期的 8 倍：再长就不如说「这个节点已经失联」，
            // 而那该由告警说，不该由一个越退越久的循环隐式表达。
            max_backoff: Duration::from_secs(collect.interval_secs as u64 * 8),
            max_clock_skew_secs: collect.max_clock_skew_secs,
        }
    }

    /// 按这次结果推进退避状态并算出下次等待时长。
    pub fn next_wait(&self, outcome: &Tick, backoff: &mut Duration) -> Duration {
        if outcome.should_back_off() {
            *backoff = (*backoff * 2).min(self.max_backoff);
        } else {
            *backoff = self.target;
        }
        *backoff
    }
}

/// 一次采集循环的结果。
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Tick {
    /// 入账成功。可能一次结算了多份积压批次。
    Applied { settled: usize, ledger_rows: usize },
    /// 前置条件没满足（多半是 runtime 没批准）。批次留在 `pending`。
    Deferred(RejectReason),
    /// 整份拒绝，批次已烧掉。
    Rejected(RejectReason),
    /// **可重试且不得入账**（C7）：429、连接被重置、超时。
    Retryable(String),
    /// 上游非 200 且不可重试：拒绝入账，但也不是我们这边的错。
    NotAccountable { upstream_status: Option<u16>, agent_status: u16 },
    /// envelope 都认不出来，只进限量安全日志，没落库。
    Unidentifiable,
}

impl Tick {
    /// 这次是否应当退避。
    ///
    /// 退避只对传输类失败生效。整份拒绝**不退避**：那是节点在正常回应、
    /// 只是内容不可入账，退避会把告警的节奏也拖慢。
    pub fn should_back_off(&self) -> bool {
        matches!(self, Tick::Retryable(_) | Tick::NotAccountable { .. } | Tick::Unidentifiable)
    }

    /// 把这次结果按分级记进日志。
    ///
    /// 提出来是为了让下发那一层（`quota::service`）复用同一条循环骨架，
    /// 而不是抄一份——抄一份的代价是两处的退避规则会慢慢分家。
    pub fn log(&self, node_id: &str) {
        match self {
            Tick::Applied { settled, ledger_rows } => {
                tracing::debug!(node_id, settled, ledger_rows, "入账完成");
            }
            Tick::Deferred(reason) => tracing::warn!(node_id, "暂不结算：{reason}"),
            Tick::Rejected(reason) => tracing::warn!(node_id, "整份拒绝：{reason}"),
            Tick::Retryable(detail) => tracing::warn!(node_id, detail, "可重试失败，不入账"),
            Tick::NotAccountable { upstream_status, agent_status } => {
                tracing::warn!(node_id, ?upstream_status, agent_status, "上游非 200，拒绝入账");
            }
            Tick::Unidentifiable => tracing::warn!(node_id, "响应无法识别 envelope"),
        }
    }
}

pub struct NodeCollector {
    node_id: String,
    client: AgentClient,
    policy: SchedulePolicy,
    /// 这台节点在审计树里的子目录。`None` 表示没配 `[audit]`。
    ///
    /// 采集器要它只为一件事：`audit_dropped` 为真时往那里追加一条旁路记录。
    /// 那一位粘滞到 plus 重启、而 `snapshot_batches` 不存它，日志一转就没了。
    audit_dir: Option<std::path::PathBuf>,
}

impl NodeCollector {
    pub fn new(node_id: impl Into<String>, client: AgentClient, policy: SchedulePolicy) -> Self {
        NodeCollector { node_id: node_id.into(), client, policy, audit_dir: None }
    }

    /// 配了 `[audit]` 时挂上这台节点的镜像目录。
    pub fn with_audit_dir(mut self, dir: Option<std::path::PathBuf>) -> Self {
        self.audit_dir = dir;
        self
    }

    pub fn node_id(&self) -> &str {
        &self.node_id
    }

    /// 下发那一层要走同一条连接。
    ///
    /// 暴露一个引用，而不是让这个模块知道配额的存在——顺序仍由结构固定：
    /// 拿得到 client 的人必须先持有 collector，也就必须先入账。
    pub fn client(&self) -> &AgentClient {
        &self.client
    }

    pub fn policy(&self) -> &SchedulePolicy {
        &self.policy
    }

    /// 把 `audit_dropped` 记进审计树。每个 `(node, runtime)` 只记一次。
    ///
    /// **失败不影响入账**：这是一条旁路记录，它写不进去是审计链路的问题，
    /// 而计费链路与审计链路完全独立（C24）。让它失败连带毁掉一次已经完成的
    /// 结算，正好把那条独立性反过来。
    fn note_audit_dropped(&self, runtime_id: &str) {
        let Some(dir) = self.audit_dir.as_ref() else { return };
        let at = OffsetDateTime::now_utc()
            .format(&time::format_description::well_known::Rfc3339)
            .unwrap_or_default();
        match crate::audit::health::note_dropped(dir, &self.node_id, runtime_id, &at) {
            // 只在**第一次**记的时候告警。每 60 秒一条同样的告警会把它自己淹掉，
            // 而这一位粘滞到重启，所以后续每一次采集都会再看到它。
            Ok(true) => tracing::warn!(
                node_id = %self.node_id, runtime_id,
                "audit_dropped：从此刻到这个 runtime 结束为止，这台节点的审计都不完整"
            ),
            Ok(false) => {}
            Err(error) => {
                tracing::warn!(node_id = %self.node_id, error = %error, "写审计缺口记录失败")
            }
        }
    }

    /// 把这台节点上**已批准 runtime 的积压**排空。不按收据。
    ///
    /// 下面那个收据驱动的循环只结算**收据里那个 runtime**，所以它排的积压
    /// 隐含一个前提：批准的时候 runtime 还活着。节点重启换了 `runtime_id` 之后，
    /// 旧段永远不会再产生收据，它的 pending 批次就没有任何驱动源了
    /// （见 `settle::drain_backlog`）。这一段补的就是那条缝。
    ///
    /// 返回 `(结算批次数, 账本行数)`，由 [`NodeCollector::tick`] 计进 [`Tick::Applied`]——
    /// `settled` 的含义一直是「这一轮结算了几份，**含积压**」，不是「这次采到几份」。
    ///
    /// **失败只告警，不改变这次 tick 的结果**：它补的是历史窗口，
    /// 让它连带毁掉一次正常采集是本末倒置。
    async fn drain_backlog(&self, store: &Store) -> (usize, usize) {
        let drained = match settle::drain_backlog(store, &self.node_id, true).await {
            Ok(drained) => drained,
            Err(error) => {
                tracing::error!(node_id = %self.node_id, error = %error, "排空积压失败");
                return (0, 0);
            }
        };
        let mut settled = 0usize;
        let mut ledger_rows = 0usize;
        for runtime in drained {
            if runtime.audit_dropped {
                self.note_audit_dropped(&runtime.runtime_id);
            }
            for (batch_pk, reason) in &runtime.rejected {
                tracing::warn!(
                    node_id = %self.node_id, runtime_id = %runtime.runtime_id, batch_pk,
                    "排空积压时整份拒绝：{reason}"
                );
            }
            if let Some(reason) = &runtime.deferred {
                // 走到这里说明批准状态在两次查询之间变了——单子是按 approved 选的。
                tracing::warn!(
                    node_id = %self.node_id, runtime_id = %runtime.runtime_id,
                    "排空积压时暂不结算：{reason}"
                );
            }
            if runtime.is_noop() {
                continue;
            }
            settled += runtime.applied + runtime.superseded;
            ledger_rows += runtime.ledger_rows;
            tracing::info!(
                node_id = %self.node_id,
                runtime_id = %runtime.runtime_id,
                settled = runtime.applied,
                superseded = runtime.superseded,
                ledger_rows = runtime.ledger_rows,
                bytes = %runtime.bytes,
                "排空了一段积压（该 runtime 可能早已不再发快照）"
            );
        }
        (settled, ledger_rows)
    }

    /// 一次采集 + 入账。可单独调用，便于测试与将来的手动采集端点。
    pub async fn tick(&self, store: &Store) -> Tick {
        // **先排空不按收据的积压，再取快照。**
        //
        // 放在前面不是随手排的：这一段覆盖的批次属于**不会再产生收据**的 runtime，
        // 跟在下面那个循环后面就要同时赌两件事——这次取快照成功、且当前 runtime
        // 已批准。而那两件恰恰是它要补的缺（节点失联、或重启后的新 runtime 还没批，
        // 两种情形下 `tick` 都会在到达那个循环之前就返回）。
        //
        // 排空的数目计进下面的 `Tick::Applied`：`settled` 的含义是「这一轮结算了
        // 几份，**含积压**」，从来不是「这次采到几份」。取快照失败时这一次的数目
        // 只进日志——那几个分支没有能承载它的 `Tick` 变体，而硬塞一个 `Applied`
        // 会把「这次没采到」说成采到了。
        let (mut settled, mut ledger_rows) = self.drain_backlog(store).await;

        let response = match self.client.snapshot().await {
            Ok(response) => response,
            Err(error) => {
                // 传输层失败一律「可重试且不得入账」——**绝不当成空快照**。
                return Tick::Retryable(error.to_string());
            }
        };

        if !response.upstream_ok() {
            if response.retryable() {
                return Tick::Retryable(format!(
                    "agent={} upstream={:?}",
                    response.agent_status, response.upstream_status
                ));
            }
            return Tick::NotAccountable {
                upstream_status: response.upstream_status,
                agent_status: response.agent_status,
            };
        }

        // `collected_at` 取 agent 签名里的时刻：它进 HMAC 的 canonical 编码，链路上改不动。
        let received_at = OffsetDateTime::now_utc();
        let collected_at = OffsetDateTime::from_unix_timestamp(response.agent_timestamp as i64)
            .unwrap_or(received_at);

        let receipt = match settle::receive(
            store,
            &self.node_id,
            &response.body,
            collected_at,
            received_at,
            self.policy.max_clock_skew_secs,
        )
        .await
        {
            Ok(Some(receipt)) => receipt,
            Ok(None) => return Tick::Unidentifiable,
            Err(error) => {
                // 同号不同摘要这类契约违反落在这里。它不是传输问题，退避没用，
                // 但也不能当成成功——交给告警。
                tracing::error!(node_id = %self.node_id, error = %error, "接收失败");
                return Tick::Retryable(error.to_string());
            }
        };

        // **把积压排空**：一次 tick 可能要结算不止一份。
        // 常见来源是「先收到、后批准」——批准之前攒下的批次都还在 pending。
        loop {
            match settle::settle_next(store, &self.node_id, &receipt.runtime_id).await {
                Ok(SettleOutcome::Applied {
                    ledger_rows: rows,
                    sequence,
                    sequence_gap,
                    audit_dropped,
                    ..
                }) => {
                    settled += 1;
                    ledger_rows += rows;
                    if let Some(gap) = sequence_gap {
                        tracing::warn!(node_id = %self.node_id, sequence, gap, "sequence 跳号");
                    }
                    if audit_dropped {
                        self.note_audit_dropped(&receipt.runtime_id);
                    }
                }
                Ok(SettleOutcome::Superseded { .. }) => settled += 1,
                Ok(SettleOutcome::Nothing) => break,
                Ok(SettleOutcome::Deferred { reason }) => return Tick::Deferred(reason),
                Ok(SettleOutcome::Rejected { reason, .. }) => return Tick::Rejected(reason),
                Err(error) => {
                    tracing::error!(node_id = %self.node_id, error = %error, "结算失败");
                    return Tick::Retryable(error.to_string());
                }
            }
        }
        Tick::Applied { settled, ledger_rows }
    }

    /// 定时循环。收到停止信号即退出。
    ///
    /// 这是**只采集**的形态。要把配额挂在后面，用 `quota::service::QuotaService`——
    /// 它包住这个结构体而不是改它。
    pub async fn run(self, store: Arc<Store>, mut shutdown: watch::Receiver<bool>) {
        let mut backoff = self.policy.target;
        loop {
            let outcome = self.tick(&store).await;
            outcome.log(&self.node_id);
            let wait = self.policy.next_wait(&outcome, &mut backoff);

            tokio::select! {
                _ = tokio::time::sleep(wait) => {}
                _ = shutdown.changed() => {
                    if *shutdown.borrow() {
                        tracing::info!(node_id = %self.node_id, "收到停止信号，退出采集循环");
                        return;
                    }
                }
            }
        }
    }
}

/// 四项判据（README §1 验收定义）。长跑时必须全为 0。
///
/// 从**库里**统计而不是从进程内计数器：计数器会随重启清零，
/// 而长跑的结论要跨重启成立。
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub struct AcceptanceCriteria {
    /// 负增量。
    pub counter_regression: i64,
    /// 未知 runtime。
    pub unknown_runtime: i64,
    /// 重复 / 回退 sequence。
    pub stale_sequence: i64,
    /// unhealthy 入账。
    pub unhealthy_accounted: i64,
}

impl AcceptanceCriteria {
    pub fn all_zero(&self) -> bool {
        self.counter_regression == 0
            && self.unknown_runtime == 0
            && self.stale_sequence == 0
            && self.unhealthy_accounted == 0
    }
}

/// 按库里的批次回执统计四项判据。
///
/// 注意 `unhealthy_accounted` 统计的是「**不可入账的快照被入账了**」——
/// 它应当恒为 0，因为被拒的快照状态是 `rejected` 而不是 `applied`。
/// 统计「被拒了多少次」没有意义：节点本来就可能报 unhealthy，
/// 判据要问的是主控有没有把它记进账。
pub async fn acceptance_criteria(store: &Store) -> crate::error::Result<AcceptanceCriteria> {
    Ok(snapshot_alert_facts(store).await?.criteria)
}

/// 告警页共用的批次统计，一次读取状态、异常与时钟回落。
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub struct SnapshotAlertFacts {
    pub criteria: AcceptanceCriteria,
    pub rejected_batches: i64,
    pub time_quality_fallback: i64,
}

pub async fn snapshot_alert_facts(store: &Store) -> crate::error::Result<SnapshotAlertFacts> {
    use sqlx::Row;
    // 两次读取共用一个 WAL 快照，不占用写事务。
    let mut txn = store.readers().begin().await?;
    let row = sqlx::query(
        "SELECT \
         count(CASE WHEN status = 'applied' AND reject_reason LIKE '%计数器倒退%' THEN 1 END), \
         count(CASE WHEN status = 'applied' AND runtime_pk IS NULL THEN 1 END), \
         count(CASE WHEN status = 'applied' AND reject_reason IS NOT NULL THEN 1 END), \
         count(CASE WHEN status = 'rejected' THEN 1 END), \
         count(CASE WHEN time_quality = 'fallback' THEN 1 END) \
         FROM snapshot_batches",
    )
    .fetch_one(&mut *txn)
    .await?;
    // 先只扫覆盖 (node_id, runtime_id, sequence) 的唯一索引。正常库没有重复键，
    // 因而无需为每个批次回表读 status；即使约束损坏，也仍统计真实的 applied 重复数。
    let duplicates = sqlx::query(
        "WITH duplicate_keys AS MATERIALIZED ( \
           SELECT node_id, runtime_id, sequence FROM snapshot_batches \
           GROUP BY node_id, runtime_id, sequence HAVING count(*) > 1 \
         ) \
         SELECT coalesce(sum(max(0, ( \
           SELECT count(*) FROM snapshot_batches b \
           WHERE b.node_id = d.node_id AND b.runtime_id = d.runtime_id \
             AND b.sequence = d.sequence AND b.status = 'applied' \
         ) - 1)), 0) FROM duplicate_keys d",
    )
    .fetch_one(&mut *txn)
    .await?;
    let facts = SnapshotAlertFacts {
        criteria: AcceptanceCriteria {
            counter_regression: row.get(0),
            unknown_runtime: row.get(1),
            stale_sequence: duplicates.get(0),
            unhealthy_accounted: row.get(2),
        },
        rejected_batches: row.get(3),
        time_quality_fallback: row.get(4),
    };
    txn.commit().await?;
    Ok(facts)
}
