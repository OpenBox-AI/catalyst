use super::Value;
use chrono::NaiveDate;

pub(crate) fn count(n: u64) -> String {
    let digits = n.to_string();
    let mut out = String::new();
    for (i, c) in digits.chars().enumerate() {
        if i > 0 && (digits.len() - i).is_multiple_of(3) {
            out.push(',')
        }
        out.push(c);
    }
    out
}
pub(super) fn dollars(n: u64) -> String {
    if (1..10_000_000).contains(&n) {
        return "<$0.01".into();
    }
    let cents = n / 10_000_000 + u64::from(n % 10_000_000 >= 5_000_000);
    format!("${}.{:02}", count(cents / 100), cents % 100)
}
pub(crate) fn work_cost(v: &Value) -> String {
    match (
        v["priced_units"].as_u64(),
        v["estimated_usd_nanos"].as_u64(),
    ) {
        (Some(1..), Some(n)) => dollars(n),
        _ => "—".into(),
    }
}
pub(super) fn list(v: &Value) -> &[Value] {
    v.as_array().map(Vec::as_slice).unwrap_or_default()
}
pub(super) fn field<'a>(v: &'a Value, k: &str) -> &'a str {
    v[k].as_str().unwrap_or_default()
}
pub(crate) fn group_name(d: &Value, by: &str, key: &str) -> String {
    match (by, key) {
        ("model", "") => "Unknown".into(),
        (_, "") => "Uncategorized".into(),
        ("provider", name) => crate::pages::provider(name).into(),
        ("project", key) => d["projects"][key].as_str().unwrap_or(key).into(),
        ("work_type", "other" | "unknown") => "General".into(),
        ("work_type", "bugfix") => "Bug fix".into(),
        ("work_type", key) => {
            let mut chars = key.chars();
            let mut name = chars.next().unwrap().to_uppercase().to_string();
            name.push_str(chars.as_str());
            name
        }
        _ => key.into(),
    }
}
pub(super) fn bars(d: &Value, by: &str) -> Vec<(String, u64)> {
    let mut indexes = std::collections::HashMap::new();
    let mut rows: Vec<(String, u64)> = vec![];
    for g in list(&d["groups"]) {
        let Some(value) = g["totals"]["estimated_usd_nanos"].as_u64() else {
            continue;
        };
        let name = group_name(d, by, field(g, "key"));
        let entry = indexes.entry(name.clone()).or_insert_with(|| {
            rows.push((name, 0));
            rows.len() - 1
        });
        rows[*entry].1 = rows[*entry].1.saturating_add(value);
    }
    rows.sort_by_key(|v| std::cmp::Reverse(v.1));
    let rest = rows
        .iter()
        .skip(8)
        .fold(0_u64, |n, v| n.saturating_add(v.1));
    rows.truncate(8);
    if rest > 0 {
        rows.push(("Other".into(), rest))
    }
    rows
}
pub(super) fn range_problem(start: &str, end: &str) -> Option<&'static str> {
    if start.is_empty() || end.is_empty() {
        return Some("Choose both dates.");
    }
    let (Ok(a), Ok(b)) = (start.parse::<NaiveDate>(), end.parse::<NaiveDate>()) else {
        return Some("Choose valid dates.");
    };
    match (b - a).num_days() {
        ..0 => Some("Choose an end date on or after the start."),
        366.. => Some("Choose a date range of up to one year."),
        _ => None,
    }
}

/// A share of cost in basis points, shown as a whole percent.
pub(super) fn percent(bp: u64) -> String {
    format!("{}%", bp.saturating_add(50) / 100)
}
pub(super) fn plural(n: u64, one: &str) -> String {
    format!("{} {one}{}", count(n), if n == 1 { "" } else { "s" })
}

/// What re-reading context cost, and its share of the cost Catalyst could split.
pub(super) fn reread(t: &Value) -> Option<(u64, u64)> {
    let n = t["estimated_cache_read_usd_nanos"].as_u64()?;
    let base = t["split_recorded_usd_nanos"]
        .as_u64()
        .filter(|base| *base > 0)?;
    Some((n, ((n as u128 * 10_000) / (base as u128)) as u64))
}
/// What redoing work cost, and its share of the labelled cost.
pub(super) fn rework(effort: &Value) -> Option<(u64, u64)> {
    let share = effort["rework_share_bp"].as_u64()?;
    let nanos = list(&effort["by_activity"])
        .iter()
        .filter(|row| row["key"] == "rework")
        .filter_map(|row| row["totals"]["estimated_usd_nanos"].as_u64())
        .sum();
    Some((nanos, share))
}
/// One tip when one driver dominates. Rework counts only when most of the
/// cost is labelled.
pub(super) fn tip(whole: &Value, effort: &Value) -> Option<&'static str> {
    if reread(whole).is_some_and(|(_, bp)| bp > 5000) {
        return Some("Start a new chat when you switch tasks.");
    }
    let unlabelled = effort["unlabelled_share_bp"].as_u64().unwrap_or(0);
    (unlabelled <= 5000 && rework(effort).is_some_and(|(_, bp)| bp > 2500)).then_some(
        "A lot of this went to redoing work; a clearer first prompt or plan usually helps.",
    )
}

/// 1.2M, 84K, 999: a token count read at a glance.
fn compact(n: u64) -> String {
    let scaled = |unit: u64, name: &str| {
        let tenths = (n as u128 * 10 + unit as u128 / 2) / unit as u128;
        if n / unit >= 10 {
            format!("{}{name}", (n + unit / 2) / unit)
        } else if tenths.is_multiple_of(10) {
            format!("{}{name}", tenths / 10)
        } else {
            format!("{}.{}{name}", tenths / 10, tenths % 10)
        }
    };
    match n {
        1_000_000.. => scaled(1_000_000, "M"),
        1_000.. => scaled(1_000, "K"),
        _ => n.to_string(),
    }
}
/// "2.1M in · 186K out · 96M cache". Cache is context read back plus written.
pub(super) fn token_line(tokens: &Value) -> String {
    let get = |key: &str| tokens[key].as_u64();
    let cache = match (get("cache_read"), get("cache_write")) {
        (None, None) => None,
        (read, write) => Some(read.unwrap_or(0) + write.unwrap_or(0)),
    };
    [
        (get("input"), "in"),
        (get("output"), "out"),
        (cache, "cache"),
    ]
    .into_iter()
    .filter_map(|(n, name)| Some(format!("{} {name}", compact(n?))))
    .collect::<Vec<_>>()
    .join(" · ")
}

fn local_day(stamp: &str) -> Option<String> {
    let time = chrono::DateTime::parse_from_rfc3339(stamp).ok()?;
    Some(
        time.with_timezone(&chrono::Local)
            .format("%b %-d")
            .to_string(),
    )
}
pub(super) fn day(stamp: &str) -> String {
    local_day(stamp).unwrap_or_else(|| "—".into())
}
/// "Dec 21–24", or "Nov 30 – Dec 2" across months.
pub(super) fn day_range(from: &str, to: &str) -> String {
    let start = day(from);
    let end = local_day(to).unwrap_or_else(|| start.clone());
    match (start.split_once(' '), end.split_once(' ')) {
        _ if start == end => start,
        (Some((a, _)), Some((b, last))) if a == b => format!("{start}–{last}"),
        _ => format!("{start} – {end}"),
    }
}
/// "Nov 17" from a downloaded price list's version, llm-prices-YYYYMMDD-…
pub(super) fn price_day(version: &str) -> Option<String> {
    let (digits, _) = version.strip_prefix("llm-prices-")?.split_once('-')?;
    let date = NaiveDate::parse_from_str(digits, "%Y%m%d").ok()?;
    (digits.len() == 8).then(|| date.format("%b %-d").to_string())
}

pub(crate) fn ratio(t: &Value, baseline: &Value) -> Option<String> {
    let tenths = tenths(t, baseline)?;
    let mut value = if tenths.is_multiple_of(10) {
        format!("{}×", tenths / 10)
    } else {
        format!("{}.{}×", tenths / 10, tenths % 10)
    };
    if t["unpriced_units"].as_u64().unwrap_or(0) > 0 {
        value += " · priced so far"
    }
    Some(value)
}
fn tenths(t: &Value, baseline: &Value) -> Option<u128> {
    if t["priced_units"].as_u64()? == 0 {
        return None;
    }
    let base = baseline["median_usd_nanos"]
        .as_u64()
        .filter(|base| *base > 0)? as u128;
    Some((t["estimated_usd_nanos"].as_u64()? as u128 * 10 + base / 2) / base)
}
/// Where a cost sits against the typical task. A partial cost is a floor, so
/// it can read as far above typical but never as within it. No band is an error.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum Band {
    Within,
    Plain,
    Far,
}
pub(super) fn band(t: &Value, baseline: &Value) -> Band {
    match tenths(t, baseline) {
        Some(..=10) if t["unpriced_units"].as_u64().unwrap_or(0) == 0 => Band::Within,
        Some(21..) => Band::Far,
        _ => Band::Plain,
    }
}
/// "your typical refactor: $11.50 (the median of 9 similar tasks)".
pub(super) fn typical(baseline: &Value) -> String {
    let kind = match field(baseline, "work_type") {
        "feature" => "feature",
        "bugfix" => "bug fix",
        "docs" => "docs task",
        "style" => "style change",
        "refactor" => "refactor",
        "test" => "test task",
        _ => "task",
    };
    format!(
        "your typical {kind}: {} (the median of {} similar tasks)",
        dollars(baseline["median_usd_nanos"].as_u64().unwrap_or(0)),
        baseline["tasks"].as_u64().unwrap_or(0)
    )
}

/// Priced cost by activity, in the order work happens: name, cost and share.
pub(super) fn activities(effort: &Value) -> Vec<(&'static str, u64, u64)> {
    let table = list(&effort["by_activity"]);
    let amount = |row: &Value| row["totals"]["estimated_usd_nanos"].as_u64().unwrap_or(0);
    let total: u128 = table.iter().map(|r| amount(r) as u128).sum();
    if total == 0 {
        return vec![];
    }
    [
        ("investigate", "Investigating"),
        ("implement", "Building"),
        ("test", "Testing"),
        ("document", "Documenting"),
        ("review", "Reviewing"),
        ("rework", "Reworking"),
        ("unlabelled", "Unlabeled"),
    ]
    .into_iter()
    .filter_map(|(key, label)| {
        let n = table
            .iter()
            .filter(|r| r["key"] == key)
            .fold(0_u64, |sum, r| sum.saturating_add(amount(r)));
        let bp = (n as u128 * 10_000 + total / 2) / total;
        (n > 0).then_some((label, n, bp as u64))
    })
    .collect()
}
