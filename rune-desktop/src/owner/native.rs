//! The host itself, and the system panels it needs from this window.
use super::{Deed, Done, Heard, Host, signal};
use crate::{Desktop, identity, runtime::guest};
use rune::Tx;
use rune_owner::{Embedding, Folders, Message, Owner, Version};
use serde_json::Value;
use std::sync::{Arc, Mutex};

/// Work for the window, from whichever thread found it.
pub(crate) type Work = Box<dyn FnOnce(&mut Desktop, &mut Tx) + Send>;
type Deliver = Arc<dyn Fn(Work) + Send + Sync>;
type Slot = Arc<Mutex<Option<Arc<Native>>>>;

/// Starts the host once this app is known to be the owner.
pub(crate) struct Hosting {
    deliver: Deliver,
    deliberate: bool,
    slot: Slot,
    may_update: MayUpdate,
}
/// Refuses, in words, while a chat would be cut off by an update.
type MayUpdate = Box<dyn Fn() -> Result<(), String> + Send + Sync>;

/// Lets running work end safely once the window loop is over.
pub(crate) struct Closer(Slot);
impl Closer {
    pub fn close(self) {
        let host = self.0.lock().ok().and_then(|mut slot| slot.take());
        if let Some(host) = host {
            host.owner.shutdown()
        }
    }
}

impl Hosting {
    /// `deliberate` is false for a start in the background.
    pub fn new(
        handle: rune::AppHandle<Desktop>,
        deliberate: bool,
        chats: crate::workspace::live::Closer,
    ) -> Self {
        let deliver = move |work: Work| {
            handle.update(move |s, tx| work(s, tx));
        };
        Self {
            may_update: Box::new(move || chats.may_update()),
            ..Self::with(Arc::new(deliver), deliberate)
        }
    }
    pub(super) fn with(deliver: Deliver, deliberate: bool) -> Self {
        Self {
            deliver,
            deliberate,
            slot: Slot::default(),
            may_update: Box::new(|| Ok(())),
        }
    }
    pub fn closer(&self) -> Closer {
        Closer(self.slot.clone())
    }
    pub(super) fn start(self) -> Option<Arc<dyn Host>> {
        let teller = self.deliver.clone();
        let mut embedding = embedding(Box::new(move |what| {
            teller(Box::new(move |s, tx| signal(s, what, tx)))
        }))?;
        embedding.owns = Box::new(guest::owns);
        embedding.before_install = self.may_update;
        let owner = Arc::new(Owner::new(embedding));
        let host = Arc::new(Native {
            owner,
            deliver: self.deliver,
            deliberate: self.deliberate,
        });
        *self.slot.lock().ok()? = Some(host.clone());
        Some(host)
    }
}

/// This app, as the shared source sees it.
pub(crate) fn embedding(
    signal: Box<dyn Fn(rune_owner::Signal) + Send + Sync>,
) -> Option<Embedding> {
    let data = crate::preferences::directory()?;
    let program = std::env::current_exe().ok()?;
    let beside = program.parent()?;
    let resources = if cfg!(target_os = "macos") {
        beside.parent()?.join("Resources")
    } else {
        beside.to_owned()
    };
    Some(Embedding {
        identifier: identity::BUNDLE_ID.into(),
        version: Version::parse(identity::VERSION).ok()?,
        // Without an address it never looks for updates and sends neither
        // usage reports nor feedback.
        plugins: identity::plugins().into_iter().collect(),
        folders: Folders {
            cache: data.join("previews"),
            data,
            resources,
        },
        updates: identity::plugins()
            .get("updater")
            .and_then(rune_releases::Releases::new)
            .map(|releases| Arc::new(releases) as Arc<dyn rune_owner::Updates>),
        before_install: Box::new(|| Ok(())),
        signal,
        owns: Box::new(|| false),
    })
}

struct Native {
    owner: Arc<Owner>,
    deliver: Deliver,
    deliberate: bool,
}
impl Host for Native {
    fn call(&self, command: &str, args: Value, heard: Option<Heard>, done: Done) {
        let deliver = self.deliver.clone();
        let told = heard.map(|heard| {
            let deliver = deliver.clone();
            Arc::new(move |message| {
                let heard = heard.clone();
                deliver(Box::new(move |s, _| heard(s, message)))
            }) as Arc<dyn Fn(Value) + Send + Sync>
        });
        // Setup that is cut off has to be known as this app's own.
        if command == "finish_onboarding"
            && let Err(why) = guest::claim()
        {
            let why = why.to_string();
            return deliver(Box::new(move |s, _| done(s, Err(why))));
        }
        self.owner.call(command, args, told, move |reply| {
            deliver(Box::new(move |s, _| done(s, reply)))
        });
    }
    fn tell(&self, deed: Deed) {
        match deed {
            Deed::Start => self.owner.start(self.deliberate),
            Deed::Opened => self.owner.opened(),
            Deed::CheckForUpdates => self.owner.check_for_updates(),
            Deed::ProtectionMenu => self.owner.protection_menu(),
            Deed::WindowClosed => self.owner.window_closed(),
            Deed::Focus(focused) => self.owner.focus(focused),
            // Ending work safely may take a while.
            Deed::Leave => {
                let owner = self.owner.clone();
                std::thread::spawn(move || owner.shutdown());
            }
        }
    }
    fn updates(&self) -> bool {
        self.owner.updates()
    }
    fn finishing(&self) -> Option<&'static str> {
        self.owner.finishing()
    }
}

/// Only what the host decided to post. The developer's choice in Settings and
/// the system's own permission have both been asked by then.
pub(super) fn notify(title: &str, body: &str) {
    if !cfg!(test) {
        let id = rune_workspace_host::request_id();
        rune_notify::post(&rune_notify::Notification::new(id, title).body(body));
    }
}

/// A page of the system's own settings, which only the host asks for. Links on
/// a page go through the window, which opens nothing but secure ones.
pub(super) fn open_settings(url: &str) -> bool {
    let known = url.starts_with("x-apple.systempreferences:");
    if cfg!(target_os = "macos") && known && !cfg!(test) {
        let opened = std::process::Command::new("/usr/bin/open")
            .arg(url)
            .status();
        return opened.is_ok_and(|status| status.success());
    }
    known
}

/// A question from the host, as a system alert. No answer means no.
pub(super) fn ask(message: Message) {
    let kind = if message.warning {
        rune::MessageDialog::warning(&message.title)
    } else {
        rune::MessageDialog::info(&message.title)
    };
    let mut dialog = kind.title(&message.title).detail(&message.text);
    let choice = message.choice.is_some();
    if let Some((go, stay)) = &message.choice {
        dialog = dialog.ok_cancel(go, stay)
    }
    let answer = dialog.show();
    (message.done)(choice && answer == Some(0));
}

pub(super) fn pick(request: rune_owner::FileRequest, tx: &mut Tx) {
    let options = rune::FileDialogOptions {
        title: request.title.clone(),
        file_name: request.save.clone(),
        filters: vec![("Catalyst backup".into(), request.extensions.clone())],
        ..rune::FileDialogOptions::new().add_to_recent(false)
    };
    let done = request.done;
    if request.save.is_some() {
        tx.save_file(options, move |_: &mut Desktop, chosen, _| {
            done(chosen.ok().flatten())
        });
    } else {
        tx.open_files(options, move |_: &mut Desktop, chosen, _| {
            let first = chosen.ok().flatten().and_then(|v| v.into_iter().next());
            done(first)
        });
    }
}
