//! Render doctor output. Reported commands and plans remain inert text.
use super::*;
use std::{collections::BTreeSet, time::Duration};

#[derive(Default)]
pub(super) struct State {
    details: BTreeSet<String>,
    passed: review::Pager,
    timer: Option<(f64, f64)>,
}
impl State {
    fn due(&mut self, now: f64) -> bool {
        let (next, end) = self.timer.get_or_insert((now + 5., now + 60.));
        if now < *next || now > *end {
            return false;
        }
        *next = now + 5.;
        true
    }
}

pub(crate) fn poll(s: &mut Desktop, now: f64, tx: &mut rune::Tx) -> bool {
    if s.closed
        || s.in_setup
        || s.nav.current() != Section::Agents
        || s.filters.state.as_deref() != Some("diagnostics")
    {
        s.agents.diagnostics.timer = None;
        return false;
    }
    if !s.loading
        && !list(&document(s, "doctor")["findings"])
            .iter()
            .any(|f| kind(s, f) == Kind::Pending)
    {
        s.agents.diagnostics.timer = None;
        return false;
    }
    if s.loading && s.agents.diagnostics.timer.is_none() {
        return false;
    }
    let due = s.agents.diagnostics.due(now);
    if let Some((next, end)) = s.agents.diagnostics.timer
        && next > now
        && next <= end
    {
        tx.wake_after(Duration::from_secs_f64(next - now));
    }
    if !due || s.loading || s.error.is_some() {
        return false;
    }
    s.again(["doctor"]);
    true
}

#[derive(Debug, PartialEq, Eq, PartialOrd, Ord, Clone, Copy)]
enum Kind {
    Fix,
    Pending,
    Unknown,
    Note,
    Passed,
}
fn can_repair(f: &Value) -> bool {
    let fix = &f["fix"];
    fix["argv"].is_array() || (fix["needs_admin"] == true && !word(&fix["plan_path"]).is_empty())
}
fn kind(s: &Desktop, f: &Value) -> Kind {
    #[cfg(any(test, feature = "fixture-preview"))]
    let browser = s.reader.is_none() && s.preview.is_some();
    #[cfg(not(any(test, feature = "fixture-preview")))]
    let browser = {
        let _ = s;
        false
    };
    classify(f, browser)
}

fn classify(f: &Value, browser: bool) -> Kind {
    match (word(&f["state"]), word(&f["severity"])) {
        ("pending", _) => Kind::Pending,
        ("unknown", _) => Kind::Unknown,
        // Health.tsx groups only warn/error and info above the disclosure.
        // The browser recording also uses "warning". Keep unexpected severity
        // values visible on native reports, even when they have no action.
        (_, severity) if browser && !matches!(severity, "warn" | "error" | "info") => Kind::Passed,
        (_, "warn" | "error" | "warning")
            if can_repair(f) || !word(&f["fix"]["needs_user"]).is_empty() =>
        {
            Kind::Fix
        }
        (_, "ok") => Kind::Passed,
        _ => Kind::Note,
    }
}
fn summary(value: &str) -> (&str, &str) {
    match value.split_once(": ") {
        Some((name, rest)) if !name.is_empty() && name.encode_utf16().count() < 40 => (name, rest),
        _ => (value, ""),
    }
}
fn split_command(value: &str) -> (String, Option<&str>) {
    if let Some((before, tail)) = value.split_once("run `openbox ")
        && let Some((args, rest)) = tail.split_once('`')
        && !args.is_empty()
    {
        let before = before.trim_end();
        let text = format!("{}{rest}", before.strip_suffix(';').unwrap_or(before));
        let start = value.len() - tail.len() - "openbox ".len();
        return (
            text.trim().to_owned(),
            Some(&value[start..start + "openbox ".len() + args.len()]),
        );
    }
    (value.into(), None)
}
fn readable(value: &str) -> String {
    let mut result = String::new();
    let mut rest = value;
    while let Some(t) = rest.find('T') {
        let consumed = t + 1;
        if t >= 10
            && let Some(stamp) = rest.get(t - 10..)
            && stamp.as_bytes()[0].is_ascii_digit()
        {
            let end = stamp
                .bytes()
                .take_while(|b| b.is_ascii_digit() || b"-T:.+Z".contains(b))
                .count();
            let stamp = stamp[..end].trim_end_matches('.');
            if let Ok(at) = chrono::DateTime::parse_from_rfc3339(stamp) {
                result.push_str(&rest[..t - 10]);
                result.push_str(
                    &at.with_timezone(&chrono::Local)
                        .format("%b %-d, %-I:%M %p")
                        .to_string(),
                );
                rest = &rest[t - 10 + stamp.len()..];
                continue;
            }
        }
        result.push_str(&rest[..consumed]);
        rest = &rest[consumed..];
    }
    result.push_str(rest);
    result
}
fn disclosure(
    k: &Kit,
    p: Palette,
    caption: String,
    open: bool,
    press: impl Fn(&mut Desktop) + 'static,
) -> El {
    let chevron = crate::branding::lucide_icon("chevron-down");
    Button::new(caption.clone())
        .variant(ButtonVariant::Ghost)
        .control_size(ControlSize::Small)
        .label_with(move |_, _| {
            row()
                .items_center()
                .gap(6.)
                .child(
                    rune::icon(chevron, 16.)
                        .rotate(if open {
                            0.
                        } else {
                            -std::f32::consts::FRAC_PI_2
                        })
                        .color(p.secondary_text),
                )
                .child(label(caption, 14., 600., p.secondary_text))
        })
        .on_press(press)
        .build(k)
        .px(0.)
        .expanded(open)
        .press_on_return()
}
fn details(s: &Desktop, p: Palette, k: &Kit, id: &str, caption: &str, value: &str) -> El {
    let key = format!("doctor-{caption}-{id}");
    let open = s.agents.diagnostics.details.contains(&key);
    let target = key.clone();
    let mut box_ = col().w_full().gap(8.).child(
        row().child(
            disclosure(k, p, "Technical details".into(), open, move |s| {
                let opened = &mut s.agents.diagnostics.details;
                if !opened.remove(&target) {
                    opened.insert(target.clone());
                }
            })
            .key(key),
        ),
    );
    if open {
        box_ = box_.child(
            col()
                .w_full()
                .padding(13.)
                .radius(6.)
                .fill(p.sunken)
                .border(1., p.border)
                .gap(2.)
                .child(label(caption, 14., 400., p.muted))
                .child(
                    text(value.to_owned())
                        .font(if caption == "Command" {
                            k.ty.ui.mono()
                        } else {
                            k.ty.ui
                        })
                        .color(p.foreground)
                        .wrap_anywhere(),
                ),
        );
    }
    box_
}

fn finding(s: &Desktop, f: &Value, p: Palette, k: &Kit) -> El {
    let id = word(&f["id"]);
    let severity = word(&f["severity"]);
    let group = kind(s, f);
    let attention = group == Kind::Note && severity != "info";
    let (mark, bg, ink) = match group {
        Kind::Pending => ("…", p.tint_brand, p.tint_brand_text),
        Kind::Fix if severity == "warn" => ("!", p.warning_surface, p.warning.fg),
        Kind::Fix => ("!", p.error_surface, p.danger.fg),
        Kind::Passed => ("✓", p.success.bg, p.success.fg),
        _ => ("i", p.tint_brand, p.tint_brand_text),
    };
    let icon = el()
        .size(20., 20.)
        .radius(10.)
        .center()
        .fill(bg)
        .a11y_hidden()
        .child(label(mark, 12., 700., ink));
    let report = word(&f["summary"]);
    let migration = id.starts_with("hooks.") && id.ends_with("_needs_admin_install");
    let (title, rest) = if migration {
        let agent = list(&f["fix"]["argv"])
            .windows(2)
            .find(|pair| pair[0] == "--provider")
            .and_then(|pair| pair[1].as_str())
            .filter(|id| !id.is_empty())
            .map(provider)
            .unwrap_or("An agent");
        (
            format!("Catalyst is still set up in {agent}’s own settings"),
            "Locking the checks so agents can’t turn them off needs an administrator password once. Catalyst keeps checking until then.",
        )
    } else {
        let (title, rest) = summary(report);
        (readable(title), rest)
    };
    let mut words = col().grow(1.).shrink().min_w(0.).child(
        text(title)
            .font(k.ty.ui_medium)
            .color(p.foreground)
            .wrap_anywhere(),
    );
    let mut notes = col().w_full().mt(2.).gap(2.);
    let small = |message: String| {
        text(message)
            .font(k.ty.small.lh(18.))
            .color(p.muted)
            .wrap_anywhere()
    };
    let (detail, command) = split_command(word(&f["detail"]));
    for note in [rest, &detail] {
        if !note.is_empty() {
            notes = notes.child(small(readable(note)));
        }
    }
    if let Some(cmd) = command {
        notes = notes.child(details(s, p, k, id, "Command", cmd));
    }
    if migration {
        notes = notes.child(details(s, p, k, id, "Report", report));
    }
    let sign_in = word(&f["fix"]["sign_in"]);
    let instruction = word(&f["fix"]["needs_user"]);
    let mut body = row()
        .w_full()
        .px(24.)
        .py(16.)
        .gap(12.)
        .items_start()
        .child(icon);
    let mut control = None;
    if !sign_in.is_empty() {
        #[cfg(any(test, feature = "fixture-preview"))]
        if crate::setup::bundled::managed(s)
            && list(&s.status["tools"])
                .iter()
                .any(|tool| tool["provider"] == sign_in && tool["sign_in"] == "signed_out")
        {
            use crate::setup::{
                bundled::Phase,
                bundled_row::{error, waiting},
            };
            let target = sign_in.to_owned();
            let phase = account::phase(s, sign_in);
            if phase == Phase::SigningIn {
                notes = notes.child(waiting(s, sign_in, p, k));
                control = Some(pill(p, "Signing in"));
            } else {
                control = Some(
                    action(k, "Sign in…", move |s| account::sign_in(s, &target))
                        .label(format!("Sign in to {}", provider(sign_in)))
                        .key(format!("doctor-sign-in-{sign_in}")),
                );
                let message = match phase {
                    Phase::SignInCancelled => Some("The sign-in was canceled.".to_string()),
                    Phase::SignInFailed(msg) => Some(msg),
                    _ => None,
                };
                if let Some(message) = message {
                    notes = notes.child(error(
                        format!("Couldn’t sign in to {}", provider(sign_in)),
                        &message,
                        p,
                        k,
                    ));
                }
            }
        }
    } else if can_repair(f) {
        control = Some(if s.owner.connected() {
            let finding = f.clone();
            let busy = s.owner.running("repair") || crate::owner::protect::protecting(s);
            crate::theme::secondary_button(k, "Fix it", |b| {
                b.disabled(busy)
                    .on_press(move |s: &mut Desktop| crate::owner::connection::repair(s, &finding))
            })
            .label(format!("Fix it: {report}"))
        } else {
            crate::theme::secondary_button(k, "Fix it", |b| b.disabled(true))
                .label(format!("Fix it: {report}"))
                .help(s.why_off("Repairs are unavailable in this read-only build."))
        });
    }
    if (control.is_none() || sign_in.is_empty()) && !instruction.is_empty() {
        notes = notes.child(small(instruction.into()).color(p.secondary_text));
    }
    if attention {
        notes = notes.child(small("Worth a look".into()));
    }
    words = words.child(notes);
    body = body.child(words);
    if let Some(button) = control {
        body = body.child(button);
    }
    col().w_full().child(line(p)).child(body)
}

pub(super) fn view(s: &Desktop, p: Palette, k: &Kit, page: El) -> El {
    let mut rows = list(&document(s, "doctor")["findings"])
        .iter()
        .collect::<Vec<_>>();
    rows.sort_by_key(|f| kind(s, f));
    let (shown, passed) = rows.split_at(rows.partition_point(|f| kind(s, f) != Kind::Passed));
    let fixes = shown.iter().take_while(|f| kind(s, f) == Kind::Fix).count();
    let title = match shown.first().map(|f| kind(s, f)) {
        Some(Kind::Fix) => format!("{fixes} to fix"),
        Some(Kind::Pending) => "Setup in progress".into(),
        Some(Kind::Unknown) => "Couldn’t finish checking".into(),
        _ if shown
            .iter()
            .any(|f| kind(s, f) == Kind::Note && f["severity"] != "info") =>
        {
            "Worth a look".into()
        }
        _ => "All checks passed".into(),
    };
    let mut report = card(
        p,
        &title,
        Some(action(k, "Check again", Desktop::refresh).key("diagnostics-refresh")),
    );
    for f in shown {
        report = report.child(finding(s, f, p, k));
    }
    if !passed.is_empty() {
        let caption = format!(
            "Show {}{} {}",
            passed.len(),
            if shown.is_empty() { "" } else { " passed" },
            if passed.len() == 1 { "check" } else { "checks" }
        );
        report = report.child(line(p)).child(
            row().w_full().px(24.).py(16.).child(
                disclosure(k, p, caption, s.agents.passed, |s| {
                    s.agents.passed = !s.agents.passed;
                    if !s.agents.passed {
                        s.agents.diagnostics.passed = Default::default();
                    }
                })
                .key("diagnostics-passed"),
            ),
        );
        if s.agents.passed {
            let pager = &s.agents.diagnostics.passed;
            for f in pager.shown(passed) {
                report = report.child(finding(s, f, p, k));
            }
            report = pager
                .append(report, passed.len(), "doctor", k, p, |s| {
                    &mut s.agents.diagnostics.passed
                })
                .child(el().h(16.).a11y_hidden());
        }
    }
    page.child(report)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn setup_and_unknown_are_never_passed_or_repairable() {
        let mut f = json!({"state":"pending","severity":"error","fix":{"argv":["openbox","init"]}});
        assert_eq!(classify(&f, false), Kind::Pending);
        f["state"] = json!("unknown");
        assert_eq!(classify(&f, false), Kind::Unknown);
        f["state"] = json!("checked");
        assert_eq!(classify(&f, false), Kind::Fix);
        f["fix"] = json!({});
        assert_eq!(classify(&f, false), Kind::Note);
        f["severity"] = json!("ok");
        assert_eq!(classify(&f, false), Kind::Passed);
    }

    #[test]
    fn nonstandard_browser_severity_does_not_hide_native_warnings() {
        let warning = json!({"severity":"warning","fix":{"type":"admin","plan":"relay"}});
        assert_eq!(classify(&warning, true), Kind::Passed);
        assert_eq!(classify(&warning, false), Kind::Note);
        assert_eq!(classify(&json!({"severity":"warn"}), true), Kind::Note);
    }

    #[test]
    fn command_text_is_disclosed_separately() {
        assert_eq!(
            split_command("Restart; run `openbox doctor`"),
            ("Restart".to_owned(), Some("openbox doctor"))
        );
        assert_eq!(
            split_command("run `other tool`"),
            ("run `other tool`".to_owned(), None)
        );
        assert_eq!(summary("Model: signed out"), ("Model", "signed out"));
        assert_eq!(
            summary("A long sentence without a meaningful short prefix: detail").1,
            ""
        );
    }

    #[test]
    fn polling_is_bounded_even_while_busy() {
        let mut state = State::default();
        assert!(!state.due(10.));
        assert!(!state.due(14.));
        assert!(state.due(15.));
        assert!(!state.due(15.));
        assert!(state.due(70.));
        assert!(!state.due(75.));
        assert!(!state.due(80.));
    }
}
