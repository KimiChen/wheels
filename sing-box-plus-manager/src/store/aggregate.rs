//! 对定宽 20 位 u64 文本做无损 SQL 聚合。
//!
//! 完整 u64 不能 CAST 成 SQLite 的有符号 INTEGER。这里把每个值拆成
//! 6 + 7 + 7 位十进制整数段，分别 SUM，再在 Rust 中 checked 乘加恢复 u128。
//! 每个输入段最多 9,999,999，不会在 CAST 时丢位；SUM 全程保持 INTEGER。
//! 若极端行数令某段累计超过 i64，SQLite 返回 integer overflow，调用方必须
//! 传播错误，不能改用 TOTAL / REAL，也不能把失败解释成 0。
//!
//! 只用于具有 U64Text 定宽、数字和范围 CHECK 约束的列；不用于任意文本或
//! 39 位 U128Text。查询条件和 GROUP BY 仍由调用方决定，不改变数据口径。

use sqlx::{sqlite::SqliteRow, Row};

use super::codec::U128Text;
use crate::error::{Error, Result};

/// 生成连续三个结果列。`column` 必须是代码中的受信任列名，不能来自请求参数。
/// 空集合的每段返回整数 0；非空的零值与空集合有同样的数值语义。
pub fn sum_u64_sql(column: &'static str) -> String {
    [(1, 6), (7, 7), (14, 7)]
        .into_iter()
        .map(|(start, width)| {
            format!("COALESCE(SUM(CAST(substr({column}, {start}, {width}) AS INTEGER)), 0)")
        })
        .collect::<Vec<_>>()
        .join(", ")
}

/// 读取 [`sum_u64_sql`] 产生的三个连续整数列，精确恢复总和。
/// 段累计可以超过 10^7：进位由乘加自然保留，不能对各段取模或裁剪。
pub fn read_u64_sum(row: &SqliteRow, start_index: usize) -> Result<U128Text> {
    let mut total = 0_u128;
    for offset in 0..3 {
        let limb: i64 = row.try_get(start_index + offset)?;
        let limb = u128::try_from(limb).map_err(|_| Error::Codec("u64 分段聚合出现负值".into()))?;
        total = total
            .checked_mul(10_000_000)
            .and_then(|value| value.checked_add(limb))
            .ok_or_else(|| Error::Codec("u64 分段聚合恢复 u128 溢出".into()))?;
    }
    Ok(U128Text::new(total))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::store::codec::U64Text;
    use sqlx::{Connection, SqliteConnection};

    #[tokio::test]
    async fn full_u64_values_and_limb_carries_are_exact() {
        let mut conn = SqliteConnection::connect(":memory:").await.unwrap();
        let values = [u64::MAX, u64::MAX, 9_999_999, 1, 10_000_000, 0];
        let inputs = vec!["SELECT ? AS bytes"; values.len()].join(" UNION ALL ");
        let sql = format!("SELECT 'prefix', {} FROM ({inputs})", sum_u64_sql("bytes"));
        let mut query = sqlx::query(&sql);
        for value in values {
            query = query.bind(U64Text::new(value).encode());
        }
        let row = query.fetch_one(&mut conn).await.unwrap();
        assert_eq!(
            read_u64_sum(&row, 1).unwrap().get(),
            values.map(u128::from).iter().sum::<u128>()
        );
    }

    #[tokio::test]
    async fn empty_input_is_zero_and_noninteger_or_negative_limbs_fail() {
        let mut conn = SqliteConnection::connect(":memory:").await.unwrap();
        let sql = format!(
            "SELECT {} FROM (SELECT '00000000000000000000' AS bytes WHERE 0)",
            sum_u64_sql("bytes")
        );
        let row = sqlx::query(&sql).fetch_one(&mut conn).await.unwrap();
        assert_eq!(read_u64_sum(&row, 0).unwrap().get(), 0);
        for sql in ["SELECT 0, -1, 0", "SELECT 0, 0.5, 0"] {
            let row = sqlx::query(sql).fetch_one(&mut conn).await.unwrap();
            assert!(read_u64_sum(&row, 0).is_err(), "{sql}");
        }
    }

    #[tokio::test]
    async fn sqlite_integer_sum_overflow_is_an_error_not_a_float() {
        let mut conn = SqliteConnection::connect(":memory:").await.unwrap();
        let error = sqlx::query(
            "SELECT SUM(value) FROM \
             (SELECT 9223372036854775807 AS value UNION ALL SELECT 1)",
        )
        .fetch_one(&mut conn)
        .await
        .err()
        .expect("SQLite 必须报告整数 SUM 溢出");
        assert!(error.to_string().contains("integer overflow"), "{error}");
    }
}
