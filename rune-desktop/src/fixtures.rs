//! Development-only navigation through responses exported from the browser fixture bridge.
use crate::{
    Desktop, Section,
    data::{self, Documents, Query},
    startup::Route,
};
use serde::Deserialize;
use serde_json::Value;
use std::{
    path::Path,
    sync::{Arc, atomic::AtomicBool},
};

#[derive(Deserialize)]
struct Response {
    args: Vec<String>,
    #[serde(default)]
    input: Value,
    body: Value,
}
#[derive(Deserialize)]
struct Interactions {
    version: u32,
    entries: Vec<Response>,
}
fn parse_recording(doc: Value) -> Result<Vec<Response>, String> {
    let tape: Interactions =
        serde_json::from_value(doc).map_err(|_| "Invalid fixture recording")?;
    if tape.version != 1
        || tape
            .entries
            .iter()
            .any(|entry| entry.args.is_empty() || !entry.body.is_object())
    {
        return Err("Unsupported fixture recording".into());
    }
    Ok(tape.entries)
}

pub struct Recording {
    inspections: Value,
    turns: Value,
    pub(crate) saved_answers: Value,
    pub(crate) session_edits: Value,
    pub(crate) handoffs: Value,
    pub(crate) security: Value,
    pub(crate) activity_actions: Value,
    pub(crate) evidence: Value,
    storage_reviews: Value,
    setup: Value,
    entries: Vec<Response>,
}

impl Recording {
    pub(crate) fn lookup(&self, args: &[&str]) -> Option<&Value> {
        let mut matching = self
            .entries
            .iter()
            .filter(|r| r.args == args && r.input.is_null());
        let body = &matching.next()?.body;
        matching.next().is_none().then_some(body)
    }
    // Recreate the browser clock, keeping all other arguments intact. An
    // uncaptured filter is never answered with the unfiltered default.
    fn find(&self, q: &Query, period: usize) -> Option<&Value> {
        let mut input: Value = match &q.input {
            Some(raw) => serde_json::from_str(raw).ok()?,
            None => Value::Null,
        };
        let mut args = q.args.clone();
        // New local questions can push the complete simulator snapshot onto a
        // second page. Preserve provider filters and reject a different boundary.
        if q.name == "attention"
            && self.saved_answers.is_array()
            && let Some(i) = args.iter().position(|a| a == "--page")
        {
            let [_, page, flag, stamp] = &args[i..] else {
                return None;
            };
            if flag != "--as-of" || page.parse::<u64>().ok()? < 2 {
                return None;
            }
            let base = self.lookup(&args[..i].iter().map(String::as_str).collect::<Vec<_>>())?;
            if base["page"]["as_of"] != stamp.as_str()
                || base["groups"].as_array()?.len() as u64 != base["total_groups"].as_u64()?
            {
                return None;
            }
            return Some(base);
        }
        if matches!(
            q.name,
            "checks" | "checks_page" | "today" | "allowed" | "blocked"
        ) && let Some(i) = args.iter().position(|a| a == "--as-of")
        {
            *args.get_mut(i + 1)? = "2026-12-24T02:00:00Z".into();
        }
        if matches!(q.name, "items" | "task_total" | "summary") && period < 3 {
            input["timezone"] = "Asia/Saigon".into();
            input["start"] = [
                "2026-12-23T17:00:00.000Z",
                "2026-12-20T17:00:00.000Z",
                "2026-11-30T17:00:00.000Z",
            ][period]
                .into();
            input["end"] = "2026-12-24T17:00:00.000Z".into();
        }
        self.entries
            .iter()
            .find(|r| r.args == args && r.input == input)
            .map(|r| &r.body)
    }
    fn commits(&self, items: &Value) -> Option<u64> {
        let rows = items["items"].as_array()?;
        if items["total"].as_u64()? != rows.len() as u64 {
            return None;
        }
        rows.iter().try_fold(0u64, |total, item| {
            let id = item["id"].as_str()?;
            let response = self.find(
                &data::request("outcome", &["finops", "outcome", "--work-item", id]),
                0,
            )?;
            if response["kind"] != "outcome" || response["data"]["work_item_id"] != id {
                return None;
            }
            total.checked_add(response["data"]["linked"].as_u64()?)
        })
    }
    pub fn read_page(
        &self,
        s: &Desktop,
        queries: Vec<Query>,
        summary: Option<Value>,
    ) -> Result<Documents, String> {
        if s.in_setup {
            return Ok(Documents::from([
                ("setup", self.setup["setup"].clone()),
                ("options", self.setup["options"].clone()),
            ]));
        }
        let rules = (s.nav.current() == Section::Rules).then(|| s.filters.clone());
        let period = s.filters.period;
        let mut docs = data::collect(
            queries,
            rules,
            summary,
            Route::Ready,
            &AtomicBool::new(false),
            |q| {
                self.find(q, period)
                    .cloned()
                    .map(|v| vec![v])
                    .ok_or_else(|| "uncaptured".into())
            },
        )?;
        if s.nav.current() == Section::Storage {
            docs.insert("storage_reviews", self.storage_reviews.clone());
        }
        if s.nav.current() == Section::Workspace {
            docs.insert("inspections", self.inspections.clone());
            docs.insert("turns", self.turns.clone());
        }
        if s.nav.current() == Section::Costs
            && !docs.contains_key("task_total")
            && let Some(count) = docs.get("items").and_then(|doc| self.commits(&doc["data"]))
        {
            docs.insert("commits", count.into());
        }
        crate::workspace::conversation::inbox::project(s, &mut docs);
        s.task_editor.apply(&mut docs);
        Ok(docs)
    }
}

fn load_file(root: &Path, name: &str) -> Result<Value, String> {
    let path = root.join(name);
    let info = path
        .symlink_metadata()
        .map_err(|_| "Missing browser fixture")?;
    if !info.is_file() || info.len() > 32 * 1024 * 1024 {
        return Err("Invalid browser fixture".into());
    }
    serde_json::from_slice(&std::fs::read(path).map_err(|_| "Cannot read browser fixture")?)
        .map_err(|_| "Cannot parse browser fixture".into())
}

// Simulator and fixture references can collide. A simulator window gets a
// fresh state and one independent recording, never any standard documents.
pub fn simulator(root: &Path) -> Result<Desktop, String> {
    let mut tape = load_file(root, "session-simulator.json")?;
    let inspections = tape["inspections"].take();
    let turns = tape["turns"].take();
    let saved_answers = tape["savedAnswers"].take();
    let session_edits = tape["sessionEdits"].take();
    let handoffs = tape["handoffs"].take();
    let security = tape["security"].take();
    let activity_actions = tape["activityActions"].take();
    let evidence = tape["evidence"].take();
    let mut state = Desktop::default();
    crate::rules::seed(&mut state, &tape)?;
    let entries = parse_recording(tape)?;
    state.windows = cfg!(windows);
    state.scope = Route::Ready;
    state.feedback.enabled = true;
    state.nav.go(Section::Workspace);
    state.machine.fixture_now = Some(
        chrono::DateTime::parse_from_rfc3339("2026-12-24T09:00:00+07:00")
            .unwrap()
            .timestamp_millis(),
    );
    state.team_suggestions = true;
    state.preview = Some(Arc::new(Recording {
        setup: Value::Null,
        inspections,
        turns,
        saved_answers,
        session_edits,
        handoffs,
        security,
        activity_actions,
        evidence,
        storage_reviews: Value::Null,
        entries,
    }));
    if let Some(status) = state.recorded(&["status", "--summary"]) {
        state.status = status.clone();
    }
    state.badge = state
        .recorded(&["attention"])
        .and_then(|d| d["total_items"].as_u64());
    state.refresh();
    if state.error.is_some() || !state.docs.contains_key("sessions") {
        return Err("Invalid simulator session list".into());
    }
    Ok(state)
}

pub(crate) fn onboarding(root: &Path, outcome: &str) -> Result<Desktop, String> {
    let wizard = match outcome {
        "agents" | "agents-failure" => {
            let doc = load_file(root, "agents.json")?;
            if !doc["agents"].is_array() || !doc["runs"].is_array() {
                return Err("Missing agent recordings".into());
            }
            doc
        }
        "result" | "failed" | "cancelled" | "signature" => {
            let mut doc = load_file(root, "setup.json")?;
            let wizard = doc["wizard"].take();
            if !wizard[outcome].is_object() {
                return Err("Missing recorded onboarding outcome".into());
            }
            wizard
        }
        _ => return Err("Unknown onboarding outcome".into()),
    };
    if !wizard["discovery"]["tools"].is_array() {
        return Err("Missing recorded onboarding run".into());
    }
    let mut s = Desktop::default();
    s.windows = cfg!(windows);
    s.scope = Route::Ready;
    s.machine.fixture_now = Some(
        chrono::DateTime::parse_from_rfc3339("2026-12-24T09:00:00+07:00")
            .unwrap()
            .timestamp_millis(),
    );
    s.team_suggestions = true;
    s.preview = Some(Arc::new(Recording {
        setup: serde_json::json!({"setup":wizard["discovery"],"wizard":wizard,"outcome":outcome}),
        entries: vec![],
        security: Value::Null,
        activity_actions: Value::Null,
        evidence: Value::Null,
        inspections: Value::Null,
        turns: Value::Null,
        saved_answers: Value::Null,
        session_edits: Value::Null,
        handoffs: Value::Null,
        storage_reviews: Value::Null,
    }));
    s.enter_setup();
    Ok(s)
}
impl Recording {
    pub(crate) fn wizard(&self) -> Option<(&Value, &str)> {
        Some((self.setup.get("wizard")?, self.setup["outcome"].as_str()?))
    }
    pub(crate) fn simulated_folder(&self) -> Option<&str> {
        if !self.setup["support"].as_object()?.is_empty() {
            return None;
        }
        let path = self.inspections.as_array()?.first()?["path"].as_str()?;
        (!path.is_empty()
            && self
                .inspections
                .as_array()?
                .iter()
                .all(|entry| entry["path"] == path))
        .then_some(path)
    }
    pub(crate) fn activated(after: &Value) -> Option<Arc<Self>> {
        let entries = parse_recording(after.clone()).ok()?;
        let recording = Self {
            entries,
            security: after["security"].clone(),
            activity_actions: after["activityActions"].clone(),
            evidence: Value::Null,
            setup: serde_json::json!({"support": after["support"]}),
            inspections: after["inspections"].clone(),
            turns: after["turns"].clone(),
            saved_answers: Value::Null,
            session_edits: Value::Null,
            handoffs: Value::Null,
            storage_reviews: Value::Null,
        };
        let status = recording.lookup(&["status", "--summary"])?;
        if !data::valid("status", status) {
            return None;
        }
        recording.lookup(&["attention"])?["total_items"].as_u64()?;
        Some(Arc::new(recording))
    }
}

pub fn open(root: &Path) -> Result<Desktop, String> {
    let load = |name: &str| load_file(root, name);
    let pages = load("pages.json")?;
    let setup = load("setup.json")?;
    let mut data = load("interactions.json")?;
    let security = data["security"].take();
    let activity_actions = data["activityActions"].take();
    let evidence = data["evidence"].take();
    let entries = parse_recording(data)?;
    if !data::valid("status", &pages["status"]) || !setup["setup"]["tools"].is_array() {
        return Err("Invalid browser documents".into());
    }
    let mut state = Desktop::default();
    state.team_suggestions = true;
    state.windows = cfg!(windows);
    state.machine.fixture_now = Some(
        chrono::DateTime::parse_from_rfc3339("2026-12-24T09:00:00+07:00")
            .unwrap()
            .timestamp_millis(),
    );
    state.preview = Some(Arc::new(Recording {
        setup,
        security,
        activity_actions,
        evidence,
        entries,
        inspections: pages["inspections"].clone(),
        turns: pages["turns"].clone(),
        saved_answers: Value::Null,
        session_edits: Value::Null,
        handoffs: Value::Null,
        storage_reviews: pages["storage_reviews"].clone(),
    }));
    state.filters.period = 1;
    state.scope = Route::Ready;
    state.refresh();
    Ok(state)
}

pub(crate) fn preservation(root: &Path) -> Result<Desktop, String> {
    let mut state = open(root)?;
    let recording =
        Arc::get_mut(state.preview.as_mut().unwrap()).ok_or("Shared fixture profile")?;
    let status = &recording.evidence["status"];
    if !data::valid("status", status) || status["retention"]["preservation_available"] != true {
        return Err("Unavailable preservation profile".into());
    }
    let row = recording
        .entries
        .iter_mut()
        .find(|r| r.args == ["status", "--summary"] && r.input.is_null())
        .ok_or("Missing fixture status")?;
    row.body = status.clone();
    state.refresh();
    Ok(state)
}

#[cfg(feature = "fixture-preview")]
pub fn run() -> Result<(), String> {
    let executable = std::env::current_exe().map_err(|_| "Missing preview executable")?;
    let folder = executable.parent().ok_or("Missing preview folder")?;
    #[cfg(target_os = "macos")]
    let folder = folder.parent().ok_or("Missing bundle")?.join("Resources");
    let root = folder.join("fixtures");
    let sessions = std::env::args_os().any(|arg| arg == "--session-simulator");
    let wizard = std::env::args().skip(1).find_map(|arg| {
        if arg == "--onboarding" {
            Some("result".to_owned())
        } else {
            arg.strip_prefix("--onboarding=").map(str::to_owned)
        }
    });
    let copies = std::env::args_os().any(|a| a == "--preservation");
    if (sessions && wizard.is_some()) || (copies && (sessions || wizard.is_some())) {
        return Err("Choose one preview dataset".into());
    }
    let mut state = if let Some(outcome) = wizard.as_deref() {
        onboarding(&root, outcome)?
    } else if copies {
        preservation(&root)?
    } else if sessions {
        simulator(&root)?
    } else {
        open(&root)?
    };
    let mut spec = crate::spec();
    spec.title = if wizard.is_some() {
        "Catalyst Rune Preview · Onboarding simulator"
    } else if sessions {
        "Catalyst Rune Preview · Session simulator"
    } else {
        "Catalyst Rune Preview · Browser fixtures"
    };
    let app = rune::App::new(spec)
        .args([])
        .font_smoothing(crate::font_smoothing())
        .standard_menus();
    let handle = app.handle();
    app.init(move || {
        crate::app_menu::attach(&mut state, handle);
        state
    })
    .on_close_request(|s, _| s.request_close())
    .run();
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn unknown_fixture_inputs_never_dispatch_a_cli_request() {
        assert!(parse_recording(serde_json::json!({"version":2,"entries":[]})).is_err());
        assert!(
            parse_recording(
                serde_json::json!({"version":1,"entries":[{"args":["status"],"body":null}]})
            )
            .is_err()
        );
    }

    #[test]
    #[ignore = "requires the isolated offline browser export"]
    fn all_sections_use_recorded_documents_without_a_reader() {
        let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
        let mut s = super::open(&root).unwrap();
        for section in crate::navigation::ALL {
            if cfg!(windows) && section == Section::Vault {
                continue;
            }
            s.go(section);
            assert_eq!(s.nav.current(), section);
            assert!(s.reader.is_none());
            if section == Section::Costs {
                assert!(!s.docs.contains_key("commits"))
            }
            assert_eq!(s.machine.fixture_now, Some(1798077600000));
            assert!(s.error.is_none(), "{section:?} {:?}", s.error);
            assert!(!s.loading && !s.docs.is_empty(), "{section:?}");
        }
        s.go(Section::Activity);
        for mode in ["findings", "rules"] {
            s.filters.state = Some(mode.into());
            s.refresh();
            assert_eq!(s.error, None, "{mode}");
        }
        s.go(Section::Costs);
        for period in 0..3 {
            for group in ["project", "model", "work_type", "provider"] {
                s.filters.period = period;
                s.filters.cost_group = group.into();
                s.refresh();
                assert_eq!(s.error, None, "{period} {group}");
            }
        }
        s.filters.cost_item = s.docs["items"]["data"]["items"][0]["id"]
            .as_str()
            .map(str::to_owned);
        s.refresh();
        assert!(s.docs.contains_key("receipt"));
        assert!(!s.docs.contains_key("outcome"));
        s.filters.cost_item = None;
        s.filters.cost_project = "uncaptured-project".into();
        s.refresh();
        assert!(s.error.is_some());
        s.go(Section::Decisions);
        assert_eq!(s.docs["attention"]["total_items"], 34);
        s.filters.resolved = true;
        s.refresh();
        assert_eq!(s.docs["attention"]["total_items"], 7);
        s.go(Section::Workspace);
        let id = s.docs["sessions"]["sessions"][0]["session_ref"].clone();
        s.filters.session = id.as_str().map(String::from);
        s.refresh();
        assert_eq!(s.docs["timeline"]["session_ref"], id);
        s.filters.session = Some("unknown-session".into());
        s.refresh();
        assert!(s.error.is_some());
        assert!(s.reader.is_none());
        s.go(Section::Agents);
        s.enter_setup();
        assert!(s.docs["setup"]["tools"].is_array());
        s.exit_setup();
        assert_eq!(s.nav.current(), Section::Agents);
        assert!(s.docs.contains_key("status"));
    }
}
