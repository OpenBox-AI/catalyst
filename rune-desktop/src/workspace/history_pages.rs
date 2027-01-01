//! Backward reads extend one recorded snapshot. The host accepts only the latest
//! generation. A failed read leaves the existing document available for retry.
use super::*;
use crate::data::Documents;

#[derive(Default)]
pub(super) struct History {
    pending: Option<u64>,
    used: HashSet<String>,
    failed: bool,
    /// A long page was refused, so the same one is asked for as a short one.
    again: bool,
}

fn opaque(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= 4096
        && value
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_'))
}
pub(super) fn previous(doc: &Value) -> Option<&str> {
    doc["page"]["previous_cursor"]
        .as_str()
        .filter(|s| opaque(s))
}

fn current_request(s: &Desktop) -> bool {
    let Some(doc) = s.docs.get("timeline") else {
        return false;
    };
    s.workspace.history.pending == Some(s.generation)
        && s.nav.current() == crate::Section::Workspace
        && !s.in_setup
        && Some(reference(doc)) == s.filters.session.as_deref()
        && s.filters.timeline_snapshot.as_deref() == doc["snapshot"].as_str()
        && s.filters.timeline_cursor.as_deref() == previous(doc)
        && s.filters.timeline_cursor.is_some()
}

pub fn preparing_history(s: &mut Desktop) -> bool {
    if current_request(s) {
        return true;
    }
    s.workspace.history = History::default();
    s.filters.timeline_snapshot = None;
    s.filters.timeline_cursor = None;
    false
}

/// Whether the timeline on screen is its first page alone.
pub(crate) fn first_history_page(s: &Desktop) -> bool {
    let history = &s.workspace.history;
    history.pending.is_none() && history.used.is_empty()
}
/// Whether the page read under way belongs to a timeline already on screen.
pub(crate) fn joining_history(s: &Desktop) -> bool {
    s.workspace.history.pending.is_some() || super::timeline_filters::reading(s)
}
/// Whether a document of one chat is about the chat that is open now.
pub(crate) fn describes(s: &Desktop, name: &str, doc: &Value) -> bool {
    Some(reference(doc)) == s.filters.session.as_deref() && (name != "timeline" || first_page(doc))
}
fn first_page(doc: &Value) -> bool {
    valid_list(doc) && doc["page"]["next_cursor"] == "" && array(&doc["items"]).len() <= 25
}

/// Whether an older page is being read, and whether the last read failed.
pub(super) fn progress(s: &Desktop) -> (bool, bool) {
    let history = &s.workspace.history;
    (history.pending.is_some(), history.failed)
}

/// Asks again for a page that was refused for its length.
pub(crate) fn ask_shorter(s: &mut Desktop) {
    if std::mem::take(&mut s.workspace.history.again) {
        load_older(s)
    }
}

pub(crate) fn load_older(s: &mut Desktop) {
    if s.loading || s.in_setup || s.nav.current() != crate::Section::Workspace {
        return;
    }
    let Some(doc) = s.docs.get("timeline") else {
        return;
    };
    let Some(cursor) = previous(doc) else { return };
    if Some(reference(doc)) != s.filters.session.as_deref()
        || !opaque(field(doc, "snapshot"))
        || s.workspace.history.used.contains(cursor)
    {
        return;
    }
    s.filters.timeline_snapshot = Some(field(doc, "snapshot").into());
    s.filters.timeline_cursor = Some(cursor.into());
    // A recording holds the pages it was made with.
    s.filters.short_pages |= s.reader.is_none();
    s.workspace.history.pending = Some(s.generation + 1);
    s.workspace.history.failed = false;
    s.refresh();
}

pub fn accept_history(
    s: &mut Desktop,
    result: Result<Documents, String>,
) -> Result<Documents, String> {
    let result = super::timeline_filters::merge(s, s.generation, result);
    if s.workspace.history.pending.is_none() {
        return result.map(|mut docs| {
            if s.nav.current() == crate::Section::Workspace
                && let Some(doc) = docs.get("timeline")
                && !describes(s, "timeline", doc)
            {
                docs.remove("timeline");
            }
            docs
        });
    }
    // An installed program from before long pages refuses to be asked for one.
    let refused = result.is_err() && !s.filters.short_pages;
    let current = current_request(s);
    let cursor = s.filters.timeline_cursor.take();
    s.filters.timeline_snapshot = None;
    let history = &mut s.workspace.history;
    history.pending = None;
    if !current {
        history.used.clear();
        return Err("stale_snapshot".into());
    }
    let merged = result
        .ok()
        .and_then(|mut docs| docs.remove("timeline"))
        .is_some_and(|older| {
            if previous(&older).is_some_and(|c| history.used.contains(c)) {
                return false;
            }
            s.docs
                .get_mut("timeline")
                .is_some_and(|shown| prepend(shown, older))
        });
    history.failed = !merged;
    history.again = refused;
    s.filters.short_pages |= refused;
    if merged && let Some(cursor) = cursor {
        history.used.insert(cursor);
    }
    Ok(std::mem::take(&mut s.docs))
}

// Itemless turns are valid. The CLI counts activities, not groups, in page.total.
fn valid_list(doc: &Value) -> bool {
    let page = &doc["page"];
    if doc["schema_version"] != 1
        || doc["projection_version"] != 2
        || doc["mode"] != "list"
        || !opaque(field(doc, "snapshot"))
        || reference(doc).is_empty()
        || DateTime::parse_from_rfc3339(field(doc, "recorded_as_of")).is_err()
        || !page["size"]
            .as_u64()
            .is_some_and(|n| (25..=500).contains(&n))
        || !page["total"].is_u64()
        || !page["next_cursor"]
            .as_str()
            .is_some_and(|v| v.is_empty() || opaque(v))
        || (page.get("previous_cursor").is_some() && previous(doc).is_none())
    {
        return false;
    }
    let (Some(items), Some(groups)) = (doc["items"].as_array(), doc["groups"].as_array()) else {
        return false;
    };
    // SessionActivityList resolves group members by ID. A late record can
    // belong to an earlier turn without moving in the chronological item list.
    let mut ids: HashSet<_> = items.iter().map(|row| field(row, "activity_id")).collect();
    if ids.len() != items.len() || ids.contains("") {
        return false;
    }
    for (index, group) in groups.iter().enumerate() {
        if !group["continued_before"].is_boolean()
            || !group["continued_after"].is_boolean()
            || (group["continued_before"] == true && (index != 0 || previous(doc).is_none()))
            || (group["continued_after"] == true
                && (index + 1 != groups.len() || page["next_cursor"] == ""))
        {
            return false;
        }
        match field(group, "kind") {
            "marker" if group["continued_before"] == false && group["continued_after"] == false => {
            }
            "turn"
                if group["entries"].is_array()
                    && group["prompt"].is_object()
                    && group["summary"].is_object() => {}
            _ => return false,
        }
        let Some(activities) = group["activity_ids"].as_array() else {
            return false;
        };
        for activity in activities {
            let Some(id) = activity.as_str() else {
                return false;
            };
            if !ids.remove(id) {
                return false;
            }
        }
    }
    ids.is_empty()
}

fn compatible(above: &Value, below: &Value) -> bool {
    if above["continued_after"] != below["continued_before"] {
        return false;
    }
    if above["continued_after"] == false {
        return true;
    }
    above["kind"] == "turn"
        && below["kind"] == "turn"
        && [
            "thread_id",
            "turn_id",
            "prompt",
            "goal",
            "model",
            "summary",
            "entries",
            "omitted_messages",
        ]
        .iter()
        .all(|key| above[*key] == below[*key])
}

fn prepend(shown: &mut Value, mut older: Value) -> bool {
    if !valid_list(shown)
        || !valid_list(&older)
        || [
            "session_ref",
            "snapshot",
            "recorded_as_of",
            "archived",
            "backup_id",
        ]
        .iter()
        .any(|key| shown[*key] != older[*key])
        || shown["page"]["total"] != older["page"]["total"]
        || shown["page"]["next_cursor"] != ""
        || older["page"]["next_cursor"] == ""
        || previous(shown).is_none()
        || previous(shown) == previous(&older)
        || array(&older["items"]).len() as u64 > older["page"]["size"].as_u64().unwrap_or(25)
    {
        return false;
    }
    let mut seen = HashSet::new();
    if array(&older["items"])
        .iter()
        .chain(array(&shown["items"]))
        .any(|row| !seen.insert(field(row, "activity_id")))
    {
        return false;
    }
    let total = shown["page"]["total"].as_u64().unwrap();
    if seen.len() as u64 > total || (previous(&older).is_none() && seen.len() as u64 != total) {
        return false;
    }
    let (Some(above), Some(below)) = (
        array(&older["groups"]).last(),
        array(&shown["groups"]).first(),
    ) else {
        return false;
    };
    if !compatible(above, below) {
        return false;
    }
    let join = above["continued_after"] == true;
    // Preflight both pages before moving any data from the live view.
    let mut groups = older["groups"].take();
    let top = groups.as_array_mut().unwrap();
    let bottom = shown["groups"].as_array_mut().unwrap();
    if join {
        let above = top.last_mut().unwrap();
        let mut below = bottom.remove(0);
        above["continued_after"] = below["continued_after"].take();
        above["activity_ids"]
            .as_array_mut()
            .unwrap()
            .append(below["activity_ids"].as_array_mut().unwrap());
    }
    top.append(bottom);
    shown["groups"] = groups;
    let mut items = older["items"].take();
    items
        .as_array_mut()
        .unwrap()
        .append(shown["items"].as_array_mut().unwrap());
    shown["items"] = items;
    if let Some(cursor) = previous(&older) {
        shown["page"]["previous_cursor"] = cursor.into();
    } else {
        shown["page"]
            .as_object_mut()
            .unwrap()
            .remove("previous_cursor");
    }
    true
}

pub(super) fn missing(s: &Desktop, p: Palette, k: &Kit, loading: &str) -> El {
    if s.loading {
        return label(loading, 14., 400., p.muted);
    }
    col()
        .gap(8.)
        .items_start()
        .child(label("Couldn’t load the timeline.", 14., 400., p.muted).role("alert"))
        .child(
            crate::theme::secondary_button(k, "Refresh", |b| b.on_press(Desktop::refresh))
                .key("refresh-history")
                .press_on_return(),
        )
}

#[cfg(test)]
#[path = "history_pages_tests.rs"]
mod tests;
