//! Protection reads run only when requested. The app never executes a repair
//! command, shell text, or administrator plan supplied by a diagnostic.
#[cfg(any(test, feature = "fixture-preview"))]
pub(crate) mod account;
#[cfg(any(test, feature = "fixture-preview"))]
mod bundled;
pub(crate) mod diagnostics;
pub(crate) mod review;
pub(crate) mod security;
use crate::{
    Desktop, Section,
    data::{Filters, Query, request},
    marks,
    pages::provider,
    settings,
    shell::label,
    theme::Palette,
};
use rune::{El, ScrollSpec, TextStyle, col, el, row, text};
use rune_kit::{Button, ButtonVariant, ControlSize, Kit};
use serde_json::Value;

#[derive(Default)]
pub struct State {
    deeper: bool,
    passed: bool,
    diagnostics: diagnostics::State,
    review: review::State,
    disclosures: std::collections::HashSet<String>,
    copies: std::collections::HashMap<String, bool>,
    #[cfg(any(test, feature = "fixture-preview"))]
    account: account::State,
}

pub fn queries(f: &Filters) -> Vec<Query> {
    match f.state.as_deref() {
        Some("diagnostics") => vec![request("doctor", &["doctor"])],
        Some("review") => vec![request("rule_review", &["checks", "review"])],
        Some("scan") => vec![
            request("status", &["status", "--summary"]),
            request("scan", &["scan"]),
        ],
        _ => vec![request("status", &["status", "--summary"])],
    }
}

pub fn scan_document(values: &[Value]) -> Option<&Value> {
    let (report, events) = values.split_last()?;
    if report.get("event").is_some() || !valid("scan", report) {
        return None;
    }
    events
        .iter()
        .all(|event| {
            event["schema_version"] == 1
                && event["event"] == "step"
                && event["name"].is_string()
                && matches!(event["status"].as_str(), Some("running" | "ok"))
        })
        .then_some(report)
}

fn list(value: &Value) -> &[Value] {
    value.as_array().map(Vec::as_slice).unwrap_or_default()
}
fn word(value: &Value) -> &str {
    value.as_str().unwrap_or_default()
}
fn count(value: &Value) -> u64 {
    value.as_u64().unwrap_or_default()
}
fn document<'a>(s: &'a Desktop, key: &str) -> &'a Value {
    s.docs.get(key).unwrap_or(&Value::Null)
}

fn valid_scan(doc: &Value) -> bool {
    let scope = &doc["scope"];
    let totals = &doc["summary"];
    let (Some(findings), Some(skips)) = (doc["findings"].as_array(), doc["skips"].as_array())
    else {
        return false;
    };
    let Some(severities) = totals["severity_counts"].as_object() else {
        return false;
    };
    let severity_total = severities.iter().try_fold(0u64, |n, (key, v)| {
        if !matches!(
            key.as_str(),
            "critical" | "high" | "medium" | "low" | "info"
        ) {
            return None;
        }
        n.checked_add(v.as_u64()?)
    });
    if severity_total != totals["findings"].as_u64()
        || !findings.iter().all(|f| {
            matches!(
                word(&f["kind"]),
                "hook-command"
                    | "mcp-launch-command"
                    | "instruction"
                    | "skill"
                    | "project-source"
                    | "mcp-tool-definition"
            ) && f["locations"].is_array()
                && f["category"].is_string()
                && severities
                    .get(word(&f["severity"]))
                    .is_some_and(|v| count(v) > 0)
        })
    {
        return false;
    }
    let gaps = [
        "skipped",
        "unavailable",
        "truncated",
        "findings_omitted",
        "skips_omitted",
        "strings_truncated",
    ];
    if !gaps.iter().all(|field| totals[*field].is_u64())
        || !totals["scanned"].is_u64()
        || !totals["discovered"].is_u64()
        || !totals["findings"].is_u64()
        || !scope["roots_omitted"].is_u64()
        || !scope["regexp2_exhausted"].is_boolean()
        || !rows_say(&doc["not_covered"], |row| {
            row["provider"].is_string() && row["surface"].is_string()
        })
        || !rows_say(&doc["incomplete_kinds"], Value::is_string)
        || count(&totals["scanned"]) > count(&totals["discovered"])
        || !doc["providers"].is_array()
        || chrono::DateTime::parse_from_rfc3339(word(&doc["scanned_at"])).is_err()
        || count(&totals["findings"]).checked_sub(count(&totals["findings_omitted"]))
            != Some(findings.len() as u64)
        || count(&totals["skipped"]).checked_sub(count(&totals["skips_omitted"]))
            != Some(skips.len() as u64)
        || !findings
            .iter()
            .all(|f| f["title"].is_string() && f["kind"].is_string() && f["severity"].is_string())
    {
        return false;
    }
    let partial = gaps.iter().any(|key| count(&totals[*key]) > 0)
        || count(&totals["unknown_severities"]) > 0
        || count(&scope["roots_omitted"]) > 0
        || scope["regexp2_exhausted"] == true;
    if partial {
        return doc["outcome"] == "partial" && scope["coverage"] == "partial";
    }
    doc["outcome"] == "complete"
        && totals["scanned"] == totals["discovered"]
        && list(&doc["incomplete_kinds"]).is_empty()
        && scope["coverage"]
            == if totals["scanned"] == 0 {
                "none"
            } else {
                "complete"
            }
        && findings
            .iter()
            .all(|f| f["truncated"] == false && f["unavailable"] == false)
        && list(&doc["providers"])
            .iter()
            .all(|p| p["evidence_unknown"] != true && p["scanned"] == p["discovered"])
}

fn valid_review(doc: &Value) -> bool {
    let (Some(rows), Some(items), Some(reasons)) = (
        doc["rows"].as_array(),
        doc["items"].as_array(),
        doc["miss_reasons"].as_object(),
    ) else {
        return false;
    };
    let row_id = |v: &Value| {
        v.as_str().is_some_and(|id| {
            !id.is_empty()
                && id.len() <= 128
                && id
                    .bytes()
                    .all(|c| c.is_ascii_alphanumeric() || b"._-".contains(&c))
        })
    };
    rows.iter().all(|r| {
        let (Some(yes), Some(no)) = (r["agreed"].as_u64(), r["disagreed"].as_u64()) else {
            return false;
        };
        let Some(total) = yes.checked_add(no) else {
            return false;
        };
        row_id(&r["row_id"])
            && r["missed"].is_u64()
            && if total == 0 {
                r["agreement_rate"].is_null()
            } else {
                r["agreement_rate"].as_f64() == Some(yes as f64 / total as f64)
            }
    }) && items.len() <= 100
        && doc["total_items"]
            .as_u64()
            .is_some_and(|n| n >= items.len() as u64)
        && reasons.values().all(Value::is_u64)
        && items.iter().all(|item| {
            let id = word(&item["decision_id"]);
            row_id(&item["row_id"])
                && id.len() == 26
                && id
                    .bytes()
                    .all(|c| c.is_ascii_uppercase() || b"234567".contains(&c))
                && chrono::DateTime::parse_from_rfc3339(word(&item["at"])).is_ok()
                && matches!(
                    (word(&item["action"]), word(&item["jev"])),
                    ("allow" | "record", "risk") | ("hold" | "warn" | "deny", "safe")
                )
        })
}

pub fn valid(name: &str, doc: &Value) -> bool {
    doc["schema_version"] == 1
        && match name {
            "rule_review" => valid_review(doc),
            "scan" => valid_scan(doc),
            "doctor" => doc["findings"].as_array().is_some_and(|rows| {
                rows.iter().all(|r| {
                    r["id"].is_string()
                        && r["severity"].is_string()
                        && r["summary"].is_string()
                        && r.get("fix").is_none_or(Value::is_object)
                })
            }),
            _ => false,
        }
}

fn scores(doc: &Value) -> (u64, u64) {
    list(&doc["rows"])
        .iter()
        .fold((0u64, 0u64), |(scored, missed), r| {
            (
                scored
                    .saturating_add(count(&r["agreed"]))
                    .saturating_add(count(&r["disagreed"])),
                missed.saturating_add(count(&r["missed"])),
            )
        })
}

/// Whether a list an older CLI leaves out is missing or holds only such rows.
fn rows_say(rows: &Value, ok: impl Fn(&Value) -> bool) -> bool {
    rows.is_null() || rows.as_array().is_some_and(|rows| rows.iter().all(ok))
}

fn area(scan: &Value, kinds: &[&str]) -> String {
    let count = list(&scan["findings"])
        .iter()
        .filter(|f| kinds.contains(&word(&f["kind"])))
        .count();
    if count > 0 {
        return format!("{count} to review");
    }
    // An older CLI does not say which kinds something was missed for.
    let missed = scan["incomplete_kinds"].as_array();
    let missed = missed.is_none_or(|all| all.iter().any(|kind| kinds.contains(&word(kind))));
    match word(&scan["scope"]["coverage"]) {
        "partial" if missed => "Partly checked",
        "complete" | "partial" if scan["summary"]["scanned"] != 0 => "Checked",
        "complete" | "partial" | "none" => "Nothing to check",
        _ => "Not run yet",
    }
    .into()
}
/// Whether an agent's hooks wait for an administrator, to be locked or updated.
pub(crate) fn hooks_wait(tool: &Value) -> bool {
    tool["governed"] == true
        && (tool["hooks_state"] == "needs_migration" || tool["hooks_outdated"] == true)
}
fn badge(governed: bool, waits: bool, lifecycle: Option<&str>) -> &'static str {
    if !governed {
        return "Off";
    }
    match lifecycle {
        Some("paused") => "Paused",
        Some("preparing" | "pausing" | "resuming") => "Changing…",
        _ if waits => "Needs attention",
        _ => "Checks on",
    }
}
fn facts(s: &Desktop, tool: &Value, device: &str) -> String {
    if tool["governed"] != true {
        return if tool["installed"] == true {
            "Not connected"
        } else {
            "Not installed"
        }
        .into();
    }
    let mut facts: Vec<String> = lock_note(tool, device).into_iter().collect();
    facts.extend(Some(seen(s, tool)).filter(|seen| !seen.is_empty()));
    facts.join(" · ")
}
/// Where an agent's hooks are, when that asks something of the developer.
fn lock_note(tool: &Value, device: &str) -> Option<String> {
    if tool["governed"] != true {
        return None;
    }
    if tool["hooks_outdated"] == true {
        return Some(format!(
            "If Catalyst stops working, {} still runs actions unchecked. To update the checks, confirm it’s you, then enter an administrator password.",
            provider(word(&tool["provider"]))
        ));
    }
    match word(&tool["hooks_state"]) {
        "needs_migration" => Some("Not locked. Locking the checks so agents can’t turn them off needs an administrator password once. Catalyst keeps checking until then.".into()),
        "user_level" => Some(format!("Not locked. {} has no administrator-owned settings on this {device}, so its hooks are in your own settings.", provider(word(&tool["provider"])))),
        _ => None,
    }
}
/// What Catalyst has seen of an agent, on one line.
fn seen(s: &Desktop, tool: &Value) -> String {
    let mut facts: Vec<String> = Vec::new();
    if tool["hooks_state"] == "managed" {
        facts.push("Locked".into());
    }
    let coverage = &tool["coverage"];
    if coverage["schema_version"] == 1 {
        let stamp = word(&coverage["hooks"]["observed_at"]);
        if chrono::DateTime::parse_from_rfc3339(stamp).is_ok() {
            facts.push(format!(
                "Last seen {}",
                crate::history::time(s, stamp, true)
            ));
        }
        if coverage["goal"]["state"] == "observed" {
            match word(&coverage["goal"]["mode"]) {
                "notify" => facts.push("Goal checks: Warn".into()),
                "block" => facts.push("Goal checks: Block".into()),
                "off" => facts.push("Goal checks: Off".into()),
                _ => {}
            }
        }
        if coverage["outcomes"]["state"] == "unreported" {
            facts.push("Catalyst can’t see what this agent’s actions returned".into())
        }
    }
    facts.join(" · ")
}
fn action(k: &Kit, title: &str, f: impl Fn(&mut Desktop) + 'static) -> El {
    crate::theme::secondary_button(k, title, |button| button.on_press(f))
}
fn title(p: Palette, name: &str) -> El {
    text(name.to_owned())
        .font(TextStyle::new(16., 600.).lh(24.).mono())
        .color(p.foreground)
        .role("heading")
}
fn card(p: Palette, name: &str, control: Option<El>) -> El {
    let mut header = row()
        .w_full()
        .px(24.)
        .py(16.)
        .items_start()
        .child(title(p, name).grow(1.));
    if let Some(control) = control {
        header = header.child(control)
    }
    col()
        .w_full()
        .role("region")
        .label(name)
        .radius(12.)
        .border(1., p.border)
        .border_layout()
        .fill(p.card)
        .box_shadow(rune::Shadow {
            y: 1.,
            blur: 2.,
            spread: -1.,
            color: rune::Color::BLACK.alpha(0.10),
            ..Default::default()
        })
        .shadow(1., 3., rune::Color::BLACK.alpha(0.10))
        .child(header)
}
fn line(p: Palette) -> El {
    el().w_full().h(1.).fill(p.border)
}
/// A row whose control stands level with its first line, not its middle.
fn top_item(p: Palette, name: &str, summary: &str, controls: El) -> El {
    setting(p, name, summary_line(summary, p), None, controls, false)
}
fn item(p: Palette, name: &str, summary: &str, icon: Option<El>, controls: El) -> El {
    setting(p, name, summary_line(summary, p), icon, controls, true)
}
fn summary_line(summary: &str, p: Palette) -> Vec<El> {
    if summary.is_empty() {
        return Vec::new();
    }
    vec![detail(summary, p).wrap()]
}
/// A muted line under a row's name.
fn detail(words: &str, p: Palette) -> El {
    text(words.to_owned())
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(p.muted)
        .max_w(560.)
}
fn setting(
    p: Palette,
    name: &str,
    notes: Vec<El>,
    icon: Option<El>,
    controls: El,
    centred: bool,
) -> El {
    let body = row().w_full().px(24.).py(16.).gap(16.);
    let mut body = if centred {
        body.items_center()
    } else {
        body.items_start()
    };
    if let Some(icon) = icon {
        body = body.child(icon)
    }
    let mut words = col().grow(1.).min_w(0.).shrink().child(
        text(name.to_owned())
            .font(TextStyle::new(14., 500.).lh(20.))
            .color(p.foreground)
            .wrap(),
    );
    for (i, note) in notes.into_iter().enumerate() {
        words = words.child(if i == 0 { note.mt(2.) } else { note });
    }
    col()
        .w_full()
        .child(line(p))
        .child(body.child(words).child(controls))
}
fn pill(p: Palette, caption: &str) -> El {
    let (fg, bg, edge) = match caption {
        "Critical" | "High" => (p.danger.fg, p.danger.bg, p.danger.border),
        "Checking" => (p.info.fg, p.info.bg, p.info.border),
        "Medium" | "Incomplete" => (p.warning.fg, p.warning.bg, p.warning.border),
        "Complete" | "Checks on" | "Checked" | "Passed" => {
            (p.success.fg, p.success.bg, p.success.border)
        }
        "Paused" | "Changing…" | "Needs attention" | "Partly checked" | "Worth a look" => {
            (p.warning.fg, p.warning.bg, p.warning.border)
        }
        c if c.ends_with(" to review") => (p.warning.fg, p.warning.bg, p.warning.border),
        _ => (p.neutral.fg, p.neutral.bg, p.neutral.border),
    };
    row()
        .items_center()
        .h(24.)
        .px(9.)
        .radius(12.)
        .fill(bg)
        .border(1., edge)
        .child(label(caption, 12., 500., fg))
}

fn open(s: &mut Desktop, route: Option<&str>) {
    s.filters.state = route.map(str::to_owned);
    s.agents.passed = false;
    s.agents.diagnostics = Default::default();
    s.agents.review.reset();
    s.agents.deeper = false;
    s.agents.disclosures.clear();
    s.agents.copies.clear();
    s.refresh()
}
fn settings_for(s: &mut Desktop, id: &str) {
    s.go(Section::Settings);
    if s.nav.current() == Section::Settings {
        settings::request_tab(s, id)
    }
}
fn manage(s: &mut Desktop) {
    let tools = list(&document(s, "status")["tools"]);
    let id = tools
        .iter()
        .find(|t| t["selected"] == true)
        .or_else(|| tools.iter().find(|t| t["governed"] == true))
        .and_then(|t| t["provider"].as_str())
        .unwrap_or_default()
        .to_owned();
    settings_for(s, &id)
}

fn agents(s: &Desktop, p: Palette, k: &Kit, device: &str, mut page: El) -> El {
    let status = document(s, "status");
    let lifecycle = status["protection_lifecycle"].as_str();
    if lifecycle.is_some_and(|phase| phase != "paused") {
        page = page.child(card(p, "Catalyst is updating", None).child(item(
            p,
            "Wait for it to finish, or open Settings › General to check progress.",
            "",
            None,
            action(k, "Settings", |s| settings_for(s, "")),
        )));
    }
    let reasons = list(&status["health_reasons"]);
    if !reasons.is_empty() {
        let mut attention = card(p, "Needs attention", None);
        for reason in reasons {
            attention = attention.child(item(
                p,
                word(&reason["summary"]),
                "",
                None,
                action(k, "Open diagnostics", |s| open(s, Some("diagnostics"))),
            ));
        }
        page = page.child(attention);
    }
    if let Some((title, words, button)) = crate::owner::protect::engine_card(s, k) {
        let service = card(p, "Catalyst background service", None);
        page = page.child(service.child(item(p, title, &words, None, button.unwrap_or_else(el))));
    }
    if let Some(why) = crate::owner::protect::protect_error(s) {
        page = page.child(crate::shell::error_note(why.to_owned(), p, k));
    }
    let mut tools = card(p, "Agents", None).key("agent-list");
    let mut shown = false;
    for bundled in [true, false] {
        for t in list(&status["tools"]) {
            if bundled != matches!(word(&t["runtime_source"]), "bundled" | "external-verified") {
                continue;
            }
            if !bundled && t["installed"] != true && t["governed"] != true && t["selected"] != true
            {
                continue;
            }
            let Some(id) = t["provider"].as_str() else {
                continue;
            };
            shown = true;
            #[cfg(any(test, feature = "fixture-preview"))]
            if bundled && crate::setup::bundled::managed(s) {
                tools = tools.child(bundled::row_view(s, t, p, k, device));
                continue;
            }
            let state = badge(t["governed"] == true, hooks_wait(t), lifecycle);
            let mut buttons = row().items_center().gap(8.).child(pill(p, state));
            if hooks_wait(t) {
                let title = if t["hooks_outdated"] == true {
                    "Update checks"
                } else {
                    "Lock Catalyst’s checks"
                };
                buttons = buttons.child(
                    if s.owner.connected() {
                        let agent = id.to_owned();
                        Button::new(title)
                            .control_size(ControlSize::Small)
                            .disabled(crate::owner::protect::protecting(s))
                            .on_press(move |s: &mut Desktop| {
                                crate::owner::protect::protect(s, &agent)
                            })
                            .build(k)
                    } else {
                        Button::new(title)
                            .control_size(ControlSize::Small)
                            .disabled(true)
                            .build(k)
                            .help(s.why_off("This needs the signed administrator service."))
                    }
                    .key(format!("lock-{id}")),
                );
            }
            if (t["installed"] == true || bundled) && t["governed"] != true {
                let agent = id.to_owned();
                let owns = s.owner.connected();
                let off = s.guest || owns && crate::owner::protect::protecting(s);
                let button = crate::theme::secondary_button(k, "Set up", |b| {
                    b.disabled(off).on_press(move |s: &mut Desktop| {
                        // An agent Catalyst downloads is signed in there first.
                        if owns && s.scope == crate::startup::Route::Ready {
                            crate::owner::protect::protect(s, &agent)
                        } else {
                            s.enter_setup()
                        }
                    })
                });
                let button = if s.guest {
                    button.help(s.why_off(""))
                } else {
                    button
                };
                buttons = buttons.child(button.key(format!("setup-{id}")));
            }
            if t["selected"] == true {
                let target = id.to_owned();
                buttons = buttons.child(
                    action(k, "Settings", move |s| settings_for(s, &target))
                        .key(format!("settings-{id}")),
                );
            }
            let lock = lock_note(t, device);
            let mut summary = if lock.is_some() {
                seen(s, t)
            } else {
                facts(s, t, device)
            };
            if bundled {
                if let Some(version) = t["runtime_version"].as_str() {
                    summary = format!("{version} · {summary}")
                }
                if t["sign_in"] == "signed_out" {
                    summary.push_str(" · Signed out")
                }
            }
            let notes: Vec<El> = [
                Some(detail(&summary, p).truncate()),
                lock.map(|words| detail(&words, p).wrap()),
            ]
            .into_iter()
            .flatten()
            .collect();
            tools = tools.child(setting(
                p,
                provider(id),
                notes,
                Some(marks::mark(id, k.dark)),
                buttons,
                true,
            ));
        }
    }
    if !shown {
        tools = tools.child(item(
            p,
            &format!("No agents found on this {device} yet"),
            "",
            None,
            el(),
        ))
    }
    page.child(tools)
}

pub fn view(s: &Desktop, p: Palette, k: &Kit, width: f32) -> El {
    let route = s.filters.state.as_deref();
    let device = if s.windows { "PC" } else { "Mac" };
    let name = match route {
        Some("diagnostics") => "Diagnostics",
        Some("review") => "Rule review",
        _ => "Agents",
    };
    let gutter = crate::shell::page_gutter(s, width);
    let mut header = row()
        .key("page-header")
        .w_full()
        .h(52.)
        .items_center()
        .gap(12.)
        .px(gutter);
    if matches!(route, Some("review" | "diagnostics")) {
        header = header.gap(12.).ml(-8.).child(
            row()
                .size(32., 32.)
                .key("agents-back")
                .label("Back")
                .role("button")
                .focusable(true)
                .press_on_return()
                .center()
                .radius(8.)
                .hover_fill(p.hover)
                .focus_ring(2., 0., p.ring)
                .on_press(|s: &mut Desktop| open(s, None))
                .child(crate::branding::lucide("chevron-left", 18., p.muted)),
        )
    }
    header = header.child(title(p, name).grow(1.));
    let waiting = s.loading && !crate::data::shows(Section::Agents, &s.filters, &s.docs);
    if name == "Agents" && !waiting && s.error.is_none() {
        header = header.child(action(k, "Manage agents", manage).key("manage-agents"))
    }
    let page = col()
        .w_full()
        .grow(1.)
        .shrink()
        .min_h(0.)
        .key(match route {
            Some("review") => "agents-review-scroll",
            Some("diagnostics") => "agents-doctor-scroll",
            _ => "agents-scroll",
        })
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .px(gutter)
        .py(24.)
        .gap(24.);
    let body = if s.error.is_some() {
        let message = match route {
            Some("diagnostics") => "Couldn’t run diagnostics",
            Some("review") => "Couldn’t load rule review",
            Some("scan") => "The check didn’t finish. Try again.",
            _ => "Couldn’t load agents",
        };
        page.child(label(message, 14., 500., p.danger.fg).role("alert"))
            .child(action(k, "Try again", Desktop::refresh))
    } else if waiting {
        page.child(
            label(
                match route {
                    Some("diagnostics" | "scan") => format!("Checking this {device}…"),
                    Some("review") => "Reading local decisions…".into(),
                    _ => "Loading agents…".into(),
                },
                14.,
                400.,
                p.muted,
            )
            .role("status"),
        )
    } else {
        match route{
            Some("diagnostics")=>diagnostics::view(s,p,k,page),
            Some("review")=>review::view(s,p,k,page),
            _=>agents(s,p,k,device,page).child(security::view(s,p,k,device,width).key("agents-scan"))
                .child(card(p,"Rule review",None).child(item(p,"Compare recent decisions with Jev","See where Jev disagreed, and mark a rule wrong if it stopped something it shouldn’t have.",None,action(k,"Open rule review",|s|open(s,Some("review"))).key("agent-review"))))
                .child(card(p,"Diagnostics",None).key("agents-diagnostics").child(item(p,"Check Catalyst itself",&format!("Runs Catalyst’s own checks on this {device} and says how to fix what fails."),None,action(k,"Open diagnostics",|s|open(s,Some("diagnostics"))).key("agent-doctor"))))
        }
    };
    col()
        .w_full()
        .h_full()
        .child(header)
        .child(line(p))
        .child(body.child(crate::shell::page_end(24.)))
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;
    const FINDINGS: &str =
        include_str!("../../desktop/src/cli/__fixtures__/scan__findings.json.golden");
    const REVIEW: &str =
        include_str!("../../desktop/src/cli/__fixtures__/checks__review.json.golden");

    #[test]
    fn additional_checks_require_a_deliberate_selection() {
        let mut filters = Filters::default();
        assert_eq!(queries(&filters).len(), 1);
        assert_eq!(queries(&filters)[0].args, ["status", "--summary"]);
        for (key, args) in [
            ("diagnostics", &["doctor"][..]),
            ("review", &["checks", "review"][..]),
            ("scan", &["scan"][..]),
        ] {
            filters.state = Some(key.into());
            let requests = queries(&filters);
            assert_eq!(requests.last().unwrap().args, args);
            for request in requests {
                let cmd = rune_argv::validate(&request.args).unwrap();
                assert!(!cmd.mutating);
                assert!(!rune_argv::cancellable(&cmd));
            }
        }
    }

    #[test]
    fn scan_requires_one_final_document_after_progress() {
        let report: Value = serde_json::from_str(FINDINGS).unwrap();
        let step = json!({"schema_version":1,"event":"step","name":"complete","status":"ok"});
        assert_eq!(
            scan_document(&[step.clone(), report.clone()]),
            Some(&report)
        );
        assert_eq!(scan_document(std::slice::from_ref(&report)), Some(&report));
        assert!(scan_document(&[report.clone(), step.clone()]).is_none());
        assert!(scan_document(&[step]).is_none());
        assert!(scan_document(&[report.clone(), report.clone()]).is_none());
        assert!(scan_document(&[json!({"schema_version":1,"event":"error"}), report]).is_none());
    }

    #[test]
    fn incomplete_checks_never_claim_full_coverage() {
        for (raw, expected) in [
            (FINDINGS, "1 to review"),
            (
                include_str!("../../desktop/src/cli/__fixtures__/scan__partial.json.golden"),
                "Partly checked",
            ),
            (
                include_str!("../../desktop/src/cli/__fixtures__/scan__no-providers.json.golden"),
                "Nothing to check",
            ),
            (
                include_str!("../../desktop/src/cli/__fixtures__/scan__clean.json.golden"),
                "Checked",
            ),
        ] {
            let mut scan: Value = serde_json::from_str(raw).unwrap();
            assert!(valid("scan", &scan));
            let partial = scan["scope"]["coverage"] == "partial";
            let kinds: &[&str] = if expected == "Partly checked" {
                &["mcp-launch-command"]
            } else {
                &["instruction", "skill"]
            };
            assert_eq!(area(&scan, kinds), expected);
            if partial && scan["summary"]["findings"] == 0 {
                // Only what something was missed for is partly checked.
                assert_eq!(area(&scan, &["instruction", "skill"]), "Checked");
                let mut other = scan.clone();
                other["incomplete_kinds"] = Value::Null;
                assert!(valid("scan", &other));
                assert_eq!(area(&other, &["instruction", "skill"]), "Partly checked");
                other["not_covered"] = json!([{"provider":"muse"}]);
                assert!(!valid("scan", &other));
            }
            let mut invalid = scan.clone();
            invalid["summary"]["severity_counts"]["critical"] = json!(42);
            assert!(!valid("scan", &invalid));
            scan["summary"]["findings"] = json!(45);
            assert!(!valid("scan", &scan));
        }
    }

    #[test]
    fn review_must_not_hide_missing_scores() {
        let mut report: Value = serde_json::from_str(REVIEW).unwrap();
        assert!(valid("rule_review", &report));
        assert_eq!(scores(&report), (2, 1));
        report["rows"][0]["agreement_rate"] = json!(1.0);
        assert!(!valid("rule_review", &report));
    }

    #[test]
    fn lifecycle_and_waiting_hooks_override_normal_badges() {
        for (governed, waits, lifecycle, expected) in [
            (false, false, None, "Off"),
            (true, false, None, "Checks on"),
            (true, true, None, "Needs attention"),
            (true, false, Some("paused"), "Paused"),
            (true, false, Some("resuming"), "Changing…"),
        ] {
            assert_eq!(badge(governed, waits, lifecycle), expected)
        }
    }

    #[test]
    fn checks_from_an_older_version_offer_their_update() {
        let mut s = Desktop::default();
        s.go(Section::Agents);
        s.loading = false;
        let tool = json!({"provider":"codex","installed":true,"selected":true,"governed":true,
            "hooks_state":"managed","hooks_outdated":true});
        assert_eq!(
            crate::pages::agent_indicator(&json!({"tools":[tool]})),
            Some((false, "Codex needs attention".into()))
        );
        s.docs.insert("status", json!({"tools":[tool]}));
        let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
        rt.frame(0.);
        let names: Vec<_> = rt.elements().into_iter().filter_map(|e| e.label).collect();
        assert!(
            names.iter().any(|name| name == "Update checks"),
            "{names:?}"
        );
        let note = lock_note(&tool, "Mac").unwrap();
        assert!(
            note.contains("Codex still runs actions unchecked"),
            "{note}"
        );
    }

    #[test]
    #[ignore = "requires exported browser documents from parity/export-fixtures.mjs"]
    fn browser_agent_tiles_match_geometry_and_manage_opens_first_selected() {
        let path = std::env::var_os("RUNE_DOCUMENTS").unwrap();
        let docs: Value = serde_json::from_slice(&std::fs::read(path).unwrap()).unwrap();
        for dark in [false, true] {
            let mut s = Desktop::default();
            s.go(Section::Agents);
            s.loading = false;
            s.docs.insert("status", docs["status"].clone());
            let mut rt = rune::Runtime::new(
                s,
                |s, cx| {
                    view(
                        s,
                        Palette::new(cx.system_dark()),
                        &crate::theme::kit(cx.system_dark()),
                        960.,
                    )
                },
                (736., 680.),
                rune::Env::new(dark, 1.),
            );
            rt.frame(0.);
            let bounds = |key: &str| rt.presented(key).unwrap().0;
            assert_eq!(bounds("agent-list"), [32., 77., 672., 277.]);
            assert_eq!(bounds("security-check")[1], 378.);
            assert_eq!(bounds("settings-claude-code")[1], 155.);
            assert_eq!(bounds("settings-codex")[1], 228.);
            assert_eq!(bounds("setup-muse")[1], 301.);
            let (x, y) = rt.find("manage-agents").unwrap();
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            rt.frame(1. / 60.);
            assert_eq!(rt.state.nav.current(), Section::Settings);
            assert_eq!(rt.state.settings_tab, "claude-code");
        }
    }
}
