//! Native notifications with no window open: every 60 s the app runs
//! `status --summary`, and notifies on a new BLOCK, HALT or WARN finding or a
//! lane going from up to down. Network changes also wake the poller on macOS
//! to check for VPN interruptions. Actionable questions arrive through the bounded
//! `attention notifications` cursor, at most once each.
//! What was already notified is kept in the app's own data directory (never
//! `~/.openbox`), so a restart neither repeats nor skips.
//! Settings → General can turn OpenBox's notifications off. The choice is kept
//! next to that state; while it is off every pass still runs and remembers what
//! it saw, so turning notifications back on never replays what arrived meanwhile.

use std::collections::{BTreeMap, VecDeque};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

#[cfg(target_os = "macos")]
use objc2_foundation::{ns_string, NSBundle, NSString};
use serde::{Deserialize, Serialize};
use serde_json::Value;
#[cfg(target_os = "macos")]
use tauri::Manager;
use tokio::sync::Mutex;

pub const POLL: Duration = Duration::from_secs(60);
/// Ids remembered per kind; status lists at most 50 recent findings.
const REMEMBER: usize = 500;
/// More new findings than this in one poll become a single summary.
const BURST: usize = 3;
const STATE_FILE: &str = "notify-state.json";
const SETTINGS_FILE: &str = "notify-settings.json";
/// System Settings → Notifications; `id` selects the app on macOS 13 and later.
const MACOS_NOTIFICATION_SETTINGS: &str =
    "x-apple.systempreferences:com.apple.Notifications-Settings.extension";

/// The developer's choice in Settings → General. The app has always notified,
/// so a missing or unreadable file reads as on.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
struct NotifySettings {
    enabled: bool,
}

impl Default for NotifySettings {
    fn default() -> Self {
        Self { enabled: true }
    }
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct NotifyState {
    findings: VecDeque<String>,
    questions: VecDeque<String>,
    lanes: BTreeMap<String, bool>,
    attention_cursor: String,
    relay_interrupted: bool,
}

#[derive(Debug)]
struct NotificationState {
    value: NotifyState,
    generation: u64,
}

/// Owns notification delivery state and the on/off choice for the poller,
/// Settings and clean uninstall. A generation change invalidates CLI results
/// that were already in flight.
#[derive(Debug, Clone)]
pub struct NotificationStore {
    inner: Arc<Mutex<NotificationState>>,
    /// Read lock-free by every sender; written only under `inner`'s lock.
    enabled: Arc<AtomicBool>,
    data_dir: PathBuf,
}

impl NotificationStore {
    pub fn new(data_dir: PathBuf) -> Self {
        let settings: NotifySettings = read_state(&data_dir, SETTINGS_FILE);
        Self {
            inner: Arc::new(Mutex::new(NotificationState {
                value: load(&data_dir),
                generation: 0,
            })),
            enabled: Arc::new(AtomicBool::new(settings.enabled)),
            data_dir,
        }
    }

    /// Whether OpenBox posts notifications at all; macOS still decides whether
    /// a posted one appears.
    pub fn enabled(&self) -> bool {
        self.enabled.load(Ordering::SeqCst)
    }

    /// Saves the choice, then applies it: the next notice already follows it.
    pub(crate) fn settings_path(&self) -> PathBuf {
        self.data_dir.join(SETTINGS_FILE)
    }

    pub(crate) fn reload_settings(&self) {
        let settings: NotifySettings = read_state(&self.data_dir, SETTINGS_FILE);
        self.enabled.store(settings.enabled, Ordering::SeqCst);
    }

    pub async fn set_enabled(&self, enabled: bool) -> std::io::Result<()> {
        let _state = self.inner.lock().await;
        write_state(&self.data_dir, SETTINGS_FILE, &NotifySettings { enabled })?;
        self.enabled.store(enabled, Ordering::SeqCst);
        Ok(())
    }

    async fn snapshot(&self) -> (u64, String) {
        let state = self.inner.lock().await;
        (state.generation, state.value.attention_cursor.clone())
    }

    async fn update_if_current<R>(
        &self,
        generation: u64,
        update: impl FnOnce(&mut NotifyState) -> R,
    ) -> Option<(R, std::io::Result<()>)> {
        let mut state = self.inner.lock().await;
        if state.generation != generation {
            return None;
        }
        let result = update(&mut state.value);
        let persisted = save(&self.data_dir, &state.value);
        Some((result, persisted))
    }

    /// Forgets what was notified and the on/off choice, as a fresh install has neither.
    #[cfg(any(target_os = "macos", test))]
    pub async fn reset(&self) -> std::io::Result<()> {
        let mut state = self.inner.lock().await;
        let empty = NotifyState::default();
        remove_state_file(&self.data_dir, STATE_FILE)?;
        remove_state_file(&self.data_dir, SETTINGS_FILE)?;
        state.value = empty;
        state.generation += 1;
        self.enabled
            .store(NotifySettings::default().enabled, Ordering::SeqCst);
        Ok(())
    }
}

#[tauri::command]
pub fn notifications_enabled(store: tauri::State<'_, NotificationStore>) -> bool {
    store.enabled()
}

#[tauri::command]
pub async fn set_notifications_enabled(
    app: tauri::AppHandle,
    store: tauri::State<'_, NotificationStore>,
    enabled: bool,
) -> Result<(), String> {
    let _workflow = crate::setup::ordinary_operation(&app)?;
    if !crate::setup::ready(&app) || crate::setup::active(&app) {
        return Err("Finish setup to save notification choices.".into());
    }
    store.set_enabled(enabled).await.map_err(|e| e.to_string())
}

/// Opens the operating system's notification settings at this app. The URL is
/// built here, so the window's opener scope stays `https:` only.
#[tauri::command]
pub fn open_notification_settings(app: tauri::AppHandle) -> Result<(), String> {
    use tauri_plugin_opener::OpenerExt;
    let url = notification_settings_url(&app.config().identifier).ok_or(if cfg!(windows) {
        "Open Windows Settings › System › Notifications."
    } else {
        "Open your system’s notification settings."
    })?;
    app.opener()
        .open_url(url, None::<&str>)
        .map_err(|e| e.to_string())
}

fn notification_settings_url(bundle_id: &str) -> Option<String> {
    cfg!(target_os = "macos").then(|| format!("{MACOS_NOTIFICATION_SETTINGS}?id={bundle_id}"))
}

#[cfg(target_os = "macos")]
#[tauri::command]
pub async fn clear_desktop_state(
    app: tauri::AppHandle,
    store: tauri::State<'_, NotificationStore>,
) -> Result<(), String> {
    let _workflow = crate::setup::ordinary_operation(&app)?;
    crate::setup::ensure_cleanup_ready(&app).await?;
    crate::install::remove_unusable_after_cleanup(&app).await?;
    let dir = app.path().app_data_dir().map_err(|e| e.to_string())?;
    crate::analytics::reset(&app, &dir)
        .await
        .map_err(|e| e.to_string())?;
    crate::update::reset(&app, &dir).map_err(|e| e.to_string())?;
    store.reset().await.map_err(|e| e.to_string())?;
    crate::setup::clear_receipt(&app)?;
    crate::setup::reset(&app);
    crate::backup::after_uninstall(&app);
    if !clear_delivered_notifications(&app).await {
        use tauri_plugin_dialog::{DialogExt, MessageDialogKind};
        app.dialog()
            .message("Earlier Catalyst notifications may still appear in Notification Center. You can dismiss them there.")
            .title("Catalyst couldn’t clear its notifications")
            .kind(MessageDialogKind::Warning)
            .show(|_| {});
    }
    Ok(())
}

#[cfg(target_os = "macos")]
async fn clear_delivered_notifications(app: &tauri::AppHandle) -> bool {
    let app_id = app.config().identifier.clone();
    let (send, receive) = tokio::sync::oneshot::channel();
    if app
        .run_on_main_thread(move || {
            let cleared = clear_owned_notifications(
                &NSBundle::mainBundle(),
                &app_id,
                tauri::is_dev(),
                clear_default_center,
            );
            let _ = send.send(cleared);
        })
        .is_err()
    {
        return false;
    }
    receive.await.unwrap_or(false)
}

#[cfg(target_os = "macos")]
fn clear_owned_notifications(
    bundle: &NSBundle,
    app_id: &str,
    dev: bool,
    clear: impl FnOnce() -> bool,
) -> bool {
    // The delivery plugin uses Terminal in development and can override
    // NSBundle's effective identifier. Check the app's Info.plist as well.
    if dev {
        return false;
    }
    let expected = NSString::from_str(app_id);
    let info_matches = |key: &NSString, value: &NSString| {
        bundle
            .objectForInfoDictionaryKey(key)
            .is_some_and(|entry| entry.downcast_ref::<NSString>() == Some(value))
    };
    info_matches(ns_string!("CFBundlePackageType"), ns_string!("APPL"))
        && info_matches(ns_string!("CFBundleIdentifier"), &expected)
        && bundle.bundleIdentifier().as_deref() == Some(&*expected)
        && clear()
}

#[cfg(target_os = "macos")]
fn clear_default_center() -> bool {
    use objc2::{
        msg_send,
        rc::Retained,
        runtime::{AnyClass, AnyObject},
    };
    // Use the same center as notify-rust's mac-notification-sys backend.
    let Some(class) = AnyClass::get(c"NSUserNotificationCenter") else {
        return false;
    };
    // SAFETY: these Foundation selectors have no arguments, and the default
    // center is retained and used only on the main thread.
    unsafe {
        let center: Option<Retained<AnyObject>> = msg_send![class, defaultUserNotificationCenter];
        let Some(center) = center else { return false };
        let _: () = msg_send![&*center, removeAllDeliveredNotifications];
    }
    true
}

#[cfg(any(target_os = "macos", test))]
pub fn remove_state_file(dir: &Path, name: &str) -> std::io::Result<()> {
    match std::fs::remove_file(dir.join(name)) {
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(()),
        result => result,
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Notice {
    Blocked {
        id: String,
        verdict: String,
        summary: String,
    },
    ManyBlocked {
        count: usize,
    },
    /// A rule or the session goal was broken, but the action went ahead.
    Warned {
        id: String,
        /// `"rule"` or `"goal"`.
        source: String,
        summary: String,
    },
    ManyWarned {
        count: usize,
    },
    RelayInterrupted,
    LaneDown {
        lane: String,
    },
    Question {
        id: String,
        tool: String,
        reason: String,
    },
}

impl Notice {
    /// What happened, what it means, and nothing more: the notification opens Catalyst,
    /// where the one thing to do next is.
    pub fn title_body(&self) -> (String, String) {
        let or_open = |summary: &str| {
            if summary.is_empty() {
                "Open Catalyst to see what happened.".to_string()
            } else {
                summary.to_string()
            }
        };
        match self {
            Notice::Blocked {
                verdict, summary, ..
            } => (
                if verdict == "HALT" {
                    "Catalyst stopped an agent".into()
                } else {
                    "Catalyst blocked an action".into()
                },
                or_open(summary),
            ),
            Notice::ManyBlocked { count } => (
                format!("Catalyst blocked {count} actions"),
                "Open Catalyst to see them.".into(),
            ),
            Notice::Warned {
                source, summary, ..
            } => (
                if source == "goal" {
                    "An agent may be going off its goal".into()
                } else {
                    "Catalyst warned an agent".into()
                },
                or_open(summary),
            ),
            Notice::ManyWarned { count } => (
                format!("Catalyst warned about {count} actions"),
                "Nothing was stopped. Open Catalyst to see them.".into(),
            ),
            Notice::RelayInterrupted => (
                "Browser chats paused".into(),
                "It won’t record new chats while your VPN is connected. Disconnect the VPN to resume.".into(),
            ),
            // The model the checks use can't be reached: say what still works, not which lane.
            Notice::LaneDown { .. } => (
                "Goal checks are paused".into(),
                "Catalyst can’t work out your goal right now. Clear rules still work.".into(),
            ),
            Notice::Question { tool, reason, .. } => (
                format!("{} needs your answer", crate::tray::agent_name(tool)),
                if reason.is_empty() {
                    "Open Catalyst to answer.".into()
                } else {
                    reason.clone()
                },
            ),
        }
    }
}

fn remember(list: &mut VecDeque<String>, id: &str) -> bool {
    if list.iter().any(|x| x == id) {
        return false;
    }
    list.push_back(id.to_string());
    while list.len() > REMEMBER {
        list.pop_front();
    }
    true
}

fn str_of<'a>(v: &'a Value, k: &str) -> &'a str {
    v.get(k).and_then(Value::as_str).unwrap_or("")
}

/// Delivers new findings one by one, or as a single summary past `BURST`,
/// remembering each id only after its notification succeeds.
fn deliver_burst<E>(
    seen: &mut VecDeque<String>,
    items: Vec<(String, Notice)>,
    summary: impl FnOnce(usize) -> Notice,
    deliver: &mut impl FnMut(Notice) -> Result<(), E>,
) -> Result<(), E> {
    if items.len() > BURST {
        deliver(summary(items.len()))?;
        for (id, _) in items {
            remember(seen, &id);
        }
    } else {
        for (id, notice) in items {
            deliver(notice)?;
            remember(seen, &id);
        }
    }
    Ok(())
}

/// Deliver what is new in this `status` document, committing suppression state
/// only after each native notification succeeds.
pub fn deliver_status<E>(
    state: &mut NotifyState,
    status: &Value,
    mut deliver: impl FnMut(Notice) -> Result<(), E>,
) -> Result<(), E> {
    // Missing or inconclusive readings must not rearm a warning.
    let relay = &status["relay"];
    match relay["vpn_active"].as_bool() {
        Some(false) => state.relay_interrupted = false,
        Some(true) if relay["consent"] == "granted" && !state.relay_interrupted => {
            deliver(Notice::RelayInterrupted)?;
            state.relay_interrupted = true;
        }
        _ => {}
    }
    let mut blocked = Vec::new();
    let mut warned = Vec::new();
    for f in status
        .get("recent_findings")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
    {
        let (id, verdict) = (str_of(f, "id"), str_of(f, "verdict"));
        if id.is_empty() || state.findings.iter().any(|seen| seen == id) {
            continue;
        }
        if f.get("model_only").and_then(Value::as_bool) == Some(true) {
            continue;
        }
        match verdict {
            "BLOCK" | "HALT" => blocked.push((
                id.to_string(),
                Notice::Blocked {
                    id: id.into(),
                    verdict: verdict.into(),
                    summary: str_of(f, "summary").into(),
                },
            )),
            "WARN" => warned.push((
                id.to_string(),
                Notice::Warned {
                    id: id.into(),
                    source: str_of(f, "source").into(),
                    summary: str_of(f, "summary").into(),
                },
            )),
            _ => {}
        }
    }
    deliver_burst(
        &mut state.findings,
        blocked,
        |count| Notice::ManyBlocked { count },
        &mut deliver,
    )?;
    deliver_burst(
        &mut state.findings,
        warned,
        |count| Notice::ManyWarned { count },
        &mut deliver,
    )?;

    for l in status
        .get("lanes")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
    {
        let (lane, up) = (
            str_of(l, "lane"),
            l.get("up").and_then(Value::as_bool).unwrap_or(false),
        );
        if lane.is_empty() {
            continue;
        }
        if state.lanes.get(lane) == Some(&true) && !up {
            deliver(Notice::LaneDown { lane: lane.into() })?;
        }
        state.lanes.insert(lane.into(), up);
    }

    Ok(())
}

/// What to notify for this `status` document, updating `state`.
#[cfg(test)]
pub fn diff(state: &mut NotifyState, status: &Value) -> Vec<Notice> {
    let mut notices = Vec::new();
    deliver_status(state, status, |notice| {
        notices.push(notice);
        Ok::<_, std::convert::Infallible>(())
    })
    .expect("infallible status delivery");
    notices
}

/// Delivers one bounded Attention batch. Successfully delivered items are
/// remembered so a retry after a later failure intentionally suppresses them;
/// the opaque cursor advances only after the whole batch is handled.
fn deliver_attention_batch<E>(
    state: &mut NotifyState,
    batch: &Value,
    mut deliver: impl FnMut(Notice) -> Result<(), E>,
) -> Result<bool, E> {
    for item in batch
        .get("items")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
    {
        let id = str_of(item, "id");
        if id.is_empty() || state.questions.iter().any(|seen| seen == id) {
            continue;
        }
        let notice = Notice::Question {
            id: str_of(item, "question_id").into(),
            tool: str_of(item, "provider").into(),
            reason: str_of(item, "reason").into(),
        };
        deliver(notice)?;
        remember(&mut state.questions, id);
    }
    if let Some(next) = batch.get("next_after").and_then(Value::as_str) {
        if !next.is_empty() {
            state.attention_cursor = next.into();
        }
    }
    Ok(batch
        .get("has_more")
        .and_then(Value::as_bool)
        .unwrap_or(false))
}

/// A sender that posts only while notifications are on. While they are off it
/// reports each notice as handled, so suppression ids and the Attention cursor
/// still advance and turning notifications back on replays nothing.
fn post_if_enabled<E>(
    enabled: bool,
    mut post: impl FnMut(Notice) -> Result<(), E>,
) -> impl FnMut(Notice) -> Result<(), E> {
    move |notice| if enabled { post(notice) } else { Ok(()) }
}

fn show(app: &tauri::AppHandle, notice: Notice) -> Result<(), tauri_plugin_notification::Error> {
    use tauri_plugin_notification::NotificationExt;
    let (title, body) = notice.title_body();
    app.notification().builder().title(title).body(body).show()
}

/// A state file in the app's data folder; a missing or unreadable one starts empty.
pub fn read_state<T: serde::de::DeserializeOwned + Default>(dir: &Path, file: &str) -> T {
    std::fs::read(dir.join(file))
        .ok()
        .and_then(|b| serde_json::from_slice(&b).ok())
        .unwrap_or_default()
}

/// Writes a state file atomically: a crash leaves the old copy, never half of one.
pub fn write_state<T: Serialize>(dir: &Path, file: &str, state: &T) -> std::io::Result<()> {
    std::fs::create_dir_all(dir)?;
    let tmp = dir.join(format!(".{file}.{}", std::process::id()));
    std::fs::write(
        &tmp,
        serde_json::to_vec(state).map_err(std::io::Error::other)?,
    )?;
    std::fs::rename(tmp, dir.join(file))
}

pub fn load(dir: &Path) -> NotifyState {
    read_state(dir, STATE_FILE)
}

pub fn save(dir: &Path, state: &NotifyState) -> std::io::Result<()> {
    write_state(dir, STATE_FILE, state)
}

/// Polls `status` from app start until quit; works with no window open. Each
/// pass reads the on/off choice, so a change in Settings applies without a relaunch.
pub fn start(app: tauri::AppHandle, runner: Arc<crate::cli::Runner>, store: NotificationStore) {
    tauri::async_runtime::spawn(async move {
        let mut tick = tokio::time::interval(POLL);
        #[cfg(target_os = "macos")]
        let network = NetworkChange::register();
        let mut vpn_active = None;
        // The decisions waiting as last read, so one failed read does not hide the count.
        let mut waiting = None;
        loop {
            #[cfg(target_os = "macos")]
            tokio::select! {
                biased;
                _ = tick.tick() => (),
                _ = NetworkChange::wait(network.as_ref()) => (),
            }
            #[cfg(not(target_os = "macos"))]
            tick.tick().await;
            if !crate::setup::ready(&app)
                || crate::setup::active(&app)
                || crate::protection::suspended(&app)
            {
                continue;
            }
            let Ok(_workflow) = crate::setup::ordinary_operation(&app) else {
                continue;
            };
            let (generation, _) = store.snapshot().await;
            let Some(status) = poll_status(&app, &runner).await else {
                continue;
            };
            if status["protection_lifecycle"]
                .as_str()
                .is_some_and(|phase| phase != "active")
            {
                continue;
            }
            waiting = waiting_after_poll(
                waiting,
                poll_attention_summary(&app, &runner).await.as_ref(),
            );
            let applied = store
                .update_if_current(generation, |state| {
                    if let Some(active) = status["relay"]["vpn_active"].as_bool() {
                        if vpn_active.replace(active) != Some(active) {
                            use tauri::Emitter;
                            let _ = app.emit("openbox-relay-vpn-changed", active);
                        }
                    }
                    crate::tray::set_health(
                        &app,
                        str_of(&status, "health"),
                        &crate::tray::restart_agents(&status),
                        waiting,
                    );
                    deliver_status(
                        state,
                        &status,
                        post_if_enabled(store.enabled(), |notice| show(&app, notice)),
                    )
                })
                .await;
            let Some((delivered, persisted)) = applied else {
                continue;
            };
            if let Err(e) = delivered {
                eprintln!("openbox-desktop: notification failed: {e}");
            }
            if let Err(e) = persisted {
                eprintln!("openbox-desktop: could not save notification state: {e}");
            }

            loop {
                let (generation, cursor) = store.snapshot().await;
                let Some(batch) = poll_attention(&app, &runner, &cursor).await else {
                    break;
                };
                let applied = store
                    .update_if_current(generation, |state| {
                        deliver_attention_batch(
                            state,
                            &batch,
                            post_if_enabled(store.enabled(), |notice| show(&app, notice)),
                        )
                    })
                    .await;
                let Some((delivered, persisted)) = applied else {
                    break;
                };
                if let Err(e) = persisted {
                    eprintln!("openbox-desktop: could not save notification state: {e}");
                }
                match delivered {
                    Ok(true) => continue,
                    Ok(false) => break,
                    Err(e) => {
                        eprintln!("openbox-desktop: notification failed: {e}");
                        break;
                    }
                }
            }
        }
    });
}

// Darwin coalesces network configuration changes. Only check the shared
// flag here. The CLI owns VPN detection, with the normal minute poll as
// fallback if registration fails or a change is missed.
#[cfg(target_os = "macos")]
struct NetworkChange(i32);

#[cfg(target_os = "macos")]
impl NetworkChange {
    fn register() -> Option<Self> {
        unsafe extern "C" {
            fn notify_register_check(name: *const libc::c_char, token: *mut i32) -> u32;
        }
        let mut token = 0;
        // SAFETY: the notification name is NUL-terminated and token is writable.
        let result = unsafe {
            notify_register_check(
                c"com.apple.system.config.network_change".as_ptr(),
                &mut token,
            )
        };
        if result != 0 {
            return None;
        }
        let registration = Self(token);
        registration.changed(); // The first check always signals. Startup already polls.
        Some(registration)
    }

    fn changed(&self) -> bool {
        unsafe extern "C" {
            fn notify_check(token: i32, changed: *mut i32) -> u32;
        }
        let mut changed = 0;
        // SAFETY: self owns this registration and changed is writable.
        unsafe { notify_check(self.0, &mut changed) == 0 && changed != 0 }
    }

    async fn wait(network: Option<&Self>) {
        let Some(network) = network else {
            return std::future::pending().await;
        };
        loop {
            tokio::time::sleep(Duration::from_secs(5)).await;
            if network.changed() {
                return;
            }
        }
    }
}

#[cfg(target_os = "macos")]
impl Drop for NetworkChange {
    fn drop(&mut self) {
        unsafe extern "C" {
            fn notify_cancel(token: i32) -> u32;
        }
        // SAFETY: this is the sole owner of a successfully registered token.
        unsafe {
            notify_cancel(self.0);
        }
    }
}

async fn poll_status(app: &tauri::AppHandle, runner: &crate::cli::Runner) -> Option<Value> {
    poll_document(app, runner, vec!["status".into(), "--summary".into()]).await
}

/// The first page of `attention`: its `total_items` is the number of
/// decisions waiting, the same count the window's Decisions badge shows.
async fn poll_attention_summary(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
) -> Option<Value> {
    poll_document(app, runner, vec!["attention".into()]).await
}

/// The decisions waiting in an `attention` document, when it says.
fn decisions_waiting(attention: &Value) -> Option<u64> {
    attention.get("total_items").and_then(Value::as_u64)
}

/// The decisions waiting after one `attention` poll: its count when it read
/// one, otherwise the last known count, until a poll succeeds.
fn waiting_after_poll(known: Option<u64>, polled: Option<&Value>) -> Option<u64> {
    polled.and_then(decisions_waiting).or(known)
}

async fn poll_attention(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    cursor: &str,
) -> Option<Value> {
    let mut args = vec!["attention".to_string(), "notifications".to_string()];
    if !cursor.is_empty() {
        args.push("--after".to_string());
        args.push(cursor.to_string());
    }
    poll_document(app, runner, args).await
}

async fn poll_document(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    args: Vec<String>,
) -> Option<Value> {
    let cmd = crate::argv::validate(&args).ok()?;
    let program = if crate::install::requires_bundled_cli(&cmd.argv) {
        crate::install::app_paths(app).ok()?.bundled_cli
    } else {
        crate::install::cli_path().ok()?
    };
    let mut first = None;
    match runner
        .run(&program, &cmd, None, |l| first = first.take().or(Some(l)))
        .await
    {
        Ok(exit) if exit.code == Some(0) => {}
        _ => return None,
    }
    serde_json::from_str(&first?)
        .ok()
        .filter(|v: &Value| v.get("schema_version") == Some(&Value::from(1)))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn notifications_say_catalyst_and_name_what_still_works() {
        let lane = Notice::LaneDown {
            lane: "judge".into(),
        }
        .title_body();
        assert_eq!(
            lane,
            (
                "Goal checks are paused".to_string(),
                "Catalyst can’t work out your goal right now. Clear rules still work.".to_string()
            )
        );
        let question = Notice::Question {
            id: "Q-1".into(),
            tool: "claude-code".into(),
            reason: "It wants to change config.json.".into(),
        }
        .title_body();
        assert_eq!(question.0, "Claude Code needs your answer");
        assert_eq!(question.1, "It wants to change config.json.");
        for notice in [
            Notice::Blocked {
                id: "b".into(),
                verdict: "BLOCK".into(),
                summary: String::new(),
            },
            Notice::ManyBlocked { count: 4 },
            Notice::RelayInterrupted,
        ] {
            let (title, body) = notice.title_body();
            assert!(
                !title.contains("OpenBox") && !body.contains("OpenBox"),
                "{title}: {body}"
            );
            assert!(!body.contains("Health") && !body.contains("lane"), "{body}");
        }
    }
    use serde_json::json;

    fn status(findings: Value, lanes: Value, questions: Value) -> Value {
        json!({"schema_version": 1, "health": "ok", "recent_findings": findings, "lanes": lanes, "questions": questions})
    }

    fn block(id: &str) -> Value {
        json!({"id": id, "verdict": "BLOCK", "source": "safety", "at": "2026-11-10T09:00:00Z", "summary": format!("blocked {id}")})
    }

    fn warn(id: &str, source: &str) -> Value {
        json!({"id": id, "verdict": "WARN", "source": source, "at": "2026-12-02T09:00:00Z", "summary": format!("warned {id}")})
    }

    #[test]
    fn personal_findings_are_silent_in_a_mixed_status() {
        let mut state = NotifyState::default();
        let mut personal = warn("personal", "rule");
        personal["model_only"] = json!(true);
        let mut old = block("old-personal");
        old["model_only"] = json!(true);
        let current = status(
            json!([personal, old, warn("org", "goal")]),
            json!([]),
            json!([]),
        );
        let notices = diff(&mut state, &current);
        assert!(matches!(notices.as_slice(), [Notice::Warned { id, .. }] if id == "org"));
        assert!(diff(&mut state, &current).is_empty());
    }

    #[test]
    fn a_warning_notifies_once_with_a_title_per_source() {
        let mut s = NotifyState::default();
        let st = status(
            json!([warn("w1", "rule"), warn("w2", "goal")]),
            json!([]),
            json!([]),
        );
        let notices = diff(&mut s, &st);
        assert_eq!(
            notices,
            vec![
                Notice::Warned {
                    id: "w1".into(),
                    source: "rule".into(),
                    summary: "warned w1".into()
                },
                Notice::Warned {
                    id: "w2".into(),
                    source: "goal".into(),
                    summary: "warned w2".into()
                },
            ]
        );
        assert_eq!(
            notices[0].title_body(),
            ("Catalyst warned an agent".into(), "warned w1".into())
        );
        assert_eq!(
            notices[1].title_body(),
            (
                "An agent may be going off its goal".into(),
                "warned w2".into()
            )
        );
        assert!(
            diff(&mut s, &st).is_empty(),
            "a seen warning is not repeated"
        );
    }

    #[test]
    fn a_warning_without_a_summary_points_at_the_app() {
        let mut s = NotifyState::default();
        let st = status(
            json!([{"id": "w1", "verdict": "WARN", "source": "rule"}]),
            json!([]),
            json!([]),
        );
        let notices = diff(&mut s, &st);
        assert_eq!(
            notices[0].title_body().1,
            "Open Catalyst to see what happened."
        );
    }

    #[test]
    fn many_warnings_become_one_summary_apart_from_blocks() {
        let mut s = NotifyState::default();
        let st = status(
            json!([
                warn("a", "rule"),
                warn("b", "rule"),
                warn("c", "goal"),
                warn("d", "rule"),
                block("x")
            ]),
            json!([]),
            json!([]),
        );
        let notices = diff(&mut s, &st);
        assert_eq!(notices.len(), 2);
        assert!(matches!(notices[0], Notice::Blocked { .. }));
        assert_eq!(notices[1], Notice::ManyWarned { count: 4 });
        assert_eq!(
            notices[1].title_body(),
            (
                "Catalyst warned about 4 actions".into(),
                "Nothing was stopped. Open Catalyst to see them.".into()
            )
        );
        assert!(diff(&mut s, &st).is_empty());
    }

    #[test]
    fn unknown_verdicts_are_ignored() {
        let mut s = NotifyState::default();
        let st = status(
            json!([
                {"id": "u1", "verdict": "NOTE", "source": "rule", "summary": "x"},
                {"id": "u2", "verdict": "warn", "source": "rule", "summary": "x"}
            ]),
            json!([]),
            json!([]),
        );
        assert!(diff(&mut s, &st).is_empty());
        assert!(s.findings.is_empty(), "ignored findings are not remembered");
    }

    #[tokio::test]
    async fn warnings_are_not_posted_while_notifications_are_off() {
        let dir = tempfile::tempdir().unwrap();
        let store = NotificationStore::new(dir.path().to_path_buf());
        store.set_enabled(false).await.unwrap();
        let st = status(json!([warn("w1", "rule")]), json!([]), json!([]));
        assert!(pass(&store, &st, &json!({})).await.is_empty());
        assert_eq!(
            load(dir.path()).findings,
            VecDeque::from(["w1".to_string()])
        );

        store.set_enabled(true).await.unwrap();
        assert!(
            pass(&store, &st, &json!({})).await.is_empty(),
            "a warning that arrived while off is not replayed"
        );
    }

    #[test]
    fn decisions_waiting_reads_the_attention_total() {
        assert_eq!(
            decisions_waiting(&json!({"total_items": 3, "groups": []})),
            Some(3)
        );
        assert_eq!(decisions_waiting(&json!({"total_items": 0})), Some(0));
        assert_eq!(decisions_waiting(&json!({"groups": []})), None);
        assert_eq!(decisions_waiting(&json!({"total_items": "3"})), None);
    }

    #[test]
    fn a_failed_attention_poll_keeps_the_last_known_count() {
        let mut known = None;
        known = waiting_after_poll(known, Some(json!({"total_items": 4})).as_ref());
        assert_eq!(known, Some(4));
        // The CLI failed, or answered without a count: the menu bar extra keeps "4 Decisions Waiting".
        known = waiting_after_poll(known, None);
        assert_eq!(known, Some(4));
        known = waiting_after_poll(known, Some(json!({"groups": []})).as_ref());
        assert_eq!(known, Some(4));
        // A poll that succeeds replaces it, down to none waiting.
        known = waiting_after_poll(known, Some(json!({"total_items": 0})).as_ref());
        assert_eq!(known, Some(0));
        assert_eq!(waiting_after_poll(None, None), None);
    }

    #[test]
    fn relay_warns_once_per_vpn_connection_even_across_restarts() {
        let dir = tempfile::tempdir().unwrap();
        let mut state = NotifyState::default();
        let status = |consent: &str, active: bool| json!({"relay":{"consent":consent,"vpn_active":active,"active":false}});
        let interrupted = status("granted", true);
        assert!(diff(&mut state, &status("not_asked", true)).is_empty());
        assert_eq!(
            diff(&mut state, &interrupted),
            vec![Notice::RelayInterrupted]
        );
        save(dir.path(), &state).unwrap();
        let mut state = load(dir.path());
        assert!(diff(&mut state, &json!({})).is_empty());
        assert!(diff(&mut state, &interrupted).is_empty());
        assert!(diff(&mut state, &status("granted", false)).is_empty());
        assert_eq!(
            diff(&mut state, &interrupted),
            vec![Notice::RelayInterrupted]
        );
    }

    #[test]
    fn new_block_notifies_once() {
        let mut s = NotifyState::default();
        let st = status(
            json!([block("f1"), {"id": "f2", "verdict": "ALLOW"}]),
            json!([]),
            json!([]),
        );
        assert_eq!(
            diff(&mut s, &st),
            vec![Notice::Blocked {
                id: "f1".into(),
                verdict: "BLOCK".into(),
                summary: "blocked f1".into()
            }]
        );
        assert!(diff(&mut s, &st).is_empty(), "same id twice notifies once");
    }

    #[test]
    fn restart_with_persisted_state_does_not_repeat() {
        let dir = tempfile::tempdir().unwrap();
        let st = status(
            json!([block("f1")]),
            json!([{"lane": "codex", "up": true}]),
            json!([]),
        );
        let mut s = load(dir.path());
        assert_eq!(diff(&mut s, &st).len(), 1);
        save(dir.path(), &s).unwrap();

        let mut restarted = load(dir.path());
        assert_eq!(restarted, s);
        assert!(diff(&mut restarted, &st).is_empty());
        let next = status(
            json!([block("f1"), block("f9")]),
            json!([{"lane": "codex", "up": true}]),
            json!([]),
        );
        assert_eq!(
            diff(&mut restarted, &next).len(),
            1,
            "a finding that arrived while the app was closed is not skipped"
        );
    }

    #[test]
    fn lane_up_to_down_notifies() {
        let mut s = NotifyState::default();
        assert!(diff(
            &mut s,
            &status(json!([]), json!([{"lane": "codex", "up": true}]), json!([]))
        )
        .is_empty());
        assert_eq!(
            diff(
                &mut s,
                &status(
                    json!([]),
                    json!([{"lane": "codex", "up": false}]),
                    json!([])
                )
            ),
            vec![Notice::LaneDown {
                lane: "codex".into()
            }]
        );
        assert!(diff(
            &mut s,
            &status(
                json!([]),
                json!([{"lane": "codex", "up": false}]),
                json!([])
            )
        )
        .is_empty());
        // A lane first seen down was never up: nothing went down.
        assert!(diff(
            &mut s,
            &status(
                json!([]),
                json!([{"lane": "claude-code", "up": false}]),
                json!([])
            )
        )
        .is_empty());
    }

    #[test]
    fn many_blocks_become_one_summary() {
        let mut s = NotifyState::default();
        let st = status(
            json!([block("a"), block("b"), block("c"), block("d")]),
            json!([]),
            json!([]),
        );
        assert_eq!(diff(&mut s, &st), vec![Notice::ManyBlocked { count: 4 }]);
        assert!(diff(&mut s, &st).is_empty());
    }

    #[test]
    fn successful_status_notices_stay_suppressed_when_a_later_delivery_fails() {
        let mut state = NotifyState::default();
        let current = status(
            json!([block("first"), block("second")]),
            json!([]),
            json!([]),
        );
        let mut calls = 0;
        let failed = deliver_status(&mut state, &current, |_| {
            calls += 1;
            if calls == 2 {
                Err("notification failed")
            } else {
                Ok(())
            }
        });
        assert_eq!(failed, Err("notification failed"));

        let mut retried = Vec::new();
        assert_eq!(
            deliver_status(&mut state, &current, |notice| {
                retried.push(notice);
                Ok::<_, &str>(())
            }),
            Ok(())
        );
        assert_eq!(
            retried,
            vec![Notice::Blocked {
                id: "second".into(),
                verdict: "BLOCK".into(),
                summary: "blocked second".into(),
            }]
        );
    }

    #[test]
    fn failed_block_burst_retries_the_whole_summary() {
        let mut state = NotifyState::default();
        let current = status(
            json!([block("a"), block("b"), block("c"), block("d")]),
            json!([]),
            json!([]),
        );
        assert_eq!(
            deliver_status(&mut state, &current, |_| Err("notification failed")),
            Err("notification failed")
        );

        let mut retried = Vec::new();
        assert_eq!(
            deliver_status(&mut state, &current, |notice| {
                retried.push(notice);
                Ok::<_, &str>(())
            }),
            Ok(())
        );
        assert_eq!(retried, vec![Notice::ManyBlocked { count: 4 }]);
    }

    #[test]
    fn failed_lane_down_delivery_retries_until_it_succeeds() {
        let mut state = NotifyState::default();
        let up = status(json!([]), json!([{"lane": "codex", "up": true}]), json!([]));
        let down = status(
            json!([]),
            json!([{"lane": "codex", "up": false}]),
            json!([]),
        );
        deliver_status(&mut state, &up, |_| Ok::<_, &str>(())).unwrap();
        assert_eq!(
            deliver_status(&mut state, &down, |_| Err("notification failed")),
            Err("notification failed")
        );

        let mut retried = Vec::new();
        deliver_status(&mut state, &down, |notice| {
            retried.push(notice);
            Ok::<_, &str>(())
        })
        .unwrap();
        assert_eq!(
            retried,
            vec![Notice::LaneDown {
                lane: "codex".into()
            }]
        );
    }

    #[test]
    fn bounded_attention_questions_notify_once() {
        let mut s = NotifyState::default();
        let batch = json!({
            "items": [{"id": "sref1_x:Q-1", "question_id": "Q-1", "provider": "codex", "reason": "adds an endpoint without validation"}],
            "has_more": false,
            "next_after": "cursor-1"
        });
        let mut delivered = Vec::new();
        assert_eq!(
            deliver_attention_batch(&mut s, &batch, |notice| {
                delivered.push(notice);
                Ok::<_, ()>(())
            }),
            Ok(false)
        );
        assert_eq!(delivered.len(), 1);
        assert_eq!(s.attention_cursor, "cursor-1");

        let mut repeated = Vec::new();
        assert_eq!(
            deliver_attention_batch(&mut s, &batch, |notice| {
                repeated.push(notice);
                Ok::<_, ()>(())
            }),
            Ok(false)
        );
        assert!(
            repeated.is_empty(),
            "delivered item should be intentionally suppressed"
        );
    }

    #[test]
    fn attention_cursor_advances_only_after_successful_delivery() {
        let mut s = NotifyState::default();
        let batch = json!({
            "items": [
                {"id": "r:Q-1", "question_id": "Q-1", "provider": "codex", "reason": "one"},
                {"id": "r:Q-2", "question_id": "Q-2", "provider": "codex", "reason": "two"}
            ],
            "has_more": true,
            "next_after": "cursor-2"
        });
        let mut calls = 0;
        let failed = deliver_attention_batch(&mut s, &batch, |_| {
            calls += 1;
            if calls == 2 {
                Err("notification failed")
            } else {
                Ok(())
            }
        });
        assert_eq!(failed, Err("notification failed"));
        assert_eq!(s.attention_cursor, "");

        let mut retried = 0;
        assert_eq!(
            deliver_attention_batch(&mut s, &batch, |_| {
                retried += 1;
                Ok::<_, &str>(())
            }),
            Ok(true)
        );
        assert_eq!(
            retried, 1,
            "the successfully delivered first item should be suppressed on retry"
        );
        assert_eq!(s.attention_cursor, "cursor-2");
    }

    #[test]
    fn old_notification_state_defaults_the_attention_cursor() {
        let dir = tempfile::tempdir().unwrap();
        std::fs::write(
            dir.path().join(STATE_FILE),
            br#"{"findings":["f1"],"questions":["old/Q-1"],"lanes":{"codex":true}}"#,
        )
        .unwrap();
        let state = load(dir.path());
        assert_eq!(state.attention_cursor, "");
        assert_eq!(state.findings.front().map(String::as_str), Some("f1"));
    }

    #[test]
    fn status_without_questions_is_fine() {
        let mut s = NotifyState::default();
        assert!(diff(
            &mut s,
            &json!({"schema_version": 1, "recent_findings": [], "lanes": []})
        )
        .is_empty());
    }

    #[tokio::test]
    async fn reset_invalidates_an_in_flight_poll_before_it_can_deliver_or_persist() {
        let dir = tempfile::tempdir().unwrap();
        let store = NotificationStore::new(dir.path().to_path_buf());
        let (old_generation, _) = store.snapshot().await;

        store.reset().await.unwrap();
        let mut delivered = false;
        let applied = store
            .update_if_current(old_generation, |state| {
                delivered = true;
                remember(&mut state.questions, "stale-question");
            })
            .await;

        assert!(applied.is_none());
        assert!(!delivered);
        assert_eq!(load(dir.path()), NotifyState::default());
    }

    #[tokio::test]
    async fn failed_reset_keeps_memory_and_can_be_retried() {
        let base = tempfile::tempdir().unwrap();
        let data_dir = base.path().join("data");
        std::fs::write(&data_dir, b"not a directory").unwrap();
        let existing = NotifyState {
            attention_cursor: "cursor-before-reset".into(),
            ..Default::default()
        };
        let store = NotificationStore {
            inner: Arc::new(Mutex::new(NotificationState {
                value: existing,
                generation: 7,
            })),
            enabled: Arc::new(AtomicBool::new(false)),
            data_dir: data_dir.clone(),
        };

        assert!(store.reset().await.is_err());
        assert_eq!(store.snapshot().await, (7, "cursor-before-reset".into()));
        assert!(!store.enabled(), "a failed reset keeps the choice too");

        std::fs::remove_file(&data_dir).unwrap();
        store.reset().await.unwrap();
        assert_eq!(store.snapshot().await, (8, String::new()));
        assert_eq!(load(&data_dir), NotifyState::default());
        assert!(store.enabled());
    }

    /// One poller pass over `status` and an Attention `batch`, as `start` runs
    /// it, collecting what would have been posted.
    async fn pass(store: &NotificationStore, status: &Value, batch: &Value) -> Vec<Notice> {
        let mut posted = Vec::new();
        let (generation, _) = store.snapshot().await;
        let (delivered, persisted) = store
            .update_if_current(generation, |state| {
                let post = |notice| {
                    posted.push(notice);
                    Ok::<_, ()>(())
                };
                let mut gated = post_if_enabled(store.enabled(), post);
                deliver_status(state, status, &mut gated)?;
                deliver_attention_batch(state, batch, &mut gated)
            })
            .await
            .expect("no reset in between");
        delivered.unwrap();
        persisted.unwrap();
        posted
    }

    fn question_batch(id: &str, cursor: &str) -> Value {
        json!({
            "items": [{"id": id, "question_id": id, "provider": "codex", "reason": "outside the goal"}],
            "has_more": false,
            "next_after": cursor
        })
    }

    #[tokio::test]
    async fn notifications_turned_off_post_nothing_but_still_advance_the_state() {
        let dir = tempfile::tempdir().unwrap();
        let store = NotificationStore::new(dir.path().to_path_buf());
        store.set_enabled(false).await.unwrap();

        let up = status(json!([]), json!([{"lane": "codex", "up": true}]), json!([]));
        assert!(pass(&store, &up, &json!({})).await.is_empty());
        let current = status(
            json!([block("f1")]),
            json!([{"lane": "codex", "up": false}]),
            json!([]),
        );
        let posted = pass(&store, &current, &question_batch("r:Q-1", "cursor-1")).await;

        assert!(posted.is_empty(), "nothing is posted while off: {posted:?}");
        let saved = load(dir.path());
        assert_eq!(saved.findings, VecDeque::from(["f1".to_string()]));
        assert_eq!(saved.questions, VecDeque::from(["r:Q-1".to_string()]));
        assert_eq!(saved.lanes.get("codex"), Some(&false));
        assert_eq!(saved.attention_cursor, "cursor-1");
    }

    #[tokio::test]
    async fn turning_notifications_back_on_does_not_replay_what_arrived_while_off() {
        let dir = tempfile::tempdir().unwrap();
        let store = NotificationStore::new(dir.path().to_path_buf());
        store.set_enabled(false).await.unwrap();
        let while_off = status(json!([block("f1")]), json!([]), json!([]));
        assert!(
            pass(&store, &while_off, &question_batch("r:Q-1", "cursor-1"))
                .await
                .is_empty()
        );

        store.set_enabled(true).await.unwrap();
        assert!(
            pass(&store, &while_off, &question_batch("r:Q-1", "cursor-1"))
                .await
                .is_empty(),
            "what arrived while off is not replayed"
        );
        let next = status(json!([block("f1"), block("f2")]), json!([]), json!([]));
        assert_eq!(
            pass(&store, &next, &question_batch("r:Q-2", "cursor-2")).await,
            vec![
                Notice::Blocked {
                    id: "f2".into(),
                    verdict: "BLOCK".into(),
                    summary: "blocked f2".into()
                },
                Notice::Question {
                    id: "r:Q-2".into(),
                    tool: "codex".into(),
                    reason: "outside the goal".into()
                },
            ],
            "what arrives after turning on is posted"
        );
    }

    #[tokio::test]
    async fn the_choice_defaults_on_and_survives_a_restart() {
        let dir = tempfile::tempdir().unwrap();
        let store = NotificationStore::new(dir.path().to_path_buf());
        assert!(store.enabled(), "the app has always notified");

        store.set_enabled(false).await.unwrap();
        assert!(!store.enabled());
        assert!(!NotificationStore::new(dir.path().to_path_buf()).enabled());

        store.set_enabled(true).await.unwrap();
        assert!(NotificationStore::new(dir.path().to_path_buf()).enabled());

        std::fs::write(dir.path().join(SETTINGS_FILE), b"{not json").unwrap();
        assert!(
            NotificationStore::new(dir.path().to_path_buf()).enabled(),
            "an unreadable choice reads as on"
        );
    }

    #[tokio::test]
    async fn a_failed_save_keeps_the_previous_choice() {
        let base = tempfile::tempdir().unwrap();
        let data_dir = base.path().join("data");
        std::fs::write(&data_dir, b"not a directory").unwrap();
        let store = NotificationStore::new(data_dir);
        assert!(store.set_enabled(false).await.is_err());
        assert!(store.enabled());
    }

    #[tokio::test]
    async fn uninstall_clears_the_choice() {
        let dir = tempfile::tempdir().unwrap();
        let store = NotificationStore::new(dir.path().to_path_buf());
        store.set_enabled(false).await.unwrap();

        store.reset().await.unwrap();

        assert!(store.enabled());
        assert!(!dir.path().join(SETTINGS_FILE).exists());
        assert!(NotificationStore::new(dir.path().to_path_buf()).enabled());
    }

    #[tokio::test]
    async fn uninstall_can_retry_a_failed_notification_file_removal() {
        let dir = tempfile::tempdir().unwrap();
        let store = NotificationStore::new(dir.path().to_path_buf());
        store.set_enabled(false).await.unwrap();
        let state_file = dir.path().join(STATE_FILE);
        std::fs::create_dir(&state_file).unwrap();

        assert!(store.reset().await.is_err());
        assert!(store.settings_path().is_file());
        assert!(!store.enabled());

        std::fs::remove_dir(state_file).unwrap();
        store.reset().await.unwrap();
        assert!(!store.settings_path().exists());
        assert!(store.enabled());
    }

    #[test]
    fn notification_settings_open_at_this_app_on_macos() {
        let url = notification_settings_url("ai.openbox.desktop");
        if cfg!(target_os = "macos") {
            assert_eq!(
                url.as_deref(),
                Some("x-apple.systempreferences:com.apple.Notifications-Settings.extension?id=ai.openbox.desktop")
            );
        } else {
            assert_eq!(url, None);
        }
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn uninstall_only_clears_the_packaged_apps_own_center() {
        let dir = tempfile::tempdir().unwrap();
        let app_id = "test.openbox.notifications";
        for (name, kind, id, dev, owned) in [
            ("Packaged", "APPL", app_id, false, true),
            ("Development", "APPL", app_id, true, false),
            ("Other", "APPL", "test.other.notifications", false, false),
            ("Resources", "BNDL", app_id, false, false),
        ] {
            let path = dir.path().join(format!("{name}.app"));
            std::fs::create_dir_all(path.join("Contents")).unwrap();
            std::fs::write(
                path.join("Contents/Info.plist"),
                format!(
                "<plist version=\"1.0\"><dict><key>CFBundlePackageType</key><string>{kind}</string>\
                <key>CFBundleIdentifier</key><string>{id}</string></dict></plist>"
            ),
            )
            .unwrap();
            let bundle =
                NSBundle::bundleWithPath(&NSString::from_str(path.to_str().unwrap())).unwrap();
            for available in [false, true] {
                let mut called = false;
                let cleared = clear_owned_notifications(&bundle, app_id, dev, || {
                    called = true;
                    available
                });
                assert_eq!(called, owned, "{name} bundle");
                assert_eq!(cleared, owned && available, "{name} center");
            }
        }
    }
}
