//! Decisions and Activity. Only `answers` sends anything.
mod activity;
mod answers;
pub(crate) use answers::overlay as decisions_overlay;
pub(crate) mod finding;
mod rule_activity;
pub(crate) use activity::{availability, finding_name, safety as open_safety};
mod decisions;
pub(crate) mod handover;
pub(crate) use decisions::{kind as decision_kind, session_decision};
/// How a pause was answered, in the words Decisions uses.
pub(crate) fn outcome_label(decision: &Value, p: Palette) -> &str {
    decisions::outcome(decision, p).0
}
mod quality;
pub(crate) use quality::humanize;
#[cfg(test)]
mod report_tests;
#[cfg(test)]
mod tests;

use crate::{
    Desktop, Section,
    data::{Filters, Query, request},
    pages::{open_session, provider},
    shell::{heading, label},
    theme::Palette,
};
use chrono::{DateTime, Local, SecondsFormat, Utc};
use rune::{El, Key, KeyEvent, ScrollSpec, TextEdit, TextStyle, Tx, col, el, row, text};
use rune_kit::{Button, ButtonVariant, ControlSize, Kit, TextInput};
use serde_json::Value;
use std::collections::{BTreeSet, HashMap, HashSet};

#[derive(Default)]
pub struct State {
    more: usize,
    show: usize,
    opened: HashMap<String, bool>,
    notes: HashMap<String, TextEdit>,
    copied: Option<String>,
    details: HashSet<String>,
    closed: HashSet<String>,
    notice: Option<String>,
    live: answers::State,
    tabs: HashMap<String, Filters>,
    rule_activity: rule_activity::State,
    report: finding::Report,
    watching: Option<Value>,
    finding_details: HashSet<String>,
    watched_page: usize,
    acknowledged_page: usize,
}
/// What a page of this kind shows besides its filters.
pub(crate) struct View {
    opened: HashMap<String, bool>,
    closed: HashSet<String>,
    show: usize,
}
impl State {
    pub(crate) fn view(&self) -> View {
        View {
            opened: self.opened.clone(),
            closed: self.closed.clone(),
            show: self.show,
        }
    }
    pub(crate) fn show(&mut self, view: View) {
        (self.opened, self.closed) = (view.opened, view.closed);
        self.show = view.show;
    }
    fn filter(&mut self, index: usize) {
        self.show = index;
        self.more = 0;
    }
    fn collapse(&mut self, id: &str) {
        self.opened.insert(id.into(), false);
        self.details.remove(id);
    }
    fn expand(&mut self, ids: &[String], expanded: bool) {
        if expanded {
            self.closed.clear();
        }
        for id in ids {
            if expanded {
                self.opened.insert(id.clone(), true);
            } else {
                self.collapse(id)
            }
        }
    }
    fn open(&self, id: &str, first: Option<&str>) -> bool {
        self.opened.get(id).copied().unwrap_or(first == Some(id))
    }
}
fn snapshot() -> String {
    Utc::now().to_rfc3339_opts(SecondsFormat::Secs, true)
}
pub fn queries(section: Section, f: &Filters) -> Vec<Query> {
    let agent = |mut q: Query| {
        if let Some(id) = &f.provider {
            q.flag("--provider", id)
        }
        q
    };
    if section == Section::Decisions {
        let queue = |name, resolved: bool| {
            let mut q = request(name, &["attention"]);
            if resolved {
                q.flag("--state", "resolved");
                q.args.push("--history".into())
            }
            agent(q)
        };
        let mut q = queue("attention", f.resolved);
        if f.page > 1 && f.as_of.is_some() {
            q = q.paged(f);
            if let Some(token) = &f.history_snapshot {
                q.flag("--history-snapshot", token)
            }
        }
        let mut queries = vec![
            q,
            queue("attention_other", !f.resolved),
            request("deciding", &["config", "get"]),
        ];
        if let Some(chat) = f.all_waiting.as_ref().filter(|_| !f.resolved) {
            queries.push(decisions::all_waiting(chat));
        }
        return queries;
    }
    let stamp = f.as_of.clone().unwrap_or_else(snapshot);
    match f.state.as_deref() {
        Some("findings") => {
            let mut queries = vec![request("today", &["today", "--as-of", &stamp])];
            for (section, page) in [("blocked", f.page), ("allowed", f.period as u64)] {
                if page > 1 {
                    queries.push(request(
                        section,
                        &[
                            "today",
                            "--section",
                            section,
                            "--page",
                            &page.to_string(),
                            "--as-of",
                            &stamp,
                        ],
                    ));
                }
            }
            queries
        }
        Some("rules") => {
            let since = if f.week { "30d" } else { "7d" };
            let mut queries = vec![request(
                "checks",
                &["review", "--since", since, "--as-of", &stamp],
            )];
            if f.page > 1 {
                queries.push(request(
                    "checks_page",
                    &[
                        "review",
                        "--since",
                        since,
                        "--page",
                        &f.page.to_string(),
                        "--as-of",
                        &stamp,
                    ],
                ))
            }
            queries
        }
        _ => {
            let mut q = agent(request(
                "activity",
                &["activity", "--since", if f.week { "7d" } else { "today" }],
            ));
            if f.page > 1 {
                q = q.paged(f)
            }
            vec![q, crate::data::session_list("sessions", "all", &["--all"])]
        }
    }
}

fn doc<'a>(s: &'a Desktop, key: &str) -> &'a Value {
    s.docs.get(key).unwrap_or(&Value::Null)
}
fn list(v: &Value) -> &[Value] {
    v.as_array().map_or(&[], Vec::as_slice)
}
fn val<'a>(v: &'a Value, key: &str) -> &'a str {
    v[key].as_str().unwrap_or_default()
}
fn num(v: &Value, key: &str) -> u64 {
    v[key].as_u64().unwrap_or_default()
}
pub(crate) fn now(s: &Desktop) -> DateTime<Local> {
    #[cfg(any(test, feature = "fixture-preview"))]
    if let Some(at) = s
        .machine
        .fixture_now
        .and_then(DateTime::<Utc>::from_timestamp_millis)
    {
        return at.with_timezone(&Local);
    }
    let _ = s;
    Local::now()
}

/// The button that opens the chat of the first waiting decision.
pub(crate) fn first_decision(s: &Desktop) -> Option<String> {
    if s.filters.resolved {
        return None;
    }
    let groups = decisions::shown(s);
    let first = groups.first()?.sessions.first()?.items.first()?;
    Some(format!("decision-open-{}", val(first, "id")))
}

pub(crate) fn time(s: &Desktop, ts: &str, date: bool) -> String {
    let Ok(t) = DateTime::parse_from_rfc3339(ts) else {
        return ts.to_owned();
    };
    let t = t.with_timezone(&Local);
    let fmt = if !date {
        "%I:%M %p"
    } else if t.date_naive() == now(s).date_naive() {
        "Today %I:%M %p"
    } else {
        "%b %-d %I:%M %p"
    };
    t.format(fmt).to_string()
}
fn line(p: Palette) -> El {
    el().w_full().h(1.).fill(p.border)
}
fn panel(p: Palette) -> El {
    col()
        .w_full()
        .padding(1.)
        .fill(p.card)
        .radius(12.)
        .border(1., p.border)
}
fn empty(title: &str, detail: &str, p: Palette) -> El {
    panel(p)
        .shadow(1., 3., rune::Color::BLACK.alpha(0.08))
        .child(crate::shell::empty(
            title,
            Some(
                text(detail.to_owned())
                    .font(TextStyle::new(14., 400.).lh(20.))
                    .color(p.muted)
                    .wrap(),
            ),
            p,
        ))
}
fn control(name: impl Into<String>, p: Palette, change: impl Fn(&mut Desktop) + 'static) -> El {
    row()
        .role("button")
        .label(name)
        .items_center()
        .focusable(true)
        .press_on_return()
        .focus_ring(2., -2., p.ring)
        .hover_fill(p.hover)
        .on_press(change)
}
fn action(k: &Kit, name: impl Into<String>, change: impl Fn(&mut Desktop) + 'static) -> El {
    crate::shell::button(k, name, change)
}
fn link(name: impl Into<String>, p: Palette, change: impl Fn(&mut Desktop) + 'static) -> El {
    let name = name.into();
    control(name.clone(), p, change)
        .h(32.)
        .radius(6.)
        .child(label(name, 14., 500., p.primary))
}
fn open(s: &mut Desktop, id: String, activity: Option<String>) {
    open_session(s, id);
    if s.nav.current() == Section::Workspace {
        if let Some(origin) = &mut s.origin {
            origin.details = true;
        }
        s.workspace.open_timeline(activity)
    }
}
/// Opens the chat of a decision. Back returns to that decision.
fn open_from(s: &mut Desktop, session: String, decision: &str) {
    open_session(s, session);
    if let Some(origin) = &mut s.origin {
        origin.focus = Some(format!("decision-{decision}"));
    }
}
/// Moves the keyboard on after an answer took its button away.
pub(crate) fn poll(s: &mut Desktop, tx: &mut Tx) -> bool {
    let Some((answered, next)) = s.history.live.next.take() else {
        return false;
    };
    // Somebody who went elsewhere meanwhile stays there.
    if tx.focused().is_none_or(|key| key.ends_with(&answered)) {
        tx.focus_when_shown(next, true);
    }
    true
}
fn toggle(set: &mut HashSet<String>, key: &str) {
    if !set.remove(key) {
        set.insert(key.to_owned());
    }
}
fn reset(s: &mut Desktop) {
    s.filters.page = 1;
    if !matches!(s.filters.state.as_deref(), Some("findings" | "rules")) {
        s.filters.as_of = None
    }
    s.filters.history_snapshot = None;
    s.filters.all_waiting = None;
    s.history.opened.clear();
    s.history.details.clear();
    s.history.copied = None;
    s.history.notice = None;
    s.refresh()
}
fn first_page(s: &mut Desktop) {
    s.filters.page = 1;
    s.filters.as_of = None;
    s.filters.history_snapshot = None;
}
/// Reads Decisions from the first page when the list a later page belongs to
/// is gone, for example because old records were removed.
pub(crate) fn start_over(s: &mut Desktop, error: &str) -> bool {
    if s.nav.current() != Section::Decisions
        || s.filters.page <= 1
        || !matches!(error, "snapshot_expired" | "invalid_snapshot")
    {
        return false;
    }
    first_page(s);
    s.refresh();
    s.history.notice = Some("This list was updated, so it starts at the first page again.".into());
    true
}
/// Try again after a failed read. A later page may be what failed.
pub(crate) fn try_again(s: &mut Desktop) {
    if s.nav.current() == Section::Decisions {
        first_page(s)
    }
    s.refresh()
}
fn strip(n: u64, pages: u64) -> Vec<Option<u64>> {
    let mut shown = BTreeSet::from([1, pages]);
    shown.extend(n.saturating_sub(2).max(1)..=n.saturating_add(2).min(pages));
    let mut result = Vec::new();
    let mut prev = 0;
    for i in shown {
        if i > prev + 1 {
            result.push(None)
        }
        result.push(Some(i));
        prev = i;
    }
    result
}
// Findings has two independent pagers sharing the same day. Checks and
// Decisions instead take the boundary (and history cursor) from page one.
fn set_page(s: &mut Desktop, page: u64, allowed: bool, stamp: &str) -> bool {
    if page == 0 {
        return false;
    }
    if !matches!(s.filters.state.as_deref(), Some("findings" | "rules")) {
        if page == 1 {
            s.filters.as_of = None;
            s.filters.history_snapshot = None;
        } else if s.filters.page <= 1 || s.filters.as_of.is_none() {
            if stamp.is_empty() {
                return false;
            }
            s.filters.as_of = Some(stamp.to_owned());
            s.filters.history_snapshot = doc(s, "attention")["history_snapshot"]
                .as_str()
                .map(str::to_owned);
        }
    }
    if allowed {
        s.filters.period = page as usize
    } else {
        s.filters.page = page
    }
    s.history.notice = None;
    true
}
fn pager(info: &Value, allowed: bool, p: Palette, k: &Kit) -> El {
    let n = num(info, "number");
    let end = num(info, "pages");
    if end <= 1 || n == 0 || n > end {
        return el().h(0.);
    }
    let boundary = val(info, "as_of").to_owned();
    let jump = |page: u64| {
        let stamp = boundary.clone();
        move |s: &mut Desktop| {
            if page == 0 || page > end || page == n {
                return;
            }
            if !set_page(s, page, allowed, &stamp) {
                return;
            }
            s.refresh()
        }
    };
    page_buttons(n, end, if allowed { "allowed" } else { "main" }, p, k, jump)
}
/// Previous, the numbered pages and Next. `jump` moves to a page and ignores
/// one that does not exist.
pub(crate) fn page_buttons<F: Fn(&mut Desktop) + 'static>(
    n: u64,
    end: u64,
    name: &str,
    p: Palette,
    k: &Kit,
    jump: impl Fn(u64) -> F,
) -> El {
    let mut nums = row().items_center().grow(1.).center().gap(4.);
    for item in strip(n, end) {
        nums = nums.child(if let Some(i) = item {
            let mut button = control(format!("Page {i}"), p, jump(i))
                .key(format!("{name}-page-{i}"))
                .focus_selected(i == n)
                .size(32., 32.)
                .center()
                .radius(8.)
                .child(label(i.to_string(), 14., 500., p.foreground));
            if i == n {
                // The outline button's own edge and fill, in each theme.
                let edge = if k.dark { p.input } else { p.border };
                button = button
                    .border(1., edge)
                    .fill(crate::theme::control_on_card(k))
                    .shadow(1., 2., rune::Color::BLACK.alpha(0.05))
            }
            button
        } else {
            label("…", 14., 400., p.muted)
        });
    }
    row()
        .role("navigation")
        .label("Pages")
        .w_full()
        .items_center()
        .py(12.)
        .flex_wrap()
        .child(
            page_step(k, p, "Previous", "chevron-left", jump(n.saturating_sub(1)))
                .disabled(n == 1)
                .opacity(if n == 1 { 0.5 } else { 1. }),
        )
        .child(nums)
        .child(
            page_step(k, p, "Next", "chevron-right", jump(n.saturating_add(1)))
                .disabled(n == end)
                .opacity(if n == end { 0.5 } else { 1. }),
        )
}
/// Previous or Next, with its arrow on the side it leads to.
fn page_step(
    k: &Kit,
    p: Palette,
    name: &'static str,
    icon: &str,
    change: impl Fn(&mut Desktop) + 'static,
) -> El {
    let words = text(name).font(k.ty.ui_medium).color(p.foreground);
    let arrow = crate::branding::lucide(icon, 16., p.foreground);
    let inside = row().gap(6.).items_center();
    let inside = if name == "Next" {
        inside.child(words).child(arrow)
    } else {
        inside.child(arrow).child(words)
    };
    crate::theme::secondary_button(k, name, |b| {
        b.on_press(change).label_with(move |_, _| inside)
    })
    .px(10.)
    .press_on_return()
}
fn segments(
    k: &Kit,
    p: Palette,
    title: &str,
    options: &[&str],
    index: usize,
    change: impl Fn(&mut Desktop, usize) + Clone + 'static,
) -> El {
    let options: Vec<_> = options.iter().map(|name| (*name, None)).collect();
    row()
        .items_center()
        .gap(8.)
        .child(label(title, 14., 400., p.muted))
        .child(crate::shell::segmented(
            &format!("history-{}", title.to_lowercase()),
            title,
            &options,
            Some(index),
            p,
            k,
            change,
        ))
}
fn agents(s: &Desktop, p: Palette, k: &Kit, decisions: bool) -> El {
    let selected = s.filters.provider.as_deref().unwrap_or_default();
    let counts = &doc(s, "attention")["provider_counts"];
    let mut agents = vec![""];
    agents.extend(
        ["claude-code", "codex", "muse"]
            .into_iter()
            .filter(|&id| !decisions || num(counts, id) > 0 || selected == id),
    );
    if decisions && agents.len() <= 2 && selected.is_empty() {
        return el().w(0.);
    }
    let labels: Vec<_> = agents
        .iter()
        .map(|id| if id.is_empty() { "All" } else { provider(id) })
        .collect();
    let index = agents
        .iter()
        .position(|id| *id == selected)
        .unwrap_or_default();
    segments(k, p, "Agent", &labels, index, move |s, i| {
        s.filters.provider = (i != 0).then(|| agents[i].to_owned());
        reset(s);
    })
}
const ACTIVITY_TABS: [&str; 3] = ["checks", "findings", "rules"];
fn tab_target(key: Key, current: usize, count: usize) -> Option<usize> {
    match key {
        Key::Left => (current + count - 1).checked_rem(count),
        Key::Right => (current + 1).checked_rem(count),
        Key::Home => Some(0),
        Key::End => count.checked_sub(1),
        _ => None,
    }
}
fn select_tab(s: &mut Desktop, decisions: bool, index: usize) {
    if decisions {
        if s.filters.resolved == (index == 1) {
            return;
        }
        s.filters.resolved = index == 1;
        s.history.closed.clear();
        reset(s);
    } else {
        change_tab(s, ACTIVITY_TABS[index])
    }
}
fn tab(name: String, selected: bool, p: Palette, inset: f32, decisions: bool, index: usize) -> El {
    let ink = if selected { p.foreground } else { p.tab_text };
    col()
        .key(format!("history-tab-{index}"))
        .role("tab")
        .controls("history-panel")
        .label(name.clone())
        .focus_selected(selected)
        .focusable(true)
        .press_on_return()
        .focus_ring(2., -2., p.ring)
        .on_press(move |s: &mut Desktop| select_tab(s, decisions, index))
        .on_key(move |s: &mut Desktop, event: &KeyEvent, tx| {
            let Some(next) = tab_target(event.key.clone(), index, if decisions { 2 } else { 3 })
            else {
                return false;
            };
            select_tab(s, decisions, next);
            tx.focus_when_shown(format!("history-tab-{next}"), true);
            true
        })
        .hover_fill(p.hover)
        .child(
            row().px(inset).h(34.).items_center().child(
                text(name)
                    .font(TextStyle::new(14., 500.).lh(20.))
                    .color(ink)
                    .mt(1.),
            ),
        )
        .child(
            el().w_full()
                .h(1.)
                .fill(if selected { p.primary } else { p.background }),
        )
}
fn change_tab(s: &mut Desktop, next: &'static str) {
    let key = s.filters.state.as_deref().unwrap_or("checks");
    if key == next {
        return;
    }
    s.history.tabs.insert(key.to_owned(), s.filters.clone());
    s.filters = s.history.tabs.remove(next).unwrap_or_else(|| Filters {
        state: Some(next.to_owned()),
        page: 1,
        period: 1,
        as_of: Some(snapshot()),
        ..Default::default()
    });
    s.refresh();
}

pub fn view(s: &Desktop, p: Palette, k: &Kit, width: f32) -> El {
    page(s, p, k, width, None)
}
/// Decisions when it could not be read. Its tabs and agents stay usable.
pub(crate) fn failed(s: &Desktop, p: Palette, k: &Kit, width: f32, error: El) -> El {
    page(s, p, k, width, Some(error))
}
fn page(s: &Desktop, p: Palette, k: &Kit, width: f32, error: Option<El>) -> El {
    let gutter = crate::shell::page_gutter(s, width);
    let inset = if width < 900. { 6. } else { 9. };
    // Catalyst's 32-point action buttons retain the regular UI label.
    let mut controls = k.clone();
    controls.ty.small_medium = k.ty.ui_medium;
    let k = &controls;
    let decisions = s.nav.current() == Section::Decisions;
    let mut header = row()
        .key("page-header")
        .min_h(52.)
        .w_full()
        .items_center()
        .px(gutter)
        // A title with a line under it is 42 points tall in the same bar.
        .py(if decisions { 5. } else { 7. })
        .gap(8.)
        .flex_wrap();
    let mut title = col()
        .grow(1.)
        .shrink()
        .min_w(46.)
        .w(0.)
        .child(heading(s.nav.current().label(), p).truncate());
    if decisions {
        title = title.child(
            text(if s.shown.unread("attention") {
                "Checking what still waits for you…"
            } else {
                "Every paused action, across all your projects"
            })
            .font(TextStyle::new(12., 400.).lh(18.))
            .color(p.muted)
            .truncate(),
        )
    }
    header = header.child(title);
    let mut tabs = row()
        .role("tablist")
        .label(if decisions {
            "Decisions view"
        } else {
            "Activity view"
        })
        .focus_group()
        .w_full()
        .px(gutter)
        .gap(if width < 900. { 4. } else { 16. });
    let mut page = col()
        .key("history-panel")
        .role("tabpanel")
        .w_full()
        .min_h(0.)
        .shrink()
        .grow(1.)
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .py(24.)
        .px(gutter)
        .gap(16.);
    if decisions {
        let queue = doc(s, "attention");
        let groups = decisions::shown(s);
        let ids: Vec<_> = groups
            .iter()
            .flat_map(|g| {
                g.sessions
                    .iter()
                    .flat_map(|r| r.items.iter().map(|i| val(i, "id").to_owned()))
            })
            .collect();
        let first = ids
            .first()
            .filter(|_| !s.filters.resolved)
            .map(String::as_str);
        header = header.child(agents(s, p, k, true));
        if !ids.is_empty() && error.is_none() {
            let expanded = ids.iter().all(|id| s.history.open(id, first))
                && groups.iter().all(|g| !s.history.closed.contains(&g.key));
            let all = ids.clone();
            header = header.child(action(
                k,
                if expanded {
                    "Collapse all"
                } else {
                    "Expand all"
                },
                move |s| s.history.expand(&all, !expanded),
            ));
        }
        for (resolved, name) in [(false, "Waiting"), (true, "Answered")] {
            let selected = s.filters.resolved == resolved;
            let q = if selected {
                queue
            } else {
                doc(s, "attention_other")
            };
            let name = q["total_items"]
                .as_u64()
                .map_or_else(|| name.to_owned(), |n| format!("{name} · {n}"));
            tabs = tabs.child(tab(name, selected, p, inset, true, usize::from(resolved)));
        }
        page = match error {
            Some(error) => page.child(error.w_full()),
            None => decisions::body(page, s, p, k, groups, first),
        };
    } else {
        let active = s.filters.state.as_deref().unwrap_or("checks");
        for (index, title) in ["Goal checks", "Findings", "Rule activity"]
            .iter()
            .enumerate()
        {
            tabs = tabs.child(tab(
                title.to_string(),
                active == ACTIVITY_TABS[index],
                p,
                inset,
                false,
                index,
            ));
        }
        let options: &[&str] = match active {
            "findings" => &["Today"],
            "rules" => &["Last 7 days", "Last 30 days"],
            _ => &["Today", "Last 7 days"],
        };
        header = header.child(segments(
            k,
            p,
            "Period",
            options,
            usize::from(s.filters.week),
            |s, i| {
                if s.filters.week != (i == 1) {
                    s.filters.week = i == 1;
                    reset(s)
                }
            },
        ));
        if active == "checks" {
            header = header.child(agents(s, p, k, false))
        }
        page = activity::body(page, s, p, k, active);
    }
    col()
        .w_full()
        .min_h(0.)
        .child(header)
        .child(tabs)
        .child(line(p))
        .child(crate::help::tour::room(s))
        .child(page.child(crate::shell::page_end(16.)))
}
