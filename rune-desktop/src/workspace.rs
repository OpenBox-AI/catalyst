pub(crate) mod actions;
mod automated;
mod checks;
pub(crate) mod conversation;
mod find;
pub(crate) mod governance;
mod history_pages;
pub(crate) mod inspector;
pub(crate) mod live;
mod live_now;
// Live chats are a trial the shipping source allows only in these builds.
#[cfg(all(test, target_os = "macos", target_arch = "aarch64"))]
mod live_tests;
mod turn;
#[cfg(test)]
pub(crate) use history_pages::load_older;
pub use history_pages::{accept_history, preparing_history};
pub(crate) use history_pages::{ask_shorter, describes, first_history_page, joining_history};
mod new_chat;
#[cfg(any(test, feature = "fixture-preview"))]
pub(crate) use new_chat::start_with;
pub(crate) fn live_unavailable(s: &Desktop) -> bool {
    live::start::unavailable(s)
}
pub(crate) const FIRST_PROMPT: &str = new_chat::SUGGESTIONS[0];
pub(crate) use new_chat::{poll_project_picker, video_dialog};
#[cfg(test)]
mod new_chat_tests;
mod prose;
mod reading;
pub(crate) mod receipts;
mod recorded_json;
mod restore;
mod side_panel;
mod timeline_filters;
mod timeline_log;
mod timeline_reads;
mod timeline_view;
use crate::{Desktop, data::Filters, shell::label, theme::Palette};
use chrono::DateTime;
pub use new_chat::{back_from_draft, first_chat, new_chat, poll_attachments};
use rune::{
    Cursor, Drag, El, Key, KeyEvent, Phase, ScrollSpec, TextEdit, TextStyle, Tx, col, el, row, text,
};
use rune_kit::{
    Button, ButtonVariant, ControlSize, Kit, SegmentedControl, SegmentedMetrics, Select,
    SelectAppearance, TextInput, glyphs,
};
use serde_json::Value;
use std::collections::{HashMap, HashSet};

#[derive(Default)]
pub struct State {
    draft: new_chat::Draft,
    live: bool,
    live_chats: live::State,
    conversations: conversation::Conversations,
    timeline_filters: timeline_filters::State,
    timeline_reads: timeline_reads::State,
    reading: reading::State,
    find: find::State,
    receipts: receipts::State,
    history: history_pages::History,
    search_due: Option<f64>,
    previous: Vec<Value>,
    ancestors: Vec<Value>,
    project: Option<String>,
    folded: HashSet<String>,
    favorites: HashSet<String>,
    checks_open: bool,
    cost_pending: Option<u64>,
    tab: governance::Tab,
    expanded: HashSet<String>,
    menu: Option<&'static str>,
    activity: Option<String>,
    inspector: Option<inspector::Selection>,
    occurrences: inspector::occurrences::State,
    pub(crate) action: Option<actions::Dialog>,
    restore: Option<restore::Open>,
    replies: actions::replies::State,
    side: side_panel::State,
    protection_saved: Option<(String, u64)>,
    pub(crate) status_help: Option<actions::status_help::State>,
    timeline: bool,
    goal: bool,
    collapsed: bool,
    fraction: Option<f32>,
    drag_start: f32,
    bounds: [f32; 4],
}

#[cfg(test)]
pub(crate) fn open_restore(s: &mut Desktop, id: &str) {
    restore::open(s, id, None)
}

pub(crate) fn filter_queries(s: &Desktop, queries: &mut [crate::data::Query]) {
    if s.nav.current() != crate::Section::Workspace || !s.workspace.timeline || s.workspace.goal {
        return;
    }
    if let Some(query) = queries.iter_mut().find(|q| q.name == "timeline") {
        let (flags, input) = s.workspace.timeline_filters.request();
        query.args.extend(flags);
        query.input = input;
    }
}

impl State {
    pub fn favorite(&self, id: &str) -> bool {
        self.favorites.contains(id)
    }
    pub(crate) fn close_restore(&mut self) {
        self.restore = None;
    }
    pub fn cancel_picker(&mut self) {
        self.draft.cancel_selection();
    }
    pub fn creating(&self) -> bool {
        // A live chat with a record of its own is shown with that record.
        self.draft.active && !conversation::connected::linked(self)
    }
    #[cfg(test)]
    pub(crate) fn reset_timeline(&mut self) {
        self.timeline_filters = Default::default();
    }
    pub fn leave_section(&mut self) {
        conversation::leave(self);
        let mut draft = std::mem::take(&mut self.draft);
        draft.cancel_selection();
        draft.active = false;
        draft.starting = false;
        draft.close_question();
        *self = Self {
            conversations: std::mem::take(&mut self.conversations),
            live_chats: std::mem::take(&mut self.live_chats),
            favorites: std::mem::take(&mut self.favorites),
            draft,
            ..Default::default()
        };
    }
    pub(crate) fn tour_tab(&mut self, goal: bool) {
        self.checks_open = false;
        self.timeline = true;
        self.goal = goal;
        self.activity = None;
    }

    pub(crate) fn open_timeline(&mut self, activity: Option<String>) {
        self.checks_open = false;
        self.timeline = true;
        self.goal = false;
        self.activity = activity;
    }
}

fn field<'a>(row: &'a Value, key: &str) -> &'a str {
    row[key].as_str().unwrap_or_default()
}
fn reference(row: &Value) -> &str {
    field(row, "session_ref")
}
fn waiting(row: &Value) -> bool {
    row["pending_question"] == true
}
fn archived(row: &Value) -> bool {
    row["archived"] == true || !field(row, "backup_id").is_empty()
}
fn title(row: &Value) -> &str {
    field(&row["goal"], "text")
        .lines()
        .next()
        .map(str::trim)
        .filter(|line| !line.is_empty())
        .unwrap_or("Goal not read yet")
}
const AGENTS: [(&str, &str); 4] = [
    ("", "All agents"),
    ("claude-code", "Claude Code"),
    ("codex", "Codex"),
    ("muse", "Muse Code"),
];
const VIEWS: [(&str, &str); 2] = [("chats", "Chats"), ("all", "All activity")];
/// Said where sessions were recorded, but none with a message from a person. An
/// agent may have deleted its record of an old chat, and a backup has none.
pub(crate) const NO_CHATS: &str = "No chats with a message from you were found. Older and restored chats can be under All activity.";
const STATES: [&str; 4] = ["", "needs-you", "on-track", "released"];

fn loaded<'a>(previous: &'a [Value], doc: &'a Value, f: &Filters) -> Option<Vec<&'a Value>> {
    let page = &doc["page"];
    let boundary = page["as_of"].as_str()?;
    if boundary.is_empty()
        || page["number"].as_u64()? != f.page.max(1)
        || f.as_of.as_deref().is_some_and(|a| a != boundary)
        || doc["workspace_view"]
            .as_str()
            .is_some_and(|v| v != f.view())
    {
        return None;
    }
    let mut seen = HashMap::new();
    let mut rows = Vec::new();
    for r in previous
        .iter()
        .filter(|_| f.page > 1)
        .chain(doc["sessions"].as_array()?)
    {
        let id = reference(r);
        if id.is_empty() {
            return None;
        }
        let i = *seen.entry(id).or_insert(rows.len());
        if i == rows.len() {
            rows.push(r)
        } else {
            rows[i] = r
        }
    }
    Some(rows)
}

fn timeline_items<'a>(doc: &'a Value, id: &str) -> Option<&'a Vec<Value>> {
    if reference(doc) != id || doc["mode"] != "list" || doc["projection_version"] != 2 {
        return None;
    }
    doc["items"].as_array()
}

struct Project<'a> {
    key: String,
    label: String,
    path: String,
    items: Vec<Item<'a>>,
    count: usize,
    waiting: usize,
    reveal: bool,
}
struct Item<'a> {
    row: &'a Value,
    depth: usize,
    children: bool,
    required: bool,
}

fn rows_for_toolbar(s: &Desktop) -> impl Iterator<Item = &Value> {
    s.docs
        .get("sessions")
        .and_then(|d| d["sessions"].as_array())
        .into_iter()
        .flatten()
        .chain(&s.workspace.previous)
        .chain(&s.workspace.ancestors)
}

pub fn can_tour_session(s: &Desktop) -> bool {
    !s.workspace.creating()
        && s.filters
            .session
            .as_deref()
            .is_some_and(|id| rows_for_toolbar(s).any(|r| reference(r) == id))
}

pub fn has_parent(s: &Desktop) -> bool {
    s.workspace.live
        || (s.workspace.creating() && !s.workspace.draft.starting)
        || s.filters.session.is_some()
        || s.workspace.project.is_some()
}
pub fn toolbar(s: &Desktop) -> (String, String) {
    if s.workspace.live {
        return ("Live now".into(), "Chats still working, by project".into());
    }
    if !full_session(s)
        && let Some(title) = conversation::title(s)
    {
        return title;
    }
    if s.workspace.creating() && !s.workspace.draft.starting {
        return (
            "New chat".into(),
            "Choose a project and agent, then send".into(),
        );
    }
    if let Some(id) = &s.filters.session
        && let Some(r) = rows_for_toolbar(s).find(|r| reference(r) == id)
    {
        let project = project_info(r).1;
        if full_session(s) {
            let state = if r["goal"]["status"] == "released" {
                "Released"
            } else {
                "Last activity"
            };
            return (
                title(r).into(),
                format!(
                    "{project} · {state} {}",
                    crate::history::time(s, field(r, "updated_at"), true)
                ),
            );
        }
        let provider = crate::pages::provider(field(r, "tool"));
        let status = if waiting(r) {
            "Waiting for you"
        } else if r["drifted"] == true {
            "Off goal"
        } else if matches!(field(&r["goal"], "status"), "released" | "complete") {
            "Done"
        } else {
            "On track"
        };
        return (
            title(r).to_owned(),
            format!("{project} · {provider} · {status}"),
        );
    }
    if let Some(key) = &s.workspace.project
        && let Some(project) = visible_projects(s)
            .groups
            .into_iter()
            .find(|g| &g.key == key)
    {
        return (
            project.label,
            format!(
                "Project · {} {}",
                project.count,
                if project.count == 1 { "chat" } else { "chats" }
            ),
        );
    }
    if let Some(key) = &s.workspace.project
        && let Some((_, name, path)) = rows_for_toolbar(s)
            .map(project_info)
            .find(|(id, _, _)| id == key)
    {
        return (name, path);
    }
    ("Workspace".into(), "Projects and chats".into())
}
fn open_live(s: &mut Desktop) {
    conversation::leave(&mut s.workspace);
    s.workspace.draft.cancel_selection();
    s.workspace.draft.active = false;
    s.workspace.draft.starting = false;
    back_to_list(s);
    s.workspace.live = true;
}
pub fn back_to_list(s: &mut Desktop) {
    s.workspace.protection_saved = None;
    s.workspace.live = false;
    receipts::leave(s);
    governance::cancel_cost(s);
    inspector::close(s);
    let parent = s.filters.session.as_ref().and_then(|id| {
        visible_projects(s)
            .groups
            .into_iter()
            .find(|g| g.items.iter().any(|item| reference(item.row) == id))
            .map(|g| g.key)
            .or_else(|| {
                rows_for_toolbar(s)
                    .find(|r| reference(r) == id)
                    .map(|r| project_info(r).0)
            })
    });
    conversation::leave(&mut s.workspace);
    s.workspace.draft.active = false;
    s.workspace.checks_open = false;
    s.workspace.project = parent;
    s.filters.session = None;
    s.workspace.activity = None;
    s.workspace.menu = None;
    s.workspace.timeline = false;
    s.docs.remove("timeline");
    s.docs.remove("session_detail");
    s.docs.remove("session_cost");
    s.workspace.action = None;
    s.workspace.status_help = None;
    // If a read is still pending it must not restore a detail after Back.
    if s.loading {
        s.refresh()
    }
}

fn project_info(r: &Value) -> (String, String, String) {
    let group = field(r, "project_group_root");
    let path = if !archived(r) && !group.trim().is_empty() {
        group
    } else {
        field(r, "project_root")
    };
    let win = path.starts_with(r"\\") || path.as_bytes().get(1) == Some(&b':');
    let normalized = if win {
        path.replace('\\', "/")
    } else {
        path.to_string()
    };
    let mut root = normalized.trim_end_matches('/').to_owned();
    if path.trim().is_empty() {
        root.clear()
    } else if root.is_empty() || win && root.len() == 2 {
        root.push('/')
    }
    let name = if root.is_empty() {
        "Unknown project"
    } else {
        root.rsplit('/')
            .next()
            .filter(|s| !s.is_empty())
            .unwrap_or(&root)
    };
    let backup = if archived(r) {
        Some(
            r["backup_id"]
                .as_str()
                .filter(|id| !id.is_empty())
                .unwrap_or(reference(r)),
        )
    } else {
        None
    };
    let key = serde_json::json!([backup, root, root.is_empty().then(|| reference(r))]).to_string();
    let mut full = if root.is_empty() {
        format!("Unknown project · {}", field(r, "session_id"))
    } else {
        path.to_owned()
    };
    let mut short = name.to_owned();
    if let Some(id) = backup {
        short.push_str(" (archived)");
        full.push_str(&format!(" (archived · {id})"))
    }
    (key, short, full)
}

fn projects<'a>(
    rows: &[&'a Value],
    state: &State,
    f: &Filters,
    context: &HashSet<&str>,
) -> Vec<Project<'a>> {
    let by_id: HashMap<_, _> = rows.iter().map(|&r| (reference(r), r)).collect();
    let mut parents = HashMap::new();
    for &r in rows {
        if field(r, "origin") == "subagent"
            && let Some(&parent) = by_id.get(field(r, "parent_session_ref"))
            && parent["tool"] == r["tool"]
            && ((!archived(r) && !archived(parent))
                || (!field(r, "backup_id").is_empty() && parent["backup_id"] == r["backup_id"]))
        {
            parents.insert(reference(r), reference(parent));
        }
    }
    // A cycle must not hide a whole branch, even if a page arrives before its parents.
    let mut checked = HashSet::new();
    for &r in rows {
        let mut node = reference(r);
        let mut path = HashSet::new();
        while checked.insert(node) {
            path.insert(node);
            let Some(&parent) = parents.get(node) else {
                break;
            };
            node = parent;
        }
        while path.contains(node) {
            let Some(parent) = parents.remove(node) else {
                break;
            };
            node = parent;
        }
    }
    let mut children: HashMap<&str, Vec<&Value>> = HashMap::new();
    let mut required = HashSet::new();
    let mut roots: Vec<Vec<&Value>> = Vec::new();
    let mut groups = Vec::new();
    let mut indices = HashMap::new();
    let mut labels = HashMap::new();
    for &r in rows {
        if let Some(&parent) = parents.get(reference(r)) {
            children.entry(parent).or_default().push(r);
            if waiting(r)
                || !f.search.trim().is_empty()
                || f.state.is_some()
                || f.session.as_deref() == Some(reference(r))
            {
                let mut cursor = reference(r);
                while let Some(&id) = parents.get(cursor) {
                    if !required.insert(id) {
                        break;
                    }
                    cursor = id;
                }
            }
            continue;
        }
        let (key, label, path) = project_info(r);
        let i = *indices.entry(key.clone()).or_insert_with(|| {
            *labels.entry(label.clone()).or_insert(0) += 1;
            roots.push(vec![]);
            groups.push(Project {
                key,
                label,
                path,
                items: vec![],
                count: 0,
                waiting: 0,
                reveal: !f.search.trim().is_empty(),
            });
            groups.len() - 1
        });
        roots[i].push(r);
    }
    for (project, mut entries) in groups.iter_mut().zip(roots) {
        if labels[&project.label] > 1 {
            project.label = project.path.clone()
        }
        entries.sort_by_key(|r| !waiting(r));
        let mut stack: Vec<_> = entries.into_iter().rev().map(|r| (r, 0, true)).collect();
        while let Some((r, depth, visible)) = stack.pop() {
            let id = reference(r);
            project.reveal |= f.session.as_deref() == Some(id);
            let forced = required.contains(id);
            let nested = children.get(id);
            if !context.contains(id) {
                project.count += 1;
                project.waiting += usize::from(waiting(r));
            }
            if visible {
                project.items.push(Item {
                    row: r,
                    depth,
                    children: nested.is_some(),
                    required: forced,
                })
            }
            if let Some(kids) = nested {
                let show = visible && (forced || state.expanded.contains(id));
                stack.extend(kids.iter().rev().map(|&kid| (kid, depth + 1, show)));
            }
        }
    }
    groups
}

fn list_width(viewport: f32, available: f32, fraction: f32) -> f32 {
    (viewport * fraction).clamp(264., (viewport * 0.4).min(available - 320.).max(264.))
}
fn resize(s: &mut Desktop, px: f32, viewport: f32, available: f32) {
    s.workspace.fraction = Some(list_width(viewport, available, px / viewport) / viewport);
}
fn grip(width: f32, viewport: f32, available: f32, p: Palette) -> El {
    let max = list_width(viewport, available, 1.);
    let step = viewport / 100.;
    el().key("chat-list-resize")
        .role("separator")
        .label("Resize chat list")
        .focusable(true)
        .range_value(width.into(), 264., max.into())
        .range_step(step.into())
        .focus_ring(2., -2., p.ring)
        .cursor(Cursor::ResizeColumn)
        .w(12.)
        .h_full()
        .absolute(width - 6., 0.)
        .child(el().w(1.).h_full().absolute(5., 0.).fill(p.border))
        .on_drag(
            move |s: &mut Desktop, d: &mut Drag, tx: &mut Tx| match d.phase {
                Phase::Down => s.workspace.drag_start = width,
                Phase::Move => {
                    resize(s, s.workspace.drag_start + d.dx, viewport, available);
                    tx.instant();
                }
                Phase::Up => {}
            },
        )
        .on_key(move |s: &mut Desktop, event: &KeyEvent, _| {
            let next = match event.key {
                Key::Left => width - step,
                Key::Right => width + step,
                Key::Home => 264.,
                Key::End => max,
                _ => return false,
            };
            resize(s, next, viewport, available);
            true
        })
        .on_step(move |s: &mut Desktop, n, _| {
            resize(s, width + step * n as f32, viewport, available)
        })
        .on_set_value(move |s: &mut Desktop, v, _| resize(s, v as f32, viewport, available))
}

pub(crate) fn reset(s: &mut Desktop) {
    s.filters.page = 1;
    s.filters.as_of = None;
    s.filters.session = None;
    s.workspace.previous.clear();
    s.workspace.ancestors.clear();
    s.workspace.project = None;
    s.workspace.activity = None;
    s.workspace.timeline = false;
    s.workspace.menu = None;
    s.refresh();
}
pub(crate) fn choose(s: &mut Desktop, name: &str, value: &str) {
    if name == "Workspace view" {
        s.filters.all_activity = value == "all"
    } else {
        s.filters.provider = (!value.is_empty()).then(|| value.to_owned())
    }
    reset(s);
}
pub(crate) fn toggle_menu(s: &mut Desktop, name: &'static str) {
    s.workspace.menu = (s.workspace.menu != Some(name)).then_some(name)
}
pub(crate) fn choose_state(s: &mut Desktop, i: usize) {
    s.filters.state = (i > 0).then(|| STATES[i].to_owned());
    reset(s);
}
fn pick(
    s: &Desktop,
    k: &Kit,
    layers: &mut Vec<El>,
    name: &'static str,
    items: &'static [(&str, &str)],
    current: Option<&str>,
) -> El {
    let choices: Vec<_> = items.iter().map(|x| x.1).collect();
    let selected = items
        .iter()
        .find(|x| x.0 == current.unwrap_or_default())
        .unwrap_or(&items[0])
        .1;
    Select::new(name, &choices)
        .appearance(SelectAppearance::Field)
        .label(name)
        .current(Some(selected))
        .fill()
        .open(s.workspace.menu == Some(name))
        .on_toggle(move |s: &mut Desktop| toggle_menu(s, name))
        .on_close(|s: &mut Desktop| s.workspace.menu = None)
        .on_choose(move |s: &mut Desktop, choice, _| {
            let item = items.iter().find(|x| x.1 == choice);
            choose(s, name, item.map_or("", |x| x.0))
        })
        .build(k, layers)
        .border(1., k.c.std_border)
        .fill(crate::theme::control_on_card(k))
        .h(32.)
}
fn status_picker(kit: &mut Kit, width: f32, selected: Option<usize>) -> SegmentedControl {
    kit.metrics.segmented = Some(SegmentedMetrics {
        height: 38.,
        inset: 3.,
        padding_x: 0.,
        radius: 8.,
        gap: 0.,
    });
    kit.c.layer_01 = kit.c.layer_02;
    kit.c.border_strong = kit.c.border_base;
    kit.ty.ui = TextStyle::new(14., 600.).lh(20.);
    kit.c.text_base = kit.c.std_text;
    kit.c.text_strong = kit.c.std_text;
    kit.segments_fit_labels = true;
    SegmentedControl::new(&["All", "Waiting", "On track", "Done"], selected)
        .label("Chat status")
        .width(Some(width - 20.))
}
pub fn focus_search(s: &mut Desktop, tx: &mut Tx) {
    if reading::shown(s) {
        return tx.focus_when_shown("find-in-chat", true);
    }
    s.workspace.collapsed = false;
    tx.focus_when_shown("chat-filter", true);
}

fn search_changed(s: &mut Desktop, tx: &mut Tx) {
    let query = s.search.text.trim();
    if query == s.filters.search {
        s.workspace.search_due = None;
    } else if query.is_empty() {
        s.workspace.search_due = None;
        s.filters.search.clear();
        reset(s);
    } else {
        s.workspace.search_due = Some(tx.clock() + 0.25);
        tx.wake_after(std::time::Duration::from_millis(250));
    }
}

pub fn poll_search(s: &mut Desktop, tx: &mut Tx) -> bool {
    let Some(due) = s.workspace.search_due else {
        return false;
    };
    if s.closed || s.in_setup || s.nav.current() != crate::Section::Workspace {
        s.workspace.search_due = None;
        return false;
    }
    let remaining = due - tx.clock();
    if remaining > 0. {
        tx.wake_after(std::time::Duration::from_secs_f64(remaining));
        return false;
    }
    s.workspace.search_due = None;
    let query = s.search.text.trim();
    if query == s.filters.search {
        return false;
    }
    s.filters.search = query.to_owned();
    reset(s);
    true
}

fn controls(s: &Desktop, k: &Kit, layers: &mut Vec<El>, width: f32) -> El {
    let mut fields = crate::theme::search_fields(k, Palette::new(k.dark));
    fields.c.text_base = k.c.text_weak;
    fields.c.text_strong = k.c.text_weak;
    if let Some(field) = fields.metrics.field.as_mut() {
        field.height = 32.;
    }
    let k = &fields;
    let selected = STATES
        .iter()
        .position(|&state| state == s.filters.state.as_deref().unwrap_or_default());
    let search = TextInput::new(&s.search)
        .label("Search chats")
        .placeholder("Search")
        .leading_icon(crate::branding::lucide_icon("search"))
        .leading_icon_size(16.)
        .on_edit(|s: &mut Desktop| &mut s.search)
        .on_change(search_changed)
        .build(k)
        .key("chat-filter")
        .fill(crate::theme::control_on_card(k))
        .border(1., k.c.std_border)
        .w_full()
        .h(32.);
    let mut segments = k.clone();
    let state = status_picker(&mut segments, width, selected)
        .on_pick(|s: &mut Desktop, i, _| choose_state(s, i))
        .build(&segments)
        .w_full()
        .h(38.);
    col()
        .w_full()
        .gap(8.)
        .child(
            Button::new("New chat")
                .icon(&glyphs::PLUS)
                .variant(ButtonVariant::Ghost)
                .on_press_tx(new_chat)
                .build(k)
                .key("new-chat")
                .border(
                    1.,
                    if k.dark {
                        k.c.std_border
                    } else {
                        k.c.border_base
                    },
                )
                .fill(crate::theme::control_on_card(k))
                .shadow(1., 2., rune::Color::BLACK.alpha(0.05))
                .press_on_return()
                .justify_start()
                .pl(13.)
                .w_full()
                .h(36.),
        )
        .child(search)
        .child(
            col()
                .gap(6.)
                .w_full()
                .child(pick(
                    s,
                    k,
                    layers,
                    "Workspace view",
                    &VIEWS,
                    Some(s.filters.view()),
                ))
                .child(pick(
                    s,
                    k,
                    layers,
                    "Filter by agent",
                    &AGENTS,
                    s.filters.provider.as_deref(),
                )),
        )
        .child(state)
}

fn bar(
    key: String,
    name: impl Into<String>,
    p: Palette,
    press: impl Fn(&mut Desktop) + 'static,
) -> El {
    row()
        .key(key)
        .role("button")
        .focusable(true)
        .label(name)
        .press_on_return()
        .on_press(press)
        .items_center()
        .radius(8.)
        .hover_fill(p.hover)
        .focus_ring(2., -2., p.ring)
}
fn fold_arrow(open: bool, p: Palette) -> El {
    let name = if open {
        "chevron-down"
    } else {
        "chevron-right"
    };
    crate::branding::lucide(name, 16., p.muted)
}
fn heading(name: &str, p: Palette) -> El {
    text(name.to_owned())
        .font(TextStyle::new(14., 600.).family(rune::Family::Mono).lh(20.))
        .color(p.foreground)
        .truncate()
}
fn scroll(key: &str) -> El {
    col()
        .key(key.to_string())
        .w_full()
        .grow(1.)
        .min_h(0.)
        .shrink()
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
}
fn open_chat(s: &mut Desktop, id: &str) {
    if conversation::connected::open_row(s, id) {
        return;
    }
    s.workspace.protection_saved = None;
    s.workspace.live = false;
    conversation::leave(&mut s.workspace);
    s.workspace.draft.cancel_selection();
    s.workspace.draft.active = false;
    s.workspace.draft.starting = false;
    s.workspace.menu = None;
    receipts::leave(s);
    s.workspace.timeline_filters = Default::default();
    s.filters.session = Some(id.to_owned());
    s.workspace.activity = None;
    s.workspace.timeline = false;
    s.refresh();
}
fn chat(r: &Value, s: &Desktop, p: Palette, compact: bool, project: Option<&str>) -> El {
    let title = |r| conversation::connected::row_title(s, r).unwrap_or_else(|| title(r));
    let id = reference(r).to_owned();
    let tool = field(r, "tool");
    let agent = AGENTS.iter().find(|x| x.0 == tool).map_or(tool, |x| x.1);
    let origin = match field(r, "origin") {
        "background" => "Background · ",
        "subagent" => "Subagent · ",
        "unknown" => "Unconfirmed · ",
        _ => "",
    };
    let prefix = project.map(|name| format!("{name} · ")).unwrap_or_default();
    let mut subtitle = format!(
        "{prefix}{origin}{agent} · {}",
        crate::history::time(s, field(r, "updated_at"), true)
    );
    // What the chat waits for stands out from the rest of the line.
    let mut ask = None;
    if compact && waiting(r) {
        subtitle.push_str(" · ");
        let from = subtitle.len();
        subtitle.push_str("Waiting for you");
        ask = Some(
            rune::Span::new(from, subtitle.len())
                .bold()
                .color(p.primary),
        );
    }
    if !compact && project.is_none() {
        let rules = r["active_constraints"].as_u64().unwrap_or_default();
        subtitle.push_str(&format!(
            " · {rules} {}",
            if rules == 1 { "rule" } else { "rules" }
        ));
        if let Some(n) = r["recent_blocks"].as_u64().filter(|n| *n > 0) {
            subtitle.push_str(&format!(
                " · {n} recent {}",
                if n == 1 { "block" } else { "blocks" }
            ));
        }
    }
    let selected = !s.workspace.creating() && s.filters.session.as_deref() == Some(id.as_str());
    let mut button = bar(
        format!("chat-{compact}-{id}"),
        format!("{} {subtitle}", title(r)),
        p,
        move |s| open_chat(s, &id),
    )
    .grow(1.)
    .shrink()
    .min_w(0.)
    .gap(12.)
    .px(if compact { 8. } else { 16. })
    .h(if compact { 50. } else { 64. })
    .child(
        col()
            .min_w(0.)
            .shrink()
            .grow(1.)
            .gap(if compact { 0. } else { 2. })
            .child(
                label(
                    title(r),
                    14.,
                    if compact && !selected { 400. } else { 600. },
                    if compact {
                        p.secondary_text
                    } else {
                        p.foreground
                    },
                )
                .h(20.)
                .truncate(),
            )
            .child(
                label(subtitle, 12., 400., p.muted)
                    .spans(ask.into_iter().collect::<Vec<_>>())
                    .h(18.)
                    .truncate(),
            ),
    );
    if compact && s.workspace.favorite(reference(r)) {
        button = button.child(
            label("★", 12., 500., p.warning.fg)
                .label("Favorite")
                .key(format!("favorite-{}", reference(r))),
        );
    }
    if selected {
        button = button.current(rune::Current::Page).fill(p.sunken)
    }
    if !compact {
        let (status, fg, bg, border) = if waiting(r) {
            ("Waiting for you", p.info.fg, p.info.bg, p.info.border)
        } else if r["drifted"] == true {
            ("Off goal", p.warning.fg, p.warning.bg, p.warning.border)
        } else if matches!(field(&r["goal"], "status"), "released" | "complete") {
            ("Done", p.neutral.fg, p.neutral.bg, p.neutral.border)
        } else {
            ("On track", p.success.fg, p.success.bg, p.success.border)
        };
        button = button.child(
            row()
                .px(9.)
                .h(24.)
                .center()
                .radius(12.)
                .fill(bg)
                .border(1., border)
                .child(label(status, 12., 500., fg)),
        );
    }
    button
}
fn toggle(set: &mut HashSet<String>, id: &str) {
    if !set.remove(id) {
        set.insert(id.to_owned());
    }
}
fn project_list(s: &Desktop, p: Palette, groups: &[Project]) -> (El, bool) {
    let mut list = scroll("projects").gap(4.);
    let live = conversation::LiveRows::new(s, groups);
    let empty = groups.is_empty() && live.is_empty();
    if !empty {
        list = list.child(
            row()
                .px(8.)
                .h(18.)
                .w_full()
                .child(
                    text("Projects")
                        .font(TextStyle::new(12., 600.).family(rune::Family::Mono).lh(18.))
                        .color(p.muted)
                        .grow(1.),
                )
                .children(updating(s, p)),
        )
    }
    list = live.standalone(s, p, list);
    let mut leads = true;
    for group in groups {
        let folded = !group.reveal && s.workspace.folded.contains(&group.key);
        let key = group.key.clone();
        let name = if folded { "Expand" } else { "Collapse" };
        let fold = bar(
            format!("fold-{key}"),
            format!("{name} {}", group.label),
            p,
            move |s| toggle(&mut s.workspace.folded, &key),
        )
        .size(32., 32.)
        .expanded(!folded)
        .disabled(group.reveal)
        .center()
        .child(fold_arrow(!folded, p));
        let key = group.key.clone();
        let open = bar(
            format!("project-{key}"),
            format!("Open project {}", group.label),
            p,
            move |s| {
                conversation::leave(&mut s.workspace);
                s.workspace.draft.cancel_selection();
                s.workspace.draft.active = false;
                s.workspace.draft.starting = false;
                s.workspace.menu = None;
                if s.filters.session.is_some() {
                    back_to_list(s);
                }
                s.workspace.live = false;
                s.workspace.project = Some(key.clone());
            },
        )
        .min_w(0.)
        .grow(1.)
        .shrink()
        .h(32.)
        .px(8.)
        .child(
            label(group.label.clone(), 14., 600., p.secondary_text)
                .truncate()
                .min_w(0.)
                .grow(1.)
                .shrink(),
        )
        .child(label(group.count.to_string(), 12., 400., p.muted));
        let open = if !s.workspace.creating()
            && s.filters.session.is_none()
            && s.workspace.project.as_ref() == Some(&group.key)
        {
            open.current(rune::Current::Page).fill(p.info.bg)
        } else {
            open
        };
        let section = col()
            .w_full()
            .gap(1.)
            .child(row().w_full().child(fold).child(open));
        if folded {
            list = list.child(section);
            continue;
        }
        let mut items = col().min_w(0.).grow(1.).shrink().gap(1.);
        items = live.list(s, p, group, items);
        // Only the rows in sight are laid out and drawn, however many are
        // loaded.
        let mut rows = col().key(format!("chats-{}", group.key)).w_full().gap(1.);
        for item in &group.items {
            let mut line = row()
                // A tour points at the first chat.
                .key(if std::mem::take(&mut leads) {
                    "tour-chat".to_owned()
                } else {
                    format!("line-{}", reference(item.row))
                })
                .w_full()
                .items_center()
                .child(el().w(6. + 12. * item.depth.min(4) as f32));
            if item.children {
                let id = reference(item.row).to_owned();
                let expanded = item.required || s.workspace.expanded.contains(&id);
                let action = if expanded { "Collapse" } else { "Expand" };
                line = line.child(
                    bar(
                        format!("branch-{id}"),
                        format!("{action} subagents for {}", title(item.row)),
                        p,
                        move |s| toggle(&mut s.workspace.expanded, &id),
                    )
                    .size(32., 32.)
                    .center()
                    .expanded(expanded)
                    .disabled(item.required)
                    .child(fold_arrow(expanded, p)),
                );
            }
            rows = rows.child(line.child(chat(item.row, s, p, true, None)));
        }
        items = items.child(rows);
        list = list.child(
            section.child(
                row()
                    .w_full()
                    .child(el().w(12.))
                    .child(el().w(1.).fill(p.border))
                    .child(items),
            ),
        );
    }
    (list, empty)
}

fn prompt_text(prompt: &Value) -> Option<String> {
    let body = match field(prompt, "state") {
        "none" => return None,
        "withheld" => "Prompt withheld",
        "injected" => "Background task",
        "not_recorded" => "Your prompt stays in the cloud chat",
        "capture_disabled" => "Prompt capture was off",
        "captured" => {
            let command = field(prompt, "command");
            if !command.is_empty() {
                return Some(
                    format!("/{command} {}", field(prompt, "args"))
                        .trim_end()
                        .to_owned(),
                );
            }
            prompt["text"]
                .as_str()
                .filter(|t| !t.is_empty())
                .unwrap_or("Prompt unavailable")
        }
        _ => "Prompt unavailable",
    };
    Some(body.to_owned())
}

fn array(v: &Value) -> &[Value] {
    v.as_array().map_or(&[], Vec::as_slice)
}
/// One line of a turn, by its place in the document or in the turn's entries.
#[derive(Clone, Copy, Debug, PartialEq)]
enum TurnLine {
    Tool(usize),
    Entry(usize),
}
fn turn_lines(turn: &Value, items: &[Value], places: &HashMap<&str, usize>) -> Vec<TurnLine> {
    let time = |item: &Value| {
        let ts = item["at"]
            .as_str()
            .or_else(|| item["occurred_at"].as_str())
            .unwrap_or(field(item, "recorded_at"));
        DateTime::parse_from_rfc3339(ts).map_or(i64::MIN, |dt| dt.timestamp_millis())
    };
    let mut lines: Vec<_> = array(&turn["activity_ids"])
        .iter()
        .filter_map(|id| places.get(id.as_str()?).copied())
        .filter(|at| items[*at]["kind"] == "tool")
        .map(|at| (time(&items[at]), TurnLine::Tool(at)))
        .collect();
    let first = if turn["continued_before"] == true {
        lines.iter().map(|line| line.0).min().unwrap_or(i64::MIN)
    } else {
        i64::MIN
    };
    let entries = array(&turn["entries"]).iter().enumerate();
    lines.extend(
        entries
            .map(|(at, entry)| (time(entry), TurnLine::Entry(at)))
            .filter(|line| line.0 >= first),
    );
    lines.sort_by_key(|line| line.0);
    lines.into_iter().map(|line| line.1).collect()
}

// A timeline preview may be the prompt, output or review reason instead of tool input.
fn tool_input(item: &Value) -> Option<&str> {
    let availability = &item["content_availability"];
    let input = &availability["input"];
    if input["state"] != "captured"
        || !input["withheld_reason"].is_null()
        || availability["prompt"]["state"] == "captured"
    {
        return None;
    }
    item["preview"].as_str().filter(|value| !value.is_empty())
}

fn input_notice(item: &Value) -> &'static str {
    let tool = item["tool"]
        .as_str()
        .unwrap_or_else(|| field(item, "title"));
    if timeline_log::verb(tool) != timeline_log::Verb::Command {
        return "Input unavailable";
    }
    missing_command(&item["content_availability"]["input"])
}

fn missing_command(input: &Value) -> &'static str {
    match field(input, "state") {
        "captured" => "Input unavailable",
        "capture_disabled" => "Command capture was off.",
        "provider_unreported" => "No command was saved with this event.",
        "unreadable" => "Catalyst couldn’t read the saved command.",
        "not_recorded" => match field(input, "withheld_reason") {
            "safety_check_incomplete" => {
                "Catalyst withheld the command because the safety check didn’t finish."
            }
            "private_session" => "Catalyst didn’t save the command because this chat is private.",
            "private_response" => {
                "Catalyst withheld the command because it contained a private review response."
            }
            "redaction_failed" => {
                "Catalyst didn’t save the command because it couldn’t safely hide the private information in it."
            }
            "command_unavailable" => "Catalyst couldn’t find the command in what the agent sent.",
            _ => "The command wasn’t saved. This record doesn’t say why.",
        },
        _ => "The command wasn’t saved. This record doesn’t say why.",
    }
}

fn execution(item: &Value) -> Option<&'static str> {
    Some(match field(item, "execution") {
        "succeeded" => "It worked.",
        "failed" => "The tool failed.",
        "prevented" => "It didn’t run.",
        "cancelled" => "The tool was cancelled.",
        "started" => "The tool started.",
        "result_received" => "The tool returned a result.",
        "not_observed" | "unreported" => "We don’t know whether it ran.",
        _ => return None,
    })
}

pub(crate) fn full_session(s: &Desktop) -> bool {
    s.workspace.timeline && !s.workspace.creating() && s.filters.session.is_some()
}
pub(crate) fn session_icon(s: &Desktop, dark: bool) -> Option<El> {
    let id = s.filters.session.as_deref()?;
    let entry = rows_for_toolbar(s).find(|r| reference(r) == id)?;
    Some(crate::marks::small(field(entry, "tool"), dark))
}
pub(crate) fn back_from_session(s: &mut Desktop, tx: &mut Tx) {
    if !has_conversation(s) {
        receipts::leave(s);
        inspector::close(s);
        back_to_list(s);
        return;
    }
    let focus = s.workspace.activity.take();
    show_conversation(s);
    let focus = focus.map_or_else(
        || "checks-conversation".into(),
        |id| format!("activity-{id}"),
    );
    tx.focus_when_shown(focus, true);
}
/// Whether the open chat is in the list, which is what its conversation needs.
fn has_conversation(s: &Desktop) -> bool {
    rows_for_toolbar(s).any(|r| Some(reference(r)) == s.filters.session.as_deref())
}
fn show_conversation(s: &mut Desktop) {
    s.workspace.protection_saved = None;
    receipts::leave(s);
    inspector::close(s);
    s.workspace.timeline = false;
    s.workspace.goal = false;
    s.workspace.activity = None;
    let filtered = !s.workspace.timeline_filters.request().0.is_empty();
    s.workspace.timeline_filters = Default::default();
    if filtered {
        s.refresh()
    }
}
/// Whether the page shows one chat, in any of its views.
pub(crate) fn shows_chat(s: &Desktop) -> bool {
    full_session(s) || reading::shown(s) && has_conversation(s)
}
/// Shows the open chat's own page, with its goal or its timeline.
pub(crate) fn show_tab(s: &mut Desktop, goal: bool) {
    if s.filters.session.is_some() {
        receipts::leave(s);
        s.workspace.tour_tab(goal);
    }
}
pub(crate) fn shows_timeline(s: &Desktop) -> bool {
    full_session(s) && !s.workspace.goal && !s.workspace.receipts.open
}
pub(crate) fn session_tabs(s: &Desktop, p: Palette, width: f32) -> El {
    let mut tabs = row()
        .role("tablist")
        .label("Chat view")
        .w_full()
        .gap(if width < 900. { 4. } else { 16. })
        .h(36.)
        .items_center()
        .px(crate::shell::page_gutter(s, width))
        .scroll_x()
        .child(el().absolute(0., 35.).w_full().h(1.).fill(p.border));
    #[derive(Clone, Copy, PartialEq)]
    enum View {
        Conversation,
        Events,
        Log,
        Goal,
        Changes,
    }
    let shown = if !full_session(s) {
        View::Conversation
    } else if s.workspace.receipts.open {
        View::Changes
    } else if s.workspace.goal {
        View::Goal
    } else if s.workspace.timeline_filters.technical() {
        View::Log
    } else {
        View::Events
    };
    for (view, name, key) in [
        (View::Conversation, "Conversation", "checks-conversation"),
        (View::Events, "Events", "checks-timeline"),
        (View::Log, "Log", "checks-log"),
        (View::Goal, "Goal & rules", "checks-goal"),
        (View::Changes, "Changes made", "checks-receipts"),
    ] {
        if view == View::Changes && !receipts::eligible(s)
            || view == View::Conversation && !has_conversation(s)
        {
            continue;
        }
        let selected = view == shown;
        let mut tab = bar(key.into(), name, p, move |s| {
            if view != View::Goal {
                s.workspace.protection_saved = None;
            }
            match view {
                View::Conversation if full_session(s) => show_conversation(s),
                View::Conversation => {}
                View::Changes => receipts::open(s),
                _ => {
                    receipts::leave(s);
                    if !full_session(s) {
                        inspector::close(s);
                        s.workspace.activity = None;
                    }
                    (s.workspace.timeline, s.workspace.goal) = (true, view == View::Goal);
                    if view != View::Goal {
                        timeline_filters::show_log(s, view == View::Log);
                    }
                }
            }
        })
        .role("tab")
        .checked(selected)
        .h(28.)
        .px(if width < 900. { 7. } else { 9. })
        .radius(6.)
        .child(label(
            name,
            14.,
            500.,
            if selected { p.foreground } else { p.tab_text },
        ));
        if selected {
            // The strip clips the mark to one line, just above its own rule.
            tab = tab.child(el().absolute(0., 30.).w_full().h(1.).fill(p.primary))
        }
        tabs = tabs.child(tab)
    }
    tabs
}

/// The header's controls for the open chat page, before its actions menu.
pub(crate) fn session_controls(s: &Desktop, p: Palette, k: &Kit, window: f32) -> Vec<El> {
    let Some(id) = s.filters.session.as_deref().filter(|_| full_session(s)) else {
        return Vec::new();
    };
    let mut controls = timeline_filters::toolbar(s, p, k, window);
    if let Some(entry) = rows_for_toolbar(s).find(|r| reference(r) == id) {
        let doc = actions::detail(s).unwrap_or(entry);
        let state = if archived(entry) || archived(doc) {
            Some("Restored")
        } else {
            (doc["goal"]["status"] == "released").then_some("Released")
        };
        controls.extend(state.map(|name| crate::shell::badge(name, p.neutral, k)));
    }
    controls
}
#[cfg(test)]
pub(crate) use find::{find_words, finding};
pub(crate) use timeline_filters::drawer as filters_drawer;
#[cfg(test)]
pub(crate) use timeline_filters::filter_for_test;
pub(crate) fn poll_timeline(s: &mut Desktop, now: f64, tx: &mut Tx) -> bool {
    let found = find::poll(s, tx);
    timeline_filters::poll(s, tx) || timeline_reads::poll(s, now, tx) || found
}

fn timeline(s: &Desktop, p: Palette, k: &Kit, id: &str, window: f32, layers: &mut Vec<El>) -> El {
    if !s.workspace.receipts.open && !s.workspace.goal {
        return timeline_view::page(s, p, k, id, window);
    }
    let pane = scroll(&format!("timeline-{id}"))
        .scroll_anchor()
        .py(24.)
        .px(32.)
        .gap(10.);
    let session = rows_for_toolbar(s).find(|r| reference(r) == id);
    if s.workspace.receipts.open {
        return pane.child(receipts::view(s, p, k, window, layers));
    }
    let Some(session) = session else {
        return timeline_view::page(s, p, k, id, window);
    };
    if let Some(doc) = actions::detail(s) {
        return actions::full_goal_view(s, doc, p, k, layers);
    }
    pane.child(checks::goal(s, session, p).key("session-goal"))
}

#[allow(clippy::too_many_arguments)]
fn details(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    groups: &[Project],
    rows: &[&Value],
    partial: bool,
    window: f32,
    layers: &mut Vec<El>,
) -> El {
    if let Some(id) = &s.filters.session {
        if !s.workspace.timeline
            && let Some(session) = rows.iter().find(|r| reference(r) == id)
        {
            return reading::view(s, p, k, id, session, window);
        }
        return timeline(s, p, k, id, window, layers);
    }
    let mut pane = scroll("workspace-overview").px(32.).py(28.).gap(8.);
    if awaiting_list(s) && !adding(s) {
        return pane.child(label("Loading chats…", 14., 400., p.muted));
    }
    let project = groups
        .iter()
        .find(|g| Some(&g.key) == s.workspace.project.as_ref());
    let mut chats = Vec::new();
    if let Some(group) = project {
        let mut counts = row().gap(12.).w_full().max_w(448.);
        for (number, caption) in [
            (
                group.count,
                if partial {
                    "Loaded chats"
                } else if group.count == 1 {
                    "Chat"
                } else {
                    "Chats"
                },
            ),
            (group.waiting, "Waiting for you"),
        ] {
            counts = counts.child(
                col()
                    .grow(1.)
                    .padding(12.)
                    .radius(12.)
                    .border(1., p.border)
                    .fill(p.card)
                    .child(label(number.to_string(), 20., 600., p.foreground))
                    .child(label(caption, 12., 400., p.muted)),
            );
        }
        pane = pane.child(counts).child(
            row()
                .mt(16.)
                .items_center()
                .w_full()
                .child(heading("Chats", p).grow(1.))
                .child(label(
                    if group.waiting > 0 {
                        "Waiting for you first"
                    } else {
                        "Latest first"
                    },
                    12.,
                    400.,
                    p.muted,
                )),
        );
        chats.extend(group.items.iter().map(|i| i.row));
    } else {
        if rows.is_empty() {
            return pane.child(
                label(
                    if s.filters.all_activity {
                        "No matching activity."
                    } else {
                        "No matching chats."
                    },
                    14.,
                    400.,
                    p.muted,
                )
                .wrap(),
            );
        }
        pane = pane.child(heading("Recent chats", p));
        chats.extend(
            groups
                .iter()
                .flat_map(|g| g.items.iter().filter(|i| i.depth == 0).map(|i| i.row)),
        );
        chats.sort_by_key(|r| std::cmp::Reverse(field(r, "updated_at")));
        chats.truncate(8);
    }
    if chats.is_empty() {
        return pane;
    }
    let mut card = col()
        .w_full()
        .padding(1.)
        .border(1., p.border)
        .radius(12.)
        .fill(p.card);
    for (i, r) in chats.into_iter().enumerate() {
        if i > 0 {
            card = card.child(el().h(1.).w_full().fill(p.border))
        }
        let name = project.is_none().then(|| project_info(r).1);
        let indent = project.map_or(0., |group| group.items[i].depth.min(4) as f32 * 16.);
        card = card.child(
            row()
                .w_full()
                .pl(indent)
                .child(chat(r, s, p, false, name.as_deref())),
        );
    }
    pane.child(card)
}

fn parent_context<'a>(rows: &[&Value], previous: &'a [Value], doc: &'a Value) -> Vec<&'a Value> {
    let mut ids: HashSet<_> = rows.iter().map(|r| reference(r)).collect();
    let current = doc["ancestors"].as_array().map_or(&[][..], Vec::as_slice);
    current
        .iter()
        .chain(previous)
        .filter(|r| !reference(r).is_empty() && ids.insert(reference(r)))
        .collect()
}

/// The list answers what the filters ask for, whatever is read behind it.
#[cfg(test)]
pub(crate) fn lists_the_choice(s: &Desktop) -> bool {
    !awaiting_list(s) && !visible_projects(s).mismatch
}
pub(crate) fn load_more(s: &mut Desktop) {
    let Some(doc) = s.docs.get("sessions") else {
        return;
    };
    let Some(rows) = loaded(&s.workspace.previous, doc, &s.filters) else {
        return;
    };
    let page = &doc["page"];
    if page["number"].as_u64() >= page["pages"].as_u64() {
        return;
    }
    s.workspace.ancestors = parent_context(&rows, &s.workspace.ancestors, doc)
        .into_iter()
        .cloned()
        .collect();
    s.workspace.previous = rows.into_iter().cloned().collect();
    s.filters.as_of = Some(field(page, "as_of").to_string());
    s.filters.page = s.filters.page.max(1) + 1;
    if !s.relist() {
        s.refresh();
    }
}
/// The rows above the page a list was cut for, from that same list.
pub(crate) fn pages_before(s: &mut Desktop, list: Option<Value>) {
    let mut list = list.unwrap_or_default();
    let mut rows = |key: &str| match list[key].take() {
        Value::Array(rows) => rows,
        _ => Vec::new(),
    };
    s.workspace.previous = rows("sessions");
    s.workspace.ancestors = rows("ancestors");
}
/// Whether the next page of a list is being read.
fn adding(s: &Desktop) -> bool {
    awaiting_list(s) && s.filters.page > 1
}
/// A read beside the page can leave its list to the background.
fn reading_list(s: &Desktop) -> bool {
    s.loading || s.background.reads("sessions")
}
/// Whether there is no list to show yet. One that is read again stays.
fn awaiting_list(s: &Desktop) -> bool {
    reading_list(s) && !s.docs.contains_key("sessions")
}
/// Whether the list is the one from before, until the present one was read.
pub(crate) fn updating_list(s: &Desktop) -> bool {
    let list = s.docs.get("sessions");
    list.is_some_and(|list| list[crate::runtime::stored::LAST_KNOWN] == true)
}
/// Says so beside the title of a list.
pub(crate) fn updating(s: &Desktop, p: Palette) -> Option<El> {
    let words = || label("Updating chats…", 12., 400., p.muted).role("status");
    updating_list(s).then(words)
}
struct Projection<'a> {
    rows: Vec<&'a Value>,
    groups: Vec<Project<'a>>,
    more: bool,
    mismatch: bool,
    partial: bool,
}
impl Projection<'_> {
    fn first_chat(&self, s: &Desktop) -> bool {
        !awaiting_list(s)
            && !self.mismatch
            && self.rows.is_empty()
            && !s.filters.all_activity
            && s.filters.session.is_none()
            && s.workspace.project.is_none()
            && !self.partial
    }
}
fn first_chat_visible(s: &Desktop) -> bool {
    visible_projects(s).first_chat(s)
}
fn visible_projects(s: &Desktop) -> Projection<'_> {
    let f = &s.filters;
    let doc = s.docs.get("sessions");
    let page = doc.and_then(|d| loaded(&s.workspace.previous, d, f));
    let mismatch = page.is_none() && !reading_list(s);
    // The rows above a page that is still read stay where they are.
    let mut rows = page.unwrap_or_else(|| {
        let above = s.workspace.previous.iter();
        above.filter(|_| adding(s)).collect()
    });
    let more = doc.is_some_and(|d| d["page"]["number"].as_u64() < d["page"]["pages"].as_u64());
    let partial = more
        || doc
            .and_then(|d| d["page"]["total"].as_u64())
            .is_some_and(|total| total != rows.len() as u64);
    let mut context = HashSet::new();
    if let Some(doc) = doc.filter(|_| !mismatch) {
        let parents = parent_context(&rows, &s.workspace.ancestors, doc);
        context.extend(parents.iter().map(|r| reference(r)));
        rows.extend(parents);
    }
    rows.retain(|r| f.provider.as_ref().is_none_or(|v| r["tool"] == v.as_str()));
    let groups = projects(&rows, &s.workspace, f, &context);
    Projection {
        rows,
        groups,
        more,
        mismatch,
        partial,
    }
}
pub fn view(s: &Desktop, p: Palette, k: &Kit, window: f32) -> El {
    if s.workspace.timeline
        && !s.workspace.creating()
        && let Some(id) = s.filters.session.as_deref()
    {
        let mut layers = Vec::new();
        let page = timeline(s, p, k, id, window, &mut layers);
        return rune_kit::root(page, layers);
    }
    let [left, _, available, height] = s.workspace.bounds;
    let viewport = (available + left).max(1.);
    // Details beside the conversation take the place of the list when both do
    // not fit. The list comes back with them gone.
    let squeezed = inspector::needs_room(s, window);
    let collapsed = s.workspace.collapsed || squeezed;
    let width = list_width(viewport, available, s.workspace.fraction.unwrap_or(0.22));
    let f = &s.filters;
    let projection = visible_projects(s);
    let first_chat = projection.first_chat(s);
    let Projection {
        rows,
        groups,
        more,
        mismatch,
        partial,
    } = projection;
    let mut frame = row()
        .key("workspace-split")
        .on_layout(|s: &mut Desktop, bounds| s.workspace.bounds = bounds);
    let mut layers = vec![];
    if !collapsed {
        let filtered = f.provider.is_some() || f.state.is_some() || !f.search.trim().is_empty();
        let (mut list, empty) = project_list(s, p, &groups);
        if mismatch {
            list = list
                .child(label("The list of chats changed. Try again.", 14., 400., p.muted).wrap())
                .child(Button::new("Retry").on_press(reset).build(k));
        } else if empty {
            let msg = if awaiting_list(s) {
                "Loading chats…"
            } else if filtered {
                "No chats match."
            } else if more {
                "No matches in loaded chats."
            } else if f.all_activity {
                "No activity yet."
            } else if s.has_activity() {
                NO_CHATS
            } else {
                "No chats yet. Your first chat appears here."
            };
            list = list.child(
                text(msg)
                    .font(TextStyle::new(14., 400.).lh(20.))
                    .color(p.muted)
                    .px(8.)
                    .wrap(),
            );
            if !f.all_activity && !awaiting_list(s) {
                list = list.child(
                    Button::new("See all activity")
                        .variant(ButtonVariant::Ghost)
                        .on_press(|s: &mut Desktop| {
                            s.filters.all_activity = true;
                            reset(s);
                        })
                        .build(k),
                );
            }
        }
        if partial && !more && !mismatch {
            list = list
                .child(
                    label(
                        "The list changed. Refresh to check for updates.",
                        12.,
                        400.,
                        p.muted,
                    )
                    .wrap(),
                )
                .child(
                    Button::new("Refresh")
                        .variant(ButtonVariant::Ghost)
                        .on_press(reset)
                        .build(k),
                );
        }
        if adding(s) {
            list = list.child(
                Button::new("Loading…")
                    .variant(ButtonVariant::Outline)
                    .disabled(true)
                    .build(k),
            );
        }
        if more && !mismatch {
            list = list
                .child(label("Showing loaded chats only.", 12., 400., p.muted))
                .child(
                    Button::new("Load more")
                        .variant(ButtonVariant::Outline)
                        .on_press(load_more)
                        .build(k),
                )
                .child(
                    Button::new("Refresh")
                        .variant(ButtonVariant::Ghost)
                        .on_press(reset)
                        .build(k),
                );
        }
        if filtered {
            list = list.child(
                Button::new("Clear filters")
                    .variant(ButtonVariant::Ghost)
                    .on_press(|s: &mut Desktop| {
                        s.workspace.search_due = None;
                        s.search = TextEdit::new("");
                        s.filters.search.clear();
                        s.filters.provider = None;
                        s.filters.state = None;
                        reset(s);
                    })
                    .build(k),
            );
        }
        frame = frame.child(
            col()
                .key("chat-list")
                .role("navigation")
                .label("Projects")
                .w(width)
                .h_full()
                .px(10.)
                .pt(12.)
                .gap(14.)
                .fill(p.sidebar)
                .child(controls(s, k, &mut layers, width))
                .children(live_now::button(s, p))
                .child(list),
        );
    }
    let pane = if s.workspace.live {
        live_now::view(
            s,
            p,
            k,
            if collapsed {
                available
            } else {
                (available - width).max(0.)
            },
        )
    } else if s.workspace.creating() || conversation::current(s).is_some() || first_chat {
        new_chat::view(s, p, k, &rows, &mut layers)
    } else {
        details(s, p, k, &groups, &rows, partial, window, &mut layers)
    };
    frame = frame.child(
        col()
            .grow(1.)
            .shrink()
            .min_w(0.)
            .min_h(0.)
            .h_full()
            .child(pane),
    );
    if !collapsed {
        frame = frame.child(grip(width, viewport, available, p))
    }
    let (name, arrow, x) = if collapsed {
        ("Show chat list", &glyphs::CHEVRON_RIGHT, 4.)
    } else {
        ("Hide chat list", &glyphs::CHEVRON_LEFT, width - 12.)
    };
    if squeezed {
        return frame.children(layers);
    }
    frame
        .child(
            bar("chat-list-toggle".into(), name, p, |s| {
                s.workspace.collapsed = !s.workspace.collapsed
            })
            .absolute(x, ((height - 36.) / 2.).max(0.))
            .size(24., 36.)
            .radius(12.)
            .fill(p.card)
            .border(1., p.border)
            .center()
            .child(rune::icon(arrow, 20.).color(p.muted).a11y_hidden()),
        )
        .children(layers)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;
    #[test]
    fn a_connected_tool_is_named_by_its_service_and_action() {
        let item = json!({"tool":"mcp__claude_ai_Atlassian_Rovo__search"});
        assert_eq!(checks::tool_label(&item), "Atlassian Rovo · search");
    }

    #[test]
    fn only_checked_tools_count_toward_the_goal() {
        let items = json!([{"kind":"tool","status":"ok"},{"kind":"tool","status":"allowed"},{"kind":"tool","status":"held"},{"kind":"tool","status":"warning"},{"kind":"tool","status":"not_checked"},{"kind":"lifecycle","status":"blocked"}]);
        assert_eq!(checks::counts(array(&items)), [2, 1, 1]);
    }

    #[test]
    fn search_shortcut_reveals_and_focuses_the_collapsed_chat_list() {
        let mut s = Desktop::default();
        s.nav.go(crate::Section::Workspace);
        s.scope = crate::startup::Route::Ready;
        s.workspace.collapsed = true;
        let mut rt = rune::Runtime::new(s, crate::view, (1100., 800.), rune::Env::new(false, 1.));
        rt.frame(0.);
        rt.update(focus_search);
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
        assert!(!rt.state.workspace.collapsed);
        rt.ime(rune::Ime::Commit("billing".into()));
        rt.frame(0.);
        assert_eq!(rt.state.search.text, "billing");
    }

    #[test]
    fn narrowest_list_keeps_all_four_status_labels() {
        let mut kit = crate::theme::kit(false);
        let filters = status_picker(&mut kit, 264., Some(0));
        assert!(filters.labels_fit(&kit));
        let metrics = kit.metrics.segmented.unwrap();
        assert_eq!(metrics.height - 2. * metrics.inset, 32.);
    }

    #[test]
    fn recorded_prompts_never_display_uncaptured_text() {
        for (state, expected) in [
            ("none", None),
            ("withheld", Some("Prompt withheld")),
            ("injected", Some("Background task")),
            ("not_recorded", Some("Your prompt stays in the cloud chat")),
            ("capture_disabled", Some("Prompt capture was off")),
        ] {
            let prompt = json!({"state":state,"text":"excluded","command":"excluded"});
            assert_eq!(prompt_text(&prompt).as_deref(), expected);
        }
        assert_eq!(
            prompt_text(&json!({"state":"captured","command":"review","args":"files"})).as_deref(),
            Some("/review files")
        );
    }

    #[test]
    fn continued_history_keeps_loaded_tools_and_later_messages() {
        let item = json!({"kind":"tool","activity_id":"tool","recorded_at":"2026-05-17T13:00:00Z"});
        let group = json!({"activity_ids":["tool"],"continued_before":true,"entries":[
            {"activity_id":"after","kind":"message","at":"2026-05-17T13:10:00Z"},
            {"activity_id":"before","kind":"reply","at":"2026-05-17T12:59:00Z"}]});
        let lines = turn_lines(&group, &[item], &HashMap::from([("tool", 0)]));
        assert_eq!(lines, [TurnLine::Tool(0), TurnLine::Entry(0)]);
    }
    #[test]
    fn split_preserves_chosen_fraction_across_clamps() {
        assert_eq!(list_width(960., 736., 0.22), 264.);
        assert_eq!(list_width(1440., 1216., 0.5), 576.);
        assert_eq!(list_width(1440., 760., 0.4), 440.);
        assert_eq!(list_width(1200., 920., 0.25), 300.);
    }

    #[test]
    fn grouped_worktrees_archive_and_duplicate_names_remain_distinct() {
        let rows = [
            json!({"session_ref":"1","project_root":"/code/api"}),
            json!({"session_ref":"2","project_root":"/tmp/tree","project_group_root":"/code/api/","pending_question":true}),
            json!({"session_ref":"3","project_root":"/code/api","archived":true}),
            json!({"session_ref":"4","project_root":"C:\\src\\api"}),
        ];
        let groups = projects(
            &rows.iter().collect::<Vec<_>>(),
            &State::default(),
            &Filters::default(),
            &HashSet::new(),
        );
        assert_eq!(groups.len(), 3);
        assert_eq!(groups[0].label, "/code/api");
        assert_eq!(groups[0].items[0].row["session_ref"], "2");
        assert_eq!(groups[1].label, "api (archived)");
        assert_eq!(groups[2].label, "C:\\src\\api");
    }

    #[test]
    fn page_boundary_and_reference_identity_control_merges() {
        let mut f = Filters::default();
        let first = json!({"page":{"number":1,"as_of":"a","pages":2},"sessions":[{"session_ref":"one","session_id":"same"},{"session_ref":"two","session_id":"same"}]});
        let page = loaded(&[], &first, &f).unwrap();
        assert_eq!(page.len(), 2);
        let previous: Vec<_> = page.into_iter().cloned().collect();
        f.page = 2;
        f.as_of = Some("a".into());
        assert!(loaded(&previous, &first, &f).is_none());
        let mut second = json!({"page":{"number":2,"as_of":"b","pages":2},"sessions":[{"session_ref":"one","updated_at":"new"}]});
        assert!(loaded(&previous, &second, &f).is_none());
        second["page"]["as_of"] = json!("a");
        let merged = loaded(&previous, &second, &f).unwrap();
        assert_eq!(merged.len(), 2);
        assert_eq!(merged[0]["updated_at"], "new");
    }

    #[test]
    fn parent_context_expands_for_waiting_children_without_inflating_counts() {
        let parent = json!({"session_ref":"parent","tool":"muse","project_root":"/project"});
        let child = json!({"session_ref":"child","tool":"muse","origin":"subagent","parent_session_ref":"parent","pending_question":true});
        let groups = projects(
            &[&child, &parent],
            &State::default(),
            &Filters::default(),
            &HashSet::from(["parent"]),
        );
        assert_eq!(groups.len(), 1);
        assert_eq!(groups[0].count, 1);
        assert_eq!(groups[0].waiting, 1);
        assert_eq!(groups[0].items.len(), 2);
        assert!(groups[0].items[0].required);
        assert_eq!(groups[0].items[1].depth, 1);
    }

    #[test]
    fn malformed_cycles_and_cross_provider_children_remain_reachable() {
        let a = json!({"session_ref":"a","tool":"codex","origin":"subagent","parent_session_ref":"b","project_root":"/project"});
        let b = json!({"session_ref":"b","tool":"codex","origin":"subagent","parent_session_ref":"a","project_root":"/project"});
        let c = json!({"session_ref":"c","tool":"claude-code","origin":"subagent","parent_session_ref":"a","project_root":"/project"});
        let groups = projects(
            &[&a, &b, &c],
            &State::default(),
            &Filters::default(),
            &HashSet::new(),
        );
        assert_eq!(groups[0].items.len(), 3);
        assert!(groups[0].items.iter().all(|item| item.depth == 0));
    }

    #[test]
    fn timeline_must_belong_to_current_session_and_supported_projection() {
        let doc = json!({"session_ref":"a","mode":"list","projection_version":2,"items":[]});
        assert!(timeline_items(&doc, "a").is_some());
        assert!(timeline_items(&doc, "b").is_none());
        assert!(timeline_items(&json!({"session_ref":"a","items":[]}), "a").is_none());
    }
}

#[cfg(test)]
mod navigation_tests {
    use super::*;
    #[test]
    fn leaving_a_selected_chat_returns_to_its_project_before_all_projects() {
        let mut s = Desktop::default();
        s.nav.go(crate::Section::Workspace);
        s.filters.session = Some("example".into());
        s.docs.insert("sessions",serde_json::json!({"sessions":[{"project_root":"/workspace/product","tool":"codex","session_ref":"example","pending_question":true,"goal":{"text":"Check navigation"}}]}));
        let (title, subtitle) = toolbar(&s);
        assert_eq!(title, "Check navigation");
        assert_eq!(subtitle, "product · Codex · Waiting for you");
        back_to_list(&mut s);
        assert_eq!(toolbar(&s).0, "product");
        assert!(s.filters.session.is_none());
        back_to_list(&mut s);
        assert_eq!(toolbar(&s).0, "Workspace");
        assert!(!has_parent(&s));
    }
}

#[cfg(test)]
mod parity_tests {
    use super::*;
    use serde_json::json;
    #[test]
    fn selected_subagent_and_search_reveal_the_owning_project_without_unfolding_it() {
        let mut s = Desktop::default();
        let parent = json!({"session_ref":"parent","tool":"codex","project_root":"/code/owner"});
        let key = project_info(&parent).0;
        s.workspace.folded.insert(key.clone());
        s.docs.insert("sessions",json!({"page":{"number":1,"as_of":"snapshot","total":1},"sessions":[
            {"session_ref":"child","tool":"codex","origin":"subagent","parent_session_ref":"parent","project_root":"/tmp/other"}
        ],"ancestors":[parent]}));
        s.filters.session = Some("child".into());
        assert!(visible_projects(&s).groups[0].reveal);
        back_to_list(&mut s);
        assert_eq!(toolbar(&s), ("owner".into(), "Project · 1 chat".into()));
        assert!(!visible_projects(&s).groups[0].reveal);
        s.filters.search = "code".into();
        assert!(visible_projects(&s).groups[0].reveal);
        assert!(s.workspace.folded.contains(&key));
    }
    #[test]
    fn typing_waits_for_the_latest_edit_and_clearing_is_immediate() {
        let mut s = Desktop::default();
        s.nav.go(crate::Section::Workspace);
        let mut tx = Tx::default();
        s.search = TextEdit::new("open");
        search_changed(&mut s, &mut tx);
        assert!(!poll_search(&mut s, &mut tx));
        assert_eq!(s.generation, 0);
        s.search = TextEdit::new(" openbox ");
        search_changed(&mut s, &mut tx);
        s.workspace.search_due = Some(0.);
        assert!(poll_search(&mut s, &mut tx));
        assert_eq!(s.filters.search, "openbox");
        assert!(!poll_search(&mut s, &mut tx));
        s.search = TextEdit::new("");
        search_changed(&mut s, &mut tx);
        assert!(s.filters.search.is_empty());
        assert_eq!(s.generation, 2);
    }

    #[test]
    fn tool_input_must_be_captured_and_distinct_from_a_prompt_or_result() {
        let mut item = json!({"kind":"tool","tool":"exec_command","preview":"some preview","content_availability":{"input":{"state":"capture_disabled"}}});
        assert_eq!(tool_input(&item), None);
        assert_eq!(input_notice(&item), "Command capture was off.");
        item["content_availability"]["input"]["state"] = json!("captured");
        assert_eq!(tool_input(&item), Some("some preview"));
        item["content_availability"]["prompt"] = json!({"state":"captured"});
        assert_eq!(tool_input(&item), None);
        item["content_availability"]["prompt"] = Value::Null;
        item["content_availability"]["input"]["withheld_reason"] = json!("private_session");
        assert_eq!(tool_input(&item), None);
    }
}

#[cfg(test)]
mod tab_tests {
    use super::*;

    #[test]
    fn only_the_open_chat_view_is_marked_as_selected() {
        let mut s = Desktop::default();
        s.nav.go(crate::Section::Workspace);
        s.scope = crate::startup::Route::Ready;
        s.filters.session = Some("chat".into());
        s.docs.insert(
            "sessions",
            serde_json::json!({"sessions":[{"session_ref":"chat","tool":"codex"}]}),
        );
        s.workspace.open_timeline(None);
        let p = Palette::new(false);
        let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
        for (goal, open) in [(false, "checks-timeline"), (true, "checks-goal")] {
            rt.state.workspace.goal = goal;
            rt.update(|_, _| {});
            rt.frame(0.);
            rt.settle_all();
            rt.frame(0.);
            assert!(rt.presented("checks-receipts").is_some());
            let marks: Vec<_> = rt
                .elements()
                .into_iter()
                .filter(|e| e.fill == p.primary && e.rect[3] == 1.)
                .map(|e| e.rect[0])
                .collect();
            assert_eq!(marks, [rt.presented(open).unwrap().0[0]], "{open}");
        }
    }
}
