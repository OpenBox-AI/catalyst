//! Browser chats, which this release no longer offers. A computer that still
//! has them on keeps the tab, so that they can be turned off.
use super::{admin, explain, label};
use crate::{Desktop, setup::bundled_row::error, theme::Palette};
use rune::{El, col, el, row};
use rune_kit::{Button, ButtonVariant, Kit};
use serde_json::Value;

const RUN: &str = "relay";
const TITLE: &str = "Check Claude and ChatGPT chats in your browser and desktop apps";

#[derive(Default)]
pub(crate) struct Relay {
    /// The question about turning them on or off is open.
    asking: Option<bool>,
    /// The change that is being made.
    pending: Option<bool>,
    problem: Option<String>,
}

fn doc(s: &Desktop) -> &Value {
    &s.status["relay"]
}
pub(crate) fn on(s: &Desktop) -> bool {
    doc(s)["consent"] == "granted"
}
fn busy(s: &Desktop) -> bool {
    s.owner.running(RUN) || s.owner.relay.pending.is_some() || admin::open(s)
}
/// Save asked for the change. Nothing happens before Continue.
pub(crate) fn ask(s: &mut Desktop, turn_on: bool) {
    s.owner.relay = Relay {
        asking: Some(turn_on),
        ..Default::default()
    };
    s.owner.runs.remove(RUN);
}
pub(super) fn open(s: &Desktop) -> bool {
    s.owner.relay.asking.is_some()
}
fn finish(s: &mut Desktop, done: bool) {
    s.owner.relay.pending = None;
    if done {
        crate::settings::relay_saved(s)
    } else {
        s.reload()
    }
}
fn proceed(s: &mut Desktop) {
    let Some(turn_on) = s.owner.relay.asking else {
        return;
    };
    s.owner.relay.problem = None;
    let verb = if turn_on { "enable" } else { "disable" };
    s.own_cli(RUN, &["relay", verb], None, move |s, answer| {
        let Ok(reply) = answer else { return };
        s.owner.relay.asking = None;
        s.owner.relay.pending = Some(turn_on);
        let events = s.owner.run(RUN).map(|run| run.events.clone());
        match admin::needed(&events.unwrap_or_default(), &reply, false, approved) {
            // Continue was the answer. The system's prompt follows at once.
            Some(step) => admin::request_now(s, step),
            None => verify(s),
        }
    });
}
fn approved(s: &mut Desktop, done: bool) {
    if !done {
        return finish(s, false);
    }
    if s.owner.relay.pending != Some(false) {
        return verify(s);
    }
    // The system's proxy is back. Now the relay itself can stop.
    s.own_cli(RUN, &["relay", "disable"], None, |s, answer| {
        if answer.is_ok() {
            verify(s)
        } else {
            finish(s, false)
        }
    });
}
fn verify(s: &mut Desktop) {
    s.own_cli(RUN, &["status", "--summary"], None, |s, answer| {
        let turn_on = s.owner.relay.pending == Some(true);
        let relay = answer
            .map(|status| status["relay"].clone())
            .unwrap_or_default();
        let clean = relay["problem"].as_str().is_none_or(str::is_empty) && relay["pending"] != true;
        let there = if turn_on {
            relay["consent"] == "granted" && relay["active"] == true
        } else {
            relay["consent"] == "declined" && relay["active"] != true
        };
        if clean && !there {
            let why = "Couldn’t confirm the change. Refresh and try again.";
            s.owner.relay.problem = Some(why.into())
        }
        finish(s, clean && there)
    });
}

/// The tab: the switch, how it stands and how it works.
pub(crate) fn page(s: &Desktop, p: Palette, k: &Kit) -> El {
    let relay = doc(s);
    let on = on(s);
    let shown = crate::settings::relay_shown(s);
    let vpn = relay["vpn_active"] == true;
    let word = |name: &str| relay[name].as_str().filter(|w| !w.is_empty());
    let active = on && !vpn && relay["active"] == true;
    let waiting = relay["pending"] == true;
    let problem = word("problem").or((on && relay["active"] != true && !waiting)
        .then_some("Browser chats setup isn’t finished."));
    let state = if vpn && on {
        "Browser chats stopped. Your VPN may be blocking Catalyst. It will try again when you disconnect.".to_owned()
    } else if vpn {
        "Turn off your VPN to use browser chats.".into()
    } else if let Some(problem) = problem {
        format!("Failed. {problem}")
    } else if waiting {
        "Waiting for administrator approval".into()
    } else {
        match (active, shown) {
            (true, true) => "On",
            (true, false) => "Save to turn off",
            (false, true) => "Save to turn on",
            (false, false) => "Off",
        }
        .into()
    };
    let rule = || el().h(1.).w_full().fill(p.border);
    let off = !s.owner.connected() || busy(s) || (vpn && !shown && !on);
    let toggle = crate::settings::switch(TITLE, shown)
        .disabled(off)
        .on_toggle(|s: &mut Desktop| crate::settings::toggle_relay(s))
        .build(k)
        .key("setting-relay");
    let toggle = if s.owner.connected() {
        toggle
    } else {
        toggle.help(s.why_off("This action is unavailable in this Rune build."))
    };
    let words = col()
        .grow(1.)
        .shrink()
        .min_w(0.)
        .gap(2.)
        .child(label(TITLE, 14., 500., p.foreground).wrap())
        .child(label(state, 12., 400., p.muted).wrap().role("status"));
    let part = || row().w_full().px(24.).py(16.).gap(12.).items_center();
    let mut card = col()
        .w_full()
        .max_w(1024.)
        .radius(12.)
        .fill(p.card)
        .border(1., p.border)
        .child(part().child(words).child(toggle));
    if vpn || on || waiting || problem.is_some() {
        let mut seen = col().grow(1.).shrink().min_w(0.);
        if active {
            let agents = relay["providers"].as_array().into_iter().flatten();
            let names: Vec<_> = agents
                .filter_map(|v| v.as_str().map(crate::pages::provider))
                .collect();
            if !names.is_empty() {
                let words = format!("Watching {}", names.join(" and "));
                seen = seen.child(label(words, 14., 400., p.secondary_text).wrap());
            }
            let last = word("last_capture").map(super::backup::when);
            let words = last.map_or("No chats seen yet".into(), |at| {
                format!("Last chat seen {at}")
            });
            seen = seen.child(label(words, 14., 400., p.secondary_text).wrap());
        }
        let refresh = crate::theme::secondary_button(k, "Refresh status", |b| {
            b.disabled(busy(s)).on_press(Desktop::reload)
        });
        let mut line = part().child(seen);
        if !vpn && s.owner.connected() && (problem.is_some() || waiting) {
            let title = if waiting { "Continue setup" } else { "Repair" };
            let back = waiting && !on;
            line = line.child(crate::theme::secondary_button(k, title, |b| {
                b.disabled(busy(s))
                    .on_press(move |s: &mut Desktop| ask(s, !back))
            }));
        }
        card = card.child(rule()).child(line.child(refresh));
    }
    let how = explain::link(explain::Question::BrowserChats, p, k);
    let mut page = col()
        .w_full()
        .gap(16.)
        .child(card.child(rule()).child(part().child(how)));
    let run = s.owner.run(RUN).and_then(|run| run.error.clone());
    if let Some(why) = s.owner.relay.problem.clone().or(run)
        && !open(s)
    {
        page = page.child(error("", &why, p, k));
    }
    page
}

pub(super) fn dialog(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let turn_on = s.owner.relay.asking?;
    let blocked = turn_on && doc(s)["vpn_active"] == true;
    let title = if turn_on {
        "Turn on browser chats?"
    } else {
        "Turn off browser chats?"
    };
    let words = if turn_on {
        "macOS asks for your administrator password, and may ask again."
    } else {
        "macOS asks for your administrator password."
    };
    let mut body = col()
        .w_full()
        .px(25.)
        .gap(12.)
        .child(label(words, 14., 400., p.secondary_text).wrap());
    let failed = s.owner.run(RUN).and_then(|run| run.error.as_deref());
    let why = if blocked {
        Some("Turn off your VPN to use browser chats.")
    } else {
        failed
    };
    body = body.children(why.map(|why| error("", why, p, k)));
    let busy = s.owner.running(RUN);
    let buttons = row()
        .w_full()
        .px(25.)
        .pt(20.)
        .pb(25.)
        .gap(8.)
        .justify_end()
        .child(
            crate::theme::dialog_button(k, "Cancel", |b| {
                b.disabled(busy).on_press(|s: &mut Desktop| {
                    s.owner.relay = Relay::default();
                    s.owner.runs.remove(RUN);
                })
            })
            .key("relay-cancel"),
        )
        .child(
            Button::new("Continue")
                .variant(ButtonVariant::Contrast)
                .disabled(busy || blocked)
                .on_press(proceed)
                .build(k)
                .key("relay-continue"),
        );
    Some(crate::shell::modal(
        "relay",
        title,
        480.,
        |_: &mut Desktop| {},
        body,
        buttons,
        p,
    ))
}
