//! The drawer holds one immutable finding and a private, transient feedback
//! draft. It closes once the report is recorded, and keeps the reason if not.
use super::*;
use rune::TextStyle;
use rune_kit::{IconButton, IconButtonVariant, TextArea};

#[derive(Default)]
pub(super) struct Report {
    pub(super) kind: Option<&'static str>,
    pub(super) reason: TextEdit,
    size: crate::theme::EditorSize,
    error: Option<String>,
    /// The CLI has the report and has not answered yet.
    sending: bool,
    pending: Option<Pending>,
}
struct Pending {
    #[cfg(any(test, feature = "fixture-preview"))]
    generation: u64,
    #[cfg(any(test, feature = "fixture-preview"))]
    entry: Value,
    #[cfg(any(test, feature = "fixture-preview"))]
    kind: &'static str,
    #[cfg(any(test, feature = "fixture-preview"))]
    due: Option<f64>,
}
impl Report {
    pub(super) fn busy(&self) -> bool {
        self.sending || self.pending.is_some()
    }
}

pub(crate) fn close(s: &mut Desktop) {
    s.finding = None;
    s.technical_details = false;
    s.history.report = Report::default();
    s.history.watching = None;
}
pub(crate) fn open(s: &mut Desktop, entry: Value) {
    close(s);
    s.finding = Some(entry)
}

pub(super) fn choices(e: &Value) -> &'static [&'static str] {
    if matches!(val(e, "kind"), "rule" | "catalyst")
        || !val(e, "report").is_empty()
        || val(e, "finding_id").is_empty()
    {
        return &[];
    }
    match val(e, "outcome") {
        "held" | "blocked" => &["false-alarm", "real-attack", "useful-block"],
        "allowed_once" | "allowed_always" | "needs_answer" => &["false-alarm", "real-attack"],
        _ => &[],
    }
}
fn copy(kind: &str) -> (&'static str, &'static str, &'static str) {
    match kind {
        "false-alarm" => (
            "False alarm",
            "Mark as a false alarm",
            "Say why this was fine. It helps tune the rule.",
        ),
        "real-attack" => (
            "Real problem",
            "Mark as a real attack",
            "Describe what you saw. This finding is kept as evidence.",
        ),
        _ => (
            "Prevented a mistake",
            "Describe the mistake it prevented",
            "Describe what this block helped you avoid.",
        ),
    }
}
pub(super) fn choose(s: &mut Desktop, kind: &'static str) {
    if !s.history.report.busy()
        && s.finding
            .as_ref()
            .is_some_and(|e| choices(e).contains(&kind))
    {
        s.history.report.kind = Some(kind);
    }
}

fn allowed(s: &Desktop, entry: &Value, kind: &str) -> bool {
    if s.closed
        || s.in_setup
        || s.reader.is_some() && !s.can_change()
        || s.loading
        || s.error.is_some()
        || s.scope != crate::startup::Route::Ready
        || !matches!(s.nav.current(), Section::Activity | Section::Overview)
        || !choices(entry).contains(&kind)
    {
        return false;
    }
    let source = |key: &str| s.docs.get(key).unwrap_or_else(|| doc(s, "today"));
    let matches = ["blocked", "allowed"]
        .into_iter()
        .flat_map(|key| list(&source(key)[key]))
        .filter(|row| row["finding_id"] == entry["finding_id"])
        .collect::<Vec<_>>();
    if matches.as_slice() != [entry] {
        return false;
    }
    if s.can_change() {
        return true;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    return recording(s, entry, kind).is_some();
    #[cfg(not(any(test, feature = "fixture-preview")))]
    false
}
#[cfg(any(test, feature = "fixture-preview"))]
fn recording<'a>(s: &'a Desktop, entry: &Value, kind: &str) -> Option<&'a Value> {
    let id = val(entry, "finding_id");
    let mut records = list(&s.preview.as_ref()?.activity_actions["reports"])
        .iter()
        .filter(|r| {
            r["finding_id"] == id
                && r["kind"] == kind
                && list(&r["args"]) == ["safety", "report", id, kind]
                && r["unchanged"] == true
        });
    let first = records.next()?;
    records.next().is_none().then_some(&first["result"])
}
fn ready(s: &Desktop) -> bool {
    let state = &s.history.report;
    !state.busy()
        && !state.reason.text.trim().is_empty()
        && state
            .kind
            .zip(s.finding.as_ref())
            .is_some_and(|(kind, e)| allowed(s, e, kind))
}
/// Records the report. The drawer may show another finding by the time the
/// answer arrives, so it is matched to the one that was sent.
fn report(s: &mut Desktop) {
    let form = &mut s.history.report;
    let (Some(kind), Some(entry)) = (form.kind, s.finding.clone()) else {
        return;
    };
    form.error = None;
    form.sending = true;
    let reason = form.reason.text.trim().to_owned();
    let id = val(&entry, "finding_id").to_owned();
    let args = ["safety", "report", &id, kind, &reason];
    s.change("finding", &args, None, move |s, answer| {
        if s.finding.as_ref() != Some(&entry) {
            return;
        }
        s.history.report.sending = false;
        s.history.report.error = match answer {
            Ok(doc) if doc["event"] == "result" && doc["ok"] == true => {
                close(s);
                s.reload();
                return;
            }
            Ok(_) => Some("Catalyst couldn’t record this answer. Try again.".into()),
            Err(failure) => Some(crate::changes::in_app_words(failure.text())),
        };
    });
}
pub(super) fn submit(s: &mut Desktop) {
    if s.can_change() {
        if ready(s) {
            report(s)
        }
        return;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if ready(s) {
        let form = &mut s.history.report;
        form.error = None;
        form.pending = Some(Pending {
            generation: s.generation,
            entry: s.finding.clone().unwrap(),
            kind: form.kind.unwrap(),
            due: None,
        });
    }
    #[cfg(not(any(test, feature = "fixture-preview")))]
    let _ = s;
}
#[cfg(any(test, feature = "fixture-preview"))]
pub(crate) fn poll(s: &mut Desktop, now: f64, tx: &mut rune::Tx) -> bool {
    let Some(mut pending) = s.history.report.pending.take() else {
        return false;
    };
    if s.generation != pending.generation
        || s.finding.as_ref() != Some(&pending.entry)
        || s.history.report.kind != Some(pending.kind)
        || !ready(s)
    {
        close(s);
        return true;
    }
    let due = *pending.due.get_or_insert(now + 0.12);
    if due > now {
        tx.wake_after(std::time::Duration::from_secs_f64(due - now));
        s.history.report.pending = Some(pending);
        return false;
    }
    let Some(reply) = recording(s, &pending.entry, pending.kind) else {
        return true;
    };
    let body = &reply["body"];
    if reply["kind"] == "result"
        && reply["ok"] == true
        && body["event"] == "result"
        && body["ok"] == true
        && body["schema_version"] == 1
    {
        close(s)
    } else {
        let mut message = reply["message"]
            .as_str()
            .unwrap_or("Catalyst couldn’t record this answer. Try again.")
            .to_owned();
        if message.starts_with("visual fixture has no route for safety report ") {
            message.push(' ');
            message.push_str(s.history.report.reason.text.trim());
        }
        s.history.report.error = Some(message);
    }
    true
}

pub(super) fn verdict(entry: &Value, p: Palette) -> El {
    let (code, caption, tone) = match val(entry, "outcome") {
        "blocked" | "held" => ("BLOCK", "Blocked", p.verdict_block),
        "needs_answer" => ("REQUIRE_APPROVAL", "Waiting for you", p.verdict_approval),
        _ => ("ALLOW", "Allowed", p.verdict_allow),
    };
    row()
        .label(code)
        .items_center()
        .h(24.)
        .px(9.)
        .radius(12.)
        .fill(tone.bg)
        .child(
            text(caption)
                .font(TextStyle::new(12., 500.).lh(18.))
                .color(tone.fg),
        )
}
fn note(value: impl Into<String>, p: Palette) -> El {
    text(value.into())
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(p.muted)
        .wrap_anywhere()
}
fn fact(title: &str, content: &str, width: f32, mono: bool, p: Palette, k: &Kit) -> El {
    row()
        .w_full()
        .items_start()
        .gap(12.)
        .child(text(title.to_owned()).font(k.ty.ui).color(p.muted).w(width))
        .child(
            text(content.to_owned())
                .font(if mono { k.ty.ui.mono() } else { k.ty.ui })
                .color(p.foreground)
                .min_w(0.)
                .grow(1.)
                .shrink()
                .wrap_anywhere()
                .selectable(true),
        )
}
fn technical(entry: &Value, p: Palette, k: &Kit) -> El {
    let mut details = col()
        .padding(13.)
        .radius(8.)
        .w_full()
        .gap(8.)
        .border(1., p.border)
        .fill(p.sunken);
    for (key, title) in [
        ("finding_id", "Finding ID"),
        ("rule_id", "Rule ID"),
        ("category", "Category"),
        ("severity", "Severity"),
        ("path", "Path"),
    ] {
        let value = val(entry, key);
        let plain = matches!(key, "category" | "severity");
        if value.is_empty() || (plain && matches!(val(entry, "kind"), "rule" | "catalyst")) {
            continue;
        }
        let display = match key {
            "category" => crate::agents::security::findings::category(value),
            "severity" => quality::humanize(value),
            _ => value.to_owned(),
        };
        details = details.child(fact(title, &display, 128., !plain, p, k));
    }
    let command = val(entry, "command");
    if !command.is_empty() {
        details = details.child(
            fact("Command", command, 128., true, p, k)
                .key("finding-command")
                .label("Command text")
                .focusable(true),
        )
    } else if entry["path"] == "tool_input.command" {
        details = details.child(fact("Command", "Not saved", 128., false, p, k))
    }
    details
}
fn dismiss(k: &Kit, key: &str) -> El {
    IconButton::new(k.glyph.close)
        .variant(IconButtonVariant::Ghost)
        .control_size(ControlSize::Small)
        .label("Close")
        .on_press(close)
        .build(k)
        .key(key.to_owned())
        .press_on_return()
}
fn secondary(k: &Kit, title: &str, action: impl Fn(&mut Desktop) + 'static) -> El {
    report_button(k, title, |b| b.on_press(action))
}
/// The outlined button at the size of a drawer's own buttons.
fn report_button(k: &Kit, title: &str, configure: impl FnOnce(Button) -> Button) -> El {
    crate::theme::secondary_button(k, title, configure)
        .h(36.)
        .px(16.)
        .press_on_return()
}
fn form(s: &Desktop, kind: &str, p: Palette, k: &Kit) -> El {
    let state = &s.history.report;
    let (_, title, hint) = copy(kind);
    let area = TextArea::new(&state.reason)
        .label("Reason")
        .placeholder("Reason (required)")
        .width(None)
        .read_only(state.busy())
        .wrap_anywhere()
        .on_edit(|s: &mut Desktop| &mut s.history.report.reason);
    let confirm = if s.windows {
        "Windows asks you to confirm on a separate screen. An agent can’t answer it."
    } else {
        "macOS asks for Touch ID or your password. An agent can’t answer it."
    };
    col()
        .w_full()
        .role("region")
        .label(title)
        .gap(8.)
        .child(line(p).mb(8.))
        .child(
            text(title)
                .font(TextStyle::new(14., 600.).mono().lh(20.))
                .color(p.foreground)
                .role("heading"),
        )
        .child(note(hint, p))
        .child(
            col()
                .w_full()
                .gap(6.)
                .child(text("Reason").font(k.ty.ui_medium).color(p.foreground))
                .child(
                    state
                        .size
                        .field(area, "finding-reason", k.ty.ui, p, k, |s| {
                            Some(&mut s.history.report.size)
                        }),
                ),
        )
        .child(note(confirm, p))
        .child(
            row()
                .w_full()
                .justify_end()
                .gap(12.)
                .child(
                    secondary(k, "Cancel", |s| {
                        if !s.history.report.busy() {
                            s.history.report.kind = None;
                            s.history.report.size = Default::default()
                        }
                    })
                    .disabled(state.busy())
                    .key("finding-cancel"),
                )
                .child(
                    Button::new("Save")
                        .variant(ButtonVariant::Ghost)
                        .disabled(!ready(s))
                        .on_press(submit)
                        .label_with(move |font, _| text("Save").font(font).color(p.primary_text))
                        .build(k)
                        .fill(p.primary)
                        .key("finding-save")
                        .press_on_return(),
                ),
        )
}

pub(crate) fn drawer(s: &Desktop, e: &Value, p: Palette, k: &Kit) -> El {
    let outcome = match val(e, "outcome") {
        "held" => "Stopped before it was sent".into(),
        "blocked" => "Blocked before it ran".into(),
        "needs_answer" => "Waiting for you".into(),
        "allowed_once" => "You allowed it once".into(),
        "allowed_always" => "You allowed it always".into(),
        other => quality::humanize(other),
    };
    let title = col()
        .grow(1.)
        .min_w(0.)
        .shrink()
        .gap(8.)
        .child(
            row()
                .items_center()
                .gap(12.)
                .child(verdict(e, p))
                .child(note(&outcome, p)),
        )
        .child(
            text(finding_name(e).to_owned())
                .font(TextStyle::new(16., 600.).mono().lh(24.))
                .color(p.foreground)
                .wrap_anywhere()
                .role("heading"),
        )
        .child(note(
            format!("Recorded at {}", time(s, val(e, "ts"), true)),
            p,
        ));
    let header = row()
        .w_full()
        .items_start()
        .gap(12.)
        .px(24.)
        .py(16.)
        .child(title)
        .child(dismiss(k, "close-finding"));
    let tool = e["tool"]
        .as_str()
        .filter(|t| !t.is_empty())
        .unwrap_or("Prompt");
    let reported = match val(e, "report") {
        "false_alarm" => Some((
            "As a false alarm",
            "You reported this finding as a false alarm.",
        )),
        "real_attack" => Some((
            "As a real attack",
            "You reported this finding as a real attack.",
        )),
        "useful_block" => Some(("Prevented a mistake", "You marked this block as helpful.")),
        _ => None,
    };
    let width = if reported.is_some() {
        63.
    } else if !val(e, "answer").is_empty() {
        87.
    } else {
        60.
    };
    let mut facts = col()
        .gap(8.)
        .w_full()
        .child(fact("Action", tool, width, false, p, k))
        .child(fact("Outcome", &outcome, width, false, p, k))
        .child(fact("Details", availability(e), width, false, p, k));
    if let Some((caption, _)) = reported {
        facts = facts.child(fact("Reported", caption, width, false, p, k))
    }
    if !val(e, "answer").is_empty() {
        facts = facts.child(fact(
            "Your answer",
            &quality::humanize(val(e, "answer")),
            width,
            false,
            p,
            k,
        ))
    }
    let mut tech = col()
        .w_full()
        .gap(8.)
        .child(line(p))
        .child(row().child(disclosure(
            "Technical details",
            "trigger",
            s.technical_details,
            p,
            |s| s.technical_details = !s.technical_details,
        )));
    if s.technical_details {
        tech = tech.child(technical(e, p, k))
    }
    let mut body = col()
        .key("finding-body")
        .w_full()
        .grow(1.)
        .shrink()
        .min_h(0.)
        .px(24.)
        .py(16.)
        .gap(16.)
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .child(facts)
        .child(tech);
    let message = |title: &str, detail: &str, brand: bool| {
        col()
            .w_full()
            .padding(17.)
            .radius(12.)
            .border(1., if brand { p.info.border } else { p.border })
            .fill(if brand { p.info.bg } else { p.sunken })
            .child(
                text(title.to_owned())
                    .font(TextStyle::new(14., 600.).lh(20.).tracking(-0.35))
                    .color(p.foreground),
            )
            .child(
                text(detail.to_owned())
                    .font(k.ty.ui)
                    .color(p.secondary_text)
                    .wrap(),
            )
    };
    if e["kind"] == "catalyst" {
        body = body.child(message(
            "Catalyst stopped this action",
            "Open its chat to see why. The agent was told.",
            true,
        ))
    }
    if e["outcome"] == "blocked" && !matches!(val(e, "kind"), "rule" | "catalyst") {
        body = body.child(message(
            "The agent was told why",
            "It may ask you to allow it once or always. Reply in the agent’s chat.",
            true,
        ))
    }
    if e["outcome"] == "held" {
        body=body.child(message("The prompt never reached the model","Catalyst stopped it. Remove what it found and send it again, or reply in the agent’s chat to allow it.",true))
    }
    if e["kind"] == "rule" && val(e, "answer").is_empty() {
        body = body.child(message(
            "Your rule stopped this action",
            "Answer it in its chat on the Goal & rules tab, or reply in the agent’s chat.",
            true,
        ))
    }
    if let Some((_, detail)) = reported {
        body = body.child(message("Already reported", detail, false))
    }
    let kinds = choices(e);
    if !kinds.is_empty() {
        body = body.child(match s.history.report.kind {
            Some(kind) => form(s, kind, p, k),
            None => note("Your feedback helps tune this rule.", p),
        });
        if let Some(err) = &s.history.report.error {
            body = body.child(
                text(err.clone())
                    .font(k.ty.ui)
                    .color(p.danger.fg)
                    .role("alert")
                    .wrap_anywhere(),
            )
        }
    }
    let mut panel = col()
        .key("finding-panel")
        .role("dialog")
        .label("Finding details")
        .modal(true, close)
        .w_full()
        .max_w(560.)
        .h_full()
        .fill(p.card)
        .child(header)
        .child(line(p))
        .child(body);
    if !kinds.is_empty() {
        let mut foot = row()
            .w_full()
            .gap(8.)
            .px(24.)
            .py(16.)
            .flex_wrap()
            .role("group")
            .label("Report this finding");
        // Each button is as wide as its words need, plus an even share of the
        // room left in the 512 points between the panel's edges.
        let needs = |kind: &str| {
            rune::text::measure(copy(kind).0, &[], k.ty.ui_medium, None).0 + 2. * (16. + 1.)
        };
        let n = kinds.len() as f32;
        let used = kinds.iter().map(|kind| needs(kind)).sum::<f32>() + 8. * (n - 1.);
        let spare = ((512. - used) / n).max(0.);
        for &kind in kinds {
            let btn = report_button(k, copy(kind).0, |b| {
                b.pressed(s.history.report.kind == Some(kind))
                    .disabled(s.history.report.busy())
                    .on_press(move |s: &mut Desktop| choose(s, kind))
            })
            .key(format!("report-{kind}"))
            .grow(needs(kind) + spare);
            foot = foot.child(btn)
        }
        panel = panel.child(line(p)).child(foot);
    }
    col()
        .absolute(0., 0.)
        .w_full()
        .h_full()
        .items_end()
        .fill(p.scrim)
        .child(panel)
}

pub(super) fn disclosure(
    title: &str,
    key: &str,
    expanded: bool,
    p: Palette,
    change: impl Fn(&mut Desktop) + 'static,
) -> El {
    control(title, p, change)
        .key(key.to_owned())
        .expanded(expanded)
        .gap(6.)
        .h(32.)
        .items_center()
        .child(
            crate::branding::icon("Back", p.secondary_text).rotate(if expanded {
                -std::f32::consts::FRAC_PI_2
            } else {
                std::f32::consts::PI
            }),
        )
        .child(
            text(title.to_owned())
                .font(TextStyle::new(14., 600.).lh(20.))
                .color(p.secondary_text),
        )
}
pub(crate) fn watched(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let entry = s.history.watching.as_ref()?;
    let title = quality::humanize(val(entry, "category"));
    let status = "Warned only — Catalyst didn’t stop it";
    let panel = col()
        .key("watched-panel")
        .w_full()
        .max_w(384.)
        .h_full()
        .role("dialog")
        .label(title.clone())
        .fill(p.card)
        .child(
            row()
                .w_full()
                .items_center()
                .gap(12.)
                .px(24.)
                .py(16.)
                .child(
                    text(title)
                        .font(TextStyle::new(18., 600.).mono().lh(28.))
                        .color(p.foreground)
                        .grow(1.)
                        .min_w(0.)
                        .wrap_anywhere(),
                )
                .child(dismiss(k, "close-watched")),
        )
        .child(line(p))
        .child(
            col()
                .grow(1.)
                .w_full()
                .px(24.)
                .py(16.)
                .gap(8.)
                .child(fact(
                    "Seen today",
                    &crate::pages::number(num(entry, "count")),
                    74.,
                    false,
                    p,
                    k,
                ))
                .child(
                    row()
                        .items_center()
                        .gap(12.)
                        .child(text("Outcome").font(k.ty.ui).color(p.muted).w(74.))
                        .child(
                            text(status)
                                .font(k.ty.small_medium.lh(18.))
                                .color(p.secondary_text)
                                .px(9.)
                                .py(3.)
                                .radius(12.)
                                .fill(p.sunken)
                                .border(1., p.border),
                        ),
                )
                .child(
                    note(
                        "To stop this kind of action, add a rule on the Rules page.",
                        p,
                    )
                    .mt(8.),
                ),
        )
        .child(line(p))
        .child(
            row().w_full().px(24.).py(16.).child(
                secondary(k, "Open built-in checks", |s| {
                    close(s);
                    activity::safety(s)
                })
                .key("watched-safety"),
            ),
        );
    Some(
        col()
            .absolute(0., 0.)
            .w_full()
            .h_full()
            .items_end()
            .child(
                el().absolute(0., 0.)
                    .w_full()
                    .h_full()
                    .fill(p.scrim)
                    .on_press(close),
            )
            .child(panel),
    )
}

#[cfg(test)]
mod verdict_tests {
    use super::*;

    #[test]
    fn verdict_badges_use_the_verdict_colours_not_the_status_tones() {
        for (dark, outcome, caption, fill, ink) in [
            (false, "blocked", "Blocked", "#fff7edff", "#c2410cff"),
            (false, "allowed_once", "Allowed", "#ecfdf5ff", "#047857ff"),
        ] {
            let mut rt = rune::Runtime::new(
                serde_json::json!({ "outcome": outcome }),
                |entry, cx| {
                    let p = Palette::new(cx.system_dark());
                    rune::col()
                        .items_start()
                        .child(verdict(entry, p).key("badge"))
                },
                (300., 100.),
                rune::Env::new(dark, 1.),
            );
            rt.frame(0.);
            let all = rt.elements();
            let badge = all
                .iter()
                .find(|e| e.key.as_deref() == Some("badge"))
                .unwrap();
            assert_eq!(badge.fill.hex(), fill);
            let label = all
                .iter()
                .find(|e| e.text.as_deref() == Some(caption))
                .unwrap();
            assert_eq!(label.text_color.unwrap().hex(), ink);
        }
    }
}
