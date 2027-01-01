//! Session task reads retain the conversation and are bound to its selection.
use super::*;
use crate::{
    costs,
    data::{self, Documents, Query},
    startup::Route,
};
use std::sync::atomic::Ordering;

#[derive(Default)]
pub(super) struct State {
    pub(super) open: bool,
    session: String,
    task: Option<String>,
    pending: Option<u64>,
    failed: bool,
    page: usize,
    details: bool,
}

pub(crate) fn is_request(queries: &[Query]) -> bool {
    matches!(
        queries.first().map(|q| q.name),
        Some("session_status" | "session_task_item")
    )
}

pub(super) fn eligible(s: &Desktop) -> bool {
    s.scope == Route::Ready
        && s.nav.current() == crate::Section::Workspace
        && !s.in_setup
        && !s.workspace.creating()
        && s.filters
            .session
            .as_deref()
            .is_some_and(|id| rows_for_toolbar(s).any(|r| reference(r) == id && !archived(r)))
        && !s.docs.get("session_detail").is_some_and(archived)
}

fn cancel(s: &mut Desktop) {
    if s.workspace.receipts.pending.take() == Some(s.generation) {
        s.cancel.store(true, Ordering::Release);
        s.generation += 1;
        s.loading = false;
    }
}
pub(crate) fn leave(s: &mut Desktop) {
    cancel(s);
    s.task_editor.forget();
    s.workspace.receipts = State::default();
    for key in [
        "session_status",
        "session_receipt",
        "session_items",
        "session_task_item",
        "session_task",
        "session_outcomes",
    ] {
        s.docs.remove(key);
    }
}
pub(crate) fn refresh_if_open(s: &mut Desktop) -> bool {
    if !s.workspace.receipts.open {
        return false;
    }
    if !eligible(s)
        || !s.workspace.timeline
        || s.filters.session.as_ref() != Some(&s.workspace.receipts.session)
    {
        leave(s);
        return false;
    }
    open(s);
    true
}
pub(crate) fn open(s: &mut Desktop) {
    if !eligible(s) {
        return;
    }
    governance::cancel_cost(s);
    inspector::close(s);
    leave(s);
    let id = s.filters.session.clone().unwrap();
    s.workspace.open_timeline(None);
    s.workspace.receipts.open = true;
    s.workspace.receipts.session = id.clone();
    dispatch(s, data::session_receipts(&id, None));
}
/// Reads the list again behind what is shown. An open task keeps the snapshot
/// it was opened with.
pub(crate) fn reread(s: &mut Desktop) {
    if !eligible(s) || !s.workspace.receipts.open || s.workspace.receipts.task.is_some() {
        return;
    }
    s.task_editor.forget();
    let queries = data::session_receipts(&s.workspace.receipts.session, None);
    dispatch(s, queries);
}
fn select(s: &mut Desktop, id: &str) {
    if !eligible(s)
        || !s.workspace.receipts.open
        || s.filters.session.as_ref() != Some(&s.workspace.receipts.session)
    {
        return;
    }
    let Some(items) = s.docs.get("session_items") else {
        return;
    };
    if !array(&items["data"]["items"]).iter().any(|v| v["id"] == id) {
        return;
    }
    let Some(seq) = items["data"]["sequence"].as_u64() else {
        return;
    };
    let queries = data::session_receipts(&s.workspace.receipts.session, Some((id, seq)));
    s.workspace.receipts.task = Some(id.to_owned());
    s.docs.remove("session_task");
    s.docs.remove("session_task_item");
    dispatch(s, queries);
}
fn dispatch(s: &mut Desktop, queries: Vec<Query>) {
    cancel(s);
    s.cancel.store(true, Ordering::Release);
    s.generation += 1;
    s.workspace.receipts.pending = Some(s.generation);
    s.workspace.receipts.failed = false;
    s.carry_over();
    s.loading = true;
    #[cfg(any(test, feature = "fixture-preview"))]
    if let Some(tape) = &s.preview {
        let result = tape.read_page(s, queries, None);
        accept(s, s.generation, result);
        return;
    }
    if s.reader.is_some() {
        s.submit(queries, Default::default(), s.scope)
    } else {
        accept(s, s.generation, Err("unavailable".into()))
    }
}
pub(crate) fn accept(s: &mut Desktop, generation: u64, result: Result<Documents, String>) {
    if generation != s.generation || s.workspace.receipts.pending != Some(generation) {
        return;
    }
    s.workspace.receipts.pending = None;
    s.loading = false;
    if !eligible(s) || s.filters.session.as_ref() != Some(&s.workspace.receipts.session) {
        leave(s);
        return;
    }
    match result {
        Ok(mut docs) => {
            for name in [
                "session_status",
                "session_receipt",
                "session_items",
                "session_task_item",
                "session_task",
                "session_outcomes",
            ] {
                if let Some(value) = docs.remove(name) {
                    s.docs.insert(name, value);
                }
            }
        }
        Err(_) => s.workspace.receipts.failed = true,
    }
}
fn number(value: &Value) -> String {
    value
        .as_u64()
        .map(costs::count)
        .unwrap_or_else(|| "Unknown".into())
}

fn card(title: &str, p: Palette) -> El {
    col()
        .w_full()
        .radius(12.)
        .border(1., p.border)
        .fill(p.card)
        .padding(1.)
        .shadow(1., 2., rune::Color::BLACK.alpha(0.10))
        .child(
            row()
                .w_full()
                .h(56.)
                .px(24.)
                .items_center()
                .child(crate::shell::heading(title, p)),
        )
        .child(el().w_full().h(1.).fill(p.border))
}
fn coverage(p: Palette, summary: &Value, status: &Value, windows: bool, details: bool) -> El {
    let mut lines = Vec::new();
    let c = &summary["coverage"];
    let pending = status["pending_collections"].as_u64().unwrap_or_default();
    if pending > 0 {
        lines.push(format!(
            "Across this {}, {pending} usage {} still being counted. Refresh in a minute.",
            if windows { "PC" } else { "Mac" },
            if pending == 1 {
                "record is"
            } else {
                "records are"
            }
        ));
    }
    if summary["coding"]["units"] == 0 {
        lines.push("No usage recorded for this selection.".into());
    }
    for (v, one, many, description) in [
        (
            &c["source_gaps"],
            "source gap",
            "source gaps",
            ". Catalyst couldn’t read some usage. Newer usage may still show.",
        ),
        (
            &summary["coding"]["unknown_units"],
            "coding record",
            "coding records",
            " did not report a token total.",
        ),
        (
            &summary["coding"]["unpriced_units"],
            "coding record has",
            "coding records have",
            " no cost estimate. Available tokens are still counted.",
        ),
        (
            &summary["unassigned"]["units"],
            "record has",
            "records have",
            " no work label yet. Catalyst labels them automatically as it can. Renaming work does not change usage.",
        ),
        (
            &c["analysis_failed"],
            "classification job",
            "classification jobs",
            " failed. Catalyst still labels that work automatically, as best it can.",
        ),
        (
            &c["analysis_pending"],
            "classification job is",
            "classification jobs are",
            " queued or running.",
        ),
        (
            &c["analysis_retry_pending"],
            "failed job is",
            "failed jobs are",
            " waiting for a retry.",
        ),
        (
            &c["analysis_interrupted"],
            "classification job was",
            "classification jobs were",
            " interrupted. Catalyst will try again or label the work itself.",
        ),
        (
            &c["analysis_abstained"],
            "classification job",
            "classification jobs",
            " could not use the available context. Catalyst labels that work automatically, as best it can.",
        ),
        (
            &c["analysis_completed"],
            "classification job",
            "classification jobs",
            " completed. Reported usage is counted separately.",
        ),
        (
            &c["incomplete_attempts"],
            "analysis attempt has",
            "analysis attempts have",
            " no recorded finish. Their usage is incomplete.",
        ),
        (
            &c["failed_attempts"],
            "recorded analysis attempt",
            "recorded analysis attempts",
            " failed.",
        ),
        (
            &summary["uncertain"]["units"],
            "observation is",
            "observations are",
            " excluded to avoid adding uncertain or overlapping usage.",
        ),
        (
            &c["unlinked"],
            "older record couldn’t be matched to a chat, so it appears",
            "older records couldn’t be matched to a chat, so they appear",
            " only in Costs.",
        ),
        (
            &summary["session_aggregates"]["units"],
            "session aggregate is",
            "session aggregates are",
            " kept separately from individual calls.",
        ),
    ] {
        if let Some(n) = v.as_u64().filter(|n| *n > 0) {
            lines.push(format!(
                "{n} {}{description}",
                if n == 1 { one } else { many }
            ))
        }
    }
    let mut content = col().w_full().gap(8.).px(24.).py(16.);
    for message in lines {
        content = content.child(
            text(message)
                .font(TextStyle::new(14., 400.).lh(20.))
                .color(p.foreground)
                .wrap(),
        )
    }
    let reasons: Vec<_> = c["reasons"]
        .as_object()
        .into_iter()
        .flatten()
        .map(|(reason, n)| format!("•  {}: {n}", reason.replace('_', " ")))
        .collect();
    if !reasons.is_empty() {
        content = content.child(
            row()
                .key("coverage-details")
                .role("button")
                .label("Details")
                .expanded(details)
                .focusable(true)
                .press_on_return()
                .focus_ring(2., 0., p.ring)
                .radius(4.)
                .items_center()
                .gap(4.)
                .on_press(|s: &mut Desktop| {
                    s.workspace.receipts.details = !s.workspace.receipts.details
                })
                .child(
                    crate::branding::lucide("chevron-right", 16., p.muted).rotate(if details {
                        std::f32::consts::FRAC_PI_2
                    } else {
                        0.
                    }),
                )
                .child(label("Details", 14., 500., p.foreground)),
        );
        if details {
            for reason in reasons {
                content = content.child(label(reason, 14., 400., p.foreground).wrap().pl(20.));
            }
        }
    }
    card("What is recorded", p).key("receipt-coverage").child(
        content.child(
            label(
                "This only covers what Catalyst recorded.",
                12.,
                400.,
                p.muted,
            )
            .h(18.),
        ),
    )
}

pub(crate) fn show_timeline(s: &mut Desktop) {
    leave(s);
    s.workspace.open_timeline(None);
}

pub(super) fn view(s: &Desktop, p: Palette, k: &Kit, window: f32, layers: &mut Vec<El>) -> El {
    let state = &s.workspace.receipts;
    let mut body = col().key("session-receipts").w_full().gap(24.);
    // The list stays while it is read again after a change.
    let listed = state.task.is_none() && s.docs.contains_key("session_items");
    if state.pending.is_some() && !listed {
        return body.child(label("Loading tasks…", 14., 400., p.muted).role("status"));
    }
    let back = || crate::shell::button(k, "‹ Tasks", open).key("back-to-session-tasks");
    if state.failed {
        let message = if state.task.is_some() {
            "This task is no longer available."
        } else {
            "This session’s tasks are unavailable."
        };
        return body
            .child(label(message, 14., 400., p.danger.fg).role("alert"))
            .child(if state.task.is_some() {
                back()
            } else {
                crate::shell::button(k, "Try again", open)
            });
    }
    let outcomes = s.docs.get("session_outcomes").unwrap_or(&Value::Null);
    if let Some(id) = &state.task {
        let items = &s.docs["session_task_item"]["data"]["items"];
        let name = array(items)
            .iter()
            .find(|item| item["id"] == id.as_str())
            .map_or("Task", |item| field(item, "title"));
        let tasks = row()
            .key("back-to-session-tasks")
            .role("button")
            .label("Tasks")
            .focusable(true)
            .press_on_return()
            .focus_ring(2., 0., p.ring)
            .hover_fill(k.c.hover)
            .radius(8.)
            .h(32.)
            .px(12.)
            .gap(6.)
            .items_center()
            .on_press(open)
            .child(crate::branding::icon("Back", p.muted))
            .child(label("Tasks", 14., 500., p.muted));
        let head = row()
            .w_full()
            .items_center()
            .gap(8.)
            .child(tasks)
            .child(label("/", 14., 400., p.muted).a11y_hidden())
            .child(
                crate::shell::heading(name, p)
                    .role("heading")
                    .truncate()
                    .min_w(0.)
                    .shrink(),
            )
            .child(el().grow(1.))
            .child(
                row()
                    .key("receipt-timeline")
                    .role("button")
                    .label("Open timeline")
                    .focusable(true)
                    .press_on_return()
                    .focus_ring(2., 0., p.ring)
                    .radius(8.)
                    .h(32.)
                    .px(12.)
                    .items_center()
                    .on_press(show_timeline)
                    .child(label("Open timeline", 14., 500., p.primary)),
            );
        return col()
            .key("session-receipts")
            .w_full()
            .gap(16.)
            .child(head)
            .child(costs::receipt_body(
                s,
                p,
                k,
                id,
                &s.docs["session_task"]["data"],
                items,
                &outcomes[id]["data"],
                // Four across once the page has the room for them.
                [
                    if window >= 1184. { 4 } else { 2 },
                    if window >= 1106. { 4 } else { 2 },
                ],
                layers,
            ));
    }
    if let Some(message) = s.task_editor.error() {
        body = body.child(crate::shell::error_note(message.to_owned(), p, k).w_full());
    }
    let data = &s.docs["session_items"]["data"];
    let summary = &s.docs["session_receipt"]["data"]["summary"];
    let coding = &summary["coding"];
    let mut metrics = row().key("receipt-metrics").w_full().gap(16.).flex_wrap();
    let cost_label = if coding["unpriced_units"].as_u64().unwrap_or(0) > 0
        && coding["priced_units"].as_u64().unwrap_or(0) > 0
    {
        "Estimated cost (so far)"
    } else {
        "Estimated cost"
    };
    for (title, value) in [
        (cost_label, costs::work_cost(coding)),
        ("Tokens", number(&coding["tokens"]["total"])),
        ("Tasks", number(&data["total"])),
    ] {
        metrics = metrics.child(
            col()
                .min_w(130.)
                .w(0.)
                .h(122.)
                .grow(1.)
                .padding(25.)
                .gap(8.)
                .shadow(1., 2., rune::Color::BLACK.alpha(0.10))
                .radius(12.)
                .border(1., p.border)
                .fill(p.card)
                .child(label(title, 14., 400., p.muted).h(20.))
                .child(
                    text(value)
                        .font(TextStyle::new(36., 600.).mono().lh(44.).tracking(-0.9))
                        .color(p.foreground)
                        .truncate(),
                ),
        )
    }
    let items = array(&data["items"]);
    let mut list = card("Tasks", p).key("receipt-tasks");
    let mut grid = col().w_full().role("table").label("Tasks").child(
        row()
            .px(24.)
            .h(42.)
            .items_center()
            .fill(p.sunken)
            .w_full()
            .gap(48.)
            .child(label("Task", 12., 500., p.muted).grow(1.))
            .child(
                row()
                    .w(86.)
                    .justify_end()
                    .child(label("Chat cost", 12., 500., p.muted)),
            )
            .child(label("Commits", 12., 500., p.muted).w(50.))
            .child(label("vs typical", 12., 500., p.muted).w(56.))
            .child(el().w(32.)),
    );
    if items.is_empty() {
        grid = grid.child(label("No tasks yet", 14., 500., p.muted).py(16.))
    }
    for item in items.iter().skip(state.page * 10).take(10) {
        let id = field(item, "id").to_owned();
        let mut cost = costs::work_cost(&item["totals"]);
        if cost != "—" && item["totals"]["unpriced_units"].as_u64().unwrap_or(0) > 0 {
            cost.push_str(" priced so far");
        }
        let commits = outcomes[&id]["data"]["linked"]
            .as_u64()
            .map(costs::count)
            .unwrap_or_else(|| "Unavailable".into());
        let typical = costs::ratio(&item["whole_item_totals"], &item["baseline"])
            .unwrap_or_else(|| "—".into());
        let title = field(item, "title");
        grid = grid.child(el().w_full().h(1.).fill(p.border)).child(
            row()
                .w_full()
                .items_center()
                .pr(24.)
                .gap(48.)
                .child(
                    bar(format!("session-task-{id}"), title, p, move |s| {
                        select(s, &id)
                    })
                    .grow(1.)
                    .shrink()
                    .min_w(0.)
                    .gap(48.)
                    .pl(24.)
                    .min_h(62.)
                    .py(10.)
                    .child(
                        col()
                            .grow(1.)
                            .min_w(0.)
                            .shrink()
                            .child(costs::task_edit::title(item, p, k, true))
                            .child(label(
                                format!(
                                    "{} · {}",
                                    costs::group_name(
                                        &Value::Null,
                                        "work_type",
                                        field(item, "type")
                                    ),
                                    if item["provenance"] != "provisional"
                                        && field(item, "title_source").is_empty()
                                    {
                                        "Named by you"
                                    } else {
                                        "Automatic"
                                    }
                                ),
                                12.,
                                400.,
                                p.muted,
                            )),
                    )
                    .child(
                        row().w(86.).justify_end().child(
                            label(cost, 14., 400., p.foreground)
                                .key("chat-cost-value")
                                .wrap(),
                        ),
                    )
                    .child(label(commits, 14., 400., p.muted).w(50.))
                    .child(
                        row()
                            .w(56.)
                            .justify_end()
                            .child(label(typical, 14., 400., p.muted).key("task-comparison")),
                    ),
                )
                .child(costs::task_edit::menu(s, p, k, item, layers, select, false)),
        );
    }
    list = list.child(grid);
    if items.len() > 10 {
        let page = state.page;
        let pages = items.len().div_ceil(10);
        list = list.child(
            row()
                .gap(8.)
                .items_center()
                .child(
                    crate::shell::button(k, "Previous", move |s| {
                        s.workspace.receipts.page = page.saturating_sub(1)
                    })
                    .disabled(page == 0),
                )
                .child(label(
                    format!("{} of {pages}", page + 1),
                    12.,
                    400.,
                    p.muted,
                ))
                .child(
                    crate::shell::button(k, "Next", move |s| {
                        s.workspace.receipts.page = (page + 1).min(pages - 1)
                    })
                    .disabled(page + 1 >= pages),
                ),
        );
    }
    body = body.child(metrics).child(list);
    if summary["unassigned"]["units"].as_u64().unwrap_or(0) > 0 {
        let count = summary["unassigned"]["tokens"]["total"]
            .as_u64()
            .map(|n| format!("{} tokens aren’t", costs::count(n)))
            .unwrap_or_else(|| "Some usage isn’t".into());
        body=body.child(label(format!("{count} linked to a task yet. Catalyst groups prompts sent a few minutes apart."),12.,400.,p.muted).wrap());
    }
    body.child(coverage(
        p,
        summary,
        &s.docs["session_status"]["data"],
        s.windows,
        state.details,
    ))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    #[ignore = "requires browser simulator receipt recordings"]
    fn session_tasks_preserve_the_chat_and_reject_unrelated_receipts() {
        let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
        let mut s = crate::fixtures::simulator(&root).unwrap();
        let rows = s.docs["sessions"]["sessions"].clone();
        for (i, row) in array(&rows).iter().take(2).enumerate() {
            let id = reference(row);
            s.filters.session = Some(id.into());
            s.refresh();
            let history = s.docs["timeline"].clone();
            open(&mut s);
            assert!(s.workspace.receipts.open);
            assert_eq!(
                s.docs["session_receipt"]["data"]["sequence"],
                s.docs["session_items"]["data"]["sequence"]
            );
            let task = field(&s.docs["session_items"]["data"]["items"][0], "id").to_owned();
            assert!(!task.is_empty());
            select(&mut s, &task);
            if i == 0 {
                assert_eq!(s.docs["session_task"]["data"]["item"]["id"], task);
            } else {
                assert!(s.workspace.receipts.failed);
                assert!(!s.docs.contains_key("session_task"));
            }
            assert_eq!(s.docs["timeline"], history);
            assert_eq!(s.filters.session.as_deref(), Some(id));
            leave(&mut s);
            assert!(!s.workspace.receipts.open);
            assert!(!s.docs.contains_key("session_items"));
        }
    }
}

#[cfg(test)]
mod journeys {
    use super::*;
    #[test]
    #[ignore = "requires browser simulator session receipts"]
    fn checks_to_receipt_and_back_uses_the_whole_session_window() {
        let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
        let mut s = crate::fixtures::simulator(&root).unwrap();
        let id = s.docs["sessions"]["sessions"][0]["session_ref"]
            .as_str()
            .unwrap()
            .to_owned();
        s.filters.session = Some(id.clone());
        s.refresh();
        let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
        rt.frame(0.);
        let tap = |rt: &mut rune::Runtime<Desktop>, key: &str| {
            let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            rt.frame(1. / 60.);
            rt.settle_all();
            rt.frame(0.);
        };
        for key in ["chat-checks", "check-view-Changes made", "open-changes"] {
            tap(&mut rt, key)
        }
        assert!(rt.presented("workspace-split").is_none());
        for (name, top, height) in [
            ("receipt-metrics", 112., 122.),
            ("receipt-tasks", 258., 164.),
            ("receipt-coverage", 446., 165.),
        ] {
            let [x, y, w, h] = rt
                .presented(name)
                .unwrap_or_else(|| panic!("missing {name}"))
                .0;
            assert_eq!((x, w), (256., 672.), "{name}");
            assert!(
                (y - top).abs() < 1. && (h - height).abs() < 1.,
                "{name} {y} {h}"
            );
        }
        let task = rt.state.docs["session_items"]["data"]["items"][0]["id"]
            .as_str()
            .unwrap()
            .to_owned();
        for (key, x) in [("chat-cost-value", 621.), ("task-comparison", 823.)] {
            let [left, _, w, _] = rt.presented(key).unwrap().0;
            assert!((left + w - x).abs() < 1., "{key} right edge {}", left + w);
        }
        let menu = format!("actions-{task}-trigger");
        let rect = rt.presented(&menu).unwrap().0;
        assert!((rect[0] + rect[2] / 2. - 887.).abs() < 1.);
        tap(&mut rt, &menu);
        tap(&mut rt, "receipt-open");
        assert!(rt.presented("receipt").is_some());
        tap(&mut rt, "back-to-session-tasks");
        tap(&mut rt, &format!("session-task-{task}"));
        assert!(rt.presented("receipt").is_some());
        tap(&mut rt, "back-to-session-tasks");
        assert!(rt.presented("session-receipts").is_some());
        tap(&mut rt, "checks-timeline");
        assert!(rt.presented("timeline-search").is_some());
        tap(&mut rt, "timeline-back");
        assert!(rt.presented(&format!("recorded-{id}")).is_some());
    }
}
