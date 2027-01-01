//! Answering a paused action. One answer is sent at a time and never twice:
//! after a refusal or a lost reply, the decision's own status is read before
//! anything is offered again.
use super::decisions::{actor, outcome, valid_note};
use super::*;
use crate::changes::in_app_words;

#[cfg(test)]
#[path = "answer_tests.rs"]
mod tests;

const CHANGE: &str = "decisions";
const DECIDES: &str = "local_constraints.autonomous_judging";
const UNCONFIRMED: &str =
    "Couldn’t confirm the current status of this request. Check again before choosing.";

#[derive(Default)]
pub(super) struct State {
    /// An answered decision and the control the keyboard goes to after it.
    pub(super) next: Option<(String, String)>,
    /// The decision being answered or checked.
    busy: Option<String>,
    /// Answered here. Its row waits for the list to catch up.
    pub(super) answered: HashSet<String>,
    /// Nobody knows whether these were answered.
    unconfirmed: HashSet<String>,
    /// Handovers whose work changed after it was checked.
    outdated: HashSet<String>,
    error: Option<String>,
    /// Asking before an agent may decide for itself.
    confirming: bool,
}

/// What the developer wrote, or nothing sendable.
fn note(s: &Desktop, item: &Value) -> Option<String> {
    let text = s.history.notes.get(val(item, "id"));
    let text = text.map_or("", |edit| edit.text.trim());
    if text.is_empty() {
        return (item["action"]["reason_required"] != true).then(String::new);
    }
    valid_note(text).then(|| text.to_owned())
}

fn here(s: &Desktop) -> bool {
    s.nav.current() == Section::Decisions
}

/// Shows the first page again, with whatever is waiting now.
fn reread(s: &mut Desktop) {
    if here(s) {
        s.filters.page = 1;
        s.filters.as_of = None;
        s.filters.history_snapshot = None;
        s.reload();
    }
}

fn settle(s: &mut Desktop, item: &Value, args: Vec<String>, said: Option<String>) {
    if s.history.live.busy.is_some() || !decisions::certain(s, item) {
        return;
    }
    let id = val(item, "id").to_owned();
    s.history.live.busy = Some(id.clone());
    s.history.live.error = None;
    s.history.notice = None;
    let args: Vec<&str> = args.iter().map(String::as_str).collect();
    let item = item.clone();
    s.change(CHANGE, &args, None, move |s, answer| {
        if matches!(&answer, Ok(doc) if doc["event"] == "result" && doc["ok"] == true) {
            s.history.live.busy = None;
            let next = after(s, &id);
            s.history.live.next = Some((id.clone(), next));
            s.history.live.answered.insert(id.clone());
            s.history.notes.remove(&id);
            s.history.notice = said;
            reread(s);
            return;
        }
        s.history.live.error = answer
            .as_ref()
            .err()
            .map(|failure| in_app_words(failure.text()));
        if item["kind"] == "handoff" {
            s.history.live.busy = None;
            match &answer {
                Err(failure)
                    if failure
                        .message
                        .to_lowercase()
                        .contains("rules or checkout changed") =>
                {
                    s.history.live.outdated.insert(id);
                    s.history.live.error = Some("The rules or checkout changed. Choose Review again to check the current work or Dismiss handover to close this request without approval.".into());
                }
                Ok(_) => {
                    s.history.live.error = Some(
                        "Couldn’t save the handover decision. Check the current request and try again."
                            .into(),
                    );
                }
                Err(_) => {}
            }
            reread(s);
            return;
        }
        // A structured error means the command ran and refused. Anything else
        // leaves the outcome unknown.
        let refusal = answer.err().and_then(|failure| failure.body);
        recheck(s, item, Some(refusal.is_some()), refusal);
    });
}

/// What takes the place of a decision that leaves the list.
fn after(s: &Desktop, id: &str) -> String {
    let projects = decisions::shown(s);
    let open = projects
        .iter()
        .filter(|project| !s.history.closed.contains(&project.key));
    let ids: Vec<_> = open
        .flat_map(|project| &project.sessions)
        .flat_map(|session| &session.items)
        .map(|item| val(item, "id"))
        .collect();
    let at = ids.iter().position(|other| *other == id);
    let next = at.and_then(|at| ids.get(at + 1).or_else(|| ids.get(at.checked_sub(1)?)));
    next.map_or_else(|| "decision-notice".into(), |id| format!("decision-{id}"))
}

fn listed(doc: &Value, id: &str) -> bool {
    list(&doc["groups"])
        .iter()
        .flat_map(|group| list(&group["items"]))
        .any(|item| item["id"] == id)
}

fn clock(at: &str) -> String {
    DateTime::parse_from_rfc3339(at).map_or_else(
        |_| at.to_owned(),
        |t| t.with_timezone(&Local).format("%I:%M %p").to_string(),
    )
}

/// Reads whether a decision still waits. `refused` is missing for a plain
/// check, which sent no answer.
fn recheck(s: &mut Desktop, item: Value, refused: Option<bool>, refusal: Option<Value>) {
    let id = val(&item, "id").to_owned();
    s.history.live.busy = Some(id.clone());
    let queue = |name, resolved: bool| {
        let mut q = request(name, &["attention"]);
        if resolved {
            q.args
                .extend(["--state", "resolved", "--history"].map(str::to_owned));
        }
        if let Some(agent) = &s.filters.provider {
            q.flag("--provider", agent);
        }
        q
    };
    let chat = [
        "session",
        "show",
        "--session-ref",
        val(&item, "session_ref"),
    ];
    let mut queries = vec![
        queue("attention", false),
        request("session_detail", &chat),
        queue("attention_other", true),
    ];
    // A decision past the first few is only in the chat's whole list.
    let whole = s.filters.all_waiting.as_deref() == Some(val(&item, "session_ref"));
    if whole {
        queries.push(decisions::all_waiting(val(&item, "session_ref")));
    }
    s.look(queries, move |s, docs| {
        let [waiting, chat, history, all @ ..] = &docs[..] else {
            return;
        };
        let all = all.first().and_then(Option::as_ref);
        let mut lists = waiting.iter().chain(all);
        let still = lists.any(|doc| listed(doc, &id));
        // The chat's details never list a pause over drift.
        let known = !whole || all.is_some() || item["action"]["type"] == "answer";
        let questions = chat.as_ref().and_then(|doc| doc["questions"].as_array());
        let asked = questions.is_some_and(|all| all.iter().any(|q| q["id"] == id.as_str()));
        let resolved = waiting.is_some() && known && !still && questions.is_some() && !asked;
        let live = &mut s.history.live;
        live.busy = None;
        if resolved || still || asked {
            live.unconfirmed.remove(&id);
        } else {
            live.unconfirmed.insert(id.clone());
        }
        if resolved {
            live.error = None;
            s.history.notice = Some(resolution(
                &item,
                history.as_ref(),
                refused,
                refusal.as_ref(),
            ));
        } else if !still && !asked {
            live.error = Some(UNCONFIRMED.into());
        } else if refused == Some(false) {
            live.error = Some("Couldn’t confirm the answer was saved. This request is still waiting, so you can choose again.".into());
        } else if refused.is_none() {
            live.error = None;
        }
        reread(s);
    });
}

/// Who answered a decision that was already settled, as far as anyone recorded.
fn resolution(
    item: &Value,
    history: Option<&Value>,
    refused: Option<bool>,
    refusal: Option<&Value>,
) -> String {
    let record = history.and_then(|doc| {
        list(&doc["groups"])
            .iter()
            .flat_map(|group| list(&group["items"]))
            .find(|other| {
                other["id"] == item["id"]
                    || other["session_ref"] == item["session_ref"]
                        && other["question_id"] == item["question_id"]
            })
    });
    let refusal = refusal.filter(|body| body["code"] == "already_resolved");
    let who = record.map(actor).unwrap_or_default();
    let by = if !who.is_empty() && who != "Not recorded" {
        format!(" by {who}")
    } else {
        match refusal.map_or("", |body| val(body, "answered_via")) {
            "agent_chat" => " in the agent’s chat".into(),
            "app" => " in Catalyst".into(),
            _ => " elsewhere".into(),
        }
    };
    let at = record
        .map(|r| val(r, "resolved_at"))
        .filter(|at| !at.is_empty())
        .or_else(|| {
            refusal
                .map(|body| val(body, "answered_at"))
                .filter(|at| !at.is_empty())
        })
        .map(|at| format!(" at {}", clock(at)))
        .unwrap_or_default();
    let result = record
        .filter(|r| !val(r, "outcome").is_empty())
        .map(|r| format!(": {}", outcome(r, Palette::new(false)).0))
        .unwrap_or_default();
    let (lead, tail) = if refused == Some(true) {
        ("Already resolved", " Your choice wasn’t applied.")
    } else {
        ("No longer waiting. Resolved", "")
    };
    format!("{lead}{by}{at}{result}.{tail}")
}

fn args(parts: &[&str]) -> Vec<String> {
    parts.iter().map(|part| (*part).to_owned()).collect()
}

fn reply(s: &mut Desktop, item: &Value, allow: bool) {
    let Some(reason) = note(s, item) else { return };
    let action = &item["action"];
    let mut words = args(&[
        "session",
        "answer",
        "--session-ref",
        val(action, "session_ref"),
    ]);
    if !reason.is_empty() {
        words.push(format!("--reason={reason}"));
    }
    words.push(val(action, "question_id").to_owned());
    words.push(if allow { "continue" } else { "stop" }.into());
    let agent = provider(val(item, "provider"));
    let said = if allow {
        format!(
            "Allowed once. No rule changed. Go back to {agent} and tell it to continue. If it tries this again later, Catalyst will ask you again."
        )
    } else {
        format!("Kept blocked. {agent} was told not to do this.")
    };
    settle(s, item, words, Some(said));
}

fn allow_drift(s: &mut Desktop, item: &Value) {
    let Some(reason) = note(s, item) else { return };
    let action = &item["action"];
    let mut words = args(&[
        "session",
        "drift",
        "allow-once",
        "--session-ref",
        val(action, "session_ref"),
        "--goal-revision",
        &num(action, "goal_revision").to_string(),
    ]);
    if !reason.is_empty() {
        words.push(format!("--reason={reason}"));
    }
    words.push(val(action, "question_id").to_owned());
    settle(s, item, words, Some(DRIFT_ALLOWED.into()));
}

/// Checks a handover's work again. It can finish and still leave it waiting.
fn verify(s: &mut Desktop, item: &Value) {
    if s.history.live.busy.is_some() || s.shown.unread("attention") {
        return;
    }
    let id = val(item, "id").to_owned();
    let session = val(item, "session_ref").to_owned();
    let unverified = item["question_id"] == "unverified";
    let binding = val(item, "question_id").to_owned();
    s.history.live.busy = Some(id.clone());
    s.history.live.error = None;
    s.history.notice = Some("Checking the work against your rules…".into());
    let words = if unverified {
        vec!["session", "review-handoff", &session]
    } else {
        vec!["session", "recheck-handoff", &session, &binding]
    };
    let words = args(&words);
    let words: Vec<&str> = words.iter().map(String::as_str).collect();
    s.change(CHANGE, &words, None, move |s, answer| {
        let live = &mut s.history.live;
        live.busy = None;
        s.history.notice = None;
        match answer {
            Err(failure) => {
                live.error = Some(in_app_words(failure.text()));
                if !unverified {
                    live.outdated.insert(id);
                }
            }
            Ok(doc) if doc["ok"] != true || !doc["session"].is_object() => {
                live.error =
                    Some("Couldn’t check again. Open the chat to see where it stands.".into());
            }
            Ok(doc) if doc["session"]["session_ref"] != session.as_str() => {
                live.error = Some(
                    "Couldn’t read the updated handover. Open the chat to see where it stands."
                        .into(),
                );
            }
            Ok(doc) => {
                let now = val(&doc["session"], "pending_handoff");
                let digest =
                    now.len() == 64 && now.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'));
                if !now.is_empty() && !digest {
                    live.error = Some(
                        "The check hasn’t finished. Try again, or send the work back to the agent."
                            .into(),
                    );
                } else {
                    if now == binding {
                        live.outdated.remove(&id);
                    }
                    s.history.notice = Some(
                        if now.is_empty() {
                            "No handover decision is pending."
                        } else {
                            "Verification finished. Review the outstanding rules before deciding."
                        }
                        .into(),
                    );
                }
            }
        }
        reread(s);
    });
}

const DRIFT_ALLOWED: &str =
    "Allowed once. Ask the agent to try again in its chat. Other goal checks still apply.";

/// Answers a decision from its own chat. A refusal is said on that page.
fn reply_in_chat(s: &mut Desktop, item: &Value, allow: bool) {
    let Some(reason) = note(s, item) else { return };
    let action = &item["action"];
    let mut words = args(&[
        "session",
        "answer",
        "--session-ref",
        val(action, "session_ref"),
    ]);
    if !reason.is_empty() {
        words.push(format!("--reason={reason}"));
    }
    words.push(val(action, "question_id").to_owned());
    words.push(if allow { "continue" } else { "stop" }.into());
    let words: Vec<&str> = words.iter().map(String::as_str).collect();
    let id = val(item, "id").to_owned();
    s.change("session", &words, None, move |s, answer| {
        if answer.is_ok_and(|doc| doc["event"] == "result" && doc["ok"] == true) {
            s.history.notes.remove(&id);
            s.history.live.answered.insert(id);
            if s.nav.current() == Section::Workspace {
                s.reload()
            }
        }
    });
}
/// The reason a chat's decision needs, if any, and its two answers.
pub(super) fn in_chat(s: &Desktop, p: Palette, k: &Kit, item: &Value) -> (Option<El>, El) {
    let id = val(item, "id").to_owned();
    let saved = s.history.live.answered.contains(&id);
    let off = saved
        || s.changes.busy("session")
        || s.shown.unread("session_detail")
        || crate::workspace::conversation::connected::stale(s);
    let above = if saved {
        Some(
            label(
                "Answer saved. This chat will update in a moment.",
                12.,
                400.,
                p.secondary_text,
            )
            .role("status")
            .wrap(),
        )
    } else if item["action"]["reason_required"] == true {
        let empty = TextEdit::new("");
        let edit = s.history.notes.get(&id).unwrap_or(&empty);
        let invalid = !edit.text.trim().is_empty() && !valid_note(edit.text.trim());
        let title = "Reason (your organization requires one)";
        let key = id.clone();
        Some(
            col()
                .w_full()
                .gap(6.)
                .child(text(title).font(k.ty.ui_medium).color(p.foreground))
                .child(
                    TextInput::new(edit)
                        .label(title)
                        .read_only(off)
                        .on_edit(move |s: &mut Desktop| {
                            s.history.notes.entry(key.clone()).or_default()
                        })
                        .invalid(invalid)
                        .build(&crate::theme::form_fields(k, p))
                        .w_full()
                        .h(36.)
                        .border(1., p.input)
                        .fill(crate::theme::control_on_card(k))
                        .key(format!("chat-reason-{id}")),
                ),
        )
    } else {
        None
    };
    let summary = val(item, "summary");
    let off = off || note(s, item).is_none();
    let mut bar = row().gap(8.).flex_wrap().justify_end();
    if saved && !s.loading {
        bar = bar.child(link("Refresh again", p, Desktop::reload));
    }
    let font = k.ty.ui_medium;
    let (allow, block) = (item.clone(), item.clone());
    let bar = bar
        .child(
            crate::theme::secondary_button(k, "Allow one retry", |b| {
                b.disabled(off)
                    .on_press(move |s: &mut Desktop| reply_in_chat(s, &allow, true))
            })
            .label(format!("Allow one retry: {summary}"))
            .key(format!("chat-allow-{id}"))
            .press_on_return(),
        )
        .child(
            Button::new("Keep blocked")
                .label_with(move |_, ink| text("Keep blocked").font(font).color(ink))
                .control_size(ControlSize::Small)
                .variant(ButtonVariant::Contrast)
                .disabled(off)
                .on_press(move |s: &mut Desktop| reply_in_chat(s, &block, false))
                .build(k)
                .label(format!("Keep blocked: {summary}"))
                .key(format!("chat-block-{id}"))
                .press_on_return(),
        );
    (above, bar)
}

/// The buttons under one waiting decision.
pub(super) fn controls(s: &Desktop, p: Palette, k: &Kit, group: &Value, item: &Value) -> El {
    let live = &s.history.live;
    let id = val(item, "id").to_owned();
    let mut bar = row()
        .w_full()
        .flex_wrap()
        .gap(8.)
        .items_center()
        .justify_end();
    let session = val(group, "session_ref").to_owned();
    let decision = id.clone();
    let open = move |s: &mut Desktop| open_from(s, session.clone(), &decision);
    let press = |name: &str, main: bool, off: bool, run: fn(&mut Desktop, &Value)| {
        let target = item.clone();
        let run = move |s: &mut Desktop| run(s, &target);
        let button = if main {
            Button::new(name.to_owned())
                .control_size(ControlSize::Small)
                .variant(ButtonVariant::Contrast)
                .disabled(off)
                .on_press(run)
                .build(k)
        } else {
            crate::theme::secondary_button(k, name, |b| b.disabled(off).on_press(run))
        };
        button.press_on_return()
    };
    if live.unconfirmed.contains(&id) {
        return bar.child(press(
            "Check again",
            false,
            live.busy.is_some(),
            |s, item| {
                if s.history.live.busy.is_none() {
                    recheck(s, item.clone(), None, None)
                }
            },
        ));
    }
    let settled = live.answered.contains(&id);
    // One shown from before may have been answered since.
    let off = live.busy.is_some() || settled || !decisions::certain(s, item);
    if settled && !s.loading {
        bar = bar.child(link("Refresh again", p, reread));
    }
    let chat = |main: bool| {
        let open = open.clone();
        Button::new("Open chat")
            .control_size(ControlSize::Small)
            .variant(if main {
                ButtonVariant::Contrast
            } else {
                ButtonVariant::Outline
            })
            .on_press(open)
            .build(k)
            .key(format!("decision-open-{id}"))
            .press_on_return()
    };
    let summary = val(item, "summary");
    let action = &item["action"];
    let own =
        item["session_ref"] == group["session_ref"] && action["session_ref"] == item["session_ref"];
    let handoff = item["kind"] == "handoff";
    if handoff && item["question_id"] == "unverified" && own {
        return bar
            .child(chat(false))
            .child(press("Return for correction", false, off, |s, item| {
                let words = [
                    "session",
                    "return-handoff",
                    val(item, "session_ref"),
                    "unverified",
                ];
                settle(s, item, args(&words), None)
            }))
            .child(press("Retry verification", true, off, verify));
    }
    match val(action, "type") {
        "answer" => {
            let off = off || note(s, item).is_none();
            let start = {
                let open = open.clone();
                link("Open chat", p, open).key(format!("decision-open-{id}"))
            };
            row()
                .w_full()
                .items_center()
                .flex_wrap()
                .gap(8.)
                .child(start)
                .child(el().grow(1.))
                .child(
                    bar.w(0.)
                        .grow(1.)
                        .child(
                            press("Allow one retry", false, off, |s, i| reply(s, i, true))
                                .label(format!("Allow one retry: {summary}"))
                                .key(format!("decision-allow-{id}")),
                        )
                        .child(
                            press("Keep blocked", true, off, |s, i| reply(s, i, false))
                                .label(format!("Keep blocked: {summary}"))
                                .key(format!("decision-block-{id}")),
                        ),
                )
        }
        "review_handoff" if handoff && own && action["question_id"] == item["question_id"] => {
            fn decide(s: &mut Desktop, item: &Value, verb: &str) {
                let words = [
                    "session",
                    verb,
                    val(item, "session_ref"),
                    val(item, "question_id"),
                ];
                settle(s, item, args(&words), None)
            }
            bar = bar
                .child(press("Dismiss handover", false, off, |s, i| {
                    decide(s, i, "dismiss-handoff")
                }))
                .child(press("Review again", false, off, verify));
            if !live.outdated.contains(&id) {
                bar = bar
                    .child(press("Return for correction", false, off, |s, i| {
                        decide(s, i, "return-handoff")
                    }))
                    .child(press("Allow this handover once", false, off, |s, i| {
                        decide(s, i, "authorize-handoff")
                    }));
            }
            bar
        }
        "allow_drift_once" => bar
            .child(
                press(
                    "Allow one retry",
                    false,
                    off || note(s, item).is_none(),
                    allow_drift,
                )
                .key(format!("decision-allow-{id}")),
            )
            .child(
                press("Keep blocked", true, off, |s, item| {
                    // Unanswered, it stays blocked, so there is nothing to send.
                    s.history.collapse(val(item, "id"));
                    s.history.notice = Some(format!(
                        "Kept blocked. {} can’t do this unless you allow it.",
                        provider(val(item, "provider"))
                    ));
                })
                .label(format!("Keep blocked: {summary}"))
                .key(format!("decision-block-{id}")),
            )
            .child(chat(true)),
        _ => bar.child(chat(false)),
    }
}

/// Why the last answer was not saved.
pub(super) fn error(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let message = s.history.live.error.clone()?;
    Some(crate::shell::error_note(message, p, k).w_full())
}

fn set_decides(s: &mut Desktop, on: bool) {
    let input = serde_json::json!({"changes": {DECIDES: on}});
    s.change(
        "agent-decides",
        &["config", "set"],
        Some(input),
        |s, answer| {
            if answer.is_ok_and(|doc| doc["ok"] == false) {
                s.changes.distrust(
                    "agent-decides",
                    "Couldn’t save this setting. Try again or change it in Settings.",
                );
            }
            if here(s) {
                s.reload()
            }
        },
    );
}

/// Who answers a paused action on this machine.
pub(super) fn agent_decides(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let doc = s.docs.get("deciding")?;
    let value = list(&doc["values"]).iter().find(|v| v["key"] == DECIDES);
    let on = value.is_some_and(|v| v["value"] == true);
    let about = match value {
        None => {
            "This setting isn’t available here. Open Settings to choose who answers a paused action."
        }
        Some(_) if on => {
            "An agent can let itself try a stopped action once, without asking you (except for Block rules and protected files)."
        }
        Some(_) => "You decide whether a paused action can be tried again.",
    };
    let words = col()
        .min_w(0.)
        .grow(1.)
        .shrink()
        .child(
            text("Let my agent decide")
                .font(TextStyle::new(14., 600.).lh(20.))
                .color(p.foreground),
        )
        .child(text(about).font(k.ty.ui).color(p.muted).wrap());
    let words = words.children(
        value
            .and_then(crate::settings::lock_of)
            .map(|note| text(note).font(k.ty.small).color(p.muted)),
    );
    let control = if let Some(value) = value {
        rune_kit::Switch::new(on)
            .label("Let my agent decide")
            .hide_label()
            .disabled(
                !s.can_change() || s.changes.busy("agent-decides") || value["read_only"] == true,
            )
            .on_toggle(move |s: &mut Desktop| {
                if on {
                    set_decides(s, false)
                } else {
                    s.history.live.confirming = true
                }
            })
            .build(k)
            .key("agent-decides")
    } else {
        crate::theme::secondary_button(k, "Open Settings", |b| {
            b.on_press(|s: &mut Desktop| s.go(Section::Settings))
        })
        .key("decision-settings")
        .press_on_return()
    };
    let mut card = col()
        .role("region")
        .label("Let my agent decide")
        .w_full()
        .gap(8.)
        .px(25.)
        .py(15.)
        .fill(p.card)
        .radius(12.)
        .border(1., p.border)
        .shadow(1., 3., rune::Color::BLACK.alpha(0.10))
        .child(
            row()
                .w_full()
                .items_center()
                .gap(16.)
                .child(words)
                .child(control),
        );
    if let Some(failure) = s.changes.error("agent-decides") {
        card = card.child(crate::shell::error_note(in_app_words(failure.text()), p, k));
    }
    Some(card)
}

pub(crate) fn overlay(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    if !s.history.live.confirming {
        return None;
    }
    let close = |s: &mut Desktop| s.history.live.confirming = false;
    let paragraph = |words: &str| label(words, 14., 400., p.secondary_text).wrap();
    Some(crate::shell::modal(
        "agent-decides",
        "Let your agent decide?",
        480.,
        close,
        col()
            .w_full()
            .px(25.)
            .gap(16.)
            .child(paragraph("When an action is stopped, the agent that was stopped can approve it once without asking you. It can still leave a decision to you."))
            .child(paragraph("You can review its decisions in the chat. Block rules still block, and the agent can never approve changes to protected files or skip an unfinished Security Check.")),
        row()
            .w_full()
            .px(25.)
            .pt(20.)
            .pb(25.)
            .gap(8.)
            .justify_end()
            .child(crate::theme::dialog_button(k, "Cancel", |b| b.on_press(close)))
            .child(
                Button::new("Let my agent decide")
                    .variant(ButtonVariant::Contrast)
                    .on_press(move |s: &mut Desktop| {
                        close(s);
                        set_decides(s, true)
                    })
                    .build(k)
                    .h(36.)
                    .px(16.)
                    .key("agent-decides-confirm"),
            ),
        p,
    ))
}
