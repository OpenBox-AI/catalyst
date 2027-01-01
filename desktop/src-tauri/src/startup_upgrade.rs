//! Prepare the installed helper, store, and protection before starting desktop readers.

use std::fs;
use std::io::ErrorKind;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use rusqlite::OptionalExtension;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use tauri::{AppHandle, Emitter, Manager};
use tokio::time::Instant;

use crate::{install, setup, store};

const EVENT: &str = "openbox://startup-upgrade";
const ENGINE_EVENT: &str = "openbox://managed-engine";
const PENDING: &str = "desktop-upgrade-pending.json";
const PREPARING_PROTECTION: &str = "preparing_protection";
const UPDATING: &str = "updating";
const STARTUP_LIMIT: Duration = Duration::from_secs(60);
const STARTUP_TIMEOUT: &str = "startup_timeout";
const USE_NEWER_APP: &str =
    "The installed Catalyst helper or store needs a matching or newer Catalyst app.";

/// Why startup is blocked, when the screen should say something other than
/// a failed update.
const GOVERNED_SESSION: &str = "governed_session";
#[cfg(target_os = "macos")]
const OPENED_FROM_AGENT: &str = "Catalyst was opened from a coding agent’s session, so it won’t change anything. Quit Catalyst and open it from the Dock or Finder.";
#[cfg(windows)]
const OPENED_FROM_AGENT: &str = "Catalyst was opened from a coding agent’s session, so it won’t change anything. Quit Catalyst and open it from the Start menu.";
#[cfg(not(any(target_os = "macos", windows)))]
const OPENED_FROM_AGENT: &str = "Catalyst was opened from a coding agent’s session, so it won’t change anything. Quit Catalyst and open it from your applications menu.";

#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct Status {
    phase: &'static str,
    message: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    reason: Option<&'static str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    retry_pending: Option<bool>,
}

impl Default for Status {
    fn default() -> Self {
        Self::new("checking", "Checking your Catalyst setup…")
    }
}

impl Status {
    fn new(phase: &'static str, message: impl Into<String>) -> Self {
        Self {
            phase,
            message: message.into(),
            reason: None,
            retry_pending: None,
        }
    }

    fn timed_out(retry_pending: bool) -> Self {
        Self {
            reason: Some(STARTUP_TIMEOUT),
            retry_pending: Some(retry_pending),
            ..Self::new(
                "blocked",
                if retry_pending {
                    "Catalyst needs more time to finish its current work."
                } else {
                    "Catalyst could not finish checking protection. Try again."
                },
            )
        }
    }

    fn helper_ready(&self) -> bool {
        matches!(self.phase, PREPARING_PROTECTION | "ready")
    }
}

#[derive(Default)]
pub struct StartupUpgrade {
    status: Mutex<Status>,
    managed_engine: Mutex<ManagedEngineStatus>,
    serial: Arc<tokio::sync::Mutex<()>>,
    closing: AtomicBool,
    quit: tokio::sync::Notify,
    jev_started: AtomicBool,
}

#[derive(Clone, Debug, Default, PartialEq, Eq, Deserialize, Serialize)]
pub struct ManagedEngineStatus {
    state: String,
    #[serde(default)]
    message: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    components: Vec<ManagedEngineComponent>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    recovery_impact: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Eq, Deserialize, Serialize)]
struct ManagedEngineComponent {
    name: String,
    state: String,
}

async fn inspect_managed_engine(app: &AppHandle) -> Result<ManagedEngineStatus, String> {
    setup::inspect_managed_engine(app)
        .await
        .and_then(|value| serde_json::from_value(value).map_err(|error| error.to_string()))
}

impl ManagedEngineStatus {
    fn blocked(message: String) -> Self {
        Self {
            state: "blocked".into(),
            message,
            ..Self::default()
        }
    }

    /// Marks an update the app tries by itself, before a window can offer it.
    /// Only macOS has the service that installs it without a prompt.
    fn begin_background_update(&mut self, macos: bool) -> bool {
        let begin = macos && self.state == "available";
        if begin {
            self.state = UPDATING.into();
            self.message = "Updating Catalyst’s checks…".into();
        }
        begin
    }
}

/// Lets the root service install newer checks after the workspace opens. When
/// it can't, the status goes back to an update the developer approves.
async fn update_in_background(app: AppHandle) {
    let state = app.state::<StartupUpgrade>();
    let _serial = state.serial.lock().await;
    // Shared: the workspace is already open and reads its data meanwhile. This
    // still keeps out setup, restore and uninstall.
    let operation = setup::wait_ordinary_operation(&app).await;
    if state.closing.load(Ordering::SeqCst)
        || state.managed_engine.lock().unwrap().state != UPDATING
    {
        return;
    }
    let ready = operation.is_ok()
        && !setup::recovery_pending(&app)
        && crate::backup::recovery_allows_operation(&app);
    let updated = if ready {
        // The root service finishes or rolls back by itself, so quitting does
        // not wait for its answer.
        let Some(answer) = state
            .until_quit(setup::auto_update_managed_engine(&app))
            .await
        else {
            return;
        };
        answer
            .and_then(|value| serde_json::from_value(value).map_err(|error| error.to_string()))
            .ok()
    } else {
        None
    };
    let status = match updated {
        Some(status) => status,
        None => inspect_managed_engine(&app)
            .await
            .unwrap_or_else(ManagedEngineStatus::blocked),
    };
    *state.managed_engine.lock().unwrap() = status.clone();
    let _ = app.emit(ENGINE_EVENT, &status);
    if status.state == "current" {
        warm_jev_once(&app);
    }
}

#[tauri::command]
pub fn managed_engine_status(app: AppHandle) -> ManagedEngineStatus {
    app.state::<StartupUpgrade>()
        .managed_engine
        .lock()
        .unwrap()
        .clone()
}

#[tauri::command]
pub async fn reconcile_managed_engine(
    app: AppHandle,
    update: bool,
    recover: Option<bool>,
) -> Result<ManagedEngineStatus, String> {
    let recover = recover.unwrap_or(false);
    let state = app.state::<StartupUpgrade>();
    let _serial = state
        .serial
        .try_lock()
        .map_err(|_| "Another Catalyst operation is in progress")?;
    // Recovery replaces the approval key, and a Windows update replaces the
    // approval service. Both need the setup gate alone.
    let _operation = setup::wait_engine_operation(&app, recover || cfg!(windows)).await?;
    if state.closing.load(Ordering::SeqCst) || setup::recovery_pending(&app) {
        return Err("Finish the current Catalyst operation before updating protection.".into());
    }
    let mut status = inspect_managed_engine(&app)
        .await
        .unwrap_or_else(ManagedEngineStatus::blocked);
    let needs_recovery = status.state == "recovery" && status.recovery_impact.is_some();
    let needs_update = matches!(status.state.as_str(), "available" | "recovery")
        && status.recovery_impact.is_none();
    if (recover && needs_recovery) || (update && needs_update) {
        let result = setup::update_managed_engine(&app, recover).await;
        status = inspect_managed_engine(&app)
            .await
            .unwrap_or_else(ManagedEngineStatus::blocked);
        match result {
            Ok(None) if status.state == "current" => {}
            Ok(Some(message)) => status.message = message,
            Ok(None) => {
                status.state = "recovery".into();
                status.message = "Catalyst could not confirm the managed protection update. Check again or retry the update.".into();
            }
            Err(message) => {
                if matches!(status.state.as_str(), "current" | "available" | "recovery") {
                    status.state = "recovery".into();
                }
                status.message = message;
            }
        }
    }
    *state.managed_engine.lock().unwrap() = status.clone();
    if status.state == "current" {
        warm_jev_once(&app);
    }
    Ok(status)
}

fn publish_status(app: &AppHandle, status: Status) -> Status {
    *app.state::<StartupUpgrade>().status.lock().unwrap() = status.clone();
    let _ = app.emit(EVENT, &status);
    status
}

#[tauri::command]
pub fn startup_upgrade_status(app: AppHandle) -> Status {
    app.state::<StartupUpgrade>().status.lock().unwrap().clone()
}

#[tauri::command]
pub async fn retry_startup_upgrade(app: AppHandle) -> Status {
    prepare_workspace(&app, true).await
}

pub(crate) fn require_ready(app: &AppHandle) -> Result<(), String> {
    if let Some(state) = app.try_state::<StartupUpgrade>() {
        let status = state.status.lock().unwrap();
        if !status.helper_ready() {
            return Err(status.message.clone());
        }
    }
    Ok(())
}

pub(crate) fn workspace_ready(app: &AppHandle) -> bool {
    app.try_state::<StartupUpgrade>()
        .is_none_or(|state| state.status.lock().unwrap().phase == "ready")
}

pub(crate) fn busy(app: &AppHandle) -> bool {
    app.state::<StartupUpgrade>().serial.try_lock().is_err()
}

pub(crate) async fn shutdown(app: &AppHandle) {
    let state = app.state::<StartupUpgrade>();
    state.closing.store(true, Ordering::SeqCst);
    state.quit.notify_one();
    let _operation = state.serial.lock().await;
}

pub(crate) async fn prepare_workspace(app: &AppHandle, retry: bool) -> Status {
    let state = app.state::<StartupUpgrade>();
    let Ok(serial) = state.serial.clone().try_lock_owned() else {
        return startup_upgrade_status(app.clone());
    };
    let current = startup_upgrade_status(app.clone());
    if (!retry && current.phase != "checking") || state.closing.load(Ordering::SeqCst) {
        return current;
    }
    let attempt = StartupAttempt::new();
    publish_status(app, Status::default());
    let (send, receive) = tokio::sync::oneshot::channel();
    let worker_app = app.clone();
    // The startup work outlives the UI request if it needs to finish a swap,
    // rollback or other protected operation. Retain the same lock throughout.
    tauri::async_runtime::spawn(async move {
        let app = &worker_app;
        let mut send = Some(send);
        let outcome = watch_attempt(attempt.deadline, inspect(app, &attempt), || {
            let status = publish_status(app, Status::timed_out(true));
            if let Some(send) = send.take() {
                let _ = send.send(status);
            }
        })
        .await;
        let (status, mut engine) = outcome.unwrap_or_else(|| (Status::timed_out(false), None));
        let resume = engine.is_some();
        let current = engine.as_ref().is_some_and(|e| e.state == "current");
        let update = engine
            .as_mut()
            .is_some_and(|e| e.begin_background_update(cfg!(target_os = "macos")));
        if let Some(engine) = engine {
            *app.state::<StartupUpgrade>().managed_engine.lock().unwrap() = engine;
        }
        // Enable retry only after the attempt has released its operation gate.
        // Keep the status lock through the event so a new attempt cannot
        // publish its checking phase before this attempt's terminal event.
        {
            let state = app.state::<StartupUpgrade>();
            let mut current = state.status.lock().unwrap();
            *current = status.clone();
            drop(serial);
            let _ = app.emit(EVENT, &status);
        }
        if current {
            warm_jev_once(app);
        }
        if update {
            // Automatic resume needs the setup gate alone. Waiting for it
            // behind the update would block every read of the workspace.
            let app = app.clone();
            tauri::async_runtime::spawn(async move {
                crate::protection::startup(&app).await;
                update_in_background(app).await;
            });
        } else if resume {
            crate::protection::ready_to_inspect(app);
        }
        if let Some(send) = send {
            let _ = send.send(status);
        }
    });
    receive
        .await
        .unwrap_or_else(|_| startup_upgrade_status(app.clone()))
}

impl StartupUpgrade {
    /// The result of `work`, or None as soon as Catalyst quits.
    async fn until_quit<T>(&self, work: impl std::future::Future<Output = T>) -> Option<T> {
        tokio::select! {
            result = work => Some(result),
            _ = self.quit.notified() => None,
        }
    }

    fn claim_jev_start(&self, setup_ready: bool) -> bool {
        setup_ready
            && self.status.lock().unwrap().phase == "ready"
            && !self.closing.load(Ordering::SeqCst)
            && !self.jev_started.swap(true, Ordering::SeqCst)
    }
}

// Called after a verified startup, managed update, or committed setup.
// Keep the private launcher outside the webview command allowlist.
pub(crate) fn warm_jev_once(app: &AppHandle) {
    if !app
        .state::<StartupUpgrade>()
        .claim_jev_start(setup::ready(app))
    {
        return;
    }
    let app = app.clone();
    tauri::async_runtime::spawn(async move {
        if !launch_jev(&app).await {
            // A later verified setup or reconcile may have a usable engine.
            app.state::<StartupUpgrade>()
                .jev_started
                .store(false, Ordering::SeqCst);
        }
    });
}

async fn launch_jev(app: &AppHandle) -> bool {
    let Ok(paths) = install::app_paths(app) else {
        return false;
    };
    let command = crate::argv::Command {
        argv: vec!["jev-warmup".into()],
        mutating: false,
    };
    let runner = app.state::<Arc<crate::cli::Runner>>();
    runner
        .run(&paths.bundled_cli, &command, None, |_| {})
        .await
        .is_ok_and(|exit| exit.code == Some(0))
}

async fn watch_attempt<T>(
    deadline: Instant,
    work: impl std::future::Future<Output = T>,
    on_timeout: impl FnOnce(),
) -> Option<T> {
    tokio::pin!(work);
    tokio::select! {
        biased;
        _ = tokio::time::sleep_until(deadline) => {
            on_timeout();
            work.await;
            None
        }
        result = &mut work => (Instant::now() < deadline).then_some(result),
    }
}

struct StartupAttempt {
    deadline: Instant,
    unix_deadline_ms: u128,
}

impl StartupAttempt {
    fn new() -> Self {
        Self {
            deadline: Instant::now() + STARTUP_LIMIT,
            unix_deadline_ms: (std::time::SystemTime::now() + STARTUP_LIMIT)
                .duration_since(std::time::UNIX_EPOCH)
                .unwrap_or_default()
                .as_millis(),
        }
    }

    fn check(&self) -> Result<(), String> {
        if Instant::now() >= self.deadline {
            return Err(Status::timed_out(false).message);
        }
        Ok(())
    }

    async fn read<T>(
        &self,
        work: impl std::future::Future<Output = Result<T, String>>,
    ) -> Result<T, String> {
        tokio::time::timeout_at(self.deadline, work)
            .await
            .unwrap_or_else(|_| Err(Status::timed_out(false).message))
    }
}

async fn inspect(
    app: &AppHandle,
    attempt: &StartupAttempt,
) -> (Status, Option<ManagedEngineStatus>) {
    if let Err(error) = crate::backup::inspect_startup_until(app, Some(attempt.deadline)).await {
        return (Status::new("blocked", error), None);
    }
    if let Some(status) = after_backup_inspection(
        crate::backup::opened_from_agent_session(app),
        crate::backup::recovery_allows_operation(app),
    ) {
        return (status, None);
    }
    let result = async {
        attempt.check()?;
        let _operation = attempt
            .read(async { Ok(setup::wait_exclusive_operation(app).await) })
            .await?;
        if attempt.read(setup::inspect_cleanup_journal(app)).await?["recovery_required"] == true {
            return Ok(());
        }
        let mut doc = attempt.read(setup::inspect_prerequisites(app)).await?;
        if doc["recovery_required"] == false {
            reconcile(app, &doc, attempt).await?;
        }
        attempt.check()?;
        setup::record_prerequisites(app, &mut doc, None);
        attempt
            .read(async {
                setup::after_startup(app).await;
                Ok(())
            })
            .await
    }
    .await;
    if let Err(error) = result.and_then(|()| attempt.check()) {
        return (Status::new("blocked", error), None);
    }
    if setup::recovery_pending(app) {
        // Setup recovery owns any partially installed protection.
        return (Status::new("ready", ""), None);
    }
    publish_status(
        app,
        Status::new(PREPARING_PROTECTION, "Verifying protection…"),
    );
    // Protection takes its own Setup guard. Administrator work is deferred
    // until the workspace opens, and any local recovery already underway can finish.
    if let Err(error) = crate::protection::verify_on_startup(app, attempt.deadline).await {
        return (Status::new("blocked", error), None);
    }
    if attempt.check().is_err() {
        return (Status::timed_out(false), None);
    }
    match attempt.read(inspect_managed_engine(app)).await {
        Ok(engine) => (Status::new("ready", ""), Some(engine)),
        Err(error) => (
            Status::new(
                "blocked",
                format!("Could not check installed Catalyst protection. {error}"),
            ),
            None,
        ),
    }
}

/// The startup state the backup recovery check decides, or None to go on
/// preparing the helper. An app opened from a governed agent session inherits
/// the agent's environment, so the CLI refuses every change; startup says so
/// and stops, instead of reporting a recovery it could not check.
fn after_backup_inspection(
    opened_from_agent_session: bool,
    recovery_allows_operation: bool,
) -> Option<Status> {
    if opened_from_agent_session {
        return Some(Status {
            reason: Some(GOVERNED_SESSION),
            ..Status::new("blocked", OPENED_FROM_AGENT)
        });
    }
    // A pending restore has its own recovery UI and owns any staged store.
    if !recovery_allows_operation {
        return Some(Status::new("ready", ""));
    }
    None
}

#[derive(Clone, Debug, Deserialize, PartialEq, Eq)]
struct Compatibility {
    schema: u64,
    oldest: u64,
    read_contract: String,
}

impl Compatibility {
    fn can_open(&self, schema: u64) -> bool {
        (self.oldest..=self.schema).contains(&schema)
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
struct Helper {
    version: install::Probed,
    store: Option<Compatibility>,
    commit: Option<String>,
}

fn probe(path: &Path) -> Result<Option<Helper>, String> {
    match fs::symlink_metadata(path) {
        Err(error) if error.kind() == ErrorKind::NotFound => return Ok(None),
        Err(_) => {
            return Err("Could not inspect the Catalyst helper. Check access and retry.".into())
        }
        Ok(_) => {}
    }
    let raw = install::probe_version_document(path).map_err(|_| {
        "Could not read the Catalyst helper version. Check the installation and retry."
    })?;
    let version = install::parse_version(&raw)
        .zip(install::protection_version(&raw))
        .map(|(version, protection)| install::Probed::Version(version, protection))
        .ok_or(
            "The Catalyst helper reported an unsupported version. Use a matching or newer app.",
        )?;
    let doc: Value = serde_json::from_str(raw.trim()).map_err(|e| e.to_string())?;
    let store = doc
        .get("local_store")
        .map(|store| {
            let store: Compatibility =
                serde_json::from_value(store.clone()).map_err(|_| USE_NEWER_APP)?;
            if store.oldest == 0 || store.oldest > store.schema || store.read_contract.is_empty() {
                return Err(USE_NEWER_APP);
            }
            Ok(store)
        })
        .transpose()?;
    let commit = doc["commit"]
        .as_str()
        .filter(|value| !value.is_empty())
        .map(str::to_owned);
    Ok(Some(Helper {
        version,
        store,
        commit,
    }))
}

#[derive(Debug, PartialEq, Eq)]
struct Store {
    schema: u64,
    read_contract: Option<String>,
}

fn inspect_store(path: &Path) -> Result<Option<Store>, String> {
    const ERROR: &str = "Could not read the local Catalyst store schema. Check access and retry.";
    match fs::symlink_metadata(path) {
        Err(error) if error.kind() == ErrorKind::NotFound => return Ok(None),
        Err(_) => return Err(ERROR.into()),
        Ok(_) => {}
    }
    let conn = store::open_read_only(path).map_err(|_| ERROR)?;
    // FinOps may write the shared store before readindex initializes its own
    // schema. The CLI handles that initialization and preserves FinOps data.
    let uninitialized: bool = conn
        .query_row(
            "SELECT NOT EXISTS(SELECT 1 FROM sqlite_master WHERE type IN ('table', 'view') \
             AND name NOT GLOB 'sqlite_*' AND name NOT GLOB 'finops_*')",
            [],
            |r| r.get(0),
        )
        .map_err(|_| ERROR)?;
    if uninitialized {
        return Ok(None);
    }
    let schema: String = conn
        .query_row(
            "SELECT value FROM meta WHERE key='schema_version'",
            [],
            |r| r.get(0),
        )
        .map_err(|_| ERROR)?;
    let version = schema.parse::<u64>().map_err(|_| ERROR)?;
    if version == 0 || version.to_string() != schema {
        return Err(ERROR.into());
    }
    let read_contract = conn
        .query_row(
            "SELECT value FROM meta WHERE key='read_contract'",
            [],
            |r| r.get(0),
        )
        .optional()
        .map_err(|_| ERROR)?;
    Ok(Some(Store {
        schema: version,
        read_contract,
    }))
}

#[derive(Debug, PartialEq, Eq)]
struct Action {
    replace: bool,
    retain_newer: bool,
    schema: u64,
    current: bool,
}

fn select_action(
    bundled: &Helper,
    installed: Option<&Helper>,
    store: Option<&Store>,
    same_binary: impl FnOnce() -> Result<bool, String>,
) -> Result<Action, String> {
    let bundle = bundled
        .store
        .as_ref()
        .filter(|caps| caps.read_contract == store::READ_CONTRACT)
        .ok_or("The bundled Catalyst helper cannot verify this app’s store compatibility.")?;
    let (bundle_version, bundle_protection) = match &bundled.version {
        install::Probed::Version(version, protection) => (version, protection),
        _ => unreachable!("helper probes always have a version"),
    };
    let mut replace = true;
    let mut target = bundle;
    let mut retain_newer = false;
    if let Some(installed) = installed {
        let (version, protection) = match &installed.version {
            install::Probed::Version(version, protection) => (version, protection),
            _ => unreachable!("helper probes always have a version"),
        };
        let newer = version.cmp_precedence(bundle_version).is_gt()
            || installed
                .store
                .as_ref()
                .is_some_and(|caps| caps.schema > bundle.schema);
        if newer {
            retain_newer = true;
            target = installed
                .store
                .as_ref()
                .filter(|caps| caps.read_contract == bundle.read_contract)
                .ok_or(USE_NEWER_APP)?;
            replace = false;
        } else if let Some(caps) = installed.store.as_ref() {
            if caps.schema == bundle.schema && caps.read_contract == bundle.read_contract {
                let older_version = version.cmp_precedence(bundle_version).is_lt();
                let different_dev_build = install::is_dev(bundle_version)
                    && bundled.commit.is_some()
                    && installed.commit != bundled.commit;
                // Repackaging can change bytes without changing version metadata.
                // Select the actual executable before checking its store read floor.
                replace = protection < bundle_protection
                    || older_version
                    || different_dev_build
                    || !same_binary()?;
                if !replace {
                    target = caps;
                }
            }
        }
        if replace && protection > bundle_protection {
            return Err(USE_NEWER_APP.into());
        }
    }
    let current = match store {
        None => false,
        Some(store) if store.schema == target.schema => {
            if store.read_contract.as_deref() != Some(target.read_contract.as_str()) {
                return Err(USE_NEWER_APP.into());
            }
            true
        }
        Some(store) => {
            if target.schema != bundle.schema || !target.can_open(store.schema) {
                return Err(USE_NEWER_APP.into());
            }
            if store
                .read_contract
                .as_deref()
                .is_some_and(|found| found != target.read_contract)
            {
                return Err(USE_NEWER_APP.into());
            }
            false
        }
    };
    if target.schema > bundle.schema && !current {
        return Err(USE_NEWER_APP.into());
    }
    Ok(Action {
        replace,
        retain_newer,
        schema: target.schema,
        current,
    })
}

fn action_with_binary_identity(
    bundled: &Helper,
    installed: Option<&Helper>,
    store: Option<&Store>,
    bundled_path: &Path,
    stable_path: &Path,
) -> Result<Action, String> {
    select_action(bundled, installed, store, || {
        install::same_binary(bundled_path, stable_path)
            .map_err(|error| format!("Could not compare the Catalyst helper with this app: {error}"))
    })
}

fn app_home(paths: &install::Paths) -> Result<PathBuf, String> {
    install::openbox_home(std::env::var("OPENBOX_HOME").ok(), Some(paths.home.clone()))
        .ok_or_else(|| "Could not locate the Catalyst home.".into())
}

/// Explicit settings replacements also preserve the store schema floor.
pub(crate) async fn check_replacement(app: &AppHandle) -> Result<(), String> {
    let paths = install::app_paths(app)?;
    tauri::async_runtime::spawn_blocking(move || {
        // The caller holds the Setup lock. Compare compatibility against
        // the recovered set before opening another installation transaction.
        install::recover_binaries(&paths).map_err(|error| error.to_string())?;
        let bundled = probe(&paths.bundled_cli)?
            .and_then(|helper| helper.store)
            .ok_or("The bundled Catalyst helper cannot verify store compatibility.")?;
        let stable = install::stable_dir(&paths.home).join(install::CLI_NAME);
        let installed = probe(&stable)?.and_then(|helper| helper.store);
        let on_disk = inspect_store(&store::store_path(&app_home(&paths)?))?;
        if installed.is_some_and(|caps| caps.schema > bundled.schema)
            || on_disk.is_some_and(|store| {
                !bundled.can_open(store.schema)
                    || (store.schema == bundled.schema
                        && store.read_contract.as_deref() != Some(bundled.read_contract.as_str()))
            })
        {
            return Err(USE_NEWER_APP.into());
        }
        Ok(())
    })
    .await
    .map_err(|e| e.to_string())?
}

fn pending(home: &Path) -> Result<bool, String> {
    match fs::read(home.join(PENDING)) {
        Ok(body) if serde_json::from_slice::<u64>(&body).ok() == Some(1) => Ok(true),
        Ok(_) => Err("The pending Catalyst upgrade could not be read.".into()),
        Err(error) if error.kind() == ErrorKind::NotFound => Ok(false),
        Err(error) => Err(format!(
            "Could not read the pending Catalyst upgrade: {error}"
        )),
    }
}

async fn reconcile(app: &AppHandle, doc: &Value, attempt: &StartupAttempt) -> Result<(), String> {
    let paths = install::app_paths(app)?;
    let home = app_home(&paths)?;
    let pending = pending(&home)?;
    let configured = setup::configured(app, doc);
    if !pending && !configured {
        return Ok(());
    }
    let store_path = store::store_path(&home);
    let stable = install::stable_dir(&paths.home).join(install::CLI_NAME);
    let paths = tauri::async_runtime::spawn_blocking(move || {
        // A Windows swap can be interrupted after moving the previous CLI
        // aside. Recover the set before using stable version evidence.
        install::recover_binaries(&paths).map_err(|error| error.to_string())?;
        Ok::<_, String>(paths)
    })
    .await
    .map_err(|e| e.to_string())??;
    attempt.check()?;
    let (paths, stable, store_path, bundled, installed, action, repair_companions) = attempt
        .read(async {
            tauri::async_runtime::spawn_blocking(move || {
                let store = inspect_store(&store_path)?;
                let bundled =
                    probe(&paths.bundled_cli)?.ok_or("This app has no bundled Catalyst helper.")?;
                let installed = probe(&stable)?;
                let action = action_with_binary_identity(
                    &bundled,
                    installed.as_ref(),
                    store.as_ref(),
                    &paths.bundled_cli,
                    &stable,
                )?;
                let repair_companions = !action.retain_newer
                    && !action.replace
                    && !install::companions_current(&paths).map_err(|error| error.to_string())?;
                Ok::<_, String>((
                    paths,
                    stable,
                    store_path,
                    bundled,
                    installed,
                    action,
                    repair_companions,
                ))
            })
            .await
            .map_err(|e| e.to_string())?
        })
        .await?;
    let runner = app.state::<Arc<crate::cli::Runner>>();
    let reconcile_lanes = !action.retain_newer && doc["protection_suspended"] != true;
    let binaries_need_repair = action.replace || repair_companions;
    // Once a new runtime is active, another process can open and migrate the
    // store. Only roll back to a runtime that supports the same format.
    let keep_backup = binaries_need_repair
        && (!action.replace
            || installed
                .as_ref()
                .and_then(|helper| helper.store.as_ref())
                .is_some_and(|caps| {
                    caps.schema == action.schema && caps.read_contract == store::READ_CONTRACT
                }));
    // Check registrations even on a launch that has nothing to copy. If
    // replacement is needed, the old CLI might not support check-lanes.
    let lanes_need_reconcile = reconcile_lanes
        && !binaries_need_repair
        && attempt
            .read(setup::lanes_need_reconcile(app, &runner, &stable))
            .await?;
    // check-lanes intentionally checks existing registrations. On supported
    // systems the CLI can also supply a resource lane missing from an older setup.
    let ensure_resources = ensure_resources_on_startup(
        cfg!(any(target_os = "macos", target_os = "linux")),
        configured,
        doc,
        action.retain_newer,
        async {
            attempt.check()?;
            setup::ensure_resources(app, &runner, &stable, attempt.unix_deadline_ms).await
        },
    );
    if !pending && action.current && !binaries_need_repair && !lanes_need_reconcile {
        return ensure_resources.await;
    }
    attempt.check()?;
    publish_status(app, Status::new("upgrading", "Getting protection ready…"));
    if !pending {
        crate::notify::write_state(&home, PENDING, &1)
            .map_err(|e| format!("Could not record the pending Catalyst upgrade: {e}"))?;
    }
    app.state::<Arc<store::StoreReader>>().close_connection();
    let paths = if binaries_need_repair {
        let checked_stable = stable.clone();
        let replace = action.replace;
        tauri::async_runtime::spawn_blocking(move || {
            if replace {
                let absent = install::Probed::Missing;
                let expected = (
                    &bundled.version,
                    installed.as_ref().map_or(&absent, |p| &p.version),
                );
                install::ensure_with_reason(
                    &paths,
                    &|path| match probe(path) {
                        Ok(probed)
                            if path == paths.bundled_cli && probed.as_ref() == Some(&bundled) =>
                        {
                            bundled.version.clone()
                        }
                        Ok(probed) if path != paths.bundled_cli && probed == installed => {
                            probed.map_or(install::Probed::Missing, |helper| helper.version)
                        }
                        _ => install::Probed::Unparseable,
                    },
                    Some(install::Reason::LocalStoreCompatibility),
                    Some(expected),
                    keep_backup,
                )
                .map_err(|e| e.to_string())?;
            } else {
                if !install::same_binary(&paths.bundled_cli, &checked_stable)
                    .map_err(|e| e.to_string())?
                {
                    return Err("The Catalyst helper changed during this update. Try again.".into());
                }
                install::repair_companions(&paths, keep_backup).map_err(|e| e.to_string())?;
            }
            Ok::<_, String>(paths)
        })
        .await
        .map_err(|e| e.to_string())??
    } else {
        paths
    };
    // A suspended protection operation owns lane state. The supervisor also
    // rechecks each job before acting, since its activity can change mid-launch.
    let lane_result = async {
        attempt.check()?;
        if lanes_need_reconcile
            || (reconcile_lanes
                && binaries_need_repair
                && attempt
                    .read(setup::lanes_need_reconcile(app, &runner, &stable))
                    .await?)
        {
            attempt.check()?;
            #[cfg(any(target_os = "macos", windows))]
            setup::restart_lanes_during_startup(app, &runner, &stable, attempt.unix_deadline_ms)
                .await?;
            #[cfg(not(any(target_os = "macos", windows)))]
            setup::restart_lanes(app, &runner, &stable).await?;
            attempt
                .read(install::verify_lanes(app, &runner, &stable))
                .await?;
        }
        Ok::<_, String>(())
    }
    .await;
    if keep_backup {
        if let Err(error) = lane_result {
            let restored = tauri::async_runtime::spawn_blocking(move || {
                install::recover_binaries(&paths).map_err(|error| error.to_string())
            })
            .await
            .map_err(|error| error.to_string())
            .and_then(|result| result);
            if let Err(rollback) = restored {
                return Err(format!(
                    "{error}\nCould not restore the previous Catalyst binaries: {rollback}"
                ));
            }
            if stable.is_file() {
                if let Err(rollback) = install::repair_lanes(app, &runner, &stable).await {
                    return Err(format!(
                        "{error}\nCould not restart the previous Catalyst services: {rollback}"
                    ));
                }
            }
            return Err(error);
        }
        tauri::async_runtime::spawn_blocking(move || install::commit_binaries(&paths))
            .await
            .map_err(|error| error.to_string())?
            .map_err(|error| error.to_string())?;
    } else {
        lane_result?;
    }
    attempt.check()?;
    if !action.retain_newer {
        let _ = attempt
            .read(install::observe_provider_runtime_update(app))
            .await?;
    }
    attempt.check()?;
    if !action.current {
        // The installed CLI owns migration and takes its normal VACUUM INTO backup.
        let args = ["status", "--summary", "--no-ingest"].map(str::to_owned);
        let (_, code, stderr) = install::run_quiet(&runner, &stable, &args).await?;
        if code != Some(0) {
            return Err(format!(
                "The Catalyst helper could not open the local store. {}",
                stderr.trim()
            ));
        }
    }
    let verified = attempt
        .read(async {
            tauri::async_runtime::spawn_blocking({
                let stable = stable.clone();
                move || {
                    let store = inspect_store(&store_path)?;
                    let helper = probe(&stable)?.and_then(|helper| helper.store);
                    Ok::<_, String>(
                        helper.is_some_and(|helper| {
                            helper.schema == action.schema
                                && helper.read_contract == store::READ_CONTRACT
                        }) && store.is_some_and(|store| {
                            store.schema == action.schema
                                && store.read_contract.as_deref() == Some(store::READ_CONTRACT)
                        }),
                    )
                }
            })
            .await
            .map_err(|e| e.to_string())?
        })
        .await?;
    if !verified {
        return Err(
            "Could not verify the installed Catalyst helper and store after updating. Try again."
                .into(),
        );
    }
    fs::remove_file(home.join(PENDING))
        .map_err(|error| format!("Could not finish the local Catalyst upgrade: {error}"))?;
    ensure_resources.await
}

async fn ensure_resources_on_startup(
    supported: bool,
    configured: bool,
    prerequisites: &Value,
    retain_newer: bool,
    ensure: impl std::future::Future<Output = Result<(), String>>,
) -> Result<(), String> {
    let active = matches!(
        prerequisites.get("protection_suspended"),
        None | Some(Value::Bool(false))
    );
    if supported && configured && active && !retain_newer {
        ensure.await?;
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    #[test]
    fn jev_launch_requires_ready_setup_and_runs_only_once() {
        let startup = StartupUpgrade::default();
        assert!(!startup.claim_jev_start(true));
        *startup.status.lock().unwrap() = Status::new("ready", "");
        assert!(!startup.claim_jev_start(false));
        assert!(startup.claim_jev_start(true));
        assert!(!startup.claim_jev_start(true));

        let closing = StartupUpgrade::default();
        *closing.status.lock().unwrap() = Status::new("ready", "");
        closing.closing.store(true, Ordering::SeqCst);
        assert!(!closing.claim_jev_start(true));
    }

    use super::*;

    #[tokio::test]
    async fn resource_startup_preserves_onboarding_pause_and_newer_helpers() {
        use serde_json::json;
        for (supported, configured, doc, newer) in [
            (true, false, json!({}), false),
            (true, true, json!({"protection_suspended":true}), false),
            (true, true, json!({"protection_suspended":null}), false),
            (true, true, json!({}), true),
            (false, true, json!({}), false),
        ] {
            ensure_resources_on_startup(supported, configured, &doc, newer, async {
                panic!("ineligible startup tried to change a resource lane");
            })
            .await
            .unwrap();
        }
        for doc in [json!({}), json!({"protection_suspended":false})] {
            let result = ensure_resources_on_startup(true, true, &doc, false, async {
                Err("cannot verify resource service".to_owned())
            })
            .await;
            assert_eq!(result.unwrap_err(), "cannot verify resource service");
        }
    }

    #[tokio::test(start_paused = true)]
    async fn read_only_check_releases_the_attempt_at_the_deadline() {
        let start = Instant::now();
        let attempt = StartupAttempt::new();
        let serial = Arc::new(tokio::sync::Mutex::new(()));
        let active = serial.clone().try_lock_owned().unwrap();
        let outcome = tokio::spawn(async move {
            let _active = active;
            watch_attempt(
                attempt.deadline,
                attempt.read(std::future::pending::<Result<(), String>>()),
                || {},
            )
            .await
        })
        .await
        .unwrap();
        assert_eq!(Instant::now() - start, STARTUP_LIMIT);
        assert!(outcome.is_none());
        assert!(serial.try_lock().is_ok());
    }

    #[tokio::test(start_paused = true)]
    async fn timed_out_startup_finishes_safely_without_accepting_a_late_ready_result() {
        let start = Instant::now();
        let serial = Arc::new(tokio::sync::Mutex::new(()));
        let (timed_out, shown) = tokio::sync::oneshot::channel();
        let (finish, safe) = tokio::sync::oneshot::channel();
        let active = serial.clone().try_lock_owned().unwrap();
        let work = tokio::spawn(async move {
            let outcome = watch_attempt(
                start + STARTUP_LIMIT,
                async {
                    safe.await.unwrap();
                    Status::new("ready", "")
                },
                || {
                    let _ = timed_out.send(Status::timed_out(true));
                },
            )
            .await;
            drop(active);
            outcome.unwrap_or_else(|| Status::timed_out(false))
        });
        let shown = shown.await.unwrap();
        assert_eq!(Instant::now() - start, STARTUP_LIMIT);
        assert_eq!(shown.reason, Some(STARTUP_TIMEOUT));
        assert_eq!(serde_json::to_value(shown).unwrap()["retry_pending"], true);
        assert!(
            serial.try_lock().is_err(),
            "a repeated retry must not overlap"
        );
        finish.send(()).unwrap();
        let status = work.await.unwrap();
        assert!(!status.helper_ready());
        assert_eq!(status.reason, Some(STARTUP_TIMEOUT));
        assert_eq!(
            serde_json::to_value(status).unwrap()["retry_pending"],
            false
        );
        assert!(serial.try_lock().is_ok());
    }

    #[tokio::test(start_paused = true)]
    async fn healthy_startup_opens_when_the_checks_complete() {
        let start = Instant::now();
        let outcome = watch_attempt(
            start + STARTUP_LIMIT,
            async {
                tokio::time::sleep(Duration::from_secs(2)).await;
                Status::new("ready", "")
            },
            || panic!("healthy startup timed out"),
        )
        .await;
        assert!(outcome.unwrap().helper_ready());
        assert_eq!(Instant::now() - start, Duration::from_secs(2));
    }

    #[test]
    fn only_an_available_update_on_macos_starts_in_the_background() {
        for (state, macos, begins) in [
            ("available", true, true),
            ("available", false, false),
            ("recovery", true, false),
            ("blocked", true, false),
            ("current", true, false),
            ("unmanaged", true, false),
        ] {
            let mut status = ManagedEngineStatus {
                state: state.into(),
                ..ManagedEngineStatus::default()
            };
            assert_eq!(status.begin_background_update(macos), begins, "{state}");
            assert_eq!(status.state, if begins { UPDATING } else { state });
        }
    }

    #[tokio::test]
    async fn quitting_stops_waiting_for_a_background_update() {
        let state = StartupUpgrade::default();
        assert_eq!(state.until_quit(async { 1 }).await, Some(1));
        state.quit.notify_one();
        assert_eq!(state.until_quit(std::future::pending::<u8>()).await, None);
    }

    #[test]
    fn managed_engine_status_preserves_component_details() {
        let document = serde_json::json!({
            "state": "available",
            "components": [{"name": "managed_hook_engine", "state": "stale"}]
        });
        let status: ManagedEngineStatus = serde_json::from_value(document.clone()).unwrap();
        let result = serde_json::to_value(status).unwrap();
        assert_eq!(result["components"], document["components"]);
        let legacy: ManagedEngineStatus =
            serde_json::from_value(serde_json::json!({"state": "current"})).unwrap();
        assert!(legacy.components.is_empty());
    }

    fn action(
        bundled: &Helper,
        installed: Option<&Helper>,
        store: Option<&Store>,
    ) -> Result<Action, String> {
        select_action(bundled, installed, store, || Ok(true))
    }

    fn helper(version: &str, schema: Option<u64>, commit: Option<&str>) -> Helper {
        Helper {
            version: install::Probed::Version(semver::Version::parse(version).unwrap(), 1),
            store: schema.map(|schema| Compatibility {
                schema,
                oldest: 11,
                read_contract: store::READ_CONTRACT.into(),
            }),
            commit: commit.map(str::to_owned),
        }
    }

    fn db(schema: u64) -> Store {
        Store {
            schema,
            read_contract: Some(store::READ_CONTRACT.into()),
        }
    }

    #[cfg(target_os = "macos")]
    #[test]
    #[ignore = "requires two native binaries and a signed test bundle"]
    fn packaged_binaries_repair_a_disposable_install() {
        let bundle = PathBuf::from(std::env::var_os("OPENBOX_NATIVE_RELAUNCH_APP").unwrap());
        let previous = PathBuf::from(std::env::var_os("OPENBOX_NATIVE_RELAUNCH_BEFORE").unwrap());
        let home = tempfile::tempdir().unwrap();
        let paths = install::Paths {
            home: home.path().to_path_buf(),
            bundled_cli: bundle.join("Contents/MacOS/openbox"),
            bundled_confirm: Some(bundle.join("Contents/Resources/openbox-confirm")),
            bundled_lane: None,
        };
        let stable_dir = install::stable_dir(&paths.home);
        fs::create_dir_all(&stable_dir).unwrap();
        let stable = stable_dir.join(install::CLI_NAME);
        fs::copy(previous, &stable).unwrap();
        let bundled = probe(&paths.bundled_cli).unwrap().unwrap();
        let installed = probe(&stable).unwrap().unwrap();
        assert_eq!(bundled.version, installed.version);
        assert!(
            action_with_binary_identity(
                &bundled,
                Some(&installed),
                None,
                &paths.bundled_cli,
                &stable,
            )
            .unwrap()
            .replace
        );

        install::ensure_with_reason(
            &paths,
            &install::probe_version,
            Some(install::Reason::LocalStoreCompatibility),
            Some((&bundled.version, &installed.version)),
            false,
        )
        .unwrap();
        assert!(install::same_binary(&paths.bundled_cli, &stable).unwrap());
        assert!(install::companions_current(&paths).unwrap());

        use std::os::unix::fs::MetadataExt;
        let installed = probe(&stable).unwrap().unwrap();
        assert!(
            !action_with_binary_identity(
                &bundled,
                Some(&installed),
                None,
                &paths.bundled_cli,
                &stable,
            )
            .unwrap()
            .replace
        );
        let inode = stable.metadata().unwrap().ino();
        fs::remove_file(stable_dir.join(install::CONFIRM_NAME)).unwrap();
        install::repair_companions(&paths, false).unwrap();
        assert!(install::companions_current(&paths).unwrap());
        assert_eq!(stable.metadata().unwrap().ino(), inode);
    }

    #[test]
    fn an_app_opened_from_an_agent_session_is_blocked_with_the_reason() {
        let blocked = after_backup_inspection(true, false).unwrap();
        assert_eq!(blocked.phase, "blocked");
        assert_eq!(blocked.reason, Some(GOVERNED_SESSION));
        assert!(!blocked.helper_ready());
        assert!(blocked
            .message
            .starts_with("Catalyst was opened from a coding agent’s session"));
        let shown = serde_json::to_value(&blocked).unwrap();
        assert_eq!(shown["reason"], "governed_session");

        let pending = after_backup_inspection(false, false).unwrap();
        assert_eq!((pending.phase, pending.reason), ("ready", None));
        assert!(serde_json::to_value(&pending)
            .unwrap()
            .get("reason")
            .is_none());
        assert_eq!(after_backup_inspection(false, true), None);
    }

    #[test]
    fn legacy_helper_is_replaced_before_either_schema_can_be_used() {
        let bundle = helper("0.0.0-dev", Some(16), Some("bundle"));
        let legacy = helper("0.0.0-dev", None, Some("legacy"));
        for schema in [15, 16] {
            assert_eq!(
                action(&bundle, Some(&legacy), Some(&db(schema))).unwrap(),
                Action {
                    replace: true,
                    retain_newer: false,
                    schema: 16,
                    current: schema == 16
                },
            );
        }
    }

    #[test]
    fn matching_dev_helper_stays_and_different_commit_is_installed() {
        let bundle = helper("0.0.0-dev", Some(16), Some("bundle"));
        let other = helper("0.0.0-dev", Some(16), Some("other"));
        assert!(
            action(&bundle, Some(&other), Some(&db(16)))
                .unwrap()
                .replace
        );
        assert!(
            !action(&bundle, Some(&bundle), Some(&db(16)))
                .unwrap()
                .replace
        );
    }

    #[test]
    fn same_version_development_and_release_builds_compare_helper_bytes() {
        let home = tempfile::tempdir().unwrap();
        let bundled_path = home.path().join("bundled");
        let stable_path = home.path().join("stable");
        let dev = helper("0.0.0-dev", Some(16), Some("same-commit"));
        let release = helper("1.0.0", Some(16), Some("same-commit"));
        let store = db(16);
        let replacement = |bundle| {
            action_with_binary_identity(
                bundle,
                Some(bundle),
                Some(&store),
                &bundled_path,
                &stable_path,
            )
            .unwrap()
            .replace
        };
        let mut bytes = vec![0; 64 * 1024 + 1];
        fs::write(&bundled_path, &bytes).unwrap();
        fs::write(&stable_path, &bytes).unwrap();
        assert!(!replacement(&dev));
        assert!(!replacement(&release));
        *bytes.last_mut().unwrap() = 1;
        fs::write(&stable_path, &bytes).unwrap();
        assert!(replacement(&dev));
        assert!(replacement(&release));
        bytes.pop();
        fs::write(&stable_path, &bytes).unwrap();
        assert!(replacement(&dev));
    }

    #[test]
    fn newer_helper_does_not_pick_up_older_package_bytes() {
        let bundle = helper("1.0.0", Some(16), Some("bundle"));
        let newer = helper("1.1.0", Some(16), Some("newer"));
        let missing = Path::new("newer-helper-does-not-need-bundle-files");
        let decision =
            action_with_binary_identity(&bundle, Some(&newer), Some(&db(16)), missing, missing)
                .unwrap();
        assert!(decision.retain_newer);
        assert!(!decision.replace);
    }

    #[test]
    fn byte_mismatch_cannot_authorize_a_protection_downgrade() {
        let dir = tempfile::tempdir().unwrap();
        let bundled_path = dir.path().join("bundled");
        let stable_path = dir.path().join("stable");
        fs::write(&bundled_path, b"legacy").unwrap();
        fs::write(&stable_path, b"protected").unwrap();
        let installed = helper("1.0.0", Some(16), None);
        let mut bundle = installed.clone();
        bundle.version = install::Probed::Version(semver::Version::new(1, 0, 0), 0);
        assert_eq!(
            action_with_binary_identity(
                &bundle,
                Some(&installed),
                Some(&db(16)),
                &bundled_path,
                &stable_path
            )
            .unwrap_err(),
            USE_NEWER_APP
        );
    }

    #[test]
    fn byte_mismatch_checks_the_replacement_helpers_store_floor() {
        let installed = helper("1.0.0", Some(16), None);
        let mut bundle = installed.clone();
        bundle.store.as_mut().unwrap().oldest = 14;
        let store = db(12);
        assert!(select_action(&bundle, Some(&installed), Some(&store), || Ok(true)).is_ok());
        assert_eq!(
            select_action(&bundle, Some(&installed), Some(&store), || Ok(false)).unwrap_err(),
            USE_NEWER_APP
        );
    }

    #[test]
    fn release_order_replaces_older_and_keeps_compatible_newer() {
        let bundle = helper("1.1.0", Some(16), None);
        let older = helper("1.0.0", Some(16), None);
        let newer = helper("1.2.0", Some(16), None);
        let newer_schema = helper("1.3.0", Some(17), None);
        assert!(
            action(&bundle, Some(&older), Some(&db(16)))
                .unwrap()
                .replace
        );
        assert!(
            !action(&bundle, Some(&newer), Some(&db(16)))
                .unwrap()
                .replace
        );
        assert!(
            !action(&bundle, Some(&newer_schema), Some(&db(17)))
                .unwrap()
                .replace
        );
        assert!(action(&bundle, Some(&newer_schema), Some(&db(16))).is_err());
        assert!(action(&bundle, Some(&newer), Some(&db(17))).is_err());
    }

    #[test]
    fn unsupported_or_mismatched_schemas_are_refused() {
        let bundle = helper("1.1.0", Some(16), None);
        let old = helper("1.0.0", None, None);
        let unknown_newer = helper("1.2.0", None, None);
        assert!(action(&bundle, Some(&old), Some(&db(17))).is_err());
        assert!(action(&bundle, Some(&old), Some(&db(10))).is_err());
        assert!(action(&bundle, Some(&unknown_newer), Some(&db(16))).is_err());
        let mismatch = Store {
            schema: 16,
            read_contract: Some("2".into()),
        };
        assert!(action(&bundle, Some(&old), Some(&mismatch)).is_err());
    }

    #[test]
    fn store_probe_is_read_only_and_checks_the_existing_schema() {
        let home = tempfile::tempdir().unwrap();
        let path = home.path().join("store.db");
        assert_eq!(inspect_store(&path).unwrap(), None);
        assert!(!path.exists());
        let connection = rusqlite::Connection::open(&path).unwrap();
        connection
            .execute_batch(
                "CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT);\
             INSERT INTO meta VALUES('schema_version','15'),('read_contract','1');",
            )
            .unwrap();
        drop(connection);
        let before = fs::read(&path).unwrap();
        assert_eq!(inspect_store(&path).unwrap(), Some(db(15)));
        assert_eq!(fs::read(&path).unwrap(), before);
    }

    #[test]
    fn finops_only_store_requires_readindex_initialization() {
        let home = tempfile::tempdir().unwrap();
        let path = home.path().join("store.db");
        let connection = rusqlite::Connection::open(&path).unwrap();
        connection
            .execute_batch(
                "CREATE TABLE finops_settings(id INTEGER PRIMARY KEY, data BLOB NOT NULL);\
                 INSERT INTO finops_settings VALUES(1, x'7b7d');",
            )
            .unwrap();
        drop(connection);
        let before = fs::read(&path).unwrap();
        let store = inspect_store(&path).unwrap();
        let bundle = helper("1.1.0", Some(16), None);
        assert!(
            !action(&bundle, Some(&bundle), store.as_ref())
                .unwrap()
                .current
        );
        assert_eq!(fs::read(&path).unwrap(), before);

        let connection = rusqlite::Connection::open(&path).unwrap();
        connection
            .execute_batch("CREATE TABLE findings(file TEXT);")
            .unwrap();
        drop(connection);
        assert!(inspect_store(&path).is_err());
    }

    #[test]
    fn pending_restart_survives_reopening_the_home() {
        let home = tempfile::tempdir().unwrap();
        assert!(!pending(home.path()).unwrap());
        crate::notify::write_state(home.path(), PENDING, &1).unwrap();
        assert!(pending(home.path()).unwrap());
        fs::remove_file(home.path().join(PENDING)).unwrap();
        assert!(!pending(home.path()).unwrap());
    }
}
