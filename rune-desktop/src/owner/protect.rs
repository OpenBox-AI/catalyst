//! Pausing and resuming the checks, the background service they run in, and
//! giving one more agent its checks.
use crate::{Desktop, owner::label, setup::bundled_row::error, theme::Palette};
use rune::{El, col, row};
use rune_kit::{Button, ButtonVariant, ControlSize, Kit};
use serde_json::{Value, json};

const CHANGE: &str = "lifecycle";
const PROTECT: &str = "protect";

fn phase(s: &Desktop) -> &str {
    s.owner.lifecycle["phase"].as_str().unwrap_or("checking")
}
pub(crate) fn paused(s: &Desktop) -> bool {
    s.owner.connected() && phase(s) == "paused"
}
fn changing(s: &Desktop) -> bool {
    s.owner.busy(CHANGE) || s.owner.lifecycle["busy"] == true
}

/// Asks once how the checks stand. The host reports every change after that.
pub(crate) fn look(s: &mut Desktop) {
    if s.owner.lifecycle.is_null() && s.owner.error("lifecycle-status").is_none() {
        s.own(
            "lifecycle-status",
            "protection_lifecycle_status",
            json!({}),
            |s, reply| {
                if let Ok(status) = reply
                    && s.owner.lifecycle.is_null()
                {
                    s.owner.lifecycle = status.clone()
                }
            },
        );
    }
    if s.owner.notifications.is_none() && s.owner.error("notify-read").is_none() {
        read_notifications(s)
    }
}
pub(crate) fn read_notifications(s: &mut Desktop) {
    s.own(
        "notify-read",
        "notifications_enabled",
        json!({}),
        |s, reply| {
            if let Ok(on) = reply {
                s.owner.notifications = on.as_bool()
            }
        },
    );
}

pub(crate) fn change(s: &mut Desktop, action: &'static str) {
    let args = json!({"action":action});
    s.own(CHANGE, "change_protection_lifecycle", args, |s, reply| {
        if let Ok(status) = reply {
            s.owner.lifecycle = status.clone();
            crate::tray::refresh(s);
        }
    });
}

fn small(k: &Kit, title: &str, off: bool, press: impl Fn(&mut Desktop) + 'static) -> El {
    crate::theme::secondary_button(k, title, |b| b.disabled(off).on_press(press))
}

/// The row in Settings: its title, its sentence, what more there is to say
/// and its buttons.
pub(crate) fn row_of(s: &Desktop, p: Palette, k: &Kit) -> (String, String, Option<El>, El) {
    let status = &s.owner.lifecycle;
    let phase = phase(s);
    if phase == "uninstalling" {
        return (
            "Removal is incomplete".into(),
            "Finish removing Catalyst before changing protection.".into(),
            None,
            row(),
        );
    }
    let paused = phase == "paused";
    let resuming = matches!(phase, "resuming" | "recovery_required");
    let pausing = matches!(phase, "pausing" | "preparing");
    let eligible = status["eligible"] == true;
    let (title, about, name) = if paused {
        (
            "Catalyst is paused",
            "Your agents run without checks. Your settings, rules and history are kept.",
            "Resume",
        )
    } else {
        (
            "Pause Catalyst",
            "Pause checks so your agents run without them. Your settings, rules and history are kept.",
            if resuming {
                "Try resuming again"
            } else if pausing {
                "Try pausing again"
            } else {
                "Pause"
            },
        )
    };
    let busy = changing(s);
    let off = busy || !(paused || pausing || resuming || phase == "active" && eligible);
    let action = if paused || resuming {
        "resume"
    } else {
        "pause"
    };
    let mut buttons = row()
        .gap(8.)
        .child(small(k, name, off, move |s| change(s, action)).key("protection-change"));
    if pausing {
        buttons = buttons
            .child(small(k, "Resume", busy, |s| change(s, "resume")).key("protection-resume"));
    }
    let word = |name: &str| status[name].as_str().filter(|words| !words.is_empty());
    let note = |words: &str| label(words.to_owned(), 12., 400., p.muted).wrap();
    let mut notes = Vec::new();
    if let Some(reason) = word("reason").filter(|_| !eligible) {
        notes.push(note(reason));
    }
    let working = status["busy"] == true;
    if status["pending_admin"] == true && !working {
        notes.push(note(if cfg!(windows) {
            "Continue to approve the change in the Windows administrator prompt."
        } else {
            "Continue, then enter your password when macOS asks."
        }));
    }
    let failed = s.owner.error(CHANGE).or(s.owner.error("lifecycle-status"));
    if working {
        notes.push(note(word("message").unwrap_or_default()).role("status"));
    } else if let Some(why) = failed.or(word("message")) {
        notes.push(error("", why, p, k));
    }
    let more = (!notes.is_empty()).then(|| col().gap(4.).mt(4.).children(notes));
    (title.into(), about.into(), more, buttons)
}

/// What every page says at its top while something about the checks needs
/// attention.
pub(crate) fn notices(s: &Desktop, p: Palette, k: &Kit) -> Vec<El> {
    let mut all = Vec::new();
    if !s.owner.connected() {
        return all;
    }
    // Overview says it in its own words.
    let overview = s.nav.current() == crate::Section::Overview;
    if paused(s) && !overview {
        let resume = Button::new("Resume")
            .control_size(ControlSize::Small)
            .variant(ButtonVariant::Contrast)
            .disabled(changing(s))
            .on_press(|s: &mut Desktop| change(s, "resume"))
            .build(k)
            .key("paused-resume");
        let mut words =
            "Agents aren’t being checked. Actions run without Catalyst until you resume."
                .to_owned();
        if let Some(why) = s.owner.error(CHANGE) {
            words = format!("{words}\n{why}");
        }
        all.push(crate::pages::callout(
            p,
            false,
            "Catalyst is paused",
            &words,
            resume,
        ));
    }
    all.extend(super::helper::notice(s, p, k));
    let status = &s.owner.engine;
    let known = !status.is_null() && status["state"] != "unmanaged";
    let asks = s.owner.engine_asked || can_update(status) || !issues(status).is_empty();
    // An update in the background needs nothing. The host says how it ended.
    let updating = status["state"] == "updating";
    if known && asks && !updating && !s.owner.engine_dismissed {
        all.push(engine_notice(s, p, k))
    }
    all
}

// --- the background service ----------------------------------------------

fn can_update(status: &Value) -> bool {
    matches!(status["state"].as_str(), Some("available" | "recovery"))
}
fn issues(status: &Value) -> Vec<String> {
    let parts = status["components"].as_array().into_iter().flatten();
    parts
        .filter_map(|part| {
            let state = match part["state"].as_str()? {
                "current" => return None,
                "stale" => "Update needed",
                "missing" => "Missing",
                _ => "Couldn’t check",
            };
            Some(format!("{} · {state}", part["name"].as_str()?))
        })
        .collect()
}
fn current(status: &Value) -> bool {
    status["state"] == "current" && issues(status).is_empty()
}

fn reconcile(s: &mut Desktop, update: bool, recover: bool) {
    s.owner.engine_asked = true;
    s.owner.engine_dismissed = false;
    let args = json!({"update":update,"recover":recover});
    s.own(
        "engine-change",
        "reconcile_managed_engine",
        args,
        |s, reply| match reply {
            Ok(status) => s.owner.engine = status.clone(),
            Err(why) => {
                if s.owner.engine.is_null() {
                    s.owner.engine = json!({"state":"blocked"})
                }
                s.owner.engine["message"] = why.clone().into()
            }
        },
    );
}

fn engine_action(s: &Desktop, k: &Kit) -> Option<El> {
    let status = &s.owner.engine;
    let busy = s.owner.busy("engine-change");
    let strong = |title: &'static str, press: fn(&mut Desktop)| {
        Button::new(title)
            .control_size(ControlSize::Small)
            .variant(ButtonVariant::Contrast)
            .disabled(busy)
            .on_press(press)
            .build(k)
            .key("engine-action")
    };
    if status["state"] == "recovery" && status["recovery_impact"].is_string() {
        return Some(strong("Repair checks", |s| s.owner.repairing = true));
    }
    if can_update(status) {
        return Some(strong("Update checks", |s| reconcile(s, true, false)));
    }
    (status["state"] == "blocked")
        .then(|| small(k, "Check again", busy, |s| reconcile(s, false, false)).key("engine-action"))
}

fn engine_notice(s: &Desktop, p: Palette, k: &Kit) -> El {
    let status = &s.owner.engine;
    let current = current(status);
    let title = if current {
        "Catalyst is up to date"
    } else if status["state"] == "available" {
        "Catalyst update available"
    } else {
        "Catalyst needs attention"
    };
    let busy = s.owner.busy("engine-change");
    let mut words = if !busy {
        status["message"].as_str().unwrap_or_default().to_owned()
    } else if can_update(status) {
        "Waiting for administrator approval and checking Catalyst…".into()
    } else {
        "Checking Catalyst…".into()
    };
    for issue in issues(status) {
        words.push('\n');
        words.push_str(&issue);
    }
    let later = if current { "Dismiss" } else { "Later" };
    let buttons = row()
        .gap(8.)
        .items_center()
        .child(crate::shell::quiet_button(k, later, |b| {
            b.disabled(busy)
                .on_press(|s: &mut Desktop| s.owner.engine_dismissed = true)
        }))
        .children(engine_action(s, k));
    crate::pages::callout(p, false, title, &words, buttons)
}

/// The same on the Protection page, where it stays: its title, its words and
/// its button.
pub(crate) fn engine_card(s: &Desktop, k: &Kit) -> Option<(&'static str, String, Option<El>)> {
    let status = &s.owner.engine;
    if !s.owner.connected() || status.is_null() || status["state"] == "unmanaged" {
        return None;
    }
    let title = if current(status) {
        "Up to date"
    } else if status["state"] == "updating" {
        "Updating"
    } else if status["state"] == "available" {
        "Update available"
    } else {
        "Needs attention"
    };
    let mut words = status["message"].as_str().unwrap_or_default().to_owned();
    let updating = status["state"] == "updating";
    for issue in issues(status).into_iter().filter(|_| !updating) {
        words.push('\n');
        words.push_str(&issue);
    }
    Some((title, words, engine_action(s, k)))
}

/// Repairing may cost something, so it is said before the system asks.
pub(super) fn repair_dialog(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    if !s.owner.repairing {
        return None;
    }
    let impact = s.owner.engine["recovery_impact"].as_str()?;
    let close = |s: &mut Desktop| s.owner.repairing = false;
    let buttons = row()
        .w_full()
        .px(25.)
        .pt(20.)
        .pb(25.)
        .gap(8.)
        .justify_end()
        .child(crate::theme::dialog_button(k, "Cancel", |b| b.on_press(close)).key("engine-cancel"))
        .child(
            Button::new("Continue to administrator approval")
                .variant(ButtonVariant::Contrast)
                .on_press(|s: &mut Desktop| {
                    s.owner.repairing = false;
                    reconcile(s, false, true)
                })
                .build(k)
                .key("engine-repair"),
        );
    Some(crate::shell::modal(
        "engine-repair",
        "Repair Catalyst?",
        512.,
        close,
        col()
            .w_full()
            .px(25.)
            .child(label(impact.to_owned(), 14., 400., p.muted).wrap()),
        buttons,
        p,
    ))
}

// --- one more agent ---------------------------------------------------------

pub(crate) fn protecting(s: &Desktop) -> bool {
    s.owner.running(PROTECT) || super::admin::open(s)
}
pub(crate) fn protect_error(s: &Desktop) -> Option<&str> {
    s.owner.run(PROTECT)?.error.as_deref()
}

/// A saved setting only applies once the agent was set up again.
pub(crate) fn set_up_again(s: &mut Desktop, provider: &str) {
    let mut args = vec!["init", "--provider", provider];
    if s.status["mode"] == "standalone" {
        args.push("--standalone")
    }
    start(s, &args, |s, done| {
        if done {
            s.settings.applied();
            s.reload()
        }
    })
}

/// Gives an agent its checks, or moves them to where only an administrator
/// can change them.
pub(crate) fn protect(s: &mut Desktop, provider: &str) {
    if !s.can_change() || protecting(s) {
        return;
    }
    crate::usage::protecting(s, provider);
    let status = s.status.clone();
    let code = format!("provider.{provider}.hooks_needs_admin_install");
    let mut reasons = status["health_reasons"].as_array().into_iter().flatten();
    let reason = reasons.find(|r| r["code"] == code.as_str());
    let action = reason.map(|r| &r["action"]).filter(|a| a["type"] == "cli");
    let named = action.and_then(|a| a["argv"].as_array()).cloned();
    let named_none = named.is_none();
    let mut args: Vec<String> = match named {
        // The command the status names for this move.
        Some(words) => words
            .iter()
            .filter_map(|w| w.as_str())
            .filter(|w| *w != "openbox" && *w != "--json")
            .map(str::to_owned)
            .collect(),
        None => vec!["init".into(), "--provider".into(), provider.into()],
    };
    if named_none && status["mode"] == "standalone" {
        args.push("--standalone".into())
    }
    let args: Vec<&str> = args.iter().map(String::as_str).collect();
    start(s, &args, |s, _| s.reload())
}

fn start(s: &mut Desktop, args: &[&str], after: fn(&mut Desktop, bool)) {
    if !s.can_change() || protecting(s) {
        return;
    }
    s.own_cli(PROTECT, args, None, move |s, answer| {
        let Ok(reply) = answer else { return };
        let events = s.owner.run(PROTECT).map(|run| run.events.clone());
        let events = events.unwrap_or_default();
        match super::admin::needed(&events, &reply, false, after) {
            Some(step) => super::admin::request(s, step),
            None => after(s, true),
        }
    });
}
