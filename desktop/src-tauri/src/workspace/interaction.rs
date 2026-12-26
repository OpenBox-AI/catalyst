//! Bind an explicit Workspace turn to its existing, live provider record.
//! No webview argument can invoke the metadata write directly.
use super::{wire::Provider, Ticket};
use std::{path::PathBuf, process::Stdio, time::Duration};

pub(super) struct Binding {
    app: tauri::AppHandle,
    provider: Provider,
    path: PathBuf,
    resumed_thread: Option<String>,
}

impl Binding {
    pub fn from_ticket(app: tauri::AppHandle, ticket: &Ticket) -> Self {
        Self {
            app,
            provider: ticket.provider,
            path: ticket.path.clone(),
            resumed_thread: ticket.profile.resume.as_ref().map(|b| b.thread.clone()),
        }
    }

    pub async fn record(&self, thread: &str) -> bool {
        let Some(kind) = interaction(self.resumed_thread.as_deref(), thread) else {
            return false;
        };
        let Ok(_operation) = crate::setup::ordinary_operation(&self.app) else {
            return false;
        };
        if !crate::setup::ready(&self.app)
            || crate::setup::active(&self.app)
            || crate::setup::cleanup_started(&self.app)
        {
            return false;
        }
        let Ok(paths) = crate::install::app_paths(&self.app) else {
            return false;
        };
        let mut command =
            tokio::process::Command::from(crate::no_console::command(paths.bundled_cli));
        command
            .args([
                "session",
                "workspace-interaction",
                "--json",
                "--provider",
                self.provider.key(),
                "--session",
                thread,
                "--project",
            ])
            .arg(&self.path)
            .args(["--interaction", kind])
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .kill_on_drop(true);
        matches!(tokio::time::timeout(Duration::from_secs(2), command.status()).await,
            Ok(Ok(status)) if status.success())
    }
}

fn interaction(resume: Option<&str>, thread: &str) -> Option<&'static str> {
    if thread.is_empty()
        || thread.starts_with('-')
        || thread.len() > 256
        || thread.chars().any(|c| c.is_control() || c.is_whitespace())
    {
        return None;
    }
    match resume {
        None => Some("launch"),
        Some(id) if id == thread => Some("adoption"),
        Some(_) => None,
    }
}

#[cfg(test)]
mod tests {
    use super::interaction;
    #[test]
    fn only_the_confirmed_thread_can_be_adopted() {
        assert_eq!(interaction(None, "thread"), Some("launch"));
        assert_eq!(interaction(Some("thread"), "thread"), Some("adoption"));
        assert_eq!(interaction(Some("thread"), "other"), None);
        for invalid in ["", "a b", "--json", "a\nb"] {
            assert_eq!(interaction(None, invalid), None);
        }
    }
}
