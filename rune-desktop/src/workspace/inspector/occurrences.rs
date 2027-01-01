//! Session-specific review of a recorded interruption. Nothing is sent about
//! a restored chat, and the simulator answers from its recording.
use super::*;

const CHANGE: &str = "check-wrong";

#[derive(Default)]
pub(in crate::workspace) struct State {
    asking: Option<Value>,
    error: Option<String>,
    reason: TextEdit,
    size: crate::theme::EditorSize,
    answer: Option<Value>,
    marked: HashSet<String>,
}
pub(super) fn close(s: &mut Desktop) {
    let state = &mut s.workspace.occurrences;
    state.asking = None;
    state.error = None;
    state.answer = None;
    state.reason = Default::default();
    state.size = Default::default();
}
/// Whether this interruption is on screen and can still be marked.
fn open(s: &Desktop, item: &Value) -> bool {
    if s.closed
        || s.in_setup
        || s.loading
        || s.scope != crate::startup::Route::Ready
        || s.nav.current() != crate::Section::Workspace
    {
        return false;
    }
    let id = field(item, "occurrence_id");
    if id.is_empty() || item["marked_wrong"] != false || s.workspace.occurrences.marked.contains(id)
    {
        return false;
    }
    // The answer belongs to the open detail, or to a row opened in place.
    let holds = |doc: &Value| !archived(doc) && array(&doc["occurrences"]).contains(item);
    match s.workspace.inspector.as_ref() {
        Some(q) => source(s, &q.session, &q.snapshot, &q.activity).is_some_and(holds),
        None => timeline_view::open_details(s).any(holds),
    }
}
fn markable(s: &Desktop, item: &Value) -> bool {
    if s.can_change() {
        open(s, item) && !s.changes.busy(CHANGE)
    } else {
        reply(s, item).is_some()
    }
}
fn send(s: &mut Desktop, item: &Value) {
    let id = field(item, "occurrence_id").to_owned();
    let why = s.workspace.occurrences.reason.text.trim();
    let why = (!why.is_empty()).then(|| format!("--reason={why}"));
    let args: Vec<&str> = ["checks", "wrong", &id]
        .into_iter()
        .chain(why.as_deref())
        .collect();
    s.workspace.occurrences.error = None;
    let id = id.clone();
    s.change(CHANGE, &args, None, move |s, answer| {
        let state = &mut s.workspace.occurrences;
        let asked = state
            .asking
            .as_ref()
            .is_some_and(|item| field(item, "occurrence_id") == id);
        match answer {
            Ok(doc)
                if doc["event"] == "result"
                    && doc["ok"] == true
                    && doc["occurrence_id"] == id.as_str() =>
            {
                state.marked.insert(id);
                if asked {
                    state.answer = Some(doc);
                    state.reason = TextEdit::default();
                }
            }
            _ if !asked => {}
            Ok(_) => {
                state.error = Some("Catalyst couldn’t record this answer. Try again.".into());
            }
            Err(failure) => {
                state.error = Some(crate::changes::in_app_words(failure.text()));
            }
        }
    });
}
fn reply<'a>(s: &'a Desktop, item: &Value) -> Option<&'a Value> {
    #[cfg(any(test, feature = "fixture-preview"))]
    {
        if s.reader.is_some() || !open(s, item) {
            return None;
        }
        let id = field(item, "occurrence_id");
        let mut rows = array(&s.preview.as_ref()?.evidence["wrong"])
            .iter()
            .filter(|r| r["occurrence_id"] == id && array(&r["args"]) == ["checks", "wrong", id]);
        let row = rows.next()?;
        let result = &row["result"];
        let body = &result["body"];
        if rows.next().is_some()
            || row["marked_wrong"] != true
            || result["kind"] != "result"
            || result["ok"] != true
            || body["schema_version"] != 1
            || body["event"] != "result"
            || body["ok"] != true
            || body["occurrence_id"] != id
            || body["rule"] != item["rule"]
            || body["check"] != item["check"]
        {
            return None;
        }
        Some(body)
    }
    #[cfg(not(any(test, feature = "fixture-preview")))]
    {
        let _ = (s, item);
        None
    }
}

fn submit(s: &mut Desktop) {
    if s.can_change() {
        if let Some(item) = s.workspace.occurrences.asking.clone()
            && markable(s, &item)
        {
            send(s, &item)
        }
        return;
    }
    let Some(item) = s.workspace.occurrences.asking.as_ref() else {
        return;
    };
    let Some(receipt) = reply(s, item).cloned() else {
        return;
    };
    let id = field(item, "occurrence_id").to_owned();
    let state = &mut s.workspace.occurrences;
    state.marked.insert(id);
    state.answer = Some(receipt);
    state.reason = TextEdit::default();
}

pub(super) fn view(s: &Desktop, doc: &Value, p: Palette, k: &Kit, mut body: El) -> El {
    if array(&doc["occurrences"]).is_empty() {
        return body;
    }
    let device = if s.windows { "PC" } else { "Mac" };
    body=body.child(divider(p)).child(section_title("Was it wrong?",p))
        .child(text(format!("If a check shouldn’t have stopped this, mark it wrong. Your answer stays on this {device}.")).font(k.ty.small.lh(18.)).color(p.muted).wrap());
    body.child(list(s, doc, "evidence", p, k))
}

/// Every interruption of one activity, each with its answer. `scope` keeps the
/// keys of an opened row apart from those of the full detail.
pub(in crate::workspace) fn list(s: &Desktop, doc: &Value, scope: &str, p: Palette, k: &Kit) -> El {
    let mut rows = col().w_full().gap(8.).role("list");
    for (i, item) in array(&doc["occurrences"]).iter().enumerate() {
        let id = field(item, "occurrence_id");
        let label = crate::history::humanize(field(item, "rule"));
        let action = match field(item, "action") {
            "block" => "Stopped it",
            "ask" => "Asked you first",
            "note" => "Noted it",
            other => other,
        };
        let button = if item["marked_wrong"] == true || s.workspace.occurrences.marked.contains(id)
        {
            row()
                .key(format!("{scope}-marked-{i}"))
                .h(24.)
                .px(9.)
                .items_center()
                .radius(12.)
                .fill(p.sunken)
                .border(1., p.border)
                .child(
                    text("Marked wrong")
                        .font(k.ty.small_medium)
                        .color(p.secondary_text),
                )
        } else {
            let enabled = markable(s, item);
            let target = item.clone();
            crate::theme::secondary_button(k, "This is wrong", |b| {
                b.disabled(!enabled).on_press(move |s: &mut Desktop| {
                    if s.workspace.occurrences.asking.is_none() && markable(s, &target) {
                        s.workspace.occurrences.asking = Some(target.clone());
                    }
                })
            })
            .label(format!("This is wrong: {label}"))
            .key(format!("{scope}-wrong-{i}"))
        };
        rows = rows.child(
            row()
                .w_full()
                .gap(12.)
                .items_center()
                .role("listitem")
                .child(
                    text(format!("{label} · {action}"))
                        .font(k.ty.ui_medium)
                        .color(p.foreground)
                        .spans(vec![
                            rune::Span::new(label.len(), label.len() + " · ".len() + action.len())
                                .size(12.)
                                .weight(400.)
                                .color(p.muted),
                        ])
                        .grow(1.)
                        .min_w(0.)
                        .shrink()
                        .wrap_anywhere(),
                )
                .child(button),
        );
    }
    rows
}

pub(super) fn overlay(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    let state = &s.workspace.occurrences;
    let Some(occurrence) = &state.asking else {
        return;
    };
    let success = state.answer.is_some();
    let title = if success {
        "Marked wrong"
    } else {
        "Mark this as wrong?"
    };
    let mut body = col()
        .w_full()
        .gap(16.)
        .px(25.)
        .pt(25.)
        .min_h(0.)
        .shrink()
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .child(crate::shell::icon_tile(
            if success { "check" } else { "shield" },
            p,
        ))
        .child(
            text(title)
                .font(TextStyle::new(18., 600.).mono().lh(28.))
                .color(p.foreground)
                .role("heading"),
        );
    let mut actions = row().w_full().justify_end().gap(8.).px(25.).pt(20.).pb(25.);
    if let Some(answer) = &state.answer {
        let raw = field(answer, "text");
        let message = raw
            .strip_prefix("OpenBox:")
            .or_else(|| raw.strip_prefix("Catalyst:"))
            .unwrap_or(raw)
            .trim();
        let (first, more) = message.split_once('\n').unwrap_or((message, ""));
        let mut chars = first.chars();
        let phrase = chars
            .next()
            .map(|c| format!("{}{}", c.to_uppercase(), chars.as_str()))
            .unwrap_or_else(|| "Marked wrong.".into());
        body = body.child(text(phrase).font(k.ty.ui).color(p.secondary_text).wrap());
        if !more.trim().is_empty() {
            let heading = if answer["needs_confirmation"] == true {
                "Turn a check down to a warning?"
            } else if answer["not_counted"] == true {
                "Your answer wasn’t saved"
            } else {
                match field(answer, "change") {
                    "promoted" => "A check now blocks",
                    "demoted" => "A check now only warns",
                    _ => "More from Catalyst",
                }
            };
            body = body.child(
                row()
                    .w_full()
                    .gap(12.)
                    .radius(12.)
                    .border(1., p.info.border)
                    .fill(p.tint_brand)
                    .padding(17.)
                    .child(crate::branding::icon("Agents", p.secondary_text).mt(2.))
                    .child(
                        col()
                            .grow(1.)
                            .min_w(0.)
                            .child(crate::pages::alert_title(heading, p))
                            .child(
                                text(more.trim().to_owned())
                                    .font(k.ty.ui)
                                    .color(p.secondary_text)
                                    .wrap_anywhere(),
                            ),
                    ),
            );
        }
        actions = actions.child(
            Button::new("Done")
                .variant(ButtonVariant::Contrast)
                .on_press(close)
                .build(k)
                .key("evidence-done")
                .autofocus()
                .press_on_return(),
        );
    } else {
        let rule = crate::history::humanize(field(occurrence, "rule"));
        let action = match field(occurrence, "action") {
            "block" => "stopped this",
            "ask" => "asked you about this",
            "note" => "noted this",
            _ => "flagged this",
        };
        let device = if s.windows { "PC" } else { "Mac" };
        let question = "Why was it wrong? (optional)";
        let editor = rune_kit::TextArea::new(&state.reason)
            .label(question)
            .width(None)
            .wrap_anywhere()
            .on_edit(|s: &mut Desktop| &mut s.workspace.occurrences.reason)
            .on_change(|s: &mut Desktop, _| {
                crate::agents::review::limit(&mut s.workspace.occurrences.reason)
            });
        body=body.child(text(format!("{rule} {action}. If it shouldn’t have, tell us. Your answer stays on this {device}. If a check is wrong often enough, Catalyst turns it down to a warning.")).font(k.ty.ui).color(p.secondary_text).wrap())
            .child(col().w_full().gap(6.).child(text(question).font(k.ty.ui_medium).color(p.secondary_text))
                .child(state.size.field(editor,"evidence-reason",k.ty.ui,p,k,|s|Some(&mut s.workspace.occurrences.size)))
                .child(text(format!("{} of 500",state.reason.text.encode_utf16().count())).font(k.ty.ui).color(p.muted).role("status")));
        if let Some(error) = &state.error {
            body = body.child(crate::shell::error_note(error.clone(), p, k).w_full());
        }
        actions = actions
            .child(
                crate::theme::dialog_button(k, "Cancel", |b| b.on_press(close))
                    .key("evidence-cancel-wrong"),
            )
            .child(
                Button::new("Mark as wrong")
                    .variant(ButtonVariant::Contrast)
                    .disabled(!markable(s, occurrence))
                    .on_press(submit)
                    .build(k)
                    .key("evidence-submit"),
            );
    }
    layers.push(crate::shell::dialog_layer(
        col()
            .key("evidence-confirm-wrong")
            .role("dialog")
            .label(if success { title } else { "This is wrong" })
            .modal(true, close)
            .modal_click_outside(false)
            .w_full()
            .max_w(480.)
            .min_h(0.)
            .shrink()
            .fill(p.card)
            .border(1., p.border)
            .radius(16.)
            .shadow(12., 24., rune::Color::BLACK.alpha(0.15))
            .child(body)
            .child(actions),
        p,
    ));
}
