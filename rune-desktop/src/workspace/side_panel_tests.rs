use super::*;
use crate::runtime::Failure;
use serde_json::json;

const CHAT: &str = "sref1_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";

/// The panel beside one chat of this agent, in a window that may change it.
fn open(tool: &str, rules: usize) -> rune::Runtime<Desktop> {
    let mut s = Desktop::default();
    s.go(crate::Section::Workspace);
    s.scope = crate::startup::Route::Ready;
    s.changes.script = Some(Default::default());
    s.loading = false;
    s.filters.session = Some(CHAT.into());
    let row =
        json!({"session_id":"one","session_ref":CHAT,"tool":tool,"project_root":"/work/openbox"});
    s.docs.insert(
        "sessions",
        json!({"page":{"number":1,"as_of":"now","pages":1},"sessions":[row]}),
    );
    let rules: Vec<_> = (1..=rules)
        .map(|n| json!({"uid":format!("u{n}"),"id":format!("C-{n}"),"text":format!("Rule number {n}"),"source":"prompt","released":false}))
        .collect();
    s.docs.insert("session_detail", json!({"schema_version":1,"session_id":"one","session_ref":CHAT,"tool":tool,
        "project_root":"/work/openbox","goal":{"status":"active","text":"Fix login","source":"hook"},"constraints":rules,
        "protection":{"schema_version":1,"revision":4,"presets":[{"id":"p1","paths":["docs/**"],"origin":"developer",
            "lifetime":"until_session_end","status":"active","created_at":"2026-12-07T09:00:00Z"}]}}));
    s.docs.insert(
        "peers",
        json!({"enabled":true,"repos":[
        {"repo":"/work/openbox/.git","sessions":[{"session_id":"one","provider":tool},
            {"session_id":"two","provider":"codex","goal":"Write the docs"}]},
        {"repo":"/work/other","sessions":[{"session_id":"three","provider":"muse"}]}]}),
    );
    s.workspace.checks_open = true;
    let mut rt = rune::Runtime::new(
        s,
        crate::view as fn(&Desktop, &mut rune::Cx<Desktop>) -> El,
        (1400., 1400.),
        rune::Env::new(false, 1.),
    );
    settle(&mut rt);
    rt
}
fn settle(rt: &mut rune::Runtime<Desktop>) {
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
}
fn press(rt: &mut rune::Runtime<Desktop>, key: &str) {
    let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    settle(rt);
}
fn has(rt: &rune::Runtime<Desktop>, words: &str) -> bool {
    rt.elements()
        .iter()
        .any(|e| !e.exiting && e.text.as_deref().is_some_and(|t| t.contains(words)))
}
fn sent(rt: &rune::Runtime<Desktop>) -> Vec<String> {
    let script = rt.state.changes.script.as_ref().unwrap();
    script.sent.iter().map(|c| c.argv.join(" ")).collect()
}

#[test]
fn the_panel_shows_three_rules_and_the_rest_when_asked() {
    let mut rt = open("claude-code", 5);
    for words in [
        "Fix login",
        "From your first message",
        "C-3",
        "1 protected file",
        "Codex is also working in openbox: Write the docs.",
    ] {
        assert!(has(&rt, words), "{words}");
    }
    assert!(!has(&rt, "C-4") && !has(&rt, "Add rule") && !has(&rt, "Muse"));
    press(&mut rt, "panel-all-rules");
    assert!(has(&rt, "C-5") && has(&rt, "Show fewer"));
}

#[test]
fn rules_are_removed_only_after_choosing_manage_and_the_right_one_is_named() {
    for tool in ["claude-code", "codex", "muse"] {
        let mut rt = open(tool, 4);
        assert!(rt.find("panel-remove-C-4").is_none());
        press(&mut rt, "panel-manage");
        assert!(has(&rt, "Add or edit rules on the Rules page"));
        press(&mut rt, "panel-remove-C-4");
        assert!(sent(&rt)[0].starts_with("session constraint remove"));
        assert!(sent(&rt)[0].ends_with("C-4"), "{:?}", sent(&rt));
        press(&mut rt, "panel-remove-C-1");
        assert_eq!(sent(&rt).len(), 1, "one change at a time");
    }
}

#[test]
fn the_goal_is_edited_in_place_and_a_refusal_keeps_the_words() {
    let mut rt = open("codex", 1);
    press(&mut rt, "panel-edit-goal");
    press(&mut rt, "panel-save-goal");
    assert!(sent(&rt).is_empty(), "an unchanged goal is not sent");
    rt.state.workspace.side.goal = Some(TextEdit::new("Fix logout"));
    settle(&mut rt);
    press(&mut rt, "panel-save-goal");
    assert!(sent(&rt)[0].contains("session goal set") && sent(&rt)[0].contains("Fix logout"));
    rt.update(|s, _| s.answer(Err(Failure::new("refused", "Not now"))));
    settle(&mut rt);
    assert!(has(&rt, "Not now"));
    assert_eq!(
        rt.state.workspace.side.goal.as_ref().unwrap().text,
        "Fix logout"
    );
    press(&mut rt, "panel-save-goal");
    rt.update(|s, _| s.answer(Ok(json!({"schema_version":1,"event":"result","ok":true}))));
    settle(&mut rt);
    assert!(rt.state.workspace.side.goal.is_none());
    press(&mut rt, "panel-edit-goal");
    press(&mut rt, "panel-cancel-goal");
    assert!(rt.state.workspace.side.goal.is_none() && sent(&rt).len() == 2);
}

#[test]
fn a_saved_record_and_another_chat_offer_no_edits() {
    let mut rt = open("claude-code", 1);
    press(&mut rt, "panel-manage");
    rt.update(|s, _| s.docs.get_mut("session_detail").unwrap()["archived"] = json!(true));
    settle(&mut rt);
    for key in ["panel-manage", "panel-edit-goal", "panel-remove-C-1"] {
        assert!(rt.find(key).is_none(), "{key}");
    }
}
