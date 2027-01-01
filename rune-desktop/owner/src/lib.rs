//! Setting Catalyst up and looking after it: the shipping source for setup,
//! sign-in, pause and resume, the engine, agents' programs, backups, updates,
//! notifications, feedback and removal, compiled from its own files for a
//! window that is not a webview.
//!
//! Only the owner of a setup may use this. A window that is a guest of the
//! Catalyst app never creates an [`Owner`], and one that lost its standing
//! is refused at every entry point. The one exception is [`StoreReader`]: it
//! only reads what the CLI keeps ready, which a guest may read too.
extern crate self as tauri;
extern crate self as tauri_plugin_dialog;
extern crate self as tauri_plugin_global_shortcut;
extern crate self as tauri_plugin_notification;
extern crate self as tauri_plugin_opener;
extern crate self as tauri_plugin_updater;
pub use rune_workspace_command::command;

mod commands;
mod last_list;
mod plugins;
mod shell;
pub use commands::{Feedback, Owner, COMMANDS};
pub use last_list::{home_store, last_list};
pub use plugins::{
    dialog::{DialogExt, MessageDialogButtons, MessageDialogKind},
    global_shortcut::{GlobalShortcutExt, ShortcutState},
    notification::{NotificationExt, PermissionState},
    opener::OpenerExt,
    updater::{Update, UpdaterExt},
};
pub use reqwest::Url;
pub use shell::{
    async_runtime, ipc, is_dev, AppHandle, Emitter, Error, FileRequest, Manager, Message, Result,
    Signal, State, WebviewWindow,
};
pub use store::{cached_read, StoreRead, StoreReader};

/// A later start of this app after an update, which does not resume checks.
pub const AUTOMATED_RELAUNCH_FLAG: &str = "--automated-relaunch";
pub(crate) const AUTOMATED_RELAUNCH_CODE: i32 = 75;

macro_rules! shared {
    ($($(#[$attr:meta])* $name:ident = $file:literal;)+) => {
        $(#[rustfmt::skip]
        #[allow(dead_code, unused_imports)]
        $(#[$attr])*
        #[path = $file]
        mod $name;)+
    };
}
shared! {
    admin = "../../../desktop/src-tauri/src/admin.rs";
    analytics = "../../../desktop/src-tauri/src/analytics.rs";
    approval = "../../../desktop/src-tauri/src/approval.rs";
    argv = "../../../desktop/src-tauri/src/argv.rs";
    backup = "../../../desktop/src-tauri/src/backup.rs";
    cli = "../../../desktop/src-tauri/src/cli.rs";
    export = "../../../desktop/src-tauri/src/export/mod.rs";
    feedback = "../../../desktop/src-tauri/src/feedback.rs";
    feedback_capture = "../../../desktop/src-tauri/src/feedback_capture.rs";
    install = "../../../desktop/src-tauri/src/install.rs";
    net = "../../../desktop/src-tauri/src/net.rs";
    no_console = "../../../desktop/src-tauri/src/no_console.rs";
    notify = "../../../desktop/src-tauri/src/notify.rs";
    protection = "../../../desktop/src-tauri/src/protection.rs";
    provider_session = "../../../desktop/src-tauri/src/provider_session.rs";
    runtime_job = "../../../desktop/src-tauri/src/runtime_job.rs";
    setup = "../../../desktop/src-tauri/src/setup.rs";
    #[cfg(windows)]
    setup_job = "../../../desktop/src-tauri/src/setup_job.rs";
    startup_upgrade = "../../../desktop/src-tauri/src/startup_upgrade.rs";
    store = "../../../desktop/src-tauri/src/store.rs";
    #[cfg(windows)]
    uninstaller = "../../../desktop/src-tauri/src/uninstaller.rs";
}
include!(concat!(env!("OUT_DIR"), "/shared.rs"));

/// The menu bar item, as far as the shared source steers it.
mod tray {
    use crate::{AppHandle, Signal};
    use serde_json::Value;

    pub const MAIN_WINDOW: &str = "main";

    pub(crate) fn agent_name(provider: &str) -> String {
        match provider {
            "claude-code" => "Claude Code",
            "codex" => "Codex",
            "muse" => "Muse Code",
            other => other,
        }
        .to_owned()
    }
    pub fn restart_agents(status: &Value) -> Vec<String> {
        let tools = status["tools"].as_array().into_iter().flatten();
        tools
            .filter(|t| t["governed"] == true && t["hooks_state"] == "pending")
            .filter_map(|t| t["provider"].as_str())
            .map(agent_name)
            .collect()
    }
    pub fn open_main_window(app: &AppHandle) {
        app.signal(Signal::OpenWindow)
    }
    pub fn set_health(app: &AppHandle, health: &str, restart: &[String], waiting: Option<u64>) {
        app.signal(Signal::Health {
            health: health.into(),
            restart: restart.to_vec(),
            waiting,
        })
    }
    pub fn set_protection_lifecycle(app: &AppHandle, status: &crate::protection::Status) {
        app.signal(Signal::Protection(
            serde_json::to_value(status).unwrap_or_default(),
        ))
    }
}
mod app_menu {
    pub(crate) fn show_settings(app: &crate::AppHandle) {
        app.signal(crate::Signal::ShowSettings)
    }
    /// A menu command that something other than the menu chose.
    pub(crate) fn deliver_command(app: &crate::AppHandle, id: &str) {
        app.signal(crate::Signal::Command(id.into()))
    }
}
/// Live chats, which have to end before an update replaces the app.
mod workspace {
    pub struct Admission(#[allow(dead_code)] Option<Box<()>>);
    pub struct Host(pub(crate) Box<dyn Fn() -> Result<(), String> + Send + Sync>);
    impl Host {
        /// Kept until the update is in place.
        pub fn before_install(&self) -> Result<Admission, String> {
            (self.0)().map(|()| Admission(None))
        }
        pub fn installed(&self) {}
    }
}

use std::{collections::HashMap, path::PathBuf, sync::Arc};

pub struct Folders {
    /// This app's own state, never the Catalyst app's.
    pub data: PathBuf,
    /// Previews of a backup, which can be thrown away.
    pub cache: PathBuf,
    /// The confirmation helpers that were packaged with this app.
    pub resources: PathBuf,
}

/// Where releases come from. A build that cannot verify one has none, and
/// then never checks.
pub trait Updates: Send + Sync {
    /// The newest version the feeds name, if any.
    fn latest(&self, feeds: Vec<String>) -> std::result::Result<Option<String>, String>;
    /// Fetches and verifies one release, telling how far it has come.
    fn download(
        &self,
        version: &str,
        progress: &dyn Fn(usize, Option<u64>),
    ) -> std::result::Result<Vec<u8>, String>;
    /// Whether these bytes are the signed release. It is asked again right
    /// before they are installed.
    fn verify(&self, release: &[u8]) -> std::result::Result<(), String>;
    /// Replaces the app. Windows starts the release itself instead.
    fn install(&self, release: &[u8]) -> std::result::Result<(), String>;
}

/// The app around this source.
pub struct Embedding {
    pub identifier: String,
    pub version: semver::Version,
    /// What a signed release configures: update keys, analytics and feedback
    /// addresses. A development build has none of them.
    pub plugins: HashMap<String, serde_json::Value>,
    pub folders: Folders,
    pub updates: Option<Arc<dyn Updates>>,
    /// Refuses while a live chat still works, before an update is installed.
    pub before_install: Box<dyn Fn() -> std::result::Result<(), String> + Send + Sync>,
    pub signal: Box<dyn Fn(Signal) + Send + Sync>,
    /// Whether this app is the owner right now. It is asked before every
    /// command, so a screen that is out of date cannot reach one.
    pub owns: Box<dyn Fn() -> bool + Send + Sync>,
}
/// What every command answers when the setup belongs to the Catalyst app.
pub const OWNER_ONLY: &str = "Use the Catalyst app for this.";
pub use semver::Version;
