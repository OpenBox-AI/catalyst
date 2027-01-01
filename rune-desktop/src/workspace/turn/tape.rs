//! Replay only exported browser events. No provider, project or attachment handles.
use super::{Event, Message};
use rune_argv::workspace::Kind;
use serde::Deserialize;
use serde_json::Value;
use std::{collections::HashMap, sync::Arc};

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Governance {
    question: Value,
    goal: Value,
    constraints: Vec<Value>,
    wait: Vec<Event>,
    allow: Vec<Event>,
    deny: Vec<Event>,
}
impl Governance {
    fn valid(&self, provider: &str) -> bool {
        let q = &self.question;
        let stream = |events: &[Event], expected: &[Kind]| {
            events.iter().all(|e| e.action_id.is_none())
                && events.iter().map(|e| e.kind).eq(expected.iter().copied())
                && events.first().is_some_and(|e| !e.text.trim().is_empty())
        };
        q["kind"] == "rule"
            && q["provider"] == provider
            && ["summary", "reason", "target", "question_id", "asked_at"]
                .iter()
                .all(|k| q[*k].as_str().is_some_and(|v| !v.trim().is_empty()))
            && self.goal["revision"].as_u64().is_some_and(|n| n > 0)
            && self.goal["status"] == "active"
            && self.goal["text"].is_string()
            && self.constraints.iter().any(|c| {
                c["authority"] == "accepted" && c["released"] == false && c["text"].is_string()
            })
            && stream(&self.wait, &[Kind::Text])
            && stream(&self.allow, &[Kind::Text, Kind::Completed])
            && stream(&self.deny, &[Kind::Text, Kind::Completed])
    }
}

#[derive(Deserialize)]
struct Recording {
    governance: Option<Governance>,
    #[serde(rename = "readContext")]
    read_context: Value,
    entries: Vec<Value>,
    capabilities: Vec<String>,
    scenarios: HashMap<String, Vec<Event>>,
}

impl Recording {
    fn valid(&self, provider: &str) -> bool {
        if self.read_context != serde_json::json!({"kind":"unsupported","reason":"browser"}) {
            return false;
        }
        if self.governance.as_ref().is_some_and(|g| !g.valid(provider)) {
            return false;
        }
        let skill = match provider {
            "codex" => "$",
            "claude-code" => "/",
            _ => return false,
        };
        if !["catalog", "cancel"]
            .iter()
            .all(|name| self.capabilities.iter().any(|c| c == name))
            || self.entries.len() != 3
        {
            return false;
        }
        for (trigger, label) in [("/", "compact"), (skill, "review"), (skill, "explain")] {
            if !self.entries.iter().any(|entry| {
                entry["trigger"] == trigger
                    && entry["label"] == label
                    && entry["enabled"] == true
                    && entry["id"] == format!("{provider}{trigger}{label}")
                    && entry["description"].is_string()
            }) {
                return false;
            }
        }
        // Validate action pairing and terminal states before exposing the recording.
        let matches = |name: &str, expected: &[(Kind, Option<&str>)]| {
            self.scenarios.get(name).is_some_and(|events| {
                events
                    .iter()
                    .map(|e| (e.kind, e.action_id.as_deref()))
                    .eq(expected.iter().copied())
            })
        };
        let text = (Kind::Text, None);
        let done = (Kind::Completed, None);
        let mut tools = [
            text,
            (Kind::ToolStart, Some("read")),
            (Kind::ToolResult, Some("read")),
            text,
            (Kind::ToolStart, Some("check")),
            (Kind::ToolResult, Some("check")),
            text,
            done,
        ];
        if !["read", "review", "explain"]
            .iter()
            .all(|name| matches(name, &tools))
        {
            return false;
        }
        tools[7] = (Kind::Permission, Some("edit"));
        ["edit", "reviewEdit", "explainEdit"]
            .iter()
            .all(|key| matches(key, &tools))
            && matches("allow", &[(Kind::Patch, Some("edit")), text, done])
            && matches("deny", &[text, done])
            && matches("compact", &[text, done])
            && matches("cancel", &[(Kind::Cancelled, None)])
    }
}

#[derive(Default)]
enum Pause {
    #[default]
    None,
    Permission,
    Rule(Arc<()>),
}

pub(in crate::workspace) struct Run {
    pub path: String,
    pub provider: String,
    pub messages: Vec<Message>,
    pub revision: std::sync::Arc<()>,
    recording: Recording,
    queue: std::vec::IntoIter<Event>,
    pause: Pause,
    opening_rule: bool,
    linked: bool,
}

fn requests_edit(text: &str) -> bool {
    text.split(|c: char| !c.is_ascii_alphanumeric() && c != '_')
        .any(|word| {
            ["edit", "change", "fix", "update", "apply", "write"]
                .iter()
                .any(|keyword| word.eq_ignore_ascii_case(keyword))
        })
}

impl Run {
    pub fn new(turns: &Value, path: &str, provider: &str) -> Option<Self> {
        let mut rows = turns
            .as_array()?
            .iter()
            .filter(|row| row["path"] == path && row["provider"] == provider);
        let row = rows.next()?;
        if path.trim().is_empty() || rows.next().is_some() {
            return None;
        }
        let recording = Recording::deserialize(row).ok()?;
        if !recording.valid(provider) {
            return None;
        }
        Some(Self {
            path: path.into(),
            provider: provider.into(),
            recording,
            messages: Vec::new(),
            revision: Default::default(),
            queue: Default::default(),
            pause: Pause::None,
            opening_rule: false,
            linked: false,
        })
    }

    pub fn reload(&mut self, fresh: Run) {
        if self.provider == "codex"
            && fresh.provider == self.provider
            && fresh.path == self.path
            && !self.busy()
            && fresh
                .recording
                .capabilities
                .iter()
                .any(|cap| cap == "reload")
        {
            if self.recording.entries != fresh.recording.entries {
                self.revision = fresh.revision;
            }
            self.recording = fresh.recording;
        }
    }
    // The simulator has no project reader. Never resolve its path on this machine.
    pub fn context_failure(&self) -> Option<&'static str> {
        let reply = &self.recording.read_context;
        (reply["kind"] == "unsupported" && reply["reason"] == "browser")
            .then_some("Couldn’t verify that project file or line range. Check the path.")
    }
    pub fn entries(&self) -> &[Value] {
        &self.recording.entries
    }

    pub fn busy(&self) -> bool {
        !matches!(self.pause, Pause::None) || self.has_events()
    }

    pub fn permission(&self) -> bool {
        matches!(self.pause, Pause::Permission)
    }
    pub fn has_events(&self) -> bool {
        self.queue.len() > 0
    }
    pub fn question(&self) -> Option<&Value> {
        if !matches!(self.pause, Pause::Rule(_)) {
            return None;
        }
        Some(&self.recording.governance.as_ref()?.question)
    }
    pub fn linked_goal(&self) -> Option<(&Value, &[Value])> {
        if !self.linked {
            return None;
        }
        let g = self.recording.governance.as_ref()?;
        Some((&g.goal, &g.constraints))
    }
    pub fn decision_key(&self) -> Option<Arc<()>> {
        match &self.pause {
            Pause::Rule(key) => Some(key.clone()),
            _ => None,
        }
    }
    pub fn answer_rule(&mut self, key: &Arc<()>, allow: bool) -> bool {
        let Pause::Rule(current) = &self.pause else {
            return false;
        };
        let Some(g) = self.recording.governance.as_ref() else {
            return false;
        };
        if !Arc::ptr_eq(key, current) || !g.valid(&self.provider) {
            return false;
        }
        self.pause = Pause::None;
        self.queue = if allow { &g.allow } else { &g.deny }.clone().into_iter();
        true
    }
    fn enqueue(&mut self, message: &str, args: &str, scenario: &str) {
        let protected = args
            .split(|c: char| !c.is_ascii_alphanumeric() && c != '_')
            .any(|w| w.eq_ignore_ascii_case("protected"));
        let events = if let Some(g) = self.recording.governance.as_ref().filter(|_| protected) {
            self.opening_rule = true;
            &g.wait
        } else {
            &self.recording.scenarios[scenario]
        };
        self.queue = events.clone().into_iter();
        self.messages.push(Message::User(message.into()));
    }

    pub fn send(&mut self, text: &str) -> Result<(), String> {
        self.send_with_attachments(text, false)
    }

    pub fn send_with_attachments(
        &mut self,
        text: &str,
        has_attachments: bool,
    ) -> Result<(), String> {
        if self.busy() {
            return Err("Wait for this turn to finish or stop it first.".into());
        }
        let scenario = self.scenario(text, has_attachments)?;
        self.enqueue(text, text, scenario);
        Ok(())
    }

    pub fn invoke(&mut self, text: &str, label: &str, args: &str) -> Result<(), String> {
        if self.busy() {
            return Err("Wait for this turn to finish or stop it first.".into());
        }
        let scenario = match (label, requests_edit(args)) {
            ("review", true) => "reviewEdit",
            ("explain", true) => "explainEdit",
            ("compact" | "review" | "explain", _) => label,
            _ => return Err("This choice changed or is unavailable. Select it again.".into()),
        };
        self.enqueue(text, args, scenario);
        Ok(())
    }
    fn scenario(&self, text: &str, has_attachments: bool) -> Result<&'static str, String> {
        if text.trim().is_empty() && !has_attachments {
            return Err("Enter a message or attach a file.".into());
        }
        if crate::workspace::new_chat::has_command(text, &self.provider) {
            return Err("Select a command or skill from the suggestions before sending.".into());
        }
        Ok(if requests_edit(text) { "edit" } else { "read" })
    }

    pub fn step(&mut self) {
        if let Some(event) = self.queue.next() {
            if std::mem::take(&mut self.opening_rule) {
                self.linked = true;
                self.pause = Pause::Rule(Arc::new(()));
            } else if event.kind == Kind::Permission {
                self.pause = Pause::Permission;
            }
            self.messages.push(Message::Event(event));
        }
    }

    pub fn decide(&mut self, allow: bool) {
        if self.permission() {
            self.pause = Pause::None;
            let scenario = if allow { "allow" } else { "deny" };
            self.queue = self.recording.scenarios[scenario].clone().into_iter();
        }
    }

    pub fn stop(&mut self) {
        if self.busy() {
            self.pause = Pause::None;
            self.opening_rule = false;
            self.queue = self.recording.scenarios["cancel"].clone().into_iter();
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn edit_keywords_follow_javascript_ascii_word_boundaries() {
        for text in [
            "EDIT",
            "change?",
            "éfixé",
            "please update",
            "re-apply",
            "write!",
        ] {
            assert!(requests_edit(text), "{text}");
        }
        for text in [
            "editor", "changes", "fix_2", "update3", "reapply", "rewrite",
        ] {
            assert!(!requests_edit(text), "{text}");
        }
    }

    #[test]
    fn unavailable_or_incomplete_recordings_cannot_start() {
        for doc in [
            Value::Null,
            serde_json::json!([{"path":"p","provider":"codex"}]),
        ] {
            assert!(Run::new(&doc, "p", "codex").is_none());
        }
    }

    fn replay(run: &mut Run, scenario: &Value) {
        for expected in scenario.as_array().unwrap() {
            let count = run.messages.len();
            assert!(run.busy());
            run.step();
            assert_eq!(run.messages.len(), count + 1);
            let Message::Event(event) = &run.messages[count] else {
                panic!()
            };
            assert_eq!(expected["type"], serde_json::to_value(event.kind).unwrap());
            assert_eq!(expected["text"], event.text);
            assert_eq!(expected["actionId"].as_str(), event.action_id.as_deref());
        }
    }

    #[test]
    #[ignore = "requires exported browser Workspace recordings"]
    fn recorded_turns_match_provider_and_project_and_resolve_once() {
        let path = std::env::var_os("RUNE_DOCUMENTS").unwrap();
        let pages: Value = serde_json::from_slice(&std::fs::read(path).unwrap()).unwrap();
        let turns = &pages["turns"];
        let rows = turns.as_array().unwrap();
        for provider in ["claude-code", "codex"] {
            assert!(rows.iter().any(|row| row["provider"] == provider));
        }
        for row in rows {
            let path = row["path"].as_str().unwrap();
            let provider = row["provider"].as_str().unwrap();
            let mut run = Run::new(turns, path, provider).unwrap();
            assert_eq!(run.path, path);
            assert_eq!(run.provider, provider);
            assert!(Run::new(turns, path, "muse").is_none());
            assert!(Run::new(&serde_json::json!([row, row]), path, provider).is_none());
            let mut untrusted = row.clone();
            untrusted["readContext"] = serde_json::json!({"kind":"context","text":"untrusted"});
            assert!(Run::new(&Value::Array(vec![untrusted]), path, provider).is_none());
            let mut broken = row.clone();
            broken["scenarios"]["allow"][0]["actionId"] = "wrong".into();
            assert!(Run::new(&Value::Array(vec![broken]), path, provider).is_none());
            let scenarios = &row["scenarios"];
            for text in ["  ", "/unknown", "/compact extra", "/compact /compact"] {
                assert!(run.send(text).is_err());
            }
            assert!(run.messages.is_empty());
            assert!(run.send_with_attachments("/compact", true).is_err());
            run.send_with_attachments("", true).unwrap();
            replay(&mut run, &scenarios["read"]);
            assert_eq!(run.entries(), row["entries"].as_array().unwrap());
            run.send("read").unwrap();
            assert!(matches!(run.messages.last(), Some(Message::User(s)) if s == "read"));
            run.decide(true);
            replay(&mut run, &scenarios["read"]);
            assert!(!run.busy());
            for decision in ["deny", "allow", "cancel"] {
                run.send("fix it").unwrap();
                assert!(run.send("duplicate").is_err());
                replay(&mut run, &scenarios["edit"]);
                assert!(run.permission());
                let count = run.messages.len();
                run.step();
                assert_eq!(run.messages.len(), count);
                assert!(run.send("duplicate").is_err());
                if decision == "cancel" {
                    run.stop()
                } else {
                    run.decide(decision == "allow")
                }
                assert!(!run.permission());
                run.decide(decision != "allow");
                replay(&mut run, &scenarios[decision]);
                assert!(!run.busy());
            }
            run.send("edit").unwrap();
            run.step();
            run.stop();
            run.stop();
            replay(&mut run, &scenarios["cancel"]);
            for entry in row["entries"].as_array().unwrap() {
                let label = entry["label"].as_str().unwrap();
                let token = format!("{}{label}", entry["trigger"].as_str().unwrap());
                assert!(run.send(&token).is_err());
                run.invoke(&token, label, "").unwrap();
                replay(&mut run, &scenarios[label]);
                assert!(!run.busy());
            }
        }
    }
}

#[cfg(test)]
#[test]
fn preview_rejects_event_types_outside_the_host_protocol() {
    let event = serde_json::json!({"type":"unknownEvent","text":"ignored"});
    assert!(serde_json::from_value::<Event>(event).is_err());
}

#[cfg(test)]
mod governance_tests {
    use super::*;

    #[test]
    #[ignore = "requires an isolated Workspace governance recording"]
    fn rule_answers_are_one_shot_scoped_to_the_same_chat_and_question() {
        let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
        let tape: Value =
            serde_json::from_slice(&std::fs::read(root.join("session-simulator.json")).unwrap())
                .unwrap();
        let turns = &tape["turns"];
        let mut count = 0;
        for row in turns.as_array().unwrap() {
            let path = row["path"].as_str().unwrap();
            let provider = row["provider"].as_str().unwrap();
            let fresh = || Run::new(turns, path, provider).unwrap();
            let mut a = fresh();
            let mut b = fresh();
            for run in [&mut a, &mut b] {
                run.send("FIX a Protected file").unwrap();
                run.step();
                assert!(run.busy() && !run.permission());
                assert_eq!(run.question().unwrap()["provider"], provider);
                assert!(run.send("retry").is_err());
                run.decide(true);
                assert!(run.question().is_some());
            }
            let old = a.decision_key().unwrap();
            assert!(!b.answer_rule(&old, true));
            assert!(a.answer_rule(&old, false));
            assert!(!a.answer_rule(&old, true));
            a.step();
            a.step();
            assert!(!a.busy());
            assert!(
                matches!(&a.messages[2],Message::Event(e) if e.text.contains("kept the simulated request blocked"))
            );
            a.send("protected").unwrap();
            a.step();
            assert!(!a.answer_rule(&old, true));
            let key = a.decision_key().unwrap();
            a.stop();
            assert!(!a.answer_rule(&key, true));
            a.step();
            assert!(!a.busy());
            let key = b.decision_key().unwrap();
            assert!(b.answer_rule(&key, true));
            b.step();
            b.step();
            assert!(
                matches!(&b.messages[2],Message::Event(e) if e.text.contains("allowed the simulated request once"))
            );
            assert!(!b.busy());
            b.send("unprotected protected_file").unwrap();
            b.step();
            assert!(b.question().is_none());
            let mut broken = row.clone();
            broken["governance"]["question"]["provider"] = "wrong".into();
            assert!(Run::new(&serde_json::json!([broken]), path, provider).is_none());
            count += 1;
        }
        assert!(count >= 2);
    }
}
