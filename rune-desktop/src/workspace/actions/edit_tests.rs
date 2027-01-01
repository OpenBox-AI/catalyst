//! Chat edits as commands: what is sent, in which order, and what a refusal
//! leaves behind.
use super::*;
use crate::runtime::Failure;

fn chat() -> String {
    format!("sref1_{}", "a".repeat(64))
}
fn detail_doc(tool: &str) -> Value {
    json!({"schema_version":1,"session_id":"one","session_ref":chat(),"tool":tool,
        "project_root":"/work/openbox","goal":{"status":"active","text":"Fix login"},
        "constraints":[{"uid":"u1","id":"C-1","text":"Keep tests","source":"prompt","released":false},
            {"uid":"u2","id":"C-2","text":"Organization","source":"org","released":false}],
        "protection":{"schema_version":1,"revision":4,"presets":[{"id":"p1","paths":["docs/**"],
            "origin":"developer","lifetime":"until_session_end","status":"active",
            "created_at":"2026-12-07T09:00:00Z"}]}})
}
fn open(tool: &str) -> Desktop {
    let mut s = Desktop::default();
    s.go(crate::Section::Workspace);
    s.scope = Route::Ready;
    s.changes.script = Some(Default::default());
    s.filters.session = Some(chat());
    s.workspace.tour_tab(true);
    let row = |id: &str, reference: String| json!({"session_id":id,"session_ref":reference,"tool":tool,"project_root":"/work/openbox"});
    s.docs.insert(
        "sessions",
        json!({"sessions":[row("one", chat()), row("two", format!("sref1_{}", "b".repeat(64)))]}),
    );
    s.docs.insert("session_detail", detail_doc(tool));
    s.loading = false;
    s
}
fn write(s: &mut Desktop, kind: Edit, rule: Option<&str>, words: &str) {
    begin(s, kind, rule);
    s.workspace
        .action
        .as_mut()
        .expect("the dialog opened")
        .draft = TextEdit::new(words);
    confirm(s);
}
fn sent(s: &Desktop) -> Vec<String> {
    let script = s.changes.script.as_ref().unwrap();
    script.sent.iter().map(|c| c.argv.join(" ")).collect()
}
fn saved() -> Value {
    json!({"schema_version":1,"event":"result","ok":true})
}
fn refused() -> Failure {
    Failure::new("not_confirmed", "OpenBox kept it")
}

#[test]
fn a_goal_is_saved_for_every_agent_and_the_dialog_waits_for_the_answer() {
    for tool in ["claude-code", "codex", "muse"] {
        let mut s = open(tool);
        write(&mut s, Edit::Goal, None, " Fix logout ");
        assert_eq!(
            sent(&s),
            ["session goal set --json --session one Fix logout"]
        );
        assert!(s.workspace.action.is_some());
        confirm(&mut s);
        assert_eq!(sent(&s).len(), 1, "one edit at a time");
        s.answer(Ok(saved()));
        assert!(s.workspace.action.is_none());
    }
}

#[test]
fn a_refused_edit_keeps_what_was_written() {
    let mut s = open("codex");
    write(&mut s, Edit::Goal, None, "Fix logout");
    s.answer(Err(refused()));
    let form = s.workspace.action.as_ref().unwrap();
    assert_eq!(form.draft.text, "Fix logout");
    assert!(s.changes.error(CHANGE).is_some());
    confirm(&mut s);
    assert_eq!(sent(&s).len(), 2, "it can be tried again");
}

#[test]
fn an_edited_rule_goes_in_before_the_old_one_comes_out() {
    let mut s = open("codex");
    write(&mut s, Edit::ExistingRule, Some("u1"), "Keep all tests");
    assert_eq!(
        sent(&s),
        ["session constraint add --json --session one Keep all tests"]
    );
    s.answer(Ok(saved()));
    assert_eq!(
        sent(&s)[1],
        "session constraint remove --json --session one C-1"
    );
    s.answer(Err(refused()));
    assert!(s.workspace.action.is_some(), "the old rule is still there");

    // Nothing is removed when the new words were refused.
    let mut s = open("codex");
    write(&mut s, Edit::ExistingRule, Some("u1"), "Keep all tests");
    s.answer(Err(refused()));
    assert_eq!(sent(&s).len(), 1);
}

#[test]
fn only_the_developers_own_rules_can_be_removed() {
    let mut s = open("muse");
    remove(&mut s, &chat(), Change::Remove("u2"));
    remove(&mut s, "another chat", Change::Remove("u1"));
    assert!(sent(&s).is_empty());
    remove(&mut s, &chat(), Change::Remove("u1"));
    assert_eq!(
        sent(&s),
        ["session constraint remove --json --session one C-1"]
    );
}

#[test]
fn protecting_files_names_the_revision_it_was_based_on() {
    let mut s = open("claude-code");
    write(&mut s, Edit::Protect, None, "src/**\n\nconfig.json");
    let change = &s.changes.script.as_ref().unwrap().sent[0];
    assert_eq!(change.argv.join(" "), "session protection set --json");
    let input: Value = serde_json::from_str(change.input.as_deref().unwrap()).unwrap();
    assert_eq!(
        input,
        json!({"session_ref":chat(),"expected_revision":4,
            "paths":["src/**","config.json"],"lifetime":"until_session_end"})
    );
    s.answer(Ok(saved()));
    // Until the chat is read again, its old revision allows no other change.
    remove(&mut s, &chat(), Change::Unprotect("p1"));
    assert_eq!(sent(&s).len(), 1);
    s.docs.get_mut("session_detail").unwrap()["protection"]["revision"] = json!(5);
    remove(&mut s, &chat(), Change::Unprotect("p1"));
    assert_eq!(sent(&s)[1], "session protection remove --json");
}

#[test]
fn stopping_goal_checks_and_handing_over_ask_first() {
    let mut s = open("codex");
    begin(&mut s, Edit::Release, None);
    assert!(sent(&s).is_empty());
    confirm(&mut s);
    assert_eq!(sent(&s), ["session goal release --json --session one"]);

    let mut s = open("codex");
    begin(&mut s, Edit::Handoff, None);
    let chats = s.docs["sessions"].clone();
    s.seen(vec![Some(chats)]);
    confirm(&mut s);
    assert!(sent(&s).is_empty(), "nobody was chosen");
    s.workspace.action.as_mut().unwrap().to = Some("two".into());
    confirm(&mut s);
    assert_eq!(sent(&s), ["session handoff --json --from one --to two"]);
    let mut reply = json!({"schema_version":1,"from":"one","to":"other",
        "goal_set":true,"already":0,"added":[]});
    s.answer(Ok(reply.clone()));
    assert!(s.workspace.action.as_ref().unwrap().receipt.is_none());
    confirm(&mut s);
    reply["to"] = json!("two");
    s.answer(Ok(reply));
    assert!(s.workspace.action.as_ref().unwrap().receipt.is_some());
}

#[test]
fn a_restored_chat_cannot_be_edited() {
    let mut s = open("codex");
    s.docs.get_mut("session_detail").unwrap()["archived"] = json!(true);
    begin(&mut s, Edit::Goal, None);
    remove(&mut s, &chat(), Change::Remove("u1"));
    assert!(s.workspace.action.is_none() && sent(&s).is_empty());
}

#[test]
fn a_saved_rule_is_counted_without_its_words() {
    let host = std::sync::Arc::new(crate::owner::tests::Scripted::default());
    let mut s = open("codex");
    s.owner = crate::owner::State::with(host.clone());
    write(&mut s, Edit::Goal, None, "Fix logout");
    s.answer(Ok(saved()));
    write(&mut s, Edit::NewRule, None, "Keep docs");
    s.answer(Err(refused()));
    assert!(host.usage.lock().unwrap().is_empty());
    s.workspace.action = None;
    write(&mut s, Edit::NewRule, None, "Keep docs");
    s.answer(Ok(saved()));
    write(&mut s, Edit::ExistingRule, Some("u1"), "Keep all tests");
    s.answer(Ok(saved()));
    assert_eq!(host.usage.lock().unwrap().len(), 1, "one step is left");
    s.answer(Ok(saved()));
    let changed = |action: &str| json!({"name":"rule_changed","props":{"action":action}});
    let counted = host.usage.lock().unwrap();
    assert_eq!(*counted, [changed("created"), changed("edited")]);
}
