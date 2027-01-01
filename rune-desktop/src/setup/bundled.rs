//! Replay browser download, account and model events without touching the host.
use super::*;
use crate::fixtures::Recording;
pub(crate) use accounts::Phase;
use std::collections::BTreeMap;
use std::sync::Arc;
use std::time::Duration;
pub(super) struct Profile {
    source: Arc<Recording>,
    doc: Value,
}
pub(super) fn retain(s: &Desktop) -> Option<Profile> {
    if !active(s) {
        return None;
    }
    Some(Profile {
        source: s.preview.clone()?,
        doc: s.docs.get("setup")?.clone(),
    })
}
pub(super) fn restore(s: &mut Desktop, profile: Option<Profile>) {
    s.setup.agents.profile = profile;
}
pub(crate) fn managed(s: &Desktop) -> bool {
    s.reader.is_none()
        && s.preview.is_some()
        && !s.closed
        && !s.in_setup
        && s.setup.agents.profile.is_some()
}
fn document(s: &Desktop) -> Option<&Value> {
    if managed(s) {
        return Some(&s.setup.agents.profile.as_ref()?.doc);
    }
    s.docs.get("setup")
}
pub(crate) fn options<'a>(s: &'a Desktop, id: &str) -> Option<&'a Value> {
    unique(&document(s)?["checker_options"], id)
}

// Keep these destinations display-only, matching desktop/src/web/sim/cli.ts.
pub(super) fn prompt(id: &str) -> (String, Option<String>) {
    if id == "muse" {
        (
            "https://auth.example.test/device/".to_owned(),
            Some("LTRP-PDFR".to_owned()),
        )
    } else {
        (format!("https://auth.example.test/{id}/authorize"), None)
    }
}

#[derive(Default)]
struct Job {
    phase: Phase,
    start: Option<f64>,
    fail_download: bool,
}
#[derive(Default)]
pub(super) struct Agents {
    profile: Option<Profile>,
    jobs: BTreeMap<String, Job>,
    failed_once: bool,
    checking: Option<(Selection, Option<f64>)>,
    confirmed: Option<Selection>,
    pub(super) rejected: bool,
}

#[derive(PartialEq)]
struct Selection {
    providers: Vec<String>,
    model: String,
}
fn selection(s: &Desktop) -> Option<Selection> {
    let d = discovery(s)?;
    if !d.ready() || d.cloud {
        return None;
    }
    Some(Selection {
        model: d.current()?.id.clone(),
        providers: d.selected,
    })
}
fn recording(s: &Desktop) -> Option<(&Value, &str)> {
    if managed(s) {
        return s.setup.agents.profile.as_ref()?.source.wizard();
    }
    if !s.is_preview_setup() || s.closed {
        return None;
    }
    let (tape, scenario) = s.preview.as_ref()?.wizard()?;
    tape["agents"].as_array()?;
    Some((tape, scenario))
}
pub(super) fn active(s: &Desktop) -> bool {
    s.in_setup && recording(s).is_some()
}
fn unique<'a>(doc: &'a Value, id: &str) -> Option<&'a Value> {
    let mut found = doc.as_array()?.iter().filter(|v| v["provider"] == id);
    let first = found.next()?;
    found.next().is_none().then_some(first)
}
pub(crate) fn record<'a>(s: &'a Desktop, id: &str) -> Option<&'a Value> {
    unique(&recording(s)?.0["agents"], id)
}
fn tool<'a>(s: &'a Desktop, id: &str) -> Option<&'a Value> {
    unique(&document(s)?["tools"], id)
}
pub(crate) fn phase(s: &Desktop, id: &str) -> Phase {
    s.setup
        .agents
        .jobs
        .get(id)
        .map(|j| j.phase.clone())
        .unwrap_or_default()
}
pub(super) fn checking(s: &Desktop) -> bool {
    s.setup.agents.checking.is_some()
}
pub(super) fn cancel_check(s: &mut Desktop) {
    s.setup.agents.checking = None;
}
pub(super) fn toggle(s: &mut Desktop, id: &str) {
    if s.setup.step != Step::Agents || record(s, id).is_none() {
        return;
    }
    let Some(d) = discovery(s) else { return };
    let mut selected = d.selected;
    let checked = !selected.iter().any(|v| v == id);
    if checked {
        selected.push(id.to_owned())
    } else {
        selected.retain(|v| v != id)
    }
    s.setup.picked = Some(selected);
    s.setup.open = false;
    s.setup.tried = false;
    cancel_check(s);
    s.setup.agents.confirmed = None;
    s.setup.agents.rejected = false;
    if !checked
        || !tool(s, id).is_some_and(|t| t["installed"] == false)
        || matches!(phase(s, id), Phase::Downloading(_))
    {
        return;
    }
    let fail_download = recording(s).is_some_and(|(_, v)| v == "agents-failure")
        && id == "codex"
        && !s.setup.agents.failed_once;
    s.setup.agents.jobs.insert(
        id.into(),
        Job {
            phase: Phase::Downloading(0),
            start: None,
            fail_download,
        },
    );
}

pub(crate) fn cancel(s: &mut Desktop, id: &str) {
    if s.setup.step != Step::Agents {
        return;
    }
    let Some(r) = record(s, id) else { return };
    let next = match phase(s, id) {
        Phase::Downloading(_)
            if r["cancelled"]
                .as_array()
                .and_then(|v| v.last())
                .is_some_and(|v| v["phase"] == "cancelled" && v["provider"] == id) =>
        {
            Phase::Idle
        }
        Phase::SigningIn if r["loginCancelled"]["kind"] == "error" => Phase::SignInCancelled,
        _ => return,
    };
    s.setup.agents.jobs.insert(
        id.into(),
        Job {
            phase: next,
            ..Default::default()
        },
    );
}

pub(crate) fn sign_in(s: &mut Desktop, id: &str) {
    if s.setup.step != Step::Agents
        || record(s, id).is_none()
        || !tool(s, id).is_some_and(|t| t["installed"] == true && t["sign_in"] == "signed_out")
        || phase(s, id) == Phase::SigningIn
    {
        return;
    }
    s.setup.agent_details = None;
    s.setup.agents.jobs.insert(
        id.into(),
        Job {
            phase: Phase::SigningIn,
            ..Default::default()
        },
    );
}

fn apply(s: &mut Desktop, id: &str, field: &str) -> bool {
    let Some(r) = record(s, id) else { return false };
    let Some(t) = unique(&r[field]["tools"], id) else {
        return false;
    };
    let Some(option) = unique(&r[field]["checker_options"], id) else {
        return false;
    };
    if t["installed"] != true
        || t["runtime_source"] != "bundled"
        || connected(t) != (field == "connected")
        || option["available"] != (field == "connected")
    {
        return false;
    }
    let updates = [("tools", t.clone()), ("checker_options", option.clone())];
    let Some(mut next) = document(s).cloned() else {
        return false;
    };
    let doc = &mut next;
    if !updates
        .iter()
        .all(|(key, _)| unique(&doc[key], id).is_some())
    {
        return false;
    }
    for (key, value) in updates {
        if let Some(slot) = doc[key]
            .as_array_mut()
            .and_then(|v| v.iter_mut().find(|r| r["provider"] == id))
        {
            *slot = value
        }
    }
    if managed(s) {
        return reload(s, next, None);
    }
    s.docs.insert("setup", next);
    if field == "connected" && s.setup.picked.as_ref().is_some_and(|v| v.is_empty()) {
        s.setup.picked = Some(vec![id.into()])
    }
    true
}

fn download(s: &mut Desktop, id: &str, elapsed: f64, fail: bool) -> Phase {
    let invalid = || Phase::DownloadFailed("Try again.".into());
    let Some(events) =
        record(s, id).and_then(|r| r[if fail { "failed" } else { "download" }].as_array())
    else {
        return invalid();
    };
    let tick = (elapsed / 0.48).floor() as usize;
    let Some(last) = events.last() else {
        return invalid();
    };
    let event =
        if tick >= events.len().saturating_sub(1) || (last["phase"] == "ready" && tick >= 10) {
            last
        } else {
            &events[tick]
        };
    if event["provider"] != id {
        return invalid();
    }
    match event["phase"].as_str() {
        Some("downloading") => {
            let (Some(n), Some(total)) = (event["received"].as_u64(), event["total"].as_u64())
            else {
                return invalid();
            };
            if total == 0 || n > total {
                return invalid();
            }
            Phase::Downloading((n as f64 * 100. / total as f64).round() as u8)
        }
        Some("ready")
            if event["received"] == event["total"]
                && event["total"].as_u64().is_some_and(|v| v > 0) =>
        {
            if apply(s, id, "installed") {
                Phase::Idle
            } else {
                invalid()
            }
        }
        Some("failed") => {
            let message = event["error"].as_str().unwrap_or("Try again.").to_owned();
            s.setup.agents.failed_once = true;
            Phase::DownloadFailed(message)
        }
        _ => invalid(),
    }
}
fn login(s: &mut Desktop, id: &str) -> Phase {
    let denied = recording(s).is_some_and(|(_, v)| v == "agents-failure");
    let Some(r) = record(s, id) else {
        return Phase::Idle;
    };
    let reply = &r[if denied { "denied" } else { "login" }];
    if reply["kind"] == "result"
        && reply["ok"] == true
        && reply["provider"] == id
        && reply["sign_in"] == "signed_in"
        && apply(s, id, "connected")
    {
        return Phase::Idle;
    }
    Phase::SignInFailed(
        record(s, id)
            .and_then(|r| r[if denied { "denied" } else { "login" }]["message"].as_str())
            .unwrap_or("Try again.")
            .into(),
    )
}

pub(super) fn check(s: &mut Desktop) {
    if !active(s) || checking(s) || s.setup.step != Step::Agents {
        return;
    }
    if let Some(choice) = selection(s) {
        s.setup.agents.checking = Some((choice, None));
        s.setup.agents.confirmed = None;
        s.setup.agents.rejected = false;
    }
}

fn matches_model(s: &Desktop, choice: &Selection) -> bool {
    choice
        .model
        .split_once(':')
        .is_some_and(|(id, model)| verified(s, id, model))
}
pub(crate) fn verified(s: &Desktop, id: &str, model: &str) -> bool {
    let Some(checks) = record(s, id).and_then(|r| r["checks"].as_array()) else {
        return false;
    };
    let Some(models) = options(s, id).and_then(|v| v["models"].as_array()) else {
        return false;
    };
    let Some(efforts) = models
        .iter()
        .find(|v| v["model"] == model)
        .and_then(|v| v["efforts"].as_array())
    else {
        return false;
    };
    let effort = if efforts.iter().any(|v| v == "default") {
        "default"
    } else {
        efforts.first().and_then(Value::as_str).unwrap_or("default")
    };
    let mut found = checks
        .iter()
        .filter(|v| v["provider"] == id && v["model"] == model && v["effort"] == effort);
    let Some(check) = found.next() else {
        return false;
    };
    let result = &check["result"];
    found.next().is_none()
        && result["provider"] == id
        && result["model"] == model
        && result["verified"] == true
        && pinned(result)
        && (result["auth_mode"] == "subscription"
            || (id == "muse" && result["auth_mode"] == "native_oauth"))
}

pub(super) fn confirmed(s: &Desktop) -> bool {
    active(s)
        && s.setup
            .agents
            .confirmed
            .as_ref()
            .is_some_and(|choice| selection(s).as_ref() == Some(choice) && matches_model(s, choice))
}

pub(crate) fn poll(s: &mut Desktop, now: f64, tx: &mut rune::Tx) -> bool {
    if (!active(s) && !managed(s)) || s.setup.step != Step::Agents {
        return false;
    }
    let mut changed = false;
    let mut jobs = std::mem::take(&mut s.setup.agents.jobs);
    for (id, job) in &mut jobs {
        let elapsed = (now - *job.start.get_or_insert(now)).max(0.);
        let next = match job.phase {
            Phase::Downloading(previous) => match download(s, id, elapsed, job.fail_download) {
                Phase::Downloading(next) => Phase::Downloading(previous.max(next)),
                state => state,
            },
            Phase::SigningIn if elapsed >= 6.12 => login(s, id),
            Phase::SigningIn => Phase::SigningIn,
            _ => continue,
        };
        if matches!(next, Phase::Downloading(_) | Phase::SigningIn) {
            tx.wake_after(Duration::from_millis(40))
        }
        if next != Phase::SigningIn
            && s.setup
                .why
                .as_ref()
                .is_some_and(|v| v == &format!("browser-{id}"))
        {
            s.setup.why = None;
        }
        changed |= job.phase != next;
        job.phase = next;
    }
    s.setup.agents.jobs = jobs;
    if let Some((choice, started)) = s.setup.agents.checking.take() {
        let start = started.unwrap_or(now);
        if selection(s).as_ref() != Some(&choice) {
            return true;
        }
        if now - start < 0.12 {
            s.setup.agents.checking = Some((choice, Some(start)));
            tx.wake_after(Duration::from_secs_f64((0.12 - (now - start)).max(0.)));
        } else {
            if matches_model(s, &choice) {
                s.setup.picked = Some(choice.providers.clone());
                s.setup.agents.confirmed = Some(choice);
                s.setup.step = Step::Approval;
            } else {
                s.setup.agents.rejected = true
            }
            changed = true;
        }
    }
    changed
}

pub(crate) fn download_agent(s: &mut Desktop, id: &str) {
    if managed(s)
        && record(s, id).is_some()
        && tool(s, id).is_some_and(|v| v["installed"] == false)
        && !matches!(phase(s, id), Phase::Downloading(_))
    {
        s.setup.agents.jobs.insert(
            id.into(),
            Job {
                phase: Phase::Downloading(0),
                ..Default::default()
            },
        );
    }
}

pub(crate) fn protect(s: &mut Desktop, id: &str) -> bool {
    if !managed(s) || !tool(s, id).is_some_and(connected) {
        return false;
    }
    let Some(doc) = document(s).cloned() else {
        return false;
    };
    reload(s, doc, Some(id))
}

fn reload(s: &mut Desktop, doc: Value, add: Option<&str>) -> bool {
    let Some((source, _)) = recording(s) else {
        return false;
    };
    let Some(tools) = s.status["tools"].as_array() else {
        return false;
    };
    let governed: Vec<_> = tools
        .iter()
        .filter(|v| v["governed"] == true || v["provider"].as_str() == add)
        .map(|v| &v["provider"])
        .collect();
    let mut runs = ["runs", "alternatives"]
        .into_iter()
        .filter_map(|key| source[key].as_array())
        .flatten()
        .filter(|run| {
            run["discovery"] == doc
                && run["request"]["providers"].as_array().is_some_and(|ids| {
                    ids.len() == governed.len() && governed.iter().all(|id| ids.contains(id))
                })
        });
    let Some(next) = runs.next() else {
        return false;
    };
    if runs.next().is_some() {
        return false;
    }
    let Some(after) = Recording::activated(&next["after"]) else {
        return false;
    };
    let Some(status) = after.lookup(&["status", "--summary"]) else {
        return false;
    };
    if !status["tools"].as_array().is_some_and(|rows| {
        rows.len() == tools.len()
            && rows
                .iter()
                .all(|row| row["governed"] == governed.contains(&&row["provider"]))
    }) {
        return false;
    }
    s.status = status.clone();
    s.preview = Some(after);
    s.setup.agents.profile.as_mut().unwrap().doc = doc;
    if s.nav.current() == crate::Section::Agents {
        s.refresh()
    }
    true
}
