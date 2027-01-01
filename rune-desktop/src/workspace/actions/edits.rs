//! Edits to one chat's goal, rules and protected files. A live window sends
//! each step to the CLI in order and stops at the first refusal. The offline
//! simulator acknowledges the same steps and returns the original chat.
use super::*;
use serde_json::json;
use std::collections::VecDeque;

#[cfg(test)]
#[path = "edit_tests.rs"]
mod edit_tests;

/// One edit at a time, whichever part of the chat it is for.
pub(in crate::workspace) const CHANGE: &str = "session";

#[derive(Clone, Copy)]
pub(in crate::workspace) enum Change<'a> {
    Goal(&'a str),
    Add(&'a str),
    Edit(&'a str, &'a str),
    Remove(&'a str),
    Protect(&'a str),
    Unprotect(&'a str),
    Release,
}

#[derive(Debug, PartialEq)]
struct Step {
    args: Vec<String>,
    input: Option<Value>,
}
impl Step {
    fn session(id: &str, group: &str, verb: &str, text: Option<&str>) -> Self {
        let args = ["session", group, verb, "--session", id]
            .into_iter()
            .chain(text)
            .map(str::to_owned)
            .collect();
        Self { args, input: None }
    }
    fn protection(doc: &Value, verb: &str, mut input: Value) -> Self {
        input["session_ref"] = reference(doc).into();
        input["expected_revision"] = doc["protection"]["revision"].clone();
        Self {
            args: vec!["session".into(), "protection".into(), verb.into()],
            input: Some(input),
        }
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    fn matches(&self, record: &Value) -> bool {
        if record["unchanged"] != true
            || record["result"]["kind"] != "result"
            || record["result"]["ok"] != true
            || record["result"]["body"]["event"] != "result"
            || record["result"]["body"]["ok"] != true
            || record["result"]["body"]["schema_version"] != 1
        {
            return false;
        }
        let mut args = record["args"].clone();
        let mut input = record["stdin"].clone();
        // The simulator varies only user-entered text and path lists. Keep
        // session identity, revision, operation order and removal IDs exact.
        match (self.args[1].as_str(), self.args[2].as_str()) {
            ("goal", "set") | ("constraint", "add") => {
                if !args[5].is_string() {
                    return false;
                }
                args[5] = self.args[5].clone().into();
            }
            ("protection", "set") => {
                if !input["paths"].is_array() {
                    return false;
                }
                input["paths"] = self.input.as_ref().unwrap()["paths"].clone();
            }
            _ => {}
        }
        args == json!(self.args) && input == *self.input.as_ref().unwrap_or(&Value::Null)
    }
}
fn editable<'a>(doc: &'a Value, uid: &str) -> Option<&'a Value> {
    let mut records = array(&doc["constraints"])
        .iter()
        .filter(|v| v["uid"] == uid);
    let item = records.next()?;
    if uid.is_empty()
        || records.next().is_some()
        || item["released"] != false
        || locked(item).is_some()
        || field(item, "id").is_empty()
    {
        return None;
    }
    Some(item)
}
fn plan(doc: &Value, change: Change<'_>) -> Option<(&'static str, Vec<Step>)> {
    let id = doc["session_id"].as_str()?;
    let add = |text: &str| Step::session(id, "constraint", "add", Some(text.trim()));
    let remove = |item: &Value| Step::session(id, "constraint", "remove", Some(field(item, "id")));
    let active = doc["goal"]["status"] != "released";
    Some(match change {
        Change::Goal(text)
            if !text.trim().is_empty()
                && (!active || text.trim() != field(&doc["goal"], "text")) =>
        {
            (
                "goal",
                vec![Step::session(id, "goal", "set", Some(text.trim()))],
            )
        }
        Change::Add(text) if !text.trim().is_empty() => ("add", vec![add(text)]),
        Change::Edit(uid, text) => {
            let item = editable(doc, uid)?;
            if text.trim().is_empty() || text.trim() == field(item, "text") {
                return None;
            }
            ("edit", vec![add(text), remove(item)])
        }
        Change::Remove(uid) => ("remove", vec![remove(editable(doc, uid)?)]),
        Change::Protect(text) => {
            let paths: Vec<_> = text
                .split('\n')
                .map(str::trim)
                .filter(|v| !v.is_empty())
                .collect();
            if paths.is_empty()
                || paths.len() > remaining(doc)?
                || !paths.iter().all(|p| protection_path(p))
            {
                return None;
            }
            (
                "protect",
                vec![Step::protection(
                    doc,
                    "set",
                    json!({"paths":paths,"lifetime":"until_session_end"}),
                )],
            )
        }
        Change::Unprotect(id) => {
            remaining(doc)?;
            if !array(&doc["protection"]["presets"])
                .iter()
                .any(|v| v["id"] == id && v["status"] == "active")
            {
                return None;
            }
            (
                "unprotect",
                vec![Step::protection(doc, "remove", json!({"id":id}))],
            )
        }
        Change::Release if active => ("release", vec![Step::session(id, "goal", "release", None)]),
        _ => return None,
    })
}

pub(super) fn protection_pending(s: &Desktop, doc: &Value) -> bool {
    s.workspace
        .protection_saved
        .as_ref()
        .is_some_and(|(id, revision)| {
            id == reference(doc) && doc["protection"]["revision"] == *revision
        })
}
/// The chat a live window can edit now.
fn live(s: &Desktop) -> Option<&Value> {
    if !s.can_change() || s.closed || s.changes.busy(CHANGE) || menu(s).is_none() {
        return None;
    }
    detail(s)
}
/// Runs the steps in order. `done` learns whether all of them went through.
fn run(
    s: &mut Desktop,
    mut steps: VecDeque<Step>,
    done: impl FnOnce(&mut Desktop, bool) + Send + 'static,
) {
    let Some(step) = steps.pop_front() else {
        done(s, true);
        return;
    };
    let args: Vec<&str> = step.args.iter().map(String::as_str).collect();
    s.change(CHANGE, &args, step.input, move |s, answer| match answer {
        Ok(doc) if doc["event"] == "result" && doc["ok"] == true => run(s, steps, done),
        Ok(_) => {
            s.changes
                .distrust(CHANGE, "Couldn’t save this change. Try again.");
            done(s, false)
        }
        Err(_) => done(s, false),
    });
}
/// Reads the chat again and leaves an open dialog as the developer had it.
fn reread(s: &mut Desktop) {
    let open = s.workspace.action.take();
    s.reload();
    s.workspace.action = open;
}
/// Sends an edit. Its dialog closes only once every step went through.
fn apply(s: &mut Desktop, change: Change<'_>) {
    let Some(doc) = live(s) else { return };
    let protection = matches!(change, Change::Protect(_) | Change::Unprotect(_));
    let rule = match change {
        Change::Add(_) => Some("created"),
        Change::Edit(..) => Some("edited"),
        _ => None,
    };
    if protection && protection_pending(s, doc) {
        return;
    }
    let Some((_, steps)) = plan(doc, change) else {
        return;
    };
    let id = reference(doc).to_owned();
    let revision = doc["protection"]["revision"].as_u64();
    run(s, steps.into(), move |s, saved| {
        if saved && let Some(action) = rule {
            s.track("rule_changed", json!({"action":action}))
        }
        if s.nav.current() != crate::Section::Workspace || s.filters.session.as_deref() != Some(&id)
        {
            return;
        }
        if saved {
            // The next protection change needs the revision this one made.
            if protection && let Some(revision) = revision {
                s.workspace.protection_saved = Some((id, revision));
            }
            s.workspace.menu = None;
            s.workspace.action = None;
            s.workspace.side.goal_saved();
        }
        // A rule is added before the old one is removed, so a refusal can
        // still have changed something.
        reread(s);
    });
}
/// Sends one edit from the panel beside the chat, which has no dialog.
pub(in crate::workspace) fn send(s: &mut Desktop, change: Change<'_>) {
    if s.workspace.action.is_some() || !supported(s, change) {
        return;
    }
    if live(s).is_some() {
        apply(s, change);
    } else {
        #[cfg(any(test, feature = "fixture-preview"))]
        reload(s, false);
    }
}
/// The chat that can take this task over, if the chosen one still can.
fn recipient<'a>(s: &Desktop, doc: &Value, form: &'a Dialog) -> Option<&'a str> {
    let to = form.to.as_deref().filter(|to| !to.is_empty())?;
    (form.kind == Edit::Handoff
        && form.receipt.is_none()
        && form.reference == reference(doc)
        && to != field(doc, "session_id")
        && handoff::candidates(s, doc)
            .iter()
            .filter(|row| field(row, "session_id") == to)
            .count()
            == 1)
        .then_some(to)
}
fn receipt_fits(reply: &Value, from: &str, to: &str) -> bool {
    reply["schema_version"] == 1
        && reply["from"] == from
        && reply["to"] == to
        && reply["goal_set"].is_boolean()
        && reply["already"].is_u64()
        && reply["added"]
            .as_array()
            .is_some_and(|added| added.iter().all(Value::is_string))
}
fn hand_over(s: &mut Desktop) {
    let Some(doc) = live(s) else { return };
    let Some(form) = s.workspace.action.as_ref() else {
        return;
    };
    let Some(to) = recipient(s, doc, form).map(str::to_owned) else {
        return;
    };
    let from = field(doc, "session_id").to_owned();
    let chat = reference(doc).to_owned();
    let args = ["session", "handoff", "--from", &from, "--to", &to];
    let (sent, taker) = (from.clone(), to.clone());
    s.change(CHANGE, &args, None, move |s, answer| {
        let Ok(reply) = answer else { return };
        if !receipt_fits(&reply, &sent, &taker) {
            s.changes.distrust(
                CHANGE,
                "Couldn’t confirm the handover. Check the other chat before trying again.",
            );
            return;
        }
        if let Some(form) = s
            .workspace
            .action
            .as_mut()
            .filter(|form| form.kind == Edit::Handoff && form.reference == chat)
        {
            form.receipt = Some(reply);
            form.picker = false;
        }
        if s.nav.current() == crate::Section::Workspace {
            reread(s);
        }
    });
}

#[cfg(any(test, feature = "fixture-preview"))]
fn source(s: &Desktop) -> Option<(&crate::fixtures::Recording, &Value)> {
    if s.reader.is_some() || s.closed || s.scope != Route::Ready || s.loading || menu(s).is_none() {
        return None;
    }
    let tape = s.preview.as_deref()?;
    let doc = detail(s)?;
    let before = tape.lookup(&["session", "show", "--session-ref", reference(doc)])?;
    if [
        "session_ref",
        "session_id",
        "project_root",
        "tool",
        "goal",
        "constraints",
        "protection",
        "prompt_revision",
    ]
    .iter()
    .any(|k| before[*k] != doc[*k])
    {
        return None;
    }
    Some((tape, doc))
}
#[cfg(any(test, feature = "fixture-preview"))]
fn receipt<'a>(s: &'a Desktop, form: &Dialog) -> Option<&'a Value> {
    let (tape, doc) = source(s)?;
    let from = field(doc, "session_id");
    let to = recipient(s, doc, form)?;
    let mut records = array(&tape.handoffs)
        .iter()
        .filter(|v| v["from"] == from && v["to"] == to);
    let reply = &records.next()?["reply"];
    (records.next().is_none() && receipt_fits(reply, from, to)).then_some(reply)
}
pub(in crate::workspace) fn supported(s: &Desktop, change: Change<'_>) -> bool {
    if let Some(doc) = live(s) {
        let protection = matches!(change, Change::Protect(_) | Change::Unprotect(_));
        return !(protection && protection_pending(s, doc)) && plan(doc, change).is_some();
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    return simulated(s, change);
    #[cfg(not(any(test, feature = "fixture-preview")))]
    false
}
#[cfg(any(test, feature = "fixture-preview"))]
fn simulated(s: &Desktop, change: Change<'_>) -> bool {
    let Some((tape, doc)) = source(s) else {
        return false;
    };
    if matches!(change, Change::Protect(_) | Change::Unprotect(_)) && protection_pending(s, doc) {
        return false;
    }
    let Some((action, steps)) = plan(doc, change) else {
        return false;
    };
    let mut supplied = array(&tape.session_edits)
        .iter()
        .filter(|r| r["session_ref"] == reference(doc) && r["action"] == action);
    let Some(row) = supplied.next() else {
        return false;
    };
    let captured = array(&row["steps"]);
    supplied.next().is_none()
        && captured.len() == steps.len()
        && steps
            .iter()
            .zip(captured)
            .all(|(step, record)| step.matches(record))
}
fn draft(form: &Dialog) -> Option<Change<'_>> {
    let text = &form.draft.text;
    Some(match form.kind {
        Edit::Goal => Change::Goal(text),
        Edit::NewRule => Change::Add(text),
        Edit::ExistingRule => Change::Edit(form.rule.as_deref()?, text),
        Edit::Protect => Change::Protect(text),
        Edit::Release => Change::Release,
        Edit::Handoff => return None,
    })
}
pub(super) fn enabled(s: &Desktop) -> bool {
    let Some(form) = s.workspace.action.as_ref() else {
        return false;
    };
    if form.kind == Edit::Handoff {
        if let Some(doc) = live(s) {
            return recipient(s, doc, form).is_some();
        }
        #[cfg(any(test, feature = "fixture-preview"))]
        return receipt(s, form).is_some();
        #[cfg(not(any(test, feature = "fixture-preview")))]
        return false;
    }
    detail(s).is_some_and(|d| reference(d) == form.reference)
        && draft(form).is_some_and(|change| supported(s, change))
}
#[cfg(any(test, feature = "fixture-preview"))]
fn reload(s: &mut Desktop, protection: bool) {
    if protection
        && let Some(doc) = detail(s)
        && let Some(rev) = doc["protection"]["revision"].as_u64()
    {
        s.workspace.protection_saved = Some((reference(doc).into(), rev));
    }
    s.workspace.menu = None;
    s.workspace.action = None;
    s.refresh();
}
pub(super) fn confirm(s: &mut Desktop) {
    if live(s).is_some() {
        if !enabled(s) {
            return;
        }
        let form = s.workspace.action.take().expect("enabled needs a dialog");
        let change = draft(&form);
        let Some(change) = change else {
            s.workspace.action = Some(form);
            hand_over(s);
            return;
        };
        // `menu` needs no open dialog, so the edit can borrow this one.
        apply(s, change);
        s.workspace.action = Some(form);
    } else {
        #[cfg(any(test, feature = "fixture-preview"))]
        acknowledge(s);
    }
}
#[cfg(any(test, feature = "fixture-preview"))]
fn acknowledge(s: &mut Desktop) {
    if let Some(result) = s
        .workspace
        .action
        .as_ref()
        .and_then(|form| receipt(s, form))
        .cloned()
    {
        let mut form = s.workspace.action.take().unwrap();
        form.receipt = Some(result);
        form.picker = false;
        s.refresh();
        if detail(s).is_some_and(|d| reference(d) == form.reference) {
            s.workspace.action = Some(form);
        }
        return;
    }
    if enabled(s) {
        let protection = s
            .workspace
            .action
            .as_ref()
            .is_some_and(|d| d.kind == Edit::Protect);
        reload(s, protection);
    }
}
pub(super) fn remove(s: &mut Desktop, session: &str, target: Change<'_>) {
    if s.workspace.action.is_some()
        || s.workspace.status_help.is_some()
        || detail(s).is_none_or(|v| reference(v) != session)
    {
        return;
    }
    if live(s).is_some() {
        apply(s, target);
    } else {
        #[cfg(any(test, feature = "fixture-preview"))]
        if s.workspace.goal && full_session(s) {
            let protection = matches!(target, Change::Unprotect(_));
            if supported(s, target) {
                reload(s, protection);
            }
        }
    }
}
/// Why the last edit was not saved.
pub(in crate::workspace) fn error(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let failure = s.changes.error(CHANGE)?;
    let words = crate::changes::in_app_words(failure.text());
    Some(crate::shell::error_note(words, p, k).w_full())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn simulator() -> Desktop {
        let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
        crate::fixtures::simulator(&root).unwrap()
    }
    #[test]
    #[ignore = "requires isolated session editor recordings"]
    fn every_edit_has_a_matching_receiving_contract_and_ordered_rule_replacement() {
        let mut s = simulator();
        let rows = s.docs["sessions"]["sessions"].as_array().unwrap().clone();
        let mut seen = HashSet::new();
        for row in &rows {
            s.filters.session = Some(reference(row).into());
            s.refresh();
            let doc = detail(&s).unwrap();
            seen.insert(field(row, "tool"));
            for change in [
                Change::Goal("Updated goal"),
                Change::Add("Keep files local"),
                Change::Edit("u1", "Check the result"),
                Change::Remove("u1"),
                Change::Protect("docs/**\nsrc/*.rs"),
                Change::Unprotect(field(&doc["protection"]["presets"][0], "id")),
                Change::Release,
            ] {
                assert!(supported(&s, change));
                let (name, steps) = plan(doc, change).unwrap();
                for step in &steps {
                    let cmd = rune_argv::validate(&step.args).unwrap();
                    assert!(cmd.mutating);
                    let stdin = step.input.as_ref().map(|v| v.to_string());
                    rune_argv::validate_input(&cmd, stdin.as_deref()).unwrap();
                }
                if name == "edit" {
                    assert_eq!(steps[0].args[2], "add");
                    assert_eq!(steps[1].args[2], "remove");
                    assert_eq!(steps[1].args[5], "C-1");
                }
            }
            assert!(!supported(&s, Change::Remove("u2")));
            assert!(!supported(&s, Change::Edit("u2", "not editable")));
            assert!(!supported(&s, Change::Protect(&"a\n".repeat(32))));
            assert!(!supported(&s, Change::Protect("../outside")));
            assert!(!supported(&s, Change::Unprotect("wrong-id")));
            assert!(!supported(&s, Change::Goal(field(&doc["goal"], "text"))));
        }
        assert_eq!(seen, HashSet::from(["claude-code", "codex"]));
    }

    #[test]
    #[ignore = "requires isolated session editor recordings"]
    fn rejected_and_stale_edits_stay_in_the_dialog() {
        let mut s = simulator();
        s.filters.session = Some(reference(&s.docs["sessions"]["sessions"][0]).into());
        s.refresh();
        begin(&mut s, Edit::Goal, None);
        s.workspace.action.as_mut().unwrap().draft = TextEdit::new("Another goal");
        assert!(enabled(&s));
        let generation = s.generation;
        s.scope = Route::Restored;
        confirm(&mut s);
        assert!(s.workspace.action.is_some());
        s.scope = Route::Ready;
        s.docs.get_mut("session_detail").unwrap()["goal"]["revision"] = json!(300);
        confirm(&mut s);
        assert!(s.workspace.action.is_some());
        assert_eq!(s.generation, generation);
        s.docs.get_mut("session_detail").unwrap()["goal"]["revision"] = json!(2);
        let tape = std::sync::Arc::get_mut(s.preview.as_mut().unwrap()).unwrap();
        let entry = tape
            .session_edits
            .as_array_mut()
            .unwrap()
            .iter_mut()
            .find(|e| {
                e["action"] == "goal" && e["session_ref"].as_str() == s.filters.session.as_deref()
            })
            .unwrap();
        entry["steps"][0]["result"]["ok"] = false.into();
        confirm(&mut s);
        assert_eq!(
            s.workspace.action.as_ref().unwrap().draft.text,
            "Another goal"
        );
        assert_eq!(s.generation, generation);
    }

    #[test]
    #[ignore = "requires isolated handoff recordings"]
    fn handoffs_require_a_unique_matching_pair_and_secondary_actions() {
        let mut s = simulator();
        let rows = s.docs["sessions"]["sessions"].as_array().unwrap().clone();
        let records = s.preview.as_ref().unwrap().handoffs.clone();
        assert_eq!(array(&records).len(), 16);
        for (index, record) in array(&records).iter().enumerate() {
            let row = rows
                .iter()
                .find(|row| row["session_id"] == record["from"])
                .unwrap();
            s.filters.session = Some(reference(row).into());
            s.refresh();
            begin(&mut s, Edit::Handoff, None);
            let choose = |s: &mut Desktop, key| {
                s.workspace.action.as_mut().unwrap().to = Some(field(record, key).into())
            };
            choose(&mut s, "from");
            assert!(!enabled(&s));
            choose(&mut s, "to");
            assert!(enabled(&s));
            let tape = |s: &mut Desktop, value| {
                std::sync::Arc::get_mut(s.preview.as_mut().unwrap())
                    .unwrap()
                    .handoffs = value
            };
            let mut wrong = records.clone();
            wrong[index]["reply"]["to"] = record["from"].clone();
            tape(&mut s, wrong);
            assert!(!enabled(&s));
            let mut duplicate = records.clone();
            duplicate.as_array_mut().unwrap().push(record.clone());
            tape(&mut s, duplicate);
            assert!(!enabled(&s));
            tape(&mut s, records.clone());
            confirm(&mut s);
            assert_eq!(
                s.workspace.action.take().unwrap().receipt.as_ref(),
                Some(&record["reply"])
            );
        }
        assert!(matches!(
            action_variant(Edit::Handoff),
            ButtonVariant::Ghost
        ));
        assert!(matches!(
            action_variant(Edit::Goal),
            ButtonVariant::Contrast
        ));
    }
}
