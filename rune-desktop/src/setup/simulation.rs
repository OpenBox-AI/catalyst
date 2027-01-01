//! The preview owns an isolated, recorded setup transaction. No native receipt is produced.
use super::*;
use crate::fixtures::Recording;
use progress::{Now, line, secondary};
use rune::Tx;
use std::sync::Arc;

pub(super) struct Run {
    after: Arc<Recording>,
    labels: Vec<String>,
    index: usize,
    due: Option<f64>,
}

fn selection(s: &Desktop) -> Option<(&Value, &Value)> {
    if !s.is_preview_setup() || s.loading || s.closed || s.error.is_some() || s.setup.changes {
        return None;
    }
    let (wizard, outcome) = s.preview.as_ref()?.wizard()?;
    let d = discovery(s)?;
    if !d.ready() || d.cloud {
        return None;
    }
    if bundled::active(s) {
        if !bundled::confirmed(s) {
            return None;
        }
        let providers = serde_json::json!(d.selected);
        let current = s.docs.get("setup")?;
        let alternatives = wizard["alternatives"].as_array().into_iter().flatten();
        let mut matches = wizard["runs"]
            .as_array()?
            .iter()
            .chain(alternatives)
            .filter(|run| {
                run["discovery"] == *current
                    && run["request"]["providers"] == providers
                    && run["request"]["mode"] == "standalone"
                    && run["request"]["analytics"] == true
            });
        let run = matches.next()?;
        return matches.next().is_none().then_some((run, &run["result"]));
    }
    if s.docs.get("setup")? != &wizard["discovery"] {
        return None;
    }
    let providers = serde_json::json!(d.selected);
    let mut matches = std::iter::once(wizard)
        .chain(wizard["variants"].as_array()?)
        .filter(|run| {
            let req = &run["request"];
            req["providers"] == providers && req["mode"] == "standalone" && req["analytics"] == true
        });
    let run = matches.next()?;
    if matches.next().is_some() {
        return None;
    }
    Some((
        run,
        if outcome == "result" {
            &run["result"]
        } else {
            &wizard[outcome]
        },
    ))
}

pub(super) fn can_activate(s: &Desktop) -> bool {
    matches!(
        s.setup.step,
        Step::Approval | Step::Failed | Step::Signature
    ) && selection(s).is_some()
}
fn plan(run: &Value) -> Option<Run> {
    let steps = run["progress"].as_array()?;
    if steps.is_empty()
        || run["result"]["phase"] != "complete"
        || run["result"]["mode"] != "standalone"
    {
        return None;
    }
    let mut labels = Vec::new();
    for (i, step) in steps.iter().enumerate() {
        if step["done"] != i || step["total"] != steps.len() {
            return None;
        }
        let label = step["label"].as_str()?.trim();
        if label.is_empty() {
            return None;
        }
        labels.push(if i == 0 {
            format!("Checking your {DEVICE}")
        } else {
            label.to_owned()
        });
    }
    let after = Recording::activated(&run["after"])?;
    let tools = after.lookup(&["status", "--summary"])?["tools"].as_array()?;
    let providers = run["request"]["providers"].as_array()?;
    if providers.iter().any(|id| {
        !tools
            .iter()
            .any(|t| t["provider"] == *id && t["governed"] == true)
    }) || tools
        .iter()
        .any(|t| t["governed"] == true && !providers.contains(&t["provider"]))
    {
        return None;
    }
    Some(Run {
        after,
        labels,
        index: 0,
        due: None,
    })
}
pub(super) fn activate(s: &mut Desktop) {
    if !can_activate(s) {
        return;
    }
    let Some((run, result)) = selection(s) else {
        return;
    };
    let (step, run) = match result["phase"].as_str() {
        Some("complete") => {
            let Some(run) = plan(run) else { return };
            (Step::Running, Some(run))
        }
        Some("rolled_back") => match result["admin_failure"]["kind"].as_str() {
            Some("cancelled") => (Step::Rejected, None),
            Some("engine_signature") => (Step::Signature, None),
            None if result["error"].is_string() => (Step::Failed, None),
            _ => return,
        },
        _ => return,
    };
    s.setup.admin_copied = false;
    s.setup.admin_details = false;
    s.setup.step = step;
    s.setup.run = run;
}

pub(crate) fn poll(s: &mut Desktop, now: f64, tx: &mut Tx) -> bool {
    if s.setup.step == Step::Agents {
        return bundled::poll(s, now, tx);
    }
    if !s.is_preview_setup() || s.setup.step != Step::Running {
        return false;
    }
    let Some(run) = s.setup.run.as_mut() else {
        return false;
    };
    let due = *run.due.get_or_insert(now + 0.150);
    if now < due {
        tx.wake_after(std::time::Duration::from_secs_f64(due - now));
        return false;
    }
    if run.index + 1 == run.labels.len() {
        s.setup.step = Step::Activated;
    } else {
        run.index += 1;
        run.due = Some(now + 0.150);
        tx.wake_after(std::time::Duration::from_millis(150));
    }
    true
}
fn back(s: &mut Desktop) {
    if !s.is_preview_setup()
        || !matches!(s.setup.step, Step::Running | Step::Failed | Step::Signature)
    {
        return;
    }
    s.setup.run = None;
    s.setup.admin_details = false;
    s.setup.admin_copied = false;
    s.setup.step = Step::Agents;
}

pub(super) fn finish(s: &mut Desktop, tx: &mut Tx, chat: bool) {
    if s.setup.step != Step::Activated || !s.is_preview_setup() || s.closed {
        return;
    }
    let Some(provider) = s.setup.picked.as_ref().and_then(|v| v.first()).cloned() else {
        return;
    };
    let Some(run) = s.setup.run.take() else {
        return;
    };
    let profile = bundled::retain(s);
    let agents = profile.is_some();
    s.preview = Some(run.after);
    s.status = s.recorded(&["status", "--summary"]).unwrap().clone();
    s.badge = s
        .recorded(&["attention"])
        .and_then(|doc| doc["total_items"].as_u64());
    s.feedback.enabled = true;
    s.exit_setup();
    bundled::restore(s, profile);
    if chat {
        crate::workspace::first_chat(s, tx, &provider)
    } else if agents {
        // The bundled flow sends the default destination to Protection (Agents).
        s.go(crate::Section::Agents)
    }
}

fn current(s: &Desktop) -> (&str, bool) {
    let Some(run) = &s.setup.run else {
        return ("Getting ready", false);
    };
    match run.labels[run.index].as_str() {
        "Installing protection" => ("Turning on checks", true),
        "Checking your agents are protected" => ("Making sure your agents are checked", true),
        "Saving setup" => ("Saving setup", true),
        other => (other, false),
    }
}
pub(super) fn headline(s: &Desktop, d: &Discovery) -> (&'static str, String) {
    if current(s).1 {
        (
            "Turning on Catalyst",
            format!("Catalyst is connecting {}.", approval::names(&d.selected)),
        )
    } else {
        (
            "Preparing local checks",
            format!(
                "Catalyst downloads a small AI model that checks actions on your {DEVICE}. It runs locally."
            ),
        )
    }
}
pub(super) fn view(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    d: &Discovery,
    mut content: El,
    footer: El,
) -> (El, El) {
    if s.setup.step == Step::Running {
        let run = s.setup.run.as_ref().unwrap();
        let (title, connecting) = current(s);
        let now = Now {
            title: title.into(),
            connecting,
            done: Some(run.index as f32 / run.labels.len() as f32),
            password: title == "Turning on checks",
            ..Now::default()
        };
        let cancel = secondary(k, "Cancel setup", |b| b.on_press(back)).key("setup-cancel");
        return (
            now.view(content, None, p, k),
            footer.child(el().grow(1.)).child(cancel),
        );
    }
    if s.setup.step != Step::Activated {
        let result = selection(s).map(|(_, v)| v).unwrap_or(&Value::Null);
        content=content.child(line("Setup didn’t finish. Changes from this attempt were restored. Review your choices and try again.",12.,400.,p.muted))
        .child(line(result["message"].as_str().unwrap_or_default(),12.,400.,p.muted));
        content = content.child(if s.setup.step == Step::Signature {
            approval::signature_failure(s, p, k)
        } else {
            super::bundled_row::error(
                "Setup couldn’t finish",
                result["error"].as_str().unwrap_or_default(),
                p,
                k,
            )
        });
        return (
            content,
            footer
                .child(
                    Button::new("Back to agents")
                        .variant(ButtonVariant::Ghost)
                        .on_press(back)
                        .build(k)
                        .key("setup-back-agents"),
                )
                .child(el().grow(1.))
                .child(
                    approval::primary(k, p, "Try again", !can_activate(s), activate)
                        .key("setup-retry"),
                ),
        );
    }
    super::progress::activated(s, p, k, d, content, footer)
}
