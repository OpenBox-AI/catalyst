//! Small reads beside the Timeline: why a row was stopped, the technical log
//! and whether newer activity exists. Each one names the open snapshot. They
//! run one at a time on their own worker, so they never replace the page read.
use super::*;
use crate::startup::Route;
use std::{
    collections::VecDeque,
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
    },
    thread::JoinHandle,
    time::Duration,
};

const CHECK_SECONDS: f64 = 15.;

pub(super) enum Reply<'a> {
    Idle,
    Loading,
    Failed,
    /// The reply belongs to another snapshot. Only a new page read helps.
    Stale,
    Ready(&'a Value),
}
enum Known {
    Failed,
    Stale,
    Ready(Value),
}

type Args = Vec<String>;
struct Worker {
    args: Args,
    cancel: Arc<AtomicBool>,
    thread: Option<JoinHandle<Result<Option<Value>, Route>>>,
}
impl Drop for Worker {
    fn drop(&mut self) {
        // The runtime kills the child process. The thread then ends by itself.
        self.cancel.store(true, Ordering::Release);
    }
}

#[derive(Default)]
pub(super) struct State {
    /// The chat and snapshot every known reply belongs to.
    stamp: (String, String),
    known: HashMap<Args, Known>,
    queue: VecDeque<Args>,
    worker: Option<Worker>,
    next_check: f64,
    pub(super) newer: bool,
}

fn stamp(s: &Desktop) -> Option<(String, String)> {
    let doc = s.docs.get("timeline")?;
    let id = reference(doc);
    let snapshot = field(doc, "snapshot");
    (s.filters.session.as_deref() == Some(id) && !snapshot.is_empty())
        .then(|| (id.to_owned(), snapshot.to_owned()))
}

/// The arguments of one read of the open snapshot.
pub(super) fn args(s: &Desktop, extra: &[&str]) -> Option<Args> {
    let (id, snapshot) = stamp(s)?;
    let mut args = vec![
        "timeline".to_owned(),
        "--session-ref".into(),
        id,
        "--snapshot".into(),
        snapshot,
    ];
    args.extend(extra.iter().map(|arg| (*arg).to_owned()));
    Some(args)
}

fn valid(doc: &Value, args: &Args) -> bool {
    let has = |flag: &str| args.iter().any(|a| a == flag);
    let last = |flag: &str| {
        args.iter()
            .position(|a| a == flag)
            .and_then(|i| args.get(i + 1))
            .map(String::as_str)
    };
    if doc["schema_version"] != 1 || Some(reference(doc)) != args.get(2).map(String::as_str) {
        return false;
    }
    if has("--check-snapshot") {
        return doc["mode"] == "snapshot"
            && doc["projection_version"] == 1
            && doc["snapshot"].as_str() == last("--check-snapshot");
    }
    if doc["snapshot"].as_str() != last("--snapshot") {
        return false;
    }
    if has("--query-stdin") {
        doc["mode"] == "list"
            && doc["projection_version"] == 2
            && doc["items"].is_array()
            && doc["groups"].is_array()
    } else if has("--activity-id") {
        doc["mode"] == "activity"
            && doc["projection_version"] == 2
            && doc["activity"]["activity_id"].as_str() == last("--activity-id")
            && doc["content"].is_object()
            && doc["checks"].is_array()
    } else if has("--evidence-id") {
        doc["mode"] == "evidence"
            && doc["projection_version"] == 1
            && doc["evidence"]["evidence_id"].as_str() == last("--evidence-id")
            && doc["evidence"]["record"].is_object()
    } else {
        has("--raw")
            && doc["mode"] == "raw"
            && doc["projection_version"] == 1
            && doc["rows"].is_array()
            && doc["page"].is_object()
            && doc["coverage"].is_object()
    }
}

/// Whether a well-formed reply describes this chat at another snapshot.
fn moved(doc: &Value, args: &Args) -> bool {
    let Some(shown) = doc["snapshot"].as_str() else {
        return false;
    };
    let mut again = args.clone();
    match again.iter().position(|a| a == "--snapshot") {
        Some(i) if again[i + 1] != shown => again[i + 1] = shown.to_owned(),
        _ => return false,
    }
    valid(doc, &again)
}

pub(super) fn reply<'a>(s: &'a Desktop, args: &Args) -> Reply<'a> {
    if s.reader.is_none() {
        let names: Vec<_> = args.iter().map(String::as_str).collect();
        return match s.recorded(&names) {
            Some(doc) if valid(doc, args) => Reply::Ready(doc),
            Some(doc) if moved(doc, args) => Reply::Stale,
            _ => Reply::Failed,
        };
    }
    let state = &s.workspace.timeline_reads;
    if stamp(s).as_ref() != Some(&state.stamp) {
        return Reply::Idle;
    }
    match state.known.get(args) {
        Some(Known::Ready(doc)) => Reply::Ready(doc),
        Some(Known::Stale) => Reply::Stale,
        Some(Known::Failed) => Reply::Failed,
        None if state.queue.contains(args)
            || state.worker.as_ref().is_some_and(|w| &w.args == args) =>
        {
            Reply::Loading
        }
        None => Reply::Idle,
    }
}

/// Asks for a read once. `again` drops an earlier failure first.
pub(super) fn want(s: &mut Desktop, args: Args, again: bool, tx: &mut Tx) {
    let Some(now) = stamp(s).filter(|_| s.reader.is_some()) else {
        return;
    };
    let state = &mut s.workspace.timeline_reads;
    if state.stamp != now {
        *state = State {
            stamp: now,
            ..Default::default()
        };
    }
    if again && matches!(state.known.get(&args), Some(Known::Failed)) {
        state.known.remove(&args);
    }
    if state.known.contains_key(&args)
        || state.queue.contains(&args)
        || state.worker.as_ref().is_some_and(|w| w.args == args)
    {
        return;
    }
    // The newest wish is what the developer looks at now: rows ask for the
    // rest of their messages as they come near the screen. Only a search,
    // which somebody waits for, stays before them.
    let searches = |args: &Args| args.iter().any(|a| a == "--query-stdin");
    let behind = !searches(&args) && state.queue.front().is_some_and(searches);
    state.queue.insert(usize::from(behind), args);
    tx.wake_after(Duration::from_millis(1));
}

fn start(s: &mut Desktop, args: Args) {
    let cancel = Arc::new(AtomicBool::new(false));
    let signal = cancel.clone();
    let scope = s.scope;
    let request = args.clone();
    let thread = std::thread::Builder::new()
        .name("timeline-read".into())
        .spawn(move || {
            let (_, result) = crate::guarded_read(
                scope,
                || crate::runtime::probe(&signal),
                || {
                    // What a search is for follows its arguments.
                    let searches = request.iter().any(|a| a == "--query-stdin");
                    let (args, words) = request.split_at(request.len() - usize::from(searches));
                    let input = words
                        .first()
                        .map(|words| serde_json::json!({ "query": words }).to_string());
                    let input = input.as_deref();
                    let mut docs = match input {
                        _ if scope == Route::Restored => {
                            crate::runtime::restored_read(args, input, &signal)?
                        }
                        Some(input) => crate::runtime::read_query(args, input, &signal)?,
                        None => crate::runtime::read(args, &signal)?,
                    };
                    if docs.len() != 1 {
                        return Err("invalid_response".into());
                    }
                    Ok(crate::Documents::from([("reply", docs.remove(0))]))
                },
            )?;
            Ok(result.ok().and_then(|mut docs| docs.remove("reply")))
        });
    let state = &mut s.workspace.timeline_reads;
    match thread {
        Ok(thread) => {
            state.worker = Some(Worker {
                args,
                cancel,
                thread: Some(thread),
            })
        }
        Err(_) => {
            state.known.insert(args, Known::Failed);
        }
    }
}

fn accept(s: &mut Desktop, args: Args, doc: Option<Value>) {
    let list = &s.docs["timeline"];
    let same =
        |doc: &Value| doc["archived"] == list["archived"] && doc["backup_id"] == list["backup_id"];
    let known = match doc {
        Some(doc) if valid(&doc, &args) && same(&doc) => Known::Ready(doc),
        Some(doc) if moved(&doc, &args) => Known::Stale,
        _ => Known::Failed,
    };
    let state = &mut s.workspace.timeline_reads;
    if args.iter().any(|a| a == "--check-snapshot") {
        state.newer |= matches!(known, Known::Ready(d) if d["has_new_evidence"] == true || d["expired"] == true);
    } else {
        state.known.insert(args, known);
    }
}

pub(crate) fn poll(s: &mut Desktop, now: f64, tx: &mut Tx) -> bool {
    if s.reader.is_none()
        || s.closed
        || s.in_setup
        || s.nav.current() != crate::Section::Workspace
        || !(s.workspace.timeline || reading::shown(s))
        || !matches!(s.scope, Route::Ready | Route::Restored)
    {
        s.workspace.timeline_reads = State::default();
        return false;
    }
    let Some(current) = stamp(s) else {
        // The page is loading. Its new snapshot makes earlier replies stale.
        return false;
    };
    if s.workspace.timeline_reads.stamp != current {
        s.workspace.timeline_reads = State {
            stamp: current,
            next_check: now + CHECK_SECONDS,
            ..Default::default()
        };
    }
    let mut changed = false;
    if let Some(mut worker) = s.workspace.timeline_reads.worker.take() {
        if !worker.thread.as_ref().is_some_and(JoinHandle::is_finished) {
            s.workspace.timeline_reads.worker = Some(worker);
            tx.wake_after(Duration::from_millis(40));
            return false;
        }
        match worker.thread.take().unwrap().join() {
            Ok(Err(hold)) => {
                s.block_profile(s.generation, hold);
                return true;
            }
            result => {
                let doc = result.ok().and_then(Result::ok).flatten();
                accept(s, std::mem::take(&mut worker.args), doc)
            }
        }
        changed = true;
    }
    if let Some(args) = s.workspace.timeline_reads.queue.pop_front() {
        start(s, args);
        tx.wake_after(Duration::from_millis(40));
        return changed;
    }
    let state = &mut s.workspace.timeline_reads;
    if !state.newer {
        if now >= state.next_check {
            state.next_check = now + CHECK_SECONDS;
            let (id, snapshot) = state.stamp.clone();
            start(
                s,
                [
                    "timeline",
                    "--session-ref",
                    &id,
                    "--check-snapshot",
                    &snapshot,
                ]
                .map(str::to_owned)
                .into(),
            );
            tx.wake_after(Duration::from_millis(40));
        } else {
            tx.wake_after(Duration::from_secs_f64(state.next_check - now));
        }
    }
    changed
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn live() -> Desktop {
        let mut s = Desktop::default();
        s.nav.go(crate::Section::Workspace);
        s.scope = Route::Ready;
        s.filters.session = Some("chat".into());
        s.workspace.open_timeline(None);
        let (wake, _rx) = std::sync::mpsc::sync_channel(1);
        s.reader = Some(crate::Reader {
            wake,
            next: Default::default(),
        });
        s.docs.insert("timeline", json!({"schema_version":1,"mode":"list","projection_version":2,"session_ref":"chat","snapshot":"one","items":[],"groups":[]}));
        s
    }
    fn detail(snapshot: &str) -> Value {
        json!({"schema_version":1,"projection_version":2,"mode":"activity","session_ref":"chat","snapshot":snapshot,"activity":{"activity_id":"a"},"checks":[],"content":{}})
    }

    #[test]
    fn a_read_is_asked_for_once_and_an_unusable_reply_can_be_retried() {
        let mut s = live();
        let mut tx = Tx::default();
        let args = args(&s, &["--activity-id", "a"]).unwrap();
        assert!(matches!(reply(&s, &args), Reply::Idle));
        want(&mut s, args.clone(), false, &mut tx);
        want(&mut s, args.clone(), false, &mut tx);
        assert_eq!(s.workspace.timeline_reads.queue.len(), 1);
        assert!(matches!(reply(&s, &args), Reply::Loading));
        s.workspace.timeline_reads.queue.clear();
        accept(&mut s, args.clone(), Some(detail("other")));
        assert!(matches!(reply(&s, &args), Reply::Stale));
        accept(&mut s, args.clone(), None);
        assert!(matches!(reply(&s, &args), Reply::Failed));
        want(&mut s, args.clone(), false, &mut tx);
        assert!(s.workspace.timeline_reads.queue.is_empty());
        want(&mut s, args.clone(), true, &mut tx);
        assert!(matches!(reply(&s, &args), Reply::Loading));
        accept(&mut s, args.clone(), Some(detail("one")));
        assert!(matches!(reply(&s, &args), Reply::Ready(_)));
    }

    #[test]
    fn the_newest_read_goes_first_and_a_search_before_all() {
        let mut s = live();
        let mut tx = Tx::default();
        let mut ask = |s: &mut Desktop, extra: &[&str]| {
            let args = args(s, extra).unwrap();
            want(s, args, false, &mut tx);
        };
        ask(&mut s, &["--activity-id", "a", "--bodies"]);
        ask(&mut s, &["--from-end", "--query-stdin", "words"]);
        ask(&mut s, &["--activity-id", "b", "--bodies"]);
        let queue = &s.workspace.timeline_reads.queue;
        let order: Vec<_> = queue.iter().map(|args| args[6].as_str()).collect();
        assert_eq!(order, ["--query-stdin", "b", "a"]);
    }

    #[test]
    fn a_new_snapshot_forgets_replies_and_an_archive_mismatch_is_refused() {
        let mut s = live();
        let mut tx = Tx::default();
        let first = args(&s, &["--activity-id", "a"]).unwrap();
        want(&mut s, first.clone(), false, &mut tx);
        s.workspace.timeline_reads.queue.clear();
        let mut archived = detail("one");
        archived["archived"] = true.into();
        accept(&mut s, first.clone(), Some(archived));
        assert!(matches!(reply(&s, &first), Reply::Failed));
        accept(&mut s, first.clone(), Some(detail("one")));
        s.docs.get_mut("timeline").unwrap()["snapshot"] = "two".into();
        assert!(matches!(reply(&s, &first), Reply::Idle));
        let second = args(&s, &["--activity-id", "a"]).unwrap();
        want(&mut s, second, false, &mut tx);
        assert!(s.workspace.timeline_reads.known.is_empty());
    }

    #[test]
    fn newer_activity_is_announced_only_for_the_snapshot_on_screen() {
        let mut s = live();
        let check = |snapshot: &str| -> Args {
            [
                "timeline",
                "--session-ref",
                "chat",
                "--check-snapshot",
                snapshot,
            ]
            .map(str::to_owned)
            .into()
        };
        let doc = json!({"schema_version":1,"projection_version":1,"mode":"snapshot","session_ref":"chat","snapshot":"one","valid":true,"expired":false,"has_new_evidence":true});
        accept(&mut s, check("two"), Some(doc.clone()));
        assert!(!s.workspace.timeline_reads.newer);
        accept(&mut s, check("one"), Some(doc));
        assert!(s.workspace.timeline_reads.newer);
    }
}
