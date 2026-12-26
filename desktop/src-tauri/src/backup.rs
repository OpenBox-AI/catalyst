//! Native backup panels, process boundary, and one-shot restore staging.

use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::Mutex;
use std::time::{Duration, Instant};

use serde::{de::DeserializeOwned, Deserialize, Serialize};
use tauri::{AppHandle, Manager, WebviewWindow};
use tauri_plugin_dialog::DialogExt;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::sync::{oneshot, Mutex as AsyncMutex, MutexGuard, Notify};
use zeroize::Zeroizing;

const EXTENSION: &str = "zip";
const PREVIEW_LIFETIME: Duration = Duration::from_secs(15 * 60);
const COMMAND_LIMIT: Duration = Duration::from_secs(300);
const RESPONSE_LIMIT: u64 = 128 << 10;

#[derive(Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Error {
    InvalidRequest,
    ProtectedDestination,
    Busy,
    ProtectionTransition,
    PendingRecovery,
    PreviewChanged,
    InvalidBackup,
    TransferFailed,
    /// The CLI refused because the app runs inside a governed agent session.
    GovernedSession,
    /// The restore removes or weakens personal rules and the developer did
    /// not confirm it in the system's prompt; nothing was changed.
    RulesLooseningUnconfirmed,
}

impl From<crate::export::ExportError> for Error {
    fn from(value: crate::export::ExportError) -> Self {
        use crate::export::ExportError;
        match value {
            ExportError::InvalidRequest | ExportError::ProtectedDestination => {
                Self::ProtectedDestination
            }
            _ => Self::TransferFailed,
        }
    }
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Outcome {
    Selected,
    Cancelled,
    Saved,
}

#[derive(Debug, Clone, Deserialize, Serialize)]
struct RestoredSetupChoice {
    provider: String,
    changes: std::collections::BTreeMap<String, serde_json::Value>,
}

#[derive(Default, Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Status {
    history_available: bool,
    recovery_required: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    setup_choices: Vec<RestoredSetupChoice>,
    setup_choices_unavailable: bool,
    /// Recovery could not be checked because the CLI refused to run inside the
    /// governed agent session this app was opened from. Startup says so.
    #[serde(skip)]
    opened_from_agent_session: bool,
}

#[derive(Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Preview {
    populated: bool,
    created_at: String,
    source_version: String,
    retention_days: u32,
    destination_retention_days: u32,
    entries: u32,
    sessions: u64,
    #[serde(default)]
    repositories: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    source_mode: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    source_organization: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    sessions_outside_source_retention: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    sessions_outside_destination_retention: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    rules: Option<RuleChanges>,
}

/// A personal rule the restore adds, removes or changes: id and title only.
#[derive(Deserialize, Serialize)]
struct RuleChange {
    id: String,
    title: String,
}

#[derive(Deserialize, Serialize)]
struct RuleChanges {
    #[serde(default)]
    added: Vec<RuleChange>,
    #[serde(default)]
    removed: Vec<RuleChange>,
    #[serde(default)]
    changed: Vec<RuleChange>,
    #[serde(default)]
    loosening: bool,
}

#[derive(Serialize)]
pub struct Review {
    handle: uuid::Uuid,
    #[serde(flatten)]
    preview: Preview,
}

struct Stage {
    handle: uuid::Uuid,
    directory: tempfile::TempDir,
    expires: Instant,
}

#[derive(Default)]
struct Selection {
    source: Option<PathBuf>,
    stage: Option<Stage>,
}

#[derive(Default)]
pub struct BackupState {
    serial: AsyncMutex<()>,
    closing: AtomicBool,
    epoch: AtomicU64,
    selection: Mutex<Selection>,
    invalidated: Notify,
    status: Mutex<Option<Status>>,
}

impl BackupState {
    fn begin(&self) -> Result<MutexGuard<'_, ()>, Error> {
        let action = self.serial.try_lock().map_err(|_| Error::Busy)?;
        if self.closing.load(Ordering::SeqCst) {
            return Err(Error::Busy);
        }
        Ok(action)
    }

    fn clear(&self) {
        let mut selection = self.selection.lock().expect("backup selection");
        self.epoch.fetch_add(1, Ordering::SeqCst);
        *selection = Selection::default();
        self.invalidated.notify_waiters();
    }

    fn take_stage(&self, handle: uuid::Uuid) -> Result<(Stage, u64), Error> {
        let mut selection = self.selection.lock().expect("backup selection");
        check_stage(selection.stage.as_ref(), handle, Instant::now())?;
        selection.source = None;
        let stage = selection.stage.take().ok_or(Error::PreviewChanged)?;
        Ok((stage, self.epoch.load(Ordering::SeqCst)))
    }

    fn retain_busy_stage(&self, stage: Stage, epoch: u64) {
        let mut selection = self.selection.lock().expect("backup selection");
        if epoch == self.epoch.load(Ordering::SeqCst) && Instant::now() < stage.expires {
            selection.stage = Some(stage);
        }
    }

    fn status(&self) -> Option<Status> {
        self.status.lock().expect("backup status").clone()
    }

    fn set_status(&self, status: Status) -> Status {
        *self.status.lock().expect("backup status") = Some(status.clone());
        status
    }

    fn check(&self) -> Result<(), Error> {
        match self.status() {
            Some(Status {
                recovery_required: false,
                ..
            }) => Ok(()),
            _ => Err(Error::PendingRecovery),
        }
    }
}

fn main_window(window: &WebviewWindow) -> Result<(), Error> {
    if window.label() == crate::tray::MAIN_WINDOW {
        Ok(())
    } else {
        Err(Error::InvalidRequest)
    }
}

fn validate_passphrase(secret: &str) -> Result<(), Error> {
    if secret.is_empty() || secret.len() > 1024 {
        Err(Error::InvalidRequest)
    } else {
        Ok(())
    }
}

#[derive(Serialize)]
struct Unlock<'a> {
    passphrase: &'a str,
    #[serde(skip_serializing_if = "Option::is_none")]
    appearance: Option<Appearance>,
}

#[derive(Clone, Copy, Deserialize, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Appearance {
    System,
    Light,
    Dark,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct ApplyRequest {
    handle: String,
    keep_retention: bool,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
struct ApplyInput {
    keep_retention: bool,
}

#[derive(Deserialize)]
struct Failure {
    error: Error,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Acknowledged {}

#[derive(Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Applied {
    #[serde(skip_serializing_if = "Option::is_none")]
    appearance: Option<Appearance>,
    #[serde(default, skip_serializing)]
    setup_choices: Vec<RestoredSetupChoice>,
    #[serde(default, skip_serializing)]
    setup_choices_unavailable: bool,
}

#[derive(Serialize)]
#[serde(tag = "status", rename_all = "snake_case")]
pub enum ApplyOutcome {
    Restored {
        #[serde(flatten)]
        result: Applied,
    },
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Recovered {
    history_available: bool,
    #[serde(default)]
    setup_choices: Vec<RestoredSetupChoice>,
    #[serde(default)]
    setup_choices_unavailable: bool,
}

fn parse<T: DeserializeOwned>(success: bool, output: &[u8]) -> Result<T, Error> {
    if output.len() as u64 > RESPONSE_LIMIT {
        return Err(Error::TransferFailed);
    }
    if success {
        return serde_json::from_slice(output).map_err(|_| Error::TransferFailed);
    }
    Err(serde_json::from_slice::<Failure>(output)
        .map(|failure| failure.error)
        .unwrap_or(Error::TransferFailed))
}

async fn sidecar<T: DeserializeOwned>(
    app: &AppHandle,
    verb: &str,
    args: &[(&str, &Path)],
    mut input: Option<Zeroizing<Vec<u8>>>,
) -> Result<T, Error> {
    let program = crate::install::app_paths(app)
        .map_err(|_| Error::TransferFailed)?
        .bundled_cli;
    let mut command = tokio::process::Command::from(crate::no_console::command(program));
    command.args(["desktop-transfer", verb]);
    let desktop_state = app
        .path()
        .app_data_dir()
        .map_err(|_| Error::TransferFailed)?;
    command.arg("--desktop-state").arg(desktop_state);

    for (flag, path) in args {
        command.arg(flag).arg(path);
    }
    command
        .stdin(if input.is_some() {
            Stdio::piped()
        } else {
            Stdio::null()
        })
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .kill_on_drop(true);
    let mut child = command.spawn().map_err(|_| Error::TransferFailed)?;
    let mut stdout = child
        .stdout
        .take()
        .ok_or(Error::TransferFailed)?
        .take(RESPONSE_LIMIT + 1);
    let result = tokio::time::timeout(COMMAND_LIMIT, async {
        if let Some(bytes) = input.take() {
            let mut pipe = child.stdin.take().ok_or(Error::TransferFailed)?;
            pipe.write_all(&bytes)
                .await
                .map_err(|_| Error::TransferFailed)?;
        }
        let mut output = Vec::new();
        stdout
            .read_to_end(&mut output)
            .await
            .map_err(|_| Error::TransferFailed)?;
        if output.len() as u64 > RESPONSE_LIMIT {
            return Err(Error::TransferFailed);
        }
        let status = child.wait().await.map_err(|_| Error::TransferFailed)?;
        parse(status.success(), &output)
    })
    .await;
    match result {
        Ok(Ok(result)) => Ok(result),
        result => {
            let _ = child.kill().await;
            result.unwrap_or(Err(Error::TransferFailed))
        }
    }
}

fn input(value: &impl Serialize) -> Result<Zeroizing<Vec<u8>>, Error> {
    let mut bytes = Zeroizing::new(Vec::new());
    serde_json::to_writer(&mut *bytes, value).map_err(|_| Error::TransferFailed)?;
    Ok(bytes)
}

async fn choose_file(
    window: &WebviewWindow,
    title: &str,
    name: Option<String>,
) -> Result<Option<PathBuf>, Error> {
    let state = window.app_handle().state::<BackupState>();
    let epoch = state.epoch.load(Ordering::SeqCst);
    let invalidated = state.invalidated.notified();
    let (sender, receiver) = oneshot::channel();
    let panel = window
        .dialog()
        .file()
        .set_parent(window)
        .set_title(title)
        .add_filter("ZIP backup", &[EXTENSION]);
    let answer = move |path| {
        let _ = sender.send(path);
    };
    if let Some(name) = name {
        panel.set_file_name(name).save_file(answer);
    } else {
        panel.pick_file(answer);
    }
    if state.closing.load(Ordering::SeqCst) || epoch != state.epoch.load(Ordering::SeqCst) {
        return Ok(None);
    }
    tokio::select! {
        biased;
        _ = invalidated => return Ok(None),
        result = receiver => result.map_err(|_| Error::TransferFailed)?,
    }
    .map(|path| path.into_path().map_err(|_| Error::InvalidRequest))
    .transpose()
}

fn suggested_name(now: time::OffsetDateTime) -> String {
    format!("openbox-backup-{}.zip", now.date())
}

pub fn history_available(app: &AppHandle) -> bool {
    app.try_state::<BackupState>()
        .and_then(|state| state.status())
        .is_some_and(|status| status.history_available && !status.recovery_required)
}

pub fn recovery_allows_operation(app: &AppHandle) -> bool {
    app.try_state::<BackupState>()
        .is_none_or(|state| state.check().is_ok())
}

/// Whether the startup recovery check was refused because this app runs
/// inside a governed agent session (it inherited the agent's environment).
pub fn opened_from_agent_session(app: &AppHandle) -> bool {
    app.try_state::<BackupState>()
        .and_then(|state| state.status())
        .is_some_and(|status| status.opened_from_agent_session)
}

fn close_store(app: &AppHandle) {
    if let Some(reader) = app.try_state::<std::sync::Arc<crate::store::StoreReader>>() {
        reader.close_connection();
    }
}

async fn recover(app: &AppHandle) -> Result<Status, Error> {
    let state = app.state::<BackupState>();
    close_store(app);
    match sidecar::<Recovered>(app, "recover", &[], None).await {
        Ok(recovered) => {
            if let Some(notification) = app.try_state::<crate::notify::NotificationStore>() {
                notification.reload_settings();
            }
            Ok(state.set_status(Status {
                history_available: recovered.history_available,
                recovery_required: false,
                setup_choices: recovered.setup_choices,
                setup_choices_unavailable: recovered.setup_choices_unavailable,
                opened_from_agent_session: false,
            }))
        }
        // Recovery stays unverified, so nothing may change; the reason is kept
        // for the startup screen.
        Err(error) => Ok(state.set_status(Status {
            recovery_required: true,
            opened_from_agent_session: error == Error::GovernedSession,
            ..Status::default()
        })),
    }
}

async fn reconcile_recovered_setup(app: &AppHandle) {
    if crate::setup::recovery_pending(app) {
        return;
    }
    let was_ready = crate::setup::ready(app);
    // The recovery journal owns whether the previous setup receipt survived.
    crate::setup::reset(app);
    if let Ok(mut prerequisites) = crate::setup::inspect_prerequisites(app).await {
        crate::setup::record_prerequisites(app, &mut prerequisites, Some(was_ready));
        crate::setup::after_startup(app).await;
        if crate::setup::ready(app) {
            crate::protection::ready_to_inspect(app);
        }
    }
}

fn preview_root(app: &AppHandle) -> Result<PathBuf, Error> {
    let root = app
        .path()
        .app_cache_dir()
        .map_err(|_| Error::TransferFailed)?
        .join("backup-previews");
    std::fs::create_dir_all(&root).map_err(|_| Error::TransferFailed)?;
    if !std::fs::symlink_metadata(&root)
        .map_err(|_| Error::TransferFailed)?
        .is_dir()
    {
        return Err(Error::TransferFailed);
    }
    Ok(root)
}

fn remove_abandoned_previews(app: &AppHandle) {
    let Ok(root) = preview_root(app) else {
        return;
    };
    let Ok(entries) = std::fs::read_dir(root) else {
        return;
    };
    for entry in entries.flatten() {
        if entry
            .file_name()
            .to_string_lossy()
            .starts_with(crate::export::STAGE_PREFIX)
            && entry.file_type().is_ok_and(|kind| kind.is_dir())
        {
            let _ = std::fs::remove_dir_all(entry.path());
        }
    }
}

pub async fn inspect_startup(app: &AppHandle) {
    let _ = inspect_startup_until(app, None).await;
}

pub(crate) async fn inspect_startup_until(
    app: &AppHandle,
    deadline: Option<tokio::time::Instant>,
) -> Result<(), String> {
    let Some(state) = app.try_state::<BackupState>() else {
        return Ok(());
    };
    let lock = state.serial.lock();
    let _action = if let Some(deadline) = deadline {
        tokio::time::timeout_at(deadline, lock)
            .await
            .map_err(|_| "Catalyst could not finish checking backup recovery.")?
    } else {
        lock.await
    };
    if state.status().is_none()
        && !state.closing.load(Ordering::SeqCst)
        && deadline.is_none_or(|deadline| tokio::time::Instant::now() < deadline)
    {
        if let Ok(_operation) = crate::setup::exclusive_operation(app) {
            // Recovery can repair a partially applied backup. Once started it
            // owns both locks through sidecar recovery and scratch cleanup.
            let _ = recover(app).await;
            if deadline.is_none_or(|deadline| tokio::time::Instant::now() < deadline) {
                let app = app.clone();
                let _ =
                    tauri::async_runtime::spawn_blocking(move || remove_abandoned_previews(&app))
                        .await;
            }
        }
    }
    Ok(())
}

pub fn busy(app: &AppHandle) -> bool {
    app.state::<BackupState>().serial.try_lock().is_err()
}

pub async fn shutdown(app: &AppHandle) {
    let state = app.state::<BackupState>();
    state.closing.store(true, Ordering::SeqCst);
    state.clear();
    let _action = state.serial.lock().await;
}

pub fn window_closed(app: &AppHandle) {
    app.state::<BackupState>().clear();
}

#[cfg(target_os = "macos")]
pub fn after_uninstall(app: &AppHandle) {
    if let Some(state) = app.try_state::<BackupState>() {
        state.clear();
        state.set_status(Status::default());
    }
}

#[tauri::command]
pub async fn backup_status(window: WebviewWindow) -> Result<Status, Error> {
    main_window(&window)?;
    let app = window.app_handle();
    inspect_startup(app).await;
    app.state::<BackupState>().status().ok_or(Error::Busy)
}

#[tauri::command]
pub async fn recover_backup(window: WebviewWindow) -> Result<Status, Error> {
    main_window(&window)?;
    let app = window.app_handle();
    let state = app.state::<BackupState>();
    let _action = state.begin()?;
    let _operation = crate::setup::exclusive_operation(app).map_err(|_| Error::Busy)?;
    if crate::setup::cleanup_started(app) || crate::setup::active(app) {
        return Err(Error::Busy);
    }
    let was_pending = state.check().is_err();
    let status = recover(app).await?;
    if was_pending && !status.recovery_required {
        reconcile_recovered_setup(app).await;
    }
    Ok(status)
}

fn check_setup(app: &AppHandle) -> Result<(), Error> {
    crate::startup_upgrade::require_ready(app).map_err(|_| Error::Busy)?;
    if crate::setup::cleanup_started(app) || crate::setup::active(app) {
        return Err(Error::Busy);
    }
    if crate::setup::recovery_pending(app) {
        return Err(Error::Busy);
    }
    Ok(())
}

#[tauri::command]
pub async fn choose_backup(window: WebviewWindow) -> Result<Outcome, Error> {
    main_window(&window)?;
    let app = window.app_handle();
    inspect_startup(app).await;
    check_setup(app)?;
    let state = app.state::<BackupState>();
    let _action = state.begin()?;
    state.check()?;
    state.clear();
    let epoch = state.epoch.load(Ordering::SeqCst);
    let Some(source) = choose_file(&window, "Choose Catalyst backup", None).await? else {
        return Ok(Outcome::Cancelled);
    };
    if !source.is_absolute()
        || !source
            .extension()
            .is_some_and(|ext| ext.eq_ignore_ascii_case(EXTENSION))
    {
        return Err(Error::InvalidBackup);
    }
    let mut selection = state.selection.lock().expect("backup selection");
    if epoch != state.epoch.load(Ordering::SeqCst) {
        return Ok(Outcome::Cancelled);
    }
    selection.source = Some(source);
    Ok(Outcome::Selected)
}

#[tauri::command]
pub async fn cancel_backup(window: WebviewWindow) -> Result<(), Error> {
    main_window(&window)?;
    window.app_handle().state::<BackupState>().clear();
    Ok(())
}

#[tauri::command]
pub async fn export_backup(
    window: WebviewWindow,
    passphrase: String,
    appearance: Option<Appearance>,
) -> Result<Outcome, Error> {
    let passphrase = Zeroizing::new(passphrase);
    main_window(&window)?;
    validate_passphrase(&passphrase)?;
    let app = window.app_handle();
    inspect_startup(app).await;
    let state = app.state::<BackupState>();
    let _action = state.begin()?;
    state.check()?;
    let _setup = crate::setup::ordinary_operation(app).map_err(|_| Error::Busy)?;
    check_setup(app)?;
    let epoch = state.epoch.load(Ordering::SeqCst);
    let now = time::OffsetDateTime::now_local().unwrap_or_else(|_| time::OffsetDateTime::now_utc());
    let Some(path) =
        choose_file(&window, "Export Catalyst backup", Some(suggested_name(now))).await?
    else {
        return Ok(Outcome::Cancelled);
    };
    let destination = crate::export::Destination::new(&path, EXTENSION)?;
    let stage = destination.stage()?;
    let staged = stage.path().join("backup");
    let secret = input(&Unlock {
        passphrase: &passphrase,
        appearance,
    })?;
    drop(passphrase);
    sidecar::<Acknowledged>(
        app,
        "export",
        &[("--output", &staged), ("--destination", &destination.path)],
        Some(secret),
    )
    .await?;
    let _selection = state.selection.lock().expect("backup selection");
    if epoch != state.epoch.load(Ordering::SeqCst) {
        return Ok(Outcome::Cancelled);
    }
    crate::export::prepare_output(&staged)?;
    destination.publish(&staged)?;
    Ok(Outcome::Saved)
}

#[tauri::command]
pub async fn preview_backup(window: WebviewWindow, passphrase: String) -> Result<Review, Error> {
    let passphrase = Zeroizing::new(passphrase);
    main_window(&window)?;
    validate_passphrase(&passphrase)?;
    let app = window.app_handle();
    let state = app.state::<BackupState>();
    let _action = state.begin()?;
    state.check()?;
    let _setup = crate::setup::exclusive_operation(app).map_err(|_| Error::Busy)?;
    check_setup(app)?;
    let epoch = state.epoch.load(Ordering::SeqCst);
    let source = {
        let mut selection = state.selection.lock().expect("backup selection");
        selection.stage = None;
        selection.source.clone().ok_or(Error::PreviewChanged)?
    };
    let directory = crate::export::private_stage_in(&preview_root(app)?)?;
    let secret = input(&Unlock {
        passphrase: &passphrase,
        appearance: None,
    })?;
    drop(passphrase);
    let preview: Preview = sidecar(
        app,
        "preview",
        &[("--archive", &source), ("--stage", directory.path())],
        Some(secret),
    )
    .await?;
    let handle = uuid::Uuid::new_v4();
    {
        let mut selection = state.selection.lock().expect("backup selection");
        if epoch != state.epoch.load(Ordering::SeqCst) {
            return Err(Error::PreviewChanged);
        }
        selection.stage = Some(Stage {
            handle,
            directory,
            expires: Instant::now() + PREVIEW_LIFETIME,
        });
    }
    let app = app.clone();
    tauri::async_runtime::spawn(async move {
        tokio::time::sleep(PREVIEW_LIFETIME).await;
        let state = app.state::<BackupState>();
        let mut selection = state.selection.lock().expect("backup selection");
        if selection
            .stage
            .as_ref()
            .is_some_and(|stage| stage.handle == handle)
        {
            selection.stage = None;
        }
    });
    Ok(Review { handle, preview })
}

fn check_stage(stage: Option<&Stage>, handle: uuid::Uuid, now: Instant) -> Result<&Stage, Error> {
    stage
        .filter(|stage| stage.handle == handle && now < stage.expires)
        .ok_or(Error::PreviewChanged)
}

#[tauri::command]
pub async fn apply_backup(
    window: WebviewWindow,
    request: ApplyRequest,
) -> Result<ApplyOutcome, Error> {
    main_window(&window)?;
    let handle = uuid::Uuid::parse_str(&request.handle).map_err(|_| Error::PreviewChanged)?;
    let app = window.app_handle().clone();
    // Continue a started commit when the window closes or its IPC receiver disappears.
    tauri::async_runtime::spawn(async move { apply(&app, handle, request.keep_retention).await })
        .await
        .map_err(|_| Error::TransferFailed)?
}

async fn apply(
    app: &AppHandle,
    handle: uuid::Uuid,
    keep_retention: bool,
) -> Result<ApplyOutcome, Error> {
    let state = app.state::<BackupState>();
    let _action = state.begin()?;
    state.check()?;
    let _setup = crate::setup::wait_interactive_exclusive_operation(app)
        .await
        .map_err(|_| Error::Busy)?;
    check_setup(app)?;
    let request = input(&ApplyInput { keep_retention })?;
    let (stage, epoch) = state.take_stage(handle)?;
    crate::approval::stop(app).await;
    close_store(app);
    let outcome = sidecar::<Applied>(
        app,
        "apply",
        &[("--stage", stage.directory.path())],
        Some(request),
    )
    .await;
    match outcome {
        Ok(result) => {
            if let Some(notification) = app.try_state::<crate::notify::NotificationStore>() {
                notification.reload_settings();
            }
            state.set_status(Status {
                history_available: true,
                recovery_required: false,
                setup_choices: result.setup_choices.clone(),
                setup_choices_unavailable: result.setup_choices_unavailable,
                opened_from_agent_session: false,
            });
            reconcile_recovered_setup(app).await;
            Ok(ApplyOutcome::Restored { result })
        }
        Err(error) => {
            if error == Error::PendingRecovery {
                state.set_status(Status {
                    recovery_required: true,
                    ..Status::default()
                });
                return Err(error);
            }
            if error == Error::TransferFailed {
                if recover(app).await?.recovery_required {
                    return Err(Error::PendingRecovery);
                }
                reconcile_recovered_setup(app).await;
            } else if crate::setup::ready(app) {
                crate::approval::start(app);
            }
            if matches!(
                error,
                Error::Busy | Error::ProtectionTransition | Error::RulesLooseningUnconfirmed
            ) {
                // These errors leave the staged preview intact.
                state.retain_busy_stage(stage, epoch);
            }
            Err(error)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn backup_name_includes_the_local_calendar_date() {
        let local = time::OffsetDateTime::parse(
            "2026-01-02T00:01:00+07:00",
            &time::format_description::well_known::Rfc3339,
        )
        .unwrap();
        assert_eq!(suggested_name(local), "openbox-backup-2026-01-02.zip");
    }

    #[test]
    fn returns_typed_preview_and_fixed_errors_only() {
        let preview: Preview = parse(true, br#"{"populated":true,"createdAt":"2026-11-25T00:00:00Z","sourceVersion":"test","retentionDays":60,"destinationRetentionDays":120,"entries":5,"sessions":2,"untrusted":"ignored"}"#).unwrap();
        let handle = uuid::Uuid::new_v4();
        let response = serde_json::to_value(Review { handle, preview }).unwrap();
        assert_eq!(response["handle"], handle.to_string());
        assert_eq!(response["sessions"], 2);
        assert!(response.get("untrusted").is_none());
        assert_eq!(
            parse::<Preview>(false, br#"{"error":"invalid_backup","detail":"fixture"}"#).err(),
            Some(Error::InvalidBackup)
        );
        assert_eq!(
            parse::<Applied>(false, br#"{"error":"busy"}"#).err(),
            Some(Error::Busy)
        );
        assert_eq!(
            parse::<Applied>(false, br#"{"error":"protection_transition"}"#).err(),
            Some(Error::ProtectionTransition)
        );
        assert_eq!(
            parse::<Applied>(false, br#"{"error":"preview_changed"}"#).err(),
            Some(Error::PreviewChanged)
        );
        assert_eq!(
            parse::<Preview>(false, br#"{"error":"fixture"}"#).err(),
            Some(Error::TransferFailed)
        );
        assert_eq!(
            parse::<Preview>(true, &vec![b' '; RESPONSE_LIMIT as usize + 1]).err(),
            Some(Error::TransferFailed)
        );
    }

    #[test]
    fn carries_the_rule_changes_and_names_an_unconfirmed_loosening() {
        let preview: Preview = parse(true, br#"{"populated":true,"createdAt":"2026-11-25T00:00:00Z","sourceVersion":"test","retentionDays":60,"destinationRetentionDays":120,"entries":5,"sessions":2,"rules":{"added":[],"removed":[{"id":"extra","title":"Never push to main"}],"changed":[],"loosening":true}}"#).unwrap();
        let response = serde_json::to_value(Review {
            handle: uuid::Uuid::new_v4(),
            preview,
        })
        .unwrap();
        assert_eq!(response["rules"]["removed"][0]["id"], "extra");
        assert_eq!(response["rules"]["loosening"], true);
        assert_eq!(
            parse::<Applied>(false, br#"{"error":"rules_loosening_unconfirmed","message":"`openbox desktop-transfer apply` was not confirmed in the macOS prompt; nothing was changed"}"#).err(),
            Some(Error::RulesLooseningUnconfirmed)
        );
    }

    #[test]
    fn a_governed_session_refusal_is_named_and_keeps_recovery_unverified() {
        let refusal = br#"{"error":"governed_session","message":"`openbox desktop-transfer`: this cannot run inside a governed agent session (CLAUDECODE is set); only you can run it, from the Catalyst app or your own terminal"}"#;
        assert_eq!(
            parse::<Recovered>(false, refusal).err(),
            Some(Error::GovernedSession)
        );
        let state = BackupState::default();
        let status = state.set_status(Status {
            recovery_required: true,
            opened_from_agent_session: true,
            ..Status::default()
        });
        assert_eq!(state.check(), Err(Error::PendingRecovery));
        let shown = serde_json::to_value(&status).unwrap();
        assert!(shown.get("openedFromAgentSession").is_none());
    }

    #[test]
    fn preview_handle_is_bound_to_one_stage_until_expiry_or_cancellation() {
        let state = BackupState::default();
        let handle = uuid::Uuid::new_v4();
        let now = Instant::now();
        let directory = tempfile::tempdir().unwrap();
        let path = directory.path().to_path_buf();
        {
            let mut selection = state.selection.lock().unwrap();
            selection.stage = Some(Stage {
                handle,
                directory,
                expires: now + PREVIEW_LIFETIME,
            });
            assert!(check_stage(selection.stage.as_ref(), handle, now).is_ok());
            assert_eq!(
                check_stage(selection.stage.as_ref(), uuid::Uuid::nil(), now).err(),
                Some(Error::PreviewChanged)
            );
            assert_eq!(
                check_stage(selection.stage.as_ref(), handle, now + PREVIEW_LIFETIME).err(),
                Some(Error::PreviewChanged)
            );
        }
        state.clear();
        assert_eq!(
            check_stage(state.selection.lock().unwrap().stage.as_ref(), handle, now).err(),
            Some(Error::PreviewChanged)
        );
        assert!(!path.exists());
    }

    #[test]
    fn busy_retains_the_preview_until_the_selection_is_cleared() {
        let state = BackupState::default();
        let handle = uuid::Uuid::new_v4();
        let directory = tempfile::tempdir().unwrap();
        let path = directory.path().to_path_buf();
        state.selection.lock().unwrap().stage = Some(Stage {
            handle,
            directory,
            expires: Instant::now() + PREVIEW_LIFETIME,
        });

        let (stage, epoch) = state.take_stage(handle).unwrap();
        assert_eq!(state.take_stage(handle).err(), Some(Error::PreviewChanged));
        state.retain_busy_stage(stage, epoch);
        let (stage, epoch) = state.take_stage(handle).unwrap();
        assert!(path.exists());

        state.clear();
        state.retain_busy_stage(stage, epoch);
        assert_eq!(state.take_stage(handle).err(), Some(Error::PreviewChanged));
        assert!(!path.exists());
    }

    #[test]
    fn serial_excludes_other_operations_and_refuses_new_operations_during_shutdown() {
        let state = BackupState::default();
        let active = state.begin().unwrap();
        assert_eq!(state.begin().err(), Some(Error::Busy));
        state.closing.store(true, Ordering::SeqCst);
        drop(active);
        assert_eq!(state.begin().err(), Some(Error::Busy));
    }

    #[test]
    fn restore_sends_only_the_retention_choice_and_returns_the_restored_appearance() {
        let json = input(&ApplyInput {
            keep_retention: true,
        })
        .unwrap();
        assert_eq!(&**json, br#"{"keepRetention":true}"#);
        assert!(serde_json::from_value::<ApplyRequest>(serde_json::json!({
            "handle": uuid::Uuid::new_v4(),
            "keepRetention": true,
            "rollbackPassphrase": "extra field",
        }))
        .is_err());
        let result: Applied =
            parse(true, br#"{"appearance":"light","credentials":"fixture"}"#).unwrap();
        assert_eq!(
            serde_json::to_value(ApplyOutcome::Restored { result }).unwrap(),
            serde_json::json!({"status":"restored","appearance":"light"})
        );
    }
}
