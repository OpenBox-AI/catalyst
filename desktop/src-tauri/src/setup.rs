//! Native onboarding owner; the CLI owns its durable recovery journal.
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::path::Path;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;
use tauri::{Emitter, Manager};
const EVENT: &str = "openbox://setup";

struct SetupWording {
    checking: &'static str,
    hooks_approval: &'static str,
    notifications: &'static str,
}

fn setup_wording(os: &str) -> SetupWording {
    match os {
        "windows" => SetupWording {
            checking: "Checking your PC",
            hooks_approval: "Approve the Windows administrator prompt",
            notifications: "Setup is complete. Turn on notifications in Windows Settings when you’re ready.",
        },
        "macos" => SetupWording {
            checking: "Checking your Mac",
            hooks_approval: "Enter an administrator's name and password in the macOS prompt",
            notifications: "Setup is complete. Turn on notifications in System Settings when you’re ready.",
        },
        _ => SetupWording {
            checking: "Checking your computer",
            hooks_approval: "Approve the administrator prompt",
            notifications: "Setup is complete. Turn on notifications in your system settings when you’re ready.",
        },
    }
}

#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ModelChoice {
    provider: String,
    model: String,
    effort: String,
}
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Organization {
    backend_url: String,
    core_url: String,
    organization: String,
}
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct SetupRequest {
    providers: Vec<String>,
    mode: String,
    default_model: ModelChoice,
    organization: Option<Organization>,
    notifications: bool,
    analytics: bool,
}
#[derive(Clone, Serialize)]
pub struct SetupState {
    phase: String,
    message: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    error: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    mode: Option<String>,
    events: Vec<Value>,
    #[serde(skip_serializing_if = "Option::is_none")]
    browser: Option<Value>,
    #[serde(skip_serializing_if = "Option::is_none")]
    admin_plan: Option<String>,
    /// The plan an `init` step named `managed_hooks` left for an administrator:
    /// the one administrator step setup runs itself.
    #[serde(skip)]
    hooks_plan: Option<String>,
    /// Agents whose administrator-owned hooks a rolled-back setup left in
    /// place; the screen offers Remove for them.
    #[serde(skip_serializing_if = "Vec::is_empty")]
    admin_cleanup: Vec<String>,
    /// How far a running setup has got, in the stages it planned, for the page's progress bar.
    #[serde(skip_serializing_if = "Option::is_none")]
    progress: Option<Progress>,
    #[serde(skip_serializing_if = "Option::is_none")]
    jev: Option<JevProgress>,
    #[serde(skip_serializing_if = "Option::is_none")]
    admin_failure: Option<AdminStepOutcome>,
    /// Setup is ready for the administrator step and waits for the developer: the app asks first,
    /// and macOS asks for the password only after Continue. "hooks" or "enrollment".
    #[serde(skip_serializing_if = "Option::is_none")]
    awaiting_admin: Option<String>,
}
#[derive(Clone, Serialize)]
struct JevProgress {
    received: u64,
    total: u64,
}

/// A running setup's place: `done` of `total` stages finished, and the one under way now.
#[derive(Clone, Serialize, Debug, PartialEq)]
pub struct Progress {
    done: u32,
    total: u32,
    label: String,
}
impl Default for SetupState {
    fn default() -> Self {
        Self {
            phase: "idle".into(),
            message: String::new(),
            error: None,
            mode: None,
            events: Vec::new(),
            browser: None,
            admin_plan: None,
            hooks_plan: None,
            admin_cleanup: Vec::new(),
            progress: None,
            jev: None,
            admin_failure: None,
            awaiting_admin: None,
        }
    }
}
#[derive(Default)]
pub struct Setup {
    operation: Arc<tokio::sync::RwLock<()>>,
    active: AtomicBool,
    ready: AtomicBool,
    cancelled: AtomicBool,
    cleanup_started: AtomicBool,
    committing: AtomicBool,
    state: Mutex<SetupState>,
    transaction: Mutex<Option<String>>,
    runner: Mutex<Option<Arc<crate::cli::Runner>>>,
    done: tokio::sync::Notify,
    /// Wakes an open administrator prompt so Cancel can stop it.
    prompt: tokio::sync::Notify,
    /// The developer's answer to "Allow administrator access?", while setup waits for it.
    admin_gate: Mutex<Option<tokio::sync::oneshot::Sender<bool>>>,
    /// Agents whose administrator step this app saw apply. Rollback cannot
    /// undo it, so it lasts until a commit or Remove.
    admin_applied: Mutex<Vec<String>>,
}
fn receipt_path(app: &tauri::AppHandle) -> Result<std::path::PathBuf, String> {
    Ok(app
        .path()
        .app_data_dir()
        .map_err(|e| e.to_string())?
        .join("setup-complete.json"))
}
fn read_receipt(app: &tauri::AppHandle) -> Option<String> {
    let doc: Value = serde_json::from_slice(&std::fs::read(receipt_path(app).ok()?).ok()?).ok()?;
    if doc.get("schema_version")?.as_u64()? != 1 || !doc.get("complete")?.as_bool()? {
        return None;
    }
    doc.get("mode")?
        .as_str()
        .filter(|mode| ["standalone", "org"].contains(mode))
        .map(str::to_owned)
}
#[cfg(target_os = "macos")]
pub fn clear_receipt(app: &tauri::AppHandle) -> Result<(), String> {
    match std::fs::remove_file(receipt_path(app)?) {
        Ok(()) => Ok(()),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(e) => Err(e.to_string()),
    }
}
pub(crate) fn ordinary_operation(
    app: &tauri::AppHandle,
) -> Result<tokio::sync::OwnedRwLockReadGuard<()>, String> {
    ensure_transfer_ready(app)?;
    app.state::<Setup>()
        .operation
        .clone()
        .try_read_owned()
        .map_err(|_| "Setup is applying or restoring changes".into())
}
pub(crate) fn exclusive_operation(
    app: &tauri::AppHandle,
) -> Result<tokio::sync::OwnedRwLockWriteGuard<()>, String> {
    app.state::<Setup>()
        .operation
        .clone()
        .try_write_owned()
        .map_err(|_| "Another Catalyst operation is in progress".into())
}
pub(crate) async fn wait_ordinary_operation(
    app: &tauri::AppHandle,
) -> Result<tokio::sync::OwnedRwLockReadGuard<()>, String> {
    let guard = app.state::<Setup>().operation.clone().read_owned().await;
    ensure_transfer_ready(app)?;
    Ok(guard)
}
pub(crate) async fn wait_exclusive_operation(
    app: &tauri::AppHandle,
) -> tokio::sync::OwnedRwLockWriteGuard<()> {
    app.state::<Setup>().wait_exclusive().await
}
pub(crate) async fn wait_interactive_exclusive_operation(
    app: &tauri::AppHandle,
) -> Result<tokio::sync::OwnedRwLockWriteGuard<()>, String> {
    app.state::<Setup>().wait_interactive_exclusive().await
}

/// Holds the setup gate for a protection change the developer asked for. An
/// update leaves the workspace's reads running, as the background update does.
pub(crate) async fn wait_engine_operation(
    app: &tauri::AppHandle,
    exclusive: bool,
) -> Result<EngineOperation, String> {
    ensure_transfer_ready(app)?;
    app.state::<Setup>().wait_engine(exclusive).await
}

#[derive(Debug)]
pub(crate) enum EngineOperation {
    Exclusive(#[allow(dead_code)] tokio::sync::OwnedRwLockWriteGuard<()>),
    Shared(#[allow(dead_code)] tokio::sync::OwnedRwLockReadGuard<()>),
}

/// How long an action the developer asked for waits for the setup gate. With
/// a large history one read of the store can take 15 seconds.
const INTERACTIVE_WAIT: Duration = Duration::from_secs(60);

impl Setup {
    async fn wait_engine(&self, exclusive: bool) -> Result<EngineOperation, String> {
        if exclusive {
            return self
                .wait_interactive_exclusive()
                .await
                .map(EngineOperation::Exclusive);
        }
        tokio::time::timeout(INTERACTIVE_WAIT, self.operation.clone().read_owned())
            .await
            .map(EngineOperation::Shared)
            .map_err(|_| "Another Catalyst operation is in progress".into())
    }

    async fn wait_interactive_exclusive(
        &self,
    ) -> Result<tokio::sync::OwnedRwLockWriteGuard<()>, String> {
        // A refresh or store read can hold the setup gate. Give it time to
        // finish before asking the user to retry a protection action.
        tokio::time::timeout(INTERACTIVE_WAIT, self.wait_exclusive())
            .await
            .map_err(|_| "Another Catalyst operation is in progress".into())
    }

    async fn wait_exclusive(&self) -> tokio::sync::OwnedRwLockWriteGuard<()> {
        self.operation.clone().write_owned().await
    }
}
pub(crate) fn ensure_transfer_ready(app: &tauri::AppHandle) -> Result<(), String> {
    crate::startup_upgrade::require_ready(app)?;
    if !crate::backup::recovery_allows_operation(app) {
        return Err("Open Settings to finish recovering an interrupted restore".into());
    }
    Ok(())
}
pub(crate) fn recovery_pending(app: &tauri::AppHandle) -> bool {
    app.state::<Setup>()
        .transaction
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .is_some()
}
pub fn ready(app: &tauri::AppHandle) -> bool {
    app.try_state::<Setup>()
        .is_some_and(|s| s.ready.load(Ordering::SeqCst))
}
pub fn active(app: &tauri::AppHandle) -> bool {
    app.try_state::<Setup>()
        .is_some_and(|s| s.active.load(Ordering::SeqCst))
}
pub fn cleanup_started(app: &tauri::AppHandle) -> bool {
    app.state::<Setup>().cleanup_started.load(Ordering::SeqCst)
}
/// A surviving CLI watchdog can be restoring files even when this GUI has no
/// active task. Never let broad uninstall erase that process's recovery journal.
pub(crate) async fn ensure_cleanup_ready(app: &tauri::AppHandle) -> Result<(), String> {
    cleanup_allowed(&inspect_cleanup_journal(app).await?)
}

pub(crate) async fn inspect_cleanup_journal(app: &tauri::AppHandle) -> Result<Value, String> {
    let program = crate::install::app_paths(app)?.bundled_cli;
    let document = invoke(
        app,
        &crate::cli::Runner::new(),
        &program,
        "pending",
        None,
        None,
        false,
    )
    .await
    .map_err(|e| format!("Could not read the setup recovery journal: {e}"))?;
    let setup = app.state::<Setup>();
    if document.get("recovery_required").and_then(Value::as_bool) == Some(true) {
        let id = document
            .get("transaction")
            .and_then(Value::as_str)
            .filter(|id| !id.is_empty())
            .ok_or("The setup journal did not identify the transaction to recover.")?;
        if setup.ready.swap(false, Ordering::SeqCst) {
            crate::protection::invalidate(app);
        }
        *setup.transaction.lock().unwrap_or_else(|p| p.into_inner()) = Some(id.to_owned());
        phase(
            app,
            "recovery_required",
            "A previous setup needs to finish restoring changes.",
        );
    } else {
        cleanup_allowed(&document)?;
        // Another process may have finished restoring the journal since our last check.
        *setup.transaction.lock().unwrap_or_else(|p| p.into_inner()) = None;
        if current_status(app).phase == "recovery_required" {
            publish(app, |s| *s = SetupState::default());
        }
    }
    Ok(document)
}

fn cleanup_allowed(document: &Value) -> Result<(), String> {
    match document.get("recovery_required").and_then(Value::as_bool) {
        Some(false) => Ok(()),
        Some(true) => Err("A previous setup is still being undone. Choose Retry recovery and wait for it to finish before removing Catalyst.".into()),
        None => Err("Catalyst couldn’t confirm the earlier setup was undone, so nothing was removed. Try again.".into()),
    }
}

pub fn start_cleanup(app: &tauri::AppHandle) {
    app.state::<Setup>()
        .cleanup_started
        .store(true, Ordering::SeqCst);
}
pub fn reset(app: &tauri::AppHandle) {
    let setup = app.state::<Setup>();
    setup.ready.store(false, Ordering::SeqCst);
    setup.cleanup_started.store(false, Ordering::SeqCst);
    *setup.transaction.lock().unwrap_or_else(|p| p.into_inner()) = None;
    crate::protection::invalidate(app);
    publish(app, |s| *s = SetupState::default());
}
fn publish(app: &tauri::AppHandle, change: impl FnOnce(&mut SetupState)) {
    let setup = app.state::<Setup>();
    let mut state = setup.state.lock().unwrap_or_else(|p| p.into_inner());
    change(&mut state);
    let _ = app.emit(EVENT, state.clone());
}
/// The stages `apply` runs for a request, so its progress bar has a fixed end from the start:
/// checking the agents, installing OpenBox, (on macOS) moving local data, connecting an organization
/// and signing in to it, one per agent, the default model, preferences, checking the agents and
/// saving setup. An administrator step a stage leaves behind adds itself when it is found.
fn planned_stages(request: &SetupRequest) -> u32 {
    let org = if request.mode == "org" { 2 } else { 0 };
    let migrate = u32::from(cfg!(target_os = "macos"));
    2 + migrate + org + request.providers.len() as u32 + 4
}
/// Moves a progress to its next stage: the one before counts as done, `label` runs now. The bar
/// never reaches its end here; only a setup that completed fills it.
fn advance(progress: &mut Progress, label: &str) {
    if !progress.label.is_empty() {
        progress.done = (progress.done + 1).min(progress.total.saturating_sub(1));
    }
    progress.label = label.into();
}
/// Starts the next stage of a running setup.
fn stage(app: &tauri::AppHandle, label: &str) {
    publish(app, |s| {
        if let Some(progress) = s.progress.as_mut() {
            advance(progress, label);
        }
    });
}
/// Adds stages found on the way (an agent's administrator step), keeping the bar's end honest.
fn add_stages(app: &tauri::AppHandle, more: u32) {
    if more == 0 {
        return;
    }
    publish(app, |s| {
        if let Some(progress) = s.progress.as_mut() {
            progress.total += more;
        }
    });
}
fn phase(app: &tauri::AppHandle, value: &str, message: &str) {
    publish(app, |s| {
        s.phase = value.into();
        s.message = message.into();
        s.browser = None;
        s.admin_plan = None;
        s.hooks_plan = None;
    });
}
#[tauri::command]
pub async fn setup_status(
    app: tauri::AppHandle,
    check_recovery: Option<bool>,
) -> Result<SetupState, String> {
    if check_recovery == Some(true) && !active(&app) {
        let _operation = ordinary_operation(&app)?;
        inspect_cleanup_journal(&app).await?;
    }
    Ok(current_status(&app))
}

fn current_status(app: &tauri::AppHandle) -> SetupState {
    app.state::<Setup>()
        .state
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .clone()
}
fn validate(request: &SetupRequest) -> Result<(), String> {
    if request.providers.is_empty()
        || request.providers.len() > 3
        || request
            .providers
            .iter()
            .any(|p| !["claude-code", "codex", "muse"].contains(&p.as_str()))
        || request
            .providers
            .iter()
            .enumerate()
            .any(|(i, p)| request.providers[..i].contains(p))
    {
        return Err("Choose each supported coding agent at most once".into());
    }
    if !["standalone", "org"].contains(&request.mode.as_str()) {
        return Err("Choose personal or organization setup".into());
    }
    let model = &request.default_model;
    if !request.providers.contains(&model.provider)
        || model.model.trim().is_empty()
        || model.model.len() > 256
        || model.effort.trim().is_empty()
        || model.effort.len() > 64
    {
        return Err("Choose an available model from a selected coding agent".into());
    }
    if request.mode == "org" {
        let org = request
            .organization
            .as_ref()
            .ok_or("Organization setup needs its connection details.")?;
        for url in [&org.backend_url, &org.core_url] {
            let parsed = reqwest::Url::parse(url).map_err(|_| "Invalid organization address")?;
            if parsed.scheme() != "https"
                || parsed.host_str().is_none()
                || !parsed.username().is_empty()
                || parsed.password().is_some()
            {
                return Err(
                    "Organization addresses must use HTTPS and cannot contain credentials".into(),
                );
            }
        }
    }
    Ok(())
}
fn verify_prerequisites(request: &SetupRequest, document: &Value) -> Result<(), String> {
    let tools = document
        .get("tools")
        .and_then(Value::as_array)
        .ok_or("Catalyst couldn’t find your agents. Check again.")?;
    for selected in &request.providers {
        if !tools.iter().any(|tool| {
            tool.get("provider").and_then(Value::as_str) == Some(selected)
                && tool.get("installed").and_then(Value::as_bool) == Some(true)
                && tool.get("sign_in").and_then(Value::as_str) == Some("signed_in")
        }) {
            return Err(format!(
                "{selected} must be installed and signed in. Check again."
            ));
        }
    }
    if let Some(problem) = document.get("setup_blocked_reason").and_then(Value::as_str) {
        return Err(problem.into());
    }
    let choice = &request.default_model;
    let offered = document
        .get("checker_options")
        .and_then(Value::as_array)
        .and_then(|options| {
            options.iter().find(|o| {
                o.get("provider").and_then(Value::as_str) == Some(choice.provider.as_str())
                    && o.get("available").and_then(Value::as_bool) == Some(true)
            })
        })
        .and_then(|o| o.get("models").and_then(Value::as_array))
        .is_some_and(|models| {
            models.iter().any(|m| {
                m.get("model").and_then(Value::as_str) == Some(choice.model.as_str())
                    && m.get("efforts")
                        .and_then(Value::as_array)
                        .is_some_and(|efforts| {
                            efforts
                                .iter()
                                .any(|e| e.as_str() == Some(choice.effort.as_str()))
                        })
            })
        });
    if !offered {
        return Err("The selected model is no longer available. Check again.".into());
    }
    Ok(())
}
fn command(verb: &str, transaction: Option<&str>) -> crate::argv::Command {
    let mut argv = vec!["setup".into(), verb.into(), "--json".into()];
    if let Some(id) = transaction {
        argv.extend(["--transaction".into(), id.into()]);
    }
    crate::argv::Command {
        argv,
        mutating: ![
            "prerequisites",
            "outcome",
            "pending",
            "managed-engine",
            "check-lanes",
        ]
        .contains(&verb),
    }
}
fn observe(app: &tauri::AppHandle, line: &str) {
    app.state::<crate::admin::AdminPlans>().record_line("setup", line);
    let Ok(event) = serde_json::from_str::<Value>(line) else {
        return;
    };
    if event["event"] == "jev_progress" {
        let setup = app.state::<Setup>();
        let current = setup.transaction.lock().unwrap_or_else(|p| p.into_inner());
        if let (Some(id), Some(received), Some(total)) = (
            event["transaction"].as_str(), event["received"].as_u64(), event["total"].as_u64(),
        ) {
            if current.as_deref() == Some(id) && received <= total && total > 0 {
                publish(app, |s| s.jev = Some(JevProgress { received, total }));
            }
        }
        return;
    }
    if event.get("event").is_none() {
        return;
    }
    publish(app, |state| {
        if state.events.len() == 100 {
            state.events.remove(0);
        }
        state.events.push(event.clone());
        if let Some(plan) = event
            .get("plan")
            .or_else(|| event.get("plan_path"))
            .and_then(Value::as_str)
        {
            state.admin_plan = Some(plan.into());
            if hooks_admin_step(&event) {
                state.hooks_plan = Some(plan.into());
            }
        }
        match event.get("event").and_then(Value::as_str) {
            Some("device_code") => {
                state.phase = "awaiting_browser".into();
                state.browser = Some(
                    json!({"url":event.get("verification_uri"), "code":event.get("user_code")}),
                );
            }
            Some("open_url") => {
                state.phase = "awaiting_browser".into();
                state.browser = Some(json!({"url":event.get("url"), "code":null}));
            }
            _ => {}
        }
    });
}
async fn invoke(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    program: &Path,
    verb: &str,
    transaction: Option<&str>,
    input: Option<Value>,
    events: bool,
) -> Result<Value, String> {
    invoke_command(
        app,
        runner,
        program,
        verb,
        command(verb, transaction),
        input,
        events,
    )
    .await
}

async fn invoke_command(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    program: &Path,
    verb: &str,
    command: crate::argv::Command,
    input: Option<Value>,
    events: bool,
) -> Result<Value, String> {
    let mut result = Value::Null;
    let mut problem = None;
    let exit = runner
        .run(program, &command, input.map(|v| v.to_string()), |line| {
            if events {
                observe(app, &line);
            }
            if let Ok(doc) = serde_json::from_str::<Value>(&line) {
                record_setup_cause(&mut problem, &doc);
                if doc.get("event").and_then(Value::as_str) == Some("result")
                    || doc.get("event").is_none()
                {
                    result = doc;
                }
            }
        })
        .await
        .map_err(|e| e.to_string())?;
    if exit.code != Some(0) || result.get("ok") == Some(&Value::Bool(false)) {
        return Err(
            problem.unwrap_or_else(|| format!("Setup {verb} failed: {}", exit.stderr.trim()))
        );
    }
    if result.get("schema_version").and_then(Value::as_u64) != Some(1) {
        return Err(format!("Setup {verb} returned no supported result"));
    }
    if !["prerequisites", "outcome", "pending"].contains(&verb)
        && (result.get("event").and_then(Value::as_str) != Some("result")
            || result.get("ok").and_then(Value::as_bool) != Some(true))
    {
        return Err(format!("Setup {verb} did not acknowledge success"));
    }
    Ok(result)
}

// A setup worker can emit its command's error and then an error from its
// first rollback. Desktop retries rollback and reports that outcome separately.
fn record_setup_cause(cause: &mut Option<String>, event: &Value) {
    if cause.is_none() && event["event"] == "error" {
        *cause = event["message"]
            .as_str()
            .filter(|message| !message.is_empty())
            .map(str::to_owned);
    }
}

#[tauri::command]
pub async fn setup_prerequisites(
    app: tauri::AppHandle,
    completed: Option<bool>,
) -> Result<Value, String> {
    crate::backup::inspect_startup(&app).await;
    let _operation = ordinary_operation(&app)?;
    let mut document = inspect_prerequisites(&app).await?;
    record_prerequisites(&app, &mut document, completed);
    drop(_operation);
    if ready(&app) && !active(&app) {
        crate::protection::ready_to_inspect(&app);
        crate::approval::start(&app);
    }
    Ok(document)
}

pub(crate) async fn inspect_prerequisites(app: &tauri::AppHandle) -> Result<Value, String> {
    let program = crate::install::app_paths(app)?.bundled_cli;
    invoke(
        app,
        &crate::cli::Runner::new(),
        &program,
        "prerequisites",
        None,
        None,
        false,
    )
    .await
}

pub(crate) async fn inspect_managed_engine(app: &tauri::AppHandle) -> Result<Value, String> {
    let program = crate::install::app_paths(app)?.bundled_cli;
    let result = invoke(
        app,
        &crate::cli::Runner::new(),
        &program,
        "managed-engine",
        None,
        None,
        false,
    )
    .await?;
    Ok(result["managed_engine"].clone())
}

/// Updates the protected checks without a prompt where the root service is
/// installed, and returns the status that remains.
pub(crate) async fn auto_update_managed_engine(app: &tauri::AppHandle) -> Result<Value, String> {
    let program = crate::install::app_paths(app)?.bundled_cli;
    let result = invoke(
        app,
        &crate::cli::Runner::new(),
        &program,
        "auto-update-managed-engine",
        None,
        None,
        false,
    )
    .await?;
    Ok(result["managed_engine"].clone())
}

pub(crate) async fn update_managed_engine(
    app: &tauri::AppHandle,
    recover: bool,
) -> Result<Option<String>, String> {
    let program = crate::install::app_paths(app)?.bundled_cli;
    let runner = crate::cli::Runner::new();
    let result = invoke(
        app,
        &runner,
        &program,
        if recover {
            "recover-managed-engine"
        } else {
            "update-managed-engine"
        },
        None,
        None,
        false,
    )
    .await?;
    if result["declined"] == true {
        return Ok(Some(
            "Administrator approval was declined. You can try again.".into(),
        ));
    }
    #[cfg(target_os = "macos")]
    if let Some(plan) = result["plan_path"].as_str() {
        match crate::admin::apply_engine_update(app, plan, recover).await {
            Ok(()) => finalize_plan(app, &runner, &program, plan, false).await?,
            Err(error) if !error.may_have_applied => {
                let _ = std::fs::remove_file(plan);
                return Ok(Some(error.message));
            }
            Err(error) => return Err(error.message),
        }
    }
    Ok(None)
}

pub(crate) async fn lanes_need_reconcile(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    program: &Path,
) -> Result<bool, String> {
    let result = invoke(app, runner, program, "check-lanes", None, None, false).await?;
    result["needs_reconcile"]
        .as_bool()
        .ok_or_else(|| "Catalyst services returned no reconciliation status.".into())
}

pub(crate) async fn ensure_resources(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    program: &Path,
    deadline_ms: u128,
) -> Result<(), String> {
    run_startup_lane_command(app, runner, program, "ensure-resources", deadline_ms).await
}

pub(crate) async fn restart_lanes(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    program: &Path,
) -> Result<(), String> {
    invoke(app, runner, program, "restart-lanes", None, None, false).await?;
    Ok(())
}

#[cfg(any(target_os = "macos", windows))]
pub(crate) async fn restart_lanes_during_startup(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    program: &Path,
    deadline_ms: u128,
) -> Result<(), String> {
    run_startup_lane_command(app, runner, program, "restart-lanes", deadline_ms).await
}

fn startup_lane_command(verb: &str, deadline_ms: u128) -> crate::argv::Command {
    let mut command = command(verb, None);
    command
        .argv
        .extend(["--startup-deadline-ms".into(), deadline_ms.to_string()]);
    command
}

async fn run_startup_lane_command(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    program: &Path,
    verb: &str,
    deadline_ms: u128,
) -> Result<(), String> {
    let command = startup_lane_command(verb, deadline_ms);
    invoke_command(app, runner, program, verb, command, None, false).await?;
    Ok(())
}

pub(crate) fn configured(app: &tauri::AppHandle, doc: &Value) -> bool {
    governed(doc) && (read_receipt(app).is_some() || !crate::backup::history_available(app))
}

fn governed(doc: &Value) -> bool {
    if doc["protection_suspended"] == true {
        return doc
            .get("tools")
            .and_then(Value::as_array)
            .is_some_and(|tools| tools.iter().any(|tool| tool["selected"] == true));
    }
    doc.get("tools")
        .and_then(Value::as_array)
        .is_some_and(|tools| tools.iter().any(|tool| tool["governed"] == true))
}

pub(crate) fn record_prerequisites(
    app: &tauri::AppHandle,
    document: &mut Value,
    completed: Option<bool>,
) {
    let state = app.state::<Setup>();
    if document.get("recovery_required").and_then(Value::as_bool) == Some(true) {
        if !active(app) {
            if state.ready.swap(false, Ordering::SeqCst) {
                crate::protection::invalidate(app);
            }
            *state.transaction.lock().unwrap_or_else(|p| p.into_inner()) = document
                .get("transaction")
                .and_then(Value::as_str)
                .map(str::to_owned);
            phase(
                app,
                "recovery_required",
                "A previous setup needs to finish restoring changes.",
            );
        }
    } else if !active(app) {
        let governed = governed(document);
        let receipt = if governed { read_receipt(app) } else { None };
        let completed = governed
            && (receipt.is_some()
                || (!crate::backup::history_available(app)
                    && (document["protection_suspended"] == true
                        || completed.unwrap_or(false)
                        || state.ready.load(Ordering::SeqCst))));
        if state.ready.swap(completed, Ordering::SeqCst) && !completed {
            crate::protection::invalidate(app);
        }
        document["setup_complete"] = json!(completed);
        if let Some(mode) = receipt {
            publish(app, |s| {
                s.phase = "complete".into();
                s.message = "Setup is complete.".into();
                s.mode = Some(mode);
            });
        }
    }
}
pub(crate) async fn after_startup(app: &tauri::AppHandle) {
    if ready(app) {
        if let Err(error) = crate::install::observe_provider_runtime_update(app).await {
            publish(app, |s| s.error = Some(error));
        }
        crate::approval::start(app);
    }
}

fn cancelled(app: &tauri::AppHandle) -> Result<(), String> {
    if app.state::<Setup>().cancelled.load(Ordering::SeqCst) {
        Err("Setup was cancelled".into())
    } else {
        Ok(())
    }
}
/// Shows "Allow administrator access?" in the app and waits for the answer: Some(true) for
/// Continue, Some(false) for Not now, None when setup was cancelled meanwhile.
async fn ask_before_admin_prompt(app: &tauri::AppHandle, phase: &AdminPhase) -> Option<bool> {
    let setup = app.state::<Setup>();
    let (answer, answered) = tokio::sync::oneshot::channel();
    *setup.admin_gate.lock().unwrap_or_else(|p| p.into_inner()) = Some(answer);
    publish(app, |s| s.awaiting_admin = Some(phase.name().into()));
    let result = tokio::select! {
        given = answered => given.ok(),
        () = prompt_cancelled(app) => None,
    };
    setup.admin_gate.lock().unwrap_or_else(|p| p.into_inner()).take();
    publish(app, |s| s.awaiting_admin = None);
    result
}

/// The developer's answer to "Allow administrator access?": Continue (true) or Not now (false).
#[tauri::command]
pub fn answer_admin_access(app: tauri::AppHandle, allow: bool) -> Result<(), String> {
    let gate = app.state::<Setup>().admin_gate.lock().unwrap_or_else(|p| p.into_inner()).take();
    let Some(gate) = gate else {
        return Err("Setup isn’t waiting for administrator access.".into());
    };
    gate.send(allow).map_err(|_| "Setup stopped before the answer arrived.".into())
}

/// Finishes when Cancel is chosen, including before this was awaited.
async fn prompt_cancelled(app: &tauri::AppHandle) {
    let setup = app.state::<Setup>();
    loop {
        let mut notified = std::pin::pin!(setup.prompt.notified());
        notified.as_mut().enable();
        if setup.cancelled.load(Ordering::SeqCst) {
            return;
        }
        notified.await;
    }
}
async fn run_choice(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    program: &Path,
    id: &str,
    args: Vec<String>,
    input: Option<Value>,
) -> Result<(Value, Option<String>), String> {
    cancelled(app)?;
    run_step(app, runner, program, id, args, input, true).await
}
/// One setup command; `stop_on_cancel` is false only for the step that must
/// finish whatever Cancel says, reading an administrator step back.
async fn run_step(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    program: &Path,
    id: &str,
    args: Vec<String>,
    input: Option<Value>,
    stop_on_cancel: bool,
) -> Result<(Value, Option<String>), String> {
    let cmd = crate::argv::validate(&args).map_err(|e| e.to_string())?;
    crate::argv::validate_input(&cmd, input.as_ref().map(Value::to_string).as_deref())
        .map_err(|e| e.to_string())?;
    phase(app, "running", "Applying setup choices…");
    let result = invoke(
        app,
        runner,
        program,
        "run",
        Some(id),
        Some(json!({"args":args,"input":input})),
        true,
    )
    .await?;
    if stop_on_cancel {
        cancelled(app)?;
    }
    let plan = result
        .get("admin_plan")
        .or_else(|| result.get("plan"))
        .or_else(|| result.get("plan_path"))
        .and_then(Value::as_str)
        .map(str::to_owned);
    let (recorded_plan, hooks_plan) = {
        let setup = app.state::<Setup>();
        let state = setup.state.lock().unwrap_or_else(|p| p.into_inner());
        (state.admin_plan.clone(), state.hooks_plan.clone())
    };
    let pending = result.get("pending_admin").and_then(Value::as_bool) == Some(true);
    match admitted_plan(&args, plan.as_deref(), recorded_plan.as_deref(), hooks_plan.as_deref(), pending) {
        Ok(hooks) => Ok((result, hooks)),
        Err(()) => Err("Setup requires a system change that cannot be restored automatically, so it did not ask an administrator for it.".into()),
    }
}

/// Whether an event is `init`'s step asking an administrator to install the
/// hooks in the administrator-owned files.
fn hooks_admin_step(event: &Value) -> bool {
    event.get("event").and_then(Value::as_str) == Some("step")
        && event.get("name").and_then(Value::as_str) == Some("managed_hooks")
        && event.get("status").and_then(Value::as_str) == Some("needs_admin")
}

/// Which administrator plan a setup command may leave behind. Setup can
/// restore its own changes but not an administrator's, so it refuses every
/// plan except two: the hooks plan an `init` hands back, which setup runs
/// itself before it verifies (the hooks must be installed to pass), and the
/// same plan named again by the `admin-finalize` that confirms it. The hooks
/// plan is returned so the caller runs it.
fn admitted_plan(
    args: &[String],
    result_plan: Option<&str>,
    recorded_plan: Option<&str>,
    hooks_plan: Option<&str>,
    pending: bool,
) -> Result<Option<String>, ()> {
    let named: Vec<&str> = [result_plan, recorded_plan].into_iter().flatten().collect();
    if named.is_empty() && !pending {
        return Ok(None);
    }
    match args.first().map(String::as_str) {
        Some("init") => match hooks_plan {
            Some(hooks) if named.iter().all(|p| *p == hooks) => Ok(Some(hooks.to_owned())),
            _ => Err(()),
        },
        Some("admin-finalize") if !pending => match args.get(2) {
            Some(finalized) if named.iter().all(|p| p == finalized) => Ok(None),
            _ => Err(()),
        },
        _ => Err(()),
    }
}

/// Whether an administrator step certainly changed the managed files: its
/// prompt succeeded, or a stopped or failed one read back as installed. A
/// step that may have half-applied is left to the CLI's live check.
fn step_applied(step: &Result<(), crate::admin::AdminStepError>, finalized: Option<bool>) -> bool {
    match step {
        Ok(()) => true,
        Err(e) => e.may_have_applied && finalized == Some(true),
    }
}

fn record_admin_applied(app: &tauri::AppHandle, provider: &str) {
    let setup = app.state::<Setup>();
    let mut applied = setup
        .admin_applied
        .lock()
        .unwrap_or_else(|p| p.into_inner());
    if !applied.iter().any(|p| p == provider) {
        applied.push(provider.to_owned());
    }
}

/// The agents whose administrator-owned hooks remain after a rollback: those
/// the CLI's live check reports, and those this app saw applied.
fn remaining_admin_hooks(reported: Option<&Value>, applied: &[String]) -> Vec<String> {
    let mut remaining: Vec<String> = reported
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
        .filter_map(Value::as_str)
        .map(str::to_owned)
        .collect();
    for provider in applied {
        if !remaining.contains(provider) {
            remaining.push(provider.clone());
        }
    }
    remaining
}

/// "Claude Code", "Claude Code and Codex", "Claude Code, Codex and Muse".
fn agent_list(providers: &[String]) -> String {
    let names: Vec<String> = providers
        .iter()
        .map(|p| crate::tray::agent_name(p))
        .collect();
    match names.split_last() {
        None => String::new(),
        Some((last, [])) => last.clone(),
        Some((last, rest)) => format!("{} and {last}", rest.join(", ")),
    }
}

/// What a rollback says. It claims a restore only for what it restored.
fn rollback_warning(remote_cleanup: usize, admin_cleanup: &[String]) -> String {
    let mut warning = if admin_cleanup.is_empty() {
        "Local setup changes were restored.".to_string()
    } else {
        format!(
            "Administrator-owned hooks for {} are still installed: setup restored only your own settings. Choose Remove to take them out.",
            agent_list(admin_cleanup)
        )
    };
    if remote_cleanup > 0 {
        warning.push_str(&format!(" {remote_cleanup} organization registration(s) still need review with your administrator."));
    }
    if admin_cleanup.is_empty() {
        warning.push_str(" You can try again.");
    }
    warning
}

/// The setup screen after a rollback attempt.
#[derive(Debug, PartialEq)]
struct RollbackView {
    phase: &'static str,
    message: String,
    error: String,
    admin_cleanup: Vec<String>,
}

/// `recovery` is the CLI's rollback result: its remote and administrator
/// cleanup lists, or why restoration could not finish.
fn rollback_view(
    error: String,
    recovery: Result<(Vec<Value>, Option<Value>), String>,
    applied: &[String],
) -> RollbackView {
    match recovery {
        Ok((remote, reported)) => {
            let admin_cleanup = remaining_admin_hooks(reported.as_ref(), applied);
            let message = rollback_warning(remote.len(), &admin_cleanup);
            RollbackView {
                phase: "rolled_back",
                // The screen names the remaining hooks from admin_cleanup.
                error: if remote.is_empty() {
                    error
                } else {
                    format!("{error}\n{message}")
                },
                message,
                admin_cleanup,
            }
        }
        Err(reason) => {
            let mut message =
                "Some changes still need restoration. Retry recovery before setting up again."
                    .to_string();
            if !applied.is_empty() {
                message.push_str(&format!(
                    " Administrator-owned hooks for {} are still installed; remove them once recovery finishes.",
                    agent_list(applied)
                ));
            }
            RollbackView {
                phase: "recovery_required",
                message,
                error: format!("{error}\nRecovery: {reason}"),
                admin_cleanup: applied.to_vec(),
            }
        }
    }
}
/// Only the download owns a second runner. Never drop a transaction command
/// mid-write. On error stop its sibling and drain both before restoring files.
async fn join_preparation<T>(
    local: impl std::future::Future<Output = Result<T, String>>,
    download: impl std::future::Future<Output = Result<(), String>>,
    runner: &crate::cli::Runner,
    model: &crate::cli::Runner,
    cancel: impl std::future::Future<Output = ()>,
    waiting: impl FnOnce(),
) -> Result<T, String> {
    tokio::pin!(local, download, cancel);
    tokio::select! {
        result = &mut local => match result {
            Ok(value) => {
                waiting();
                tokio::select! {
                    result = &mut download => result.map(|_| value),
                    _ = &mut cancel => {
                        let _ = tokio::join!(model.cancel_setup_commands(), download);
                        Err("Setup was cancelled".into())
                    }
                }
            }
            Err(error) => {
                let _ = tokio::join!(model.cancel_setup_commands(), download);
                Err(error)
            }
        },
        result = &mut download => match result {
            Ok(()) => local.await,
            Err(error) => {
                let _ = tokio::join!(runner.cancel_setup_commands(), local);
                Err(error)
            }
        },
        _ = &mut cancel => {
            let _ = tokio::join!(model.cancel_setup_commands(), runner.cancel_setup_commands(), local, download);
            Err("Setup was cancelled".into())
        }
    }
}

async fn apply(
    app: &tauri::AppHandle,
    request: &SetupRequest,
    runner: &crate::cli::Runner,
    usage: &mut crate::analytics::SetupUsage,
) -> Result<(), String> {
    let paths = crate::install::app_paths(app)?;
    let program = paths.bundled_cli.clone();
    publish(app, |s| {
        s.progress = Some(Progress { done: 0, total: planned_stages(request), label: String::new() });
    });
    stage(app, setup_wording(std::env::consts::OS).checking);
    let prereq = invoke(app, runner, &program, "prerequisites", None, None, false).await?;
    if prereq.get("recovery_required").and_then(Value::as_bool) == Some(true) {
        return Err("Restore the previous setup before trying again".into());
    }
    verify_prerequisites(request, &prereq)?;
    cancelled(app)?;
    crate::startup_upgrade::check_replacement(app).await?;
    cancelled(app)?;
    crate::install::check_setup_install(&paths)?;
    stage(app, "Installing Catalyst");
    let stable = crate::install::cli_path().map_err(|e| e.to_string())?;
    let store = app.state::<crate::notify::NotificationStore>();
    let receipt = json!({"schema_version":1,"complete":true,"mode":request.mode});
    let receipt_file = receipt_path(app)?;
    let mut files = vec![
        json!({"path":stable,"source":program}),
        json!({"path":store.settings_path(),"content":json!({"enabled":request.notifications}).to_string()}),
    ];
    files.push(json!({"path":receipt_file,"content":receipt.to_string()}));
    if let Some(source) = &paths.bundled_confirm {
        files.push(json!({"path":stable.parent().ok_or("Missing install directory")?.join(crate::install::CONFIRM_NAME),"source":source}));
    }
    if let Some(source) = &paths.bundled_lane {
        files.push(json!({"path":stable.parent().ok_or("Missing install directory")?.join(crate::install::LANE_NAME),"source":source}));
    }
    let begun = invoke(
        app,
        runner,
        &program,
        "begin",
        None,
        Some(json!({"owner_pid":std::process::id(),"files":files,"providers":request.providers})),
        true,
    )
    .await?;
    let id = begun
        .get("transaction")
        .and_then(Value::as_str)
        .ok_or("Setup did not return its recovery transaction")?
        .to_owned();
    *app.state::<Setup>()
        .transaction
        .lock()
        .unwrap_or_else(|p| p.into_inner()) = Some(id.clone());
    cancelled(app)?;
    let prepare = begun["prepare_jev"].as_bool().ok_or("Setup did not report model requirements")?;
    // The first protected engine installation copies the verified model from
    // this transaction. Organization enrollment may need that engine before login.
    let prepare_before_login = prepare && request.mode == "org";
    if prepare_before_login {
        invoke(app, runner, &program, "prepare-jev", Some(&id), Some(json!({})), true).await?;
        publish(app, |s| s.jev = None);
        cancelled(app)?;
    }
    let local = async {
        let report = tauri::async_runtime::spawn_blocking(move || {
            crate::install::ensure(&paths, &crate::install::probe_version, false)
        })
        .await
        .map_err(|e| e.to_string())?
        .map_err(|e| e.to_string())?;
        if report.decision == crate::install::Decision::InstalledNewer {
            return Err("The installed CLI is newer than this app. Use a matching or newer app to set up safely.".into());
        }
        #[cfg(target_os = "macos")]
        stage(app, "Moving local data");
        #[cfg(target_os = "macos")]
        run_choice(
            app,
            runner,
            &program,
            &id,
            vec!["lms".into(), "migrate".into()],
            None,
        )
        .await?;
        crate::approval::start(app);
        if request.mode == "org" {
            let org = request
                .organization
                .as_ref()
                .ok_or("Missing organization details")?;
            add_stages(app, 1);
            stage(app, "Preparing secure organization sign-in");
            let outcome = admin_step(app, runner, &program, &id, AdminPhase::Enrollment).await;
            if !outcome.ok {
                if matches!(outcome.kind.as_deref(), Some("cancelled" | "not_admin")) {
                    usage.failure_reason = Some("permission_denied");
                }
                let message = outcome.detail.clone().unwrap_or_else(|| "Could not prepare organization sign-in".into());
                publish(app, |s| s.admin_failure = Some(outcome));
                return Err(message);
            }
            cancelled(app)?;
            stage(app, "Connecting to your organization");
            run_choice(app, runner, &program, &id, vec!["auth".into()], Some(json!({"backend_url":org.backend_url,"core_url":org.core_url,"organization":org.organization}))).await?;
        }
        // Provider initialization writes the shared journal. Defer the combined prompt until all choices pass.
        for provider in &request.providers {
            stage(app, &format!("Preparing {}", crate::tray::agent_name(provider)));
            let mut args = vec!["init".into(), "--provider".into(), provider.clone()];
            if request.mode == "standalone" {
                args.push("--standalone".into());
            }
            if run_choice(app, runner, &program, &id, args, None).await?.1.is_some() {
                return Err("Setup received an unexpected early administrator plan".into());
            }
        }
        if request.mode == "org" {
            stage(app, "Signing in to your organization");
            run_choice(
                app,
                runner,
                &program,
                &id,
                vec!["auth".into(), "--login".into()],
                None,
            )
            .await?;
        }
        let model = &request.default_model;
        stage(app, "Saving your default model");
        run_choice(app, runner, &program, &id, vec!["config".into(),"set".into()], Some(json!({"verify_inference":true,"changes":{"inference.default.provider":model.provider,"inference.default.model":model.model,"inference.default.effort":model.effort}}))).await?;
        stage(app, "Saving your preferences");
        let share = crate::analytics::setup_share(
            request.analytics,
            crate::analytics::consent_path(
                std::env::var("OPENBOX_HOME").ok(),
                app.path().home_dir().ok(),
            ),
        );
        run_choice(
            app,
            runner,
            &program,
            &id,
            vec![
                "analytics".into(),
                if share { "enable" } else { "disable" }.into(),
            ],
            None,
        )
        .await?;
        if share {
            usage.consent_saved(app);
        }
        store
            .set_enabled(request.notifications)
            .await
            .map_err(|e| format!("Could not save notification choice: {e}"))?;
        cancelled(app)?;
        Ok(report)
    };
    let report = if prepare && !prepare_before_login {
        let download_runner = crate::cli::Runner::new();
        let download = async {
            invoke(app, &download_runner, &program, "prepare-jev", Some(&id), Some(json!({})), true).await?;
            publish(app, |s| s.jev = None);
            Ok(())
        };
        join_preparation(local, download, runner, &download_runner, prompt_cancelled(app),
            || publish(app, |s| {
                if let Some(progress) = s.progress.as_mut() {
                    progress.label = "Preparing the Jev model".into();
                }
            })).await?
    } else {
        local.await?
    };
    cancelled(app)?;
    add_stages(app, 1);
    stage(app, "Turning on checks");
    let outcome = admin_step(app, runner, &program, &id, AdminPhase::Hooks).await;
    if !outcome.ok {
        if matches!(outcome.kind.as_deref(), Some("cancelled" | "not_admin")) {
            usage.failure_reason = Some("permission_denied");
        }
        let message = outcome.detail.clone().unwrap_or_else(|| "Could not install protection".into());
        publish(app, |s| s.admin_failure = Some(outcome));
        return Err(message);
    }
    cancelled(app)?;
    stage(app, "Making sure your agents are checked");
    usage.step(app, "verification_started");
    usage.failure_reason = Some("verification_failed");
    invoke(
        app,
        runner,
        &program,
        "verify",
        Some(&id),
        Some(json!({"providers":request.providers})),
        true,
    )
    .await?;
    usage.failure_reason = None;
    cancelled(app)?;
    crate::notify::write_state(
        receipt_file
            .parent()
            .ok_or("Missing setup receipt directory")?,
        "setup-complete.json",
        &receipt,
    )
    .map_err(|e| e.to_string())?;
    stage(app, "Saving setup");
    app.state::<Setup>()
        .committing
        .store(true, Ordering::SeqCst);
    let committed = invoke(app, runner, &program, "commit", Some(&id), None, true).await;
    app.state::<Setup>()
        .committing
        .store(false, Ordering::SeqCst);
    if let Err(commit_error) = committed {
        // A process may commit durably and lose its stdout before native receives
        // the acknowledgement. The journal, not a missing IPC reply, decides.
        let outcome = invoke(
            app,
            &crate::cli::Runner::new(),
            &program,
            "outcome",
            Some(&id),
            None,
            false,
        )
        .await;
        if !outcome
            .as_ref()
            .is_ok_and(|doc| doc.get("status").and_then(Value::as_str) == Some("committed"))
        {
            return Err(commit_error);
        }
    }
    *app.state::<Setup>()
        .transaction
        .lock()
        .unwrap_or_else(|p| p.into_inner()) = None;
    // The administrator-owned hooks are now part of the committed setup.
    app.state::<Setup>()
        .admin_applied
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .clear();
    app.state::<Setup>().ready.store(true, Ordering::SeqCst);
    usage.step(app, "done");
    if let Some(tools) = prereq["tools"].as_array() {
        for provider in &request.providers {
            if tools.iter().any(|t| {
                t["provider"].as_str() == Some(provider.as_str()) && t["governed"] == false
            }) {
                usage.protected(app, provider);
            }
        }
    }
    if let Some(state) = app.try_state::<crate::install::InstallState>() {
        *state.0.lock().unwrap_or_else(|p| p.into_inner()) = Some(crate::install::InstallView {
            report: Some(report),
            error: None,
            reinit_errors: vec![],
            provider_runtime_update: None,
        });
    }
    publish(app, |s| {
        if let Some(progress) = s.progress.as_mut() {
            progress.done = progress.total;
            progress.label = "Done".into();
        }
    });
    phase(app, "complete", "Setup is complete.");
    crate::startup_upgrade::warm_jev_once(app);
    if request.notifications {
        use tauri_plugin_notification::NotificationExt;
        // OS authorization is optional and cannot be revoked by restoring app files.
        // Request it only after every reversible installation step has committed.
        if app.notification().request_permission().is_err() {
            publish(app, |s| {
                s.message = setup_wording(std::env::consts::OS).notifications.into()
            });
        }
    }
    Ok(())
}
async fn rollback(app: &tauri::AppHandle, error: String) {
    phase(app, "rolling_back", "Restoring your coding agents…");
    crate::approval::stop(app).await;
    let id = app
        .state::<Setup>()
        .transaction
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .clone();
    let recovery = match (crate::install::app_paths(app), id) {
        (Ok(paths), Some(id)) => invoke(
            app,
            &crate::cli::Runner::new(),
            &paths.bundled_cli,
            "rollback",
            Some(&id),
            None,
            true,
        )
        .await
        .map(|doc| {
            (
                doc.get("remote_cleanup_required")
                    .and_then(Value::as_array)
                    .cloned()
                    .unwrap_or_default(),
                doc.get("admin_cleanup_required").cloned(),
            )
        }),
        (Ok(paths), None) => {
            match invoke(
                app,
                &crate::cli::Runner::new(),
                &paths.bundled_cli,
                "pending",
                None,
                None,
                false,
            )
            .await
            {
                Ok(doc) if doc.get("recovery_required").and_then(Value::as_bool) == Some(true) => {
                    *app.state::<Setup>()
                        .transaction
                        .lock()
                        .unwrap_or_else(|p| p.into_inner()) = doc
                        .get("transaction")
                        .and_then(Value::as_str)
                        .map(str::to_owned);
                    Err("A setup journal still needs restoration. Its ownership will be checked when recovery is retried.".into())
                }
                Ok(_) => Ok((Vec::new(), None)),
                Err(e) => Err(format!("Could not verify whether setup left changes: {e}")),
            }
        }
        (Err(e), _) => Err(e),
    };
    app.state::<crate::notify::NotificationStore>()
        .reload_settings();
    let restored = recovery.is_ok();
    let applied = app
        .state::<Setup>()
        .admin_applied
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .clone();
    let view = rollback_view(error, recovery, &applied);
    if restored {
        *app.state::<Setup>()
            .transaction
            .lock()
            .unwrap_or_else(|p| p.into_inner()) = None;
    } else {
        app.state::<Setup>().ready.store(false, Ordering::SeqCst);
    }
    phase(app, view.phase, &view.message);
    publish(app, |s| {
        s.error = Some(view.error);
        s.admin_cleanup = view.admin_cleanup;
    });
    if restored && ready(app) {
        crate::approval::start(app);
    }
}

/// Takes out the administrator-owned hooks a rolled-back setup left, through
/// uninstall's own managed-hook removal (`openbox setup admin-cleanup`). On
/// macOS the removal's plan runs through the same administrator prompt as
/// setup's, then `admin-finalize` reads the managed files back; elsewhere the
/// CLI raises its own prompt.
#[tauri::command]
pub async fn remove_setup_admin_hooks(app: tauri::AppHandle) -> Result<SetupState, String> {
    ensure_transfer_ready(&app)?;
    let setup = app.state::<Setup>();
    let remaining = current_status(&app).admin_cleanup;
    if remaining.is_empty() {
        return Ok(current_status(&app));
    }
    if ready(&app) {
        return Err("Catalyst is set up on this computer, so its hooks stay. Use Remove Catalyst to remove them.".into());
    }
    if setup
        .active
        .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
        .is_err()
    {
        return Err("Setup is already running".into());
    }
    let operation = match setup.operation.clone().try_write_owned() {
        Ok(operation) => operation,
        Err(_) => {
            setup.active.store(false, Ordering::SeqCst);
            return Err("Wait for the current Catalyst operation before removing the hooks".into());
        }
    };
    setup.cancelled.store(false, Ordering::SeqCst);
    let previous = current_status(&app).phase;
    phase(
        &app,
        "running",
        "Removing Catalyst's administrator-owned hooks…",
    );
    let removed = remove_admin_hooks(&app).await;
    drop(operation);
    match removed {
        Ok(()) => {
            setup
                .admin_applied
                .lock()
                .unwrap_or_else(|p| p.into_inner())
                .clear();
            phase(
                &app,
                &previous,
                "Catalyst's administrator-owned hooks were removed. You can try setup again.",
            );
            publish(&app, |s| {
                s.error = None;
                s.admin_cleanup.clear();
            });
        }
        Err(e) => {
            phase(&app, &previous, &rollback_warning(0, &remaining));
            publish(&app, |s| {
                s.error = Some(format!("The hooks could not be removed: {e}"));
                s.admin_cleanup = remaining;
            });
        }
    }
    setup.active.store(false, Ordering::SeqCst);
    setup.done.notify_waiters();
    Ok(current_status(&app))
}

async fn remove_admin_hooks(app: &tauri::AppHandle) -> Result<(), String> {
    let program = crate::install::app_paths(app)?.bundled_cli;
    let runner = crate::cli::Runner::new();
    let doc = invoke(app, &runner, &program, "admin-cleanup", None, None, true).await?;
    if doc.get("pending_admin").and_then(Value::as_bool) != Some(true) {
        return Ok(());
    }
    // macOS without a terminal: the removal's plan waits for this app's prompt.
    let plan = app
        .state::<Setup>()
        .state
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .hooks_plan
        .clone()
        .ok_or("The removal did not name its administrator plan")?;
    phase(
        app,
        "running",
        &format!(
            "{} to remove Catalyst's hooks…",
            setup_wording(std::env::consts::OS).hooks_approval
        ),
    );
    let step = crate::admin::apply_hooks_plan(app, &plan, "remove_hooks", prompt_cancelled(app)).await;
    if matches!(&step, Err(e) if !e.may_have_applied) {
        return step.map_err(|e| e.message);
    }
    let finalized = finalize_plan(app, &runner, &program, &plan, true).await;
    step.map_err(|e| e.message)?;
    finalized
}

/// `openbox admin-finalize`, outside any setup transaction: it reads the
/// managed files back and fails when the plan did not apply.
async fn finalize_plan(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    program: &Path,
    plan: &str,
    events: bool,
) -> Result<(), String> {
    let mut problem = None;
    let exit = runner
        .run(
            program,
            &crate::argv::Command {
                argv: vec![
                    "admin-finalize".into(),
                    "--plan".into(),
                    plan.into(),
                    "--json".into(),
                ],
                mutating: true,
            },
            None,
            |line| {
                if events {
                    observe(app, &line);
                }
                if let Ok(doc) = serde_json::from_str::<Value>(&line) {
                    if doc.get("event").and_then(Value::as_str) == Some("error") {
                        problem = doc
                            .get("message")
                            .and_then(Value::as_str)
                            .map(str::to_owned);
                    }
                }
            },
        )
        .await
        .map_err(|e| e.to_string())?;
    if exit.code != Some(0) {
        return Err(problem.unwrap_or_else(|| {
            format!(
                "Finishing the administrator step failed: {}",
                exit.stderr.trim()
            )
        }));
    }
    Ok(())
}
/// What the combined administrator step reports to the page.
/// When it did not finish, `kind` is what the page words (`cancelled`,
/// `not_admin`, `engine_signature`, `apply_failed`, `failed`) and `detail` the
/// raw text it keeps behind "Show technical details".
#[derive(Clone, Debug, Default, PartialEq, Serialize)]
pub struct AdminStepOutcome {
    ok: bool,
    /// Whether the system's administrator prompt was shown: false when
    /// nothing needed it.
    prompted: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    kind: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    detail: Option<String>,
    /// False when the step certainly changed nothing.
    may_have_applied: bool,
}

impl AdminStepOutcome {
    fn failed(kind: &str, detail: impl Into<String>, may_have_applied: bool) -> Self {
        Self {
            ok: false,
            prompted: false,
            kind: Some(kind.into()),
            detail: Some(detail.into()),
            may_have_applied,
        }
    }
}

enum AdminPhase {
    Enrollment,
    Hooks,
}

impl AdminPhase {
    fn name(&self) -> &'static str {
        match self {
            Self::Enrollment => "enrollment",
            Self::Hooks => "hooks",
        }
    }
    fn input(&self) -> Value {
        match self {
            Self::Enrollment => json!({"args":["admin-hooks-plan", "--enrollment"]}),
            Self::Hooks => json!({"args":["admin-hooks-plan"]}),
        }
    }
}

async fn admin_step(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    program: &Path,
    id: &str,
    phase: AdminPhase,
) -> AdminStepOutcome {
    let plan_command = command("run", Some(id));
    let plans = app.state::<crate::admin::AdminPlans>();
    let plans = plans.inner();
    let mut planned = PlannedAdminStep::default();
    let exit = runner
        .run(program, &plan_command, Some(phase.input().to_string()), |line| {
            plans.record_line("setup", &line);
            planned.read(&line);
        })
        .await;
    let exit = match exit {
        Ok(exit) => exit,
        Err(e) => return AdminStepOutcome::failed("failed", e.to_string(), false),
    };
    if exit.code != Some(0) {
        let (code, message) = planned
            .error
            .unwrap_or_else(|| (String::new(), exit.stderr.trim().to_owned()));
        return plan_failure(&code, message);
    }
    if !planned.acknowledged {
        return AdminStepOutcome::failed("failed", "Missing administrator plan result", true);
    }
    if !planned.needs_admin {
        return AdminStepOutcome { ok: true, ..Default::default() };
    }
    let Some(plan) = planned.plan else {
        return AdminStepOutcome::failed("failed", "The administrator step named no plan.", false);
    };
    if cancelled(app).is_err() {
        return AdminStepOutcome::failed("cancelled", "Setup was cancelled.", false);
    }
    // The app asks first; macOS asks for the password only once the developer chooses Continue.
    // Not now, or Cancel, ends setup here as a declined prompt would: nothing was changed.
    if ask_before_admin_prompt(app, &phase).await != Some(true) {
        return AdminStepOutcome::failed("cancelled", "Administrator access was not given.", false);
    }
    let step = crate::admin::apply_hooks_plan(app, &plan, "install_hooks", prompt_cancelled(app)).await;
    if let Err(e) = &step {
        if !e.may_have_applied {
            let mut out = AdminStepOutcome::failed(e.kind(), e.message.clone(), false);
            out.prompted = true;
            return out;
        }
    }
    // A step that applied, or may have, is read back, even after Cancel: the
    // developer may have approved it before the prompt was stopped. A fresh
    // runner, because Cancel closes setup's own.
    let finalized = run_step(
        app, &crate::cli::Runner::new(), program, id,
        vec!["admin-finalize".into(), "--plan".into(), plan.clone()], None, false,
    ).await;
    let finalized_ok = finalized.is_ok();
    if step_applied(&step, Some(finalized_ok)) {
        for provider in &planned.tools {
            record_admin_applied(app, provider);
        }
    }
    match step {
        Err(e) => {
            let mut out = AdminStepOutcome::failed(e.kind(), e.message, true);
            out.prompted = true;
            out
        }
        Ok(()) if !finalized_ok => {
            let why = finalized.unwrap_err();
            let mut out = AdminStepOutcome::failed("apply_failed", why, true);
            out.prompted = true;
            out
        }
        Ok(()) => AdminStepOutcome { ok: true, prompted: true, ..Default::default() },
    }
}

/// How a failed `admin-hooks-plan` reads, from its error code. Where the CLI
/// raises the administrator prompt itself (Windows), `cancelled` is the
/// developer declining it and `not_admin` an account that could not approve
/// it: the prompt was shown and nothing changed. Any other code is a step
/// that could not start.
fn plan_failure(code: &str, message: String) -> AdminStepOutcome {
    let kind = match code {
        "engine_signature" | "cancelled" | "not_admin" => code,
        _ => "failed",
    };
    let mut out = AdminStepOutcome::failed(kind, message, false);
    out.prompted = matches!(kind, "cancelled" | "not_admin");
    out
}

/// What `admin-hooks-plan` (or `admin-finalize`) printed: the hooks plan it
/// left for the app's prompt, whether one is needed, and its coded error.
#[derive(Default)]
struct PlannedAdminStep {
    tools: Vec<String>,
    acknowledged: bool,
    plan: Option<String>,
    needs_admin: bool,
    error: Option<(String, String)>,
}

impl PlannedAdminStep {
    fn read(&mut self, line: &str) {
        let Ok(doc) = serde_json::from_str::<Value>(line) else {
            return;
        };
        if hooks_admin_step(&doc) {
            self.tools = serde_json::from_value(doc["tools"].clone()).unwrap_or_default();
            self.plan = doc.get("plan").and_then(Value::as_str).map(str::to_owned);
            self.needs_admin = true;
        }
        match doc.get("event").and_then(Value::as_str) {
            Some("error") => {
                let field = |k: &str| doc.get(k).and_then(Value::as_str).unwrap_or_default().to_owned();
                self.error = Some((field("code"), field("message")));
            }
            Some("result") if doc["schema_version"] == 1 && doc["ok"] == true => {
                self.acknowledged = doc["needs_admin"].is_boolean();
                self.needs_admin |= doc["needs_admin"] == true;
            }
            _ => {}
        }
    }
}

#[tauri::command]
pub async fn finish_onboarding(
    app: tauri::AppHandle,
    request: SetupRequest,
) -> Result<SetupState, String> {
    validate(&request)?;
    ensure_transfer_ready(&app)?;
    let setup = app.state::<Setup>();
    if setup.state.lock().unwrap_or_else(|p| p.into_inner()).phase == "complete" {
        return Ok(current_status(&app));
    }
    if setup
        .active
        .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
        .is_err()
    {
        return Err("Setup is already running".into());
    }
    if setup
        .transaction
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .is_some()
    {
        setup.active.store(false, Ordering::SeqCst);
        return Err("Restore the previous setup before trying again".into());
    }
    let operation = match setup.operation.clone().try_write_owned() {
        Ok(operation) => operation,
        Err(_) => {
            setup.active.store(false, Ordering::SeqCst);
            return Err("Wait for the current Catalyst operation before finishing setup".into());
        }
    };
    setup.cancelled.store(false, Ordering::SeqCst);
    let runner = Arc::new(crate::cli::Runner::new());
    *setup.runner.lock().unwrap_or_else(|p| p.into_inner()) = Some(runner.clone());
    publish(&app, |s| {
        *s = SetupState::default();
        s.phase = "running".into();
        s.message = "Checking prerequisites…".into();
        s.mode = Some(request.mode.clone());
    });
    let owned_app = app.clone();
    // Dropping the IPC invocation must never drop restoration.
    tauri::async_runtime::spawn(async move {
        let _operation = operation;
        let mut usage = crate::analytics::SetupUsage::default();
        if let Err(error) = apply(&owned_app, &request, &runner, &mut usage).await {
            usage.step(&owned_app, "failed");
            rollback(&owned_app, error).await;
        }
        let setup = owned_app.state::<Setup>();
        *setup.runner.lock().unwrap_or_else(|p| p.into_inner()) = None;
        drop(_operation);
        setup.active.store(false, Ordering::SeqCst);
        setup.done.notify_waiters();
        crate::protection::startup(&owned_app).await;
    });
    wait_finished(&app).await;
    Ok(current_status(&app))
}
async fn wait_finished(app: &tauri::AppHandle) {
    let setup = app.state::<Setup>();
    loop {
        let done = setup.done.notified();
        if !setup.active.load(Ordering::SeqCst) {
            return;
        }
        done.await;
    }
}
#[tauri::command]
pub async fn cancel_setup(app: tauri::AppHandle) -> Result<SetupState, String> {
    let setup = app.state::<Setup>();
    if !active(&app) {
        return Ok(current_status(&app));
    }
    if setup.committing.load(Ordering::SeqCst) {
        wait_finished(&app).await;
        return Ok(current_status(&app));
    }
    setup.cancelled.store(true, Ordering::SeqCst);
    // Stops an open administrator prompt; see prompt_cancelled.
    setup.prompt.notify_waiters();
    let runner = setup
        .runner
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .clone();
    if let Some(runner) = runner {
        runner.cancel_setup_commands().await?;
    }
    wait_finished(&app).await;
    Ok(current_status(&app))
}
#[tauri::command]
pub async fn retry_setup_recovery(app: tauri::AppHandle) -> Result<SetupState, String> {
    crate::startup_upgrade::require_ready(&app)?;
    let setup = app.state::<Setup>();
    if setup
        .active
        .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
        .is_err()
    {
        return Err("Setup is already running".into());
    }
    if setup
        .transaction
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .is_none()
    {
        setup.active.store(false, Ordering::SeqCst);
        return Err("There is no setup recovery to retry".into());
    }
    let operation = match setup.operation.clone().try_write_owned() {
        Ok(operation) => operation,
        Err(_) => {
            setup.active.store(false, Ordering::SeqCst);
            return Err("Wait for the current Catalyst operation before recovery".into());
        }
    };
    let owned = app.clone();
    tauri::async_runtime::spawn(async move {
        let _operation = operation;
        rollback(&owned, "Previous setup did not complete".into()).await;
        drop(_operation);
        owned.state::<Setup>().active.store(false, Ordering::SeqCst);
        owned.state::<Setup>().done.notify_waiters();
    });
    wait_finished(&app).await;
    Ok(current_status(&app))
}
pub async fn shutdown(app: &tauri::AppHandle) {
    // The CLI watchdog takes over if OS termination interrupts this wait.
    let _ = tokio::time::timeout(Duration::from_secs(60), cancel_setup(app.clone())).await;
}
#[cfg(test)]
mod tests {
    #[tokio::test]
    async fn an_interactive_change_waits_for_a_setup_reader_to_finish() {
        let setup = super::Setup::default();
        let reader = setup.operation.clone().read_owned().await;
        let mut change = std::pin::pin!(setup.wait_interactive_exclusive());
        assert!(
            tokio::time::timeout(std::time::Duration::ZERO, change.as_mut())
                .await
                .is_err()
        );

        drop(reader);
        assert!(change.await.is_ok());
    }

    #[tokio::test(start_paused = true)]
    async fn an_interactive_change_outlasts_a_slow_read_of_the_store() {
        let setup = super::Setup::default();
        let reader = setup.operation.clone().read_owned().await;
        tokio::spawn(async move {
            tokio::time::sleep(std::time::Duration::from_secs(15)).await;
            drop(reader);
        });
        assert!(setup.wait_interactive_exclusive().await.is_ok());
    }

    #[tokio::test(start_paused = true)]
    async fn an_engine_update_runs_beside_reads_and_keeps_setup_out() {
        let setup = super::Setup::default();
        let _reader = setup.operation.clone().read_owned().await;
        let update = tokio::time::timeout(std::time::Duration::ZERO, setup.wait_engine(false))
            .await
            .expect("the update waited for a read")
            .unwrap();
        assert!(setup.operation.clone().try_read_owned().is_ok());
        assert!(setup.operation.clone().try_write_owned().is_err());
        drop(update);
        // A recovery replaces the approval key, so it still waits.
        assert!(setup.wait_engine(true).await.is_err());
    }

    use super::*;

    #[tokio::test]
    async fn installation_and_download_overlap_and_both_must_finish() {
        for local_first in [false, true] {
            let barrier = tokio::sync::Barrier::new(2);
            let released = tokio::sync::Notify::new();
            let local = async {
                barrier.wait().await;
                if !local_first {
                    released.notified().await;
                }
                Ok(42)
            };
            let download = async {
                barrier.wait().await;
                if local_first {
                    released.notified().await;
                } else {
                    released.notify_one();
                }
                Ok(())
            };
            let runner = crate::cli::Runner::new();
            let model = crate::cli::Runner::new();
            let joined = join_preparation(local, download, &runner, &model, std::future::pending(),
                || released.notify_one());
            assert_eq!(tokio::time::timeout(Duration::from_secs(2), joined).await.unwrap(), Ok(42));
        }
    }

    #[tokio::test]
    async fn failed_preparation_drains_the_other_worker_before_returning() {
        for local_fails in [false, true] {
            let runner = crate::cli::Runner::new();
            let model = crate::cli::Runner::new();
            let drained = AtomicBool::new(false);
            let branch = |fails| async move {
                if fails {
                    return Err(String::from("original cause"));
                }
                tokio::task::yield_now().await;
                Ok(())
            };
            let local = async {
                branch(local_fails).await?;
                drained.store(true, Ordering::SeqCst);
                Ok(())
            };
            let download = async {
                branch(!local_fails).await?;
                drained.store(true, Ordering::SeqCst);
                Ok(())
            };
            let result = join_preparation(local, download, &runner, &model, std::future::pending(), || {}).await;
            assert_eq!(result.unwrap_err(), "original cause");
            assert!(drained.load(Ordering::SeqCst));
        }
    }

    #[test]
    fn combined_approval_requires_the_terminal_cli_acknowledgement() {
        let mut planned = PlannedAdminStep::default();
        planned.read(r#"{"schema_version":1,"event":"step","name":"managed_hooks","status":"needs_admin","tools":["codex","claude-code"],"plan":"/plan"}"#);
        assert!(!planned.acknowledged);
        planned.read(r#"{"schema_version":1,"event":"result","needs_admin":true,"ok":true}"#);
        assert!(planned.acknowledged && planned.needs_admin);
        assert_eq!(planned.tools, ["codex","claude-code"]);
        assert_eq!(planned.plan.as_deref(), Some("/plan"));
    }

    #[test]
    fn rollback_reports_the_original_setup_error_and_current_recovery_outcome() {
        let mut cause = None;
        for event in [
            json!({"event":"step","name":"hooks","status":"done"}),
            json!({"event":"error"}),
            json!({"event":"error","message":"Could not verify the selected model"}),
            json!({"event":"error","message":"First rollback could not remove the lane"}),
        ] {
            record_setup_cause(&mut cause, &event);
        }
        let cause = cause.unwrap();
        let recovered = rollback_view(cause.clone(), Ok((vec![], None)), &[]);
        assert_eq!(recovered.error, "Could not verify the selected model");
        let pending = rollback_view(cause, Err("Lane is still locked".into()), &[]);
        assert_eq!(pending.phase, "recovery_required");
        assert!(pending.error.contains("Could not verify the selected model"));
        assert!(pending.error.contains("Lane is still locked"));
    }

    #[test]
    fn startup_lane_repairs_pass_the_attempt_deadline_to_the_mutating_cli() {
        for verb in ["ensure-resources", "restart-lanes"] {
            let cmd = startup_lane_command(verb, 987654321000);
            assert_eq!(
                cmd.argv,
                [
                    "setup",
                    verb,
                    "--json",
                    "--startup-deadline-ms",
                    "987654321000"
                ]
            );
            assert!(cmd.mutating);
        }
    }

    #[tokio::test]
    async fn startup_resume_waits_for_other_setup_operations() {
        let setup = Setup::default();
        let reader = setup.operation.read().await;
        let mut resume = std::pin::pin!(setup.wait_exclusive());
        assert!(tokio::time::timeout(Duration::ZERO, resume.as_mut())
            .await
            .is_err());
        drop(reader);
        assert!(tokio::time::timeout(Duration::from_secs(1), resume)
            .await
            .is_ok());
    }

    #[test]
    fn intentionally_suspended_setup_still_recognizes_selected_agents() {
        let mut doc = json!({"tools": [{"selected": true, "governed": false}]});
        assert!(!governed(&doc));
        doc["protection_suspended"] = json!(true);
        assert!(governed(&doc));
        doc["tools"][0]["selected"] = json!(false);
        assert!(!governed(&doc));
    }

    fn request() -> SetupRequest {
        serde_json::from_value(json!({"providers":["codex"],"mode":"standalone","default_model":{"provider":"codex","model":"model","effort":"default"},"notifications":false,"analytics":false})).unwrap()
    }
    #[test]
    fn enrollment_requests_no_provider_hook_operations() {
        assert_eq!(AdminPhase::Enrollment.input(), json!({"args":["admin-hooks-plan", "--enrollment"]}));
        assert_eq!(AdminPhase::Hooks.input(), json!({"args":["admin-hooks-plan"]}));
    }
    #[test]
    fn plans_one_stage_per_agent_and_two_for_an_organization() {
        let migrate = u32::from(cfg!(target_os = "macos"));
        let mut r = request();
        assert_eq!(planned_stages(&r), 7 + migrate);
        r.providers.push("claude-code".into());
        assert_eq!(planned_stages(&r), 8 + migrate);
        r.mode = "org".into();
        assert_eq!(planned_stages(&r), 10 + migrate);
    }
    #[test]
    fn setup_uses_the_target_device_and_approval_prompt() {
        let windows = setup_wording("windows");
        assert_eq!(windows.checking, "Checking your PC");
        assert!(windows.hooks_approval.contains("Windows administrator prompt"));
        assert!(windows.notifications.contains("Windows Settings"));
        let mac = setup_wording("macos");
        assert_eq!(mac.checking, "Checking your Mac");
        assert!(mac.hooks_approval.contains("macOS prompt"));
        assert!(mac.notifications.contains("System Settings"));
    }
    #[test]
    fn progress_counts_stages_but_only_completion_fills_it() {
        let mut p = Progress { done: 0, total: 3, label: String::new() };
        let checking = setup_wording(std::env::consts::OS).checking;
        advance(&mut p, checking);
        assert_eq!((p.done, p.label.as_str()), (0, checking));
        advance(&mut p, "Installing Catalyst");
        advance(&mut p, "Protecting Codex");
        assert_eq!(p.done, 2);
        // More stages than planned hold the bar short of full instead of overrunning it.
        advance(&mut p, "Saving setup");
        assert_eq!(p.done, 2);
    }
    #[test]
    fn rejects_duplicate_providers_and_unselected_models() {
        let mut r = request();
        assert!(validate(&r).is_ok());
        r.providers.push("codex".into());
        assert!(validate(&r).is_err());
        r.providers.pop();
        r.default_model.provider = "muse".into();
        assert!(validate(&r).is_err());
    }
    #[test]
    fn a_claude_model_may_check_a_protected_claude_code() {
        let mut r = request();
        r.providers = vec!["claude-code".into(), "codex".into()];
        r.default_model.provider = "claude-code".into();
        assert!(validate(&r).is_ok());
    }
    #[test]
    fn rejects_insecure_organization_addresses_before_begin() {
        let mut r = request();
        r.mode = "org".into();
        assert!(validate(&r).is_err());
        r.organization = Some(Organization {
            backend_url: "http://example.com".into(),
            core_url: "https://example.com".into(),
            organization: "company".into(),
        });
        assert!(validate(&r).is_err());
        r.organization.as_mut().unwrap().backend_url = "https://example.com".into();
        assert!(validate(&r).is_ok());
    }
    #[test]
    fn changed_prerequisites_refuse_before_installation() {
        let r = request();
        let mut doc = json!({"tools":[{"provider":"codex","installed":true,"sign_in":"signed_in"}],
            "checker_options":[{"provider":"codex","available":true,"models":[{"model":"model","efforts":["default"]}]}]});
        assert!(verify_prerequisites(&r, &doc).is_ok());
        doc["tools"][0]["installed"] = json!(false);
        assert!(verify_prerequisites(&r, &doc).is_err());
        doc["tools"][0]["installed"] = json!(true);
        doc["checker_options"][0]["available"] = json!(false);
        assert!(verify_prerequisites(&r, &doc).is_err());
        doc["checker_options"][0]["available"] = json!(true);
        doc["setup_blocked_reason"] = json!("Existing proxy requires administrator restoration");
        assert_eq!(
            verify_prerequisites(&r, &doc).unwrap_err(),
            "Existing proxy requires administrator restoration"
        );
    }
    #[test]
    fn uninstall_waits_for_durable_recovery_and_allows_legacy_cleanup() {
        for document in [
            json!({"recovery_required":true,"transaction":"attempt"}),
            json!({"recovery_required":true}),
            json!({}),
        ] {
            assert!(cleanup_allowed(&document).is_err());
        }
        // No journal, and journals whose watchdog reached a terminal state,
        // both project recovery_required:false from the bundled CLI.
        assert!(cleanup_allowed(&json!({"recovery_required":false,"tools":[]})).is_ok());
    }
    #[test]
    fn setup_runs_only_the_hooks_plan_init_hands_back() {
        let s = |v: &[&str]| v.iter().map(|a| a.to_string()).collect::<Vec<_>>();
        const HOOKS: &str = "/Users/dev/.openbox/admin/plan-hooks.json";
        const PROXY: &str = "/Users/dev/.openbox/admin/plan-proxy.json";
        let init = s(&["init", "--provider", "claude-code", "--standalone"]);
        // No plan at all: nothing to run.
        assert_eq!(admitted_plan(&init, None, None, None, false), Ok(None));
        // The hooks step's plan is handed back to run.
        assert_eq!(
            admitted_plan(&init, None, Some(HOOKS), Some(HOOKS), true),
            Ok(Some(HOOKS.to_string()))
        );
        // Any other plan from init, or a pending step with no hooks plan, is refused.
        assert!(admitted_plan(&init, None, Some(PROXY), Some(HOOKS), true).is_err());
        assert!(admitted_plan(&init, Some(PROXY), Some(HOOKS), Some(HOOKS), true).is_err());
        assert!(admitted_plan(&init, None, None, None, true).is_err());
        // Another command never gets an administrator step from setup.
        let lms = s(&["lms", "migrate"]);
        assert!(admitted_plan(&lms, None, Some(HOOKS), Some(HOOKS), true).is_err());
        // admin-finalize may name the plan it confirms, and nothing else.
        let finalize = s(&["admin-finalize", "--plan", HOOKS]);
        assert_eq!(
            admitted_plan(&finalize, None, Some(HOOKS), None, false),
            Ok(None)
        );
        assert!(admitted_plan(&finalize, None, Some(PROXY), None, false).is_err());
        assert!(admitted_plan(&finalize, None, None, None, true).is_err());
    }
    use crate::admin::AdminStepError;

    /// The setup screen offers Remove for, and names, these agents' hooks.
    fn assert_names_remaining_hooks(view: &RollbackView, agents: &str, providers: &[&str]) {
        assert_eq!(view.phase, "rolled_back", "{view:?}");
        assert!(
            view.message.contains(&format!(
                "Administrator-owned hooks for {agents} are still installed"
            )),
            "{view:?}"
        );
        assert!(view.message.contains("Remove"), "{view:?}");
        assert!(!view.message.contains("were restored"), "{view:?}");
        assert!(!view.error.contains("were restored"), "{view:?}");
        assert_eq!(view.admin_cleanup, providers, "{view:?}");
    }

    /// Runs one agent's administrator step through setup's bookkeeping, as
    /// approve_hooks_plan does, and returns setup's error if it failed.
    fn hooks_step(
        applied: &mut Vec<String>,
        provider: &str,
        step: Result<(), AdminStepError>,
        finalized: Option<bool>,
    ) -> Option<String> {
        if step_applied(&step, finalized) && !applied.iter().any(|p| p == provider) {
            applied.push(provider.to_owned());
        }
        step.err().map(|e| e.message)
    }

    fn declined() -> AdminStepError {
        AdminStepError {
            permission_denied: true,
            message: "You closed the administrator prompt, so nothing changed.".into(),
            may_have_applied: false,
        }
    }

    // (a) Two agents: the first's prompt was approved, the second's cancelled.
    #[test]
    fn a_cancelled_second_prompt_names_the_first_agents_hooks() {
        let mut applied = Vec::new();
        assert_eq!(
            hooks_step(&mut applied, "claude-code", Ok(()), Some(true)),
            None
        );
        let error = hooks_step(&mut applied, "codex", Err(declined()), None).unwrap();
        assert_eq!(applied, ["claude-code"]);
        // The CLI's live check agrees.
        let view = rollback_view(
            error.clone(),
            Ok((vec![], Some(json!(["claude-code"])))),
            &applied,
        );
        assert_names_remaining_hooks(&view, "Claude Code", &["claude-code"]);
        assert!(!view.message.contains("Codex"), "{view:?}");
        // An older CLI that reports nothing: this app still knows.
        let view = rollback_view(error, Ok((vec![], None)), &applied);
        assert_names_remaining_hooks(&view, "Claude Code", &["claude-code"]);
    }

    // (b) Cancel while the prompt is open: it is killed, but the developer may
    // already have approved it.
    #[test]
    fn cancel_during_the_prompt_names_hooks_the_approval_installed() {
        let interrupted = || AdminStepError {
            permission_denied: false,
            message: "Setup was cancelled while the administrator prompt was open.".into(),
            may_have_applied: true,
        };
        // admin-finalize read the hooks back: approved before the kill landed.
        let mut applied = Vec::new();
        let error =
            hooks_step(&mut applied, "claude-code", Err(interrupted()), Some(true)).unwrap();
        let view = rollback_view(error, Ok((vec![], Some(json!([])))), &applied);
        assert_names_remaining_hooks(&view, "Claude Code", &["claude-code"]);

        // Finalize could not confirm them, but the CLI finds them installed.
        let mut applied = Vec::new();
        let error =
            hooks_step(&mut applied, "claude-code", Err(interrupted()), Some(false)).unwrap();
        assert!(applied.is_empty());
        let view = rollback_view(error, Ok((vec![], Some(json!(["claude-code"])))), &applied);
        assert_names_remaining_hooks(&view, "Claude Code", &["claude-code"]);

        // Cancelled before any approval: nothing is installed or offered.
        let view = rollback_view(
            "Setup was cancelled".into(),
            Ok((vec![], Some(json!([])))),
            &applied,
        );
        assert_eq!(
            view.message,
            "Local setup changes were restored. You can try again."
        );
        assert!(view.admin_cleanup.is_empty());
    }

    // (c) Verify fails after the administrator step installed the hooks.
    #[test]
    fn a_verify_failure_after_the_administrator_step_names_its_hooks() {
        let mut applied = Vec::new();
        assert_eq!(
            hooks_step(&mut applied, "claude-code", Ok(()), Some(true)),
            None
        );
        assert_eq!(hooks_step(&mut applied, "codex", Ok(()), Some(true)), None);
        let view = rollback_view(
            "scanner readiness: not listening".into(),
            Ok((
                vec![json!({"provider":"codex"})],
                Some(json!(["claude-code", "codex"])),
            )),
            &applied,
        );
        assert_names_remaining_hooks(&view, "Claude Code and Codex", &["claude-code", "codex"]);
        assert!(
            view.message.contains("1 organization registration(s)"),
            "{view:?}"
        );
        assert!(view.error.starts_with("scanner readiness: not listening\n"));

        // Restoration itself failed: the hooks are still named.
        let view = rollback_view(
            "verify failed".into(),
            Err("journal locked".into()),
            &applied,
        );
        assert_eq!(view.phase, "recovery_required");
        assert!(view
            .message
            .contains("Administrator-owned hooks for Claude Code and Codex are still installed"));
        assert_eq!(view.admin_cleanup, ["claude-code", "codex"]);
    }

    #[test]
    fn three_agents_are_listed_in_one_sentence() {
        let all = ["claude-code", "codex", "muse"].map(String::from);
        assert_eq!(agent_list(&all), "Claude Code, Codex and Muse Code");
        assert_eq!(agent_list(&all[..1]), "Claude Code");
        assert_eq!(agent_list(&[]), "");
    }

    // The CLI raises Windows' prompt itself: a declined prompt and an account
    // that cannot approve it read as such, not as a step that could not
    // start, and say nothing changed.
    #[test]
    fn a_refused_plan_prompt_reads_by_its_code() {
        let outcome = |code: &str| {
            let mut planned = PlannedAdminStep::default();
            planned.read(&json!({"schema_version":1,"event":"step","name":"engine","status":"done"}).to_string());
            planned.read(
                &json!({"schema_version":1,"event":"error","code":code,"message":"the administrator step was declined"})
                    .to_string(),
            );
            let (code, message) = planned.error.expect("the error event is read");
            plan_failure(&code, message)
        };
        for (code, kind, prompted) in [
            ("cancelled", "cancelled", true),
            ("not_admin", "not_admin", true),
            ("engine_signature", "engine_signature", false),
            ("failed", "failed", false),
            ("bad_providers", "failed", false),
            ("", "failed", false),
        ] {
            let out = outcome(code);
            assert_eq!(out.kind.as_deref(), Some(kind), "{code}");
            assert_eq!(out.prompted, prompted, "{code}");
            assert!(!out.ok && !out.may_have_applied, "{code}: {out:?}");
            assert_eq!(out.detail.as_deref(), Some("the administrator step was declined"));
        }
    }

    #[test]
    fn only_inits_managed_hooks_step_is_the_hooks_plan() {
        let step = |name: &str, status: &str| json!({"schema_version":1,"event":"step","name":name,"status":status,"plan":"/p.json"});
        assert!(hooks_admin_step(&step("managed_hooks", "needs_admin")));
        assert!(!hooks_admin_step(&step("system_proxy", "needs_admin")));
        assert!(!hooks_admin_step(&step("managed_hooks", "done")));
        assert!(!hooks_admin_step(
            &json!({"name":"managed_hooks","status":"needs_admin"})
        ));
    }
}
