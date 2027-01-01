//! The shipping Workspace host, compiled from its own source for a window that
//! is not a webview.
//!
//! Everything that decides what an agent may do, how its process is owned and
//! what counts as delivered stays in `desktop/src-tauri/src/workspace`. This
//! crate supplies the few things that source expects from the app around it:
//! the names it uses from Tauri (`shell`), and what the installation says
//! about itself (`install`, `provider_session`, `setup`).
extern crate self as tauri;
extern crate self as tauri_plugin_dialog;
pub use rune_workspace_command::command;

mod install;
mod provider_session;
mod setup;
mod shell;
pub use shell::{AppHandle, DialogExt, Manager, WebviewWindow};

/// The window the shared source checks requests against.
mod tray {
    pub const MAIN_WINDOW: &str = "main";
}

// The shipping validator's own tests can rewrite the desktop contract file, so
// they never build here.
#[cfg(not(test))]
#[rustfmt::skip]
#[allow(dead_code)]
#[path = "../../../desktop/src-tauri/src/argv.rs"]
mod argv;
#[cfg(test)]
mod argv {
    pub struct Command {
        pub argv: Vec<String>,
    }
    pub fn validate(_: &[String]) -> Result<Command, ()> {
        Err(())
    }
    pub fn is_session_ref(_: &str) -> bool {
        false
    }
}

#[rustfmt::skip]
#[path = "../../../desktop/src-tauri/src/no_console.rs"]
mod no_console;

#[cfg(windows)]
#[rustfmt::skip]
#[path = "../../../desktop/src-tauri/src/setup_job.rs"]
mod setup_job;

#[rustfmt::skip]
#[allow(dead_code)] // The updater asks the host two more things.
#[path = "../../../desktop/src-tauri/src/workspace/mod.rs"]
mod workspace;

use serde_json::Value;
use std::{path::PathBuf, sync::Arc, time::Duration};

/// Which installation the chats belong to, and whether it may be used now.
#[derive(Clone)]
pub struct Installation {
    /// The CLI that may run now, asked again for every use. None closes every
    /// path that would start it.
    pub cli: Arc<dyn Fn() -> Option<PathBuf> + Send + Sync>,
    /// The CLI hooks and services start.
    pub stable: PathBuf,
    /// Setup is complete, and no setup, removal or recovery is under way.
    pub ready: Arc<dyn Fn() -> bool + Send + Sync>,
}

impl Installation {
    pub(crate) fn program(&self) -> Result<PathBuf, String> {
        (self.cli)().ok_or_else(|| "Setup is applying or restoring changes".into())
    }
}

/// A fresh id for one request.
pub fn request_id() -> String {
    uuid::Uuid::new_v4().to_string()
}

/// The live chats of one app window. Dropping it does not wait; `close` does.
pub struct Workspace {
    app: AppHandle,
    runtime: tokio::runtime::Runtime,
}

impl Workspace {
    pub fn new(installation: Installation) -> std::io::Result<Self> {
        let runtime = tokio::runtime::Builder::new_multi_thread()
            .worker_threads(2)
            .thread_name("workspace")
            .enable_all()
            .build()?;
        Ok(Self {
            app: AppHandle::new(installation),
            runtime,
        })
    }

    /// Sends one request in the shipping wire format and hands back its reply.
    /// `folder` answers a request to pick a project: the caller shows the
    /// system's own folder window first.
    pub fn call(
        &self,
        request: Value,
        folder: Option<PathBuf>,
        done: impl FnOnce(Value) + Send + 'static,
    ) {
        let window = WebviewWindow::new(self.app.clone(), folder);
        self.runtime.spawn(async move {
            let reply = workspace::workspace_session(window, request).await;
            done(serde_json::to_value(reply).unwrap_or_default());
        });
    }

    /// Whether the Workspace can run this agent as it is installed.
    pub fn support(&self, provider: String, done: impl FnOnce(Option<Value>) + Send + 'static) {
        let app = self.app.clone();
        self.runtime.spawn(async move {
            done(workspace::workspace_agent_support(app, provider).await.ok());
        });
    }

    /// Refuses while a chat is open, which an update would cut off.
    pub fn may_update(&self) -> Result<(), String> {
        use tauri::Manager;
        self.app
            .state::<workspace::Host>()
            .before_install()
            .map(drop)
    }

    /// Refuses new requests, then ends every agent these chats started. Never
    /// call it from one of the callbacks.
    pub fn close(self) {
        self.runtime.block_on(workspace::shutdown(&self.app));
        self.runtime.shutdown_timeout(Duration::from_secs(3));
    }
}
