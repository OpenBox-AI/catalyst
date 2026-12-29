//! Usage analytics. Setup turns them on and says so; Settings turns them off
//! at any time, and setup never turns them back on. The answer is the CLI's (`openbox analytics enable|disable`, kept in
//! `analytics-consent.json` in the OpenBox home); this module reads that file
//! itself each time it takes or sends an event, so a "no" given anywhere,
//! the terminal included, stops the next send and drops what was waiting.
//!
//! Events go to `plugins.analytics.endpoint` in `tauri.conf.json`
//! (`OPENBOX_ANALYTICS_URL` overrides it in a debug build). With no endpoint the
//! desktop sender keeps no UI events and makes no requests.
//!
//! The CLI can leave three content-free counters for the next desktop flush.
//! Both sources pass through the same event and property allowlist.

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use serde::{Deserialize, Serialize};
use tauri::{AppHandle, Manager};
use time::{format_description::well_known::Rfc3339, OffsetDateTime};

const SCREENS: &[&str] = &[
    "overview",
    "attention",
    "sessions",
    "session",
    "activity",
    "finops",
    "rules",
    "protection",
    "resources",
    "storage",
    "vault",
    "settings",
];
/// Events kept while the endpoint cannot be reached; the oldest go first.
const MAX_QUEUE: usize = 500;
const BATCH_SIZE: usize = 25;
const SESSION_IDLE_MS: u64 = 30 * 60 * 1000;
const FLUSH_EVERY: Duration = Duration::from_secs(60);
const STATE_FILE: &str = "analytics.json";
const DISCLOSURE_VERSION: u32 = 2;
const PROVIDERS: &[&str] = &["claude-code", "codex", "muse"];
const ENTRY_POINTS: &[&str] = &["offer", "getting_started", "help"];

#[derive(Debug, Clone, PartialEq, Serialize)]
pub struct Event {
    name: String,
    props: BTreeMap<String, String>,
    /// Unix time in milliseconds.
    at: u64,
    #[serde(skip_serializing_if = "is_zero")]
    session_id: u64,
    #[serde(skip_serializing_if = "Option::is_none")]
    engagement_time_msec: Option<u64>,
}

fn is_zero(value: &u64) -> bool {
    *value == 0
}

/// The random id that ties one Mac's events together. Made when the first
/// batch is sent and deleted once consent is withdrawn.
#[derive(Default, Serialize, Deserialize)]
struct State {
    install_id: Option<String>,
    granted_at: Option<String>,
}

/// `analytics-consent.json` in the OpenBox home.
pub fn consent_path(openbox_home: Option<String>, home: Option<PathBuf>) -> Option<PathBuf> {
    Some(crate::install::openbox_home(openbox_home, home)?.join("analytics-consent.json"))
}

/// What setup records for sharing. It asks for sharing by default, but someone
/// who turned it off keeps that answer when they set Catalyst up again. A record
/// that exists but cannot be read counts as off.
pub fn setup_share(requested: bool, consent: Option<PathBuf>) -> bool {
    #[derive(Deserialize)]
    struct Record {
        consent: String,
    }
    let Some(path) = consent.filter(|_| requested) else {
        return false;
    };
    match std::fs::read(path) {
        Ok(raw) => serde_json::from_slice::<Record>(&raw).is_ok_and(|r| r.consent == "granted"),
        Err(e) => e.kind() == std::io::ErrorKind::NotFound,
    }
}

fn grant_time(path: &Path) -> Option<String> {
    #[derive(Deserialize)]
    struct Record {
        consent: String,
        #[serde(default)]
        decided_at: String,
        #[serde(default)]
        disclosure_version: u32,
    }
    std::fs::read(path)
        .ok()
        .and_then(|b| serde_json::from_slice::<Record>(&b).ok())
        .filter(|r| {
            r.consent == "granted"
                && r.disclosure_version == DISCLOSURE_VERSION
                && OffsetDateTime::parse(&r.decided_at, &Rfc3339).is_ok()
        })
        .map(|r| r.decided_at)
}

/// An event the app may send, or why not.
pub fn accept(name: &str, props: BTreeMap<String, String>, at: u64) -> Result<Event, String> {
    let has =
        |key: &str, values: &[&str]| props.get(key).is_some_and(|v| values.contains(&v.as_str()));
    let allowed = match name {
        "app_opened"
        | "tutorial_offered"
        | "feedback_sent"
        | "protection_scan_completed"
        | "decision_resolved"
        | "finops_receipt_opened" => props.is_empty(),
        "screen_viewed" => props.len() == 1 && has("screen", SCREENS),
        "governed_session_started" | "agent_protected" => {
            props.len() == 1 && has("provider", PROVIDERS)
        }
        "tutorial_begin" => props.len() == 1 && has("entry_point", ENTRY_POINTS),
        "tutorial_complete" => {
            props.len() == 2 && has("entry_point", ENTRY_POINTS) && has("run", &["first", "replay"])
        }
        "rule_changed" => {
            props.len() == 1 && has("action", &["created", "edited", "enabled", "disabled"])
        }
        "onboarding_step" => {
            (props.len() == 1 && has("step", &["consent_saved", "verification_started", "done"]))
                || (props.len() == 2
                    && has("step", &["failed"])
                    && has(
                        "reason",
                        &["permission_denied", "verification_failed", "other"],
                    ))
        }
        _ => false,
    };
    if !allowed {
        return Err("Unknown analytics event or property".into());
    }
    Ok(Event {
        name: name.to_owned(),
        props,
        at,
        session_id: 0,
        engagement_time_msec: None,
    })
}

fn grant_directory(consent: &Path, grant: &str) -> Option<(PathBuf, i64)> {
    let stamp = OffsetDateTime::parse(grant, &Rfc3339).ok()?;
    let nanos = i64::try_from(stamp.unix_timestamp_nanos()).ok()?;
    let dir = consent
        .parent()?
        .join("analytics-usage")
        .join(nanos.to_string());
    Some((dir, nanos.div_euclid(1_000_000)))
}

// Only the hook/CLI process writes these three counters. Their timestamps
// describe the actual action, which may precede this desktop session.
fn cli_events(consent: &Path, grant: &str, now: u64) -> Vec<(Event, Option<PathBuf>)> {
    #[derive(Deserialize)]
    #[serde(deny_unknown_fields)]
    struct Counter {
        name: String,
        props: BTreeMap<String, String>,
        at: u64,
    }
    let Some((dir, grant_ms)) = grant_directory(consent, grant) else {
        return vec![];
    };
    let Ok(files) = std::fs::read_dir(dir) else {
        return vec![];
    };
    let mut result = Vec::new();
    for entry in files.flatten() {
        let filename = entry.file_name();
        let filename = filename.to_string_lossy();
        if !filename.starts_with("event-")
            || !filename.ends_with(".json")
            || !entry.file_type().is_ok_and(|t| t.is_file())
        {
            continue;
        }
        let path = entry.path();
        let event = entry
            .metadata()
            .ok()
            .filter(|m| m.len() <= 512)
            .and_then(|_| std::fs::read(&path).ok())
            .and_then(|bytes| serde_json::from_slice::<Counter>(&bytes).ok())
            .filter(|c| {
                matches!(
                    c.name.as_str(),
                    "governed_session_started" | "decision_resolved" | "rule_changed"
                ) && c.at >= grant_ms.max(0) as u64
                    && c.at <= now.saturating_add(300_000)
                    && now.saturating_sub(c.at) < 72 * 60 * 60 * 1000
            })
            .and_then(|c| accept(&c.name, c.props, c.at).ok());
        if let Some(event) = event {
            result.push((event, Some(path)));
            if result.len() == MAX_QUEUE {
                break;
            }
        } else {
            let _ = std::fs::remove_file(path);
        }
    }
    result.sort_by_key(|(event, _)| event.at);
    result
}

#[derive(Default)]
struct Pending {
    events: Vec<Event>,
    tour_offered: bool,
    granted_at: Option<String>,
    session_id: u64,
    last_event: u64,
    last_tick: u64,
    focused: bool,
    engaged_ms: u64,
}

impl Pending {
    fn clear(&mut self) {
        *self = Self {
            focused: self.focused,
            ..Self::default()
        };
    }

    fn tick(&mut self, at: u64) {
        if self.focused && self.session_id != 0 {
            self.engaged_ms = self
                .engaged_ms
                .saturating_add(at.saturating_sub(self.last_tick))
                .min(SESSION_IDLE_MS);
        }
        self.last_tick = at;
    }

    fn focus(&mut self, active: bool, at: u64) {
        if self.session_id != 0 {
            self.tick(at);
        }
        self.focused = active;
    }

    fn push(&mut self, mut event: Event) {
        if self.session_id == 0
            || event.at < self.last_event
            || event.at - self.last_event >= SESSION_IDLE_MS
        {
            self.session_id = (event.at / 1000).max(1);
            self.engaged_ms = 0;
        } else {
            self.tick(event.at);
        }
        self.last_event = event.at;
        self.last_tick = event.at;
        event.session_id = self.session_id;
        let elapsed = std::mem::take(&mut self.engaged_ms);
        event.engagement_time_msec = (elapsed > 0).then_some(elapsed);
        self.events.push(event);
        trim(&mut self.events);
    }

    /// Put the unacknowledged events back ahead of newer events.
    fn put_back(&mut self, mut batch: Vec<Event>) {
        batch.append(&mut self.events);
        trim(&mut batch);
        self.events = batch;
    }
}

fn now_ms() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_millis() as u64)
}

/// Drops the oldest events beyond [`MAX_QUEUE`].
fn trim(queue: &mut Vec<Event>) {
    let over = queue.len().saturating_sub(MAX_QUEUE);
    queue.drain(..over);
}

fn lock<T>(m: &Mutex<T>) -> std::sync::MutexGuard<'_, T> {
    m.lock().unwrap_or_else(|e| e.into_inner())
}

struct Analytics {
    endpoint: tauri::Url,
    consent: PathBuf,
    data_dir: PathBuf,
    pending: Mutex<Pending>,
    delivery: tokio::sync::Mutex<()>,
}

impl Analytics {
    fn queue(&self, event: Event) {
        self.with_consent(|pending, grant| {
            if event.name == "tutorial_offered" {
                let Some((dir, _)) = grant_directory(&self.consent, grant) else {
                    return;
                };
                if pending.tour_offered || dir.join("tutorial-offered").is_file() {
                    return;
                }
                pending.tour_offered = true;
            }
            pending.push(event);
        });
    }

    #[cfg(any(target_os = "macos", test))]
    async fn reset(&self) -> std::io::Result<()> {
        let _delivery = self.delivery.lock().await;
        crate::notify::remove_state_file(&self.data_dir, STATE_FILE)?;
        lock(&self.pending).clear();
        Ok(())
    }

    /// A new grant starts a new queue even when opt-out and opt-in both happened between flushes.
    fn with_consent<T>(&self, action: impl FnOnce(&mut Pending, &str) -> T) -> Option<T> {
        let mut pending = lock(&self.pending);
        let grant = grant_time(&self.consent);
        if grant.is_none() || grant != pending.granted_at {
            pending.clear();
            pending.granted_at.clone_from(&grant);
        }
        if let Some(stamp) = grant {
            return Some(action(&mut pending, &stamp));
        }
        let _ = std::fs::remove_file(self.data_dir.join(STATE_FILE));
        None
    }

    fn install_id(&self, grant: &str) -> String {
        let mut state: State = crate::notify::read_state(&self.data_dir, STATE_FILE);
        if let Some(id) = state.install_id.filter(|id| {
            state.granted_at.as_deref() == Some(grant)
                && uuid::Uuid::parse_str(id).is_ok_and(|u| u.get_version_num() == 4)
        }) {
            return id;
        }
        let id = uuid::Uuid::new_v4().to_string();
        state.install_id = Some(id.clone());
        state.granted_at = Some(grant.to_owned());
        if let Err(e) = crate::notify::write_state(&self.data_dir, STATE_FILE, &state) {
            eprintln!("openbox-desktop: could not save the analytics id: {e}");
        }
        id
    }

    async fn flush(&self, client: &reqwest::Client, version: &str) {
        let _delivery = self.delivery.lock().await;
        let Some((events, grant)) =
            self.with_consent(|p, stamp| (std::mem::take(&mut p.events), stamp.to_owned()))
        else {
            return;
        };
        let mut waiting: Vec<_> = events.into_iter().map(|event| (event, None)).collect();
        waiting.extend(cli_events(&self.consent, &grant, now_ms()));
        if waiting.is_empty() {
            return;
        }
        let mut waiting = std::collections::VecDeque::from(waiting);
        let id = self.install_id(&grant);
        let mut size = BATCH_SIZE;
        while !waiting.is_empty() {
            if self.with_consent(|_, stamp| stamp == grant) != Some(true) {
                return;
            }
            let mut chunk: Vec<_> = waiting.drain(..size.min(waiting.len())).collect();
            let events: Vec<_> = chunk.iter().map(|(event, _)| event).collect();
            let body = serde_json::json!({
                "schema_version": 1, "install_id": id, "app_version": version, "events": events,
            });
            let sent = client
                .post(self.endpoint.clone())
                .json(&body)
                .send()
                .await
                .and_then(|response| response.error_for_status());
            // The receiver refuses a whole batch for one event it does not know,
            // such as a screen newer than itself. Narrow it down to that event
            // and drop it, so it cannot hold back everything after it.
            let refused =
                matches!(&sent, Err(e) if e.status() == Some(reqwest::StatusCode::BAD_REQUEST));
            if refused && chunk.len() > 1 {
                size = chunk.len().div_ceil(2);
                chunk.extend(waiting);
                waiting = chunk.into();
                continue;
            }
            if refused {
                eprintln!(
                    "openbox-desktop: the analytics receiver refused an event; it was dropped"
                );
                if let Some((_, Some(path))) = chunk.pop() {
                    let _ = std::fs::remove_file(path);
                }
                size = BATCH_SIZE;
                continue;
            }
            if let Err(error) = sent {
                eprintln!(
                    "openbox-desktop: analytics delivery failed ({:?}), will retry",
                    error.status()
                );
                chunk.extend(waiting);
                self.with_consent(|pending, stamp| {
                    if stamp == grant {
                        pending.put_back(
                            chunk
                                .into_iter()
                                .filter_map(|(e, path)| path.is_none().then_some(e))
                                .collect(),
                        );
                    }
                });
                return;
            }
            for (event, path) in chunk {
                if event.name == "tutorial_offered" {
                    if let Some((dir, _)) = grant_directory(&self.consent, &grant) {
                        let _ = std::fs::File::create_new(dir.join("tutorial-offered"));
                    }
                }
                if let Some(path) = path {
                    let _ = std::fs::remove_file(path);
                }
            }
        }
    }
}

/// Sends the waiting events every minute when an endpoint is configured.
pub fn start(app: &AppHandle, data_dir: PathBuf) {
    let Some(endpoint) = crate::net::configured(app, "analytics", "OPENBOX_ANALYTICS_URL") else {
        return;
    };
    let Some(consent) = consent_path(
        std::env::var("OPENBOX_HOME").ok(),
        app.path().home_dir().ok(),
    ) else {
        eprintln!("openbox-desktop: analytics is off: OPENBOX_HOME is not an absolute path");
        return;
    };
    app.manage(Analytics {
        endpoint,
        consent,
        data_dir,
        pending: Mutex::default(),
        delivery: tokio::sync::Mutex::new(()),
    });
    let app = app.clone();
    tauri::async_runtime::spawn(async move {
        let client = match crate::net::client(Duration::from_secs(30)) {
            Ok(c) => c,
            Err(e) => return eprintln!("openbox-desktop: analytics is off: {e}"),
        };
        loop {
            tokio::time::sleep(FLUSH_EVERY).await;
            send(&app, &client).await;
        }
    });
}

async fn send(app: &AppHandle, client: &reqwest::Client) {
    if !crate::setup::ready(app) || crate::setup::active(app) {
        return;
    }
    let Ok(_workflow) = crate::setup::ordinary_operation(app) else {
        return;
    };
    app.state::<Analytics>()
        .flush(client, &app.package_info().version.to_string())
        .await;
}

pub fn window_focus(app: &AppHandle, focused: bool) {
    if let Some(a) = app.try_state::<Analytics>() {
        lock(&a.pending).focus(focused, now_ms());
    }
}

#[cfg(target_os = "macos")]
pub async fn reset(app: &AppHandle, data_dir: &Path) -> std::io::Result<()> {
    if let Some(a) = app.try_state::<Analytics>() {
        return a.reset().await;
    }
    // A previous build may have enabled analytics even if this build does not.
    crate::notify::remove_state_file(data_dir, STATE_FILE)
}

/// The UI reports a screen or step; kept only while the developer agrees and
/// an endpoint is configured.
#[tauri::command]
pub fn analytics_track(
    app: AppHandle,
    name: String,
    props: Option<BTreeMap<String, String>>,
) -> Result<(), String> {
    let event = accept(&name, props.unwrap_or_default(), now_ms())?;
    let Some(a) = app.try_state::<Analytics>() else {
        return Ok(());
    };
    a.queue(event);
    Ok(())
}

/// The setup transaction can restore a prior consent record on failure. Its
/// milestones belong exclusively to the grant the developer just confirmed.
#[derive(Default)]
pub(crate) struct SetupUsage {
    grant: Option<String>,
    pub failure_reason: Option<&'static str>,
}

impl SetupUsage {
    pub fn consent_saved(&mut self, app: &AppHandle) {
        self.grant = app
            .try_state::<Analytics>()
            .and_then(|a| grant_time(&a.consent));
        self.step(app, "consent_saved");
    }
    pub fn step(&self, app: &AppHandle, step: &'static str) {
        let mut props = BTreeMap::from([("step".to_owned(), step.to_owned())]);
        if step == "failed" {
            props.insert(
                "reason".to_owned(),
                self.failure_reason.unwrap_or("other").to_owned(),
            );
        }
        self.record(app, "onboarding_step", props);
    }
    pub fn protected(&self, app: &AppHandle, provider: &str) {
        self.record(
            app,
            "agent_protected",
            BTreeMap::from([("provider".to_owned(), provider.to_owned())]),
        );
    }
    fn record(&self, app: &AppHandle, name: &str, props: BTreeMap<String, String>) {
        let (Some(grant), Some(a)) = (&self.grant, app.try_state::<Analytics>()) else {
            return;
        };
        if let Ok(event) = accept(name, props, now_ms()) {
            a.with_consent(|pending, active| {
                if grant == active {
                    pending.push(event);
                }
            });
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn props(pairs: &[(&str, &str)]) -> BTreeMap<String, String> {
        pairs
            .iter()
            .map(|(k, v)| (k.to_string(), v.to_string()))
            .collect()
    }

    #[test]
    fn consent_spool_uses_epoch_nanoseconds_and_floors_milliseconds() {
        let path = Path::new("home/consent.json");
        for (grant, nanos, millis) in [
            ("1970-01-01T07:00:00.123456789+07:00", "123456789", 123),
            ("1969-12-31T23:59:59.999999999Z", "-1", -1),
        ] {
            assert_eq!(
                grant_directory(path, grant),
                Some((Path::new("home/analytics-usage").join(nanos), millis))
            );
        }
        assert!(grant_directory(path, "1970-01-01T00:00:00").is_none());
        assert!(grant_directory(path, "2500-01-01T00:00:00Z").is_none());
    }

    #[test]
    fn only_a_granted_answer_lets_events_through() {
        let dir = std::env::temp_dir().join(format!("obx-analytics-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let path = dir.join("analytics-consent.json");
        assert!(grant_time(&path).is_none(), "not asked yet");
        for (record, want) in [
            (
                r#"{"consent":"declined","decided_at":"2026-11-12T00:00:00Z"}"#,
                false,
            ),
            (
                r#"{"consent":"granted","decided_at":"2026-11-12T00:00:00Z"}"#,
                false,
            ),
            (
                r#"{"consent":"granted","disclosure_version":2,"decided_at":"2026-11-12T00:00:00Z"}"#,
                true,
            ),
            ("not json", false),
        ] {
            std::fs::write(&path, record).unwrap();
            assert_eq!(grant_time(&path).is_some(), want, "{record}");
        }
        std::fs::remove_dir_all(&dir).unwrap();
    }

    #[test]
    fn setup_shares_by_default_but_keeps_an_earlier_no() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("analytics-consent.json");
        assert!(setup_share(true, Some(path.clone())), "a fresh machine");
        assert!(!setup_share(false, Some(path.clone())));
        assert!(!setup_share(true, None), "no usable OpenBox home");
        for (record, want) in [
            (r#"{"consent":"granted"}"#, true),
            (r#"{"consent":"declined"}"#, false),
            ("not json", false),
        ] {
            std::fs::write(&path, record).unwrap();
            assert_eq!(setup_share(true, Some(path.clone())), want, "{record}");
        }
    }

    #[tokio::test]
    async fn a_refused_event_is_dropped_without_holding_back_the_others() {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};
        let listener = tokio::net::TcpListener::bind(("127.0.0.1", 0))
            .await
            .unwrap();
        let endpoint = format!("http://{}/e", listener.local_addr().unwrap());
        let accepted = std::sync::Arc::new(Mutex::new(Vec::<serde_json::Value>::new()));
        let seen = accepted.clone();
        // Like the backend, refuses the whole batch for one screen it does not know.
        let server = tokio::spawn(async move {
            loop {
                let (mut socket, _) = listener.accept().await.unwrap();
                let mut raw = Vec::new();
                let body = loop {
                    let mut buf = [0; 4096];
                    let n = socket.read(&mut buf).await.unwrap();
                    assert_ne!(n, 0, "the request ended early");
                    raw.extend_from_slice(&buf[..n]);
                    let Some(end) = raw.windows(4).position(|w| w == b"\r\n\r\n") else {
                        continue;
                    };
                    if let Ok(body) = serde_json::from_slice::<serde_json::Value>(&raw[end + 4..]) {
                        break body;
                    }
                };
                let events = body["events"].as_array().unwrap().clone();
                let status = if events.iter().any(|e| e["props"]["screen"] == "vault") {
                    "400 Bad Request"
                } else {
                    lock(&seen).extend(events);
                    "204 No Content"
                };
                let reply =
                    format!("HTTP/1.1 {status}\r\nContent-Length: 0\r\nConnection: close\r\n\r\n");
                socket.write_all(reply.as_bytes()).await.unwrap();
            }
        });
        let dir = tempfile::tempdir().unwrap();
        let a = Analytics {
            endpoint: tauri::Url::parse(&endpoint).unwrap(),
            consent: dir.path().join("consent.json"),
            data_dir: dir.path().to_owned(),
            pending: Mutex::default(),
            delivery: tokio::sync::Mutex::new(()),
        };
        std::fs::write(
            &a.consent,
            r#"{"consent":"granted","disclosure_version":2,"decided_at":"2026-12-01T00:00:00Z"}"#,
        )
        .unwrap();
        for i in 0..40 {
            let screen = if i == 7 || i == 30 { "vault" } else { "rules" };
            a.queue(accept("screen_viewed", props(&[("screen", screen)]), 50_000 + i).unwrap());
        }
        let client = crate::net::client(Duration::from_secs(3)).unwrap();
        a.flush(&client, "0.1.1").await;
        server.abort();
        assert!(lock(&a.pending).events.is_empty());
        let times: Vec<_> = lock(&accepted)
            .iter()
            .map(|e| e["at"].as_u64().unwrap() - 50_000)
            .collect();
        let want: Vec<_> = (0..40).filter(|i| *i != 7 && *i != 30).collect();
        assert_eq!(times, want, "each accepted once, in order");
    }

    #[test]
    fn the_consent_file_is_where_the_cli_keeps_it() {
        let home = Some(PathBuf::from("/Users/dev"));
        assert_eq!(
            consent_path(None, home.clone()),
            Some(PathBuf::from("/Users/dev/.openbox/analytics-consent.json"))
        );
        assert_eq!(
            consent_path(Some("/tmp/obx".into()), home.clone()),
            Some(PathBuf::from("/tmp/obx/analytics-consent.json"))
        );
        assert_eq!(
            consent_path(Some("relative".into()), home),
            None,
            "the CLI refuses a relative OPENBOX_HOME"
        );
    }

    #[test]
    fn events_carry_only_allow_listed_plain_values() {
        for (name, fields) in [
            ("governed_session_started", props(&[("provider", "codex")])),
            ("agent_protected", props(&[("provider", "claude-code")])),
            ("tutorial_offered", props(&[])),
            ("feedback_sent", props(&[])),
            ("protection_scan_completed", props(&[])),
            ("decision_resolved", props(&[])),
            ("finops_receipt_opened", props(&[])),
            (
                "tutorial_begin",
                props(&[("entry_point", "getting_started")]),
            ),
            (
                "tutorial_complete",
                props(&[("entry_point", "help"), ("run", "replay")]),
            ),
            ("rule_changed", props(&[("action", "disabled")])),
            ("onboarding_step", props(&[("step", "consent_saved")])),
            (
                "onboarding_step",
                props(&[("step", "verification_started")]),
            ),
            (
                "onboarding_step",
                props(&[("step", "failed"), ("reason", "permission_denied")]),
            ),
        ] {
            assert!(accept(name, fields.clone(), 1).is_ok(), "{name}");
            for key in fields.keys() {
                let mut invalid = fields.clone();
                invalid.insert(key.clone(), "/private/example".into());
                assert!(accept(name, invalid, 1).is_err(), "{name}.{key}");
            }
            let mut extra = fields;
            extra.insert("content".into(), "example".into());
            assert!(accept(name, extra, 1).is_err(), "{name}");
        }
        assert!(accept("screen_viewed", props(&[("screen", "overview")]), 1).is_ok());
        assert!(accept("app_opened", props(&[]), 1).is_ok());
        assert!(
            accept("prompt_sent", props(&[]), 1).is_err(),
            "unknown event"
        );
        assert!(
            accept("screen_viewed", props(&[("path", "overview")]), 1).is_err(),
            "unknown property"
        );
        for value in [
            "/Users/dev/repo",
            "rm -rf ~",
            "Overview",
            "arbitrary_private_label",
            "",
            &"a".repeat(41),
        ] {
            assert!(
                accept("screen_viewed", props(&[("screen", value)]), 1).is_err(),
                "{value:?}"
            );
        }
        assert!(accept("screen_viewed", BTreeMap::new(), 1).is_err());
        assert!(accept("onboarding_step", props(&[("step", "done")]), 1).is_ok());
        assert!(accept("onboarding_step", props(&[("step", "agents")]), 1).is_err());
    }

    #[test]
    fn engagement_counts_only_focused_time_in_the_current_session() {
        let mut pending = Pending::default();
        let view = |at| accept("screen_viewed", props(&[("screen", "overview")]), at).unwrap();
        pending.focus(true, 50_000);
        pending.push(view(55_000));
        pending.focus(false, 56_500);
        pending.focus(true, 85_000);
        pending.push(view(85_200));
        pending.push(view(85_200 + SESSION_IDLE_MS));
        assert_eq!(pending.events[0].engagement_time_msec, None);
        assert_eq!(pending.events[1].engagement_time_msec, Some(1_700));
        assert_eq!(pending.events[1].session_id, 55);
        assert_ne!(pending.events[2].session_id, 55);
        assert_eq!(pending.events[2].engagement_time_msec, None);
    }

    #[test]
    fn a_new_grant_drops_previous_events_and_rotates_the_identifier() {
        let dir = tempfile::tempdir().unwrap();
        let a = Analytics {
            endpoint: tauri::Url::parse("https://collector.example/e").unwrap(),
            consent: dir.path().join("consent.json"),
            data_dir: dir.path().to_owned(),
            pending: Mutex::default(),
            delivery: tokio::sync::Mutex::new(()),
        };
        let grant = |stamp| {
            std::fs::write(
                &a.consent,
                serde_json::json!({"consent":"granted","disclosure_version":2,"decided_at":stamp})
                    .to_string(),
            )
            .unwrap();
        };
        grant("2026-12-01T00:00:00Z");
        let first = a
            .with_consent(|p, stamp| {
                p.push(accept("app_opened", props(&[]), 1000).unwrap());
                a.install_id(stamp)
            })
            .unwrap();
        grant("2026-12-02T00:00:00Z");
        let second = a
            .with_consent(|p, stamp| {
                assert!(p.events.is_empty());
                assert_eq!(p.session_id, 0);
                a.install_id(stamp)
            })
            .unwrap();
        assert_ne!(first, second);
        assert_eq!(a.with_consent(|_, stamp| a.install_id(stamp)), Some(second));
    }

    #[tokio::test]
    async fn retries_only_the_unacknowledged_http_batch() {
        use tokio::io::{AsyncBufReadExt, AsyncReadExt, AsyncWriteExt, BufReader};
        use tokio::net::TcpListener;

        let listener = TcpListener::bind(("127.0.0.1", 0)).await.unwrap();
        let endpoint = format!(
            "http://{}/analytics/desktop",
            listener.local_addr().unwrap()
        );
        let receiver = tokio::spawn(async move {
            let mut received = Vec::new();
            for status in [
                "204 No Content",
                "503 Service Unavailable",
                "204 No Content",
            ] {
                let (socket, _) = listener.accept().await.unwrap();
                let mut request = BufReader::new(socket);
                let mut line = String::new();
                request.read_line(&mut line).await.unwrap();
                assert_eq!(line, "POST /analytics/desktop HTTP/1.1\r\n");
                let mut length = None;
                loop {
                    line.clear();
                    assert_ne!(request.read_line(&mut line).await.unwrap(), 0);
                    if line == "\r\n" {
                        break;
                    }
                    if let Some((key, value)) = line.split_once(':') {
                        if key.eq_ignore_ascii_case("content-length") {
                            length = Some(value.trim().parse::<usize>().unwrap());
                        }
                    }
                }
                let mut bytes = vec![0; length.unwrap()];
                request.read_exact(&mut bytes).await.unwrap();
                received.push(serde_json::from_slice::<serde_json::Value>(&bytes).unwrap());
                let response =
                    format!("HTTP/1.1 {status}\r\nContent-Length: 0\r\nConnection: close\r\n\r\n");
                request
                    .get_mut()
                    .write_all(response.as_bytes())
                    .await
                    .unwrap();
            }
            received
        });
        let dir = tempfile::tempdir().unwrap();
        let a = Analytics {
            endpoint: tauri::Url::parse(&endpoint).unwrap(),
            consent: dir.path().join("consent.json"),
            data_dir: dir.path().to_owned(),
            pending: Mutex::default(),
            delivery: tokio::sync::Mutex::new(()),
        };
        let grant = OffsetDateTime::now_utc() - time::Duration::minutes(1);
        std::fs::write(&a.consent, serde_json::json!({"consent":"granted","disclosure_version":2,"decided_at":grant.format(&Rfc3339).unwrap()}).to_string()).unwrap();
        let spool = dir
            .path()
            .join("analytics-usage")
            .join(grant.unix_timestamp_nanos().to_string());
        std::fs::create_dir_all(&spool).unwrap();
        let file = spool.join("event-session.json");
        let at = now_ms();
        let counter = serde_json::json!({"name":"governed_session_started","props":{"provider":"muse"},"at":at});
        std::fs::write(&file, counter.to_string()).unwrap();
        std::fs::write(
            spool.join("event-invalid.json"),
            serde_json::json!({"name":"decision_resolved","props":{"answer":"private"},"at":at})
                .to_string(),
        )
        .unwrap();
        a.with_consent(|p, _| {
            p.focus(true, 50_000);
            for at in 50_000..50_027 {
                p.push(accept("screen_viewed", props(&[("screen", "activity")]), at).unwrap());
            }
        });
        let offer = || accept("tutorial_offered", BTreeMap::new(), 50_027).unwrap();
        a.queue(offer());
        a.queue(offer());
        let client = crate::net::client(Duration::from_secs(3)).unwrap();
        a.flush(&client, "0.1.1").await;
        assert_eq!(lock(&a.pending).events.len(), 3);
        assert!(file.is_file());
        assert!(!spool.join("tutorial-offered").exists());
        a.flush(&client, "0.1.1").await;
        assert!(!file.exists());
        assert!(spool.join("tutorial-offered").is_file());
        lock(&a.pending).clear();
        a.queue(offer());
        assert!(lock(&a.pending).events.is_empty());
        let got = tokio::time::timeout(Duration::from_secs(3), receiver)
            .await
            .unwrap()
            .unwrap();
        assert_eq!(got.len(), 3);
        assert_eq!(got[0]["schema_version"], 1);
        assert_eq!(got[0]["app_version"], "0.1.1");
        assert_eq!(got[0]["install_id"], got[1]["install_id"]);
        assert!(uuid::Uuid::parse_str(got[0]["install_id"].as_str().unwrap()).is_ok());
        assert_eq!(got[0]["events"].as_array().unwrap().len(), 25);
        assert_eq!(got[1]["events"].as_array().unwrap().len(), 4);
        assert_eq!(got[1]["events"][2]["name"], "tutorial_offered");
        assert_eq!(got[1]["events"][3], counter);
        assert_eq!(
            got[1]["events"][0],
            serde_json::json!({
                "name":"screen_viewed", "props":{"screen":"activity"}, "at":50_025,
                "session_id":50, "engagement_time_msec":1,
            })
        );
        assert_eq!(got[1], got[2]);
    }

    #[tokio::test]
    async fn reset_waits_for_delivery_then_erases_identity_and_retry_queue() {
        let dir = tempfile::tempdir().unwrap();
        let a = std::sync::Arc::new(Analytics {
            endpoint: tauri::Url::parse("https://collector.example/e").unwrap(),
            consent: dir.path().join("consent.json"),
            data_dir: dir.path().to_path_buf(),
            pending: Mutex::default(),
            delivery: tokio::sync::Mutex::new(()),
        });
        a.install_id("test grant");
        let delivering = a.delivery.lock().await;
        let resetter = a.clone();
        let reset = tokio::spawn(async move { resetter.reset().await });
        tokio::task::yield_now().await;
        assert!(!reset.is_finished());
        lock(&a.pending).put_back(vec![accept("app_opened", BTreeMap::new(), 1).unwrap()]);
        drop(delivering);
        reset.await.unwrap().unwrap();
        assert!(lock(&a.pending).events.is_empty());
        assert!(!dir.path().join(STATE_FILE).exists());
        a.reset().await.unwrap();
    }

    #[test]
    fn the_queue_keeps_order_and_the_newest_events() {
        let a = Analytics {
            endpoint: tauri::Url::parse("https://collector.example/e").unwrap(),
            consent: PathBuf::from("/nonexistent/analytics-consent.json"),
            data_dir: std::env::temp_dir(),
            pending: Mutex::default(),
            delivery: tokio::sync::Mutex::new(()),
        };
        let ev = |at| accept("app_opened", BTreeMap::new(), at).unwrap();
        lock(&a.pending).push(ev(3));
        lock(&a.pending).put_back(vec![ev(1), ev(2)]);
        let order: Vec<u64> = lock(&a.pending).events.iter().map(|e| e.at).collect();
        assert_eq!(
            order,
            [1, 2, 3],
            "an unsent batch goes back ahead of newer events"
        );

        for at in 4..=(MAX_QUEUE as u64 + 3) {
            lock(&a.pending).push(ev(at));
        }
        let pending = lock(&a.pending);
        let q = &pending.events;
        assert_eq!(q.len(), MAX_QUEUE);
        assert_eq!(q.first().unwrap().at, 4, "the oldest were dropped");
        assert_eq!(q.last().unwrap().at, MAX_QUEUE as u64 + 3);
    }

    #[test]
    fn without_consent_waiting_events_are_dropped() {
        let a = Analytics {
            endpoint: tauri::Url::parse("https://collector.example/e").unwrap(),
            consent: PathBuf::from("/nonexistent/analytics-consent.json"),
            data_dir: std::env::temp_dir()
                .join(format!("obx-analytics-drop-{}", std::process::id())),
            pending: Mutex::new(Pending {
                events: vec![accept("app_opened", BTreeMap::new(), 1).unwrap()],
                ..Pending::default()
            }),
            delivery: tokio::sync::Mutex::new(()),
        };
        assert!(a.with_consent(|_, _| ()).is_none());
        assert!(lock(&a.pending).events.is_empty());
    }
}
