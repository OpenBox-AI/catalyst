//! Keeps the OpenBox app up to date the way most Mac apps do: a check at
//! launch and then hourly, a macOS notification, and an update window in the
//! app that offers Cancel (quiet for a day), Skip This Version and Update Now,
//! which downloads with a progress bar, installs and relaunches. "Check for
//! Updates…" in the menu-bar menu checks on demand.
//!
//! Tauri's updater plugin downloads the release and checks its signature
//! against the public key in `tauri.conf.json` (`plugins.updater.pubkey`)
//! before anything is installed; the feed (`plugins.updater.endpoints`,
//! Tauri's updater JSON) only names the release. The feed is the
//! `latest.json` of the newest release on GitHub
//! (`…/releases/latest/download/latest.json`), which names the update archive
//! attached to that same release (`scripts/update-feed.mjs` writes it).
//! RC builds select a published tag first because GitHub's latest link
//! excludes prereleases. They prefer any newer stable to a newer RC. With
//! no key, or no feed, the app makes no update check at all.
//! `OPENBOX_UPDATE_FEED` overrides the feed at run time (a tester's local
//! feed); the key cannot be overridden, so an override can only point at
//! releases signed with OpenBox's key.

use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use serde::{Deserialize, Serialize};
use tauri::async_runtime::JoinHandle;
use tauri::{AppHandle, Emitter, Manager};
use tauri_plugin_updater::{Update, UpdaterExt};

#[cfg(any(windows, test))]
mod installer;
mod releases;

pub const UPDATE_EVENT: &str = "openbox://update";
/// The "Check for Updates…" item in the app menu and the menu bar extra; the
/// web app also receives this id as a `menu` event and shows its update sheet.
pub const MENU_ID: &str = "updates";
pub const MENU_LABEL: &str = "Check for Updates…";

/// How long "Cancel" keeps the window away.
const DAY: Duration = Duration::from_secs(24 * 60 * 60);
/// Wall-clock gap between checks. A sleeping Mac does not advance timers, so
/// the loop wakes every `TICK` and compares wall-clock time.
const CHECK_EVERY: Duration = Duration::from_secs(60 * 60);
const TICK: Duration = Duration::from_secs(5 * 60);
const STATE_FILE: &str = "update-state.json";

/// What the update window shows; sent to it on every change.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(tag = "phase", rename_all = "snake_case")]
pub enum Phase {
    Idle,
    Checking,
    UpToDate {
        current: String,
    },
    Available {
        current: String,
        version: String,
    },
    Downloading {
        version: String,
        downloaded: u64,
        total: Option<u64>,
    },
    /// Downloaded, but the install could not start yet; `reason` says why.
    Ready {
        version: String,
        reason: Option<String>,
    },
    Installing {
        version: String,
    },
    Failed {
        message: String,
    },
}

/// What the developer chose, kept in the app's data folder across restarts.
#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct UpdateState {
    /// "Skip This Version": never offered again on its own; a later release is.
    skipped: Option<String>,
    /// "Cancel": no automatic offer before this time (Unix seconds).
    remind_after: Option<u64>,
    /// The version last announced with a macOS notification.
    notified: Option<String>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Choice {
    Install,
    Later,
    Skip,
}

pub fn parse_choice(s: &str) -> Option<Choice> {
    match s {
        "install" => Some(Choice::Install),
        "later" => Some(Choice::Later),
        "skip" => Some(Choice::Skip),
        _ => None,
    }
}

/// Whether an automatic check may offer `version` now. "Check for Updates…"
/// ignores both: the developer asked.
pub fn should_prompt(state: &UpdateState, version: &str, now: u64) -> bool {
    state.skipped.as_deref() != Some(version) && state.remind_after.is_none_or(|t| now >= t)
}

pub fn apply(state: &mut UpdateState, choice: Choice, version: &str, now: u64) {
    match choice {
        Choice::Install => state.remind_after = None,
        Choice::Later => state.remind_after = Some(now + DAY.as_secs()),
        Choice::Skip => {
            state.skipped = Some(version.to_string());
            state.remind_after = None;
        }
    }
}

/// Whether an automatic check is due, by wall-clock time. A clock set back
/// since the last check counts as due.
pub fn check_due(last: Option<SystemTime>, now: SystemTime) -> bool {
    last.is_none_or(|t| now.duration_since(t).map_or(true, |e| e >= CHECK_EVERY))
}

/// True the first time a version is announced; the notification is shown once per version.
pub fn should_notify(state: &mut UpdateState, version: &str) -> bool {
    if state.notified.as_deref() == Some(version) {
        return false;
    }
    state.notified = Some(version.to_string());
    true
}

/// Whether the download moved enough to redraw: each whole percent, or each
/// MiB when the server sends no size.
pub fn progress_step(shown: u64, now: u64, total: Option<u64>) -> bool {
    match total {
        Some(t) if t > 0 => now * 100 / t > shown * 100 / t || now >= t,
        _ => now / (1 << 20) > shown / (1 << 20),
    }
}

/// Whether updates are on, from the app config's `plugins.updater` section:
/// a signing key, and a feed there or in `OPENBOX_UPDATE_FEED`.
pub fn enabled(updater: Option<&serde_json::Value>, feed_override: bool) -> bool {
    let field = |k: &str| updater.and_then(|u| u.get(k));
    let key = field("pubkey")
        .and_then(|v| v.as_str())
        .is_some_and(|k| !k.trim().is_empty());
    let feed = field("endpoints")
        .and_then(|v| v.as_array())
        .is_some_and(|a| !a.is_empty());
    key && (feed || feed_override)
}

pub fn feed_override() -> Option<tauri::Url> {
    std::env::var("OPENBOX_UPDATE_FEED")
        .ok()
        .and_then(|s| tauri::Url::parse(s.trim()).ok())
}

pub fn load(dir: &Path) -> UpdateState {
    crate::notify::read_state(dir, STATE_FILE)
}

pub fn save(dir: &Path, state: &UpdateState) -> std::io::Result<()> {
    crate::notify::write_state(dir, STATE_FILE, state)
}

fn now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_secs())
}

fn lock<T>(m: &Mutex<T>) -> std::sync::MutexGuard<'_, T> {
    m.lock().unwrap_or_else(|p| p.into_inner())
}

struct Updater {
    /// Serializes reset with completed checks, choices and download callbacks.
    generation: Mutex<u64>,
    /// `OPENBOX_UPDATE_FEED`; the config's endpoints otherwise.
    feed: Option<tauri::Url>,
    data_dir: PathBuf,
    state: Mutex<UpdateState>,
    phase: Mutex<Phase>,
    /// The release on offer, then being downloaded or installed.
    update: Mutex<Option<Update>>,
    /// The downloaded release, already checked against the signing key.
    bytes: Mutex<Option<Vec<u8>>>,
    download: Mutex<Option<JoinHandle<()>>>,
}

impl Updater {
    #[cfg(any(target_os = "macos", test))]
    fn reset(&self) -> std::io::Result<()> {
        let mut generation = lock(&self.generation);
        if matches!(*lock(&self.phase), Phase::Installing { .. }) {
            return Err(std::io::Error::other(
                "An update is installing. Wait for it to finish, then try again.",
            ));
        }
        let mut state = lock(&self.state);
        crate::notify::remove_state_file(&self.data_dir, STATE_FILE)?;
        *generation += 1;
        *state = UpdateState::default();
        if let Some(task) = lock(&self.download).take() {
            task.abort();
        }
        *lock(&self.bytes) = None;
        *lock(&self.update) = None;
        *lock(&self.phase) = Phase::Idle;
        Ok(())
    }

    fn remember(&self, f: impl FnOnce(&mut UpdateState)) {
        let mut state = lock(&self.state);
        f(&mut state);
        if let Err(e) = save(&self.data_dir, &state) {
            eprintln!("openbox-desktop: could not save update state: {e}");
        }
    }
}

#[cfg(target_os = "macos")]
pub fn reset(app: &AppHandle, data_dir: &Path) -> std::io::Result<()> {
    if let Some(updater) = app.try_state::<Updater>() {
        updater.reset()?;
        let _ = app.emit(UPDATE_EVENT, Phase::Idle);
        return Ok(());
    }
    crate::notify::remove_state_file(data_dir, STATE_FILE)
}

fn set_phase(app: &AppHandle, phase: Phase) {
    if let Some(updater) = app.try_state::<Updater>() {
        *lock(&updater.phase) = phase.clone();
    }
    let _ = app.emit(UPDATE_EVENT, phase);
}

fn open_window(app: &AppHandle) {
    let handle = app.clone();
    let _ = app.run_on_main_thread(move || crate::tray::open_main_window(&handle));
}

async fn find(
    app: &AppHandle,
    feed: Option<tauri::Url>,
) -> Result<Option<Update>, tauri_plugin_updater::Error> {
    let builder = app.updater_builder();
    if let Some(url) = feed {
        return builder.endpoints(vec![url])?.build()?.check().await;
    }
    let current = &app.package_info().version;
    let config = app.config().plugins.0.get("updater");
    if !releases::discover(current, config) {
        return builder
            .version_comparator(|installed, release| {
                release.version.pre.is_empty() && release.version.cmp_precedence(&installed).is_gt()
            })
            .build()?
            .check()
            .await;
    }
    let Some(version) = releases::latest(current).await? else {
        return Ok(None);
    };
    let url = releases::manifest(&version)?;
    let update = builder.endpoints(vec![url])?.build()?.check().await?;
    // A missing or mismatched feed for a newer tag is a publication error.
    if update
        .as_ref()
        .is_none_or(|u| u.version != version.to_string())
    {
        return Err(tauri_plugin_updater::Error::ReleaseNotFound);
    }
    Ok(update)
}

/// What "Check for Updates…" says when the check fails. The release site
/// answering without an update feed (no `latest.json` on the newest release,
/// or the releases are not public) is not a connection problem.
fn check_failed_message(e: &tauri_plugin_updater::Error) -> &'static str {
    match e {
        tauri_plugin_updater::Error::ReleaseNotFound => {
            "Catalyst couldn’t find update information for the latest release. Try again later."
        }
        _ => "Catalyst couldn’t check for updates. Check your internet connection and try again later.",
    }
}

/// Checks right away and then hourly when updates are on (see [`enabled`]); returns
/// whether it did, so the menu shows "Check for Updates…" only then.
pub fn start(app: &AppHandle, data_dir: PathBuf) -> bool {
    let feed = feed_override();
    if !enabled(app.config().plugins.0.get("updater"), feed.is_some()) {
        return false;
    }
    app.manage(Updater {
        generation: Mutex::new(0),
        feed,
        state: Mutex::new(load(&data_dir)),
        data_dir,
        phase: Mutex::new(Phase::Idle),
        update: Mutex::new(None),
        bytes: Mutex::new(None),
        download: Mutex::new(None),
    });
    let app = app.clone();
    tauri::async_runtime::spawn(every_tick(
        None,
        move |last| check_when_due(app.clone(), last),
        || async {
            tokio::time::sleep(TICK).await;
            true
        },
    ));
    true
}

/// Runs `check` and then `sleep`, for as long as `sleep` says to go on,
/// passing `state` from one check to the next. A check that stops early
/// still sleeps, so the loop never spins.
async fn every_tick<T, C, CF, S, SF>(mut state: T, mut check: C, mut sleep: S)
where
    C: FnMut(T) -> CF,
    CF: std::future::Future<Output = T>,
    S: FnMut() -> SF,
    SF: std::future::Future<Output = bool>,
{
    loop {
        state = check(state).await;
        if !sleep().await {
            return;
        }
    }
}

/// One tick: checks for an update when one is due and nothing else is on
/// screen or holding the setup gate. Returns when it last checked.
async fn check_when_due(app: AppHandle, last: Option<SystemTime>) -> Option<SystemTime> {
    let due = check_due(last, SystemTime::now());
    let updater = app.state::<Updater>();
    // Never interrupt an offer, a download or a result on screen.
    if !(crate::setup::ready(&app)
        && !crate::setup::active(&app)
        && due
        && *lock(&updater.phase) == Phase::Idle)
    {
        return last;
    }
    let Ok(_workflow) = crate::setup::ordinary_operation(&app) else {
        return last;
    };
    let checked = Some(SystemTime::now());
    let generation = *lock(&updater.generation);
    let result = find(&app, updater.feed.clone()).await;
    // Held through the offer, so a reset cannot land between the check and it.
    let current = lock(&updater.generation);
    if generation != *current {
        return checked;
    }
    match result {
        Ok(Some(update)) => offer(&app, update, false),
        Ok(None) => {}
        Err(e) => eprintln!("openbox-desktop: update check failed: {e}"),
    }
    checked
}

/// Puts a release on offer: the update window, and a notification once per version.
fn offer(app: &AppHandle, update: Update, asked: bool) {
    use tauri_plugin_notification::NotificationExt;
    let updater = app.state::<Updater>();
    if !asked && !should_prompt(&lock(&updater.state), &update.version, now()) {
        return;
    }
    let phase = Phase::Available {
        current: update.current_version.clone(),
        version: update.version.clone(),
    };
    let version = update.version.clone();
    *lock(&updater.update) = Some(update);
    set_phase(app, phase);
    let mut first = false;
    updater.remember(|s| first = should_notify(s, &version));
    // With notifications turned off the version still counts as announced, so
    // turning them back on does not announce it late; the window opens either way.
    let notify = app
        .try_state::<crate::notify::NotificationStore>()
        .is_none_or(|store| store.enabled());
    if first && notify {
        let shown = app
            .notification()
            .builder()
            .title(format!("Catalyst {version} is available"))
            .body("Open Catalyst to install it.")
            .show();
        if let Err(e) = shown {
            eprintln!("openbox-desktop: notification failed: {e}");
        }
    }
    open_window(app);
}

/// "Check for Updates…": opens the window and always answers there.
pub fn check_now(app: &AppHandle) {
    if !crate::setup::ready(app) || crate::setup::active(app) {
        return;
    }
    let Ok(workflow) = crate::setup::ordinary_operation(app) else {
        return;
    };
    let Some(updater) = app.try_state::<Updater>() else {
        return;
    };
    let current_generation = lock(&updater.generation);
    let generation = *current_generation;
    open_window(app);
    let busy = matches!(
        *lock(&updater.phase),
        Phase::Checking
            | Phase::Downloading { .. }
            | Phase::Ready { .. }
            | Phase::Installing { .. }
    );
    if busy {
        let phase = lock(&updater.phase).clone();
        let _ = app.emit(UPDATE_EVENT, phase);
        return;
    }
    set_phase(app, Phase::Checking);
    let (app, feed) = (app.clone(), updater.feed.clone());
    tauri::async_runtime::spawn(async move {
        let _workflow = workflow;
        let result = find(&app, feed).await;
        let updater = app.state::<Updater>();
        let current = lock(&updater.generation);
        if generation != *current {
            return;
        }
        match result {
            Ok(Some(update)) => offer(&app, update, true),
            Ok(None) => set_phase(
                &app,
                Phase::UpToDate {
                    current: app.package_info().version.to_string(),
                },
            ),
            Err(e) => {
                eprintln!("openbox-desktop: update check failed: {e}");
                set_phase(
                    &app,
                    Phase::Failed {
                        message: check_failed_message(&e).into(),
                    },
                );
            }
        }
    });
}

fn start_download(app: &AppHandle, generation: u64) -> Result<(), String> {
    let updater = app.state::<Updater>();
    let update = lock(&updater.update)
        .clone()
        .ok_or("there is no update to install")?;
    let version = update.version.clone();
    set_phase(
        app,
        Phase::Downloading {
            version: version.clone(),
            downloaded: 0,
            total: None,
        },
    );
    let handle = app.clone();
    let task = tauri::async_runtime::spawn(async move {
        let (mut got, mut shown) = (0u64, 0u64);
        let result = update
            .download(
                |chunk, total| {
                    let updater = handle.state::<Updater>();
                    let current = lock(&updater.generation);
                    if generation != *current {
                        return;
                    }
                    got += chunk as u64;
                    if progress_step(shown, got, total) {
                        shown = got;
                        set_phase(
                            &handle,
                            Phase::Downloading {
                                version: version.clone(),
                                downloaded: got,
                                total,
                            },
                        );
                    }
                },
                || {},
            )
            .await;
        {
            let updater = handle.state::<Updater>();
            let current = lock(&updater.generation);
            if generation != *current {
                return;
            }
            match result {
                Ok(bytes) => {
                    *lock(&updater.bytes) = Some(bytes);
                    // Not sent to the window: the install starts right away.
                    *lock(&updater.phase) = Phase::Ready {
                        version: version.clone(),
                        reason: None,
                    };
                }
                Err(e) => {
                    eprintln!("openbox-desktop: update download failed: {e}");
                    set_phase(
                        &handle,
                        Phase::Failed {
                            message: "Couldn’t download the update. Try again later.".into(),
                        },
                    );
                    return;
                }
            }
        }
        // "Update Now" asked for the whole update. When something holds the
        // install back, such as an open Workspace session, the window says so
        // and offers "Install and relaunch".
        if let Err(reason) = install_downloaded(&handle).await {
            let updater = handle.state::<Updater>();
            let current = lock(&updater.generation);
            let waiting = matches!(*lock(&updater.phase), Phase::Ready { .. });
            if generation == *current && waiting {
                set_phase(
                    &handle,
                    Phase::Ready {
                        version,
                        reason: Some(reason),
                    },
                );
            }
        }
    });
    *lock(&updater.download) = Some(task);
    Ok(())
}

#[tauri::command]
pub fn update_phase(app: AppHandle) -> Phase {
    app.try_state::<Updater>()
        .map_or(Phase::Idle, |u| lock(&u.phase).clone())
}

/// The developer's answer to the offer: "install", "later" or "skip".
#[tauri::command]
pub fn update_choose(app: AppHandle, choice: String) -> Result<(), String> {
    let _workflow = crate::setup::ordinary_operation(&app)?;
    if !crate::setup::ready(&app) || crate::setup::active(&app) {
        return Err("Finish setup before changing update settings".into());
    }
    let updater = app.try_state::<Updater>().ok_or("updates are off")?;
    let generation = lock(&updater.generation);
    let choice = parse_choice(&choice).ok_or("unknown choice")?;
    let Phase::Available { version, .. } = lock(&updater.phase).clone() else {
        return Err("no update is on offer".into());
    };
    updater.remember(|s| apply(s, choice, &version, now()));
    if choice == Choice::Install {
        return start_download(&app, *generation);
    }
    *lock(&updater.update) = None;
    set_phase(&app, Phase::Idle);
    Ok(())
}

/// Stops a download, or closes a result ("You're up to date!", an error).
/// Closing an update that was on offer counts as "Cancel": without that, the
/// next hourly check would offer it again.
#[tauri::command]
pub fn update_close(app: AppHandle) {
    let Some(updater) = app.try_state::<Updater>() else {
        return;
    };
    let _generation = lock(&updater.generation);
    if matches!(*lock(&updater.phase), Phase::Installing { .. }) {
        return;
    }
    if let Some(task) = lock(&updater.download).take() {
        task.abort();
    }
    *lock(&updater.bytes) = None;
    if let Some(update) = lock(&updater.update).take() {
        updater.remember(|s| apply(s, Choice::Later, &update.version, now()));
    }
    set_phase(&app, Phase::Idle);
}

/// Installs the download, checking its signature again first. On Windows this
/// starts the installer and ends the app.
fn install(update: &Update, bytes: &[u8]) -> Result<(), String> {
    #[cfg(windows)]
    {
        update.verify(bytes).map_err(|e| e.to_string())?;
        installer::start(bytes).map_err(|e| e.to_string())
    }
    #[cfg(not(windows))]
    update.install(bytes).map_err(|e| e.to_string())
}

/// "Install and relaunch", for a download whose install could not start by itself.
#[tauri::command]
pub async fn update_install(app: AppHandle) -> Result<(), String> {
    install_downloaded(&app).await
}

/// Replaces the app with the verified download and restarts it.
async fn install_downloaded(app: &AppHandle) -> Result<(), String> {
    let _workflow = crate::setup::ordinary_operation(app)?;
    if !crate::setup::ready(app) || crate::setup::active(app) {
        return Err("Finish setup before installing updates".into());
    }
    let updater = app.try_state::<Updater>().ok_or("updates are off")?;
    let workspace = app.state::<crate::workspace::Host>();
    let admission = workspace.before_install()?;
    let (update, bytes) = {
        let _generation = lock(&updater.generation);
        let Phase::Ready { version, .. } = lock(&updater.phase).clone() else {
            return Err("the update is not downloaded yet".into());
        };
        let update = lock(&updater.update).clone().ok_or("the update is gone")?;
        let bytes = lock(&updater.bytes).take().ok_or("the download is gone")?;
        set_phase(app, Phase::Installing { version });
        (update, bytes)
    };
    let installed = tauri::async_runtime::spawn_blocking(move || install(&update, &bytes))
        .await
        .map_err(|e| e.to_string())
        .and_then(|r| r);
    if installed.is_ok() {
        workspace.installed();
    }
    drop(admission);
    match installed {
        Ok(()) => {
            #[cfg(target_os = "macos")]
            {
                // The normal shutdown coordinator relaunches without resuming protection.
                app.exit(crate::AUTOMATED_RELAUNCH_CODE);
                Ok(())
            }
            #[cfg(not(target_os = "macos"))]
            app.restart()
        }
        Err(e) => {
            eprintln!("openbox-desktop: update install failed: {e}");
            let message = "Couldn’t install the update. Try again later.".to_string();
            set_phase(
                app,
                Phase::Failed {
                    message: message.clone(),
                },
            );
            Err(message)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reset_erases_update_choices_and_download_and_invalidates_old_work() {
        let dir = tempfile::tempdir().unwrap();
        let updater = Updater {
            generation: Mutex::new(4),
            feed: None,
            data_dir: dir.path().to_path_buf(),
            state: Mutex::new(UpdateState::default()),
            phase: Mutex::new(Phase::Ready {
                version: "2.0.0".into(),
                reason: None,
            }),
            update: Mutex::new(None),
            bytes: Mutex::new(Some(vec![1, 2, 3])),
            download: Mutex::new(None),
        };
        updater.remember(|state| apply(state, Choice::Skip, "2.0.0", 123));
        assert!(dir.path().join(STATE_FILE).exists());
        updater.reset().unwrap();
        assert_eq!(*lock(&updater.generation), 5);
        assert_eq!(*lock(&updater.phase), Phase::Idle);
        assert!(lock(&updater.bytes).is_none());
        assert!(should_prompt(&lock(&updater.state), "2.0.0", 123));
        assert!(!dir.path().join(STATE_FILE).exists());
        updater.reset().unwrap();
    }

    /// While setup holds its gate, `ordinary_operation` fails and the check
    /// stops early. The loop must still sleep a tick after every such check
    /// instead of spinning.
    #[tokio::test]
    async fn the_loop_sleeps_after_a_check_the_setup_gate_refuses() {
        let gate = std::sync::Arc::new(tokio::sync::RwLock::new(()));
        let _setup = gate.clone().try_write_owned().unwrap();
        let order = std::cell::RefCell::new(Vec::new());
        let mut sleeps = 0;
        let checks = std::cell::Cell::new(0);
        tokio::time::timeout(
            Duration::from_secs(5),
            every_tick(
                None::<SystemTime>,
                |last| {
                    checks.set(checks.get() + 1);
                    order.borrow_mut().push("check");
                    // As ordinary_operation does: try_read_owned on the gate.
                    assert!(
                        gate.clone().try_read_owned().is_err(),
                        "the setup gate was free"
                    );
                    async move { last }
                },
                || {
                    sleeps += 1;
                    order.borrow_mut().push("sleep");
                    let go_on = sleeps < 3;
                    async move { go_on }
                },
            ),
        )
        .await
        .expect("the loop spun instead of sleeping");
        assert_eq!((checks.get(), sleeps), (3, 3));
        assert_eq!(
            *order.borrow(),
            ["check", "sleep", "check", "sleep", "check", "sleep"]
        );
    }

    #[test]
    fn failed_reset_preserves_update_state_for_retry() {
        let dir = tempfile::tempdir().unwrap();
        std::fs::create_dir(dir.path().join(STATE_FILE)).unwrap();
        let updater = Updater {
            generation: Mutex::new(4),
            feed: None,
            data_dir: dir.path().to_path_buf(),
            state: Mutex::new(UpdateState::default()),
            phase: Mutex::new(Phase::Ready {
                version: "2.0.0".into(),
                reason: None,
            }),
            update: Mutex::new(None),
            bytes: Mutex::new(Some(vec![1])),
            download: Mutex::new(None),
        };
        assert!(updater.reset().is_err());
        assert_eq!(*lock(&updater.generation), 4);
        assert!(lock(&updater.bytes).is_some());
        std::fs::remove_dir(dir.path().join(STATE_FILE)).unwrap();
        updater.reset().unwrap();
        assert_eq!(*lock(&updater.generation), 5);
    }

    #[test]
    fn a_release_without_an_update_feed_is_not_a_connection_problem() {
        use tauri_plugin_updater::Error;
        assert_eq!(
            check_failed_message(&Error::ReleaseNotFound),
            "Catalyst couldn’t find update information for the latest release. Try again later."
        );
        assert!(check_failed_message(&Error::EmptyEndpoints).contains("internet connection"));
    }

    #[test]
    fn updates_need_a_signing_key_and_a_feed() {
        use serde_json::json;
        let feed = json!({"pubkey": "dW50cnVzdGVk", "endpoints": ["https://openbox.ai/desktop/latest.json"]});
        assert!(enabled(Some(&feed), false));
        assert!(!enabled(None, true), "no updater section: off");
        assert!(
            !enabled(
                Some(&json!({"pubkey": "", "endpoints": ["https://x"]})),
                true
            ),
            "no key: off"
        );
        assert!(
            !enabled(Some(&json!({"pubkey": "   "})), true),
            "a blank key is no key"
        );
        assert!(
            !enabled(Some(&json!({"pubkey": "k"})), false),
            "a key but no feed: off"
        );
        assert!(
            enabled(Some(&json!({"pubkey": "k", "endpoints": []})), true),
            "a run-time feed is enough"
        );
    }

    #[test]
    fn cancel_waits_a_day() {
        let mut s = UpdateState::default();
        let t = 1_000_000;
        assert!(should_prompt(&s, "1.1.0", t));
        apply(&mut s, Choice::Later, "1.1.0", t);
        assert!(!should_prompt(&s, "1.1.0", t + 60));
        assert!(
            !should_prompt(&s, "1.2.0", t + 60),
            "a snooze covers any release"
        );
        assert!(should_prompt(&s, "1.1.0", t + DAY.as_secs()));
    }

    #[test]
    fn checks_are_hourly_by_the_wall_clock() {
        let t = UNIX_EPOCH + Duration::from_secs(1_000_000);
        assert!(check_due(None, t), "at launch");
        assert!(!check_due(Some(t), t + CHECK_EVERY - TICK));
        assert!(check_due(Some(t), t + CHECK_EVERY));
        assert!(check_due(Some(t), t - TICK), "a clock set back");
    }

    #[test]
    fn a_skipped_version_stays_quiet_until_a_later_release() {
        let mut s = UpdateState::default();
        apply(&mut s, Choice::Skip, "1.1.0", 0);
        assert!(!should_prompt(&s, "1.1.0", 0));
        assert!(should_prompt(&s, "1.2.0", 0));
    }

    #[test]
    fn install_clears_a_snooze() {
        let mut s = UpdateState::default();
        apply(&mut s, Choice::Later, "1.1.0", 0);
        apply(&mut s, Choice::Install, "1.1.0", 10);
        assert!(should_prompt(&s, "1.1.0", 10));
    }

    #[test]
    fn each_version_notifies_once_across_restarts() {
        let dir = tempfile::tempdir().unwrap();
        let mut s = load(dir.path());
        assert!(should_notify(&mut s, "1.1.0"));
        assert!(!should_notify(&mut s, "1.1.0"));
        apply(&mut s, Choice::Skip, "1.1.0", 0);
        save(dir.path(), &s).unwrap();

        let mut restarted = load(dir.path());
        assert_eq!(restarted, s);
        assert!(
            !should_notify(&mut restarted, "1.1.0"),
            "a restart does not repeat"
        );
        assert!(
            !should_prompt(&restarted, "1.1.0", 0),
            "a skip survives a restart"
        );
        assert!(
            should_notify(&mut restarted, "1.2.0"),
            "a later release notifies again"
        );
    }

    #[test]
    fn only_the_three_answers_are_accepted() {
        assert_eq!(parse_choice("install"), Some(Choice::Install));
        assert_eq!(parse_choice("later"), Some(Choice::Later));
        assert_eq!(parse_choice("skip"), Some(Choice::Skip));
        assert_eq!(parse_choice("Install"), None);
        assert_eq!(parse_choice(""), None);
    }

    #[test]
    fn progress_redraws_per_percent_or_per_mib() {
        let total = Some(1_000);
        assert!(!progress_step(0, 9, total), "under one percent");
        assert!(progress_step(0, 10, total));
        assert!(!progress_step(10, 19, total));
        assert!(
            progress_step(990, 1_000, total),
            "the last chunk always draws"
        );
        let mib = 1 << 20;
        assert!(!progress_step(0, mib - 1, None));
        assert!(progress_step(0, mib, None));
    }

    #[test]
    fn the_window_receives_a_tagged_phase() {
        let json = serde_json::to_value(Phase::Downloading {
            version: "0.3.0".into(),
            downloaded: 5,
            total: Some(10),
        })
        .unwrap();
        assert_eq!(
            json,
            serde_json::json!({"phase": "downloading", "version": "0.3.0", "downloaded": 5, "total": 10})
        );
        assert_eq!(
            serde_json::to_value(Phase::UpToDate {
                current: "1.0.0".into()
            })
            .unwrap(),
            serde_json::json!({"phase": "up_to_date", "current": "1.0.0"})
        );
    }
}
