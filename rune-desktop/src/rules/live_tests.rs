//! Rules changed through the CLI. The commands and their input are what the
//! shipping app sends.
use super::*;
use crate::runtime::Failure;
use serde_json::json;

const ROOT: &str = "/work/openbox";

fn rule() -> Value {
    json!({"label":"no-generated","text":"Never edit generated files","authority":"repo",
        "method":"exact","status":"active","on_violation":"block","trigger":{"paths":["generated/**"]}})
}
fn open(rule: Value) -> Desktop {
    let mut s = Desktop::default();
    s.go(Section::Rules);
    s.scope = crate::startup::Route::Ready;
    s.changes.script = Some(Default::default());
    s.filters.repo = Some(ROOT.into());
    for (name, doc) in [
        ("status", json!({"mode":"standalone","tools":[]})),
        ("sessions", json!({"sessions":[{"project_root":ROOT}]})),
        (
            "rules",
            json!({"schema_version":1,"repo":ROOT,"rules":[rule]}),
        ),
    ] {
        s.docs.insert(name, doc);
    }
    s.loading = false;
    s
}
/// Every command sent so far, and what went to its input.
fn sent(s: &Desktop) -> Vec<(String, Value)> {
    let script = s.changes.script.as_ref().unwrap();
    script
        .sent
        .iter()
        .map(|c| {
            let input = c.input.as_deref().map_or(Value::Null, |text| {
                serde_json::from_str(text).expect("JSON input")
            });
            (c.argv.join(" "), input)
        })
        .collect()
}
fn last(s: &Desktop) -> (String, Value) {
    sent(s).pop().expect("a command was sent")
}
fn checked(method: &str) -> Value {
    json!({"schema_version":1,"method":method,"model":"claude-code / sonnet","explanation":"why",
        "examples":[],"check":{"engine":"cel","expr":"true"}})
}
fn saved() -> Value {
    json!({"schema_version":1,"event":"result","ok":true})
}

#[test]
fn a_new_rule_is_checked_and_saved_with_exactly_that_check() {
    let mut s = open(rule());
    new_rule(&mut s);
    let d = draft::active_mut(&mut s).unwrap();
    d.text = TextEdit::new("Never push to main");
    d.personal = false;
    d.mode = 2;
    draft::submit(&mut s);
    assert_eq!(
        last(&s),
        (
            format!("rules compile --json --repo {ROOT}"),
            json!({"text":"Never push to main"})
        )
    );
    assert!(draft::active_mut(&mut s).unwrap().busy());
    draft::submit(&mut s);
    assert_eq!(sent(&s).len(), 1, "one save at a time");
    // A check that needs judgment cannot block, so the page says it asks.
    s.answer(Ok(checked("judged")));
    let (args, input) = last(&s);
    assert_eq!(args, format!("rules set --json --repo {ROOT}"));
    assert_eq!(input["on_violation"], "acknowledge");
    assert_eq!(input["compiled"]["method"], "judged");
    assert!(input["compiled"].get("schema_version").is_none());
    s.answer(Ok(saved()));
    assert!(draft::active_mut(&mut s).is_none() && s.rules.softened);
}

#[test]
fn the_full_editor_confirms_what_the_dry_run_showed() {
    let mut s = open(rule());
    show_editor(&mut s, &rule(), false);
    draft::active_mut(&mut s).unwrap().text = TextEdit::new("Never edit generated code");
    draft::submit(&mut s);
    let (args, input) = last(&s);
    assert_eq!(args, format!("rules compile --json --repo {ROOT}"));
    assert_eq!(input["replaces"], json!({"id":"no-generated"}));
    s.answer(Ok(checked("exact")));
    let (args, shown) = last(&s);
    assert_eq!(args, format!("rules set --json --repo {ROOT} --dry-run"));
    s.answer(Ok(json!({"schema_version":1,"rule_file":"rules: []"})));
    assert!(draft::active_mut(&mut s).unwrap().review.is_some());
    assert_eq!(sent(&s).len(), 2, "nothing is saved before it is confirmed");
    draft::submit(&mut s);
    assert_eq!(last(&s), (format!("rules set --json --repo {ROOT}"), shown));
    s.answer(Err(Failure::new("not_confirmed", "Nothing was changed")));
    let d = draft::active_mut(&mut s).unwrap();
    assert_eq!(d.error.as_deref(), Some("Nothing was changed"));
    assert!(!d.busy(), "it can be tried again");
}

#[test]
fn editing_or_closing_a_draft_drops_the_check_that_was_running() {
    let mut s = open(rule());
    for close in [true, false] {
        new_rule(&mut s);
        let d = draft::active_mut(&mut s).unwrap();
        d.text = TextEdit::new("Never push to main");
        draft::submit(&mut s);
        let before = sent(&s).len();
        if close {
            draft::cancel(&mut s);
        } else {
            let d = draft::active_mut(&mut s).unwrap();
            d.text = TextEdit::new("Never push at all");
            d.invalidate();
        }
        s.answer(Ok(checked("exact")));
        assert_eq!(sent(&s).len(), before, "the old check saves nothing");
    }
}

#[test]
fn turning_a_rule_off_and_on_keeps_where_it_applies() {
    let mut s = open(rule());
    actions::set_enabled(&mut s, ROOT, &rule());
    let (args, input) = last(&s);
    assert_eq!(args, format!("rules set --json --repo {ROOT}"));
    assert_eq!(
        input,
        json!({"id":"no-generated","text":"Never edit generated files",
            "status":"disabled","scope":{"paths":["generated/**"]}})
    );
    s.answer(Err(Failure::new("not_confirmed", "OpenBox kept the rule")));
    assert_eq!(s.rules.error.as_deref(), Some("Catalyst kept the rule"));

    // A rule that blocks comes back in testing, and one without files stays everywhere.
    let mut off = rule();
    off["status"] = json!("disabled");
    off["authority"] = json!("personal");
    off["trigger"] = json!({});
    let mut s = open(off.clone());
    actions::set_enabled(&mut s, ROOT, &off);
    let (args, input) = last(&s);
    assert_eq!(args, format!("rules set --json --repo {ROOT} --personal"));
    assert_eq!(
        (&input["status"], &input["scope"]["paths"]),
        (&json!("probation"), &json!(["**"]))
    );
}

#[test]
fn deleting_waits_for_the_answer_and_a_refusal_keeps_the_question() {
    let mut s = open(rule());
    s.rules.deleting = Some((ROOT.into(), rule()));
    actions::delete(&mut s);
    assert_eq!(
        last(&s),
        (
            format!("rules set --json --repo {ROOT}"),
            json!({"id":"no-generated","remove":true})
        )
    );
    s.answer(Err(Failure::new("not_confirmed", "Nothing was changed")));
    assert!(s.rules.deleting.is_some() && s.rules.error.is_some());
    actions::delete(&mut s);
    s.answer(Ok(saved()));
    assert!(s.rules.deleting.is_none() && s.rules.error.is_none());
}

#[test]
fn a_rule_in_testing_is_activated_only_when_asked() {
    let mut testing = rule();
    testing["status"] = json!("probation");
    let mut s = open(testing.clone());
    probation::show(&mut s, &testing);
    assert!(s.rules.probing.is_some() && sent(&s).is_empty());
    probation::arm(&mut s, &testing);
    assert_eq!(
        last(&s).0,
        format!("rules arm --json --repo {ROOT} no-generated")
    );
    s.answer(Ok(saved()));
    assert!(s.rules.probing.is_none());
}

#[test]
fn checking_every_rule_reports_what_it_kept() {
    let mut unchecked = rule();
    unchecked["method"] = json!("uncompiled");
    let mut s = open(unchecked);
    recheck(&mut s);
    recheck(&mut s);
    assert_eq!(sent(&s).len(), 1);
    assert_eq!(
        last(&s).0,
        format!("rules compile --json --all --repo {ROOT}")
    );
    let result: Value = serde_json::from_str(include_str!(
        "../../../desktop/src/cli/__fixtures__/rules-recovery__batch-cancelled.json.golden"
    ))
    .unwrap();
    s.answer(Ok(result));
    assert!(s.rules.compiled.is_some() && s.rules.compilation_error.is_none());
    recheck(&mut s);
    s.answer(Err(Failure::new(
        "cli_failed",
        "flag provided but not defined: -all",
    )));
    assert_eq!(
        s.rules.compilation_error.as_ref().unwrap().1,
        "Update Catalyst to restore rules."
    );
}

#[test]
fn checking_every_rule_says_how_far_it_has_come() {
    let mut unchecked = rule();
    unchecked["method"] = json!("uncompiled");
    let mut s = open(unchecked);
    recheck(&mut s);
    for event in [
        json!({"event":"compilation","id":"no-generated","model":"gpt-5.5","progress":{"state":"checking"}}),
        json!({"event":"compilation_file","file":{"file":"a","compiled":[],"remaining_unchecked":2}}),
        json!({"event":"compilation_file","file":{"file":"a","compiled":["x"],"remaining_unchecked":1}}),
    ] {
        s.changes.heard(actions::RECHECK, event);
    }
    let mut rt = rune::Runtime::new(s, crate::view, (1200., 1600.), rune::Env::new(false, 1.));
    rt.frame(0.);
    let shown: Vec<String> = rt
        .elements()
        .iter()
        .filter_map(|e| e.text.clone())
        .collect();
    for words in [
        "Checking · no-generated",
        "1 saved so far · 1 rule still to check",
        "Model: gpt-5.5",
    ] {
        assert!(shown.iter().any(|t| t == words), "{words} in {shown:?}");
    }
    // What the CLI said about its timing stays once the check ended.
    rt.update(|s, _| s.answer(Err(Failure::new("cli_failed", "The model is signed out."))));
    rt.frame(0.);
    let (x, y) = rt.find("timing-details").unwrap();
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    rt.settle_all();
    rt.frame(0.);
    let texts: Vec<_> = rt.elements().into_iter().filter_map(|e| e.text).collect();
    assert!(texts.iter().any(|t| t.contains("\"state\": \"checking\"")));
    assert!(texts.iter().any(|t| t == "The model is signed out."));
}

#[test]
fn rechecking_one_rule_shows_its_progress_and_what_failed() {
    let mut s = open(rule());
    let mut draft = Draft::edit(&rule(), ROOT);
    draft.recheck = true;
    s.rules.drafts.insert(ROOT.into(), draft);
    draft::submit(&mut s);
    assert!(last(&s).0.starts_with("rules compile --json --progress"));
    let key = draft::key(&s);
    s.changes.heard(
        &key,
        json!({"event":"compilation","id":"no-generated","model":"gpt-5.5","progress":{"state":"testing_examples"}}),
    );
    let mut rt = rune::Runtime::new(s, crate::view, (1200., 1600.), rune::Env::new(false, 1.));
    let shows = |rt: &mut rune::Runtime<Desktop>, words: &str| {
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
        rt.elements()
            .iter()
            .any(|e| !e.exiting && e.text.as_deref() == Some(words))
    };
    for words in [
        "Rechecking rule",
        "Testing examples · no-generated",
        "Stop checking rules",
        "Model: gpt-5.5",
        "Timing details",
    ] {
        assert!(shows(&mut rt, words), "{words}");
    }
    rt.update(|s, _| s.answer(Err(Failure::new("cli_failed", "The model is signed out."))));
    for words in ["Some rules weren’t checked", "Timing details"] {
        assert!(shows(&mut rt, words), "{words}");
    }
    assert!(!shows(&mut rt, "Stop checking rules"));
}

#[test]
fn a_chosen_folder_becomes_the_project_and_opens_the_example() {
    let mut s = open(rule());
    s.rules.choosing = true;
    s.rules.start_with = Some("Never commit .env files".into());
    picked_project(&mut s, Ok(Some("/work/new".into())));
    assert_eq!(current(&s), Some("/work/new"));
    let listed = projects(doc(&s, "sessions"), &s.rules.chosen, None);
    assert!(listed.iter().any(|(root, _)| root == "/work/new"));
    s.loading = false;
    s.docs
        .insert("status", json!({"mode":"standalone","tools":[]}));
    s.docs.insert(
        "rules",
        json!({"repo":"/work/new","mode":"standalone","rules":[]}),
    );
    loaded(&mut s);
    let draft = draft::active_mut(&mut s).unwrap();
    assert_eq!(draft.text.text, "Never commit .env files");

    // Closing the folder window changes nothing.
    let mut s = open(rule());
    s.rules.choosing = true;
    s.rules.start_with = Some(String::new());
    picked_project(&mut s, Ok(None));
    assert_eq!(current(&s), Some(ROOT));
    assert!(s.rules.start_with.is_none());
    s.rules.choosing = true;
    picked_project(&mut s, Err(()));
    assert!(s.rules.pick_error.is_some());
}

#[test]
fn organization_rules_cannot_be_changed_from_here() {
    let mut s = open(rule());
    s.docs.insert("status", json!({"mode":"cloud","tools":[]}));
    assert!(!can_write(&s));
    actions::set_enabled(&mut s, ROOT, &rule());
    s.rules.deleting = Some((ROOT.into(), rule()));
    actions::delete(&mut s);
    assert!(sent(&s).is_empty());
}

#[test]
fn stamping_commits_is_done_only_when_both_hooks_are_ready() {
    let mut s = open(rule());
    actions::stamp_commits(&mut s, ROOT);
    assert_eq!(
        last(&s).0,
        format!("git-hooks install --json --repo {ROOT}")
    );
    s.answer(Ok(
        json!({"schema_version":1,"repository":ROOT,"ready":false,"hooks":[]}),
    ));
    assert_eq!(
        s.changes.error("git-hooks").unwrap().text(),
        "Setup didn’t finish. Try again."
    );
}

#[test]
fn agreeing_with_a_stop_names_the_action_and_activates_nothing() {
    let mut testing = rule();
    testing["status"] = json!("probation");
    let mut s = open(testing.clone());
    probation::show(&mut s, &testing);
    probation::agree(&mut s, "action-1");
    let command = format!("rules confirm-real --json --repo {ROOT} no-generated action-1");
    assert_eq!(last(&s).0, command);
    s.answer(Err(Failure::new("refused", "That action is gone")));
    assert!(s.rules.error.is_some() && s.rules.probing.is_some());
    probation::agree(&mut s, "action-1");
    s.answer(Ok(saved()));
    assert!(s.rules.error.is_none() && s.rules.probing.is_some());
    assert!(sent(&s).iter().all(|(sent, _)| *sent == command));
}
