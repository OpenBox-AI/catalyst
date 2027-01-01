//! Taking Catalyst off this computer, and picking up a removal that stopped
//! part of the way.
use super::{admin, backup, explain, protect, steps};
use crate::{
    Desktop,
    owner::label,
    setup::bundled_row::error,
    startup::Route,
    theme::{self, Palette},
};
use rune::{El, ScrollSpec, col, el, row};
use rune_kit::{Button, ButtonVariant, ControlSize, Kit};
use serde_json::{Value, json};
use std::collections::BTreeMap;

const RUN: &str = "removal";
const VERIFY: &str = "removal-check";
const SETUP: &str = "removal-setup";
const CLEAR: &str = "removal-clear";
const DEVICE: &str = if cfg!(windows) { "PC" } else { "Mac" };

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
enum Phase {
    #[default]
    Idle,
    Confirm,
    Working,
    Incomplete,
    Removed,
}
#[derive(Default)]
pub(crate) struct Removal {
    phase: Phase,
    /// Shown over setup, which has no Settings of its own yet.
    over: bool,
    /// An unfinished setup has to be put back before anything is removed.
    recovery: Option<String>,
    /// The checks are being paused or resumed. That has to end first.
    unsettled: bool,
    /// Everything is gone but this app's own state.
    cleaning: bool,
    left: Vec<String>,
    error: Option<String>,
    /// Its details are open.
    looking: bool,
}
impl Removal {
    pub fn ask(&mut self) {
        self.phase = Phase::Confirm;
        self.error = None;
    }
}

/// Whether removal has the window to itself.
pub(crate) fn shown(s: &Desktop) -> bool {
    s.owner.connected()
        && (s.scope == Route::Uninstall
            || matches!(
                s.owner.removal.phase,
                Phase::Working | Phase::Incomplete | Phase::Removed
            ))
}
pub(super) fn open(s: &Desktop) -> bool {
    s.owner.removal.phase == Phase::Confirm
}

/// Whether a setup page has anything to remove: a finished, paused or cut-off
/// setup, or an agent that still has checks.
fn anything(doc: &Value) -> bool {
    let mut tools = doc["tools"].as_array().into_iter().flatten();
    [
        "setup_complete",
        "recovery_required",
        "protection_suspended",
    ]
    .iter()
    .any(|key| doc[key] == true)
        || !doc["transaction"].is_null()
        || tools.any(|t| {
            t["governed"] == true
                || t["hooks_state"]
                    .as_str()
                    .is_some_and(|state| !state.is_empty() && state != "missing")
        })
}

/// Remove Catalyst… under a setup page: a way out, never a step.
pub(crate) fn way_out(s: &Desktop, k: &Kit) -> Option<El> {
    let doc = s.docs.get("setup");
    if !s.owner.connected() || !doc.is_none_or(anything) {
        return None;
    }
    let button = crate::shell::quiet_button(k, "Remove Catalyst…", |b| b.on_press(begin));
    Some(
        row()
            .w_full()
            .justify_center()
            .child(button.key("setup-remove")),
    )
}

/// Uninstall was chosen. On Windows a program of its own does the rest.
pub(crate) fn begin(s: &mut Desktop) {
    if cfg!(windows) {
        s.own("uninstaller", "launch_uninstaller", json!({}), |_, _| {});
        return;
    }
    s.owner.removal.over = s.in_setup || s.owner.removal.over;
    s.owner.removal.ask()
}

/// A removal that an earlier window began.
pub(crate) fn resume(s: &mut Desktop) {
    if matches!(s.owner.removal.phase, Phase::Idle | Phase::Confirm) {
        s.owner.removal.phase = Phase::Incomplete;
        inspect(s)
    }
}

/// Whether an unfinished setup is in the way.
fn inspect(s: &mut Desktop) {
    let args = json!({"checkRecovery":true});
    s.own(SETUP, "setup_status", args, settle);
}
fn settle(s: &mut Desktop, reply: &super::Reply) {
    s.owner.setup_record = reply.clone().unwrap_or_default();
    let removal = &mut s.owner.removal;
    match reply {
        Ok(state) => {
            let word = |name: &str| state[name].as_str().unwrap_or_default().to_owned();
            let settled = matches!(
                state["phase"].as_str(),
                Some("idle" | "complete" | "rolled_back")
            );
            removal.recovery = (!settled).then(|| word("message"));
            if !settled && !word("error").is_empty() {
                removal.error = Some(word("error"))
            }
        }
        Err(_) => {
            removal.error = Some("Couldn’t check setup. Try again, or open Diagnostics.".into())
        }
    }
}
fn recover_setup(s: &mut Desktop) {
    s.owner.removal.error = None;
    s.own(SETUP, "retry_setup_recovery", json!({}), |s, reply| {
        settle(s, reply);
        if reply.is_err() {
            s.owner.removal.recovery = Some("Couldn’t finish restoring setup.".into())
        }
    });
}
fn resume_checks(s: &mut Desktop) {
    s.owner.removal.error = None;
    let args = json!({"action":"resume"});
    s.own(SETUP, "change_protection_lifecycle", args, |s, reply| {
        let removal = &mut s.owner.removal;
        match reply {
            Ok(state) if state["phase"] == "active" && state["busy"] != true => {
                removal.unsettled = false
            }
            Ok(state) => {
                let words = state["message"].as_str().filter(|w| !w.is_empty());
                let words =
                    words.unwrap_or("The protection change is still unfinished. Try again.");
                removal.error = Some(words.into())
            }
            Err(why) => removal.error = Some(why.clone()),
        }
    });
}

fn working(s: &Desktop) -> bool {
    s.owner.running(RUN)
        || s.owner.running(VERIFY)
        || s.owner.busy(SETUP)
        || s.owner.busy(CLEAR)
        || admin::open(s)
}

fn run(s: &mut Desktop) {
    if working(s) {
        return;
    }
    // From here on nothing else may read what is being removed.
    s.owner.removal = Removal {
        phase: Phase::Working,
        over: s.owner.removal.over,
        ..Default::default()
    };
    s.settings.discard();
    s.block_profile(s.generation, Route::Uninstall);
    let args = ["uninstall", "--purge-home"];
    let input = json!({"confirm":true});
    s.own_cli(RUN, &args, Some(input), |s, answer| {
        let run = s.owner.run(RUN);
        let events = run.map(|run| run.events.clone()).unwrap_or_default();
        let reply = match answer {
            Ok(reply) => reply,
            Err(why) => {
                let code = run.map(|run| run.code.clone()).unwrap_or_default();
                let removal = &mut s.owner.removal;
                removal.phase = Phase::Incomplete;
                removal.unsettled = code == "uninstall_protection_pending";
                removal.error = (!removal.unsettled).then_some(why);
                inspect(s);
                return;
            }
        };
        let pending = reply["pending_admin"] == true;
        let step = admin::needed(&events, &reply, true, approved);
        match step.filter(|_| pending) {
            Some(step) => admin::request(s, step),
            None => verify(s),
        }
    });
}

/// The administrator's part is over, or was left for later.
fn approved(s: &mut Desktop, done: bool) {
    if done {
        run(s)
    } else {
        s.owner.removal.phase = Phase::Incomplete
    }
}

/// Looks for anything that is left, and only then says it is done.
fn verify(s: &mut Desktop) {
    s.own_cli(VERIFY, &["status", "--summary"], None, |s, answer| {
        let status = match answer {
            Ok(status) if status["tools"].is_array() => status,
            other => {
                let words =
                    "Catalyst couldn’t confirm everything was removed. Choose Resume removal.";
                stop(s, other.err().unwrap_or_else(|| words.into()));
                return;
            }
        };
        s.owner.removal.left = remaining(&status);
        if s.owner.removal.left.is_empty() {
            return clear(s);
        }
        let words = "Cleanup could not verify every item. Resume removal to finish what is left.";
        stop(s, words.into());
    });
}
fn stop(s: &mut Desktop, why: String) {
    s.owner.removal.phase = Phase::Incomplete;
    s.owner.removal.error = Some(why);
}
fn remaining(status: &Value) -> Vec<String> {
    let all = |key: &str| status[key].as_array().cloned().unwrap_or_default();
    let mut left = Vec::new();
    if status["admin_pending"] == true {
        left.push("Administrator approval".to_owned())
    }
    if status["protection_lifecycle"].is_string() {
        left.push("Protection change".into())
    }
    for tool in all("tools").iter().filter(|t| t["governed"] == true) {
        let name = crate::pages::provider(tool["provider"].as_str().unwrap_or_default());
        left.push(format!("Catalyst checks for {name}"));
    }
    for lane in all("lanes") {
        left.push(format!(
            "Catalyst’s {} service",
            lane["lane"].as_str().unwrap_or_default()
        ));
    }
    if status["relay"]["active"] != false {
        left.push("Old browser chats setup".into())
    }
    if status["relay"]["consent"] != "not_asked" {
        left.push("Browser chats choice cleared".into())
    }
    if status["analytics"]["consent"] != "not_asked" {
        left.push("Analytics choice cleared".into())
    }
    left
}

fn clear(s: &mut Desktop) {
    s.owner.removal.cleaning = true;
    s.owner.removal.phase = Phase::Working;
    s.own(CLEAR, "clear_desktop_state", json!({}), |s, reply| {
        if reply.is_err() {
            stop(
                s,
                "Couldn’t finish clearing Catalyst’s history. Try again, or open Diagnostics."
                    .into(),
            );
            return;
        }
        s.owner.removal = Removal {
            phase: Phase::Removed,
            ..Default::default()
        };
    });
}

// --- the receipt ------------------------------------------------------------

/// What happened to each item. The CLI plans every item and reports it again
/// under the same name, so an item without a report is unknown.
fn receipt(events: &[Value]) -> Vec<(&'static str, String)> {
    const KNOWN: [&str; 3] = ["removed", "retained", "failed"];
    let text = |v: &Value| v.as_str().unwrap_or_default().to_owned();
    let steps: Vec<&Value> = events
        .iter()
        .filter(|e| e["event"] == "step" && e["status"] != "needs_admin" && e["name"] != "Relay")
        .collect();
    let typed = steps.iter().any(|e| e["outcome"].is_string());
    let mut items: BTreeMap<String, (usize, &'static str, String)> = BTreeMap::new();
    for (n, step) in steps.iter().enumerate() {
        let detail = text(&step["detail"]);
        let name = text(&step["name"]);
        let words = if detail.is_empty() {
            name.clone()
        } else {
            detail
        };
        if typed && step["item"].is_string() && step["outcome"].is_string() {
            let outcome = KNOWN.iter().find(|o| step["outcome"] == **o);
            let outcome = *outcome.unwrap_or(&"unknown");
            let id = text(&step["item"]);
            let before = items.get(&id);
            let keep = |b: &(usize, &str, String)| b.1 == "failed" || outcome == "unknown";
            if !before.is_some_and(keep) {
                items.insert(id, (n, outcome, words));
            }
            continue;
        }
        let status = text(&step["status"]);
        let outcome = if matches!(&*status, "failed" | "error") || name.starts_with("NOT ") {
            "failed"
        } else if matches!(&*name, "removed" | "deleted" | "restored") {
            "removed"
        } else if matches!(&*name, "kept" | "left alone") {
            "retained"
        } else {
            "unknown"
        };
        if !typed || outcome != "unknown" {
            items.insert(format!("step:{n}"), (n, outcome, words));
        }
    }
    let mut items: Vec<_> = items.into_values().collect();
    items.sort_by_key(|item| item.0);
    items.into_iter().map(|(_, o, words)| (o, words)).collect()
}

fn receipt_view(events: &[Value], p: Palette, k: &Kit) -> Option<El> {
    let items = receipt(events);
    if items.is_empty() {
        return None;
    }
    let mut all = col().w_full().gap(6.).role("list").label("Removal items");
    for (key, title, tone) in [
        ("failed", "Failed", p.danger),
        ("unknown", "Unknown", p.warning),
        ("retained", "Kept", p.neutral),
        ("removed", "Removed", p.success),
    ] {
        for (_, words) in items.iter().filter(|(outcome, _)| *outcome == key) {
            all = all.child(
                row()
                    .w_full()
                    .gap(8.)
                    .items_start()
                    .role("listitem")
                    .child(crate::shell::badge(title, tone, k))
                    .child(
                        label(words.clone(), 14., 400., p.foreground)
                            .grow(1.)
                            .shrink()
                            .min_w(0.)
                            .wrap_anywhere(),
                    ),
            );
        }
    }
    if items.iter().any(|(outcome, _)| *outcome == "unknown") {
        all = all.child(label("Unknown items were listed for removal, but Catalyst did not report what happened to them.",12.,400.,p.muted).wrap());
    }
    let relay = events
        .iter()
        .any(|e| e["event"] == "step" && e["name"] == "Relay");
    if relay {
        let words = format!(
            "Parts of the old browser chats setup are still on this {DEVICE}. Removing them needs your {DEVICE} password."
        );
        let title = "Old browser chats setup";
        all = all.child(crate::pages::callout(p, false, title, &words, el()));
    }
    Some(all)
}

// --- the pages ----------------------------------------------------------------

fn incomplete(s: &Desktop, p: Palette, k: &Kit) -> El {
    let removal = &s.owner.removal;
    let checking = s.owner.busy(SETUP) && removal.recovery.is_none() && !removal.unsettled;
    let unchecked = s.owner.error(SETUP).is_some() && removal.recovery.is_none();
    let (words, name, press): (String, &str, fn(&mut Desktop)) = if checking {
        (
            "Checking whether the previous setup needs recovery.".into(),
            "Checking setup…",
            inspect,
        )
    } else if unchecked && !removal.unsettled {
        (
            "Check setup again before retrying uninstall.".into(),
            "Check again",
            inspect,
        )
    } else if let Some(message) = &removal.recovery {
        let message = if message.is_empty() {
            "Restore the interrupted setup first."
        } else {
            message
        };
        (
            format!("{message} Then retry uninstall."),
            "Recover setup",
            recover_setup,
        )
    } else if removal.unsettled {
        (
            "A protection change is unfinished. Resume protection to finish that change, then choose Resume removal.".into(),
            "Resume protection",
            resume_checks,
        )
    } else if removal.cleaning {
        (
            "Catalyst was removed, but its history couldn’t be cleared. Choose Finish cleanup before setting up again.".into(),
            "Finish cleanup",
            clear,
        )
    } else {
        (
            "Cleanup has not been verified. Resume removal to remove the remaining settings and history before starting setup.".into(),
            "Resume removal",
            run,
        )
    };
    let mut words = words;
    for left in &removal.left {
        words.push_str("\n• ");
        words.push_str(left);
    }
    let button = Button::new(name)
        .variant(ButtonVariant::Contrast)
        .label_with(move |_, ink| label(name, 14., 500., ink))
        .control_size(ControlSize::Small)
        .disabled(working(s))
        .on_press(press)
        .build(k)
        .key("removal-next");
    let mut buttons = row().gap(8.).items_center().child(button);
    if name == "Resume removal" && !removal.over {
        let look = crate::shell::quiet_button(k, "Open diagnostics", |b| {
            b.on_press(|s: &mut Desktop| {
                s.owner.removal.looking = true;
                inspect(s)
            })
        });
        buttons = buttons.child(look.key("removal-diagnostics"));
    }
    crate::pages::callout(p, false, "Removal is incomplete.", &words, buttons)
}

pub(crate) fn page(s: &Desktop, dark: bool, width: f32) -> El {
    let p = Palette::new(dark);
    let k = theme::kit(dark);
    let removal = &s.owner.removal;
    if removal.phase == Phase::Removed {
        return removed(p, &k);
    }
    if removal.looking {
        return diagnostics(s, p, &k, dark, width);
    }
    let events = s.owner.run(RUN).map(|run| run.events.as_slice());
    let events = events.unwrap_or_default();
    let mut body = col().w_full().gap(16.);
    let working = removal.phase == Phase::Working;
    if !working {
        body = body.child(incomplete(s, p, &k));
    }
    let again = crate::theme::secondary_button(&k, "Uninstall", |b| {
        b.disabled(working || self::working(s)).on_press(begin)
    });
    let about = "Remove the app, its checks and local history.";
    body = body.child(
        col()
            .w_full()
            .child(el().h(1.).w_full().fill(p.border))
            .child(
                row()
                    .w_full()
                    .gap(16.)
                    .py(12.)
                    .items_center()
                    .child(
                        col()
                            .grow(1.)
                            .shrink()
                            .min_w(0.)
                            .child(label("Uninstall Catalyst", 14., 600., p.foreground))
                            .child(label(about, 14., 400., p.muted).wrap()),
                    )
                    .child(again.key("uninstall")),
            ),
    );
    if working && events.iter().any(|e| e["event"] == "step") {
        body = body.child(steps::list(events, p, &k));
    } else if !working {
        body = body.children(receipt_view(events, p, &k));
    }
    if let Some(why) = &removal.error {
        body = body.child(error("", why, p, &k));
    }
    let title = rune::text("Remove Catalyst")
        .color(p.foreground)
        .role("heading");
    if removal.over {
        // Setup has no Settings of its own yet.
        let title = title.font(rune::TextStyle::new(20., 600.).mono().lh(28.));
        return col()
            .w_full()
            .h_full()
            .fill(p.card)
            .padding(24.)
            .items_center()
            .scroll(ScrollSpec {
                stick_bottom: false,
            })
            .child(col().w_full().max_w(576.).gap(24.).child(title).child(body));
    }
    let title = title.font(rune::TextStyle::new(16., 600.).mono().lh(24.));
    let body = col().w_full().child(title).child(el().h(6.)).child(body);
    crate::shell::lone_page(
        s,
        "Settings",
        Some("Remove Catalyst"),
        true,
        None,
        body,
        dark,
        width,
    )
}

/// What setup and the last service said, without asking anything that could
/// write to a profile that is being removed.
fn diagnostics(s: &Desktop, p: Palette, k: &Kit, dark: bool, width: f32) -> El {
    let removal = &s.owner.removal;
    let state = &s.owner.setup_record;
    let settled = matches!(
        state["phase"].as_str(),
        Some("idle" | "complete" | "rolled_back")
    );
    let word = |name: &str| state[name].as_str().filter(|w| !w.is_empty());
    let failed = s.owner.error(SETUP);
    let note = if s.owner.busy(SETUP) {
        "Checking setup…"
    } else if failed.is_some() {
        "Catalyst couldn’t check its setup record."
    } else if settled {
        "No setup recovery is pending."
    } else {
        word("message").unwrap_or("Checking setup…")
    };
    let why = failed
        .or(word("error").filter(|_| !settled))
        .or(removal.error.as_deref());
    let back = |s: &mut Desktop| s.owner.removal.looking = false;
    let body = col()
        .w_full()
        .gap(16.)
        .items_start()
        .children(why.map(|why| error("", why, p, k)))
        .child(label(note.to_owned(), 12., 400., p.muted).wrap())
        .child(
            crate::theme::secondary_button(k, "Back to Remove Catalyst", |b| b.on_press(back))
                .key("diagnostics-back"),
        );
    crate::shell::lone_page(
        s,
        "Protection · Removal details",
        None,
        true,
        Some(back),
        body,
        dark,
        width,
    )
}

fn removed(p: Palette, k: &Kit) -> El {
    let line = |words: String| label(words, 14., 400., p.muted).wrap();
    col()
        .w_full()
        .h_full()
        .center()
        .padding(24.)
        .fill(p.card)
        .child(
            col()
                .max_w(448.)
                .gap(16.)
                .items_center()
                .child(crate::shell::heading("Catalyst has been removed", p).role("heading"))
                .child(line(format!(
                    "Catalyst, its checks and its history were removed from this {DEVICE}."
                )))
                .child(line(
                    "Your network settings are back to how they were.".into(),
                ))
                .child(
                    Button::new("Quit")
                        .variant(ButtonVariant::Contrast)
                        .on_press_tx(|_: &mut Desktop, tx| tx.quit())
                        .build(k)
                        .key("removed-quit"),
                ),
        )
}

pub(super) fn dialog(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    if !open(s) || s.owner.transfer.is_some() {
        return None;
    }
    let line = |words: String, ink| label(words, 14., 400., ink).wrap();
    let mut body = col().w_full().px(25.).pt(16.).gap(16.).child(line(
        "Catalyst checks everything is gone before saying it’s done.".into(),
        p.secondary_text,
    ));
    if cfg!(target_os = "macos") {
        body = body.child(line("Your Mac will ask for your password.".into(), p.muted));
    }
    body = body.child(
        row()
            .gap(8.)
            .items_center()
            .child(line("Keep a copy first?".into(), p.secondary_text))
            .child(
                crate::theme::secondary_button(k, "Export backup", |b| {
                    b.on_press(|s: &mut Desktop| backup::begin(s, true))
                })
                .key("removal-backup"),
            ),
    );
    body = body.child(explain::link(explain::Question::Removed, p, k));
    // One that already began stays unfinished.
    let close = |s: &mut Desktop| {
        let begun = s.scope == Route::Uninstall;
        s.owner.removal = Removal {
            phase: if begun {
                Phase::Incomplete
            } else {
                Phase::Idle
            },
            over: s.owner.removal.over && begun,
            ..Default::default()
        }
    };
    let buttons = row()
        .w_full()
        .px(25.)
        .pt(20.)
        .pb(25.)
        .gap(8.)
        .justify_end()
        .child(
            crate::theme::dialog_button(k, "Cancel", |b| b.on_press(close)).key("removal-cancel"),
        )
        .child(
            theme::destructive_button(k, p, "Continue", |b| b.on_press(run))
                .key("removal-continue"),
        );
    Some(crate::shell::modal(
        "removal",
        "Uninstall Catalyst?",
        512.,
        |_: &mut Desktop| {},
        col()
            .w_full()
            .min_h(0.)
            .shrink()
            .scroll(ScrollSpec {
                stick_bottom: false,
            })
            .child(body),
        buttons,
        p,
    ))
}

/// Pausing owns the settings row while it runs, so removal waits.
pub(crate) fn blocked(s: &Desktop) -> bool {
    working(s) || s.owner.busy("lifecycle") || !s.owner.connected() || protect::protecting(s)
}
