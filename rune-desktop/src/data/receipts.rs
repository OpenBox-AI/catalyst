//! Work receipts use their own sequence, independent of the Costs date range.
use super::{Documents, Query, finops, request};
use crate::startup::Route;
use serde_json::{Value, json};
use std::{
    collections::HashSet,
    sync::atomic::{AtomicBool, Ordering},
};

const PAGE: usize = 50;
const MAX_TASKS: usize = 500;

fn query(name: &'static str, kind: &'static str, input: Value) -> Query {
    let mut q = finops(kind, Some(input));
    q.name = name;
    q
}

pub(crate) fn session_receipts(session: &str, task: Option<(&str, u64)>) -> Vec<Query> {
    if let Some((id, sequence)) = task {
        let input = |limit| json!({"work_item_id":id,"snapshot_sequence":sequence,"limit":limit});
        vec![
            query("session_task_item", "items", input(1)),
            query("session_task", "receipt", input(20)),
        ]
    } else {
        vec![
            request("session_status", &["finops", "status"]),
            query(
                "session_receipt",
                "receipt",
                json!({"session_ref":session,"limit":20}),
            ),
        ]
    }
}

fn envelope(q: &Query, values: Vec<Value>) -> Result<Value, String> {
    let [doc]: [Value; 1] = values.try_into().map_err(|_| "invalid_document")?;
    let data = &doc["data"];
    if doc["schema_version"] != 1
        || doc["finops_version"] != 1
        || doc["kind"] != q.args[1]
        || data["version"] != 1
        || !data["sequence"].is_u64()
    {
        return Err("incompatible_version".into());
    }
    if let Some(raw) = &q.input {
        let input: Value = serde_json::from_str(raw).map_err(|_| "invalid_range")?;
        if input
            .get("snapshot_sequence")
            .is_some_and(|seq| seq != &data["sequence"])
            || data
                .get("session_ref")
                .is_some_and(|session| session != &input["session_ref"])
        {
            return Err("stale_snapshot".into());
        }
        if let Some(id) = input.get("work_item_id") {
            let returned = if q.name == "session_task_item" {
                let [row] = data["items"]
                    .as_array()
                    .ok_or("invalid_document")?
                    .as_slice()
                else {
                    return Err("task_unavailable".into());
                };
                &row["id"]
            } else {
                &data["item"]["id"]
            };
            if returned != id {
                return Err("task_unavailable".into());
            }
        }
    }
    if doc["kind"] == "receipt"
        && (!data["summary"].is_object()
            || data["summary"]["sequence"] != data["sequence"]
            || data["units"]
                .as_array()
                .is_none_or(|units| units.len() > 20))
    {
        return Err("invalid_document".into());
    }
    Ok(doc)
}

fn pages(
    session: &str,
    sequence: u64,
    read: &impl Fn(&Query) -> Result<Value, String>,
) -> Result<Value, String> {
    let mut first: Option<Value> = None;
    let mut rows = Vec::new();
    let mut seen = HashSet::new();
    loop {
        let q = query(
            "session_items",
            "items",
            json!({"session_ref":session,"snapshot_sequence":sequence,"limit":PAGE,"offset":rows.len()}),
        );
        let mut page = read(&q)?;
        let total = page["data"]["total"].as_u64().ok_or("invalid_document")?;
        let items = page["data"]["items"]
            .as_array_mut()
            .ok_or("invalid_document")?;
        if first
            .as_ref()
            .is_some_and(|doc| doc["data"]["total"] != total)
            || items.len() as u64 != total.saturating_sub(rows.len() as u64).min(PAGE as u64)
        {
            return Err("stale_snapshot".into());
        }
        for item in items.iter() {
            let id = item["id"]
                .as_str()
                .filter(|id| !id.trim().is_empty())
                .ok_or("invalid_document")?;
            if !seen.insert(id.to_owned()) {
                return Err("stale_snapshot".into());
            }
        }
        rows.append(items);
        let merged = first.get_or_insert(page);
        if rows.len() == MAX_TASKS || rows.len() as u64 == total {
            merged["data"]["items"] = Value::Array(rows);
            return Ok(first.unwrap());
        }
    }
}

pub(super) fn collect(
    queries: Vec<Query>,
    scope: Route,
    cancel: &AtomicBool,
    read: impl Fn(&Query) -> Result<Vec<Value>, String>,
) -> Result<Documents, String> {
    let [first, receipt] = queries.as_slice() else {
        return Err("invalid_request".into());
    };
    let check = || {
        if cancel.load(Ordering::Acquire) {
            Err("cancelled")
        } else {
            Ok(())
        }
    };
    let fetch = |q: &Query| {
        check()?;
        let values = read(q);
        check()?;
        envelope(q, values?)
    };
    let mut docs = Documents::new();
    docs.insert(first.name, fetch(first)?);
    docs.insert(receipt.name, fetch(receipt)?);
    let key = if first.name == "session_status" {
        let input: Value = serde_json::from_str(receipt.input.as_deref().ok_or("invalid_request")?)
            .map_err(|_| "invalid_request")?;
        let session = input["session_ref"].as_str().ok_or("invalid_request")?;
        let sequence = docs[receipt.name]["data"]["sequence"]
            .as_u64()
            .ok_or("invalid_document")?;
        docs.insert("session_items", pages(session, sequence, &fetch)?);
        "session_items"
    } else {
        first.name
    };
    if scope == Route::Ready {
        let mut outcomes = json!({});
        for row in docs[key]["data"]["items"]
            .as_array()
            .ok_or("invalid_document")?
        {
            let id = row["id"].as_str().ok_or("invalid_document")?;
            let q = request("session_outcome", &["finops", "outcome", "--work-item", id]);
            if let Ok(doc) = fetch(&q)
                && doc["data"]["work_item_id"] == id
            {
                outcomes[id] = doc;
            }
            check()?;
        }
        docs.insert("session_outcomes", outcomes);
    }
    Ok(docs)
}

#[cfg(test)]
mod tests;
