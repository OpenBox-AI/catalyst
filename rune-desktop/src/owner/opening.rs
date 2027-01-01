//! Before the main window: the start's own checks, and a restore that was
//! cut off.
use super::{open, retry_startup, started};
use crate::{
    Desktop,
    owner::label,
    setup::bundled_row::error,
    startup::Route,
    theme::{self, Palette},
};
use rune::{El, Tx, col, row};
use rune_kit::{Button, ButtonVariant};
use serde_json::json;
use std::time::Duration;

const SLOW: f64 = 30.;
const STOP: f64 = 60.;

/// Counts how long the start has been checking, for the words about it.
pub(crate) fn poll(s: &mut Desktop, now: f64, tx: &mut Tx) -> bool {
    let checking = s.owner.connected() && s.scope == Route::Unknown && !started(s);
    if !checking || s.owner.startup["phase"] == "blocked" {
        s.owner.waiting = None;
        s.owner.waited = 0.;
        return false;
    }
    let since = *s.owner.waiting.get_or_insert(now);
    let before = s.owner.waited;
    s.owner.waited = now - since;
    let passed = |limit: f64| before < limit && s.owner.waited >= limit;
    if s.owner.waited < STOP {
        let next = if s.owner.waited < SLOW { SLOW } else { STOP };
        tx.wake_after(Duration::from_secs_f64((next - s.owner.waited).max(0.05)));
    }
    passed(SLOW) || passed(STOP)
}

fn page(p: Palette) -> El {
    col().w_full().h_full().center().padding(24.).fill(p.card)
}
fn go(k: &rune_kit::Kit, title: &'static str, off: bool, press: fn(&mut Desktop)) -> El {
    Button::new(title)
        .variant(ButtonVariant::Contrast)
        .disabled(off)
        .on_press(press)
        .build(k)
}

/// None once there is something else to show.
pub(crate) fn view(s: &Desktop, dark: bool, width: f32) -> Option<El> {
    if !s.owner.connected() {
        return None;
    }
    let p = Palette::new(dark);
    let k = theme::kit(dark);
    match s.scope {
        Route::Unknown if !started(s) => Some(start(s, p, &k)),
        Route::Unknown if !s.loading => {
            let why = s.owner.error("discover").unwrap_or(
                "Catalyst may still be finishing another change. Wait a moment, then check again.",
            );
            let device = if cfg!(windows) { "PC" } else { "Mac" };
            let title = format!("Couldn’t check this {device} is ready");
            Some(
                page(p).child(
                    col()
                        .w_full()
                        .max_w(448.)
                        .gap(16.)
                        .child(error(title, why, p, &k))
                        .child(
                            row()
                                .justify_end()
                                .child(go(&k, "Check again", false, open).key("opening-retry")),
                        ),
                ),
            )
        }
        Route::BackupRecovery => {
            let busy = s.owner.busy("recover-backup");
            let retry = theme::secondary_button(&k, "Retry recovery", |b| {
                b.disabled(busy).on_press(recover)
            })
            .key("backup-recover");
            let mut body = col().w_full().gap(24.).child(crate::pages::callout(
                p,
                false,
                "",
                "A restore was interrupted. Choose Retry recovery before doing anything else.",
                retry,
            ));
            if let Some(why) = s.owner.error("recover-backup") {
                body = body.child(error("", why, p, &k));
            }
            Some(crate::shell::lone_page(
                s,
                "Settings",
                Some("General"),
                false,
                None,
                body,
                dark,
                width,
            ))
        }
        _ => None,
    }
}

fn start(s: &Desktop, p: Palette, k: &rune_kit::Kit) -> El {
    let status = &s.owner.startup;
    let expired = s.owner.waited >= STOP && status["phase"] != "blocked";
    let blocked = status["phase"] == "blocked" || expired;
    let agent = blocked && status["reason"] == "governed_session";
    let late = expired || status["reason"] == "startup_timeout";
    let title = if agent {
        "Reopen Catalyst yourself"
    } else if late {
        "Catalyst needs more time"
    } else if blocked {
        "Catalyst couldn’t finish updating"
    } else {
        "Preparing Catalyst"
    };
    let message = if expired {
        "Catalyst is still checking your agents. If this stays on screen, close and reopen Catalyst."
    } else {
        status["message"]
            .as_str()
            .unwrap_or("Checking your Catalyst setup…")
    };
    let mut words = col()
        .w_full()
        .gap(8.)
        .role(if blocked { "alert" } else { "status" })
        .child(
            rune::text(title)
                .font(rune::TextStyle::new(20., 600.).mono().lh(28.))
                .color(p.foreground)
                .role("heading"),
        )
        .child(label(message.to_owned(), 14., 400., p.muted).wrap());
    if !blocked && s.owner.waited >= SLOW {
        words = words.child(label(
            "This is taking longer than usual.",
            14.,
            400.,
            p.muted,
        ));
    }
    let mut body = col().w_full().max_w(448.).gap(16.).child(words);
    if !blocked {
        body = body.child(crate::shell::spinner(16., p.foreground));
    } else if !agent && !expired {
        let title = if late { "Try again" } else { "Retry update" };
        let off = status["retry_pending"] == true || s.owner.busy("startup");
        body = body.child(
            row()
                .w_full()
                .justify_end()
                .child(go(k, title, off, retry_startup).key("startup-retry")),
        );
    }
    page(p).child(body)
}

fn recover(s: &mut Desktop) {
    s.own(
        "recover-backup",
        "recover_backup",
        json!({}),
        |s, reply| match reply {
            Ok(status) if status["recoveryRequired"] != true => open(s),
            Ok(_) => s.owner.fail(
                "recover-backup",
                "Catalyst couldn’t finish recovering. Close any open agent chats and try again.",
            ),
            Err(_) => s.owner.fail(
                "recover-backup",
                "Recovery is unavailable while another Catalyst operation is in progress.",
            ),
        },
    );
}
