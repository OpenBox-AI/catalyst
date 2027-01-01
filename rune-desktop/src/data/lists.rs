//! One list of chats answers every choice in the window.
//!
//! The CLI can print all its chats at once. Each view, state, agent and later
//! page is a part of that one list, cut as the CLI cuts it (`session.go`,
//! `sessionworkspace.go` and `page.go`). So a choice needs no program of its
//! own, and pages of one list always fit together. `lists-from-cli.json`
//! holds what the CLI itself makes of the same lists.
use super::Query;
use serde_json::{Value, json};
use std::collections::{HashMap, HashSet};

/// The name a whole list travels under. No page shows it.
pub const WHOLE: &str = "chats";
/// The CLI's own page of chats.
const PAGE: usize = 10;

/// What a `session list` command asks for.
#[derive(Default)]
struct Choice<'a> {
    view: Option<&'a str>,
    agent: Option<&'a str>,
    state: Option<&'a str>,
    page: usize,
    as_of: Option<&'a str>,
    all: bool,
}

fn choice(q: &Query) -> Option<Choice<'_>> {
    let rest = q
        .args
        .strip_prefix(&["session".to_owned(), "list".into()])?;
    let mut c = Choice {
        page: 1,
        ..Choice::default()
    };
    let mut words = rest.iter().map(String::as_str);
    while let Some(word) = words.next() {
        match word {
            "--all" => c.all = true,
            "--query-stdin" => {}
            "--workspace-view" => c.view = Some(words.next()?),
            "--workspace-agent" => c.agent = Some(words.next()?),
            "--state" => c.state = Some(words.next()?),
            "--page" => c.page = words.next()?.parse().ok().filter(|n| *n > 0)?,
            "--as-of" => c.as_of = Some(words.next()?),
            _ => return None,
        }
    }
    Some(c)
}

/// The command whose list holds the answer to this one. None for a question
/// that is not about the list of chats.
pub fn whole(q: &Query) -> Option<Query> {
    let c = choice(q)?;
    let mut args = vec!["session".to_owned(), "list".into()];
    if c.view.is_some() {
        args.extend(["--workspace-view".into(), "all".into()]);
    }
    args.push("--all".into());
    if q.input.is_some() {
        args.push("--query-stdin".into());
    }
    Some(Query {
        name: WHOLE,
        args,
        input: q.input.clone(),
    })
}

fn text<'a>(row: &'a Value, key: &str) -> &'a str {
    row[key].as_str().unwrap_or_default()
}
fn reference(row: &Value) -> &str {
    text(row, "session_ref")
}
fn rows<'a>(list: &'a Value, key: &str) -> &'a [Value] {
    list[key].as_array().map_or(&[], Vec::as_slice)
}
fn in_state(row: &Value, state: &str) -> bool {
    let waits = row["pending_question"] == true;
    let goal = &row["goal"]["status"];
    match state {
        "needs-you" => waits,
        "released" => goal == "released",
        "on-track" => row["archived"] != true && goal == "active" && !waits,
        _ => true,
    }
}

/// Which chats belong to one Workspace view. Where a subagent belongs is
/// where its parent does. A parent that is missing establishes nothing.
struct View<'a> {
    by_ref: HashMap<&'a str, &'a Value>,
    name: &'a str,
}
impl<'a> View<'a> {
    fn new(list: &'a Value, name: &'a str, agent: Option<&str>) -> Self {
        let all = rows(list, "sessions").iter().chain(rows(list, "ancestors"));
        let by_ref = all
            .filter(|row| agent.is_none_or(|agent| row["tool"] == agent))
            .map(|row| (reference(row), row))
            .collect();
        Self { by_ref, name }
    }
    fn place(&self, reference: &str) -> &'static str {
        let mut seen = HashSet::new();
        let mut at = reference;
        while seen.insert(at) {
            let Some(row) = self.by_ref.get(at) else {
                break;
            };
            match text(row, "origin") {
                "user" => return "chats",
                "background" => return "background",
                "subagent" if row["parent_session_ref"].is_string() => {
                    at = text(row, "parent_session_ref")
                }
                _ => break,
            }
        }
        "unconfirmed"
    }
    fn holds(&self, reference: &str) -> bool {
        self.by_ref.get(reference).is_some_and(|row| {
            self.name == "all"
                || self.name == "chats" && row["pending_question"] == true
                || self.place(reference) == self.name
        })
    }
    /// The chat as this view lists it: without a parent it does not hold.
    fn entry(&self, row: &Value) -> Value {
        let mut row = row.clone();
        if row["parent_session_ref"].is_string() && !self.holds(text(&row, "parent_session_ref")) {
            row.as_object_mut()
                .expect("a chat")
                .remove("parent_session_ref");
        }
        row
    }
}

/// The answer to `q` from the list `whole(q)` names, as the CLI prints it.
pub fn part(list: &Value, q: &Query) -> Option<Value> {
    let c = choice(q)?;
    let from = (c.page - 1).saturating_mul(PAGE);
    Some(cut(list, &c, from..from.saturating_add(PAGE)))
}
/// The pages before the one `q` asks for, from the same list.
pub fn before(list: &Value, q: &Query) -> Option<Value> {
    let c = choice(q).filter(|c| c.page > 1)?;
    let until = (c.page - 1).saturating_mul(PAGE);
    Some(cut(list, &c, 0..until))
}
fn cut(list: &Value, c: &Choice, range: std::ops::Range<usize>) -> Value {
    let view = c
        .view
        .filter(|name| *name != "all" || c.agent.is_some())
        .map(|name| View::new(list, name, c.agent));
    let found: Vec<&Value> = rows(list, "sessions")
        .iter()
        .filter(|row| view.as_ref().is_none_or(|v| v.holds(reference(row))))
        .filter(|row| c.state.is_none_or(|state| in_state(row, state)))
        .collect();
    let total = found.len();
    let (range, size, pages) = if c.all {
        (0..total, total, 1)
    } else {
        (range, PAGE, total.div_ceil(PAGE).max(1))
    };
    let entry = |row: &Value| view.as_ref().map_or_else(|| row.clone(), |v| v.entry(row));
    let page: Vec<Value> = found
        .into_iter()
        .skip(range.start)
        .take(range.len())
        .map(entry)
        .collect();

    // The parents the page needs but does not list.
    let mut parents = Vec::new();
    if page.iter().any(|row| row["parent_session_ref"].is_string()) {
        let every = rows(list, "sessions").iter().chain(rows(list, "ancestors"));
        let mut left: HashMap<&str, &Value> = every.map(|row| (reference(row), row)).collect();
        for row in &page {
            left.remove(reference(row));
        }
        for row in &page {
            let mut next = text(row, "parent_session_ref").to_owned();
            while !next.is_empty()
                && view.as_ref().is_none_or(|v| v.holds(&next))
                && let Some(parent) = left.remove(next.as_str())
            {
                let parent = entry(parent);
                next = text(&parent, "parent_session_ref").to_owned();
                parents.push(parent);
            }
        }
    }
    let as_of = c
        .as_of
        .map_or_else(|| list["page"]["as_of"].clone(), Value::from);
    let mut doc = beside(list);
    doc["sessions"] = page.into();
    doc["page"] = json!({"number":if c.all { 1 } else { c.page },"size":size,"total":total,
        "pages":pages,"as_of":as_of});
    if !parents.is_empty() {
        doc["ancestors"] = parents.into();
    }
    if let Some(name) = c.view {
        doc["workspace_view"] = name.into();
    }
    doc
}

/// What a list says beside its chats.
fn beside(list: &Value) -> Value {
    let beside = list.as_object().into_iter().flatten();
    Value::Object(
        beside
            .filter(|(key, _)| !matches!(key.as_str(), "sessions" | "ancestors" | "page"))
            .map(|(key, value)| (key.clone(), value.clone()))
            .collect(),
    )
}

/// The chats that match a search by what the list says about them. They all
/// belong to its result. The CLI adds those that match by what was done.
pub fn matching(list: &Value, words: &str) -> Value {
    let words = words.trim().to_lowercase();
    let says = |row: &Value| {
        let root = text(row, "project_root");
        [
            root,
            text(row, "tool"),
            text(row, "session_id"),
            reference(row),
            text(&row["goal"], "text"),
        ]
        .iter()
        .any(|field| field.to_lowercase().contains(&words))
    };
    let mut found = beside(list);
    let every = rows(list, "sessions");
    let (hits, others): (Vec<_>, Vec<_>) = every.iter().partition(|row| says(row));
    found["page"] = list["page"].clone();
    found["page"]["total"] = hits.len().into();
    found["sessions"] = hits.into_iter().cloned().collect();
    // Which view a subagent belongs to follows from its parents.
    found["ancestors"] = others.into_iter().cloned().collect();
    found
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::data::request;

    const CLI: &str = include_str!("lists-from-cli.json");

    /// The CLI made these lists and each answer from the same chats.
    #[test]
    fn every_choice_is_cut_as_the_cli_cuts_it() {
        let cases: Vec<Value> = serde_json::from_str(CLI).unwrap();
        assert!(cases.len() > 100);
        for case in &cases {
            let words: Vec<_> = rows(case, "args")
                .iter()
                .filter_map(Value::as_str)
                .collect();
            let mut q = request("sessions", &words);
            q.input = case["input"].as_str().map(str::to_owned);
            let from = whole(&q).unwrap();
            let same = |other: &&Value| {
                rows(other, "args")
                    .iter()
                    .filter_map(Value::as_str)
                    .eq(from.args.iter().map(String::as_str))
                    && other["input"].as_str() == from.input.as_deref()
            };
            let list = cases.iter().find(same).expect("the CLI made this list");
            let cut = part(&list["doc"], &q).unwrap();
            assert_eq!(cut, case["doc"], "{words:?}");
        }
    }

    #[test]
    fn only_lists_of_chats_come_from_one_list() {
        let words = |q: Option<Query>| q.map(|q| q.args.join(" "));
        let of = |line: &str| {
            words(whole(&request(
                "sessions",
                &line.split(' ').collect::<Vec<_>>(),
            )))
        };
        assert_eq!(
            of("session list --state needs-you --page 3 --as-of now").unwrap(),
            "session list --all"
        );
        assert_eq!(
            of("session list --workspace-view chats --workspace-agent codex").unwrap(),
            "session list --workspace-view all --all"
        );
        for other in ["session peers", "attention", "session list --unknown"] {
            assert_eq!(of(other), None, "{other}");
        }
    }

    #[test]
    fn a_search_starts_with_what_the_list_says() {
        let list = json!({"schema_version":1,"page":{"number":1,"total":3,"as_of":"now"},"sessions":[
            {"session_ref":"a","tool":"codex","project_root":"/work/Billing","goal":{"text":"Tidy"}},
            {"session_ref":"b","tool":"muse","project_root":"/work/site","goal":{"text":"Fix the BILLING page"}},
            {"session_ref":"c","tool":"muse","project_root":"/work/site","goal":{"text":"Other"}}]});
        let found = matching(&list, " billing ");
        let refs: Vec<_> = rows(&found, "sessions").iter().map(reference).collect();
        assert_eq!(refs, ["a", "b"]);
        assert_eq!(found["page"]["total"], 2);
    }
}
