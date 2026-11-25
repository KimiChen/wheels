//! 从本机镜像树直接查，不落库。
//!
//! # 文件名只用来缩小候选集，不是授权依据
//!
//! 先按「这个人曾经持有过哪些槽位」算出候选文件名，只读那些文件——否则每次查询
//! 都要读整棵树。但**逐行的完整身份校验一条都不少**（C35 的 [`filter::for_user`]）：
//! 同一个身份名可能在两个入口上分属两人，而那两个入口**共用同一个文件**。
//! 把文件名当授权依据，正好会在那种情况下串号。
//!
//! 候选集同时取自 `identity_routes.user_id` 与 `identity_assignment_events.user_id`：
//! 前者是当前绑定（退役不解绑，所以历史槽位也在里面），后者覆盖「这个槽位换过主人」
//! 那种情况——schema 上归属是写一次不变的，但事件表能表达交接，而漏掉交接前那一段
//! 的症状是「我上个月的记录不见了」，不会有任何东西报错。
//!
//! # 时间范围用的是节点墙钟
//!
//! `ts` 是节点 writer 的写出时刻。节点与主控是两个时钟，所以范围边界上的记录可能
//! 差几秒。这条与 C35 归属时刻那条偏差同源，都记在 [`crate::audit::filter`] 里。

use std::collections::BTreeMap;
use std::path::Path;

use serde::Serialize;

use crate::audit::filter::{self, Filtered};
use crate::audit::health;
use crate::audit::record::{self, AccessRecord, Diagnostic, HostSource};
use crate::error::{Error, Result};
use crate::ledger::bucket;
use crate::store::Store;
use proxy_manager_wire::audit;

/// 允许的时间范围。闭集——任意时长会让「这一页有多贵」变得不可预期。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Range {
    Day,
    Week,
    Month,
}

impl Range {
    pub fn parse(text: &str) -> Option<Range> {
        match text {
            "24h" => Some(Range::Day),
            "7d" => Some(Range::Week),
            "30d" => Some(Range::Month),
            _ => None,
        }
    }

    pub fn as_str(self) -> &'static str {
        match self {
            Range::Day => "24h",
            Range::Week => "7d",
            Range::Month => "30d",
        }
    }

    fn millis(self) -> i64 {
        match self {
            Range::Day => 24 * 3_600_000,
            Range::Week => 7 * 24 * 3_600_000,
            Range::Month => 30 * 24 * 3_600_000,
        }
    }
}

/// 聚合后的一行。**按 (host, port, host_src) 聚合**——`host_src` 进聚合键是刻意的：
/// 同一个域名既有 `sniff` 又有 `fqdn` 时，那两行的可信度不同，合并会把区别抹掉。
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Row {
    pub host: String,
    pub port: u16,
    pub host_src: HostSource,
    pub first_seen: String,
    pub last_seen: String,
    pub count: u64,
    pub up: u64,
    pub down: u64,
}

struct Accumulated {
    host_src: HostSource,
    first_ms: i64,
    last_ms: i64,
    count: u64,
    up: u64,
    down: u64,
}

/// 一个缺口。**不带「丢了 N 条」的估算**，除非节点自己给了 `n`。
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Gap {
    /// `queue_full` / `total_cap` / `audit_dropped`。
    pub kind: String,
    pub node_id: String,
    /// `ev=gap` 才有。
    #[serde(skip_serializing_if = "Option::is_none")]
    pub after_seq: Option<u64>,
    /// 节点给的条数。**可以是 null**——边界不确定时它刻意不合成一个不存在的区间，
    /// 主控也不得把缺号换算成「确定丢失了 N 条」。
    #[serde(skip_serializing_if = "Option::is_none")]
    pub n: Option<u64>,
    /// `audit_dropped` 才有：主控观察到的时刻。
    #[serde(skip_serializing_if = "Option::is_none")]
    pub at: Option<String>,
}

/// 当时生效的排除规则。
///
/// **取自文件里的 `ev=filter` 行，不取自配置**——配置在节点上，主控看不到；
/// 而 `filter` 行记的是**那些记录写下来的当时**真正生效的规则，这正是要说的东西。
///
/// 节点每次打开物理文件都会写一行（新建 / 轮转后 / 重启后），所以同一个时间窗里
/// 可能出现不止一套规则。那时 `consistent` 为假，页面要说「这段时间里规则变过」
/// 而不是挑一套显示——挑哪一套都是在替读者做一个他不知道的选择。
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize)]
pub struct Excluded {
    pub hosts: Vec<String>,
    pub ips: Vec<String>,
    /// 按目的端口排掉的那一类。**必须和上面两项一起说**——
    /// 少说它的后果是：一个看到零条 NTP 的人无从知道那是被排掉了，
    /// 而不是他真的没同步过时间。
    pub ports: Vec<u16>,
    /// 这段时间里读到的全部 `filter` 行是否都是同一套规则。
    pub consistent: bool,
    /// 有没有读到过 `filter` 行。**假不等于「没有排除」**——它也可能是
    /// 「这些记录写下来的时候文件已经打开着」。节点只在**打开文件**时写这一行，
    /// 所以启用排除之后、下一次轮转或重启之前，老文件里不会有它。
    pub observed: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Answer {
    pub enabled: bool,
    pub range: String,
    /// 哪些目标**不记录**。页面必须把它说出来：不说的话，
    /// 一个看到 294 个目标的人会以为那就是他去过的全部地方，而那是一句假话。
    pub excluded: Excluded,
    pub rows: Vec<Row>,
    pub gaps: Vec<Gap>,
    /// `available` / `no_data` / `unavailable`。
    ///
    /// **`no_data` 不等于「没有访问」。** 可能是这个人名下一个槽位都没有、
    /// 也可能是同步还没跑过。页面要说得出这个区别。
    pub archive_state: &'static str,
    /// 返回的记录里最新那一条的时刻。**不是完整覆盖水位**——
    /// 同步是周期性的，它之后的记录可能还在节点上。
    pub latest_available_event_at: Option<String>,
    /// 节点只按大小轮转，不支持按时间轮转，所以可见延迟没有上界保证。
    pub archive_delay_bounded: bool,
    /// 裁剪掉的条数，分门别类。「没有记录」与「有记录但都判不了归属」
    /// 在页面上必须说得出区别。
    pub dropped: Filtered,
    /// 解析不了的行数，以及带了未知键的行数。上游形状漂移的唯一信号。
    pub unparsed: usize,
    pub unexpected_keys: usize,
    /// 页面上那些时刻用的是哪个时区。**页面据此写列头**，不写死——
    /// 写死的话改了配置，界面会继续宣称一个它已经不再使用的时区。
    pub display_timezone: String,
    /// 这个人**在筛选之前**有记录的全部节点，用来填页面上的筛选下拉框。
    ///
    /// **必须是筛选之前的那一份。** 用筛选之后的算，选中某台之后下拉框里
    /// 就只剩那一台了，人再也选不回「全部」——一个把自己锁死的界面。
    pub nodes: Vec<String>,
}

/// 这个人可能持有过的身份名。**取当前绑定与历史事件的并集。**
async fn candidate_identities(store: &Store, user_id: i64) -> Result<Vec<String>> {
    let rows: Vec<(String,)> = sqlx::query_as(
        "SELECT DISTINCT r.identity_name FROM identity_routes r \
         WHERE r.user_id = ? \
         UNION \
         SELECT DISTINCT r.identity_name FROM identity_routes r \
         JOIN identity_assignment_events e ON e.route_id = r.route_id \
         WHERE e.user_id = ? AND e.state = 'assigned'",
    )
    .bind(user_id)
    .bind(user_id)
    .fetch_all(store.readers())
    .await?;
    Ok(rows.into_iter().map(|(name,)| name).collect())
}

type RuleSets = std::collections::BTreeSet<(Vec<String>, Vec<String>, Vec<u16>)>;

#[derive(Default)]
struct Scanned {
    records: Vec<AccessRecord>,
    gaps: Vec<Gap>,
    rule_sets: RuleSets,
    unparsed: usize,
    unexpected_keys: usize,
    readable_nodes: usize,
}

// 文件 I/O 与 JSON 解析不能占住 Tokio worker。最多同时保留两份查询记录集，
// permit 贯穿扫描、归属裁剪和最终聚合；blocking 任务运行时由任务持有，
// HTTP 取消后也不会提前释放，避免旧记录集仍占内存时启动更多扫描。
static FILE_SCANS: tokio::sync::Semaphore = tokio::sync::Semaphore::const_new(2);

fn scan_files(
    root: &Path,
    prefixes: &[String],
    since: i64,
    offset: time::UtcOffset,
) -> Result<Scanned> {
    let mut records: Vec<AccessRecord> = Vec::new();
    let mut gaps: Vec<Gap> = Vec::new();
    // 用集合而不是「记下第一套」：不同文件可能带不同规则，而那件事本身要报出来。
    let mut rule_sets = RuleSets::new();
    let mut unparsed = 0usize;
    let mut unexpected_keys = 0usize;
    let mut readable_nodes = 0usize;

    let entries = match std::fs::read_dir(root) {
        Ok(entries) => entries,
        // 目录不存在 = 同步从没跑过。**这与「没有访问」是两回事**，
        // 所以回 unavailable 而不是一个空的 available。
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(Scanned::default()),
        Err(error) => return Err(Error::Audit(format!("列审计树：{error}"))),
    };

    for entry in entries {
        let entry = entry.map_err(|e| Error::Audit(format!("列审计树条目：{e}")))?;
        if !entry.path().is_dir() {
            continue;
        }
        let node_id = entry.file_name().to_string_lossy().to_string();
        readable_nodes += 1;

        for record_file in std::fs::read_dir(entry.path())
            .map_err(|e| Error::Audit(format!("列 {node_id}：{e}")))?
        {
            let record_file =
                record_file.map_err(|e| Error::Audit(format!("列 {node_id} 条目：{e}")))?;
            let name = record_file.file_name().to_string_lossy().to_string();
            if audit::name_kind(&name).is_none() {
                continue;
            }
            // 缩小候选集：只读这个人可能持有过的身份的文件。
            // **这不是授权**——下面 filter::for_user 会逐行再校验一遍。
            if !prefixes.iter().any(|prefix| name.starts_with(prefix.as_str())) {
                continue;
            }
            let bytes = std::fs::read(record_file.path())
                .map_err(|e| Error::Audit(format!("读 {name}：{e}")))?;
            let parsed = record::parse(&bytes);
            unparsed += parsed.unparsed;
            unexpected_keys += parsed.unexpected_keys;
            records.extend(parsed.access.into_iter().filter(|r| r.ts >= since));
            for diagnostic in parsed.diagnostics {
                // 诊断行**没有四元组**，所以严格说它归属不到人。但它就落在这个身份的
                // 文件里，而文件是按身份分的——把它藏起来的代价是「这段时间的记录
                // 可能不全」这件事没人看得见。显示它，并且不声称它一定是这个人的。
                match diagnostic {
                    Diagnostic::Gap { after, n, reason, .. } => gaps.push(Gap {
                        kind: reason,
                        node_id: node_id.clone(),
                        after_seq: Some(after),
                        n,
                        at: None,
                    }),
                    // 排除规则的留痕。**排序后入集**：名单顺序对节点没有意义
                    // （线性扫描），不排序会把「顺序不同」误报成「规则变过」。
                    Diagnostic::Filter { mut hosts, mut ips, mut ports, .. } => {
                        hosts.sort();
                        ips.sort();
                        ports.sort();
                        // **端口也进这个元组。** 少了它，两行只在 ports 上
                        // 不同的 filter 会塌成一条，于是 `consistent` 报
                        // 「规则没变过」——一个静默的错误答案。
                        rule_sets.insert((hosts, ips, ports));
                    }
                    Diagnostic::Stop { .. } => {}
                }
            }
        }

        for dropped in health::read(&entry.path())? {
            gaps.push(Gap {
                kind: "audit_dropped".into(),
                node_id: node_id.clone(),
                after_seq: None,
                n: None,
                // **缺口的时刻也要换算。** 它是落盘的 UTC 串，而行时刻已经按
                // 展示时区渲染了——不换算的话同一页上两个时刻差 8 小时，
                // 读者会把缺口读到另一个时段去，比整页一致地错更难发现。
                at: Some(restate(&dropped.at, offset)),
            });
        }
    }

    Ok(Scanned { records, gaps, rule_sets, unparsed, unexpected_keys, readable_nodes })
}

/// 查一个人的出站目标明细。
///
/// `subject` 是**数据主体**，不是调用者。管理员按用户查与本人自助查走同一个函数，
/// 只是这个参数的来源不同（C35 明写两者执行同一套过滤规则）。
/// `node` 为 `None` 表示不筛。筛选**在归属裁剪之后**做：
/// 裁剪是安全边界，任何筛选都不该有机会绕过它。
pub async fn access(
    store: &Store,
    root: &Path,
    subject: i64,
    range: Range,
    now_ms: i64,
    node: Option<&str>,
    offset: time::UtcOffset,
) -> Result<Answer> {
    access_with_aliases(store, root, subject, range, now_ms, node, offset, &BTreeMap::new()).await
}

/// Project explicit retired names before applying the unchanged runtime and
/// ownership checks. Never rewrite the source audit evidence on disk.
#[allow(clippy::too_many_arguments)]
pub async fn access_with_aliases(
    store: &Store,
    root: &Path,
    subject: i64,
    range: Range,
    now_ms: i64,
    node: Option<&str>,
    offset: time::UtcOffset,
    aliases: &BTreeMap<String, String>,
) -> Result<Answer> {
    let identities = candidate_identities(store, subject).await?;
    // 前缀是 `access-<b64url>.jsonl`，匹配方式是 `starts_with`——于是它同时命中
    // 活动文件与它的全部归档（`…​.jsonl.<定宽时间戳>`）。
    //
    // **那个 `.jsonl` 不是装饰。** 去掉它，`user0001` 的前缀会命中 `user00010`
    // 的文件（base64url 下 `dXNlcjAwMDE` 是 `dXNlcjAwMDEw` 的前缀）。访问行有 C35
    // 兜底，但**诊断行没有四元组、裁剪不了**——它是按文件收的，于是别人文件里的
    // 缺口会原样显示给你。
    let prefixes: Vec<String> =
        identities.iter().map(|name| audit::active_file_name(name)).collect();

    let permit = FILE_SCANS
        .acquire()
        .await
        .map_err(|error| Error::Audit(format!("等待审计扫描：{error}")))?;
    let root = root.to_path_buf();
    let since = now_ms - range.millis();
    let (mut scanned, permit) = tokio::task::spawn_blocking(move || {
        let scanned = scan_files(&root, &prefixes, since, offset)?;
        Ok::<_, Error>((scanned, permit))
    })
    .await
    .map_err(|error| Error::Audit(format!("审计扫描任务：{error}")))??;

    if scanned.readable_nodes == 0 {
        return Ok(empty(range, "unavailable", offset));
    }

    for record in &mut scanned.records {
        if let Some(current) = aliases.get(&record.node) {
            record.node.clone_from(current);
        }
    }
    for gap in &mut scanned.gaps {
        if let Some(current) = aliases.get(&gap.node_id) {
            gap.node_id.clone_from(current);
        }
    }

    // **裁剪在聚合之前**（C35）。
    let filtered =
        filter::for_user_unordered(store, subject, std::mem::take(&mut scanned.records)).await?;
    let node = node.map(str::to_owned);
    tokio::task::spawn_blocking(move || {
        // 聚合和排序仍持有整份已裁剪记录，直到生成结果才释放并发名额。
        // 请求在此时取消也不影响这个 guard 的生命周期。
        let _permit = permit;
        aggregate_answer(filtered, scanned, range, node.as_deref(), offset)
    })
    .await
    .map_err(|error| Error::Audit(format!("审计聚合任务：{error}")))
}

/// 已完成归属裁剪后的纯 CPU 工作，统一在 blocking 线程执行。
fn aggregate_answer(
    mut filtered: Filtered,
    scanned: Scanned,
    range: Range,
    node: Option<&str>,
    offset: time::UtcOffset,
) -> Answer {
    let Scanned { mut gaps, rule_sets, unparsed, unexpected_keys, .. } = scanned;

    // 下拉框的选项。取的是**裁剪之后、筛选之前**的那一份：
    //   * 裁剪之后 —— 不能列出这个人根本无权看到的节点，那是一次信息泄露；
    //   * 筛选之前 —— 否则选中一台之后选项就只剩它自己（见 `Answer::nodes`）。
    let nodes: Vec<String> = filtered
        .rows
        .iter()
        .map(|record| record.node.as_str())
        .collect::<std::collections::BTreeSet<_>>()
        .into_iter()
        .map(str::to_owned)
        .collect();

    let keep = |name: &str| node.is_none_or(|wanted| wanted == name);
    let mut buckets: BTreeMap<(&str, u16, &'static str), Accumulated> = BTreeMap::new();
    for record in filtered.rows.iter().filter(|record| keep(&record.node)) {
        // 先用整数毫秒聚合，最终每个目标只格式化首末两次。
        // 键借用记录里的域名，命中同一目标时不再逐条复制字符串。
        let row = buckets
            .entry((record.host.as_str(), record.port, record.host_src.as_str()))
            .or_insert_with(|| Accumulated {
                host_src: record.host_src,
                first_ms: record.ts,
                last_ms: record.ts,
                count: 0,
                up: 0,
                down: 0,
            });
        row.count += 1;
        row.up += record.up;
        row.down += record.down;
        row.first_ms = row.first_ms.min(record.ts);
        row.last_ms = row.last_ms.max(record.ts);
    }

    // 缺口也跟着筛。筛到某一台时还显示别台的缺口，读者会把它读成这一台的。
    gaps.retain(|gap| keep(&gap.node_id));

    // 时刻仍按配置的展示时区输出，落盘毫秒和归属裁剪口径不变。
    let format_ms = |ms: i64| {
        bucket::to_rfc3339_at(
            time::OffsetDateTime::from_unix_timestamp_nanos(ms as i128 * 1_000_000)
                .unwrap_or(time::OffsetDateTime::UNIX_EPOCH),
            offset,
        )
    };
    let mut rows: Vec<Row> = buckets
        .into_iter()
        .map(|((host, port, _), row)| Row {
            host: host.to_string(),
            port,
            host_src: row.host_src,
            first_seen: format_ms(row.first_ms),
            last_seen: format_ms(row.last_ms),
            count: row.count,
            up: row.up,
            down: row.down,
        })
        .collect();
    // 次数多的在前；同次数按最近一次访问排。人找「陌生的目标」时，
    // 最有用的排法是「你自己都不记得的那些」，而那通常次数少——
    // 但先给一个稳定且可预期的顺序，筛选交给页面。
    //
    // **本人页不用这个顺序**（2026-09-20）：它要回答的是「我最近访问过哪些」，
    // 所以在前端默认按时刻倒序重排。这里仍然给一个确定的顺序，
    // 因为管理员那一页与任何 API 调用方都还靠它。
    rows.sort_by(|a, b| b.count.cmp(&a.count).then(b.last_seen.cmp(&a.last_seen)));
    let latest = rows.iter().map(|r| r.last_seen.clone()).max();
    let archive_state =
        if rows.is_empty() && filtered.dropped_total() == 0 { "no_data" } else { "available" };

    // 规则不一致时**取并集**：宁可多说几个「不记录」，也不能少说——
    // 少说的那几个正是读者会以为「我没去过」的目标。
    let mut excluded = Excluded { observed: !rule_sets.is_empty(), ..Excluded::default() };
    excluded.consistent = rule_sets.len() <= 1;
    for (hosts, ips, ports) in &rule_sets {
        excluded.hosts.extend(hosts.iter().cloned());
        excluded.ips.extend(ips.iter().cloned());
        excluded.ports.extend(ports.iter().copied());
    }
    excluded.hosts.sort();
    excluded.hosts.dedup();
    excluded.ips.sort();
    excluded.ips.dedup();
    excluded.ports.sort();
    excluded.ports.dedup();

    // 响应里的 dropped 只序列化计数。原始记录在释放 permit 前、仍在 blocking
    // 线程内销毁，避免带回 Tokio worker 析构或在响应生成期间占住整份文件的内存。
    filtered.rows = Vec::new();

    Answer {
        enabled: true,
        range: range.as_str().to_string(),
        excluded,
        rows,
        gaps,
        archive_state,
        latest_available_event_at: latest,
        // 节点不支持按时间轮转，而活动文件是按同步周期增量拉的——
        // 所以延迟由同步周期决定，但**没有上界保证**（一次同步失败就会拖长）。
        archive_delay_bounded: false,
        dropped: filtered,
        unparsed,
        unexpected_keys,
        display_timezone: label(offset),
        nodes,
    }
}

/// 把一个**落盘的** RFC 3339 串按展示时区重新渲染。
///
/// 解析不了就原样返回。缺口记录是旁路诊断信息，为了一个它自己格式不对的
/// 时刻把整次查询判失败，等于让一条诊断记录能遮住它要诊断的那些数据。
fn restate(stored: &str, offset: time::UtcOffset) -> String {
    match bucket::parse_rfc3339(stored) {
        Some(at) => bucket::to_rfc3339_at(at, offset),
        None => stored.to_string(),
    }
}

/// 给人看的时区标签：`UTC` / `UTC+8` / `UTC-5:30`。
///
/// 不直接回 `+08:00`：列头上写「UTC+8」比写「+08:00」少一次心算。
fn label(offset: time::UtcOffset) -> String {
    let (h, m, _) = offset.as_hms();
    match (h, m) {
        (0, 0) => "UTC".to_string(),
        (h, 0) => format!("UTC{h:+}"),
        (h, m) => format!("UTC{h:+}:{:02}", m.abs()),
    }
}

fn empty(range: Range, state: &'static str, offset: time::UtcOffset) -> Answer {
    Answer {
        enabled: true,
        range: range.as_str().to_string(),
        // 读不到任何文件时说不出排除规则——`observed: false`，页面据此闭嘴，
        // 而不是显示一个空名单（那会被读成「什么都记录」）。
        excluded: Excluded::default(),
        rows: Vec::new(),
        gaps: Vec::new(),
        archive_state: state,
        latest_available_event_at: None,
        archive_delay_bounded: false,
        dropped: Filtered::default(),
        // **不是空串。** 页面拿它写列头，空串会让列头变成「时刻（）」——
        // 一个读者说不清是「没配时区」还是「页面坏了」的状态。
        display_timezone: label(offset),
        nodes: Vec::new(),
        unparsed: 0,
        unexpected_keys: 0,
    }
}
