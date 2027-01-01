//! Opening an agent in Terminal, in a project the developer picks. Only a
//! build that cannot run live chats offers it.
use super::label;
use crate::{Desktop, theme::Palette};
use rune::{El, Tx, col, row};
use rune_kit::{Button, ButtonVariant, ControlSize, Kit};
use serde_json::json;

const KEY: &str = "open-agent";
const DEVICE: &str = if cfg!(windows) { "PC" } else { "Mac" };

/// The last attempt: the agent and the folder it was for.
#[derive(Clone, Default)]
pub(crate) struct Opening {
    provider: String,
    folder: Option<String>,
    downloading: bool,
}
#[derive(Clone, Copy, PartialEq, Eq)]
enum Failure {
    Request,
    Folder,
    Setup,
    Changed,
    Terminal,
    Other,
}
fn failure(message: &str) -> Failure {
    let says = |words: &[&str]| words.iter().any(|word| message.contains(word));
    match message {
        "Invalid coding session request." => Failure::Request,
        "Choose an existing workspace folder." => Failure::Folder,
        "Finish setup before opening a coding session." => Failure::Setup,
        "Terminal could not open the coding session." => Failure::Terminal,
        _ if says(&[
            "did not match the requested provider and surface",
            "not verified",
            "isn’t verified",
            "not signed",
        ]) =>
        {
            Failure::Changed
        }
        _ => Failure::Other,
    }
}
impl Failure {
    fn code(self) -> &'static str {
        match self {
            Self::Request => "open-agent-rejected",
            Self::Folder => "open-agent-folder-missing",
            Self::Setup => "open-agent-setup-busy",
            Self::Changed => "open-agent-unverified",
            Self::Terminal => "open-agent-terminal",
            Self::Other => "open-agent-failed",
        }
    }
}

pub(crate) fn offered(s: &Desktop) -> bool {
    s.owner.connected() && crate::workspace::live_unavailable(s)
}

/// Asks for a project folder, then opens the agent there.
pub(crate) fn choose(s: &mut Desktop, provider: &str, tx: &mut Tx) {
    if s.owner.busy(KEY) {
        return;
    }
    let provider = provider.to_owned();
    let options = rune::FileDialogOptions {
        title: format!("Open {} in a project", crate::pages::provider(&provider)),
        ..rune::FileDialogOptions::new().add_to_recent(false)
    };
    tx.open_folder(options, move |s: &mut Desktop, chosen, _| {
        if let Ok(Some(folder)) = chosen {
            open(s, provider, folder.to_string_lossy().into_owned())
        }
    });
}
pub(super) fn open(s: &mut Desktop, provider: String, folder: String) {
    let args = json!({"provider":provider,"workspace":folder,"external":false});
    s.owner.opening = Opening {
        provider,
        folder: Some(folder),
        downloading: false,
    };
    s.own(KEY, "launch_bundled_agent", args, |_, _| {});
}

/// Why it did not open, what to do, and the details for a report.
pub(super) fn explained(s: &Desktop) -> Option<(String, String, String)> {
    let message = s.owner.error(KEY)?;
    let last = &s.owner.opening;
    let name = crate::pages::provider(&last.provider);
    let kind = failure(message);
    let folder = last.folder.as_deref();
    let place = folder
        .and_then(|f| f.split(['/', '\\']).rfind(|part| !part.is_empty()))
        .unwrap_or("your project");
    let (why, todo) = match kind {
        Failure::Request => (
            format!("Catalyst asked to open {name} in {place}, and the request was turned down before anything started. This is a problem in Catalyst, not something you did, and nothing in your project changed."),
            "Try again. If it happens again, copy the details below and send them to us, so we can fix it.".to_owned(),
        ),
        Failure::Folder => (
            format!("Catalyst couldn’t find {}. It may have been moved, renamed or deleted, or it’s on a drive that isn’t connected.", folder.unwrap_or("the folder you chose")),
            "Choose the folder again, or another one.".into(),
        ),
        Failure::Setup => (
            "Catalyst can’t open agents while it is still setting up, or while it is being removed.".into(),
            "Wait a few seconds, then try again. If it keeps happening, open Protection › Diagnostics.".into(),
        ),
        Failure::Changed => (
            format!("{name} on this {DEVICE} isn’t the copy Catalyst checked during setup. It may have been updated, moved or replaced. Catalyst only opens a copy it can check."),
            format!("Download Catalyst’s verified copy of {name}, then open it again."),
        ),
        Failure::Terminal => (
            format!("Catalyst opens {name} in Terminal, and Terminal didn’t start the session. macOS may have asked whether Catalyst can use Terminal, or Terminal may be busy."),
            "Try again. If macOS asks whether Catalyst can control Terminal, allow it.".into(),
        ),
        Failure::Other => (
            format!("Catalyst tried to open {name} in {place}, and it didn’t start."),
            "Try again. If it happens again, copy the details below and send them to us, so we can fix it.".into(),
        ),
    };
    let mut details = format!("Error: {}\nAgent: {}", kind.code(), last.provider);
    if let Some(folder) = folder {
        details.push_str(&format!("\nFolder: {folder}"));
    }
    details.push_str(&format!("\nMessage: {message}"));
    Some((why, todo, details))
}

/// The button, and what to do when the agent did not open.
pub(crate) fn view(s: &Desktop, provider: &str, large: bool, p: Palette, k: &Kit) -> El {
    let name = crate::pages::provider(provider);
    let id = provider.to_owned();
    let busy = s.owner.busy(KEY);
    let button = Button::new(format!("Open {name}"))
        .variant(ButtonVariant::Contrast)
        .control_size(if large {
            ControlSize::Large
        } else {
            ControlSize::Small
        })
        .disabled(busy)
        .on_press_tx(move |s: &mut Desktop, tx| choose(s, &id, tx))
        .build(k)
        .key("open-in-terminal");
    let mut all = col().w_full().gap(12.).items_start().child(button);
    let last = &s.owner.opening;
    if last.provider != provider {
        return all;
    }
    if last.downloading {
        let words = format!(
            "Downloading Catalyst’s checked copy of {name}. Open it again when it finishes. You can follow progress in Settings › {name}."
        );
        return all.child(label(words, 12., 400., p.muted).wrap().role("status"));
    }
    let Some(message) = s.owner.error(KEY) else {
        return all;
    };
    let kind = failure(message);
    let said = match kind {
        Failure::Request => format!(
            "Something went wrong on our side, so {name} didn’t start. Nothing in your project changed."
        ),
        Failure::Folder => {
            "The folder you chose isn’t there any more. It may have been moved or deleted.".into()
        }
        Failure::Setup => "Catalyst is still finishing setup. Try again in a few seconds.".into(),
        Failure::Changed => format!(
            "{name} on this {DEVICE} has changed since setup, so Catalyst can’t check it. Use Catalyst’s verified copy instead."
        ),
        Failure::Terminal => format!(
            "Terminal didn’t open, so {name} couldn’t start. Check that Terminal can run, then try again."
        ),
        Failure::Other => format!("{name} didn’t start. Nothing in your project changed."),
    };
    let strong = |title: &str| {
        Button::new(title)
            .variant(ButtonVariant::Contrast)
            .control_size(ControlSize::Small)
            .disabled(busy)
    };
    let mut buttons = row().gap(10.).items_center().flex_wrap();
    let id = provider.to_owned();
    buttons = match kind {
        Failure::Changed => buttons.child(
            strong("Download verified copy")
                .on_press(move |s: &mut Desktop| {
                    crate::setup::accounts::download(s, &id);
                    s.owner.forget(KEY);
                    s.owner.opening.downloading = true
                })
                .build(k)
                .key("open-download"),
        ),
        Failure::Folder => buttons.child(
            strong("Choose another folder")
                .on_press_tx(move |s: &mut Desktop, tx| choose(s, &id, tx))
                .build(k)
                .key("open-another"),
        ),
        _ => buttons.child(
            strong("Try again")
                .on_press(|s: &mut Desktop| {
                    let last = s.owner.opening.clone();
                    if let Some(folder) = last.folder {
                        open(s, last.provider, folder)
                    }
                })
                .build(k)
                .key("open-again"),
        ),
    };
    if kind == Failure::Request {
        let id = provider.to_owned();
        buttons = buttons.child(crate::theme::secondary_button(
            k,
            "Choose another folder",
            |b| b.on_press_tx(move |s: &mut Desktop, tx| choose(s, &id, tx)),
        ));
    }
    let buttons = buttons.child(super::explain::link(
        super::explain::Question::Opening,
        p,
        k,
    ));
    let note = col()
        .w_full()
        .gap(10.)
        .padding(17.)
        .radius(12.)
        .fill(p.warning_surface)
        .border(1., p.warning.border)
        .child(crate::pages::alert_title(
            &format!("Couldn’t open {name}"),
            p,
        ))
        .child(label(said, 14., 400., p.secondary_text).wrap())
        .child(buttons);
    all = all.child(note);
    all
}
