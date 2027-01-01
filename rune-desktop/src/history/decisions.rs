use super::*;
#[cfg(any(test, feature = "fixture-preview"))]
use crate::workspace::conversation::inbox;

pub(super) struct Project<'a> {
    pub key: String,
    name: String,
    pub count: u64,
    pub sessions: Vec<Session<'a>>,
}
pub(super) struct Session<'a> {
    group: &'a Value,
    pub items: Vec<&'a Value>,
    /// Decisions that wait in this chat and are not among the items.
    more: u64,
}

/// Asks for every decision that waits in one chat.
pub(super) fn all_waiting(chat: &str) -> Query {
    request("attention_chat", &["attention", "--session-ref", chat])
}
fn listed<'a>(doc: &'a Value, chat: &str) -> impl Iterator<Item = &'a Value> {
    list(&doc["groups"])
        .iter()
        .filter(move |group| group["session_ref"] == chat)
        .flat_map(|group| list(&group["items"]))
}
/// Whether a decision was read again since the page opened. One from before
/// may have been answered by now.
pub(super) fn certain(s: &Desktop, item: &Value) -> bool {
    let listed =
        listed(doc(s, "attention"), val(item, "session_ref")).any(|i| i["id"] == item["id"]);
    !s.shown.unread("attention") && (listed || !s.shown.unread("attention_chat"))
}
/// The decisions on the page, with all of the chat that was opened up.
pub(super) fn shown(s: &Desktop) -> Vec<Project<'_>> {
    let mut projects = groups(doc(s, "attention"));
    let Some(chat) = s
        .filters
        .all_waiting
        .as_ref()
        .filter(|_| !s.filters.resolved)
    else {
        return projects;
    };
    let Some(all) = s.docs.get("attention_chat") else {
        return projects;
    };
    for project in &mut projects {
        let mut sessions = project.sessions.iter_mut();
        let Some(session) = sessions.find(|session| val(session.group, "session_ref") == chat)
        else {
            continue;
        };
        let transfer = !session.group["transfer_review"].is_null();
        for item in listed(all, chat) {
            let id = val(item, "id");
            // One that was just answered may still be in a list from before.
            if !id.is_empty()
                && !(transfer && item["kind"] == "transfer")
                && !s.history.live.answered.contains(id)
                && !session.items.iter().any(|known| val(known, "id") == id)
            {
                session.items.push(item);
                project.count = project.count.saturating_add(1);
            }
        }
        // The list is whole, so nothing else waits.
        project.count = project.count.saturating_sub(session.more);
        session.more = 0;
    }
    projects
}
/// What stands under a chat that has more decisions than the page shows.
fn rest(s: &Desktop, p: Palette, k: &Kit, session: &Session) -> Option<El> {
    let more = session.more;
    let id = val(session.group, "session_ref").to_owned();
    if more == 0 {
        return None;
    }
    if s.filters.resolved {
        let open = move |s: &mut Desktop| open_session(s, id.clone());
        return Some(link(format!("Open chat to see {more} more"), p, open));
    }
    let asked = s.filters.all_waiting.as_ref() == Some(&id);
    if asked && (s.loading || s.background.reads("attention_chat")) {
        return Some(label("Loading more decisions…", 14., 400., p.muted).role("status"));
    }
    let ask = {
        let id = id.clone();
        move |s: &mut Desktop| {
            // Another chat's list says nothing about this one.
            s.docs.remove("attention_chat");
            s.filters.all_waiting = Some(id.clone());
            s.reload()
        }
    };
    if !asked {
        return Some(link(format!("Show {more} more in this chat"), p, ask));
    }
    let failed = text("Couldn’t load the other decisions.")
        .font(k.ty.ui)
        .color(p.error_ink)
        .role("alert");
    let open = move |s: &mut Desktop| open_session(s, id.clone());
    let ways = row().gap(12.).child(link("Try again", p, ask));
    let ways = ways.child(link("Open chat", p, open));
    Some(col().gap(4.).child(failed).child(ways))
}

pub(super) fn groups(doc: &Value) -> Vec<Project<'_>> {
    let mut result: Vec<Project> = vec![];
    let mut projects = HashMap::new();
    let mut sessions = HashMap::new();
    for group in list(&doc["groups"]) {
        let id = val(group, "session_ref");
        if id.is_empty() {
            continue;
        }
        let (i, j) = *sessions.entry(id).or_insert_with(|| {
            let key = ["project_root", "project"]
                .into_iter()
                .map(|name| val(group, name))
                .find(|x| !x.is_empty())
                .map_or_else(|| format!("session:{id}"), str::to_owned);
            let i = *projects.entry(key.clone()).or_insert_with(|| {
                let name = val(group, "project");
                let name = if name.is_empty() {
                    format!("{} chat", provider(val(group, "provider")))
                } else {
                    name.to_owned()
                };
                result.push(Project {
                    key,
                    name,
                    count: 0,
                    sessions: vec![],
                });
                result.len() - 1
            });
            let project = &mut result[i];
            project.count = num(group, "remaining_items").saturating_add(project.count);
            project.sessions.push(Session {
                group,
                items: vec![],
                more: 0,
            });
            (i, project.sessions.len() - 1)
        });
        let project = &mut result[i];
        let session = &mut project.sessions[j];
        session.more = num(group, "remaining_items").saturating_add(session.more);
        for item in list(&group["items"]) {
            if item["kind"] == "transfer" && !session.group["transfer_review"].is_null() {
                continue;
            }
            if val(item, "id").is_empty() {
                continue;
            }
            session.items.push(item);
            project.count = project.count.saturating_add(1);
        }
    }
    result
}
pub(super) fn reason(item: &Value) -> Option<&str> {
    if item["decision_reason_state"] == "withheld" {
        return None;
    }
    item["decision_reason"].as_str().filter(|s| !s.is_empty())
}
fn execution(item: &Value) -> &str {
    match val(item, "execution") {
        "succeeded" | "result_received" => "Action ran",
        "failed" => "Action failed",
        "cancelled" => "Action cancelled",
        "prevented" => "Didn’t run",
        _ if item["outcome"] == "harness_denied" => "Didn’t run",
        _ if val(item, "outcome").is_empty() => "Waiting for you",
        _ => "We don’t know yet whether it ran",
    }
}
fn execution_known(item: &Value) -> bool {
    matches!(
        val(item, "execution"),
        "succeeded" | "result_received" | "failed" | "cancelled" | "prevented"
    )
}
pub(super) fn outcome(item: &Value, p: Palette) -> (&str, rune::Color) {
    let ok = p.success.fg;
    let warn = p.warning.fg;
    let code = if !val(item, "outcome").is_empty() && item["final_decision"] == "allow" {
        "once"
    } else {
        val(item, "outcome")
    };
    match code {
        "" => ("Waiting", warn),
        "agent_false_positive" => ("Agent decided it was a false alarm", p.muted),
        "autonomous_allow" => ("Allow this time", ok),
        "autonomous_deny" => ("Block this time", warn),
        "autonomous_warn" => ("Warn this time", warn),
        "agent_changed_course" => ("Agent changed course", p.muted),
        "agent_proceed_once" => ("Allow once", p.muted),
        "agent_stopped" => ("Stop", warn),
        "developer_allow_once" => ("Allowed once", ok),
        "developer_declined" => ("Declined", warn),
        "harness_denied" => ("Agent refused it", warn),
        "once" if execution_known(item) => ("Allowed once", ok),
        "once" => ("Allowed once · waiting for result", ok),
        "exception" => ("Exception saved", ok),
        "task" => ("Goal updated", ok),
        "wrong" => ("Marked wrong", p.muted),
        "decline" => ("Kept blocked", warn),
        "closed_goal_changed" => ("Closed: goal changed", p.muted),
        "closed_goal_complete" => ("Closed: goal complete", p.muted),
        "closed_mode_changed" => ("Closed: goal checks set to Warn", p.muted),
        "advisory_only" => ("Closed: personal plan", p.muted),
        "closed_session_ended" => ("Closed: chat ended", p.muted),
        "expired" => ("Closed: no answer in time", p.muted),
        _ => ("Answered", p.muted),
    }
}
pub(crate) fn kind(item: &Value) -> &str {
    match val(item, "kind") {
        "drift" => "Off goal",
        "rule" => "Rule",
        "judged" => "Goal check",
        "handoff" => "Handover review",
        "transfer" => "Transfer",
        _ => "Check",
    }
}
pub(super) fn valid_note(raw: &str) -> bool {
    let note = raw.trim();
    !note.is_empty() && note.len() <= 320 && !note.chars().any(char::is_control)
}

fn check_label(item: &Value) -> String {
    match val(item, "check_id") {
        "" => kind(item).to_owned(),
        id => format!("{} · {id}", kind(item)),
    }
}
fn explicit(item: &Value) -> bool {
    matches!(
        val(item, "outcome"),
        "agent_proceed_once"
            | "agent_stopped"
            | "agent_false_positive"
            | "developer_allow_once"
            | "developer_declined"
            | "once"
            | "exception"
            | "task"
            | "wrong"
            | "decline"
    )
}
pub(super) fn actor(item: &Value) -> String {
    let agent = provider(val(item, "provider"));
    match val(item, "actor") {
        "agent" => format!("{agent} coding agent"),
        _ if item["actor"] == "harness" || item["outcome"] == "harness_denied" => {
            format!("{agent} itself")
        }
        "human" => "Developer".to_owned(),
        _ if !val(item, "fallback_reason").is_empty() => "Catalyst (default)".to_owned(),
        "model" => "Your chosen checker".to_owned(),
        _ if explicit(item) => "Not recorded".into(),
        _ => String::new(),
    }
}
pub(super) fn explanation(item: &Value) -> String {
    if item["decision_reason_state"] == "withheld" {
        return "The reason is hidden by your privacy settings (Settings › Privacy).".into();
    }
    if let Some(reason) = reason(item) {
        return reason.to_owned();
    }
    if item["outcome"] == "harness_denied" {
        return format!(
            "{} reported a permission denial without a written reason.",
            provider(val(item, "provider"))
        );
    }
    if explicit(item) {
        return "The decision was recorded without an explanation.".into();
    }
    String::new()
}
fn facts(s: &Desktop, item: &Value, p: Palette, k: &Kit) -> El {
    let mut result = col().w_full().gap(6.);
    let checker = [
        provider(val(item, "checker_provider")),
        val(item, "checker_model"),
        &quality::humanize(val(item, "checker_effort")),
    ]
    .into_iter()
    .filter(|s| !s.is_empty())
    .collect::<Vec<_>>()
    .join(" · ");
    let source = if item["decision_source"] == "catalyst" {
        "Denied"
    } else {
        ""
    };
    let why = explanation(item);
    let scope = match val(item, "rule_scope") {
        "session" => "This chat",
        "repo" => "This project",
        "user" => "Only me",
        other => &quality::humanize(other),
    };
    let action = match val(item, "configured_action") {
        "warn" => "Warn",
        "block" => "Block",
        "require_approval" => "Ask",
        other => &quality::humanize(other),
    };
    let check = check_label(item);
    let actor = actor(item);
    let reference = if val(item, "outcome").is_empty() {
        val(item, "question_id")
    } else {
        ""
    };
    for (title, value) in [
        ("Check", check.as_str()),
        ("First answer", source),
        ("Decision reason", &why),
        ("Applies to", scope),
        ("Rule says", action),
        ("Checked by", &checker),
        ("Why Catalyst decided", val(item, "fallback_reason")),
        ("Decided by", &actor),
        ("Did it run?", execution(item)),
    ] {
        if !value.is_empty() {
            result = result.child(
                col()
                    .child(label(title, 12., 500., p.muted))
                    .child(label(value, 14., 400., p.foreground).wrap_anywhere()),
            )
        }
    }
    if !reference.is_empty() {
        let key = reference.to_owned();
        let copied = s.history.copied.as_deref() == Some(reference);
        result = result.child(
            row()
                .w_full()
                .items_center()
                .gap(8.)
                .child(
                    label(
                        format!("Reference {reference} (matches the code in your agent’s chat)"),
                        12.,
                        400.,
                        p.muted,
                    )
                    .grow(1.)
                    .shrink()
                    .wrap_anywhere(),
                )
                .child(
                    Button::new(if copied { "Copied" } else { "Copy" })
                        .variant(ButtonVariant::Ghost)
                        .control_size(ControlSize::Small)
                        .on_press_tx(move |_: &mut Desktop, tx| {
                            let ref_id = key.clone();
                            tx.copy_then(key.clone(), move |s: &mut Desktop, result, _| {
                                if s.nav.current() == Section::Decisions {
                                    s.history.copied = result.is_ok().then_some(ref_id);
                                }
                            });
                        })
                        .build(k)
                        .press_on_return(),
                ),
        );
    }
    result
}
#[cfg(any(test, feature = "fixture-preview"))]
fn simulated_actions(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    item: &Value,
    key: inbox::Binding,
    first: Option<&str>,
) -> El {
    let id = val(item, "id");
    let invalid = s
        .history
        .notes
        .get(id)
        .is_some_and(|n| !n.text.trim().is_empty() && !valid_note(&n.text));
    let target = key.clone();
    let mut row = row().w_full().items_center().flex_wrap().gap(8.);
    if s.nav.current() == Section::Decisions {
        row = row.child(
            link("Open chat", p, move |s| inbox::open(s, &target)).key(format!("open-{id}")),
        );
    }
    row = row.child(el().grow(1.));
    for (allow, label, action) in [
        (true, "Allow one retry", "inbox-allow"),
        (false, "Keep blocked", "inbox-block"),
    ] {
        let key = key.clone();
        let question = id.to_owned();
        let handle = move |s: &mut Desktop, tx: &mut rune::Tx| {
            if s.history
                .notes
                .get(&question)
                .is_some_and(|n| !n.text.trim().is_empty() && !valid_note(&n.text))
            {
                return;
            }
            if let Some(message) = inbox::answer(s, tx, &key, allow) {
                s.history.notes.remove(&question);
                s.history.details.remove(&question);
                s.history.opened.remove(&question);
                s.history.notice = Some(message);
            }
        };
        let button = if allow {
            crate::theme::secondary_button(k, label, |b| b.disabled(invalid).on_press_tx(handle))
        } else {
            Button::new(label)
                .variant(ButtonVariant::Contrast)
                .on_press_tx(handle)
                .disabled(invalid)
                .build(k)
                .h(32.)
                .px(12.)
        };
        let name = if first == Some(id) {
            action.to_owned()
        } else {
            format!("{action}-{id}")
        };
        row = row.child(
            button
                .key(name)
                .label(format!("{label}: {}", val(item, "summary")))
                .press_on_return(),
        );
    }
    row
}

/// What a decision is about, shown exactly: a path, or a cloud thread's whole command.
fn exact(shown: &str, p: Palette, k: &Kit) -> El {
    col()
        .w_full()
        .px(10.)
        .py(8.)
        .radius(8.)
        .fill(p.sunken)
        .child(
            text(shown.to_owned())
                .font(k.ty.mono)
                .color(p.foreground)
                .wrap_anywhere(),
        )
}

pub(crate) fn session_decision(s: &Desktop, doc: &Value, item: &Value, p: Palette, k: &Kit) -> El {
    if item["kind"] == "handoff" && val(item, "outcome").is_empty() {
        let at = time(s, val(item, "asked_at"), false);
        return col()
            .role("group")
            .label("Handover review")
            .w_full()
            .px(24.)
            .py(12.)
            .gap(8.)
            .child(
                row()
                    .w_full()
                    .items_center()
                    .gap(8.)
                    .child(
                        heading("Handover review", p)
                            .font(rune::TextStyle::new(14., 600.).mono().lh(20.))
                            .grow(1.),
                    )
                    .child(label(at, 12., 400., p.muted)),
            )
            .child(label(handover::intro(item), 12., 400., p.muted).wrap())
            .child(handover::waiting(s, p, k, item));
    }
    let id = val(item, "id").to_owned();
    let agent = provider(val(item, "provider"));
    let summary = val(item, "summary");
    let reason = val(item, "reason");
    let mut body = col()
        .role("group")
        .label(summary.to_owned())
        .w_full()
        .px(24.)
        .py(12.)
        .gap(8.)
        .child(
            row()
                .items_center()
                .gap(8.)
                .w_full()
                .child(
                    heading(summary, p)
                        .font(rune::TextStyle::new(14., 600.).mono().lh(20.))
                        .wrap()
                        .grow(1.)
                        .min_w(0.)
                        .shrink(),
                )
                .child(
                    row()
                        .h(24.)
                        .px(9.)
                        .gap(4.)
                        .items_center()
                        .radius(12.)
                        .fill(p.warning.bg)
                        .border(1., p.warning.border)
                        .child(el().size(6., 6.).radius(3.).fill(p.warning.fg))
                        .child(
                            text("Waiting for you")
                                .font(k.ty.small_medium)
                                .color(p.warning.fg),
                        ),
                )
                .child(label(
                    time(s, val(item, "asked_at"), false),
                    12.,
                    400.,
                    p.muted,
                )),
        )
        .child(
            text(format!(
                "{} {reason}",
                if item["kind"] == "rule" {
                    "Your rule says:"
                } else {
                    "Reason:"
                }
            ))
            .font(k.ty.ui)
            .color(p.foreground)
            .wrap_anywhere(),
        );
    if let Some(target) = item["target"].as_str() {
        body = body.child(if item["cloud_action"] == true {
            exact(target, p, k)
        } else {
            label(format!("The change {target}"), 12., 400., p.muted).wrap_anywhere()
        });
    }
    if item["action"]["type"] == "answer" {
        body=body.child(text(format!("It’s stopped for now. {agent} can carry on with other work. Keep blocked tells {agent} not to do this; Allow one retry lets this one attempt through and changes no rule.")).font(rune::TextStyle::new(12.,400.).lh(18.)).color(p.muted).wrap());
    }
    let expanded = s.history.details.contains(&id);
    let mut controls =
        row().w_full().items_center().flex_wrap().gap(8.).child(
            link("Details", p, move |s| toggle(&mut s.history.details, &id)).expanded(expanded),
        );
    if s.can_change() && item["action"]["type"] == "answer" {
        let (field, buttons) = answers::in_chat(s, p, k, item);
        body = body
            .children(field)
            .child(controls.child(el().grow(1.)).child(buttons));
        if expanded {
            body = body.child(facts(s, item, p, k));
        }
        return body;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if let Some(key) = inbox::key(s, doc, item) {
        controls = controls.child(
            simulated_actions(s, p, k, item, key, None)
                .grow(1.)
                .min_w(0.)
                .shrink(),
        );
    } else {
        controls = controls.child(
            label("Open Decisions", 14., 500., p.primary)
                .role("button")
                .focusable(true)
                .press_on_return()
                .on_press(|s: &mut Desktop| s.go(Section::Decisions)),
        );
    }
    #[cfg(not(any(test, feature = "fixture-preview")))]
    {
        let _ = doc;
        controls = controls.child(link("Open Decisions", p, |s| s.go(Section::Decisions)));
    }
    body = body.child(controls);
    if expanded {
        body = body.child(facts(s, item, p, k));
    }
    body
}
fn row_for(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    group: &Value,
    item: &Value,
    first: Option<&str>,
) -> El {
    let id = val(item, "id");
    let expanded = s.history.open(id, first);
    let answered = !val(item, "outcome").is_empty();
    let (status, ink) = outcome(item, p);
    let agent = provider(val(item, "provider"));
    let check = kind(item);
    let raw = item["summary"]
        .as_str()
        .filter(|v| !v.is_empty())
        .unwrap_or(check);
    let drift = item["kind"] == "drift";
    let generic = raw == check
        || drift && raw == "Goal drift"
        || raw.eq_ignore_ascii_case(&format!("{check} finding"));
    let handoff = item["kind"] == "handoff" && !answered;
    let issue = if handoff {
        "Handover review".to_owned()
    } else if drift && generic {
        format!("{agent} wants to work outside the goal")
    } else {
        raw.to_owned()
    };
    let goal = group["goal"]
        .as_str()
        .filter(|x| !x.is_empty())
        .unwrap_or("No goal recorded");
    let at = item["resolved_at"]
        .as_str()
        .unwrap_or(val(item, "asked_at"));
    let key = id.to_owned();
    let header = control(issue.clone(), p, move |s| {
        if expanded {
            s.history.collapse(&key)
        } else {
            s.history.opened.insert(key.clone(), true);
        }
    })
    .expanded(expanded)
    .key(format!("decision-{id}"))
    .controls(format!("decision-body-{id}"))
    .w_full()
    .h(66.)
    .px(16.)
    .gap(12.)
    .child(label(if expanded { "▼" } else { "▶" }, 12., 400., p.muted).w(12.))
    .child(
        col()
            .grow(1.)
            .min_w(0.)
            .shrink()
            .child(
                text(issue.clone())
                    .font(rune::TextStyle::new(16., 600.).lh(24.))
                    .color(p.foreground)
                    .truncate(),
            )
            .child(
                text(format!("{agent} · {goal}"))
                    .font(rune::TextStyle::new(12., 400.).lh(18.))
                    .color(p.muted)
                    .truncate(),
            ),
    )
    .child(
        col()
            .items_end()
            .gap(2.)
            .child(label(status, 12., 600., ink))
            .child(text(time(s, at, answered)).font(k.ty.mono).color(p.muted)),
    );
    let root = col().w_full().child(line(p)).child(header);
    if !expanded {
        return root;
    }
    let mut detail = col()
        .role("group")
        .key(format!("decision-body-{id}"))
        .label(issue.clone())
        .w_full()
        .pl(40.)
        .pr(16.)
        .pb(16.)
        .gap(12.);
    let why = if handoff {
        handover::intro(item).to_owned()
    } else if generic {
        if answered {
            "Catalyst only recorded which check stopped this, not the details."
        } else {
            "This check holds the action until it receives a decision."
        }
        .to_owned()
    } else {
        let lower = check.to_lowercase();
        format!(
            "Stopped by the {lower}{}.",
            if lower.ends_with("check") {
                ""
            } else {
                " check"
            }
        )
    };
    detail = detail.child(
        text(why)
            .font(k.ty.ui)
            .color(p.secondary_text)
            .wrap_anywhere(),
    );
    if handoff {
        detail = detail.child(handover::waiting(s, p, k, item));
    }
    if let Some(target) = item["target"]
        .as_str()
        .filter(|t| !t.is_empty() && !handoff)
    {
        detail = detail.child(exact(target, p, k));
    }
    let fallback = check_label(item);
    let description = item["reason"]
        .as_str()
        .filter(|r| !r.is_empty() && (*r != issue || item["cloud_action"] == true))
        .unwrap_or(&fallback);
    let category = if drift || item["kind"] == "judged" {
        "Goal"
    } else {
        "Rule"
    };
    if !handoff {
        detail = detail.child(
            text(format!("{category} · {description}"))
                .font(k.ty.small)
                .color(p.muted)
                .wrap_anywhere(),
        );
    }
    let mode = val(&item["action"], "type");
    let answerable = !answered && matches!(mode, "answer" | "allow_drift_once");
    #[cfg(any(test, feature = "fixture-preview"))]
    let binding = inbox::key(s, group, item);
    #[cfg(any(test, feature = "fixture-preview"))]
    let simulated = binding.is_some();
    #[cfg(not(any(test, feature = "fixture-preview")))]
    let simulated = false;
    if answerable {
        if mode == "answer" {
            detail=detail.child(text(format!("It’s stopped for now. {agent} can carry on with other work. Keep blocked tells {agent} not to do this; Allow one retry lets this one attempt through and changes no rule.")).font(rune::TextStyle::new(12.,400.).lh(18.)).color(p.muted).wrap());
        }
        let required = item["action"]["reason_required"] == true;
        let title = if required {
            "Reason (your organization requires one)"
        } else {
            "Note (optional)"
        };
        let empty = TextEdit::new("");
        let edit = s.history.notes.get(id).unwrap_or(&empty);
        let key = id.to_owned();
        let invalid = !edit.text.trim().is_empty() && !valid_note(&edit.text);
        let tip = if invalid {
            "Keep it to one line, up to 320 bytes."
        } else if !edit.text.is_empty() && !simulated && !s.can_change() {
            "Draft only. Signed answers are unavailable in this build."
        } else if required {
            "Your organization asks for a reason before either answer."
        } else {
            "Saved with your answer in this decision’s history."
        };
        detail = detail.child(
            col()
                .gap(6.)
                .w_full()
                .child(text(title).font(k.ty.ui_medium).color(p.foreground))
                .child(
                    TextInput::new(edit)
                        .label(title)
                        .placeholder(if required {
                            ""
                        } else {
                            "Add context if useful"
                        })
                        .on_edit(move |s: &mut Desktop| {
                            s.history.notes.entry(key.clone()).or_default()
                        })
                        .invalid(invalid)
                        .build(&crate::theme::form_fields(k, p))
                        .w_full()
                        .h(36.)
                        .border(1., p.input)
                        .fill(crate::theme::control_on_card(k))
                        .key(format!("note-{id}")),
                )
                .child(text(tip).font(k.ty.ui).color(p.muted).wrap()),
        );
    }
    let mut actions = row()
        .w_full()
        .flex_wrap()
        .gap(8.)
        .items_center()
        .justify_end();
    let session = val(group, "session_ref").to_owned();
    if answered {
        actions = actions
            .child(crate::shell::badge(
                status,
                if ink == p.success.fg {
                    p.success
                } else if ink == p.danger.fg {
                    p.danger
                } else if ink == p.warning.fg {
                    p.warning
                } else if ink == p.info.fg {
                    p.info
                } else {
                    p.neutral
                },
                k,
            ))
            .child(
                label(
                    reason(item).unwrap_or_else(|| execution(item)),
                    14.,
                    400.,
                    p.secondary_text,
                )
                .min_w(0.)
                .shrink()
                .wrap_anywhere(),
            )
            .child(el().grow(1.));
    }
    if answerable && !simulated {
        let disabled = |name: &str| {
            crate::theme::secondary_button(k, name, |b| {
                b.disabled(true)
                    .help("Signed answers are unavailable in this build.")
            })
        };
        actions = actions.child(disabled("Allow one retry"));
        if mode == "allow_drift_once" && drift {
            // The reference collapses this unanswered pause locally. It submits no verdict.
            let key = id.to_owned();
            let message = format!("Kept blocked. {agent} can’t do this unless you allow it.");
            actions = actions.child(
                Button::new("Keep blocked")
                    .control_size(ControlSize::Small)
                    .variant(ButtonVariant::Contrast)
                    .on_press(move |s: &mut Desktop| {
                        s.history.collapse(&key);
                        s.history.notice = Some(message.clone());
                    })
                    .build(k)
                    .press_on_return(),
            );
        } else {
            actions = actions.child(disabled("Keep blocked"))
        }
    }
    let decision = id.to_owned();
    if answered {
        actions = actions.child(
            link("Open chat", p, move |s| {
                #[cfg(any(test, feature = "fixture-preview"))]
                if s.preview.is_some() && s.reader.is_none() {
                    inbox::open_saved(s, &session);
                    return;
                }
                open_from(s, session.clone(), &decision);
            })
            .key(format!("decision-open-{id}")),
        );
    } else if !simulated {
        actions = actions.child(
            Button::new("Open chat")
                .variant(if mode == "allow_drift_once" && !answered {
                    ButtonVariant::Contrast
                } else {
                    ButtonVariant::Outline
                })
                .control_size(ControlSize::Small)
                .on_press(move |s: &mut Desktop| {
                    #[cfg(any(test, feature = "fixture-preview"))]
                    if s.preview.is_some() && s.reader.is_none() {
                        inbox::open_saved(s, &session);
                        return;
                    }
                    open_from(s, session.clone(), &decision)
                })
                .build(k)
                .key(format!("decision-open-{id}"))
                .press_on_return(),
        );
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if let Some(binding) = binding {
        actions = simulated_actions(s, p, k, item, binding, first);
    }
    if !answered && !simulated && s.can_change() {
        actions = answers::controls(s, p, k, group, item);
    }
    if handoff {
        return root.child(detail.child(actions));
    }
    let key = id.to_owned();
    let mut links = row().gap(12.).items_center().child(
        link("Details", p, move |s| toggle(&mut s.history.details, &key))
            .expanded(s.history.details.contains(id)),
    );
    if let Some(activity) = item["activity_id"]
        .as_str()
        .filter(|v| !v.is_empty())
        .map(str::to_owned)
    {
        let session = val(group, "session_ref").to_owned();
        links = links.child(link("See what led to this", p, move |s| {
            open(s, session.clone(), Some(activity.clone()))
        }));
    }
    detail = detail.child(actions).child(links);
    if s.history.details.contains(id) {
        detail = detail.child(facts(s, item, p, k))
    }
    root.child(detail)
}
pub(super) fn body(
    mut page: El,
    s: &Desktop,
    p: Palette,
    k: &Kit,
    groups: Vec<Project>,
    first: Option<&str>,
) -> El {
    page = page.children(answers::error(s, p, k));
    if let Some(notice) = &s.history.notice {
        page = page.child(
            text(notice.clone())
                .font(k.ty.ui)
                .color(p.secondary_text)
                .wrap()
                .w_full()
                .role("status")
                .focusable(true)
                .key("decision-notice")
                .padding(17.)
                .radius(12.)
                .fill(p.info.bg)
                .border(1., p.info.fg.alpha(0.18)),
        )
    }
    let doc = doc(s, "attention");
    if doc["total_groups"] == 0 {
        let (title, note) = if s.filters.resolved {
            ("No answered decisions", "Decisions you answer appear here.")
        } else {
            (
                "Nothing needs your decision",
                "When an agent is stopped in any chat, it appears here with what it wants to do and why.",
            )
        };
        page = page.child(empty(title, note, p));
    }
    let mut leads = !s.filters.resolved;
    for project in groups {
        let expanded = !s.history.closed.contains(&project.key);
        let key = project.key;
        let status = if s.filters.resolved {
            "resolved"
        } else {
            "waiting"
        };
        let toggle_project = control(project.name.clone(), p, move |s| {
            toggle(&mut s.history.closed, &key)
        })
        .w_full()
        .h(40.)
        .px(16.)
        .gap(10.)
        .fill(p.sunken)
        .corners(if expanded {
            [11., 11., 0., 0.]
        } else {
            [11.; 4]
        })
        .expanded(expanded)
        .child(label(if expanded { "▼" } else { "▶" }, 12., 400., p.muted).w(12.))
        .child(
            label(project.name.clone(), 14., 600., p.foreground)
                .grow(1.)
                .shrink()
                .min_w(0.)
                .truncate(),
        )
        .child(label(
            format!("{} {status}", project.count),
            12.,
            600.,
            if s.filters.resolved {
                p.muted
            } else {
                p.primary
            },
        ));
        let mut card = panel(p)
            .role("region")
            .label(project.name.clone())
            .child(toggle_project);
        if expanded {
            for session in project.sessions {
                #[cfg(any(test, feature = "fixture-preview"))]
                if let Some(review) = session
                    .group
                    .get("transfer_review")
                    .filter(|v| v.is_object())
                {
                    let waiting = review["status"] == "pending";
                    let open = waiting.then(|| {
                        let id = val(session.group, "session_ref").to_owned();
                        crate::theme::secondary_button(k, "Open Goal & rules", |b| {
                            b.on_press(move |s: &mut Desktop| open_session(s, id.clone()))
                        })
                    });
                    let notice = handover::transfer(s, review, open, p);
                    let notice = col().w_full().px(16.).py(12.).children(notice);
                    card = card.child(line(p)).child(notice);
                }
                for item in &session.items {
                    card = card.child(row_for(s, p, k, session.group, item, first))
                }
                if let Some(rest) = rest(s, p, k, &session) {
                    let rest = row().px(16.).py(8.).child(rest);
                    card = card.child(line(p)).child(rest);
                }
            }
        }
        // A tour points at the first project that waits.
        page = page.child(if std::mem::take(&mut leads) {
            card.key("tour-decision")
        } else {
            card
        });
    }
    if num(&doc["page"], "pages") > 1 {
        page = page.child(pager(&doc["page"], false, p, k))
    }
    page.children(answers::agent_decides(s, p, k))
}

#[cfg(any(test, feature = "fixture-preview"))]
pub(super) fn transfer_status(review: &Value, now: i64) -> (&'static str, &'static str) {
    let live = val(review, "status");
    let status = match DateTime::parse_from_rfc3339(val(review, "expires_at")) {
        Err(_) => "unverified",
        Ok(deadline)
            if matches!(live, "pending" | "approved") && deadline.timestamp_millis() <= now =>
        {
            "expired"
        }
        _ => live,
    };
    match status {
        "pending" => (
            "Waiting for confirmation",
            "Check the amount, source and masked recipient in the original test fixture’s system prompt. Only you can confirm once. Cancel to deny. A chat reply cannot approve it. If the prompt is missing, leave the transfer on hold and check the receiver.",
        ),
        "approved" => (
            "Approved once",
            "Only the original test fixture can use this approval. Delivery is unconfirmed. Do not start a new transfer.",
        ),
        "refused" => (
            "Refused",
            "The transfer was not authorised. This request cannot be reused.",
        ),
        "expired" => (
            "Expired",
            "The approval window has closed. This request cannot be reused.",
        ),
        "consumed" => (
            "Approval used",
            "Delivery is unconfirmed. Do not retry. Check the test receiver’s ledger.",
        ),
        "uncertain" => (
            "Delivery uncertain",
            "Do not retry. Check the test receiver’s ledger for the original transfer.",
        ),
        "completed" => (
            "Receiver confirmed",
            "The test receiver confirmed the transfer. Do not send it again.",
        ),
        _ => (
            "Review unverified",
            "Do not retry. Check the original test fixture and receiver’s ledger before taking any action.",
        ),
    }
}
