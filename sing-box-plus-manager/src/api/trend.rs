//! 趋势查询（README §6、§4.11）。
//!
//! SQLite 先按小时聚合定宽 u64 的 6 + 7 + 7 位整数段，再在 Rust 中 checked
//! 恢复四向 u128；不把完整字节值 CAST 为 INTEGER/REAL，也不逐行传输账本。
//! 聚合与无损解码复用 `store::aggregate`，空桶仍由本模块补齐。
//!
//! **小时桶直接用账本里已经持久化的 `hour_bucket`**，不在查询时重算。
//! 重算等于给同一批数据留两套归桶规则，重放时会落进另一个桶（§6）。

use std::collections::{BTreeMap, VecDeque};

use axum::extract::{Query, State};
use axum::response::IntoResponse;
use axum::Json;
use serde::Deserialize;
use serde_json::{json, Value};
use sqlx::Row;
use time::{Duration, OffsetDateTime};

use super::error::{ApiCode, ApiError, ApiResult};
use super::session::Subject;
use super::AppState;
use crate::store::aggregate::{read_u64_sum, sum_u64_sql};
use crate::store::codec::U128Text;

/// 小时粒度的范围上限。
///
/// 31 天 × 24 = 744 个点，已经超过任何图表能有意义显示的密度；
/// 再往上只是让一次请求扫更多账本行。**上限在 API 层强制**，
/// 不指望前端的下拉框只有三个选项——下拉框不是边界。
const MAX_HOURS: i64 = 31 * 24;

#[derive(Deserialize)]
pub struct TrendQuery {
    /// `24h` / `7d` / `30d`，或直接给小时数。
    range: Option<String>,
    /// `hour`（本轮实现）或 `day`（需要 IANA 时区库，见下）。
    grain: Option<String>,
    /// 只看某个节点；缺省是全部节点。
    node_id: Option<String>,
}

fn hours_of(range: &str) -> Option<i64> {
    match range {
        "24h" => Some(24),
        "7d" => Some(7 * 24),
        "30d" => Some(30 * 24),
        other => other.strip_suffix('h').and_then(|n| n.parse().ok()),
    }
}

/// 四向合计的一个时间桶。
#[derive(Default, Clone, Copy)]
struct Bucket {
    tcp_up: U128Text,
    tcp_down: U128Text,
    udp_up: U128Text,
    udp_down: U128Text,
}

impl Bucket {
    fn from_row(row: &sqlx::sqlite::SqliteRow) -> ApiResult<Self> {
        // 每个方向占三个整数段；四向保持独立，不通过一个总量反推。
        Ok(Self {
            tcp_up: read_u64_sum(row, 1)?,
            tcp_down: read_u64_sum(row, 4)?,
            udp_up: read_u64_sum(row, 7)?,
            udp_down: read_u64_sum(row, 10)?,
        })
    }

    fn total(&self) -> ApiResult<U128Text> {
        let mut sum = U128Text::new(0);
        for part in [self.tcp_up, self.tcp_down, self.udp_up, self.udp_down] {
            sum = sum.checked_add(part).map_err(ApiError::from)?;
        }
        Ok(sum)
    }
}

// 最多 16 个筛选项，每项只保留最近 31 天的完成小时。键长度也有界：
// 超长 node_id 仍按原 API 查询，只是不缓存，避免输入字符串撑大常驻内存。
const CACHE_SCOPES: usize = 16;
const CACHE_NODE_BYTES: usize = 256;

type Versions = BTreeMap<String, i64>;
type Buckets = BTreeMap<String, Bucket>;

struct CachedBucket {
    version: i64,
    value: Bucket,
}

struct CachedScope {
    node_id: Option<Box<str>>,
    buckets: BTreeMap<String, CachedBucket>,
}

/// 只属于一份 AppState；不同库、不同 router 实例不会共享查询结果。
/// 锁只保护下面的内存操作，不在持锁期间执行 SQL 或等待网络。
#[derive(Default)]
pub(crate) struct TrendCache {
    scopes: VecDeque<CachedScope>,
}

impl TrendCache {
    fn prune(&mut self, earliest: &str, end: &str) {
        for scope in &mut self.scopes {
            scope.buckets.retain(|hour, _| hour.as_str() >= earliest && hour.as_str() < end);
        }
        self.scopes.retain(|scope| !scope.buckets.is_empty());
    }

    fn accepts(node_id: Option<&str>) -> bool {
        node_id.is_none_or(|id| id.len() <= CACHE_NODE_BYTES)
    }

    fn lookup(
        &mut self,
        node_id: Option<&str>,
        requested: &Buckets,
        versions: &Versions,
        earliest: &str,
        end: &str,
    ) -> Buckets {
        self.prune(earliest, end);
        let mut hits = Buckets::new();
        if !Self::accepts(node_id) {
            return hits;
        }
        let Some(index) = self.scopes.iter().position(|scope| scope.node_id.as_deref() == node_id)
        else {
            return hits;
        };
        let mut scope = self.scopes.remove(index).expect("位置来自同一个队列");
        for hour in requested.keys() {
            let Some(version) = versions.get(hour) else {
                // 无版本的历史/手工数据不可缓存；移除旧项以免版本删除后从 1 重建时复用。
                scope.buckets.remove(hour);
                continue;
            };
            if let Some(cached) = scope.buckets.get(hour).filter(|value| value.version == *version)
            {
                hits.insert(hour.clone(), cached.value);
            }
        }
        self.scopes.push_back(scope);
        hits
    }

    fn put(
        &mut self,
        node_id: Option<&str>,
        computed: &Buckets,
        versions: &Versions,
        earliest: &str,
        end: &str,
    ) {
        self.prune(earliest, end);
        if !Self::accepts(node_id) {
            return;
        }
        let mut scope = self
            .scopes
            .iter()
            .position(|scope| scope.node_id.as_deref() == node_id)
            .and_then(|index| self.scopes.remove(index))
            .unwrap_or_else(|| CachedScope {
                node_id: node_id.map(Into::into),
                buckets: BTreeMap::new(),
            });
        for (hour, value) in computed {
            let Some(version) = versions.get(hour) else { continue };
            if hour.as_str() < earliest || hour.as_str() >= end {
                continue;
            }
            if scope.buckets.get(hour).is_none_or(|cached| cached.version <= *version) {
                scope
                    .buckets
                    .insert(hour.clone(), CachedBucket { version: *version, value: *value });
            }
        }
        while scope.buckets.len() > MAX_HOURS as usize {
            scope.buckets.pop_first();
        }
        if !scope.buckets.is_empty() {
            self.scopes.push_back(scope);
        }
        while self.scopes.len() > CACHE_SCOPES {
            self.scopes.pop_front();
        }
    }
}

pub async fn usage_trend(
    State(state): State<AppState>,
    subject: Subject,
    Query(query): Query<TrendQuery>,
) -> ApiResult<impl IntoResponse> {
    subject.require_admin()?;

    let grain = query.grain.as_deref().unwrap_or("hour");
    if grain == "day" {
        // 日桶要按**持久化展示时区的日历日**算，不能写成「起点 + 24 小时」
        // （夏令时与跨月会错，§6）。做对需要一份 IANA 时区库，
        // 那是一条会改变依赖面的决定，不在本轮里悄悄做掉。
        return Err(ApiError::new(ApiCode::AuditNotEnabled, "日粒度尚未启用").with_detail(json!({
            "reason": "日桶须按持久化展示时区的日历日计算，需引入 IANA 时区库",
            "workaround": "小时粒度已覆盖 24h / 7d / 30d 三个范围"
        })));
    }
    if grain != "hour" {
        return Err(ApiError::new(ApiCode::InvalidRequest, "grain 只支持 hour / day")
            .with_detail(json!({ "grain": grain })));
    }

    let range = query.range.as_deref().unwrap_or("24h");
    let Some(hours) = hours_of(range) else {
        return Err(ApiError::new(ApiCode::InvalidRequest, "range 只支持 24h / 7d / 30d")
            .with_detail(json!({ "range": range })));
    };
    if hours <= 0 || hours > MAX_HOURS {
        return Err(ApiError::new(ApiCode::InvalidRequest, "小时粒度范围上限为 31 天")
            .with_detail(json!({ "requested_hours": hours, "max_hours": MAX_HOURS })));
    }

    let now = OffsetDateTime::now_utc();
    // 半开区间 [start, end)：end 是**当前小时的整点**，当前这个未走完的小时不进图，
    // 否则最后一根柱子永远在长，看起来像流量在掉。
    let end = crate::ledger::bucket::hour_bucket(now);
    let start = end - Duration::hours(hours);
    let (start_key, end_key) = (hour_key(start), hour_key(end));

    let earliest = hour_key(end - Duration::hours(MAX_HOURS));
    let mut buckets: Buckets =
        (0..hours).map(|i| (hour_key(start + Duration::hours(i)), Bucket::default())).collect();

    // 版本和缺失桶必须来自同一只读快照。结算在同一写事务里追加账本并递增
    // rollup_jobs.version，因此不能把两次普通池查询拼成一个“看起来一致”的缓存。
    let mut txn =
        state.store.readers().begin().await.map_err(|e| ApiError::internal(e.to_string()))?;
    let version_rows = sqlx::query(
        "SELECT hour_bucket, version FROM rollup_jobs WHERE hour_bucket >= ? AND hour_bucket < ?",
    )
    .bind(&start_key)
    .bind(&end_key)
    .fetch_all(&mut *txn)
    .await
    .map_err(|e| ApiError::internal(e.to_string()))?;
    let versions: Versions = version_rows.iter().map(|row| (row.get(0), row.get(1))).collect();
    let hits = state.trend_cache.lock().await.lookup(
        query.node_id.as_deref(),
        &buckets,
        &versions,
        &earliest,
        &end_key,
    );
    let mut missing: Buckets = buckets
        .keys()
        .filter(|hour| !hits.contains_key(*hour))
        .map(|hour| (hour.clone(), Bucket::default()))
        .collect();
    buckets.extend(hits);

    if !missing.is_empty() {
        let sums = [
            "l.tcp_uplink_bytes",
            "l.tcp_downlink_bytes",
            "l.udp_uplink_bytes",
            "l.udp_downlink_bytes",
        ]
        .into_iter()
        .map(sum_u64_sql)
        .collect::<Vec<_>>()
        .join(", ");
        // 全冷请求保持连续范围扫描；部分失效用一次 IN 查询，最多 744 个绑定，
        // 不逐桶往返，也不重扫已经命中的历史。
        let cold = missing.len() == buckets.len();
        let time_filter = if cold {
            "l.hour_bucket >= ? AND l.hour_bucket < ?".to_string()
        } else {
            format!("l.hour_bucket IN ({})", vec!["?"; missing.len()].join(", "))
        };
        let node_filter = if query.node_id.is_some() {
            "AND l.runtime_identity_id IN \
             (SELECT ri.runtime_identity_id FROM runtime_identities ri \
              JOIN node_runtimes nr ON nr.runtime_pk = ri.runtime_pk WHERE nr.node_id = ?)"
        } else {
            ""
        };
        let sql = format!(
            "SELECT l.hour_bucket, {sums} FROM usage_ledger l \
             WHERE {time_filter} {node_filter} GROUP BY l.hour_bucket"
        );
        let mut select = sqlx::query(&sql);
        if cold {
            select = select.bind(&start_key).bind(&end_key);
        } else {
            for hour in missing.keys() {
                select = select.bind(hour);
            }
        }
        if let Some(node_id) = query.node_id.as_deref() {
            select = select.bind(node_id);
        }
        let rows =
            select.fetch_all(&mut *txn).await.map_err(|e| ApiError::internal(e.to_string()))?;
        for row in &rows {
            let key: String = row.get(0);
            if let Some(bucket) = missing.get_mut(&key) {
                *bucket = Bucket::from_row(row)?;
            }
        }
    }
    txn.commit().await.map_err(|e| ApiError::internal(e.to_string()))?;
    // 只发布完整成功的快照，带上计算时读到的版本；旧请求不能覆盖更新版本。
    if !missing.is_empty() {
        state.trend_cache.lock().await.put(
            query.node_id.as_deref(),
            &missing,
            &versions,
            &earliest,
            &end_key,
        );
        buckets.extend(missing);
    }

    let mut points = Vec::with_capacity(buckets.len());
    for (key, bucket) in &buckets {
        points.push(json!({
            "bucket": key,
            "tcp_uplink_bytes": bucket.tcp_up.to_api_string(),
            "tcp_downlink_bytes": bucket.tcp_down.to_api_string(),
            "udp_uplink_bytes": bucket.udp_up.to_api_string(),
            "udp_downlink_bytes": bucket.udp_down.to_api_string(),
            "total_bytes": bucket.total()?.to_api_string(),
        }));
    }

    Ok(Json(json!({
        "grain": "hour",
        "range": range,
        "start": start_key,
        "end": end_key,
        "node_id": query.node_id,
        // 口径三元组随事实一起回传（§6）：图上的数字是什么口径，不靠口头解释。
        "metric_scope": crate::api::routes::METRIC_SCOPE,
        "traffic_estimated": false,
        "time_bucket_estimated": true,
        "points": points,
        "next_cursor": Value::Null,
    })))
}

/// 桶键**复用结算侧同一对函数**，不在这里另写一份格式化。
///
/// 两份格式化一定会漂移，而漂移的表现是：查询一个桶都匹配不上，
/// 图表画出一条全零的线——看起来像「这段时间没有流量」，
/// 而真相是「键的写法对不上」。这是本轮写第一版时真的踩到的。
fn hour_key(at: OffsetDateTime) -> String {
    crate::ledger::bucket::to_rfc3339(crate::ledger::bucket::hour_bucket(at))
}

#[cfg(test)]
mod cache_tests {
    use super::*;

    #[test]
    fn cache_is_bounded_by_scopes_hours_and_key_bytes() {
        let end = crate::ledger::bucket::hour_bucket(OffsetDateTime::now_utc());
        let end_key = hour_key(end);
        let earliest = hour_key(end - Duration::hours(MAX_HOURS));
        let buckets: Buckets = (1..=MAX_HOURS)
            .map(|hours| (hour_key(end - Duration::hours(hours)), Bucket::default()))
            .collect();
        let versions: Versions = buckets.keys().map(|hour| (hour.clone(), 1)).collect();
        let mut cache = TrendCache::default();
        for index in 0..(CACHE_SCOPES * 2) {
            cache.put(Some(&format!("node-{index}")), &buckets, &versions, &earliest, &end_key);
        }
        assert_eq!(cache.scopes.len(), CACHE_SCOPES);
        assert_eq!(
            cache.scopes.iter().map(|scope| scope.buckets.len()).sum::<usize>(),
            CACHE_SCOPES * MAX_HOURS as usize
        );
        assert!(cache.lookup(Some("node-0"), &buckets, &versions, &earliest, &end_key).is_empty());
        let oversized = "x".repeat(CACHE_NODE_BYTES + 1);
        cache.put(Some(&oversized), &buckets, &versions, &earliest, &end_key);
        assert!(cache
            .lookup(Some(&oversized), &buckets, &versions, &earliest, &end_key)
            .is_empty());
        assert_eq!(cache.scopes.len(), CACHE_SCOPES);
        let later = hour_key(end - Duration::hours(MAX_HOURS - 1));
        cache.prune(&later, &end_key);
        assert!(cache.scopes.iter().all(|scope| !scope.buckets.contains_key(&earliest)));
    }

    #[test]
    fn missing_version_evicts_old_value_and_older_computation_does_not_replace_newer() {
        let end = crate::ledger::bucket::hour_bucket(OffsetDateTime::now_utc());
        let hour = hour_key(end - Duration::hours(1));
        let end_key = hour_key(end);
        let mut cache = TrendCache::default();
        let bucket = |bytes| Bucket { tcp_up: U128Text::new(bytes), ..Bucket::default() };
        let buckets = Buckets::from([(hour.clone(), bucket(20))]);
        let versions = Versions::from([(hour.clone(), 2)]);
        cache.put(None, &buckets, &versions, &hour, &end_key);
        cache.put(
            None,
            &Buckets::from([(hour.clone(), bucket(10))]),
            &Versions::from([(hour.clone(), 1)]),
            &hour,
            &end_key,
        );
        assert_eq!(
            cache.lookup(None, &buckets, &versions, &hour, &end_key)[&hour].tcp_up.get(),
            20
        );
        assert!(cache.lookup(None, &buckets, &Versions::new(), &hour, &end_key).is_empty());
        assert!(cache.lookup(None, &buckets, &versions, &hour, &end_key).is_empty());
    }
}
