//! Read-only Settings panes. Render named metadata only and keep access
//! decisions, cleanup actions and credentials outside the view.
use chrono::{DateTime, Utc};
use serde_json::Value;

#[derive(Default)]
pub struct State {
    ended: bool,
    review: Option<(String, String)>,
    more: Option<String>,
    ask: Option<actions::Ask>,
    form: Option<account::Form>,
    /// What the CLI said a storage action would do, with the token that applies it.
    preview: Option<Value>,
    notice: Option<String>,
    picker: Option<&'static str>,
    /// The Vault request whose answer was sent last.
    answering: Option<String>,
    #[cfg(any(test, feature = "fixture-preview"))]
    pub fixture_now: Option<i64>,
}

fn field<'a>(v: &'a Value, k: &str) -> &'a str {
    v[k].as_str().unwrap_or("")
}
fn num(v: &Value, k: &str) -> u64 {
    v[k].as_u64().unwrap_or(0)
}
fn list(v: &Value) -> Vec<&Value> {
    match v {
        Value::Object(m) => m.values().collect(),
        Value::Array(a) => a.iter().collect(),
        _ => vec![],
    }
}
fn agent(name: &str) -> &str {
    match name {
        "claude" | "claude-code" => "Claude Code",
        "codex" => "Codex",
        "muse" => "Muse Code",
        "you" => "You",
        "gemini" => "Gemini CLI",
        "cursor" => "Cursor",
        name => name,
    }
}
fn basename(path: &str) -> &str {
    path.rsplit(['/', '\\'])
        .find(|s| !s.is_empty())
        .unwrap_or(path)
}
fn bytes(n: u64) -> String {
    if n < 1000 {
        return format!("{n} {}", if n == 1 { "byte" } else { "bytes" });
    }
    let mut value = n as f64;
    for unit in ["KB", "MB", "GB", "TB"] {
        value /= 1000.;
        if value < 1000. || unit == "TB" {
            return if value >= 100. {
                format!("{} {unit}", value.round())
            } else {
                format!("{value:.1} {unit}")
            };
        }
    }
    unreachable!()
}
fn gb(v: &Value) -> String {
    v.as_f64()
        // Halves round up, as they do in the reference's `toFixed`.
        .map(|mb| format!("{:.1} GB", (mb.max(0.) / 1024. * 10.).round() / 10.))
        .unwrap_or_else(|| "Unavailable".into())
}
fn timestamp(v: &Value) -> Option<i64> {
    Some(
        DateTime::parse_from_rfc3339(v.as_str()?)
            .ok()?
            .timestamp_millis(),
    )
}
fn live(grant: &Value, now: i64) -> bool {
    grant["ended"].is_null() && timestamp(&grant["expires"]).is_some_and(|t| t > now)
}
fn team_account(account: &Value) -> bool {
    account["team"].is_object()
}

fn account_info(account: &Value) -> &'static str {
    match field(account, "kind") {
        "password" => "Login",
        "github" => "GitHub App",
        "aws" => "AWS",
        "apikey" => "API key",
        _ => "Account",
    }
}

fn holdings(doc: &Value) -> Vec<(&Value, Option<&Value>)> {
    use std::cmp::Reverse;
    let mut sessions = list(&doc["sessions"]);
    sessions.retain(|s| s["ended_at"].is_null());
    sessions.sort_by_key(|s| Reverse(num(s, "footprint_mb")));
    let mut resources = list(&doc["resources"]);
    resources.sort_by_key(|r| Reverse(num(r, "mem_mb")));
    let leases = list(&doc["leases"]);
    let mut rows = vec![];
    for s in sessions {
        let owned: Vec<_> = leases
            .iter()
            .copied()
            .filter(|l| l["session"] == s["id"])
            .collect();
        rows.extend(owned.iter().map(|&l| (l, Some(s))));
        resources.retain(|&r| {
            let mine = r["started_by"] == s["id"]
                || owned.iter().any(|l| {
                    l["id"] == r["lease_id"]
                        || l["resources"]
                            .as_array()
                            .is_some_and(|ids| ids.contains(&r["id"]))
                });
            if mine {
                rows.push((r, Some(s)))
            }
            !mine
        });
    }
    rows.extend(resources.into_iter().map(|r| (r, None)));
    rows
}

fn on_disk(doc: &Value) -> Vec<(&Value, Vec<&Value>)> {
    list(&doc["sessions"])
        .into_iter()
        .filter_map(|s| {
            let mut paths = list(&s["tracked"]);
            paths.retain(|t| t["exists"] == true && t["trashed"] != true);
            paths.sort_by_key(|t| std::cmp::Reverse(num(t, "bytes")));
            (!paths.is_empty()
                || num(s, "scratch_bytes") > 0
                || !list(&s["operations"]).is_empty()
                || !field(s, "collection_error").is_empty())
            .then_some((s, paths))
        })
        .collect()
}

use crate::{Desktop, Section, theme::Palette};
use rune::{El, Family, TextStyle, col, el, row, text};
use rune_kit::{Button, ButtonVariant, Collapsible, ControlSize, Kit};

mod account;
mod actions;
mod details;
pub(crate) use actions::overlay;
use actions::{Ask, apply_storage, review_storage, storage_words, words};
pub(crate) mod resources;
mod runaways;
mod storage;
pub(crate) use storage::with_review;
mod vault;
use details::*;
#[cfg(test)]
#[path = "machine/tests.rs"]
mod comparison;

struct Pane<'a> {
    p: Palette,
    k: &'a Kit,
    state: &'a State,
    /// This window may change the machine.
    writable: bool,
    /// The Catalyst app owns this setup.
    guest: bool,
    /// A change from this page is running.
    busy: bool,
    windows: bool,
    /// The window's height, which bounds a list that scrolls by itself.
    height: f32,
    /// Too narrow for a stopped command and its buttons side by side.
    stacked: bool,
}

const READ_ONLY: &str = "Changes are unavailable in this read-only build of Catalyst.";

impl State {
    pub fn reset_view(&mut self) {
        self.ended = false;
        self.review = None;
        self.more = None;
        self.ask = None;
        self.form = None;
        self.preview = None;
        self.notice = None;
        self.picker = None;
    }
    fn toggle(&mut self, key: &str) {
        self.more = if self.more.as_deref() == Some(key) {
            None
        } else {
            Some(key.into())
        };
    }
}

impl Pane<'_> {
    fn note(&self, copy: impl Into<String>) -> El {
        text(copy.into())
            .font(self.k.ty.small)
            .color(self.p.muted)
            .wrap()
            .w_full()
    }

    fn description(&self, copy: impl Into<String>) -> El {
        text(copy.into())
            .font(self.k.ty.ui)
            .color(self.p.muted)
            .wrap()
            .w_full()
    }
    fn title(&self, title: impl Into<String>) -> El {
        text(title.into())
            .font(TextStyle::new(14., 600.).lh(20.))
            .color(self.p.foreground)
            .wrap()
    }
    fn content(&self, title: impl Into<String>, detail: impl Into<String>) -> El {
        let mut out = col().grow(1.).min_w(0.).shrink().child(self.title(title));
        let detail = detail.into();
        if !detail.is_empty() {
            out = out.child(self.description(detail));
        }
        out
    }
    fn line(&self, content: El, controls: El) -> El {
        row()
            .w_full()
            .items_center()
            .gap(16.)
            .py(12.)
            .child(content)
            .child(controls)
    }
    fn badge(&self, name: &str) -> El {
        let colors = match name {
            "Warning" | "Paused" | "Marked wrong" | "Waiting for fix" => Some(self.p.warning),
            "Critical" | "Needs you" => Some(self.p.danger),
            "In the Vault" | "Kept" | "On" | "Auto-stop" | "Marked right" | "Resolved" => {
                Some(self.p.success)
            }
            "Trial allowed" | "One run allowed" => Some(self.p.info),
            _ => None,
        };
        let c = colors.unwrap_or(self.p.neutral);
        self.toned(name, c)
    }
    fn toned(&self, name: &str, c: rune_kit::StateColors) -> El {
        let mut badge = row()
            .items_center()
            .h(24.)
            .px(9.)
            .radius(12.)
            .border(1., c.border)
            .fill(c.bg);
        if matches!(name, "Warning" | "Critical") {
            badge = badge.child(el().size(6., 6.).radius(3.).fill(c.fg).mr(4.));
        }
        badge.child(
            text(name.to_owned())
                .font(self.k.ty.small_medium)
                .color(c.fg),
        )
    }
    fn actions(&self) -> El {
        row().items_center().gap(8.)
    }
    fn why(&self) -> &'static str {
        if self.guest {
            crate::runtime::guest::OWNER_ONLY
        } else {
            READ_ONLY
        }
    }
    fn unavailable(&self, name: &str, primary: bool) -> El {
        let color = if primary {
            self.p.primary_text
        } else if matches!(name, "Remove permanently…" | "Revoke") {
            self.p.error_ink
        } else {
            self.p.foreground
        };
        if !primary {
            return crate::theme::tinted_button(self.k, name, Some(color), |b| {
                b.help(self.why()).disabled(true)
            });
        }
        let label = name.to_string();
        let font = self.k.ty.ui_medium;
        Button::new(name.to_owned())
            .control_size(ControlSize::Small)
            .variant(ButtonVariant::Contrast)
            .label_with(move |_, _| text(label).font(font).color(color))
            .help(self.why())
            .disabled(true)
            .build(self.k)
    }
    fn menu(&self, key: &str, title: &str) -> El {
        let id = key.to_owned();
        let ink = self.p.secondary_text;
        Button::new("⋯")
            .label_with(move |_, _| crate::branding::lucide("ellipsis", 16., ink))
            .control_size(ControlSize::Small)
            .variant(ButtonVariant::Ghost)
            .expanded(self.state.more.as_deref() == Some(key))
            .on_press(move |s: &mut Desktop| s.machine.toggle(&id))
            .build(self.k)
            .w(32.)
            .px(0.)
            .label(title.to_owned())
    }
    fn with_menu(&self, key: &str, item: El, actions: Vec<El>) -> El {
        if self.state.more.as_deref() != Some(key) {
            return item;
        }
        let controls = self.actions().flex_wrap().children(actions);
        let mut menu = col()
            .w_full()
            .padding(12.)
            .radius(8.)
            .border(1., self.p.border)
            .fill(self.p.card)
            .gap(8.)
            .child(controls);
        if !self.writable {
            menu = menu.child(self.note(self.why()));
        }
        col().w_full().child(item).child(menu)
    }
    fn item(
        &self,
        title: impl Into<String>,
        detail: impl Into<String>,
        status: impl Into<String>,
    ) -> El {
        let status = status.into();
        let mut right = self.actions();
        if !status.is_empty() {
            right = right.child(self.badge(&status))
        }
        self.line(self.content(title, detail), right)
    }
    fn section(&self, title: &str, right: impl Into<String>, items: Vec<El>) -> El {
        self.group(
            title,
            text(right.into())
                .font(self.k.ty.ui)
                .color(self.p.muted)
                .shrink()
                .wrap(),
            items,
        )
    }
    fn group(&self, title: &str, right: El, items: Vec<El>) -> El {
        let mut body = col()
            .key(title.to_owned())
            .w_full()
            .role("region")
            .label(title.to_owned())
            .child(
                row()
                    .items_center()
                    .gap(12.)
                    .w_full()
                    .pb(6.)
                    .child(
                        text(title.to_owned())
                            .font(TextStyle::new(16., 600.).lh(24.).family(Family::Mono))
                            .color(self.p.foreground),
                    )
                    .child(el().grow(1.))
                    .child(right),
            );
        for (i, item) in items.into_iter().enumerate() {
            body = body
                .child(el().h(1.).w_full().fill(self.p.border))
                .child(item.key(format!("row-{i}")));
        }
        body
    }
}

fn date(value: &Value) -> String {
    format_at(value, "%b %-d, %Y · %H:%M")
}
fn format_at(value: &Value, pattern: &str) -> String {
    timestamp(value)
        .and_then(DateTime::<Utc>::from_timestamp_millis)
        .map(|v| v.with_timezone(&chrono::Local).format(pattern).to_string())
        .unwrap_or_else(|| "Unknown".into())
}
fn when(v: &Value, now: i64) -> String {
    let today = DateTime::<Utc>::from_timestamp_millis(now)
        .map(|t| t.with_timezone(&chrono::Local).date_naive());
    let day = timestamp(v)
        .and_then(DateTime::<Utc>::from_timestamp_millis)
        .map(|t| t.with_timezone(&chrono::Local).date_naive());
    format_at(
        v,
        if day == today {
            "Today %I:%M %p"
        } else if day == today.and_then(|t| t.pred_opt()) {
            "Yesterday %I:%M %p"
        } else {
            "%b %-d, %Y %I:%M %p"
        },
    )
}
pub fn view(s: &Desktop, p: Palette, k: &Kit, size: (f32, f32)) -> El {
    let mut pane = Pane::new(s, p, k, size);
    let mut layers = Vec::new();
    let now = Utc::now().timestamp_millis();
    #[cfg(any(test, feature = "fixture-preview"))]
    let now = s.machine.fixture_now.unwrap_or(now);
    let body = match s.nav.current() {
        Section::Resources => s
            .docs
            .get("resources")
            .map(|d| pane.resources(d, s.docs.get("review"), now)),
        Section::Storage => s.docs.get("storage").map(|d| {
            // An inventory this app cannot act on keeps its controls quiet.
            pane.busy |= d["supported"] != true || !compatible(d);
            pane.storage(d, now, s.docs.get("storage_reviews"), &mut layers)
        }),
        Section::Vault => s.docs.get("vault").map(|d| pane.vault(d, now)),
        _ => None,
    };
    let body = body.unwrap_or_else(|| {
        pane.note(if s.loading {
            "Loading…"
        } else {
            "Catalyst couldn’t read this right now. Try again."
        })
    });
    let body = match actions::error(s, p, k) {
        Some(error) => col().w_full().gap(28.).child(error.w_full()).child(body),
        None => body,
    };
    if layers.is_empty() {
        body
    } else {
        rune_kit::root(body, layers)
    }
}

#[cfg(test)]
impl Desktop {
    pub(crate) fn machine_form_closed(&self) -> bool {
        self.machine.form.is_none() && self.machine.answering.is_none()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn assign_each_process_once_including_unclaimed_work() {
        let doc: Value = serde_json::from_str(include_str!(
            "../../desktop/src/cli/__fixtures__/resources__status.json.golden"
        ))
        .unwrap();
        let rows = holdings(&doc);
        assert_eq!(rows.len(), 6);
        assert_eq!(rows.iter().filter(|r| r.1.is_none()).count(), 3);
        assert_eq!(
            rows.iter()
                .filter(|r| r.0["id"] == "compose:billing")
                .count(),
            1
        );
        assert_eq!(gb(&doc["mem"]["available_mb"]), "6.0 GB");
        for (name, expected) in [
            ("muse", "Muse Code"),
            ("codex", "Codex"),
            ("claude", "Claude Code"),
        ] {
            assert_eq!(agent(name), expected);
        }
    }
    #[test]
    fn separate_retained_files_from_active_disk_usage() {
        let doc: Value = serde_json::from_str(include_str!(
            "../../desktop/src/cli/__fixtures__/storage__status.json.golden"
        ))
        .unwrap();
        assert!(on_disk(&doc).is_empty());
        assert_eq!(basename(r"C:\temp\foo\"), "foo");
        assert_eq!(bytes(1), "1 byte");
        assert_eq!(bytes(4_200_000), "4.2 MB");
        assert_eq!(bytes(312_000_000), "312 MB");
        let active: Value = serde_json::from_str(include_str!(
            "../../desktop/src/cli/__fixtures__/storage__status-open.json.golden"
        ))
        .unwrap();
        assert_eq!(on_disk(&active).len(), 1);
    }
    #[test]
    fn expiry_and_explicit_revocation_both_end_access() {
        let doc: Value = serde_json::from_str(include_str!(
            "../../desktop/src/cli/__fixtures__/vault__status.json.golden"
        ))
        .unwrap();
        let mut grant = doc["grants"][0].clone();
        let end = timestamp(&grant["expires"]).unwrap();
        assert!(live(&grant, end - 1));
        assert!(!live(&grant, end));
        grant["ended"] = grant["created"].clone();
        assert!(!live(&grant, end - 1));
        let account = json!({"kind":"password","password":"private","note":"private","url":"https://private@example.org","material":{"key":"private"}});
        assert_eq!(account_info(&account), "Login");
        assert!(!team_account(&account));
        assert!(team_account(&json!({"team":{"id":"test"}})));
    }
}
