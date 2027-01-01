//! Software Update: the offer, then the download and the install. Install and
//! relaunch shows only when the install could not start by itself. The host
//! moves it along. Idle shows nothing.
use super::Deed;
use crate::{Desktop, owner::label, setup::bundled_row::error, theme::Palette};
use rune::{El, col, el, row};
use rune_kit::{Button, ButtonVariant, Kit};
use serde_json::{Value, json};

/// Check for Updates… in a menu.
pub(crate) fn check(s: &mut Desktop) {
    if s.owner.updates() {
        s.owner.update_asked = phase(s) == "idle";
        s.owner.tell(Deed::CheckForUpdates)
    }
}
fn phase(s: &Desktop) -> &str {
    s.owner.update["phase"].as_str().unwrap_or("idle")
}
/// Going on is the default where there is something to go on with.
pub(super) fn first(s: &Desktop) -> &'static str {
    match phase(s) {
        "up_to_date" | "available" | "ready" | "failed" => "update-next",
        _ => "update-close",
    }
}
pub(super) fn open(s: &Desktop) -> bool {
    phase(s) != "idle" || s.owner.update_asked
}
fn act(s: &mut Desktop, command: &str, args: Value) {
    s.own("update", command, args, |_, _| {})
}
fn close(s: &mut Desktop) {
    s.owner.update_asked = false;
    act(s, "update_close", json!({}))
}
fn answer(s: &mut Desktop, choice: &str) {
    act(s, "update_choose", json!({"choice":choice}))
}
/// Escape on the offer is Cancel. The other steps wait for a button.
fn escape(s: &mut Desktop) {
    if phase(s) == "available" {
        answer(s, "later")
    }
}

fn megabytes(bytes: &Value) -> String {
    format!("{:.1} MB", bytes.as_f64().unwrap_or_default() / 1e6)
}
fn bar(share: Option<f32>, p: Palette) -> El {
    let track = row()
        .w_full()
        .h(8.)
        .radius(4.)
        .my(12.)
        .clip_rounded(4.)
        .fill(p.primary.alpha(0.2))
        .role("progressbar")
        .label("Software update");
    match share {
        Some(share) => track
            .range_value(share.into(), 0., 1.)
            .child(el().w_frac(share).h(8.).fill(p.primary)),
        None => track,
    }
}

pub(super) fn dialog(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    if !open(s) {
        return None;
    }
    let doc = &s.owner.update;
    let word = |name: &str| doc[name].as_str().unwrap_or_default().to_owned();
    let version = word("version");
    let say = |words: String| label(words, 14., 400., p.secondary_text).wrap();
    let quiet = |title: &str, key: &str, press: fn(&mut Desktop)| {
        crate::theme::dialog_button(k, title, |b| b.on_press(press)).key(key.to_owned())
    };
    let strong = |title: &str, press: fn(&mut Desktop)| {
        Button::new(title)
            .variant(ButtonVariant::Contrast)
            .on_press(press)
            .build(k)
            .autofocus()
            .key("update-next")
    };
    let cancel = || quiet("Cancel", "update-close", close);
    let ends = row().w_full().gap(8.).justify_end();
    let (title, body, buttons) = match phase(s) {
        "up_to_date" => (
            "Catalyst is up to date".to_owned(),
            vec![label(
                format!("Version {}", word("current")),
                12.,
                400.,
                p.muted,
            )],
            ends.child(strong("OK", close)),
        ),
        "available" => (
            "A new version of Catalyst is available".into(),
            vec![say(format!(
                "Catalyst {version} is available. You have version {}. Do you want to install the new update?",
                word("current")
            ))],
            row()
                .w_full()
                .gap(8.)
                .child(quiet("Skip this version", "update-skip", |s| {
                    answer(s, "skip")
                }))
                .child(el().grow(1.))
                .child(quiet("Cancel", "update-later", |s| answer(s, "later")))
                .child(strong("Update now", |s| answer(s, "install"))),
        ),
        "downloading" => {
            let (got, total) = (&doc["downloaded"], &doc["total"]);
            let share = total.as_f64().filter(|total| *total > 0.);
            let share = share.map(|t| (got.as_f64().unwrap_or_default() / t).min(1.) as f32);
            let words = if share.is_some() {
                format!("{} of {}", megabytes(got), megabytes(total))
            } else {
                megabytes(got)
            };
            (
                format!("Downloading Catalyst {version}…"),
                vec![bar(share, p), label(words, 12., 400., p.secondary_text)],
                ends.child(cancel()),
            )
        }
        "ready" => (
            "Ready to install".into(),
            vec![
                bar(Some(1.), p),
                say(format!(
                    "Catalyst {version} has downloaded. Install it now and Catalyst will restart."
                )),
            ]
            .into_iter()
            .chain(doc["reason"].as_str().map(|why| say(why.to_owned())))
            .collect(),
            ends.child(cancel())
                .child(strong("Install and relaunch", |s| {
                    act(s, "update_install", json!({}))
                })),
        ),
        "installing" => (
            format!("Installing Catalyst {version}…"),
            vec![
                bar(None, p),
                say("Catalyst will relaunch when it is done.".into()),
            ],
            ends,
        ),
        "failed" => (
            "Couldn’t update Catalyst".into(),
            vec![say(word("message"))],
            ends.child(strong("OK", close)),
        ),
        _ => (
            "Checking for updates…".into(),
            Vec::new(),
            ends.child(cancel()),
        ),
    };
    let head = row()
        .w_full()
        .gap(16.)
        .items_center()
        .child(crate::app_menu::app_icon(48., p))
        .child(
            col()
                .grow(1.)
                .shrink()
                .min_w(0.)
                .gap(4.)
                .child(crate::shell::heading(&title, p).role("heading").wrap())
                .children(body),
        );
    let mut card = col()
        .key("update-dialog")
        .role("dialog")
        .label("Software update")
        .modal(true, escape)
        .modal_click_outside(false)
        .w_full()
        .max_w(480.)
        .padding(25.)
        .gap(20.)
        .radius(16.)
        .fill(p.card)
        .border(1., p.border)
        .child(head);
    if let Some(why) = s.owner.error("update") {
        card = card.child(error("", why, p, k));
    }
    Some(crate::shell::dialog_layer(card.child(buttons), p))
}
