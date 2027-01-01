//! What a chat waits for on its Goal & rules page: an off-goal retry, history
//! that went missing, and rule blocks to answer.
use super::edits::CHANGE;
use super::*;
use rune_kit::{Checkbox, RadioGroup, RadioItem};

#[cfg(test)]
#[path = "reply_tests.rs"]
mod reply_tests;

const ALLOWED: &str =
    "Allowed once. Ask the agent to try again in its chat. Other goal checks still apply.";

/// The answer being written, for one chat.
#[derive(Default)]
pub(in crate::workspace) struct State {
    chat: String,
    ids: Vec<String>,
    kind: Option<&'static str>,
    reason: TextEdit,
    size: crate::theme::EditorSize,
    allowed: bool,
}

fn draft(s: &mut Desktop) -> Option<&mut State> {
    let chat = reference(detail(s)?).to_owned();
    if s.workspace.replies.chat != chat {
        s.workspace.replies = State {
            chat,
            ..Default::default()
        };
    }
    Some(&mut s.workspace.replies)
}
fn written<'a>(s: &'a Desktop, doc: &Value) -> Option<&'a State> {
    let state = &s.workspace.replies;
    (state.chat == reference(doc)).then_some(state)
}
fn ready(s: &Desktop) -> bool {
    s.can_change() && !s.changes.busy(CHANGE) && menu(s).is_some()
}
/// Runs one command about the open chat, then reads the chat again.
fn tell(s: &mut Desktop, args: &[&str], done: fn(&mut State)) {
    let Some(doc) = detail(s).filter(|_| ready(s)) else {
        return;
    };
    let chat = reference(doc).to_owned();
    s.change(CHANGE, args, None, move |s, answer| {
        let saved = match answer {
            Ok(doc) => doc["event"] == "result" && doc["ok"] == true,
            Err(_) => return,
        };
        if !saved {
            s.changes
                .distrust(CHANGE, "Couldn’t save this change. Try again.");
            return;
        }
        if s.nav.current() != crate::Section::Workspace
            || s.filters.session.as_deref() != Some(&chat)
        {
            return;
        }
        if let Some(state) = draft(s) {
            done(state)
        }
        s.reload();
    });
}
fn id(s: &Desktop) -> Option<String> {
    Some(field(detail(s)?, "session_id").to_owned())
}
fn recover(s: &mut Desktop) {
    let Some(id) = id(s) else { return };
    tell(s, &["session", "recover", "--session", &id], |_| {});
}
fn allow_once(s: &mut Desktop, question: &str, revision: u64) {
    let Some(doc) = detail(s) else { return };
    let chat = reference(doc).to_owned();
    if let Some(state) = draft(s) {
        state.allowed = false
    }
    let revision = revision.to_string();
    let args = [
        "session",
        "drift",
        "allow-once",
        "--session-ref",
        &chat,
        "--goal-revision",
        &revision,
        question,
    ];
    tell(s, &args, |state| state.allowed = true);
}
fn complete(state: &State) -> bool {
    !state.ids.is_empty() && state.kind.is_some() && !state.reason.text.trim().is_empty()
}
fn send(s: &mut Desktop) {
    let Some(id) = id(s) else { return };
    let Some(state) = detail(s)
        .and_then(|doc| written(s, doc))
        .filter(|state| complete(state))
    else {
        return;
    };
    let mut args = vec!["session".to_owned(), "ack".into(), "--session".into(), id];
    args.extend(state.ids.iter().cloned());
    args.push(state.kind.unwrap_or_default().to_owned());
    args.push(state.reason.text.trim().to_owned());
    let args: Vec<&str> = args.iter().map(String::as_str).collect();
    tell(s, &args, |state| {
        state.ids.clear();
        state.kind = None;
        state.reason = TextEdit::default();
    });
}

/// Missing history, and that an off-goal retry was allowed.
pub(super) fn notices(s: &Desktop, doc: &Value, p: Palette, k: &Kit) -> Vec<El> {
    let mut out = Vec::new();
    let gap = field(doc, "history_gap");
    let missing = |v: &Value| !(v.is_null() || *v == Value::Bool(false) || *v == "");
    if missing(&doc["recovery"]) || !gap.is_empty() {
        let words = if gap.is_empty() {
            String::new()
        } else {
            format!("{}.", crate::history::humanize(gap))
        };
        let ok =
            crate::theme::secondary_button(k, "OK", |b| b.disabled(!ready(s)).on_press(recover))
                .key("chat-recover")
                .press_on_return();
        out.push(crate::pages::callout(
            p,
            false,
            "Some of this chat’s history is missing",
            &words,
            ok,
        ));
    }
    if written(s, doc).is_some_and(|state| state.allowed) {
        out.push(
            text(ALLOWED)
                .font(k.ty.ui)
                .color(p.secondary_text)
                .wrap()
                .w_full()
                .role("status")
                .padding(17.)
                .radius(12.)
                .fill(p.tint_brand)
                .border(1., p.info.border),
        );
    }
    out
}
/// The way to let one off-goal action through, where this machine can.
pub(super) fn retry(s: &Desktop, doc: &Value, question: &Value, k: &Kit) -> Option<El> {
    if doc["drift_approval"] != true {
        return None;
    }
    let id = field(question, "id").to_owned();
    let revision = question["goal_revision"].as_u64()?;
    let busy = s.changes.busy(CHANGE);
    let name = if busy {
        "Confirming…"
    } else {
        "Allow one retry"
    };
    Some(
        crate::theme::secondary_button(k, name, |b| {
            b.disabled(!ready(s))
                .on_press(move |s: &mut Desktop| allow_once(s, &id, revision))
        })
        .key(format!("drift-allow-{}", field(question, "id")))
        .press_on_return(),
    )
}

struct Block<'a> {
    id: &'a str,
    label: String,
    detail: Option<String>,
}
/// Only a rule that denied something, or an open block, takes an answer.
fn waiting<'a>(s: &Desktop, doc: &'a Value) -> Vec<Block<'a>> {
    let rules = array(&doc["constraints"])
        .iter()
        .filter(|c| c["released"] != true && c["denial"].is_object())
        .map(|c| {
            let paths = array(&c["denial"]["paths"]);
            let what = match paths.first().and_then(Value::as_str) {
                None => "Denied an action".to_owned(),
                Some(path) if paths.len() == 1 => format!("Denied a change to {path}"),
                Some(path) => format!("Denied a change to {path} and {} more", paths.len() - 1),
            };
            let at = crate::history::time(s, field(&c["denial"], "at"), true);
            Block {
                id: field(c, "id"),
                label: field(c, "text").to_owned(),
                detail: Some(format!("{what} · {at}")),
            }
        });
    let blocks = array(&doc["org_blocks"])
        .iter()
        .filter(|b| field(b, "answer").is_empty() && !array(&b["replies"]).is_empty())
        .map(|b| {
            let path = field(b, "path");
            Block {
                id: field(b, "id"),
                label: if path.is_empty() {
                    field(b, "label").to_owned()
                } else {
                    format!("{} · {path}", field(b, "label"))
                },
                detail: None,
            }
        });
    rules.chain(blocks).collect()
}
/// Each block a rule file or the organization made in this chat.
pub(super) fn blocks(s: &Desktop, doc: &Value, p: Palette, k: &Kit) -> Vec<(El, El)> {
    array(&doc["org_blocks"])
        .iter()
        .map(|b| {
            let answer = field(b, "answer");
            let (words, tone) = if !answer.is_empty() {
                let answer = crate::history::humanize(answer);
                (format!("Answered: {answer}"), p.neutral)
            } else if array(&b["replies"]).is_empty() {
                ("Blocked".into(), p.neutral)
            } else {
                ("Waiting for you".into(), p.warning)
            };
            let path = field(b, "path");
            let mut result = crate::history::humanize(field(b, "result"));
            if !path.is_empty() {
                result.push_str(&format!(" at {path}"))
            }
            let words_of = col()
                .grow(1.)
                .shrink()
                .min_w(0.)
                .child(
                    text(field(b, "label").to_owned())
                        .font(TextStyle::new(14., 400.).lh(20.))
                        .color(p.foreground)
                        .truncate(),
                )
                .child(
                    text(result)
                        .font(TextStyle::new(12., 400.).mono().lh(18.))
                        .color(p.muted)
                        .truncate(),
                );
            let state = row()
                .gap(12.)
                .items_center()
                .child(crate::shell::badge(words, tone, k))
                .child(label(
                    crate::history::time(s, field(b, "at"), false),
                    12.,
                    400.,
                    p.muted,
                ));
            (words_of, state)
        })
        .collect()
}
/// The form that answers the blocks that wait.
pub(super) fn answer(s: &Desktop, doc: &Value, p: Palette, k: &Kit) -> Option<El> {
    let waiting = waiting(s, doc);
    if waiting.is_empty() {
        return None;
    }
    let empty = State::default();
    let state = written(s, doc).unwrap_or(&empty);
    let busy = !ready(s);
    let mut list = col()
        .w_full()
        .gap(12.)
        .role("group")
        .label("Blocks waiting for you");
    for block in waiting {
        let id = block.id.to_owned();
        let check = Checkbox::new(state.ids.contains(&id))
            .icon(k.glyph.check)
            .label(block.label.clone())
            .hide_label()
            .disabled(busy)
            .on_toggle(move |s: &mut Desktop| {
                let Some(state) = draft(s) else { return };
                if state.ids.contains(&id) {
                    state.ids.retain(|known| *known != id)
                } else {
                    state.ids.push(id.clone())
                }
            })
            .build(&crate::theme::checks(k, p))
            .w(16.)
            .key(format!("block-{}", block.id));
        let mut words = col()
            .grow(1.)
            .shrink()
            .min_w(0.)
            .gap(2.)
            .child(label(block.label, 14., 400., p.foreground).wrap_anywhere());
        if let Some(detail) = block.detail {
            words = words.child(label(detail, 12., 400., p.muted).wrap_anywhere())
        }
        list = list.child(
            row()
                .w_full()
                .gap(8.)
                .items_start()
                .child(check)
                .child(words),
        );
    }
    let mut kinds = RadioGroup::new().disabled(busy);
    for (kind, name) in [
        ("exception", "Allow as an exception"),
        ("wrong", "This block is wrong"),
    ] {
        kinds = kinds.item(RadioItem::new(name, state.kind == Some(kind)).on_select(
            move |s: &mut Desktop| {
                if let Some(state) = draft(s) {
                    state.kind = Some(kind)
                }
            },
        ));
    }
    let area = rune_kit::TextArea::new(&state.reason)
        .label("Reason")
        .placeholder("Required")
        .width(None)
        .wrap_anywhere()
        .read_only(busy)
        .on_edit(|s: &mut Desktop| {
            // The chat is open while its form is, so the draft exists.
            let _ = draft(s);
            &mut s.workspace.replies.reason
        });
    let field = state.size.field(area, "block-reason", k.ty.ui, p, k, |s| {
        Some(&mut s.workspace.replies.size)
    });
    let font = k.ty.ui_medium;
    let send = Button::new("Send answer")
        .label_with(move |_, ink| text("Send answer").font(font).color(ink))
        .variant(ButtonVariant::Contrast)
        .control_size(ControlSize::Small)
        .disabled(busy || !complete(state))
        .on_press(send)
        .build(k)
        .key("block-send")
        .press_on_return();
    Some(
        col()
            .w_full()
            .gap(16.)
            .px(24.)
            .py(16.)
            .child(list)
            .child(kinds.build(k).label("Answer"))
            .child(
                col()
                    .w_full()
                    .gap(6.)
                    .child(label("Reason", 14., 500., p.foreground))
                    .child(field),
            )
            .child(row().w_full().justify_end().child(send)),
    )
}
