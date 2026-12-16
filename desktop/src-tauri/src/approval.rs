#[cfg(target_os = "macos")]
use std::process::Stdio;
use std::sync::Mutex;
use std::time::Duration;

use tokio::process::Child;

#[derive(Default)]
pub struct ApprovalService(Mutex<Option<Child>>);

#[cfg(target_os = "macos")]
pub fn start(app: &tauri::AppHandle) {
    use tauri::Manager;

    if crate::protection::blocks_approval(app) {
        return;
    }
    let Ok(resources) = app.path().resource_dir() else {
        return;
    };
    let helper = resources.join("OpenBox Approval.app/Contents/MacOS/openbox-approval");
    if !helper.is_file() {
        return;
    }
    let Ok(program) = crate::install::cli_path() else {
        return;
    };
    let state = app.state::<ApprovalService>();
    let Ok(mut guard) = state.0.lock() else {
        return;
    };
    if guard
        .as_mut()
        .is_some_and(|child| matches!(child.try_wait(), Ok(None)))
    {
        return;
    }
    let child = tokio::process::Command::new(program)
        .arg("desktop-approval")
        .arg(helper)
        .stdin(Stdio::piped())
        .stdout(Stdio::null())
        .kill_on_drop(true)
        .spawn();
    match child {
        Ok(child) => *guard = Some(child),
        Err(err) => eprintln!("OpenBox Desktop approval: {err}"),
    }
}

#[cfg(not(target_os = "macos"))]
pub fn start(_: &tauri::AppHandle) {}

pub async fn stop(app: &tauri::AppHandle) {
    use tauri::Manager;

    let state = app.state::<ApprovalService>();
    let child = state.0.lock().ok().and_then(|mut guard| guard.take());
    if let Some(mut child) = child {
        // EOF cancels an open dialog and closes the broker socket.
        drop(child.stdin.take());
        let _ = tokio::time::timeout(Duration::from_secs(3), child.wait()).await;
    }
}
