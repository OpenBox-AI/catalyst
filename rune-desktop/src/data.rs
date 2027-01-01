//! Read the same documents as the desktop bridge. Never project unknown fields into UI.
use crate::{Section, runtime};
use chrono::{Datelike, Days, Local, SecondsFormat, TimeZone};
use serde_json::{Value, json};
use std::{
    collections::BTreeMap,
    sync::atomic::{AtomicBool, Ordering},
};

#[derive(Default, Clone, PartialEq)]
pub struct Filters {
    pub resolved: bool,
    /// The chat whose waiting decisions are all shown, not only the first few.
    pub all_waiting: Option<String>,
    pub week: bool,
    pub provider: Option<String>,
    /// The Workspace lists every activity, not only chats a person took part in.
    pub all_activity: bool,
    pub state: Option<String>,
    pub session: Option<String>,
    pub timeline_cursor: Option<String>,
    pub timeline_snapshot: Option<String>,
    /// The program that answers knows only pages of the usual size.
    pub short_pages: bool,
    pub repo: Option<String>,
    pub search: String,
    pub period: usize,
    pub cost_type: String,
    pub cost_project: String,
    pub cost_model: String,
    pub cost_item: Option<String>,
    pub cost_size: usize,
    pub cost_group: String,
    pub cost_start: Option<String>,
    pub cost_end: Option<String>,
    pub page: u64,
    pub history_snapshot: Option<String>,
    pub as_of: Option<String>,
}

#[derive(Clone, Debug, PartialEq)]
pub struct Query {
    pub name: &'static str,
    pub args: Vec<String>,
    pub input: Option<String>,
}

pub(crate) fn request(name: &'static str, argv: &[&str]) -> Query {
    Query {
        name,
        args: argv.iter().map(|s| s.to_string()).collect(),
        input: None,
    }
}
impl Query {
    pub(crate) fn flag(&mut self, key: &str, value: &str) {
        self.args.extend([key.to_owned(), value.to_owned()]);
    }
    pub(crate) fn paged(mut self, filters: &Filters) -> Self {
        if let Some(boundary) = &filters.as_of {
            self.flag("--page", &filters.page.to_string());
            self.flag("--as-of", boundary);
        }
        self
    }
}
fn range(f: &Filters) -> Option<Value> {
    let today = Local::now().date_naive();
    let parse =
        |raw: &Option<String>| chrono::NaiveDate::parse_from_str(raw.as_deref()?, "%Y-%m-%d").ok();
    let (first, last) = match f.period {
        0 => (today, today),
        1 => (
            today - Days::new(today.weekday().num_days_from_monday().into()),
            today,
        ),
        2 => (today - Days::new(today.day0().into()), today),
        3 => (parse(&f.cost_start)?, parse(&f.cost_end)?),
        _ => return None,
    };
    if last < first || (last - first).num_days() > 366 {
        return None;
    }
    let midnight = |date: chrono::NaiveDate| {
        Local
            .from_local_datetime(&date.and_hms_opt(0, 0, 0)?)
            .earliest()
            .map(|t| t.to_utc().to_rfc3339_opts(SecondsFormat::Millis, true))
    };
    let group = if f.cost_group.is_empty() {
        "project"
    } else {
        &f.cost_group
    };
    Some(
        json!({"start":midnight(first)?,"end":midnight(last.succ_opt()?)?,"timezone":iana_time_zone::get_timezone().ok()?,
        "provider":f.provider.as_deref().unwrap_or_default(),"work_type":f.cost_type,"project":f.cost_project,"model":f.cost_model.trim(),"group_by":group,"sort":"cost"}),
    )
}

fn finops(kind: &'static str, input: Option<Value>) -> Query {
    let mut q = request(kind, &["finops", kind, "--query-stdin"]);
    q.input = input.map(|v| v.to_string());
    q
}
fn cost_queries(f: &Filters) -> Vec<Query> {
    let base = range(f);
    let size = match f.cost_size {
        25 | 50 => f.cost_size,
        _ => 10,
    };
    let mut items = base.clone();
    if let Some(input) = &mut items {
        input["limit"] = json!(size);
        input["offset"] = json!(f.page.saturating_sub(1).saturating_mul(size as u64));
        if !f.search.trim().is_empty() {
            input["text"] = json!(f.search.trim().to_lowercase())
        }
    }
    let mut queries = vec![finops("summary", base.clone()), finops("items", items)];
    if !f.search.trim().is_empty() {
        let mut count = finops(
            "items",
            base.map(|mut v| {
                v["limit"] = json!(1);
                v
            }),
        );
        count.name = "task_total";
        queries.push(count);
    }
    if let Some(id) = &f.cost_item {
        queries.push(request(
            "outcome",
            &["finops", "outcome", "--work-item", id],
        ));
        queries.push(finops(
            "receipt",
            Some(json!({"work_item_id":id,"limit":20})),
        ));
    }
    queries
}

pub fn rule_reads(
    status: &Value,
    repo: &str,
    provider: Option<&str>,
) -> Result<Vec<Query>, String> {
    let main = match status["mode"].as_str() {
        Some("standalone") => request("rules", &["rules", "show", "--local", "--repo", repo]),
        Some("cloud") => {
            let agent = status["tools"]
                .as_array()
                .into_iter()
                .flatten()
                .filter(|t| t["governed"] == true || t["installed"] == true)
                .filter_map(|t| t["provider"].as_str())
                .find(|name| provider.is_none_or(|p| p == *name))
                .ok_or("no_provider")?;
            request(
                "rules",
                &["rules", "show", "--provider", agent, "--repo", repo],
            )
        }
        _ => return Err("unknown_mode".into()),
    };
    Ok(vec![
        main,
        request("hooks", &["git-hooks", "status", "--repo", repo]),
    ])
}

impl Filters {
    /// The Workspace view the filters ask for, by the CLI's name.
    pub fn view(&self) -> &'static str {
        if self.all_activity { "all" } else { "chats" }
    }
}

/// A list of the sessions in one Workspace view.
pub fn session_list(name: &'static str, view: &str, more: &[&str]) -> Query {
    let words = ["session", "list", "--workspace-view", view];
    request(name, &[&words, more].concat())
}

pub fn queries(section: Section, f: &Filters) -> Vec<Query> {
    use Section::*;
    let status = || request("status", &["status", "--summary"]);
    match section {
        Overview => vec![
            status(),
            // What any agent did tells which of them work. Only chats are listed.
            session_list("sessions", "all", &[]),
            session_list("recent", "chats", &[]),
            session_list("waiting", "chats", &["--state", "needs-you"]),
            session_list("on_track", "chats", &["--state", "on-track"]),
            request("attention", &["attention"]),
            request("today", &["today"]),
            request("model", &["lms", "status"]),
            finops(
                "summary",
                range(&Filters {
                    period: 1,
                    cost_group: "work_type".into(),
                    ..Default::default()
                }),
            ),
        ],
        Decisions | Activity => crate::history::queries(section, f),
        Workspace => {
            if let (Some(id), Some(snapshot), Some(cursor)) =
                (&f.session, &f.timeline_snapshot, &f.timeline_cursor)
            {
                let mut older = request(
                    "timeline",
                    &[
                        "timeline",
                        "--session-ref",
                        id,
                        "--snapshot",
                        snapshot,
                        "--cursor",
                        cursor,
                    ],
                );
                // Every page costs a look at the whole chat, however short it is.
                if !f.short_pages {
                    let [flag, size] = crate::runtime::LONG_PAGE;
                    older.flag(flag, size);
                }
                return vec![older];
            }
            let mut q = session_list("sessions", f.view(), &[]);
            if let Some(provider) = &f.provider {
                q.flag("--workspace-agent", provider)
            }
            if let Some(state) = &f.state {
                q.flag("--state", state)
            }
            if !f.search.trim().is_empty() {
                q.args.push("--query-stdin".into());
                q.input = Some(json!({"query":f.search.trim()}).to_string());
            }
            let mut result = vec![q.paged(f), request("peers", &["session", "peers"])];
            if let Some(id) = &f.session {
                result.push(session_detail(id));
                result.push(request(
                    "timeline",
                    &["timeline", "--session-ref", id, "--from-end"],
                ));
            }
            result
        }
        Rules => vec![
            status(),
            session_list("sessions", "all", &["--all"]),
            request("safety", &["safety", "show"]),
            request("rule_review", &["checks", "review"]),
            request("model", &["lms", "status"]),
        ],
        Agents => crate::agents::queries(f),
        Costs => cost_queries(f),
        // Windows stops runaway commands but does not manage memory, so there
        // is nothing to review.
        Resources if cfg!(windows) => vec![request("resources", &["resources", "status"])],
        Resources => vec![
            request("resources", &["resources", "status"]),
            request("review", &["resources", "review", "--all"]),
        ],
        Storage => vec![request("storage", &["storage", "status"])],
        Vault => vec![request("vault", &["vault", "status"])],
        Settings => vec![
            status(),
            request("schema", &["config", "schema"]),
            request("options", &["config", "get", "--checker-options"]),
            request("safety", &["safety", "show"]),
            request(
                "config",
                &[
                    "config",
                    "get",
                    "--provider",
                    f.provider.as_deref().unwrap_or("claude-code"),
                ],
            ),
        ],
    }
}

pub fn scoped(section: Section, filters: &Filters, scope: crate::startup::Route) -> Vec<Query> {
    use crate::startup::Route;
    match scope {
        Route::Ready => queries(section, filters),
        Route::Restored => queries(section, filters)
            .into_iter()
            .filter_map(|q| match q.name {
                "config" => Some(request("config", &["config", "get"])),
                "peers" | "options" | "model" | "rule_review" | "hooks" | "outcome" | "scan"
                | "doctor" | "vault" | "storage" | "resources" | "review" => None,
                _ => Some(q),
            })
            .collect(),
        _ => Vec::new(),
    }
}

pub fn setup_queries() -> Vec<Query> {
    vec![request("setup", &["setup", "prerequisites"])]
}

fn session_detail(id: &str) -> Query {
    request("session_detail", &["session", "show", "--session-ref", id])
}

/// The rules behind a handover, as the CLI groups them.
fn valid_reviews(v: &Value) -> bool {
    let one_of = |value: Option<&Value>, known: &[&str]| {
        value.is_none_or(|v| v.as_str().is_some_and(|v| known.contains(&v)))
    };
    v.get("rule_reviews").is_none_or(|all| {
        all.as_array().is_some_and(|all| {
            all.iter().all(|r| {
                ["title", "reason", "next_step"]
                    .iter()
                    .all(|key| r[*key].is_string())
                    && ["source", "constraint_id", "applies_because"]
                        .iter()
                        .all(|key| r.get(key).is_none_or(Value::is_string))
                    && one_of(
                        r.get("applicability"),
                        &["applies", "not_applicable", "uncertain"],
                    )
                    && one_of(
                        r.get("verification"),
                        &["pending", "verified", "violated", "unverified"],
                    )
                    && r["outstanding"].is_boolean()
                    && r["refs"].as_array().is_some_and(|refs| {
                        !refs.is_empty()
                            && r["count"].as_u64() == Some(refs.len() as u64)
                            && refs.iter().all(Value::is_string)
                    })
            })
        })
    })
}
fn valid_readiness(v: &Value) -> bool {
    let rows = |name: &str, keys: &[&str]| {
        v.get(name).is_none_or(|rows| {
            rows.as_array()
                .is_some_and(|rows| rows.iter().all(|r| keys.iter().all(|k| r[*k].is_string())))
        })
    };
    valid_reviews(v)
        && rows("tracked_rules", &["ref", "rule_uid", "mode", "outcome"])
        && rows("retired_violations", &["source", "ref"])
        && v.get("readiness_complete").is_none_or(Value::is_boolean)
        && ["readiness_checked_at", "pending_handoff"]
            .iter()
            .all(|key| v.get(key).is_none_or(Value::is_string))
}

fn valid_session_detail(v: &Value) -> bool {
    let archive = match (v.get("archived"), v.get("backup_id")) {
        (None | Some(Value::Bool(false)), None) => true,
        (Some(Value::Bool(true)), Some(Value::String(id))) => {
            (1..=128).contains(&id.len())
                && id
                    .bytes()
                    .all(|c| c.is_ascii_alphanumeric() || b"_.-".contains(&c))
        }
        _ => false,
    };
    archive
        && valid_readiness(v)
        && v.get("event").is_none()
        && v["session_ref"]
            .as_str()
            .is_some_and(|id| rune_argv::validate(&session_detail(id).args).is_ok())
        && v["session_id"]
            .as_str()
            .is_some_and(|id| !id.trim().is_empty())
        && v["tool"].is_string()
        && v["project_root"].is_string()
        && v["goal"].is_object()
        && ["text", "status", "source"]
            .iter()
            .all(|key| v["goal"].get(key).is_none_or(Value::is_string))
        && v["constraints"].as_array().is_some_and(|rows| {
            rows.iter().all(|c| {
                c["id"].is_string()
                    && c["text"].is_string()
                    && c.get("released").is_none_or(Value::is_boolean)
            })
        })
        && v.get("questions").is_none_or(|items| {
            items.as_array().is_some_and(|items| {
                items.iter().all(|item| {
                    item["session_ref"] == v["session_ref"]
                        && item["action"]["session_ref"] == v["session_ref"]
                        && item["provider"] == v["tool"]
                        && ["id", "question_id", "kind", "summary", "asked_at"]
                            .iter()
                            .all(|key| item[key].is_string())
                })
            })
        })
}

fn same_archive(a: &Value, b: &Value) -> bool {
    a.get("archived").is_none_or(Value::is_boolean)
        && b.get("archived").is_none_or(Value::is_boolean)
        && (a["archived"] == true) == (b["archived"] == true)
        && a.get("backup_id") == b.get("backup_id")
}

pub fn valid(name: &str, v: &Value) -> bool {
    if v["schema_version"] != 1 {
        return false;
    }
    match name {
        "status" | "health" => v["tools"].is_array() && v["health"].is_string(),
        "setup" => v["tools"].is_array(),
        "session_detail" => valid_session_detail(v),
        "peers" => {
            v["enabled"].is_boolean()
                && v["repos"].as_array().is_some_and(|repos| {
                    repos.iter().all(|r| {
                        r["repo"].is_string()
                            && r["sessions"].as_array().is_some_and(|sessions| {
                                sessions.iter().all(|session| {
                                    [
                                        "session_id",
                                        "provider",
                                        "tool",
                                        "checkout",
                                        "last_active_at",
                                    ]
                                    .iter()
                                    .all(|key| session[*key].is_string())
                                        && ["restrictions", "areas", "recent_edits"].iter().all(
                                            |key| {
                                                session[*key]
                                                    .as_array()
                                                    .is_some_and(|a| a.iter().all(Value::is_string))
                                            },
                                        )
                                })
                            })
                    })
                })
        }
        "sessions" | "recent" | "waiting" | "on_track" => {
            v["sessions"].is_array() && v["page"]["total"].is_u64()
        }
        "today" | "allowed" | "blocked" => v["blocked"].is_array() || v["allowed"].is_array(),
        "schema" => v["keys"].is_array(),
        "options" => v["checker_options"].is_array(),
        "checks" | "checks_page" => v["page"].is_object(),
        "activity" | "attention" | "attention_other" | "attention_chat" | "badge" => {
            v["groups"].is_array() && v["page"].is_object()
        }
        "outcome" => v["kind"] == "outcome" && v["data"]["work_item_id"].is_string(),
        "hooks" => v["ready"].is_boolean(),
        "model" => v["compilation"].is_object() || v["available"].is_boolean(),
        "doctor" | "rule_review" | "scan" => crate::agents::valid(name, v),
        "items" | "summary" | "receipt" => v["kind"] == name && v["data"]["sequence"].is_u64(),
        "rules" => v["rules"].is_array(),
        "config" | "deciding" => v["values"].is_array(),
        "safety" => v["checks"].is_array(),
        "saved_copies" => v["mode"] == "list" && v["items"].is_array(),
        "usage" => {
            v["kind"] == "status"
                && v["data"]["epoch"].is_u64()
                && v["data"]["revision"].is_u64()
                && v["data"]["settings"]["retention_days"].is_u64()
        }
        "storage" => v["sessions"].is_array(),
        "resources" => v["mem"].is_object(),
        "vault" => v["accounts"].is_array(),
        "templates" => v["templates"].is_array(),
        "session_cost" => {
            v["kind"] == "receipt"
                && v["data"]["sequence"].is_u64()
                && v["data"]["summary"]["coding"]["priced_units"].is_u64()
                && v["data"]["summary"]["coding"]["unpriced_units"].is_u64()
        }
        "timeline_activity" => {
            v["mode"] == "activity"
                && v["projection_version"] == 2
                && v["activity"].is_object()
                && v["checks"].is_array()
                && v["content"].is_object()
        }
        "timeline" => v["mode"] == "list" && v["items"].is_array(),
        "review" => true,
        _ => false,
    }
}
pub type Documents = BTreeMap<&'static str, Value>;
pub fn commit_count(data: &Value, cancel: &AtomicBool) -> Option<u64> {
    let items = data["items"].as_array()?;
    if items.len() > 50 || data["total"].as_u64()? != items.len() as u64 {
        return None;
    }
    let mut total = 0_u64;
    for chunk in items.chunks(4) {
        if cancel.load(Ordering::Acquire) {
            return None;
        }
        total = std::thread::scope(|scope| {
            let reads: Vec<_> = chunk
                .iter()
                .map(|task| {
                    scope.spawn(move || {
                        let id = task["id"].as_str()?;
                        let result = runtime::read(
                            &request("outcome", &["finops", "outcome", "--work-item", id]).args,
                            cancel,
                        )
                        .ok()?;
                        let [outcome] = result.as_slice() else {
                            return None;
                        };
                        if outcome["kind"] != "outcome" || outcome["data"]["work_item_id"] != id {
                            return None;
                        }
                        outcome["data"]["linked"].as_u64()
                    })
                })
                .collect();
            reads
                .into_iter()
                .try_fold(total, |sum, read| sum.checked_add(read.join().ok()??))
        })?;
    }
    Some(total)
}

/// Reads a page the way the window may read it now. `part` hears of each
/// document as it arrives, `old` is set when nothing keeps the store current.
pub fn load(
    mut page: Page,
    cancel: &AtomicBool,
    old: &AtomicBool,
    part: &mut dyn FnMut(Documents),
) -> Result<Documents, String> {
    let scope = page.scope;
    // All lists of chats on a page are cut from one.
    let (parts, mut queries): (Vec<_>, Vec<_>) = std::mem::take(&mut page.queries)
        .into_iter()
        .partition(|q| q.name != lists::WHOLE && lists::whole(q).is_some());
    for whole in parts.iter().filter_map(lists::whole) {
        if !queries.contains(&whole) {
            queries.push(whole)
        }
    }
    page.queries = queries;
    let kept = |q: &Query| {
        scope == crate::startup::Route::Ready && runtime::stored::kept(&q.args, q.input.as_deref())
    };
    // What the store keeps is there at once, so it never waits behind a command.
    page.queries.sort_by_key(|q| !kept(q));
    let read = |q: &Query| match scope {
        _ if q.name == "setup" && q.args == ["setup", "prerequisites"] => {
            runtime::read(&q.args, cancel)
        }
        crate::startup::Route::Ready => {
            if q.name == lists::WHOLE {
                return whole_list(q, cancel, old);
            }
            let input = q.input.as_deref();
            let command = |cancel: &AtomicBool| {
                let read = || match input {
                    Some(input) => runtime::read_query(&q.args, input, cancel),
                    None => runtime::read(&q.args, cancel),
                };
                runtime::indexed(cancel, read, || runtime::refresh_index(cancel))
            };
            if !kept(q) {
                return command(cancel);
            }
            let stored = || runtime::stored::read(&q.args, input);
            let answer = runtime::stored::first(stored, command, cancel)?;
            old.fetch_or(answer.old, Ordering::AcqRel);
            Ok(answer.values)
        }
        crate::startup::Route::Restored => {
            runtime::restored_read(&q.args, q.input.as_deref(), cancel)
        }
        _ => Err("setup_required".into()),
    };
    gather::gather_parts(page, parts, cancel, read, part)
}

/// All chats, from the store or else from the command, whichever is first.
fn whole_list(q: &Query, cancel: &AtomicBool, old: &AtomicBool) -> Result<Vec<Value>, String> {
    let input = q.input.as_deref();
    if let Some(ready) = runtime::stored::read(&q.args, input) {
        old.fetch_or(ready.old, Ordering::AcqRel);
        return Ok(ready.values);
    }
    let q = q.clone();
    runtime::flight::shared(
        &q.args.clone(),
        input.map(str::to_owned).as_deref(),
        cancel,
        move |cancel| {
            let input = q.input.as_deref();
            let stored = || runtime::stored::read(&q.args, input);
            let command = |cancel: &AtomicBool| match input {
                Some(input) => runtime::read_query(&q.args, input, cancel),
                None => runtime::read(&q.args, cancel),
            };
            runtime::stored::first(stored, command, cancel).map(|answer| answer.values)
        },
    )
}

/// The lists of chats a page can begin with while the present ones are read,
/// where the store has none ready.
pub fn last_lists(page: &Page) -> Documents {
    if page.scope != crate::startup::Route::Ready {
        return Documents::new();
    }
    let whole = page
        .queries
        .iter()
        .filter_map(lists::whole)
        .find(|q| q.input.is_none());
    whole
        .filter(|q| runtime::stored::read(&q.args, None).is_none())
        .and_then(|q| Some((runtime::stored::last_known(&q.args)?, q)))
        .filter(|(list, _)| valid("sessions", list))
        .map(|(list, q)| (lists::WHOLE, gather::whole_list(&q, list)))
        .into_iter()
        .collect()
}

/// Reads a whole page through `read`.
#[cfg(any(test, feature = "fixture-preview"))]
pub fn collect(
    queries: Vec<Query>,
    rules: Option<Filters>,
    summary: Option<Value>,
    scope: crate::startup::Route,
    cancel: &AtomicBool,
    read: impl Fn(&Query) -> Result<Vec<Value>, String> + Sync,
) -> Result<Documents, String> {
    let page = Page {
        queries,
        rules,
        known: summary.map(|doc| ("summary", doc)).into_iter().collect(),
        scope,
    };
    gather(page, cancel, read, &mut |_| {})
}

/// Whether the command answers from the index of recorded activity.
pub fn reads_index(q: &Query) -> bool {
    let word = |i: usize| q.args.get(i).map_or("", String::as_str);
    match word(0) {
        "attention" | "activity" | "today" | "review" | "status" | "trace" | "timeline" => true,
        "checks" => word(1) == "review",
        "session" => matches!(word(1), "list" | "show"),
        _ => false,
    }
}

/// Whether a section that is still being read has enough to be drawn. What it
/// lacks by then says so in its own place.
pub fn shows(section: Section, f: &Filters, docs: &Documents) -> bool {
    use Section::*;
    let has = |names: &[&str]| names.iter().all(|name| docs.contains_key(name));
    let state = f.state.as_deref();
    match section {
        Overview => has(&["status"]) || has(&["sessions"]),
        Decisions => has(&["attention"]),
        Activity => has(match state {
            Some("findings") => &["today"],
            Some("rules") => &["checks"],
            _ => &["activity"],
        }),
        Workspace => has(&["sessions"]),
        Costs => has(&["summary", "items"]),
        Rules => has(&["status", "sessions", "rules"]),
        Agents => has(match state {
            Some("diagnostics") => &["doctor"],
            Some("review") => &["rule_review"],
            Some("scan") => &["scan"],
            _ => &["status"],
        }),
        Resources => has(&["resources"]),
        Storage => has(&["storage"]),
        Vault => has(&["vault"]),
        Settings => has(&["status", "config", "safety"]),
    }
}

pub fn stale(docs: &Documents) -> bool {
    docs.iter().any(|(name, doc)| {
        let doc = if *name == lists::WHOLE {
            &doc["list"]
        } else {
            doc
        };
        let index = &doc["index"];
        index["stale"] == true
            && index.get("as_of").is_none_or(|ts| {
                ts.as_str()
                    .is_some_and(|s| chrono::DateTime::parse_from_rfc3339(s).is_ok())
            })
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::startup::Route;

    #[test]
    fn live_peers_are_an_independent_ready_only_workspace_read() {
        use crate::startup::Route;
        let f = Filters::default();
        let ready = scoped(Section::Workspace, &f, Route::Ready);
        let peer = ready.iter().find(|q| q.name == "peers").unwrap();
        assert_eq!(peer.args, ["session", "peers"]);
        assert!(!rune_argv::validate(&peer.args).unwrap().mutating);
        assert!(
            scoped(Section::Workspace, &f, Route::Restored)
                .iter()
                .all(|q| q.name != "peers")
        );
        let good = json!({"schema_version":1,"enabled":true,"repos":[]});
        assert!(valid("peers", &good));
        assert!(!valid(
            "peers",
            &json!({"schema_version":1,"enabled":true,"repos":[{"repo":"demo","sessions":[{}]}]})
        ));
        for bad in [
            Err("unavailable".to_owned()),
            Ok(vec![Value::Null]),
            Ok(vec![good.clone(), good.clone()]),
        ] {
            let result = collect(
                scoped(Section::Workspace, &f, Route::Ready),
                None,
                None,
                Route::Ready,
                &AtomicBool::new(false),
                |q| match q.name {
                    "peers" => bad.clone(),
                    "sessions" => Ok(vec![
                        json!({"schema_version":1,"sessions":[],"page":{"total":0}}),
                    ]),
                    _ => unreachable!(),
                },
            )
            .unwrap();
            assert!(result.contains_key("sessions"));
            assert!(!result.contains_key("peers"));
        }
    }
    #[test]
    fn workspace_reads_selected_session_once_and_keeps_history_without_detail() {
        let id = format!("sref1_{}", "a".repeat(64));
        let mut filters = Filters {
            session: Some(id.clone()),
            ..Default::default()
        };
        for scope in [Route::Ready, Route::Restored] {
            let mut row =
                json!({"session_ref":id,"session_id":"one","tool":"codex","project_root":"/repo"});
            let mut timeline = json!({"schema_version":1,"mode":"list","session_ref":id,"snapshot":"now","items":[]});
            if scope == Route::Restored {
                for doc in [&mut row, &mut timeline] {
                    doc["archived"] = json!(true);
                    doc["backup_id"] = json!("backup-1");
                }
            }
            let mut detail = row.clone();
            detail["schema_version"] = json!(1);
            detail["goal"] = json!({"text":"review"});
            detail["constraints"] = json!([]);
            let run = |result: Result<Vec<Value>, String>| {
                let reads = scoped(Section::Workspace, &filters, scope);
                assert_eq!(
                    reads.iter().filter(|q| q.name == "session_detail").count(),
                    1
                );
                collect(
                    reads,
                    None,
                    None,
                    scope,
                    &AtomicBool::new(false),
                    |q| match q.name {
                        "sessions" => Ok(vec![
                            json!({"schema_version":1,"sessions":[row],"page":{"total":1}}),
                        ]),
                        "peers" => Err("unavailable".into()),
                        "session_detail" => {
                            assert_eq!(q.args, ["session", "show", "--session-ref", &id]);
                            assert!(q.input.is_none());
                            assert!(!rune_argv::validate(&q.args).unwrap().mutating);
                            result.clone()
                        }
                        "timeline" => Ok(vec![timeline.clone()]),
                        _ => unreachable!(),
                    },
                )
                .unwrap()
            };
            assert_eq!(run(Ok(vec![detail.clone()]))["session_detail"], detail);
            let expected = run(Err("unavailable".into()));
            assert_eq!(expected["timeline"], timeline);
            assert!(!expected.contains_key("session_detail"));
            assert_eq!(run(Ok(vec![detail.clone(), detail.clone()])), expected);
            for (key, value) in [
                ("schema_version", json!(2)),
                ("session_ref", json!(format!("sref1_{}", "b".repeat(64)))),
                ("session_id", json!("other")),
                ("tool", json!("muse")),
                ("project_root", json!("/other")),
                ("backup_id", json!("different")),
                ("archived", json!(scope != Route::Restored)),
                ("goal", json!([])),
                ("constraints", json!([{"id":"C1"}])),
                ("questions", json!([{"session_ref":"other"}])),
            ] {
                let mut bad = detail.clone();
                bad[key] = value;
                assert_eq!(run(Ok(vec![bad])), expected, "{key}");
            }
        }
        filters.timeline_cursor = Some("before".into());
        filters.timeline_snapshot = Some("now".into());
        let page = queries(Section::Workspace, &filters);
        assert_eq!(page.len(), 1);
        assert_eq!(page[0].name, "timeline");
        for (session, snapshot) in [("other", "now"), (id.as_str(), "other")] {
            let result = collect(
                queries(Section::Workspace, &filters),
                None,
                None,
                Route::Ready,
                &AtomicBool::new(false),
                |_| {
                    Ok(vec![json!({"schema_version":1,"mode":"list",
                "session_ref":session,"snapshot":snapshot,"items":[]})])
                },
            );
            assert_eq!(result.unwrap_err(), "stale_snapshot");
        }
    }
}

mod gather;
pub mod lists;
mod receipts;
#[cfg(any(test, feature = "fixture-preview"))]
pub use gather::gather;
pub use gather::{Page, project_rules, settle};
pub(crate) use receipts::session_receipts;
