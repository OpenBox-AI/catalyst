//! Saved copies: reading, saving and deleting them. A display path is never a
//! file handle. The fixture preview only modifies an in-memory list.
use crate::{Desktop, Section, startup::Route};
use serde_json::{Value, json};
use std::{
    collections::HashSet,
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
    },
    thread::JoinHandle,
    time::Duration,
};
#[cfg(test)]
mod live_tests;
#[cfg(test)]
mod tests;

const READ_ERROR: &str = "Saved copies are unavailable right now. Try again.";
const INVALID: &str = "Catalyst couldn’t read this saved copy.";
pub(crate) const MISMATCH: &str = "Catalyst couldn’t confirm it was saved. Try again.";
const KEPT: &str = "Catalyst couldn’t confirm the copy was deleted. Try again.";
pub(crate) const SAVE: &str = "evidence-save";
const DELETE: &str = "evidence-delete";

/// The room left for saved copies, as last read for one chat.
struct Room {
    session: String,
    used: u64,
    budget: u64,
}

#[derive(Default)]
pub(crate) struct State {
    pub(crate) selected: Option<Value>,
    pub(crate) confirming: Option<String>,
    pub(crate) error: Option<String>,
    pub(crate) busy: bool,
    catalog: Option<Value>,
    read: Option<Read>,
    pub(crate) saved: Option<Value>,
    pub(crate) save_error: Option<String>,
    room: Option<Room>,
    #[cfg(any(test, feature = "fixture-preview"))]
    copies: Vec<CopyRecord>,
    #[cfg(any(test, feature = "fixture-preview"))]
    serial: u64,
}

#[cfg(any(test, feature = "fixture-preview"))]
struct CopyRecord {
    index: usize,
    item: Value,
}

struct Read {
    cancel: Arc<AtomicBool>,
    worker: Option<JoinHandle<Result<Option<Value>, Route>>>,
    id: Option<String>,
    generation: u64,
}
impl Drop for Read {
    fn drop(&mut self) {
        self.cancel.store(true, Ordering::Release);
        if let Some(thread) = self.worker.take() {
            let _ = thread.join();
        }
    }
}

fn hex(v: &str) -> bool {
    v.bytes()
        .all(|b| b.is_ascii_digit() || matches!(b, b'a'..=b'f'))
}
fn scope(session: &str) -> bool {
    session
        .strip_prefix("sref1_")
        .is_some_and(|digest| digest.len() == 64 && hex(digest))
}
fn owner(id: &str) -> Option<String> {
    let (digest, counter) = id.strip_prefix("ar1_")?.split_once('_')?;
    (digest.len() == 64 && counter.len() == 48 && hex(digest) && hex(counter))
        .then(|| format!("sref1_{digest}"))
}
pub(crate) fn valid_request(verb: &str, input: Option<&str>) -> bool {
    let Some(text) = input.filter(|s| s.len() <= 1024) else {
        return false;
    };
    // Keep duplicate or unexpected fields out of the reader's stdin contract.
    #[derive(serde::Deserialize)]
    #[serde(deny_unknown_fields)]
    struct List {
        #[serde(default)]
        session_ref: String,
    }
    #[derive(serde::Deserialize)]
    #[serde(deny_unknown_fields)]
    struct Show {
        session_ref: String,
        id: String,
    }
    if !text.trim_start().starts_with('{') {
        return false;
    }
    match verb {
        "list" => serde_json::from_str::<List>(text)
            .is_ok_and(|v| v.session_ref.is_empty() || scope(&v.session_ref)),
        "show" => serde_json::from_str::<Show>(text).is_ok_and(|v| {
            scope(&v.session_ref) && owner(&v.id).as_deref() == Some(v.session_ref.as_str())
        }),
        _ => false,
    }
}

fn bounded(v: &Value, n: usize) -> bool {
    v.as_str().is_some_and(|v| !v.is_empty() && v.len() <= n)
}
fn integer(v: &Value) -> bool {
    v.as_u64().is_some_and(|n| n <= 9_007_199_254_740_991)
}
fn valid_item(item: &Value) -> bool {
    let Some(session) = item["session_ref"].as_str().filter(|v| scope(v)) else {
        return false;
    };
    item["id"].as_str().and_then(owner).as_deref() == Some(session)
        && bounded(&item["source_id"], 256)
        && matches!(
            item["source_kind"].as_str(),
            Some("activity" | "finding" | "test_run")
        )
        && matches!(
            item["completeness"].as_str(),
            Some("complete" | "partial" | "unavailable")
        )
        && bounded(&item["saved_at"], 64)
        && chrono::DateTime::parse_from_rfc3339(item["saved_at"].as_str().unwrap()).is_ok()
}
fn valid_list(doc: &Value, session: &str) -> bool {
    if doc["schema_version"] != 1
        || doc["mode"] != "list"
        || doc["session_ref"] != session
        || (!session.is_empty() && !scope(session))
        || !integer(&doc["budget_bytes"])
        || doc["budget_bytes"] == 0
        || !integer(&doc["used_bytes"])
    {
        return false;
    }
    let (Some(items), Some(damaged)) = (doc["items"].as_array(), doc["unavailable"].as_array())
    else {
        return false;
    };
    let mut ids = HashSet::new();
    items.len() <= 4096
        && damaged.len() <= 4096
        && items.iter().all(|v| {
            valid_item(v)
                && integer(&v["bytes"])
                && (session.is_empty() || v["session_ref"] == session)
                && ids.insert(v["id"].as_str().unwrap())
        })
        && damaged.iter().all(|v| {
            v["id"].as_str().is_some_and(|id| {
                owner(id).is_some_and(|s| session.is_empty() || s == session) && ids.insert(id)
            }) && bounded(&v["reason"], 512)
                && integer(&v["bytes"])
        })
}
fn valid_bundle(doc: &Value, mode: &str, session: &str) -> bool {
    let b = &doc["bundle"];
    doc["schema_version"] == 1
        && doc["mode"] == mode
        && doc["session_ref"] == session
        && b["schema_version"] == 1
        && b["session_ref"] == session
        && valid_item(b)
        && b.get("data").is_some()
        && b["missing_parts"].as_array().is_some_and(|parts| {
            parts.len() <= 128
                && parts.iter().all(|v| bounded(v, 512))
                && (b["completeness"] != "complete" || parts.is_empty())
        })
}

fn privacy(s: &Desktop) -> bool {
    !s.closed
        && !s.in_setup
        && s.nav.current() == Section::Settings
        && s.settings_tab == "privacy"
        && s.scope == Route::Ready
}
pub(crate) fn available(s: &Desktop) -> bool {
    privacy(s)
        && s.docs
            .get("status")
            .is_some_and(|status| status["retention"]["preservation_available"] == true)
}
pub(crate) fn leave(s: &mut Desktop) {
    s.archive.read = None;
    s.archive.busy = false;
    s.archive.error = None;
    s.archive.selected = None;
    s.archive.catalog = None;
    s.archive.confirming = None;
}
pub(crate) fn clear_message(s: &mut Desktop) {
    s.archive.saved = None;
    s.archive.save_error = None;
}
pub(crate) fn list(s: &Desktop) -> Option<Value> {
    if !available(s) {
        return None;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if s.reader.is_none() {
        return listing(s);
    }
    s.archive.catalog.clone()
}

#[cfg(any(test, feature = "fixture-preview"))]
fn listing(s: &Desktop) -> Option<Value> {
    let mut doc = s.preview.as_ref()?.evidence["list"].clone();
    if !valid_list(&doc, "") {
        return None;
    }
    let mut used = doc["used_bytes"].as_u64()?;
    for c in &s.archive.copies {
        used = used.checked_add(c.item["bytes"].as_u64()?)?;
        doc["items"].as_array_mut()?.push(c.item.clone());
    }
    doc["used_bytes"] = used.into();
    valid_list(&doc, "").then_some(doc)
}

fn read(s: &mut Desktop, id: Option<String>) {
    if s.archive.busy || !available(s) || s.reader.is_none() {
        return;
    }
    let (verb, payload) = if let Some(id) = id.as_deref() {
        let Some(session) = owner(id) else { return };
        ("show", json!({"id":id,"session_ref":session}))
    } else {
        ("list", json!({}))
    };
    let cancel = Arc::new(AtomicBool::new(false));
    let signal = cancel.clone();
    let worker = std::thread::Builder::new()
        .name("saved-copy-read".into())
        .spawn(move || {
            let (_, result) = crate::guarded_read(
                Route::Ready,
                || crate::runtime::probe(&signal),
                || {
                    let docs = crate::runtime::read_query(
                        &["evidence".into(), verb.into()],
                        &payload.to_string(),
                        &signal,
                    )?;
                    if docs.len() != 1 {
                        return Err("invalid_response".into());
                    }
                    Ok(crate::Documents::from([(
                        "archive",
                        docs.into_iter().next().unwrap(),
                    )]))
                },
            )?;
            Ok(result.ok().and_then(|mut docs| docs.remove("archive")))
        });
    match worker {
        Ok(worker) => {
            s.archive.busy = true;
            s.archive.error = None;
            s.archive.read = Some(Read {
                cancel,
                worker: Some(worker),
                id,
                generation: s.generation,
            });
        }
        Err(_) => s.archive.error = Some(READ_ERROR.into()),
    }
}
pub(crate) fn retry(s: &mut Desktop) {
    read(s, None)
}
pub(crate) fn poll(s: &mut Desktop, tx: &mut rune::Tx) -> bool {
    if !available(s) {
        if s.archive.busy
            || s.archive.selected.is_some()
            || s.archive.confirming.is_some()
            || s.archive.catalog.is_some()
        {
            leave(s)
        }
        return false;
    }
    if s.reader.is_none() {
        return false;
    }
    let Some(job) = s.archive.read.as_ref() else {
        if s.archive.catalog.is_none() && s.archive.error.is_none() && !s.loading {
            retry(s);
            tx.wake_after(Duration::from_millis(40));
            return true;
        }
        return false;
    };
    if job.generation != s.generation {
        leave(s);
        return true;
    }
    if !job.worker.as_ref().is_some_and(JoinHandle::is_finished) {
        tx.wake_after(Duration::from_millis(40));
        return false;
    }
    let mut job = s.archive.read.take().unwrap();
    s.archive.busy = false;
    let doc = match job.worker.take().unwrap().join() {
        Ok(Ok(Some(doc))) => doc,
        Ok(Err(hold)) => {
            s.block_profile(s.generation, hold);
            return true;
        }
        _ => {
            s.archive.error = Some(READ_ERROR.into());
            return true;
        }
    };
    match job.id.as_deref() {
        Some(id) => accept_show(s, &doc, id),
        None if valid_list(&doc, "") => s.archive.catalog = Some(doc),
        None => s.archive.error = Some(READ_ERROR.into()),
    }
    true
}
fn accept_show(s: &mut Desktop, doc: &Value, id: &str) {
    if owner(id).is_some_and(|session| valid_bundle(doc, "show", &session))
        && doc["bundle"]["id"] == id
    {
        s.archive.selected = Some(doc["bundle"].clone())
    } else {
        s.archive.error = Some(INVALID.into())
    }
}
pub(crate) fn show(s: &mut Desktop, id: &str) {
    if s.archive.busy
        || s.archive.confirming.is_some()
        || !list(s).is_some_and(|v| {
            v["items"]
                .as_array()
                .is_some_and(|items| items.iter().any(|v| v["id"] == id))
        })
    {
        return;
    }
    s.archive.selected = None;
    s.archive.error = None;
    #[cfg(any(test, feature = "fixture-preview"))]
    if s.reader.is_none() {
        if let Some(t) = trace(s, id) {
            let mut doc = t["show"].clone();
            doc["bundle"] = t["preserve"]["bundle"].clone();
            doc["bundle"]["id"] = json!(id);
            accept_show(s, &doc, id);
        } else {
            s.archive.error = Some(INVALID.into())
        }
        return;
    }
    read(s, Some(id.into()))
}
pub(crate) fn display(_s: &Desktop, bundle: &Value) -> String {
    #[cfg(any(test, feature = "fixture-preview"))]
    if let Some(id) = bundle["id"].as_str()
        && let Some(t) = trace(_s, id)
        && let Some(raw) = t["display"].as_str()
        && serde_json::from_str::<Value>(raw).ok().as_ref() == Some(&bundle["data"])
    {
        return raw.to_owned();
    }
    format!("{:#}", bundle["data"])
}

#[cfg(any(test, feature = "fixture-preview"))]
fn trace<'a>(s: &'a Desktop, id: &str) -> Option<&'a Value> {
    if s.reader.is_some() {
        return None;
    }
    let copy = s.archive.copies.iter().find(|v| v.item["id"] == id)?;
    let t = s.preview.as_ref()?.evidence["traces"].get(copy.index)?;
    (t["session_ref"] == copy.item["session_ref"] && t["activity_id"] == copy.item["source_id"])
        .then_some(t)
}
pub(crate) fn can_delete(s: &Desktop, id: &str) -> bool {
    if s.can_change() {
        return available(s) && owner(id).is_some() && !s.changes.busy(DELETE);
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    return available(s)
        && trace(s, id).is_some_and(|t| {
            let deletion = &t["delete"];
            deletion["schema_version"] == 1
                && deletion["mode"] == "delete"
                && deletion["deleted"] == true
                && deletion["id"] == t["item"]["id"]
                && deletion["session_ref"] == t["session_ref"]
                && owner(id).is_some_and(|scope| scope == t["session_ref"])
        });
    #[cfg(not(any(test, feature = "fixture-preview")))]
    {
        let _ = (s, id);
        false
    }
}
fn send_delete(s: &mut Desktop, id: &str) {
    let Some(session) = owner(id) else { return };
    let id = id.to_owned();
    s.archive.busy = true;
    s.archive.error = None;
    let input = json!({"session_ref":session,"id":id});
    s.change(
        DELETE,
        &["evidence", "delete"],
        Some(input),
        move |s, answer| {
            s.archive.busy = false;
            match answer {
                Ok(doc)
                    if doc["mode"] == "delete"
                        && doc["session_ref"] == session.as_str()
                        && doc["id"] == id.as_str()
                        && doc["deleted"] == true =>
                {
                    let archive = &mut s.archive;
                    if let Some(doc) = &mut archive.catalog {
                        for list in ["items", "unavailable"] {
                            if let Some(rows) = doc[list].as_array_mut() {
                                rows.retain(|row| row["id"] != id.as_str())
                            }
                        }
                    }
                    if archive.confirming.as_deref() == Some(&id) {
                        archive.confirming = None;
                    }
                    if archive
                        .selected
                        .as_ref()
                        .is_some_and(|b| b["id"] == id.as_str())
                    {
                        archive.selected = None;
                    }
                    retry(s);
                }
                _ if !available(s) => {}
                Ok(_) => s.archive.error = Some(KEPT.into()),
                Err(failure) => {
                    s.archive.error = Some(crate::changes::in_app_words(failure.text()));
                }
            }
        },
    );
}
pub(crate) fn delete(s: &mut Desktop, id: &str) {
    if s.can_change() {
        if !s.archive.busy && s.archive.confirming.as_deref() == Some(id) && can_delete(s, id) {
            send_delete(s, id)
        }
        return;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if !s.archive.busy && s.archive.confirming.as_deref() == Some(id) && can_delete(s, id) {
        s.archive.copies.retain(|c| c.item["id"] != id);
        if s.archive.selected.as_ref().is_some_and(|b| b["id"] == id) {
            s.archive.selected = None;
        }
        s.archive.error = None;
        s.archive.confirming = None;
    }
    #[cfg(not(any(test, feature = "fixture-preview")))]
    let _ = (s, id);
}

#[cfg(any(test, feature = "fixture-preview"))]
fn matches_copy(t: &Value, session: &str, snapshot: &str, id: &str, detail: &Value) -> bool {
    let preserve = &t["preserve"];
    let bundle = &preserve["bundle"];
    let item = &t["item"];
    t["session_ref"] == session
        && t["snapshot"] == snapshot
        && t["activity_id"] == id
        && detail["session_ref"] == session
        && detail["snapshot"] == snapshot
        && detail["activity"]["activity_id"] == id
        && valid_bundle(preserve, "preserve", session)
        && valid_item(item)
        && integer(&item["bytes"])
        && bundle["source_kind"] == "activity"
        && bundle["source_id"] == id
        && [
            "id",
            "session_ref",
            "source_kind",
            "source_id",
            "completeness",
            "saved_at",
        ]
        .iter()
        .all(|key| bundle[*key] == item[*key])
        && bundle["data"]["activity"]["content"] == detail["content"]
        && bundle["data"]["activity"]["activity"] == detail["activity"]
}

/// Reads how much room saved copies have, for the panel that offers to save.
pub(crate) fn measure(s: &mut Desktop, session: &str) {
    if !s.can_change() {
        return;
    }
    let session = session.to_owned();
    let mut query = crate::data::request("saved_copies", &["evidence", "list"]);
    query.input = Some(json!({"session_ref":session}).to_string());
    s.look(vec![query], move |s, docs| {
        let doc = docs.into_iter().next().flatten();
        match doc.filter(|doc| valid_list(doc, &session)) {
            Some(doc) => {
                s.archive.room = Some(Room {
                    session,
                    used: doc["used_bytes"].as_u64().unwrap_or_default(),
                    budget: doc["budget_bytes"].as_u64().unwrap_or_default(),
                });
            }
            None => {
                s.archive.room = None;
                s.archive.save_error = Some(READ_ERROR.into());
            }
        }
    });
}
fn send_save(s: &mut Desktop, session: &str, stamp: &str, id: &str) {
    let input = json!({"session_ref":session,"snapshot":stamp,"activity_id":id});
    let (session, stamp, id) = (session.to_owned(), stamp.to_owned(), id.to_owned());
    s.archive.save_error = None;
    s.change(
        SAVE,
        &["evidence", "preserve"],
        Some(input),
        move |s, answer| {
            // The answer is about the action that was open when it was sent.
            if crate::workspace::inspector::source(s, &session, &stamp, &id).is_none() {
                return;
            }
            match answer {
                Ok(doc)
                    if valid_bundle(&doc, "preserve", &session)
                        && doc["bundle"]["source_kind"] == "activity"
                        && doc["bundle"]["source_id"] == id.as_str() =>
                {
                    s.archive.saved = Some(doc["bundle"].clone());
                    measure(s, &session);
                }
                Ok(_) => s.archive.save_error = Some(MISMATCH.into()),
                Err(failure) => {
                    s.archive.save_error = Some(crate::changes::in_app_words(failure.text()));
                }
            }
        },
    );
}
pub(crate) fn preserve(s: &mut Desktop, session: &str, stamp: &str, id: &str) {
    if s.can_change() {
        if s.archive.saved.is_none()
            && storage(s).is_some()
            && crate::workspace::inspector::source(s, session, stamp, id).is_some()
        {
            send_save(s, session, stamp, id)
        }
    } else {
        #[cfg(any(test, feature = "fixture-preview"))]
        record(s, session, stamp, id);
    }
}

#[cfg(any(test, feature = "fixture-preview"))]
fn record(s: &mut Desktop, session: &str, stamp: &str, id: &str) {
    if s.reader.is_some()
        || s.in_setup
        || s.closed
        || s.scope != Route::Ready
        || s.nav.current() != Section::Workspace
        || s.archive.saved.is_some()
    {
        return;
    }
    let Some(detail) = crate::workspace::inspector::source(s, session, stamp, id) else {
        return;
    };
    let Some(doc) = listing(s) else { return };
    let Some(tape) = s.preview.as_ref().map(|p| &p.evidence) else {
        return;
    };
    let mut matches = tape["traces"]
        .as_array()
        .into_iter()
        .flatten()
        .enumerate()
        .filter(|(_, t)| matches_copy(t, session, stamp, id, detail));
    let Some((index, t)) = matches.next() else {
        s.archive.save_error = Some(MISMATCH.into());
        return;
    };
    if matches.next().is_some() {
        s.archive.save_error = Some(MISMATCH.into());
        return;
    }
    let mut item = t["item"].clone();
    let used = doc["used_bytes"].as_u64().unwrap_or_default();
    if used.saturating_add(item["bytes"].as_u64().unwrap_or_default())
        > doc["budget_bytes"].as_u64().unwrap_or_default()
        || s.archive.copies.len() >= 4096
    {
        s.archive.save_error = Some("evidence archive is full".into());
        return;
    }
    // Each browser preserve allocates another ID, including repeated copies
    // of the same action. Its session prefix and serialized size stay fixed.
    s.archive.serial += 1;
    item["id"] = json!(format!("ar1_{}_{:048x}", &session[6..], s.archive.serial));
    s.archive.saved = Some(
        json!({"completeness":item["completeness"],"missing_parts":t["preserve"]["bundle"]["missing_parts"]}),
    );
    s.archive.save_error = None;
    s.archive.copies.push(CopyRecord { index, item });
}

pub(crate) fn storage(s: &Desktop) -> Option<(u64, u64)> {
    if s.can_change() {
        let room = s.archive.room.as_ref()?;
        return (s.filters.session.as_deref() == Some(&room.session))
            .then_some((room.used, room.budget));
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if s.reader.is_none() {
        let doc = listing(s)?;
        return Some((doc["used_bytes"].as_u64()?, doc["budget_bytes"].as_u64()?));
    }
    None
}
