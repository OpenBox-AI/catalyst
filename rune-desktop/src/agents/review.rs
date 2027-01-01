//! Review documents are read-only. Only an offline preview can replay a
//! recorded answer, without sending free text to an engine or to storage.
use super::*;
use rune::TextEdit;
use rune_kit::TextArea;
use std::collections::BTreeSet;

#[derive(Default)]
pub(super) struct State {
    items: Pager,
    rows: Pager,
    asking: Option<String>,
    marked: BTreeSet<String>,
    previous: BTreeSet<String>,
    reason: TextEdit,
    size: crate::theme::EditorSize,
    answer: Option<Result<String, String>>,
}
impl State {
    pub(super) fn reset(&mut self) {
        *self = Self {
            previous: std::mem::take(&mut self.previous),
            ..Self::default()
        };
    }
}

#[derive(Default)]
pub(super) struct Pager {
    page: usize,
    size_index: usize,
    choosing: bool,
}
impl Pager {
    fn size(&self) -> usize {
        [10, 25, 50][self.size_index]
    }
    fn index(&self, total: usize) -> usize {
        self.page.min(total.div_ceil(self.size()).saturating_sub(1))
    }
    pub(super) fn shown<'a, T>(&self, all: &'a [T]) -> &'a [T] {
        let start = self.index(all.len()) * self.size();
        &all[start..(start + self.size()).min(all.len())]
    }
    pub(super) fn append(
        &self,
        panel: El,
        total: usize,
        key: &'static str,
        k: &Kit,
        p: Palette,
        get: fn(&mut Desktop) -> &mut Pager,
    ) -> El {
        if total <= 10 {
            return panel;
        }
        let end = total.div_ceil(self.size());
        let at = self.index(total);
        let mut controls = row()
            .w_full()
            .flex_wrap()
            .items_center()
            .px(24.)
            .py(12.)
            .gap(8.);
        if end > 1 {
            let go = move |i| move |s: &mut Desktop| get(s).page = i;
            controls = controls.child(
                crate::theme::secondary_button(k, "Previous", |b| {
                    b.disabled(at == 0).on_press(go(at.saturating_sub(1)))
                })
                .key(format!("{key}-prev")),
            );
            let mut last = 0;
            for i in 0..end {
                if i != 0 && i + 1 != end && i.abs_diff(at) > 2 {
                    continue;
                }
                if i > last + 1 {
                    controls = controls.child(label("…", 14., 400., p.muted));
                }
                let mut page = Button::new((i + 1).to_string())
                    .variant(ButtonVariant::Ghost)
                    .on_press(go(i))
                    .build(k)
                    .size(32., 32.)
                    .px(0.)
                    .focus_selected(i == at)
                    .key(format!("{key}-page-{}", i + 1));
                if i == at {
                    page = page.border(1., p.border);
                }
                controls = controls.child(page);
                last = i;
            }
            controls = controls.child(
                crate::theme::secondary_button(k, "Next", |b| {
                    b.disabled(at + 1 == end)
                        .on_press(go((at + 1).min(end - 1)))
                })
                .key(format!("{key}-next")),
            );
        } else {
            controls = controls.child(label(format!("{total} items"), 14., 400., p.muted));
        }
        controls = controls.child(el().grow(1.)).child(
            action(k, &format!("{} per page", self.size()), move |s| {
                let pager = get(s);
                pager.choosing = !pager.choosing;
            })
            .label("Rows per page")
            .expanded(self.choosing)
            .key(format!("{key}-size")),
        );
        if self.choosing {
            for (i, size) in [10, 25, 50].into_iter().enumerate() {
                controls = controls.child(
                    action(k, &format!("{size} per page"), move |s| {
                        *get(s) = Pager {
                            size_index: i,
                            ..Pager::default()
                        }
                    })
                    .key(format!("{key}-size-{size}")),
                );
            }
        }
        panel.child(line(p)).child(controls)
    }
}

fn humanize(value: &str) -> String {
    let words = value
        .split(['.', '_', '/', '-'])
        .filter(|v| !v.is_empty())
        .collect::<Vec<_>>()
        .join(" ");
    let mut chars = words.trim().chars();
    let Some(first) = chars.next() else {
        return String::new();
    };
    format!("{}{}", first.to_uppercase(), chars.as_str())
}
fn reason(text: &str) -> String {
    match text {
        "no_worker" => "Could not hand off to Jev",
        "no_spare_stream" => "No spare scorer was ready",
        "busy" => "Jev was busy",
        "no_slot" => "Capacity reserved for live checks",
        "preempted" => "Interrupted by live work",
        "inconclusive" => "Inconclusive answer",
        "oversize" => "Input too large",
        "unavailable" => "Scoring unavailable",
        other => return humanize(other),
    }
    .into()
}
fn setting(
    p: Palette,
    k: &Kit,
    title: String,
    description: &str,
    notes: Vec<String>,
    control: Option<El>,
) -> El {
    let mut words = col().grow(1.).shrink().min_w(0.).child(
        text(title)
            .font(k.ty.ui_medium)
            .color(p.foreground)
            .wrap_anywhere(),
    );
    if !description.is_empty() {
        words = words.child(
            text(description.to_owned())
                .font(k.ty.small.lh(18.))
                .color(p.muted)
                .mt(2.)
                .max_w(560.)
                .wrap(),
        );
    }
    for note in notes {
        words = words.child(
            text(note)
                .font(k.ty.small.lh(18.))
                .color(p.muted)
                .mt(4.)
                .wrap_anywhere(),
        );
    }
    let mut body = row()
        .w_full()
        .items_start()
        .gap(16.)
        .px(24.)
        .py(16.)
        .child(words);
    if let Some(c) = control {
        body = body.child(c);
    }
    col().w_full().child(line(p)).child(body)
}

fn target(event: &Value) -> &str {
    event["occurrence_id"]
        .as_str()
        .unwrap_or_else(|| word(&event["decision_id"]))
}
fn eligible(event: &Value) -> bool {
    event["jev"] == "safe"
        && !word(&event["rule_id"]).is_empty()
        && matches!(word(&event["action"]), "hold" | "warn" | "deny")
        && !target(event).is_empty()
}
fn matches_record(record: &Value, event: &Value) -> bool {
    let args = list(&record["args"]);
    eligible(event)
        && record["decision_id"] == event["decision_id"]
        && args.len() == 3
        && args[0] == "checks"
        && args[1] == "wrong"
        && args[2] == target(event)
}
fn recording<'a>(s: &'a Desktop, event: &Value) -> Option<&'a Value> {
    if s.closed
        || s.in_setup
        || s.reader.is_some()
        || s.nav.current() != Section::Agents
        || s.filters.state.as_deref() != Some("review")
        || s.loading
        || s.error.is_some()
        || !eligible(event)
    {
        return None;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    {
        let mut matches = list(&s.preview.as_ref()?.security["feedback"])
            .iter()
            .filter(|record| matches_record(record, event));
        let result = matches.next()?;
        if matches.next().is_none() {
            return Some(result);
        }
    }
    None
}

const CHANGE: &str = "rule-wrong";
const FAILED: &str = "Catalyst couldn’t record this answer. Try again.";
fn markable(s: &Desktop, event: &Value) -> bool {
    if s.can_change() {
        eligible(event) && !s.changes.busy(CHANGE)
    } else {
        recording(s, event).is_some()
    }
}
fn send(s: &mut Desktop, event: &Value) {
    let id = word(&event["decision_id"]).to_owned();
    let why = s.agents.review.reason.text.trim();
    let why = (!why.is_empty()).then(|| format!("--reason={why}"));
    let args: Vec<&str> = ["checks", "wrong", target(event)]
        .into_iter()
        .chain(why.as_deref())
        .collect();
    let asked = event.clone();
    s.change(CHANGE, &args, None, move |s, answer| {
        let result = match answer {
            Ok(doc) => said(&doc, &asked),
            Err(failure) => Err(crate::changes::in_app_words(failure.text())),
        };
        let state = &mut s.agents.review;
        if result.is_ok() {
            state.marked.insert(id.clone());
        }
        if state.asking.as_deref() == Some(&id) {
            if result.is_ok() {
                state.reason = TextEdit::default();
            }
            state.answer = Some(result);
        }
    });
}
fn response(record: &Value, event: &Value, repeat: bool) -> Result<String, String> {
    if !matches_record(record, event) {
        return Err(FAILED.into());
    }
    let result = &record[if repeat { "repeat" } else { "result" }];
    if result["kind"] == "error" {
        return Err(result["message"].as_str().unwrap_or(FAILED).into());
    }
    if result["kind"] != "result" || result["ok"] != true {
        return Err(FAILED.into());
    }
    said(&result["body"], event)
}
/// What the CLI said about the answer, if it is about this decision.
fn said(body: &Value, event: &Value) -> Result<String, String> {
    let failed = FAILED;
    if body["event"] != "result"
        || body["schema_version"] != 1
        || body["ok"] != true
        || body["check"] != "safety"
        || body["occurrence_id"] != target(event)
        || body["rule"] != event["rule_id"]
    {
        return Err(failed.into());
    }
    let message = word(&body["text"]);
    let message = message
        .strip_prefix("OpenBox:")
        .or_else(|| message.strip_prefix("Catalyst:"))
        .unwrap_or(message)
        .trim();
    let mut chars = message.chars();
    let first = chars.next().ok_or(failed)?;
    Ok(format!("{}{}", first.to_uppercase(), chars.as_str()))
}
pub(crate) fn limit(edit: &mut TextEdit) {
    let mut units = 0;
    for (index, ch) in edit.text.char_indices() {
        units += ch.len_utf16();
        if units > 500 {
            *edit = TextEdit::new(edit.text[..index].to_owned());
            break;
        }
    }
}
fn current(s: &Desktop) -> Option<&Value> {
    let id = s.agents.review.asking.as_ref()?;
    let mut matches = list(&document(s, "rule_review")["items"])
        .iter()
        .filter(|v| v["decision_id"] == id.as_str());
    let event = matches.next()?;
    let known = eligible(event) && s.can_change() || recording(s, event).is_some();
    (matches.next().is_none() && known).then_some(event)
}
fn close(s: &mut Desktop) {
    let state = &mut s.agents.review;
    state.asking = None;
    state.size = Default::default();
    state.reason = TextEdit::default();
    state.answer = None;
}
fn submit(s: &mut Desktop) {
    let Some(event) = current(s) else { return };
    if s.can_change() {
        let event = event.clone();
        if markable(s, &event) {
            send(s, &event)
        }
        return;
    }
    let Some(record) = recording(s, event) else {
        return;
    };
    let id = word(&event["decision_id"]).to_owned();
    if s.agents.review.marked.contains(&id) {
        return;
    }
    let mut result = response(record, event, s.agents.review.previous.contains(&id));
    // The browser fixture's missing-route message contains the attempted
    // arguments. Keep any draft reason in this in-memory dialog only.
    let reason = s.agents.review.reason.text.trim();
    if let Err(message) = &mut result
        && !reason.is_empty()
        && *message
            == format!(
                "visual fixture has no route for checks wrong {}",
                target(event)
            )
    {
        message.push_str(" --reason ");
        message.push_str(reason);
    }
    let state = &mut s.agents.review;
    if result.is_ok() {
        state.previous.insert(id.clone());
        state.marked.insert(id);
        state.reason = TextEdit::default();
    }
    state.answer = Some(result);
}

pub(crate) fn overlay(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    let Some(event) = current(s) else { return };
    let state = &s.agents.review;
    let success = state.answer.as_ref().is_some_and(Result::is_ok);
    let heading = if success {
        "Marked wrong"
    } else {
        "Mark this as wrong?"
    };
    let mut body = col()
        .w_full()
        .px(25.)
        .pt(25.)
        .gap(16.)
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
            text(heading)
                .font(TextStyle::new(18., 600.).mono().lh(28.))
                .color(p.foreground)
                .role("heading"),
        );
    let mut buttons = row().w_full().px(25.).pt(20.).pb(25.).justify_end().gap(8.);
    if let Some(Ok(answer)) = &state.answer {
        body = body.child(
            text(answer.to_owned())
                .font(k.ty.ui)
                .color(p.secondary_text)
                .wrap(),
        );
        buttons = buttons.child(
            Button::new("Done")
                .variant(ButtonVariant::Contrast)
                .on_press(close)
                .build(k)
                .autofocus()
                .key("review-done"),
        );
    } else {
        let verb = match word(&event["action"]) {
            "deny" => "stopped this",
            "warn" => "noted this",
            _ => "asked you about this",
        };
        let rule = humanize(word(&event["rule_id"]));
        let device = if s.windows { "PC" } else { "Mac" };
        let effect = if word(&event["occurrence_id"]).is_empty() {
            " and does not change the check’s mode."
        } else {
            ". If a check is wrong often enough, Catalyst turns it down to a warning."
        };
        let copy = format!(
            "{rule} {verb}. If it shouldn’t have, tell us. Your answer stays on this {device}{effect}"
        );
        let question = "Why was it wrong? (optional)";
        body = body
            .child(text(copy).font(k.ty.ui).color(p.secondary_text).wrap())
            .child(
                col()
                    .w_full()
                    .gap(6.)
                    .child(text(question).font(k.ty.ui_medium).color(p.secondary_text))
                    .child(
                        state.size.field(
                            TextArea::new(&state.reason)
                                .label(question)
                                .width(None)
                                .wrap_anywhere()
                                .on_edit(|s: &mut Desktop| &mut s.agents.review.reason)
                                .on_change(|s: &mut Desktop, _| limit(&mut s.agents.review.reason)),
                            "review-reason",
                            k.ty.ui,
                            p,
                            k,
                            |s| Some(&mut s.agents.review.size),
                        ),
                    )
                    .child(
                        label(
                            format!("{} of 500", state.reason.text.encode_utf16().count()),
                            14.,
                            400.,
                            p.muted,
                        )
                        .role("status"),
                    ),
            );
        if let Some(Err(message)) = &state.answer {
            body = body.child(
                text(message.clone())
                    .font(k.ty.ui)
                    .color(p.danger.fg)
                    .role("alert")
                    .w_full()
                    .px(17.)
                    .py(13.)
                    .radius(10.)
                    .fill(p.error_surface)
                    .wrap_anywhere(),
            );
        }
        buttons = buttons
            .child(
                action(k, "Cancel", close)
                    .h(36.)
                    .px(16.)
                    .key("review-cancel"),
            )
            .child(
                Button::new(if state.answer.is_some() {
                    "Try again"
                } else {
                    "Mark as wrong"
                })
                .variant(ButtonVariant::Contrast)
                .on_press(submit)
                .build(k)
                .key("review-submit"),
            );
    }
    let panel = col()
        .key("review-confirm")
        .role("dialog")
        .label(if success { heading } else { "This is wrong" })
        .modal(true, close)
        .modal_click_outside(false)
        .w_full()
        .max_w(480.)
        .shrink()
        .min_h(0.)
        .fill(p.card)
        .border(1., p.border)
        .radius(16.)
        .shadow(12., 24., rune::Color::BLACK.alpha(0.15))
        .child(body)
        .child(buttons);
    layers.push(crate::shell::dialog_layer(panel, p));
}

pub(super) fn view(s: &Desktop, p: Palette, k: &Kit, page: El) -> El {
    let doc = document(s, "rule_review");
    let state = &s.agents.review;
    let (checked, missed) = scores(doc);
    let reasons = doc["miss_reasons"]
        .as_object()
        .into_iter()
        .flatten()
        .map(|(key, n)| format!("{} · {n}", reason(key)))
        .collect();
    let summary=card(p,"Rule review",Some(action(k,"Refresh",Desktop::refresh).key("review-refresh")))
        .child(setting(p,k,format!("{checked} scored · {missed} missed"),
            "Jev reviews recent decisions when a spare scorer is available. A disagreement leaves the original decision in place. Only your feedback can mark a rule wrong.",vec![],None))
        .child(setting(p,k,"Review coverage".into(),"Up to 8,192 observations from the last 7 days. Agreement rates exclude missed reviews.",reasons,None));
    let items = list(&doc["items"]);
    let mut disagreements = card(p, "Disagreements", None);
    if items.is_empty() {
        let caption = if checked == 0 {
            "No scored decisions yet"
        } else {
            "No disagreements found"
        };
        disagreements = disagreements.child(item(p, caption, "", None, el()));
    }
    if (items.len() as u64) < count(&doc["total_items"]) {
        disagreements = disagreements.child(item(
            p,
            &format!(
                "Showing the latest {} of {}",
                items.len(),
                doc["total_items"]
            ),
            "",
            None,
            el(),
        ));
    }
    for event in state.items.shown(items) {
        let id = word(&event["decision_id"]);
        let row_id = word(&event["row_id"]);
        let title = event["rule_id"]
            .as_str()
            .map(str::to_owned)
            .unwrap_or_else(|| humanize(row_id));
        let action_name = match word(&event["action"]) {
            "deny" => "Denied",
            "hold" => "Held",
            "warn" => "Warned",
            "record" => "Recorded only",
            _ => "Allowed",
        };
        let verdict = if event["jev"] == "safe" {
            "the action as safe"
        } else {
            "a risk"
        };
        let description = format!(
            "{action_name} · Jev assessed {verdict} · {}",
            crate::history::time(s, word(&event["at"]), true)
        );
        let control = if !eligible(event) {
            None
        } else if state.marked.contains(id) {
            Some(pill(p, "Marked wrong"))
        } else {
            let key = id.to_owned();
            let enabled = markable(s, event);
            let mut button = crate::theme::secondary_button(k, "Mark rule wrong…", |b| {
                b.disabled(!enabled).on_press(move |s: &mut Desktop| {
                    close(s);
                    s.agents.review.asking = Some(key.clone());
                })
            })
            .key(format!("review-mark-{id}"));
            if !enabled {
                button = button.help("Rule feedback is unavailable in this read-only build.");
            }
            Some(button)
        };
        disagreements = disagreements.child(setting(
            p,
            k,
            title,
            &description,
            vec![format!("Row {row_id} · Decision {id}")],
            control,
        ));
    }
    let disagreements =
        state
            .items
            .append(disagreements, items.len(), "disagreements", k, p, |s| {
                &mut s.agents.review.items
            });
    let mut page = page.gap(16.).child(summary).child(disagreements);
    let rows = list(&doc["rows"]);
    if !rows.is_empty() {
        let mut agreement = card(p, "Agreement by row", None);
        for r in state.rows.shown(rows) {
            let score = r["agreement_rate"]
                .as_f64()
                .map(|v| format!("{:.1}%", v * 100.))
                .unwrap_or_else(|| "No scores".into());
            let counts = format!(
                "{} agreed · {} disagreed · {} missed",
                r["agreed"], r["disagreed"], r["missed"]
            );
            agreement = agreement.child(setting(
                p,
                k,
                word(&r["row_id"]).into(),
                &counts,
                vec![],
                Some(pill(p, &score)),
            ));
        }
        page = page.child(
            state
                .rows
                .append(agreement, rows.len(), "agreement", k, p, |s| {
                    &mut s.agents.review.rows
                }),
        );
    }
    page
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn preview_feedback_is_bound_to_the_current_decision_rule_and_target() {
        let doc: Value = serde_json::from_str(include_str!(
            "../../../desktop/src/cli/__fixtures__/checks__review.json.golden"
        ))
        .unwrap();
        let event = &doc["items"][0];
        let id = &event["decision_id"];
        let record = json!({
            "decision_id":id,
            "args":["checks","wrong",id],
            "result":{"kind":"result","ok":true,"body":{
                "event":"result","schema_version":1,"ok":true,"check":"safety",
                "rule":event["rule_id"],"occurrence_id":id,"text":"OpenBox: marked wrong."
            }}
        });
        assert_eq!(response(&record, event, false), Ok("Marked wrong.".into()));
        assert!(response(&record, event, true).is_err());
        for field in [
            "event",
            "schema_version",
            "ok",
            "check",
            "occurrence_id",
            "rule",
        ] {
            let mut invalid = record.clone();
            invalid["result"]["body"][field] = json!("another");
            assert!(response(&invalid, event, false).is_err());
        }
        let mut wrong = record;
        wrong["args"][1] = json!("unrelated");
        assert!(response(&wrong, event, false).is_err());
        assert!(recording(&Desktop::default(), event).is_none());
    }

    #[test]
    fn reason_respects_browser_utf16_limit_without_splitting_a_character() {
        let mut edit = TextEdit::new(format!("{}😄", "x".repeat(499)));
        limit(&mut edit);
        assert_eq!(edit.text, "x".repeat(499));
    }

    #[test]
    fn page_clamps_after_refresh() {
        let pager = Pager {
            page: 8,
            ..Default::default()
        };
        let rows = vec![Value::Null; 12];
        assert_eq!(pager.shown(&rows).len(), 2);
        assert_eq!(pager.shown(&rows[..8]).len(), 8);
        assert!(pager.shown::<u8>(&[]).is_empty());
    }
}
