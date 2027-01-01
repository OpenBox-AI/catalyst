//! A question asked where it arises, and its answer in a dialog of its own.
use super::label;
use crate::{Desktop, theme::Palette};
use rune::{El, ScrollSpec, col, row};
use rune_kit::{Button, ButtonVariant, Kit};

const DEVICE: &str = if cfg!(windows) { "PC" } else { "Mac" };

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum Question {
    Administrator,
    Removed,
    BrowserChats,
    Opening,
}
impl Question {
    fn title(self) -> &'static str {
        match self {
            Self::Administrator => "Why does Catalyst need administrator access?",
            Self::Removed => "What else is removed?",
            Self::BrowserChats => "How does it work?",
            Self::Opening => "What happened?",
        }
    }
    fn wide(self) -> bool {
        matches!(self, Self::Administrator | Self::Opening)
    }
}

/// The question as a link. It opens a dialog, so nothing around it moves.
pub(crate) fn link(question: Question, p: Palette, k: &Kit) -> El {
    let title = question.title();
    let press = move |s: &mut Desktop| s.owner.question = Some(question);
    row().child(
        Button::new(title)
            .variant(ButtonVariant::Ghost)
            .label_with(move |font, _| rune::text(title).font(font).color(p.primary))
            .on_press(press)
            .build(k)
            .px(0.)
            .h(20.)
            .press_on_return()
            .key("explain"),
    )
}

pub(crate) fn bullet(words: impl Into<String>, p: Palette) -> El {
    row()
        .w_full()
        .items_start()
        .role("listitem")
        .child(
            row()
                .w(20.)
                .h(20.)
                .pl(6.)
                .items_center()
                .child(rune::el().size(5., 5.).radius(2.5).fill(p.muted))
                .a11y_hidden(),
        )
        .child(
            label(words, 14., 400., p.muted)
                .grow(1.)
                .shrink()
                .min_w(0.)
                .wrap(),
        )
}

pub(super) fn dialog(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let question = s.owner.question?;
    let say = |words: String| label(words, 14., 400., p.secondary_text).wrap();
    let system = if cfg!(windows) { "Windows" } else { "macOS" };
    let mut body = col().w_full().px(25.).gap(12.);
    let mut first = None;
    match question {
        Question::Administrator => {
            body = body
                .child(say("Catalyst’s checks are installed where only an administrator can change them, so an agent can’t switch them off or edit them while it works.".into()))
                .child(crate::setup::what_changes("your agents", p, k))
                .child(say(format!("{system} asks for the password once. Catalyst never sees or keeps it.")));
        }
        Question::Removed => {
            body = body.child(say(format!("Catalyst’s links to your agents, your rules, and Catalyst’s files on this {DEVICE}. Copies you exported separately stay where you saved them.")));
            let mut list = col().w_full().role("list");
            for item in [
                "Catalyst’s checks in Claude Code, Codex and Muse Code",
                "Catalyst’s background apps that count usage",
                "The network settings Catalyst changed for browser chats, if this Mac has them (asks for an administrator)",
                "All of Catalyst’s settings, sign-ins, findings and history on this Mac",
                "App preferences, saved folders, Security Check results, notifications, analytics ID and update choices",
            ] {
                list = list.child(bullet(item, p));
            }
            let note = "macOS asks for Touch ID or your password. An agent can’t answer it.";
            body = body
                .child(list)
                .child(label(note, 12., 400., p.muted).wrap());
        }
        Question::BrowserChats => {
            body = body.child(say("Catalyst routes this Mac’s web traffic through itself so it can see these chats. Nothing is sent anywhere else. To see Claude chats, set up Claude Code first; for ChatGPT, set up Codex. Some apps may bypass Catalyst. macOS asks for an administrator password, and may ask again.".into()));
        }
        Question::Opening => {
            let (why, todo, details) = super::terminal::explained(s)?;
            let shown = details.clone();
            body = body
                .child(say(why))
                .child(say(format!("What you can do: {todo}")))
                .child(
                    rune::text(shown)
                        .font(k.ty.mono)
                        .color(p.muted)
                        .wrap_anywhere()
                        .w_full()
                        .padding(12.)
                        .radius(8.)
                        .fill(p.sunken),
                );
            let title = if s.owner.copied {
                "Copied"
            } else {
                "Copy details"
            };
            first = Some(crate::theme::dialog_button(k, title, move |b| {
                b.on_press_tx(move |_: &mut Desktop, tx| {
                    tx.copy_then(details.clone(), |s: &mut Desktop, result, _| {
                        s.owner.copied = result.is_ok()
                    })
                })
            }));
        }
    }
    let close = |s: &mut Desktop| {
        s.owner.question = None;
        s.owner.copied = false
    };
    let body = col()
        .w_full()
        .min_h(0.)
        .shrink()
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .child(body);
    let done = Button::new("Done")
        .variant(ButtonVariant::Contrast)
        .on_press(close)
        .build(k)
        .key("explain-done")
        .autofocus()
        .press_on_return();
    let foot = row()
        .w_full()
        .px(25.)
        .pt(20.)
        .pb(25.)
        .gap(8.)
        .justify_end()
        .children(first)
        .child(done);
    Some(crate::shell::modal(
        "explain",
        question.title(),
        if question.wide() { 640. } else { 480. },
        close,
        body,
        foot,
        p,
    ))
}
