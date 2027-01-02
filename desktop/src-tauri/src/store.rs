//! Direct, read-only reads of the documents the CLI caches in its local store,
//! `<OpenBox home>/store/openbox.db`, through the versioned views that
//! `docs/architecture.md defines. The app never
//! writes the store and never projects history itself: a document is the
//! CLI's own stdout, byte for byte. Whatever cannot be trusted is a
//! [`Fallback`], and the UI runs the CLI exactly as before.
//!
//! Only `v1_doc` is read here. History search stays with the CLI
//! (`openbox search`, `timeline --query-stdin`).

use std::collections::BTreeMap;
use std::io::{self, Read};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use rusqlite::types::ValueRef;
use rusqlite::{params, Connection, ErrorCode, OpenFlags, OptionalExtension};
use serde::Serialize;

use crate::argv;

/// The `meta.read_contract` value this app reads.
pub const READ_CONTRACT: &str = "1";
/// How long a read waits on a database another process holds.
const BUSY_TIMEOUT: Duration = Duration::from_millis(50);
/// A direct read slower than this is answered by the CLI instead.
pub const READ_BUDGET: Duration = Duration::from_millis(50);
/// A heartbeat this old means no daemon is ingesting: the document is still
/// served, and the UI starts one background `index refresh`.
pub const HEARTBEAT_OLD: Duration = Duration::from_secs(10);
/// The largest decoded document accepted.
const DECODED_CAP: usize = 8 << 20;
/// Byte 0 of a `v1_doc.json` value: one zstd frame follows.
const CODEC_ZSTD: u8 = 0x01;
/// SQLite virtual machine steps between checks of the read's deadline.
const PROGRESS_OPS: i32 = 1_000;
/// The largest FinOps query the CLI path accepts on stdin.
const FINOPS_INPUT_CAP: usize = 64 * 1024;

/// Why a read goes to the CLI instead of the store.
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Fallback {
    /// The store holds no document for this kind of read.
    NotCached,
    /// The OpenBox home cannot be resolved (a relative `OPENBOX_HOME`, or no home).
    NoHome,
    StoreMissing,
    OpenFailed,
    /// `meta.read_contract` is missing or is not the one this app reads.
    ReadContract,
    /// No current document: never built, or overtaken by a later ingest.
    NoDocument,
    /// Another connection held the database past the busy timeout.
    Busy,
    QueryFailed,
    UnknownCodec,
    DecodeFailed,
    TooLarge,
    /// The read took longer than [`READ_BUDGET`].
    Slow,
}

impl Fallback {
    pub const ALL: [Fallback; 12] = [
        Fallback::NotCached,
        Fallback::NoHome,
        Fallback::StoreMissing,
        Fallback::OpenFailed,
        Fallback::ReadContract,
        Fallback::NoDocument,
        Fallback::Busy,
        Fallback::QueryFailed,
        Fallback::UnknownCodec,
        Fallback::DecodeFailed,
        Fallback::TooLarge,
        Fallback::Slow,
    ];

    pub fn as_str(self) -> &'static str {
        match self {
            Fallback::NotCached => "not_cached",
            Fallback::NoHome => "no_home",
            Fallback::StoreMissing => "store_missing",
            Fallback::OpenFailed => "open_failed",
            Fallback::ReadContract => "read_contract",
            Fallback::NoDocument => "no_document",
            Fallback::Busy => "busy",
            Fallback::QueryFailed => "query_failed",
            Fallback::UnknownCodec => "unknown_codec",
            Fallback::DecodeFailed => "decode_failed",
            Fallback::TooLarge => "too_large",
            Fallback::Slow => "slow",
        }
    }

    fn index(self) -> usize {
        Fallback::ALL
            .iter()
            .position(|r| *r == self)
            .expect("every reason is listed in ALL")
    }
}

/// What a direct read returns to the UI.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum StoreRead {
    /// The CLI's stdout for this read, trailing newline included.
    Document {
        body: String,
        /// `v1_state.heartbeat_at` in Unix milliseconds, rounded down.
        heartbeat_at_ms: u64,
        /// The heartbeat is [`HEARTBEAT_OLD`] or older.
        heartbeat_old: bool,
    },
    Fallback {
        reason: Fallback,
    },
}

/// Counts since the app started, for diagnostics.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct StoreDiagnostics {
    pub direct: u64,
    pub fallbacks: BTreeMap<&'static str, u64>,
}

/// A UI read the store caches: its `v1_doc` kind and key.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CachedRead {
    pub kind: &'static str,
    pub key: String,
    /// The largest document, without its trailing newline, the CLI path
    /// would hand to the UI for this read.
    cap: usize,
}

/// Maps the UI's arguments (and stdin) to the document that answers them, or
/// None when the store caches no such read. The key is the CLI's arguments,
/// as the allow-list hands them to the CLI, without `--json` and
/// `--no-ingest`, joined by NUL; a read that sends stdin appends NUL and the
/// stdin object as compact JSON with its keys sorted.
pub fn cached_read(args: &[String], stdin: Option<&str>) -> Option<CachedRead> {
    let cmd = argv::validate(args).ok()?;
    let argv: Vec<&str> = cmd
        .argv
        .iter()
        .map(String::as_str)
        .filter(|a| *a != "--json" && *a != "--no-ingest")
        .collect();
    let (kind, cap, takes_stdin) = match argv.as_slice() {
        ["session", "list"]
        | ["session", "list", "--all"]
        | ["session", "list", "--workspace-view", "all", "--all"]
        | ["session", "list", "--state", "needs-you" | "on-track" | "released"] => {
            ("session_list", DECODED_CAP, false)
        }
        ["timeline", "--session-ref", _, "--from-end"] => {
            ("timeline_list", crate::cli::TIMELINE_DOCUMENT_CAP, false)
        }
        ["finops", "summary", "--query-stdin"] => {
            ("finops_summary", crate::cli::TIMELINE_DOCUMENT_CAP, true)
        }
        _ => return None,
    };
    let mut key = argv.join("\0");
    match (takes_stdin, stdin) {
        (false, None) => {}
        (true, Some(input)) => {
            key.push('\0');
            key.push_str(&canonical_stdin(input)?);
        }
        _ => return None,
    }
    Some(CachedRead { kind, key, cap })
}

/// A stdin object as the key writes it: compact, keys sorted by their UTF-8
/// bytes at every depth. `serde_json` is built without `preserve_order`, so
/// its map is ordered by key and `to_string` writes exactly that.
fn canonical_stdin(input: &str) -> Option<String> {
    if input.len() > FINOPS_INPUT_CAP || input.contains('\0') {
        return None;
    }
    let value: serde_json::Value = serde_json::from_str(input).ok()?;
    if !value.is_object() {
        return None;
    }
    serde_json::to_string(&value).ok()
}

/// `<OpenBox home>/store/openbox.db`.
pub fn store_path(openbox_home: &Path) -> PathBuf {
    openbox_home.join("store").join("openbox.db")
}

/// Which file a connection was opened on; a replaced store gets a new one.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
struct Identity(u64, u64);

fn identity(path: &Path) -> io::Result<Identity> {
    let meta = std::fs::metadata(path)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::MetadataExt;
        Ok(Identity(meta.dev(), meta.ino()))
    }
    #[cfg(not(unix))]
    {
        let created = meta
            .created()
            .ok()
            .and_then(|t| t.duration_since(UNIX_EPOCH).ok())
            .map_or(0, |d| d.as_nanos() as u64);
        Ok(Identity(created, 0))
    }
}

struct Open {
    conn: Connection,
    identity: Identity,
}

struct Document {
    body: String,
    heartbeat_at_ns: i64,
}

/// One reused read-only connection to the store, and the fallback counts.
pub struct StoreReader {
    path: Option<PathBuf>,
    budget: Duration,
    open: Mutex<Option<Open>>,
    /// The last outcome logged: None for a direct read.
    logged: Mutex<Option<Option<Fallback>>>,
    direct: AtomicU64,
    fallbacks: [AtomicU64; Fallback::ALL.len()],
}

impl StoreReader {
    /// A reader of the store at `path`; None when there is no OpenBox home.
    pub fn new(path: Option<PathBuf>) -> Self {
        Self::with_budget(path, READ_BUDGET)
    }

    fn with_budget(path: Option<PathBuf>, budget: Duration) -> Self {
        Self {
            path,
            budget,
            open: Mutex::new(None),
            logged: Mutex::new(None),
            direct: AtomicU64::new(0),
            fallbacks: Default::default(),
        }
    }

    /// The reader of this user's store, at the OpenBox home the CLI resolves.
    pub fn for_home() -> Self {
        let home = crate::install::openbox_home(
            std::env::var("OPENBOX_HOME").ok(),
            crate::install::home_dir(),
        );
        Self::new(home.as_deref().map(store_path))
    }

    /// Answers one UI read from the store, or says why the CLI must.
    pub fn read(&self, args: &[String], stdin: Option<&str>, now: SystemTime) -> StoreRead {
        let started = Instant::now();
        let outcome = match cached_read(args, stdin) {
            Some(read) => self.read_document(&read, started),
            None => Err(Fallback::NotCached),
        };
        self.record(outcome.as_ref().err().copied());
        match outcome {
            Ok(doc) => {
                let now_ns = now
                    .duration_since(UNIX_EPOCH)
                    .map_or(0, |d| d.as_nanos() as i128);
                StoreRead::Document {
                    body: doc.body,
                    heartbeat_at_ms: (doc.heartbeat_at_ns.max(0) / 1_000_000) as u64,
                    heartbeat_old: now_ns - i128::from(doc.heartbeat_at_ns)
                        >= HEARTBEAT_OLD.as_nanos() as i128,
                }
            }
            Err(reason) => StoreRead::Fallback { reason },
        }
    }

    pub fn close_connection(&self) {
        *self.open.lock().unwrap_or_else(|p| p.into_inner()) = None;
    }

    pub fn diagnostics(&self) -> StoreDiagnostics {
        StoreDiagnostics {
            direct: self.direct.load(Ordering::Relaxed),
            fallbacks: Fallback::ALL
                .iter()
                .map(|r| {
                    (
                        r.as_str(),
                        self.fallbacks[r.index()].load(Ordering::Relaxed),
                    )
                })
                .collect(),
        }
    }

    fn read_document(&self, read: &CachedRead, started: Instant) -> Result<Document, Fallback> {
        let path = self.path.as_deref().ok_or(Fallback::NoHome)?;
        let mut open = self.open.lock().unwrap_or_else(|p| p.into_inner());
        // The CLI encrypts a plain store once nothing else holds it open, and
        // leaves this marker while something does. Letting go here lets the
        // CLI run this read and encrypt the store on its way.
        if seal_pending(path).exists() {
            *open = None;
            return Err(Fallback::OpenFailed);
        }
        let current = match identity(path) {
            Ok(id) => id,
            Err(e) => {
                *open = None;
                return Err(if e.kind() == io::ErrorKind::NotFound {
                    Fallback::StoreMissing
                } else {
                    Fallback::OpenFailed
                });
            }
        };
        if open.as_ref().is_none_or(|o| o.identity != current) {
            *open = None;
            *open = Some(Open {
                conn: open_read_only(path)?,
                identity: current,
            });
        }
        let conn = &mut open.as_mut().expect("opened above").conn;
        let result = query(conn, read, started + self.budget);
        // A failed or interrupted connection is not trusted for the next read.
        if matches!(
            result,
            Err(Fallback::Busy | Fallback::QueryFailed | Fallback::Slow)
        ) {
            *open = None;
        }
        drop(open);
        let doc = result?;
        if started.elapsed() > self.budget {
            return Err(Fallback::Slow);
        }
        Ok(doc)
    }

    fn record(&self, fallback: Option<Fallback>) {
        match fallback {
            None => {
                self.direct.fetch_add(1, Ordering::Relaxed);
            }
            Some(reason) => {
                self.fallbacks[reason.index()].fetch_add(1, Ordering::Relaxed);
                if reason == Fallback::NotCached {
                    return;
                }
            }
        }
        // Log each change of outcome, not every read.
        let mut logged = self.logged.lock().unwrap_or_else(|p| p.into_inner());
        if *logged == Some(fallback) {
            return;
        }
        *logged = Some(fallback);
        match fallback {
            Some(reason) => eprintln!(
                "openbox-desktop: reading history through the CLI: the local store answered {}",
                reason.as_str()
            ),
            None => eprintln!("openbox-desktop: reading history from the local store"),
        }
    }

    #[cfg(test)]
    fn with_connection<T>(&self, f: impl FnOnce(&Connection) -> T) -> Option<T> {
        let open = self.open.lock().unwrap_or_else(|p| p.into_inner());
        open.as_ref().map(|o| f(&o.conn))
    }
}

fn classify(error: &rusqlite::Error, otherwise: Fallback) -> Fallback {
    match error.sqlite_error_code() {
        Some(ErrorCode::DatabaseBusy | ErrorCode::DatabaseLocked) => Fallback::Busy,
        Some(ErrorCode::OperationInterrupted) => Fallback::Slow,
        _ => otherwise,
    }
}

/// `<store>.seal-pending`, which the CLI writes beside a plain store it
/// could not encrypt because another program held it open.
fn seal_pending(store: &Path) -> PathBuf {
    let mut name = store.as_os_str().to_owned();
    name.push(".seal-pending");
    PathBuf::from(name)
}

pub(crate) fn open_read_only(path: &Path) -> Result<Connection, Fallback> {
    let conn = Connection::open_with_flags(
        path,
        OpenFlags::SQLITE_OPEN_READ_ONLY | OpenFlags::SQLITE_OPEN_NO_MUTEX,
    )
    .map_err(|e| classify(&e, Fallback::OpenFailed))?;
    conn.busy_timeout(BUSY_TIMEOUT)
        .map_err(|e| classify(&e, Fallback::OpenFailed))?;
    conn.execute_batch("PRAGMA query_only=1")
        .map_err(|e| classify(&e, Fallback::OpenFailed))?;
    Ok(conn)
}

fn query(
    conn: &mut Connection,
    read: &CachedRead,
    deadline: Instant,
) -> Result<Document, Fallback> {
    let failed = |e: rusqlite::Error| classify(&e, Fallback::QueryFailed);
    conn.progress_handler(PROGRESS_OPS, Some(move || Instant::now() >= deadline))
        .map_err(failed)?;
    let contract = conn
        .query_row(
            "SELECT value FROM meta WHERE key = 'read_contract'",
            [],
            |r| Ok(matches!(r.get_ref(0)?, ValueRef::Text(t) if t == READ_CONTRACT.as_bytes())),
        )
        .optional()
        .map_err(failed)?;
    if contract != Some(true) {
        return Err(Fallback::ReadContract);
    }
    // One statement, so the heartbeat and the document come from one snapshot.
    let row = conn
        .query_row(
            "SELECT s.read_contract, s.heartbeat_at,
                    (SELECT d.json FROM v1_doc d WHERE d.kind = ?1 AND d.key = ?2)
             FROM v1_state s",
            params![read.kind, read.key],
            |r| {
                let contract: Option<String> = r.get(0)?;
                let heartbeat: Option<i64> = r.get(1)?;
                let json = match r.get_ref(2)? {
                    ValueRef::Null => None,
                    ValueRef::Blob(b) => Some(Ok(b.to_vec())),
                    _ => Some(Err(Fallback::UnknownCodec)),
                };
                Ok((contract, heartbeat, json))
            },
        )
        .optional()
        .map_err(failed)?;
    let Some((contract, heartbeat, json)) = row else {
        return Err(Fallback::QueryFailed);
    };
    if contract.as_deref() != Some(READ_CONTRACT) {
        return Err(Fallback::ReadContract);
    }
    let (Some(heartbeat_at_ns), Some(json)) = (heartbeat, json) else {
        return Err(Fallback::NoDocument);
    };
    let body = decode(&json?, read.cap)?;
    Ok(Document {
        body,
        heartbeat_at_ns,
    })
}

/// Decodes a `v1_doc.json` value: codec byte 0x01, then one zstd frame of at
/// most [`DECODED_CAP`] bytes of UTF-8.
fn decode(blob: &[u8], cap: usize) -> Result<String, Fallback> {
    let (&codec, frame) = blob.split_first().ok_or(Fallback::DecodeFailed)?;
    if codec != CODEC_ZSTD {
        return Err(Fallback::UnknownCodec);
    }
    let decoder =
        zstd::stream::read::Decoder::with_buffer(frame).map_err(|_| Fallback::DecodeFailed)?;
    let mut out = Vec::new();
    decoder
        .take(DECODED_CAP as u64 + 1)
        .read_to_end(&mut out)
        .map_err(|_| Fallback::DecodeFailed)?;
    if out.len() > DECODED_CAP {
        return Err(Fallback::TooLarge);
    }
    let text = String::from_utf8(out).map_err(|_| Fallback::DecodeFailed)?;
    if text.trim().is_empty() {
        return Err(Fallback::DecodeFailed);
    }
    if text.trim_end_matches(['\n', '\r']).len() > cap {
        return Err(Fallback::TooLarge);
    }
    Ok(text)
}

/// Answers one UI read from the store; a fallback reason means "run the CLI".
#[tauri::command]
pub async fn read_store_doc(
    app: tauri::AppHandle,
    reader: tauri::State<'_, Arc<StoreReader>>,
    args: Vec<String>,
    stdin: Option<String>,
) -> Result<StoreRead, String> {
    let operation = crate::setup::ordinary_operation(&app)?;
    if !crate::setup::ready(&app) && crate::backup::history_available(&app) {
        return Ok(StoreRead::Fallback {
            reason: Fallback::NotCached,
        });
    }
    let reader = Arc::clone(&reader);
    tauri::async_runtime::spawn_blocking(move || {
        let _operation = operation;
        reader.read(&args, stdin.as_deref(), SystemTime::now())
    })
    .await
    .map_err(|e| e.to_string())
}

/// Direct reads and fallbacks by reason since the app started.
#[tauri::command]
pub fn store_read_diagnostics(reader: tauri::State<'_, Arc<StoreReader>>) -> StoreDiagnostics {
    reader.diagnostics()
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde::Deserialize;

    #[derive(Deserialize)]
    struct Manifest {
        read_contract: String,
        store: String,
        documents: Vec<ManifestDoc>,
    }

    #[derive(Deserialize)]
    struct ManifestDoc {
        kind: String,
        key: String,
        file: String,
        args: Vec<String>,
        stdin: Option<String>,
    }

    impl ManifestDoc {
        /// The arguments the UI sends: the bridge adds `--json` itself.
        fn ui_args(&self) -> Vec<String> {
            self.args
                .iter()
                .filter(|a| *a != "--json")
                .cloned()
                .collect()
        }
    }

    fn fixture_dir() -> PathBuf {
        Path::new(env!("CARGO_MANIFEST_DIR")).join("../../cmd/openbox/testdata/doccache")
    }

    fn manifest() -> Manifest {
        let raw = std::fs::read(fixture_dir().join("manifest.json")).expect("fixture manifest");
        serde_json::from_slice(&raw).expect("manifest parses")
    }

    /// A private copy of the fixture store, so no test touches the original.
    struct Copy {
        _dir: tempfile::TempDir,
        db: PathBuf,
    }

    fn fixture_copy() -> Copy {
        let dir = tempfile::tempdir().expect("temp dir");
        let db = store_path(dir.path());
        std::fs::create_dir_all(db.parent().expect("store dir")).expect("store dir");
        std::fs::copy(fixture_dir().join(manifest().store), &db).expect("copy fixture store");
        Copy { _dir: dir, db }
    }

    fn writer(db: &Path) -> Connection {
        Connection::open(db).expect("test writer")
    }

    fn heartbeat_ns(db: &Path) -> i64 {
        writer(db)
            .query_row("SELECT heartbeat_at FROM v1_state", [], |r| r.get(0))
            .expect("fixture heartbeat")
    }

    fn at(ns: i64) -> SystemTime {
        UNIX_EPOCH + Duration::from_nanos(ns as u64)
    }

    fn strings(list: &[&str]) -> Vec<String> {
        list.iter().map(|s| s.to_string()).collect()
    }

    const SESSION_LIST: &[&str] = &["session", "list"];

    fn reason(read: StoreRead) -> Fallback {
        match read {
            StoreRead::Fallback { reason } => reason,
            StoreRead::Document { .. } => panic!("expected a fallback, got a document"),
        }
    }

    #[test]
    fn every_fixture_document_reads_byte_for_byte() {
        let m = manifest();
        assert_eq!(m.read_contract, READ_CONTRACT);
        assert_eq!(m.documents.len(), 9);
        let copy = fixture_copy();
        let now = at(heartbeat_ns(&copy.db) + 1_000_000_000);
        let reader = StoreReader::new(Some(copy.db.clone()));
        for doc in &m.documents {
            let want = std::fs::read(fixture_dir().join(&doc.file)).expect("expected document");
            let read = cached_read(&doc.ui_args(), doc.stdin.as_deref())
                .unwrap_or_else(|| panic!("{} is not a cached read", doc.file));
            assert_eq!(
                (read.kind, read.key.as_str()),
                (doc.kind.as_str(), doc.key.as_str())
            );
            match reader.read(&doc.ui_args(), doc.stdin.as_deref(), now) {
                StoreRead::Document {
                    body,
                    heartbeat_old,
                    ..
                } => {
                    assert_eq!(body.as_bytes(), want.as_slice(), "{}", doc.file);
                    assert!(!heartbeat_old);
                }
                StoreRead::Fallback { reason } => panic!("{}: fell back: {reason:?}", doc.file),
            }
        }
        assert_eq!(reader.diagnostics().direct, 9);
    }

    #[test]
    fn keys_ignore_the_flags_the_bridge_adds() {
        let with = cached_read(&strings(&["session", "list", "--no-ingest", "--all"]), None);
        let without = cached_read(&strings(&["session", "list", "--all"]), None);
        assert_eq!(with, without);
        assert_eq!(with.expect("cached").key, "session\0list\0--all");
        let r = "sref1_".to_string() + &"a".repeat(64);
        let timeline = cached_read(
            &strings(&["timeline", "--session-ref", &r, "--from-end"]),
            None,
        )
        .expect("cached");
        assert_eq!(timeline.kind, "timeline_list");
        assert_eq!(
            timeline.key,
            format!("timeline\0--session-ref\0{r}\0--from-end")
        );
    }

    #[test]
    fn stdin_keys_sort_object_keys_by_utf8_bytes() {
        let read = cached_read(
            &strings(&["finops", "summary", "--query-stdin"]),
            Some(r#"{"z":1,"a":{"y":"<&>","b":[2,1]},"é":0,"Z":0}"#),
        )
        .expect("cached");
        assert_eq!(read.kind, "finops_summary");
        assert_eq!(
            read.key,
            "finops\0summary\0--query-stdin\0{\"Z\":0,\"a\":{\"b\":[2,1],\"y\":\"<&>\"},\"z\":1,\"é\":0}"
        );
    }

    #[test]
    fn only_the_cached_reads_have_keys() {
        let r = "sref1_".to_string() + &"b".repeat(64);
        for args in [
            vec![
                "session",
                "list",
                "--page",
                "2",
                "--as-of",
                "2026-11-20T00:00:00Z",
            ],
            vec!["session", "list", "--state", "all"],
            vec!["session", "list", "--workspace-view", "chats", "--all"],
            vec!["session", "show", "--session-ref", r.as_str()],
            vec!["timeline", "--session-ref", r.as_str()],
            vec!["timeline", "--session-ref", r.as_str(), "--raw"],
            vec!["status", "--summary"],
            vec!["finops", "items", "--query-stdin"],
        ] {
            assert_eq!(cached_read(&strings(&args), None), None, "{args:?}");
        }
        // The session search sends stdin; a cached read without its stdin is not one.
        assert_eq!(
            cached_read(&strings(SESSION_LIST), Some(r#"{"query":"x"}"#)),
            None
        );
        assert_eq!(
            cached_read(&strings(&["finops", "summary", "--query-stdin"]), None),
            None
        );
        assert_eq!(
            cached_read(
                &strings(&["finops", "summary", "--query-stdin"]),
                Some("[1]")
            ),
            None
        );
        // Refused by the allow-list, so never answered here either.
        assert_eq!(
            cached_read(&strings(&["session", "list", "--json"]), None),
            None
        );
        let reader = StoreReader::new(None);
        assert_eq!(
            reason(reader.read(&strings(&["status"]), None, SystemTime::now())),
            Fallback::NotCached
        );
    }

    #[test]
    fn an_old_heartbeat_still_serves_the_document_and_says_so() {
        let copy = fixture_copy();
        let hb = heartbeat_ns(&copy.db);
        let reader = StoreReader::new(Some(copy.db.clone()));
        let old = |now: i64| match reader.read(&strings(SESSION_LIST), None, at(now)) {
            StoreRead::Document {
                heartbeat_old,
                heartbeat_at_ms,
                ..
            } => {
                assert_eq!(heartbeat_at_ms, (hb / 1_000_000) as u64);
                heartbeat_old
            }
            StoreRead::Fallback { reason } => panic!("fell back: {reason:?}"),
        };
        assert!(!old(hb + 9_999_999_999));
        assert!(old(hb + 10_000_000_000));
    }

    #[test]
    fn a_missing_store_or_home_falls_back() {
        let dir = tempfile::tempdir().expect("temp dir");
        let reader = StoreReader::new(Some(store_path(dir.path())));
        assert_eq!(
            reason(reader.read(&strings(SESSION_LIST), None, SystemTime::now())),
            Fallback::StoreMissing
        );
        let reader = StoreReader::new(None);
        assert_eq!(
            reason(reader.read(&strings(SESSION_LIST), None, SystemTime::now())),
            Fallback::NoHome
        );
    }

    #[test]
    fn another_read_contract_falls_back() {
        for change in [
            "UPDATE meta SET value = '2' WHERE key = 'read_contract'",
            "DELETE FROM meta WHERE key = 'read_contract'",
            "UPDATE meta SET value = '01' WHERE key = 'read_contract'",
        ] {
            let copy = fixture_copy();
            writer(&copy.db).execute_batch(change).expect(change);
            let reader = StoreReader::new(Some(copy.db.clone()));
            assert_eq!(
                reason(reader.read(&strings(SESSION_LIST), None, SystemTime::now())),
                Fallback::ReadContract,
                "{change}"
            );
        }
    }

    #[test]
    fn a_stale_or_missing_document_falls_back() {
        let copy = fixture_copy();
        let reader = StoreReader::new(Some(copy.db.clone()));
        let now = SystemTime::now();
        // No document for this session.
        let other = "sref1_".to_string() + &"c".repeat(64);
        assert_eq!(
            reason(reader.read(
                &strings(&["timeline", "--session-ref", &other, "--from-end"]),
                None,
                now
            )),
            Fallback::NoDocument
        );
        // An ingest after the documents were checked: none is current.
        writer(&copy.db)
            .execute_batch(
                "UPDATE meta SET value = CAST(value AS INTEGER) + 1 WHERE key = 'ingest_heartbeat_at'",
            )
            .expect("advance heartbeat");
        for doc in manifest().documents {
            assert_eq!(
                reason(reader.read(&doc.ui_args(), doc.stdin.as_deref(), now)),
                Fallback::NoDocument,
                "{}",
                doc.file
            );
        }
        // No heartbeat at all.
        writer(&copy.db)
            .execute_batch("DELETE FROM meta WHERE key = 'ingest_heartbeat_at'")
            .expect("drop heartbeat");
        assert_eq!(
            reason(reader.read(&strings(SESSION_LIST), None, now)),
            Fallback::NoDocument
        );
    }

    #[test]
    fn a_locked_store_falls_back_then_recovers() {
        let copy = fixture_copy();
        let reader = StoreReader::new(Some(copy.db.clone()));
        let lock = writer(&copy.db);
        lock.execute_batch("BEGIN EXCLUSIVE")
            .expect("hold the write lock");
        let started = Instant::now();
        assert_eq!(
            reason(reader.read(&strings(SESSION_LIST), None, SystemTime::now())),
            Fallback::Busy
        );
        assert!(started.elapsed() < Duration::from_secs(1));
        lock.execute_batch("COMMIT").expect("release");
        assert!(matches!(
            reader.read(&strings(SESSION_LIST), None, SystemTime::now()),
            StoreRead::Document { .. }
        ));
    }

    #[test]
    fn a_read_over_budget_falls_back() {
        let copy = fixture_copy();
        let reader = StoreReader::with_budget(Some(copy.db.clone()), Duration::ZERO);
        assert_eq!(
            reason(reader.read(&strings(SESSION_LIST), None, SystemTime::now())),
            Fallback::Slow
        );
    }

    fn set_blob(db: &Path, key: &str, blob: &[u8]) {
        let n = writer(db)
            .execute(
                "UPDATE doc_cache SET json = ?1 WHERE kind = 'session_list' AND key = ?2",
                params![blob, key],
            )
            .expect("rewrite document");
        assert_eq!(n, 1);
    }

    fn zstd_frame(bytes: &[u8]) -> Vec<u8> {
        let mut blob = vec![CODEC_ZSTD];
        blob.extend(zstd::stream::encode_all(bytes, 3).expect("encode"));
        blob
    }

    #[test]
    fn only_codec_one_within_the_cap_is_decoded() {
        let cases: [(Vec<u8>, Fallback); 5] = [
            (vec![0x02, 0x28, 0xb5, 0x2f, 0xfd], Fallback::UnknownCodec),
            (Vec::new(), Fallback::DecodeFailed),
            (
                vec![CODEC_ZSTD, 0xde, 0xad, 0xbe, 0xef],
                Fallback::DecodeFailed,
            ),
            (zstd_frame(&[0xff, 0xfe, b'\n']), Fallback::DecodeFailed),
            (zstd_frame(&vec![b' '; DECODED_CAP + 1]), Fallback::TooLarge),
        ];
        for (blob, want) in cases {
            let copy = fixture_copy();
            set_blob(&copy.db, "session\0list", &blob);
            let reader = StoreReader::new(Some(copy.db.clone()));
            assert_eq!(
                reason(reader.read(&strings(SESSION_LIST), None, SystemTime::now())),
                want,
                "{:?}",
                &blob[..blob.len().min(8)]
            );
        }
        // A plain value instead of a blob is not a document either.
        let copy = fixture_copy();
        writer(&copy.db)
            .execute_batch(
                "UPDATE doc_cache SET json = 'text' WHERE key = 'session' || char(0) || 'list'",
            )
            .expect("rewrite");
        let reader = StoreReader::new(Some(copy.db.clone()));
        assert_eq!(
            reason(reader.read(&strings(SESSION_LIST), None, SystemTime::now())),
            Fallback::UnknownCodec
        );
    }

    #[test]
    fn a_timeline_larger_than_the_cli_path_allows_falls_back() {
        let r = "sref1_".to_string() + &"d".repeat(64);
        let read = cached_read(
            &strings(&["timeline", "--session-ref", &r, "--from-end"]),
            None,
        )
        .expect("cached");
        let mut big = vec![b'x'; crate::cli::TIMELINE_DOCUMENT_CAP + 1];
        big.push(b'\n');
        assert_eq!(decode(&zstd_frame(&big), read.cap), Err(Fallback::TooLarge));
        big.truncate(crate::cli::TIMELINE_DOCUMENT_CAP);
        big.push(b'\n');
        assert!(decode(&zstd_frame(&big), read.cap).is_ok());
    }

    #[test]
    fn a_replaced_store_is_reopened() {
        let copy = fixture_copy();
        let reader = StoreReader::new(Some(copy.db.clone()));
        assert!(matches!(
            reader.read(&strings(SESSION_LIST), None, SystemTime::now()),
            StoreRead::Document { .. }
        ));
        let next = copy.db.with_file_name("next.db");
        std::fs::copy(&copy.db, &next).expect("copy");
        writer(&next)
            .execute_batch("UPDATE meta SET value = '2' WHERE key = 'read_contract'")
            .expect("bump contract");
        std::fs::rename(&next, &copy.db).expect("replace store");
        assert_eq!(
            reason(reader.read(&strings(SESSION_LIST), None, SystemTime::now())),
            Fallback::ReadContract
        );
        std::fs::remove_file(&copy.db).expect("remove store");
        assert_eq!(
            reason(reader.read(&strings(SESSION_LIST), None, SystemTime::now())),
            Fallback::StoreMissing
        );
    }

    #[test]
    fn the_connection_cannot_write() {
        let copy = fixture_copy();
        let before = std::fs::read(&copy.db).expect("store bytes");
        let reader = StoreReader::new(Some(copy.db.clone()));
        assert!(matches!(
            reader.read(&strings(SESSION_LIST), None, SystemTime::now()),
            StoreRead::Document { .. }
        ));
        let attempts = reader
            .with_connection(|conn| {
                [
                    "UPDATE meta SET value = '2' WHERE key = 'read_contract'",
                    "DELETE FROM doc_cache",
                    "CREATE TABLE desktop_wrote (x)",
                    "PRAGMA query_only = 0; UPDATE meta SET value = '2' WHERE key = 'read_contract'",
                ]
                .map(|sql| conn.execute_batch(sql).is_err())
            })
            .expect("an open connection");
        assert_eq!(attempts, [true; 4]);
        assert_eq!(std::fs::read(&copy.db).expect("store bytes"), before);
    }

    /// An encrypted store is not a database this app can read: every read
    /// goes to the CLI, which holds the key.
    #[test]
    fn an_encrypted_store_falls_back_to_the_cli() {
        let copy = fixture_copy();
        let sealed: Vec<u8> = (0..8192u32).map(|i| (i * 31 + 7) as u8).collect();
        std::fs::write(&copy.db, &sealed).expect("write store");
        let reader = StoreReader::new(Some(copy.db.clone()));
        assert!(matches!(
            reader.read(&strings(SESSION_LIST), None, SystemTime::now()),
            StoreRead::Fallback { .. }
        ));
        assert_eq!(std::fs::read(&copy.db).expect("store bytes"), sealed);
    }

    /// While the CLI waits to encrypt the store, this app holds no connection.
    #[test]
    fn a_store_waiting_to_be_encrypted_is_let_go() {
        let copy = fixture_copy();
        let reader = StoreReader::new(Some(copy.db.clone()));
        assert!(matches!(
            reader.read(&strings(SESSION_LIST), None, SystemTime::now()),
            StoreRead::Document { .. }
        ));
        std::fs::write(seal_pending(&copy.db), b"").expect("marker");
        assert!(matches!(
            reader.read(&strings(SESSION_LIST), None, SystemTime::now()),
            StoreRead::Fallback {
                reason: Fallback::OpenFailed
            }
        ));
        assert!(reader.with_connection(|_| ()).is_none());
        std::fs::remove_file(seal_pending(&copy.db)).expect("remove marker");
        assert!(matches!(
            reader.read(&strings(SESSION_LIST), None, SystemTime::now()),
            StoreRead::Document { .. }
        ));
    }

    #[test]
    fn fallbacks_are_counted_by_reason() {
        let dir = tempfile::tempdir().expect("temp dir");
        let reader = StoreReader::new(Some(store_path(dir.path())));
        for _ in 0..3 {
            reader.read(&strings(SESSION_LIST), None, SystemTime::now());
        }
        reader.read(&strings(&["status"]), None, SystemTime::now());
        let d = reader.diagnostics();
        assert_eq!(d.direct, 0);
        assert_eq!(d.fallbacks["store_missing"], 3);
        assert_eq!(d.fallbacks["not_cached"], 1);
        assert_eq!(d.fallbacks.len(), Fallback::ALL.len());
        assert_eq!(d.fallbacks.values().sum::<u64>(), 4);
        let json = serde_json::to_value(StoreRead::Fallback {
            reason: Fallback::NoDocument,
        })
        .expect("serialises");
        assert_eq!(
            json,
            serde_json::json!({"kind": "fallback", "reason": "no_document"})
        );
        for r in Fallback::ALL {
            assert_eq!(serde_json::to_value(r).expect("serialises"), r.as_str());
        }
    }

    #[test]
    fn direct_reads_of_the_fixture_are_fast() {
        let copy = fixture_copy();
        let docs = manifest().documents;
        let reader = StoreReader::new(Some(copy.db.clone()));
        let mut times: Vec<Duration> = (0..50)
            .map(|i| {
                let doc = &docs[i % docs.len()];
                let started = Instant::now();
                let read = reader.read(&doc.ui_args(), doc.stdin.as_deref(), SystemTime::now());
                let took = started.elapsed();
                assert!(matches!(read, StoreRead::Document { .. }), "{}", doc.file);
                took
            })
            .collect();
        times.sort();
        let (p50, p95) = (times[24], times[47]);
        println!(
            "direct store reads: p50 {p50:?}, p95 {p95:?} over {} reads",
            times.len()
        );
        assert!(p95 < Duration::from_millis(20), "p95 {p95:?}");
    }
}
