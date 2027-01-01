//! Changes from Resources, Storage and Vault. One runs at a time on a page,
//! and the page reads its status again after each, whatever the answer was.
use super::*;

const CHANGE: &str = "machine";

/// A change the developer confirms before it is sent.
#[derive(Clone)]
pub(super) struct Ask {
    pub title: String,
    pub body: Vec<String>,
    pub confirm: &'static str,
    pub destructive: bool,
    pub args: Vec<String>,
}

pub(super) fn words(args: &[&str]) -> Vec<String> {
    args.iter().map(|arg| (*arg).to_owned()).collect()
}

pub(super) fn send(s: &mut Desktop, args: &[String]) {
    let page = s.nav.current();
    let args: Vec<&str> = args.iter().map(String::as_str).collect();
    s.change(CHANGE, &args, None, move |s, _| {
        if s.nav.current() == page {
            s.machine.ask = None;
            s.reload();
        }
    });
}

/// What a storage action is called, and what it does.
pub(super) fn storage_words(action: &str) -> Option<(&'static str, &'static str)> {
    Some(match action {
        "keep" => ("Keep files", "Leave this session’s files in place."),
        "finish" => (
            "Mark chat finished",
            "Mark this chat as finished. Your agent keeps running.",
        ),
        "release" => (
            "Move temporary files to trash",
            "Move verified temporary files to the trash. They still use disk space until removed.",
        ),
        "retry" => (
            "Retry",
            "Try moving these files to the trash again. They still use disk space until removed.",
        ),
        "restore" => (
            "Restore",
            "Put this item back at its original location. Existing files stay in place.",
        ),
        "empty" => (
            "Delete permanently",
            "This item will be deleted permanently. You can’t restore it afterward.",
        ),
        _ => return None,
    })
}

/// The CLI's own description of exactly the action that was asked for.
fn describes(doc: &Value, action: &str, key: &str) -> bool {
    let paths = |name: &str| {
        doc[name]
            .as_array()
            .is_some_and(|all| all.iter().all(Value::is_string))
    };
    doc["action"] == action
        && doc["key"] == key
        && doc["token"].as_str().is_some_and(|token| {
            token.len() == 64
                && token
                    .bytes()
                    .all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
        })
        && doc["bytes"].is_u64()
        && paths("paths")
        && paths("excluded")
}

pub(super) fn review_storage(s: &mut Desktop, action: &'static str, key: &str) {
    s.machine.notice = None;
    let id = key.to_owned();
    let args = ["storage", "preview", action, key];
    s.change(CHANGE, &args, None, move |s, answer| {
        let Ok(doc) = answer else { return };
        if s.nav.current() != Section::Storage {
            return;
        }
        if describes(&doc, action, &id) {
            s.machine.preview = Some(doc);
        } else {
            s.changes.distrust(
                CHANGE,
                "Could not verify this preview. Refresh Storage and try again.",
            );
        }
    });
}

pub(super) fn apply_storage(s: &mut Desktop) {
    let Some(preview) = s.machine.preview.clone() else {
        return;
    };
    let [action, key, token] = ["action", "key", "token"].map(|name| field(&preview, name));
    let args = ["storage", "apply", action, key, token];
    let asked = [action, key, token].map(str::to_owned);
    s.machine.notice = None;
    s.change(CHANGE, &args, None, move |s, answer| {
        if s.nav.current() != Section::Storage {
            return;
        }
        s.machine.preview = None;
        if let Ok(doc) = answer {
            let [action, key, token] = &asked;
            if describes(&doc, action, key) && doc["token"] == token.as_str() {
                let name = storage_words(action).map_or("The change", |words| words.0);
                s.machine.notice = Some(format!("{name} completed."));
            } else {
                s.changes.distrust(
                    CHANGE,
                    "Could not confirm the change. Check Storage before trying again.",
                );
            }
        }
        s.reload();
    });
}

pub(super) fn configure_storage(s: &mut Desktop, flag: &str, value: &str) {
    s.machine.notice = None;
    let args = ["storage", "config", flag, value];
    s.change(CHANGE, &args, None, |s, answer| {
        if s.nav.current() != Section::Storage {
            return;
        }
        s.machine.ask = None;
        if answer.is_ok_and(|doc| !doc["cleanup"].is_boolean() || !doc["retention_days"].is_u64()) {
            s.changes
                .distrust(CHANGE, "The setting could not be confirmed.");
        }
        s.reload();
    });
}

impl<'a> Pane<'a> {
    pub(super) fn new(s: &'a Desktop, p: Palette, k: &'a Kit, size: (f32, f32)) -> Self {
        Self {
            p,
            k,
            state: &s.machine,
            writable: s.can_change(),
            guest: s.guest,
            // What is shown from before may ask nothing of anyone any more.
            busy: s.changes.busy(CHANGE)
                || ["vault", "resources", "review", "storage"]
                    .iter()
                    .any(|n| s.shown.unread(n)),
            windows: s.windows,
            height: size.1,
            stacked: crate::shell::page_width(s, size.0) < 672.,
        }
    }

    /// A button that runs `press`, or the same button turned off where this
    /// window cannot change anything.
    pub(super) fn control(
        &self,
        name: &str,
        primary: bool,
        press: impl Fn(&mut Desktop) + 'static,
    ) -> El {
        if !self.writable {
            return self.unavailable(name, primary);
        }
        if primary {
            let (words, font) = (name.to_owned(), self.k.ty.ui_medium);
            return Button::new(name.to_owned())
                .control_size(ControlSize::Small)
                .variant(ButtonVariant::Contrast)
                .label_with(move |_, ink| text(words).font(font).color(ink))
                .disabled(self.busy)
                .on_press(press)
                .build(self.k);
        }
        crate::theme::secondary_button(self.k, name, |b| b.disabled(self.busy).on_press(press))
    }

    pub(super) fn act(&self, name: &str, primary: bool, args: &[&str]) -> El {
        let args = words(args);
        if self.guest && crate::runtime::guest::owner_only(&args) {
            return self.unavailable(name, primary);
        }
        self.control(name, primary, move |s| {
            s.machine.more = None;
            send(s, &args)
        })
    }

    /// A setting with a few choices. Its menu opens over the page.
    pub(super) fn choice(
        &self,
        name: &'static str,
        choices: Vec<(u64, String)>,
        value: u64,
        layers: &mut Vec<El>,
        pick: impl Fn(&mut Desktop, u64) + Clone + 'static,
    ) -> El {
        let shown = choices
            .iter()
            .find(|(id, _)| *id == value)
            .map_or_else(|| value.to_string(), |(_, label)| label.clone());
        let width = choices
            .iter()
            .map(|(_, label)| rune::text::measure(label, &[], self.k.ty.ui, None).0)
            .fold(0., f32::max)
            + 50.;
        let options: Vec<_> = choices.iter().map(|(_, label)| label.clone()).collect();
        let select = rune_kit::Select::new(name, &options)
            .appearance(rune_kit::SelectAppearance::Field)
            .label(name)
            .width(width)
            .current(Some(&shown))
            .disabled(!self.writable || self.busy)
            .open(self.state.picker == Some(name))
            .on_toggle(move |s: &mut Desktop| {
                s.machine.picker = (s.machine.picker != Some(name)).then_some(name)
            })
            .on_close(|s: &mut Desktop| s.machine.picker = None)
            .on_choose(move |s: &mut Desktop, choice, _| {
                s.machine.picker = None;
                if let Some((id, _)) = choices.iter().find(|(_, label)| label == choice)
                    && *id != value
                {
                    pick(s, *id)
                }
            })
            .build(&crate::theme::form_fields(self.k, self.p), layers);
        let field = crate::theme::form_select(select, self.k).w(width);
        if self.writable {
            field
        } else {
            field.help(READ_ONLY)
        }
    }

    pub(super) fn ask(&self, name: &str, ask: Ask) -> El {
        self.control(name, false, move |s| s.machine.ask = Some(ask.clone()))
    }
}

pub(super) fn running(s: &Desktop) -> bool {
    s.changes.busy(CHANGE)
}

/// Why the last change on this page did not happen.
pub(super) fn error(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let failure = s.changes.error(CHANGE)?;
    Some(crate::shell::error_note(
        crate::changes::in_app_words(failure.text()),
        p,
        k,
    ))
}

pub(crate) fn overlay(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    if let Some(form) = account::drawer(s, p, k) {
        return Some(form);
    }
    let ask = s.machine.ask.as_ref()?;
    let busy = s.changes.busy(CHANGE);
    let mut body = col().w_full().px(25.).pt(16.).gap(16.);
    for line in &ask.body {
        body = body.child(
            text(line.clone())
                .font(TextStyle::new(14., 400.).lh(20.))
                .color(p.secondary_text)
                .wrap(),
        );
    }
    // A running change cannot be called back, so the dialog waits for it.
    let close = move |s: &mut Desktop| {
        if !busy {
            s.machine.ask = None
        }
    };
    let args = ask.args.clone();
    let mut confirm = Button::new(ask.confirm)
        .variant(ButtonVariant::Contrast)
        .disabled(busy)
        .on_press(move |s: &mut Desktop| send(s, &args))
        .build(k)
        .h(36.)
        .px(16.);
    if ask.destructive {
        confirm = confirm.fill(crate::theme::destructive_fill(k, p));
    }
    let buttons = row()
        .w_full()
        .px(25.)
        .pt(20.)
        .pb(25.)
        .gap(8.)
        .justify_end()
        .child(
            crate::theme::dialog_button(k, "Cancel", |b| b.disabled(busy).on_press(close))
                .key("machine-cancel"),
        )
        .child(confirm.key("machine-confirm"));
    Some(crate::shell::modal(
        "machine-ask",
        ask.title.clone(),
        512.,
        close,
        body,
        buttons,
        p,
    ))
}
