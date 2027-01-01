//! Reads the documents of a page side by side, and hands over each one as
//! soon as it can be used. Only what depends on another document waits for it.
use super::{Documents, Filters, Query, lists, receipts, request, rule_reads, same_archive, valid};
use crate::startup::Route;
use serde_json::{Value, json};
use std::{
    collections::VecDeque,
    panic::AssertUnwindSafe,
    sync::{
        atomic::{AtomicBool, Ordering},
        mpsc,
    },
};

/// Commands that run at once for one page.
const AT_ONCE: usize = 4;

pub struct Page {
    pub queries: Vec<Query>,
    /// Rules also reads those of the project its other documents name.
    pub rules: Option<Filters>,
    /// Documents the page has already and others depend on.
    pub known: Documents,
    pub scope: Route,
}

type Answer = Result<Vec<Value>, String>;

/// Drops what does not describe the same chat as the documents beside it.
/// They arrive in any order, so this is asked after each one.
pub fn settle(docs: &mut Documents) {
    let Some(detail) = docs.get("session_detail") else {
        return;
    };
    let listed = docs.get("sessions").is_none_or(|list| {
        ["sessions", "ancestors"]
            .iter()
            .flat_map(|key| list[key].as_array().into_iter().flatten())
            .filter(|row| row["session_ref"] == detail["session_ref"])
            .all(|row| {
                same_archive(row, detail)
                    && ["session_id", "tool", "project_root"]
                        .iter()
                        .all(|key| row[key] == detail[key])
            })
    });
    let recorded = docs
        .get("timeline")
        .is_none_or(|timeline| same_archive(detail, timeline));
    if !(listed && recorded) {
        docs.remove("session_detail");
    }
}

/// The figures a list or a receipt has to belong to, once they are known.
fn at_snapshot(q: &mut Query, docs: &Documents) -> Result<(), String> {
    let seq = docs.get("summary").ok_or("missing_snapshot")?["data"]["sequence"]
        .as_u64()
        .ok_or("missing_snapshot")?;
    let mut input: Value = serde_json::from_str(q.input.as_deref().ok_or("missing_range")?)
        .map_err(|_| "invalid_range")?;
    input["snapshot_sequence"] = json!(seq);
    q.input = Some(input.to_string());
    Ok(())
}
fn needs_summary(q: &Query) -> bool {
    matches!(q.name, "items" | "receipt" | "task_total")
}

/// Whether the page is still useful without this document.
fn optional(q: &Query, names: &[&str]) -> bool {
    matches!(
        q.name,
        "peers"
            | "session_detail"
            | "review"
            | "attention_other"
            | "attention_chat"
            | "deciding"
            | "schema"
            | "options"
            | "outcome"
            | "model"
            | "hooks"
            | "rule_review"
    ) || (q.name == "sessions" && names.contains(&"activity"))
        || (q.name == "summary" && names.contains(&"status"))
}

/// The document an answer holds, None when the page does without it.
fn accept(
    q: &Query,
    answer: Answer,
    docs: &Documents,
    names: &[&str],
) -> Result<Option<Value>, String> {
    // Presence and the details beside a chat never block it, whatever they say.
    let spare = matches!(q.name, "peers" | "session_detail");
    let values = match answer {
        Err(_) if optional(q, names) => return Ok(None),
        other => other?,
    };
    let doc = if q.name == "scan" {
        crate::agents::scan_document(&values).ok_or("invalid_scan")?
    } else if let [one] = values.as_slice() {
        one
    } else if spare {
        return Ok(None);
    } else {
        return Err("invalid_document".into());
    };
    let kind = if q.name == "task_total" {
        "items"
    } else {
        q.name
    };
    if !valid(kind, doc) {
        return if spare {
            Ok(None)
        } else {
            Err("incompatible_version".into())
        };
    }
    let last = q.args.last().map(String::as_str);
    match q.name {
        "session_detail" if doc["session_ref"].as_str() != last => return Ok(None),
        "outcome" if doc["data"]["work_item_id"].as_str() != last => return Ok(None),
        "timeline"
            if doc["session_ref"].as_str() != q.args.get(2).map(String::as_str)
                || q.args.get(3).is_some_and(|a| a == "--snapshot")
                    && doc["snapshot"].as_str() != q.args.get(4).map(String::as_str) =>
        {
            return Err("stale_snapshot".into());
        }
        "items" | "task_total" | "receipt"
            if doc["data"]["sequence"] != docs["summary"]["data"]["sequence"] =>
        {
            return Err("stale_snapshot".into());
        }
        "task_total" => return Ok(Some(doc["data"]["total"].clone())),
        // The CLI answers with the name of a repository, not with its folder.
        "rules" => {
            let mut doc = doc.clone();
            doc["read_for"] = last.into();
            return Ok(Some(doc));
        }
        _ => {}
    }
    Ok(Some(doc.clone()))
}

/// A whole list with the command it answers, for whoever cuts it.
pub fn whole_list(q: &Query, list: Value) -> Value {
    json!({"args":q.args,"input":q.input,"list":list})
}
/// The parts that a whole list answers, cut from it.
fn cut(parts: &[Query], whole: &Value) -> Documents {
    let of = |q: &&Query| {
        lists::whole(q)
            .is_some_and(|w| whole["args"] == json!(w.args) && whole["input"] == json!(w.input))
    };
    parts
        .iter()
        .filter(of)
        .filter_map(|q| Some((q.name, lists::part(&whole["list"], q)?)))
        .collect()
}

/// What Rules reads once it knows the projects and who decides about them.
pub fn project_rules(f: &Filters, scope: Route, docs: &Documents) -> Result<Vec<Query>, String> {
    let rows = docs.get("sessions").and_then(|d| d["sessions"].as_array());
    let Some(repo) = f.repo.as_deref().filter(|p| !p.is_empty()).or_else(|| {
        rows?
            .iter()
            .filter_map(|row| row["project_root"].as_str())
            .find(|p| !p.is_empty())
    }) else {
        return Ok(Vec::new());
    };
    if scope == Route::Restored {
        let local = ["rules", "show", "--local", "--repo", repo];
        return Ok(vec![request("rules", &local)]);
    }
    let status = docs.get("status").ok_or("unknown_mode")?;
    rule_reads(status, repo, f.provider.as_deref())
}

/// Reads a page. `part` hears of every document before the page is complete.
/// An error that the page cannot do without is returned once all have ended.
#[cfg(any(test, feature = "fixture-preview"))]
pub fn gather(
    page: Page,
    cancel: &AtomicBool,
    read: impl Fn(&Query) -> Answer + Sync,
    part: &mut dyn FnMut(Documents),
) -> Result<Documents, String> {
    gather_parts(page, Vec::new(), cancel, read, part)
}
/// The same, where `parts` are lists cut from a whole one among the queries.
pub fn gather_parts(
    page: Page,
    parts: Vec<Query>,
    cancel: &AtomicBool,
    read: impl Fn(&Query) -> Answer + Sync,
    part: &mut dyn FnMut(Documents),
) -> Result<Documents, String> {
    let Page {
        queries,
        mut rules,
        known,
        scope,
    } = page;
    // The rules of a project can be all that is left to read.
    let first = queries.first().map(|q| q.name);
    if first.is_none() && rules.is_none() {
        return Err("setup_required".into());
    }
    if matches!(first, Some("session_status" | "session_task_item")) {
        return receipts::collect(queries, scope, cancel, read);
    }
    let names: Vec<_> = queries.iter().chain(&parts).map(|q| q.name).collect();
    if known
        .get("summary")
        .is_some_and(|doc| !valid("summary", doc))
    {
        return Err("invalid_snapshot".into());
    }
    // The page shows these already, by the end maybe newer ones.
    let shown: Vec<_> = known
        .keys()
        .copied()
        .filter(|name| *name != "summary" && !names.contains(name))
        .collect();
    let mut docs = known;
    if let Some(whole) = docs.get(lists::WHOLE) {
        let known = cut(&parts, whole);
        docs.extend(known);
    }
    let mut waiting = VecDeque::from(queries);
    let mut failed = None;
    let mut running = 0;
    let read = &read;
    std::thread::scope(|threads| {
        let (done, answers) = mpsc::channel::<(Query, Answer)>();
        loop {
            if let Some(f) = &rules
                && docs.contains_key("sessions")
                && (scope == Route::Restored || docs.contains_key("status"))
            {
                match project_rules(f, scope, &docs) {
                    Ok(more) => waiting.extend(more),
                    Err(error) => {
                        failed.get_or_insert(error);
                    }
                }
                rules = None;
            }
            while running < AT_ONCE && !cancel.load(Ordering::Acquire) {
                let ready = |q: &Query| !needs_summary(q) || docs.contains_key("summary");
                let next = waiting.iter().position(ready);
                // Nothing left can bring the figures the rest waits for.
                let Some(at) = next.or((running == 0 && !waiting.is_empty()).then_some(0)) else {
                    break;
                };
                let mut q = waiting.remove(at).expect("a waiting read");
                if needs_summary(&q)
                    && let Err(error) = at_snapshot(&mut q, &docs)
                {
                    failed.get_or_insert(error);
                    continue;
                }
                let done = done.clone();
                threads.spawn(move || {
                    // A read that panics still has to end the page.
                    let answer = std::panic::catch_unwind(AssertUnwindSafe(|| read(&q)))
                        .unwrap_or_else(|_| Err("worker_stopped".into()));
                    let _ = done.send((q, answer));
                });
                running += 1;
            }
            if running == 0 {
                break;
            }
            let Ok(answer) = answers.recv() else { break };
            let mut fresh = Documents::new();
            for (q, answer) in std::iter::once(answer).chain(answers.try_iter()) {
                running -= 1;
                if q.name == lists::WHOLE {
                    let answered = accept(
                        &Query {
                            name: "sessions",
                            ..q.clone()
                        },
                        answer,
                        &docs,
                        &[],
                    );
                    match answered {
                        Ok(Some(list)) => {
                            let whole = whole_list(&q, list);
                            docs.extend(cut(&parts, &whole));
                            fresh.insert(q.name, whole.clone());
                            docs.insert(q.name, whole);
                        }
                        Err(error) if !parts.iter().all(|part| optional(part, &names)) => {
                            failed.get_or_insert(error);
                        }
                        _ => {}
                    }
                    continue;
                }
                match accept(&q, answer, &docs, &names) {
                    Ok(Some(doc)) => {
                        fresh.insert(q.name, doc.clone());
                        docs.insert(q.name, doc);
                    }
                    Ok(None) => {}
                    Err(error) => {
                        failed.get_or_insert(error);
                    }
                }
            }
            settle(&mut docs);
            fresh.retain(|name, _| docs.contains_key(name));
            if !fresh.is_empty() && !cancel.load(Ordering::Acquire) {
                part(fresh);
            }
        }
    });
    if cancel.load(Ordering::Acquire) {
        return Err("cancelled".into());
    }
    // Whoever shows the page cuts its lists for what it asks for by then.
    for name in shown.into_iter().chain(parts.iter().map(|q| q.name)) {
        docs.remove(name);
    }
    failed.map_or(Ok(docs), Err)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::Section;
    use std::{
        sync::{Mutex, atomic::AtomicUsize},
        time::Duration,
    };

    fn page(section: Section, f: &Filters) -> Page {
        Page {
            queries: super::super::queries(section, f),
            rules: (section == Section::Rules).then(|| f.clone()),
            known: Documents::new(),
            scope: Route::Ready,
        }
    }
    fn body(name: &str) -> Value {
        match name {
            "status" => json!({"schema_version":1,"tools":[],"health":"ok","mode":"standalone"}),
            "sessions" | "recent" | "waiting" | "on_track" => {
                json!({"schema_version":1,"page":{"total":1},
                "sessions":[{"session_ref":"a","project_root":"/work"}]})
            }
            "attention" => json!({"schema_version":1,"groups":[],"page":{}}),
            "today" => json!({"schema_version":1,"blocked":[],"allowed":[]}),
            "model" => json!({"schema_version":1,"available":true}),
            "safety" => json!({"schema_version":1,"checks":[]}),
            "rules" => json!({"schema_version":1,"rules":[]}),
            "hooks" => json!({"schema_version":1,"ready":true}),
            kind => json!({"schema_version":1,"kind":kind,"data":{"sequence":7}}),
        }
    }
    fn answer(q: &Query) -> Answer {
        Ok(vec![body(q.name)])
    }

    #[test]
    fn a_slow_document_does_not_hold_back_the_others() {
        let (release, held) = mpsc::channel::<()>();
        let held = Mutex::new(held);
        let mut shown = Vec::new();
        let read = |q: &Query| {
            if q.name == "sessions" {
                let wait = held.lock().unwrap().recv_timeout(Duration::from_secs(20));
                wait.expect("nothing else was shown while this one ran");
            }
            answer(q)
        };
        let overview = page(Section::Overview, &Filters::default());
        let docs = gather(overview, &AtomicBool::new(false), read, &mut |docs| {
            shown.extend(docs.into_keys());
            if shown.len() == 8 {
                release.send(()).unwrap();
            }
        });
        assert_eq!(docs.unwrap().len(), 9);
        assert_eq!(shown.last(), Some(&"sessions"));
    }

    #[test]
    fn only_a_few_commands_run_at_once() {
        let (now, most) = (AtomicUsize::new(0), AtomicUsize::new(0));
        let read = |q: &Query| {
            most.fetch_max(now.fetch_add(1, Ordering::AcqRel) + 1, Ordering::AcqRel);
            std::thread::sleep(Duration::from_millis(20));
            now.fetch_sub(1, Ordering::AcqRel);
            answer(q)
        };
        let overview = page(Section::Overview, &Filters::default());
        gather(overview, &AtomicBool::new(false), read, &mut |_| {}).unwrap();
        assert!((2..=AT_ONCE).contains(&most.load(Ordering::Acquire)));
    }

    #[test]
    fn a_list_of_costs_is_read_at_the_moment_of_its_figures() {
        let f = Filters {
            period: 1,
            ..Default::default()
        };
        let asked = Mutex::new(Vec::new());
        let read = |q: &Query| {
            asked.lock().unwrap().push(q.name);
            if q.name == "items" {
                let input: Value = serde_json::from_str(q.input.as_deref().unwrap()).unwrap();
                assert_eq!(input["snapshot_sequence"], 7);
            }
            answer(q)
        };
        let costs = page(Section::Costs, &f);
        gather(costs, &AtomicBool::new(false), read, &mut |_| {}).unwrap();
        assert_eq!(asked.into_inner().unwrap(), ["summary", "items"]);
    }

    #[test]
    fn rules_follow_from_what_the_page_already_knows() {
        let mut rules = page(Section::Rules, &Filters::default());
        for name in ["status", "sessions"] {
            rules.known.insert(name, body(name));
        }
        rules.queries.retain(|q| q.name == "safety");
        let docs = gather(rules, &AtomicBool::new(false), answer, &mut |_| {}).unwrap();
        // What was known is on screen, by now maybe newer than it was here.
        assert_eq!(
            docs.keys().copied().collect::<Vec<_>>(),
            ["hooks", "rules", "safety"]
        );
    }

    #[test]
    fn a_failure_is_told_once_everything_ended() {
        let mut shown = Vec::new();
        let read = |q: &Query| match q.name {
            "today" => Err("cli_failed".into()),
            _ => answer(q),
        };
        let overview = page(Section::Overview, &Filters::default());
        let result = gather(overview, &AtomicBool::new(false), read, &mut |docs| {
            shown.extend(docs.into_keys())
        });
        assert_eq!(result.unwrap_err(), "cli_failed");
        assert_eq!(shown.len(), 8);
    }
}
