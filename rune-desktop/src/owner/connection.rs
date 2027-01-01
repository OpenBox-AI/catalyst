//! Check the connection: a fresh chat, and proof that Catalyst saw it.
use crate::{Desktop, owner::label, setup::bundled_row::error, theme::Palette};
use rune::{El, Tx, col, row, text};
use rune_kit::{Button, ButtonVariant, Kit};
use serde_json::{Value, json};
use std::time::Duration;

const KEY: &str = "connection";
const PROOF: &str = "connection-proof";
const EVERY: f64 = 2.;
const LIMIT: f64 = 300.;

#[derive(Default)]
pub(crate) struct Test {
    provider: String,
    external: bool,
    /// The running attempt and the folder its chat has to be in.
    attempt: Option<(String, String)>,
    verified: bool,
    expired: bool,
    copied: bool,
    since: Option<f64>,
    next: f64,
}

pub(crate) fn begin(s: &mut Desktop, provider: &str) {
    if s.owner.connected() && s.can_change() {
        s.owner.forget(KEY);
        s.owner.forget(PROOF);
        s.owner.test = Some(Test {
            provider: provider.into(),
            ..Default::default()
        });
    }
}
fn cancel(s: &mut Desktop, attempt: String) {
    let args = json!({"attempt":attempt});
    s.own(
        "connection-end",
        "cancel_bundled_protection",
        args,
        |_, _| {},
    );
}
pub(crate) fn close(s: &mut Desktop) {
    let Some(test) = s.owner.test.take() else {
        return;
    };
    if let Some((attempt, _)) = test.attempt.filter(|_| !test.verified) {
        cancel(s, attempt)
    }
    s.reload()
}

fn start(s: &mut Desktop, external: bool) {
    let Some(test) = &mut s.owner.test else {
        return;
    };
    if let Some((attempt, _)) = test.attempt.take() {
        cancel(s, attempt)
    }
    let Some(test) = &mut s.owner.test else {
        return;
    };
    let provider = std::mem::take(&mut test.provider);
    *test = Test {
        provider: provider.clone(),
        external,
        ..Default::default()
    };
    s.owner.forget(PROOF);
    let args = json!({"provider":provider,"workspace":null,"external":external});
    s.own(KEY, "launch_bundled_agent", args, |s, reply| {
        let Ok(receipt) = reply else { return };
        let word = |name: &str| receipt[name].as_str().map(str::to_owned);
        let Some(found) = word("attempt").zip(word("workspace")) else {
            s.owner
                .fail(KEY, "Catalyst could not start the protection test.");
            return;
        };
        match &mut s.owner.test {
            Some(test) => test.attempt = Some(found),
            // The dialog was left while the agent started.
            None => cancel(s, found.0),
        }
    });
}

pub(crate) fn poll(s: &mut Desktop, now: f64, tx: &mut Tx) -> bool {
    let Some(test) = &mut s.owner.test else {
        return false;
    };
    let Some((attempt, _)) = test.attempt.clone() else {
        return false;
    };
    if test.verified || test.expired {
        return false;
    }
    let since = *test.since.get_or_insert(now);
    if now - since >= LIMIT {
        test.expired = true;
        return true;
    }
    tx.wake_after(Duration::from_secs_f64(
        (test.next - now).clamp(0.05, EVERY),
    ));
    if now < test.next {
        return false;
    }
    test.next = now + EVERY;
    let args = json!({"attempt":attempt});
    s.own(PROOF, "bundled_protection_status", args, move |s, reply| {
        let Some(test) = &mut s.owner.test else {
            return;
        };
        // An answer about an earlier attempt says nothing about this one.
        let same = test.attempt.as_ref().is_some_and(|(id, _)| *id == attempt);
        if let Ok(proof) = reply
            && same
            && proof["verified"] == true
            && proof["session_id"].is_string()
        {
            test.verified = true
        }
    });
    false
}

pub(super) fn dialog(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let test = s.owner.test.as_ref()?;
    let name = crate::pages::provider(&test.provider);
    let busy = s.owner.busy(KEY) || s.owner.busy("connection-again");
    let note = |words: String| label(words, 12., 400., p.muted).wrap();
    let running = test
        .attempt
        .as_ref()
        .filter(|_| !test.verified && !test.expired);
    let whose = if test.external {
        "the existing app"
    } else {
        "Catalyst’s copy"
    };
    let mut body = col().w_full().px(25.).gap(12.).child(note("Start a new chat in this folder. Catalyst shows it here as soon as it sees the agent’s first action.".into()));
    if test.provider == "muse" {
        body = body.child(note("In Muse Code, choose to trust this folder. If it asks you to restart, close that chat and open a new one in the same folder.".into()));
    }
    if let Some((_, folder)) = running {
        if test.external {
            let copy = folder.clone();
            let title = if test.copied { "Copied" } else { "Copy folder" };
            body = body
                .child(note(format!(
                    "Open this folder in your existing {name} app and start a new chat there."
                )))
                .child(
                    row()
                        .w_full()
                        .gap(12.)
                        .items_center()
                        .child(
                            text(folder.clone())
                                .font(k.ty.mono)
                                .color(p.foreground)
                                .selectable(true)
                                .grow(1.)
                                .shrink()
                                .min_w(0.)
                                .wrap_anywhere(),
                        )
                        .child(crate::theme::secondary_button(k, title, move |b| {
                            b.on_press_tx(move |_: &mut Desktop, tx| {
                                tx.copy_then(copy.clone(), |s: &mut Desktop, result, _| {
                                    if let Some(test) = &mut s.owner.test {
                                        test.copied = result.is_ok()
                                    }
                                })
                            })
                        })),
                );
        }
        let mut wait = row()
            .w_full()
            .gap(12.)
            .items_center()
            .role("status")
            .child(crate::shell::spinner(16., p.muted))
            .child(
                note(format!("Waiting for a fresh action from {whose}…"))
                    .shrink()
                    .min_w(0.),
            );
        if !test.external && test.provider == "muse" {
            wait = wait.child(crate::theme::secondary_button(k, "Reopen test chat", |b| {
                b.disabled(busy).on_press(|s: &mut Desktop| {
                    let test = s.owner.test.as_ref().and_then(|t| t.attempt.clone());
                    if let Some((attempt, _)) = test {
                        let args = json!({"attempt":attempt});
                        let command = "restart_bundled_protection";
                        s.own("connection-again", command, args, |_, _| {})
                    }
                })
            }));
        }
        body = body.child(wait);
    }
    if test.verified {
        body = body
            .child(row().child(crate::shell::badge(
                format!("Catalyst can see {name}"),
                p.success,
                k,
            )))
            .child(note(format!("Catalyst checked an action from {whose}.")));
    }
    if test.expired {
        body = body.child(note(format!("Catalyst hasn’t seen an action yet. Finish any questions {name} asks, then try again or open Diagnostics.")));
    }
    let failed = [KEY, PROOF, "connection-again"];
    if let Some(why) = failed.iter().find_map(|key| s.owner.error(key))
        && !test.verified
    {
        body = body.child(error("", why, p, k));
    }
    let strong = |title: &str, press: fn(&mut Desktop)| {
        Button::new(title)
            .variant(ButtonVariant::Contrast)
            .disabled(busy)
            .on_press(press)
            .build(k)
            .key("connection-next")
    };
    let end = if test.verified {
        "Close"
    } else {
        "Cancel test"
    };
    let mut buttons = row()
        .w_full()
        .px(25.)
        .pt(20.)
        .pb(25.)
        .gap(8.)
        .justify_end()
        .child(
            crate::theme::dialog_button(k, end, |b| b.disabled(busy).on_press(close))
                .key("connection-close"),
        );
    if test.verified {
        buttons = buttons.child(strong("View chats", |s| {
            close(s);
            s.go(crate::Section::Workspace)
        }));
    } else if running.is_none() {
        let title = if test.expired {
            "Try again"
        } else {
            "Use Catalyst’s copy"
        };
        buttons = buttons
            .child(
                crate::theme::dialog_button(k, &format!("Use my own {name}"), |b| {
                    b.disabled(busy).on_press(|s: &mut Desktop| start(s, true))
                })
                .key("connection-own"),
            )
            .child(strong(title, |s| start(s, false)));
    }
    Some(crate::shell::modal(
        "connection",
        format!("Check {name} is working with Catalyst"),
        640.,
        |_: &mut Desktop| {},
        body,
        buttons,
        p,
    ))
}

/// The action a finding offers, run and then finished by an administrator
/// where it needs one.
pub(crate) fn repair(s: &mut Desktop, finding: &Value) {
    let fix = &finding["fix"];
    let words = fix["argv"].as_array().into_iter().flatten();
    let args: Vec<String> = words
        .filter_map(Value::as_str)
        .filter(|w| *w != "openbox" && *w != "--json")
        .map(str::to_owned)
        .collect();
    let later = (fix["needs_admin"] == true).then(|| fix["plan_path"].as_str());
    let later = later.flatten().filter(|p| !p.is_empty()).map(str::to_owned);
    if !s.can_change() || super::protect::protecting(s) || s.owner.running("repair") {
        return;
    }
    let ask = |s: &mut Desktop, plan: String| {
        let step = json!({"event":"step","status":"needs_admin","plan":plan});
        let step = super::admin::needed(&[step], &Value::Null, false, |s, _| s.reload());
        if let Some(step) = step {
            super::admin::request(s, step)
        }
    };
    if args.is_empty() {
        if let Some(plan) = later {
            ask(s, plan)
        }
        return;
    }
    let args: Vec<&str> = args.iter().map(String::as_str).collect();
    // The command writes a fresh plan. The one the finding named may have
    // expired since.
    s.own_cli("repair", &args, None, |s, answer| {
        let Ok(reply) = answer else { return };
        let events = s.owner.run("repair").map(|run| run.events.clone());
        let events = events.unwrap_or_default();
        match super::admin::needed(&events, &reply, false, |s, _| s.reload()) {
            Some(step) => super::admin::request(s, step),
            None => s.reload(),
        }
    });
}
