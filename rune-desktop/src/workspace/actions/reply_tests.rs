use super::*;
use crate::runtime::Failure;
use serde_json::json;

const ASKED: &str = "D-1234567890ABCDEF";

fn chat() -> String {
    format!("sref1_{}", "a".repeat(64))
}
fn open(tool: &str) -> Desktop {
    let mut s = Desktop::default();
    s.go(crate::Section::Workspace);
    s.scope = Route::Ready;
    s.changes.script = Some(Default::default());
    s.filters.session = Some(chat());
    s.workspace.tour_tab(true);
    let row = json!({"session_id":"one","session_ref":chat(),"tool":tool,"project_root":"/work"});
    s.docs.insert("sessions", json!({"sessions":[row]}));
    s.docs.insert(
        "session_detail",
        json!({"schema_version":1,"session_id":"one","session_ref":chat(),"tool":tool,
            "project_root":"/work","goal":{"status":"active","text":"Fix login","revision":3},
            "history_gap":"events_dropped","drift_approval":true,
            "drift":{"questions":[{"id":ASKED,"question":"Edit the docs?","goal_revision":3}]},
            "constraints":[
                {"uid":"u1","id":"C-1","text":"Keep tests","source":"prompt","released":false,
                 "denial":{"at":"2026-12-07T09:00:00Z","paths":["a.rs","b.rs"]}},
                {"uid":"u2","id":"C-2","text":"No denial","source":"prompt","released":false}],
            "org_blocks":[{"id":"O-1","label":"Signed","result":"blocked","replies":[],"at":"2026-12-07T09:00:00Z"}],
            "questions":[{"id":"q1","kind":"rule","summary":"Delete a.rs","reason":"Keep files",
                "session_ref":chat(),"provider":tool,"asked_at":"2026-12-07T09:00:00Z",
                "action":{"type":"answer","session_ref":chat(),"question_id":"Q-1"}}]}),
    );
    s.loading = false;
    s
}
fn sent(s: &Desktop) -> Vec<String> {
    let script = s.changes.script.as_ref().unwrap();
    script.sent.iter().map(|c| c.argv.join(" ")).collect()
}
fn saved() -> Value {
    json!({"schema_version":1,"event":"result","ok":true})
}

#[test]
fn a_block_is_answered_with_a_kind_and_a_reason() {
    let mut s = open("codex");
    let doc = s.docs["session_detail"].clone();
    let shown = waiting(&s, &doc);
    assert_eq!(shown.len(), 1, "only what was denied, and can be answered");
    assert!(
        shown[0]
            .detail
            .as_deref()
            .unwrap()
            .starts_with("Denied a change to a.rs and 1 more · ")
    );
    let state = draft(&mut s).unwrap();
    state.ids.push("C-1".into());
    state.kind = Some("wrong");
    send(&mut s);
    assert!(sent(&s).is_empty(), "a reason is required");
    s.workspace.replies.reason = TextEdit::new(" It is a test file. ");
    send(&mut s);
    send(&mut s);
    assert_eq!(sent(&s).len(), 1);
    assert!(sent(&s)[0].starts_with("session ack"));
    assert!(sent(&s)[0].ends_with("C-1 wrong It is a test file."));
    s.answer(Err(Failure::new("not_confirmed", "Nothing was changed")));
    assert_eq!(s.workspace.replies.ids, ["C-1"], "the answer is kept");
    send(&mut s);
    s.answer(Ok(saved()));
    assert!(s.workspace.replies.ids.is_empty() && s.workspace.replies.kind.is_none());
}

#[test]
fn an_answer_written_for_one_chat_is_never_sent_for_another() {
    let mut s = open("codex");
    let state = draft(&mut s).unwrap();
    state.ids.push("C-1".into());
    state.kind = Some("exception");
    state.reason = TextEdit::new("Needed");
    s.workspace.replies.chat = "another chat".into();
    send(&mut s);
    assert!(sent(&s).is_empty());
    assert!(draft(&mut s).unwrap().ids.is_empty());
}

#[test]
fn an_off_goal_retry_names_the_goal_it_was_asked_under() {
    let mut s = open("claude-code");
    allow_once(&mut s, ASKED, 3);
    assert_eq!(
        sent(&s),
        [format!(
            "session drift allow-once --json --session-ref {} --goal-revision 3 {ASKED}",
            chat()
        )]
    );
    assert!(!s.workspace.replies.allowed);
    s.answer(Ok(saved()));
    assert!(s.workspace.replies.allowed);
}

#[test]
fn missing_history_is_acknowledged_and_nothing_is_sent_from_a_restored_chat() {
    let mut s = open("muse");
    recover(&mut s);
    assert_eq!(sent(&s), ["session recover --json --session one"]);
    let mut s = open("muse");
    s.scope = Route::Restored;
    recover(&mut s);
    allow_once(&mut s, ASKED, 3);
    assert!(sent(&s).is_empty());
}

#[test]
fn the_page_offers_each_answer_and_sends_a_decision() {
    let s = open("codex");
    let mut rt = rune::Runtime::new(s, crate::view, (1200., 2600.), rune::Env::new(false, 1.));
    rt.frame(0.);
    for key in [
        "chat-recover",
        "drift-allow-D-1234567890ABCDEF",
        "block-C-1",
        "block-send",
        "chat-allow-q1",
    ] {
        assert!(rt.presented(key).is_some(), "missing {key}");
    }
    let (x, y) = rt.find("chat-block-q1").unwrap();
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    rt.frame(1. / 60.);
    assert_eq!(
        sent(&rt.state),
        [format!(
            "session answer --json --session-ref {} Q-1 stop",
            chat()
        )]
    );
    rt.update(|s, _| s.answer(Ok(saved())));
    rt.settle_all();
    rt.frame(0.);
    assert!(rt.elements().iter().any(|e| {
        e.text.as_deref() == Some("Answer saved. This chat will update in a moment.")
    }));
}
