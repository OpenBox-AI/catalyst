//! Provider controls for an activated, in-memory onboarding recording.
use super::*;
use crate::setup::bundled::{self as runtime, Phase};
use rune::Tx;
use rune_kit::{Select, SelectAppearance};
use std::time::Duration;

#[derive(Default)]
pub(super) struct State {
    dialog: Option<ModelDialog>,
    install: Option<(String, Option<f64>)>,
}
#[derive(Default)]
struct ModelDialog {
    id: String,
    selected: Option<String>,
    open: bool,
    checking: Option<Option<f64>>,
    verified: Option<bool>,
}
fn tool<'a>(s: &'a Desktop, id: &str) -> Option<&'a Value> {
    if !runtime::managed(s) || s.nav.current() != Section::Agents || s.filters.state.is_some() {
        return None;
    }
    list(&s.status["tools"])
        .iter()
        .find(|tool| tool["provider"] == id)
}
pub(super) fn phase(s: &Desktop, id: &str) -> Phase {
    runtime::phase(s, id)
}
pub(super) fn size(s: &Desktop, id: &str) -> Option<u64> {
    runtime::record(s, id)?["runtime"]["size"].as_u64()
}
pub(super) fn download(s: &mut Desktop, id: &str) {
    if tool(s, id).is_some_and(|t| t["installed"] == false) {
        runtime::download_agent(s, id)
    }
}
pub(super) fn cancel(s: &mut Desktop, id: &str) {
    runtime::cancel(s, id)
}
pub(super) fn sign_in(s: &mut Desktop, id: &str) {
    if (s.nav.current() == Section::Agents
        && s.filters.state.as_deref() == Some("diagnostics")
        && runtime::managed(s))
        || tool(s, id).is_some_and(|t| t["sign_in"] == "signed_out")
    {
        runtime::sign_in(s, id)
    }
}
pub(super) fn workspace(s: &mut Desktop, id: &str) {
    if tool(s, id).is_some_and(|t| t["governed"] == true) {
        crate::workspace::start_with(s, id, "")
    }
}
pub(super) fn check_model(s: &mut Desktop, id: &str) {
    if tool(s, id).is_some_and(|t| t["sign_in"] == "signed_in") {
        s.agents.account.dialog = Some(ModelDialog {
            id: id.into(),
            ..Default::default()
        });
    }
}
pub(super) fn set_up(s: &mut Desktop, id: &str) {
    if s.agents.account.install.is_some()
        || !tool(s, id).is_some_and(|t| t["sign_in"] == "signed_in" && t["governed"] == false)
    {
        return;
    }
    let Some(record) = runtime::record(s, id) else {
        return;
    };
    let init = &record["init"];
    let result = &init["result"];
    let Some(events) = init["events"].as_array() else {
        return;
    };
    if init["args"] != serde_json::json!(["init", "--provider", id, "--standalone"])
        || result["kind"] != "result"
        || result["ok"] != true
        || result["body"]["ok"] != true
        || events.len() != 4
        || events[3] != result["body"]
        || events[..3]
            .iter()
            .zip(["hooks", "identity", "telemetry lane"])
            .any(|(v, label)| v["event"] != "step" || v["name"] != label || v["status"] != "done")
    {
        return;
    }
    s.agents.account.install = Some((id.to_owned(), None));
}
pub(crate) fn poll(s: &mut Desktop, now: f64, tx: &mut Tx) -> bool {
    if !runtime::managed(s) {
        return false;
    }
    let mut changed = runtime::poll(s, now, tx);
    if let Some((id, due)) = s.agents.account.install.take() {
        let end = due.unwrap_or(now + 1.5);
        if end <= now {
            runtime::protect(s, &id);
            changed = true
        } else {
            s.agents.account.install = Some((id, Some(end)));
            tx.wake_after(Duration::from_secs_f64(end - now))
        }
    }
    let Some(mut dialog) = s.agents.account.dialog.take() else {
        return changed;
    };
    if let Some(due) = dialog.checking {
        let end = due.unwrap_or(now + 0.12);
        if now >= end {
            dialog.verified = Some(
                dialog
                    .selected
                    .as_ref()
                    .is_some_and(|model| runtime::verified(s, &dialog.id, model)),
            );
            dialog.checking = None;
            changed = true;
        } else {
            dialog.checking = Some(Some(end));
            tx.wake_after(Duration::from_secs_f64(end - now));
        }
    }
    s.agents.account.dialog = Some(dialog);
    changed
}

fn close(s: &mut Desktop) {
    s.agents.account.dialog = None
}
fn verify(s: &mut Desktop) {
    if let Some(d) = s.agents.account.dialog.as_mut()
        && d.selected.is_some()
    {
        d.checking = if d.checking.is_some() {
            None
        } else {
            Some(None)
        };
        d.verified = None;
    }
}
pub(crate) fn overlay(s: &Desktop, content: El, p: Palette, k: &Kit) -> El {
    if !runtime::managed(s) {
        return content;
    }
    let mut layers = Vec::new();
    if let Some(id) = s
        .setup
        .why
        .as_deref()
        .and_then(|v| v.strip_prefix("browser-"))
        && phase(s, id) == Phase::SigningIn
    {
        crate::setup::bundled_row::browser(s, id, p, k, &mut layers);
    }
    let Some(d) = &s.agents.account.dialog else {
        return content.children(layers);
    };
    let mut models = vec![(String::new(), "Choose a model".to_owned())];
    if let Some(option) = runtime::options(s, &d.id).filter(|v| v["available"] == true) {
        for item in list(&option["models"]) {
            if let Some(model) = item["model"].as_str() {
                models.push((
                    model.to_owned(),
                    format!("{} · {}", crate::setup::model_name(model), provider(&d.id)),
                ))
            }
        }
    }
    let labels: Vec<_> = models.iter().map(|(_, label)| label.clone()).collect();
    let current = models
        .iter()
        .position(|(id, _)| Some(id) == d.selected.as_ref())
        .unwrap_or(0);
    let busy = d.checking.is_some();
    let mut options = Vec::new();
    let picker = Select::new("account-model", &labels)
        .appearance(SelectAppearance::Field)
        .label("Model on your plan")
        .width(crate::theme::fit_select(&labels[current], k))
        .menu_width(if d.id == "claude-code" { 276. } else { 198. })
        .open(d.open)
        .disabled(busy || models.len() == 1)
        .current(Some(&labels[current]))
        .on_toggle(|s: &mut Desktop| {
            if let Some(d) = &mut s.agents.account.dialog {
                d.open = !d.open
            }
        })
        .on_close(|s: &mut Desktop| {
            if let Some(d) = &mut s.agents.account.dialog {
                d.open = false
            }
        })
        .on_choose(move |s: &mut Desktop, label, _| {
            if let Some((model, _)) = models.iter().skip(1).find(|(_, v)| v == label)
                && let Some(d) = &mut s.agents.account.dialog
                && d.checking.is_none()
            {
                d.selected = Some(model.clone());
                d.open = false;
                d.verified = None;
            }
        })
        .build(&crate::theme::form_fields(k, p), &mut options)
        .h(32.)
        .px(5.)
        .fill(crate::theme::control_on_card(k))
        .border(1., p.input);
    let mut body = col().w_full().px(25.).gap(16.).child(
        row()
            .w_full()
            .px(24.)
            .py(16.)
            .child(label("Model", 14., 500., p.foreground).grow(1.))
            .child(picker)
            .child(
                el().pin(Some(0.), None, Some(0.), Some(0.))
                    .h(1.)
                    .fill(p.border),
            ),
    );
    if d.selected.is_some() {
        let mut controls = row().items_center().gap(8.);
        if d.verified == Some(true) {
            controls = controls.child(
                row()
                    .key("account-checked")
                    .h(24.)
                    .px(8.)
                    .gap(4.)
                    .items_center()
                    .radius(12.)
                    .fill(p.success.bg)
                    .border(1., p.success.border)
                    .child(el().size(6., 6.).radius(3.).fill(p.success.fg))
                    .child(label("Model checked", 12., 500., p.success.fg)),
            );
        }
        let caption = if busy {
            "Cancel check"
        } else if d.verified == Some(true) {
            "Check again"
        } else {
            "Check model"
        };
        controls = controls.child(if busy {
            crate::theme::secondary_button(k, caption, |b| {
                b.on_press(verify)
                    .label_with(|font, ink| crate::shell::busy_label("Cancel check", font, ink))
            })
            .px(10.)
            .press_on_return()
            .key("account-cancel-check")
        } else {
            action(k, caption, verify).key("account-verify")
        });
        body=body.child(row().items_start().w_full().gap(14.).px(24.).py(16.).child(el().pin(Some(0.),None,Some(0.),Some(0.)).h(1.).fill(p.border))
            .child(col().grow(1.).shrink().min_w(0.).gap(2.)
            .child(label("Model check",14.,500.,p.foreground).font(k.ty.ui_medium))
            .child(text("Catalyst sends a short test prompt to make sure the model answers.").font(k.ty.small.lh(18.)).color(p.muted).wrap()))
            .child(controls));
        if d.verified == Some(false) {
            body = body.child(
                label(
                    "Check you’re signed in with your plan, then try again.",
                    14.,
                    400.,
                    p.danger.fg,
                )
                .role("alert")
                .wrap(),
            )
        }
    }
    layers.push(crate::shell::modal(
        "account-model-dialog",
        format!("Check {}’s model", provider(&d.id)),
        480.,
        close,
        body,
        row().w_full().px(25.).pt(20.).pb(25.).justify_end().child(
            crate::theme::dialog_button(k, "Close", |b| b.on_press(close))
                .key("account-model-close")
                .press_on_return(),
        ),
        p,
    ));
    content.children(layers).children(options)
}
