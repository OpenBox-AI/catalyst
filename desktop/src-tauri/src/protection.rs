use std::future::Future;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};

use serde::{Deserialize, Serialize};
use serde_json::Value;
use tauri::{AppHandle, Emitter, Manager};

pub const MENU_ID: &str = "protection-lifecycle";
const EVENT: &str = "openbox://protection-lifecycle";

pub(crate) fn supported() -> bool {
    cfg!(any(target_os = "macos", windows))
}

#[derive(Clone, Deserialize, Serialize)]
pub struct Status {
    pub phase: String,
    pub eligible: bool,
    #[serde(default)]
    pub reason: String,
    #[serde(default)]
    pub message: String,
    #[serde(default)]
    pub busy: bool,
    #[serde(default)]
    pub pending_admin: bool,
    #[serde(default)]
    pub resume_on_launch: bool,
}

impl Default for Status {
    fn default() -> Self {
        Self {
            phase: "checking".into(),
            eligible: false,
            reason: String::new(),
            message: String::new(),
            busy: false,
            pending_admin: false,
            resume_on_launch: false,
        }
    }
}

impl Status {
    pub fn menu_action(&self) -> (&'static str, bool) {
        match self.phase.as_str() {
            "active" => ("Pause Catalyst…", self.eligible && !self.busy),
            "paused" => ("Resume Catalyst", !self.busy),
            "uninstalling" => ("Removal in Progress", false),
            "pausing" | "preparing" if self.pending_admin || self.phase == "preparing" => {
                ("Retry Pause…", !self.busy)
            }
            "pausing" => ("Retry Pause", !self.busy),
            "resuming" if self.pending_admin => ("Try Resuming Again…", !self.busy),
            "resuming" | "recovery_required" => ("Retry Resume", !self.busy),
            _ => ("Pause Catalyst…", false),
        }
    }

    fn is_verified_pause(&self) -> bool {
        self.phase == "paused" && !self.pending_admin && !self.busy && self.message.is_empty()
    }

    fn resumes_on_launch(&self) -> bool {
        self.is_verified_pause() && self.resume_on_launch
    }

    fn interrupted_local_pause(&self) -> bool {
        matches!(self.phase.as_str(), "preparing" | "pausing") && !self.pending_admin
    }
}

#[derive(Default)]
struct Startup {
    initially_resumable: Option<bool>,
    foreground: bool,
    resume_consumed: bool,
}

impl Startup {
    fn observe(&mut self, status: &Status) {
        self.initially_resumable
            .get_or_insert(status.resumes_on_launch());
    }

    fn request_foreground(&mut self) {
        self.foreground = true;
    }

    fn consume_resume(&mut self) {
        self.resume_consumed = true;
    }

    fn should_resume(&self) -> bool {
        self.foreground && self.initially_resumable == Some(true) && !self.resume_consumed
    }
}

#[derive(Default)]
pub struct Lifecycle {
    status: Mutex<Status>,
    operation: tokio::sync::Mutex<()>,
    startup: Mutex<Startup>,
    closing: AtomicBool,
    closed: tokio::sync::Notify,
}

impl Lifecycle {
    fn close(&self) {
        self.closing.store(true, Ordering::SeqCst);
        self.closed.notify_waiters();
    }

    async fn wait_for_setup<T>(&self, operation: impl Future<Output = T>) -> Option<T> {
        let closed = self.closed.notified();
        if self.closing.load(Ordering::SeqCst) {
            return None;
        }
        tokio::select! {
            biased;
            _ = closed => None,
            result = operation => (!self.closing.load(Ordering::SeqCst)).then_some(result),
        }
    }

    fn begin(&self) -> Result<tokio::sync::MutexGuard<'_, ()>, String> {
        let operation = self
            .operation
            .try_lock()
            .map_err(|_| "Catalyst is busy. Try again in a moment.")?;
        if self.closing.load(Ordering::SeqCst) {
            return Err("Catalyst is quitting.".into());
        }
        Ok(operation)
    }

    fn startup_state(&self) -> std::sync::MutexGuard<'_, Startup> {
        self.startup.lock().unwrap_or_else(|e| e.into_inner())
    }
}

#[tauri::command]
pub fn protection_lifecycle_status(app: AppHandle) -> Status {
    app.state::<Lifecycle>()
        .status
        .lock()
        .unwrap_or_else(|e| e.into_inner())
        .clone()
}

fn publish(app: &AppHandle, status: Status) -> Status {
    *app.state::<Lifecycle>()
        .status
        .lock()
        .unwrap_or_else(|e| e.into_inner()) = status.clone();
    crate::tray::set_protection_lifecycle(app, &status);
    let _ = app.emit(EVENT, &status);
    status
}

const PAUSE_CANCELLED: &str = "Pause Catalyst was cancelled.";

async fn invoke(
    app: &AppHandle,
    argv: Vec<String>,
    mutating: bool,
    input: Option<String>,
) -> Result<Value, String> {
    let program = crate::install::program_for(app, &argv, true)?;
    let runner = app.state::<Arc<crate::cli::Runner>>();
    let pausing = argv.first().is_some_and(|command| command == MENU_ID)
        && argv.get(1).is_some_and(|action| is_pause(action));
    let mut response = Value::Null;
    let mut problem = None;
    let code = runner
        .run(
            &program,
            &crate::argv::Command { argv, mutating },
            input,
            |line| {
                app.state::<crate::admin::AdminPlans>().record_line(MENU_ID, &line);
                if let Ok(doc) = serde_json::from_str::<Value>(&line) {
                    match doc["event"].as_str() {
                        Some("error") if pausing && doc["code"] == "not_confirmed" => {
                            problem = Some(PAUSE_CANCELLED.into());
                        }
                        Some("error") => problem = doc["message"].as_str().map(str::to_owned),
                        Some("result") => response = doc,
                        _ => {}
                    }
                }
            },
        )
        .await
        .map_err(|e| e.to_string())?;
    if code.code != Some(0) || response["ok"] != true || response["schema_version"] != 1 {
        return Err(problem.unwrap_or_else(|| "Catalyst could not verify the operation.".into()));
    }
    Ok(response)
}

async fn command(app: &AppHandle, action: &str, input: Option<String>) -> Result<Value, String> {
    invoke(
        app,
        vec![MENU_ID.into(), action.into(), "--json".into()],
        action != "status",
        input,
    )
    .await
}

fn decode(doc: Value) -> Result<Status, String> {
    let status: Status =
        serde_json::from_value(doc).map_err(|_| "Something went wrong. Update Catalyst and try again.")?;
    match status.phase.as_str() {
        "active" | "preparing" | "pausing" | "paused" | "resuming" | "uninstalling"
        | "recovery_required" => Ok(status),
        _ => Err("Catalyst returned an unknown protection state.".into()),
    }
}

async fn read_status(app: &AppHandle) -> Status {
    match probe_status(app).await {
        Ok(status) => status,
        Err(message) => Status {
            phase: "recovery_required".into(),
            message,
            ..Status::default()
        },
    }
}

async fn probe_status(app: &AppHandle) -> Result<Status, String> {
    command(app, "status", None).await.and_then(decode)
}

async fn read_status_until(
    app: &AppHandle,
    deadline: Option<tokio::time::Instant>,
) -> Option<Status> {
    let read = read_status(app);
    if let Some(deadline) = deadline {
        if tokio::time::Instant::now() >= deadline {
            return None;
        }
        tokio::time::timeout_at(deadline, read).await.ok()
    } else {
        Some(read.await)
    }
}

fn administrator_plan(doc: &Value) -> Result<Option<&str>, String> {
    if doc["pending_admin"] != true {
        return Ok(None);
    }
    doc["plan"]
        .as_str()
        .filter(|path| !path.is_empty())
        .map(Some)
        .ok_or_else(|| "Catalyst could not prepare administrator approval.".into())
}

fn is_pause(action: &str) -> bool {
    action == "pause"
}

fn needs_windows_confirmation(action: &str, status: &Status) -> bool {
    is_pause(action) && status.eligible && matches!(status.phase.as_str(), "active" | "preparing")
}

fn windows_pause_input(confirmed: bool) -> Result<String, String> {
    confirmed
        .then(|| r#"{"confirm":true}"#.to_string())
        .ok_or_else(|| PAUSE_CANCELLED.into())
}

async fn confirm_windows_pause(app: &AppHandle) -> Result<String, String> {
    use tauri_plugin_dialog::{DialogExt, MessageDialogButtons, MessageDialogKind};

    let mut dialog = app
        .dialog()
        .message("Your agents will run without checks. Your settings, rules and history are kept.")
        .title("Pause Catalyst?")
        .kind(MessageDialogKind::Warning)
        .buttons(MessageDialogButtons::OkCancelCustom(
            "Pause Catalyst".into(),
            "Cancel".into(),
        ));
    if let Some(window) = app
        .get_webview_window(crate::tray::MAIN_WINDOW)
        .filter(|window| {
            matches!(window.is_visible(), Ok(true)) && matches!(window.is_minimized(), Ok(false))
        })
    {
        dialog = dialog.parent(&window);
    }
    let (send, receive) = tokio::sync::oneshot::channel();
    dialog.show(move |confirmed| {
        let _ = send.send(confirmed);
    });
    windows_pause_input(receive.await.unwrap_or(false))
}

const STILL_NEEDS_ADMIN: &str = "Catalyst still needs administrator approval. Retry to finish.";
const PAUSE_ROLLED_BACK: &str = "Catalyst couldn’t pause, so checks are still on.";
const PAUSE_NOT_ROLLED_BACK: &str =
    "Catalyst couldn’t pause, and couldn’t turn checks back on. Choose Resume Catalyst to fix it.";

/// Finishes a change after its administrator step (`step`: the approval and
/// `admin-finalize`) by running the change again (`rerun`). A pause whose step
/// was cancelled or failed, or that still waits on approval, is left pausing,
/// which stands every hook down, so it is rolled back through Resume (`undo`):
/// protection comes back on, or the CLI leaves the record paused for Resume to
/// finish. A failed rerun of a pause has already rolled itself back.
async fn finish_administrator_step<Rerun, Undo>(
    pause: bool,
    step: impl Future<Output = Result<(), String>>,
    rerun: impl FnOnce() -> Rerun,
    undo: impl FnOnce() -> Undo,
) -> Result<(), String>
where
    Rerun: Future<Output = Result<Value, String>>,
    Undo: Future<Output = Result<Value, String>>,
{
    let unfinished = match step.await {
        Ok(()) => match administrator_plan(&rerun().await?)? {
            None => return Ok(()),
            Some(_) => STILL_NEEDS_ADMIN.to_string(),
        },
        Err(message) => message,
    };
    if !pause {
        return Err(unfinished);
    }
    Err(match undo().await {
        Ok(doc) if matches!(administrator_plan(&doc), Ok(None)) => PAUSE_ROLLED_BACK.into(),
        Ok(_) => PAUSE_NOT_ROLLED_BACK.into(),
        Err(message) => message,
    })
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum ChangeSource {
    Interactive,
    AutomaticResume,
    InterruptedPause,
}

async fn change(
    app: &AppHandle,
    action: &str,
    source: ChangeSource,
    deadline: Option<tokio::time::Instant>,
) -> Status {
    let startup = source != ChangeSource::Interactive;
    let mut status = protection_lifecycle_status(app.clone());
    let previous = status.clone();
    status.busy = true;
    status.message = if is_pause(action) {
        "Pausing Catalyst…".into()
    } else {
        "Resuming Catalyst…".into()
    };
    publish(app, status);

    let state = app.state::<Lifecycle>();
    let wait = state.wait_for_setup(async {
        if startup {
            Ok(crate::setup::wait_exclusive_operation(app).await)
        } else {
            crate::setup::wait_interactive_exclusive_operation(app).await
        }
    });
    let operation = if let Some(deadline) = deadline {
        match tokio::time::timeout_at(deadline, wait).await {
            Ok(operation) => operation,
            Err(_) => return publish(app, previous),
        }
    } else {
        wait.await
    };
    let Some(operation) = operation else {
        return protection_lifecycle_status(app.clone());
    };
    let _exclusive = match operation.and_then(|guard| {
        crate::setup::ensure_transfer_ready(app)?;
        if !crate::setup::ready(app) {
            return Err("Finish Catalyst setup first.".into());
        }
        Ok(guard)
    }) {
        Ok(guard) => guard,
        Err(message) => {
            let mut status = protection_lifecycle_status(app.clone());
            status.busy = false;
            status.message = message;
            return publish(app, status);
        }
    };
    let result = async {
        let mut status = if startup || (cfg!(windows) && is_pause(action)) {
            let Some(status) = read_status_until(app, deadline).await else {
                return Ok(());
            };
            status
        } else {
            protection_lifecycle_status(app.clone())
        };
        match source {
            ChangeSource::AutomaticResume if !status.resumes_on_launch() => return Ok(()),
            ChangeSource::InterruptedPause if !status.interrupted_local_pause() => return Ok(()),
            _ => {}
        }
        if deadline.is_some_and(|deadline| tokio::time::Instant::now() >= deadline) {
            return Ok(());
        }
        if startup {
            app.state::<Lifecycle>().startup_state().consume_resume();
        }
        status.busy = true;
        let input = if cfg!(windows) && needs_windows_confirmation(action, &status) {
            status.message = "Confirm Pause Catalyst in the Windows dialog…".into();
            publish(app, status.clone());
            Some(confirm_windows_pause(app).await?)
        } else {
            None
        };
        status.message = if is_pause(action) {
            "Pausing Catalyst…"
        } else {
            "Resuming Catalyst…"
        }
        .into();
        publish(app, status);
        let first = command(app, action, input).await?;
        let Some(path) = administrator_plan(&first)? else {
            return Ok(());
        };
        if source == ChangeSource::InterruptedPause {
            return Ok(());
        }
        let step = async {
            crate::admin::apply_protection_plan(app, path, if is_pause(action) { "deactivate" } else { "activate" }).await?;
            invoke(
                app,
                vec![
                    "admin-finalize".into(),
                    "--plan".into(),
                    path.into(),
                    "--json".into(),
                ],
                true,
                None,
            )
            .await
            .map(drop)
        };
        finish_administrator_step(
            is_pause(action),
            step,
            || command(app, action, None),
            || command(app, "resume", None),
        )
        .await
    }
    .await;
    let Some(mut status) = read_status_until(app, deadline).await else {
        // A local operation already underway has completed. The next
        // relaunch attempt will read its result from the durable state.
        return publish(app, previous);
    };
    if let Err(message) = result {
        status.message = message;
    }
    let status = publish(app, status);
    reconcile_approval(app).await;
    status
}

async fn reconcile_approval(app: &AppHandle) {
    if blocks_approval(app) {
        crate::approval::stop(app).await;
    } else if crate::setup::ready(app) {
        crate::approval::start(app);
    }
}

#[tauri::command]
pub async fn change_protection_lifecycle(app: AppHandle, action: String) -> Result<Status, String> {
    if !supported() || !["pause", "resume"].contains(&action.as_str()) {
        return Err("Something went wrong. Update Catalyst and try again.".into());
    }
    // Closing the window can drop the IPC reply while an administrator step is running.
    tauri::async_runtime::spawn(async move {
        let state = app.state::<Lifecycle>();
        let _operation = state.begin()?;
        state.startup_state().consume_resume();
        Ok(change(&app, &action, ChangeSource::Interactive, None).await)
    })
    .await
    .map_err(|e| e.to_string())?
}

pub fn menu_action(app: &AppHandle) {
    let app = app.clone();
    tauri::async_runtime::spawn(async move {
        let state = app.state::<Lifecycle>();
        let Ok(_operation) = state.begin() else {
            return;
        };
        let status = protection_lifecycle_status(app.clone());
        let (_, enabled) = status.menu_action();
        if !enabled {
            return;
        }
        state.startup_state().consume_resume();
        let action = if ["paused", "resuming", "recovery_required"].contains(&status.phase.as_str())
        {
            "resume"
        } else {
            "pause"
        };
        let updated = change(&app, action, ChangeSource::Interactive, None).await;
        if !updated.message.is_empty() {
            crate::app_menu::show_settings(&app);
        }
    });
}

pub async fn startup(app: &AppHandle) {
    let _ = inspect(app, false, None).await;
}

pub(crate) async fn verify_on_startup(
    app: &AppHandle,
    deadline: tokio::time::Instant,
) -> Result<(), String> {
    inspect(app, true, Some(deadline)).await
}

async fn inspect(
    app: &AppHandle,
    reread: bool,
    deadline: Option<tokio::time::Instant>,
) -> Result<(), String> {
    const INTERRUPTED: &str = "Catalyst could not finish checking protection. Try again.";
    if !supported() || !crate::setup::ready(app) {
        return Ok(());
    }
    let state = app.state::<Lifecycle>();
    let lock = state.operation.lock();
    let _operation = if let Some(deadline) = deadline {
        tokio::time::timeout_at(deadline, lock)
            .await
            .map_err(|_| INTERRUPTED)?
    } else {
        lock.await
    };
    if state.closing.load(Ordering::SeqCst) {
        return Err(INTERRUPTED.into());
    }
    if !crate::setup::ready(app) {
        return Ok(());
    }
    crate::setup::ensure_transfer_ready(app)?;
    let allow_resume = deadline.is_none() && crate::startup_upgrade::workspace_ready(app);
    let (first, auto_resume) = {
        let startup = state.startup_state();
        (
            startup.initially_resumable.is_none(),
            allow_resume && startup.should_resume(),
        )
    };
    let mut recover = false;
    if first || reread || auto_resume {
        let operation = if first || auto_resume || deadline.is_some() {
            let wait = state.wait_for_setup(crate::setup::wait_ordinary_operation(app));
            let operation = if let Some(deadline) = deadline {
                tokio::time::timeout_at(deadline, wait).await.ok().flatten()
            } else {
                wait.await
            };
            operation.ok_or(INTERRUPTED)?
        } else {
            crate::setup::ordinary_operation(app)
        };
        let _workflow = operation?;
        let previous = protection_lifecycle_status(app.clone());
        let mut status = if let Some(deadline) = deadline {
            tokio::time::timeout_at(deadline, probe_status(app))
                .await
                .map_err(|_| INTERRUPTED)??
        } else {
            read_status(app).await
        };
        if !first
            && !auto_resume
            && status.phase == previous.phase
            && status.pending_admin == previous.pending_admin
            && status.message.is_empty()
        {
            status.message = previous.message;
        }
        let status = publish(app, status);
        if first {
            state.startup_state().observe(&status);
        }
        recover = (first || deadline.is_some()) && status.interrupted_local_pause();
        reconcile_approval(app).await;
    }
    if deadline.is_some_and(|deadline| tokio::time::Instant::now() >= deadline) {
        return Err(INTERRUPTED.into());
    }
    let resume = allow_resume && state.startup_state().should_resume();
    if recover || (resume && protection_lifecycle_status(app.clone()).resumes_on_launch()) {
        let source = if recover {
            ChangeSource::InterruptedPause
        } else {
            ChangeSource::AutomaticResume
        };
        let status = change(app, "resume", source, deadline).await;
        if let Some(deadline) = deadline {
            // Recovery is a protected mutation. Check the durable result once
            // it returns, including when the mutation provided a message.
            if tokio::time::Instant::now() >= deadline {
                return Err(INTERRUPTED.into());
            }
            tokio::time::timeout_at(deadline, probe_status(app))
                .await
                .map_err(|_| INTERRUPTED)??;
        }
        if state.startup_state().foreground && (!status.message.is_empty() || status.pending_admin)
        {
            crate::app_menu::show_settings(app);
        }
    }
    Ok(())
}

pub fn foreground(app: &AppHandle) {
    if !supported() {
        return;
    }
    app.state::<Lifecycle>()
        .startup_state()
        .request_foreground();
    ready_to_inspect(app);
}

pub fn window_opened(app: &AppHandle) {
    if supported() {
        let app = app.clone();
        tauri::async_runtime::spawn(async move {
            let _ = inspect(&app, true, None).await;
        });
    }
}

pub fn ready_to_inspect(app: &AppHandle) {
    if supported() {
        let app = app.clone();
        tauri::async_runtime::spawn(async move { startup(&app).await });
    }
}

pub fn invalidate(app: &AppHandle) {
    if supported() {
        if let Some(state) = app.try_state::<Lifecycle>() {
            let mut startup = state.startup_state();
            startup.initially_resumable = None;
            startup.consume_resume();
            drop(startup);
            publish(app, Status::default());
        }
    }
}

pub async fn shutdown(app: &AppHandle) {
    let state = app.state::<Lifecycle>();
    state.close();
    let _operation = state.operation.lock().await;
}

pub fn blocks_approval(app: &AppHandle) -> bool {
    cfg!(target_os = "macos")
        && app.try_state::<Lifecycle>().is_some_and(|state| {
            let status = state.status.lock().unwrap_or_else(|e| e.into_inner());
            status.phase != "active" && !(status.phase == "checking" && crate::setup::active(app))
        })
}

pub fn suspended(app: &AppHandle) -> bool {
    supported()
        && app.try_state::<Lifecycle>().is_some_and(|state| {
            let status = state.status.lock().unwrap_or_else(|e| e.into_inner());
            status.busy || status.phase != "active"
        })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn status(phase: &str) -> Status {
        Status {
            phase: phase.into(),
            eligible: true,
            ..Status::default()
        }
    }

    #[test]
    fn foreground_resumes_only_the_pause_observed_on_startup() {
        let mut quit_pause = status("paused");
        quit_pause.resume_on_launch = true;
        let mut startup = Startup::default();
        startup.request_foreground();
        assert!(!startup.should_resume());
        startup.observe(&quit_pause);
        assert!(startup.should_resume());
        assert!(startup.should_resume()); // The setup gate has not admitted Resume yet.
        startup.consume_resume();
        assert!(!startup.should_resume());

        let mut background = Startup::default();
        background.observe(&quit_pause);
        assert!(!background.should_resume());
        background.request_foreground();
        assert!(background.should_resume());

        let mut manual = Startup::default();
        manual.observe(&status("paused"));
        manual.request_foreground();
        assert!(!manual.should_resume());

        let mut already_running = Startup::default();
        already_running.observe(&status("active"));
        already_running.observe(&quit_pause);
        already_running.request_foreground();
        assert!(!already_running.should_resume());

        let mut superseded = Startup::default();
        superseded.observe(&quit_pause);
        superseded.consume_resume();
        superseded.request_foreground();
        assert!(!superseded.should_resume());
    }

    #[test]
    fn paused_record_from_an_older_helper_stays_paused() {
        let legacy = decode(serde_json::json!({"phase": "paused", "eligible": true})).unwrap();
        let mut startup = Startup::default();
        startup.observe(&legacy);
        startup.request_foreground();
        assert!(!startup.should_resume());
        assert!(legacy.is_verified_pause());
    }

    #[test]
    fn duplicate_actions_and_actions_during_shutdown_are_rejected() {
        let lifecycle = Lifecycle::default();
        let _first = lifecycle.begin().unwrap();
        assert!(lifecycle.begin().is_err());
        drop(_first);
        lifecycle.close();
        assert!(lifecycle.begin().is_err());
    }

    #[tokio::test]
    async fn shutdown_cancels_startup_wait_without_releasing_setup_lock() {
        let lifecycle = Lifecycle::default();
        let setup = tokio::sync::RwLock::new(());
        let _reader = setup.read().await;
        let mut startup = std::pin::pin!(lifecycle.wait_for_setup(setup.write()));
        assert!(
            tokio::time::timeout(std::time::Duration::ZERO, startup.as_mut())
                .await
                .is_err()
        );
        lifecycle.close();
        assert!(
            tokio::time::timeout(std::time::Duration::from_secs(1), startup)
                .await
                .unwrap()
                .is_none()
        );
    }

    #[test]
    fn removal_never_offers_or_automatically_runs_resume() {
        let state = decode(serde_json::json!({
            "phase": "uninstalling", "eligible": false, "resume_on_launch": true
        }))
        .unwrap();
        assert!(!state.menu_action().1);
        assert!(!state.resumes_on_launch());
        assert!(!state.interrupted_local_pause());
    }

    #[test]
    fn startup_recovery_requires_a_verified_pause() {
        assert!(status("paused").is_verified_pause());
        for phase in [
            "active",
            "preparing",
            "pausing",
            "resuming",
            "recovery_required",
        ] {
            assert!(!status(phase).is_verified_pause());
        }
        let mut paused = status("paused");
        paused.message = "Could not verify the current configuration.".into();
        assert!(!paused.is_verified_pause());
    }

    #[test]
    fn pending_admin_remains_actionable_on_retry() {
        let response = serde_json::json!({
            "phase": "resuming", "eligible": true, "pending_admin": true,
            "plan": "/Users/developer/.openbox/admin/plan.json"
        });
        assert_eq!(
            administrator_plan(&response),
            Ok(Some("/Users/developer/.openbox/admin/plan.json"))
        );
        let mut pending = decode(response).unwrap();
        assert!(pending.pending_admin);
        assert_eq!(pending.menu_action(), ("Try Resuming Again…", true));
        pending.busy = true;
        assert_eq!(pending.menu_action(), ("Try Resuming Again…", false));
        assert!(!pending.is_verified_pause());
    }

    #[test]
    fn windows_confirms_only_a_fresh_eligible_pause() {
        assert!(needs_windows_confirmation("pause", &status("active")));
        assert!(needs_windows_confirmation("pause", &status("preparing")));
        for phase in [
            "checking",
            "pausing",
            "paused",
            "resuming",
            "recovery_required",
        ] {
            assert!(!needs_windows_confirmation("pause", &status(phase)));
        }
        let mut ineligible = status("active");
        ineligible.eligible = false;
        assert!(!needs_windows_confirmation("pause", &ineligible));
        assert!(!needs_windows_confirmation("resume", &status("paused")));
    }

    #[test]
    fn windows_accepts_only_the_confirm_button_for_pause() {
        assert_eq!(
            windows_pause_input(true).as_deref(),
            Ok(r#"{"confirm":true}"#)
        );
        assert!(windows_pause_input(false).is_err());
    }

    fn active() -> Result<Value, String> {
        Ok(serde_json::json!({"ok": true, "phase": "active", "pending_admin": false}))
    }

    fn pending() -> Result<Value, String> {
        Ok(
            serde_json::json!({"ok": true, "phase": "resuming", "pending_admin": true, "plan": "/tmp/plan.json"}),
        )
    }

    /// Runs finish_administrator_step with `step`'s outcome, the rerun's and the
    /// undo's answers, and reports the result and whether Resume ran.
    async fn finish(
        pause: bool,
        step: Result<(), String>,
        rerun: Result<Value, String>,
        undo: Result<Value, String>,
    ) -> (Result<(), String>, bool) {
        let resumed = std::cell::Cell::new(false);
        let result = finish_administrator_step(
            pause,
            async { step },
            || async { rerun },
            || async {
                resumed.set(true);
                undo
            },
        )
        .await;
        (result, resumed.get())
    }

    #[tokio::test]
    async fn a_cancelled_pause_administrator_step_resumes_protection() {
        let cancelled = Err("The administrator prompt was cancelled.".to_string());
        assert_eq!(
            finish(true, cancelled.clone(), active(), active()).await,
            (Err(PAUSE_ROLLED_BACK.into()), true)
        );
        // A failed admin-finalize, or a pause still waiting on approval, is rolled back too.
        assert_eq!(
            finish(true, Ok(()), pending(), active()).await,
            (Err(PAUSE_ROLLED_BACK.into()), true)
        );
        // Resume that cannot finish leaves the record paused and says so.
        let left_paused = "Pause did not finish, and Catalyst could not turn protection back on. Choose Resume Catalyst to finish.";
        assert_eq!(
            finish(true, cancelled.clone(), active(), Err(left_paused.into())).await,
            (Err(left_paused.into()), true)
        );
        assert_eq!(
            finish(true, cancelled.clone(), active(), pending()).await,
            (Err(PAUSE_NOT_ROLLED_BACK.into()), true)
        );
        // A cancelled Resume is not undone, and a finished pause is left as it is.
        assert_eq!(
            finish(false, cancelled, active(), active()).await,
            (Err("The administrator prompt was cancelled.".into()), false)
        );
        assert_eq!(
            finish(true, Ok(()), active(), active()).await,
            (Ok(()), false)
        );
        // A rerun that failed has rolled itself back in the CLI.
        let rolled_back = "Pause did not finish; protection is on (could not detach Catalyst hooks or provider routing).";
        assert_eq!(
            finish(true, Ok(()), Err(rolled_back.into()), active()).await,
            (Err(rolled_back.into()), false)
        );
    }

    #[test]
    fn startup_repairs_an_interrupted_local_pause_only_without_pending_admin() {
        for phase in ["active", "paused", "resuming", "recovery_required"] {
            assert!(!status(phase).interrupted_local_pause());
        }
        for phase in ["preparing", "pausing"] {
            let mut interrupted = status(phase);
            assert!(interrupted.interrupted_local_pause());
            interrupted.pending_admin = true;
            assert!(!interrupted.interrupted_local_pause());
        }
    }
}
