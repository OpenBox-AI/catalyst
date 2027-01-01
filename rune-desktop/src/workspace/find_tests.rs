use super::*;
use serde_json::json;

fn tool(id: &str, preview: &str, minute: u32) -> Value {
    json!({"activity_id":id,"kind":"tool","tool":"Bash","status":"ok","execution":"succeeded",
        "occurred_at":format!("2026-12-24T09:{minute:02}:00Z"),"preview":preview,
        "governance":[],"content_availability":{"input":{"state":"captured"}}})
}
fn group(turn: &str, ask: &str, tools: &[&str], said: &str, minute: u32) -> Value {
    json!({"kind":"turn","thread_id":"main","turn_id":turn,"activity_ids":tools,
        "continued_before":false,"continued_after":false,"summary":{"actions":tools.len()},
        "prompt":{"state":"captured","text":ask},
        "entries":[{"kind":"reply","activity_id":format!("r-{turn}"),
            "at":format!("2026-12-24T09:{minute:02}:00Z"),"text":said,"truncated":turn=="two"}]})
}
fn chat() -> Value {
    json!({"schema_version":1,"projection_version":2,"mode":"list","session_ref":"chat",
    "snapshot":"snap","items":[tool("a","make export",1),tool("b","ls",11)],
    "page":{"size":25,"total":2,"next_cursor":""},
    "groups":[
        group("one","Fix the Export",&["a"],"Done",5),
        group("two","Now the docs",&["b"],"Shortened",15)]})
}
fn found(query: &str, whole: Option<Value>) -> Found {
    let doc = chat();
    let rows = reading::rows(&doc, "Codex");
    let mut found = find(&doc, &rows, query, whole.as_ref());
    for key in &mut found.rows {
        *key = key.replace("main:", "");
    }
    found
}

#[test]
fn words_on_screen_are_found_without_the_tool() {
    let rows = found("EXPORT", None).rows;
    assert_eq!(rows, ["ask:one:a", "work:a"]);
    assert_eq!(found("missing", None), Found::default());
}

#[test]
fn a_match_in_a_shortened_message_leads_to_that_message() {
    let whole = json!({"items":[],"groups":[{"thread_id":"main","turn_id":"two"}]});
    let found = found("far below", Some(whole));
    assert_eq!(found.rows, ["said:two:b:0"]);
    assert!(!found.older);
}

#[test]
fn a_match_outside_the_loaded_pages_asks_for_them() {
    let turn = json!({"items":[],"groups":[{"thread_id":"main","turn_id":"zero"}]});
    assert!(found("export", Some(turn)).older);
    let item =
        json!({"items":[{"activity_id":"z"}],"groups":[{"thread_id":"main","turn_id":"one"}]});
    assert!(found("export", Some(item)).older);
}

fn window(tool: &str) -> rune::Runtime<Desktop> {
    let mut s = Desktop::default();
    s.nav.go(crate::Section::Workspace);
    s.scope = crate::startup::Route::Ready;
    s.filters.session = Some("chat".into());
    s.docs.insert(
        "sessions",
        json!({"page":{"number":1,"as_of":"now","pages":1},"sessions":[
        {"session_ref":"chat","tool":tool,"project_root":"/workspace/example"}]}),
    );
    let mut doc = chat();
    // Long enough that a prompt can be out of sight.
    let said = "A line of the reply.\n\n".repeat(60);
    for i in 0..2 {
        doc["groups"][i]["entries"][0]["text"] = said.clone().into();
    }
    s.docs.insert("timeline", doc);
    let mut rt = rune::Runtime::new(s, crate::view, (1200., 860.), rune::Env::new(false, 1.));
    settle(&mut rt);
    poll_at(&mut rt, 0.);
    rt
}
fn settle(rt: &mut rune::Runtime<Desktop>) {
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
}
fn poll_at(rt: &mut rune::Runtime<Desktop>, now: f64) {
    rt.update(|s, tx| {
        crate::poll(s, now, tx);
    });
    settle(rt);
}
fn press(rt: &mut rune::Runtime<Desktop>, key: &'static str) {
    let [x, y, w, h] = rt.presented(key).unwrap_or_else(|| panic!("{key}")).0;
    rt.pointer_down(x + w / 2., y + h / 2.);
    rt.pointer_up(x + w / 2., y + h / 2.);
    settle(rt);
}

#[test]
fn typing_finds_marks_and_steps_for_every_agent() {
    for agent in ["claude_code", "codex", "muse"] {
        let mut rt = window(agent);
        press(&mut rt, "find-in-chat");
        rt.ime(rune::Ime::Commit("export".into()));
        settle(&mut rt);
        rt.frame(0.3);
        poll_at(&mut rt, 1.);
        let at = |rt: &rune::Runtime<Desktop>| rt.state.workspace.find.at.clone().unwrap();
        // It starts at the newest match and goes back from there.
        assert_eq!(at(&rt), "work:a", "{agent}");
        assert!(rt.state.workspace.reading.open.contains("work:a"));
        press(&mut rt, "find-previous");
        assert_eq!(at(&rt), "ask:main:one:a", "{agent}");
        assert!(rt.presented("ask:main:one:a").is_some(), "{agent}");
        press(&mut rt, "find-previous");
        assert_eq!(at(&rt), "work:a", "{agent}");
    }
}

#[test]
fn prompts_are_reached_one_by_one_and_so_are_both_ends() {
    let mut rt = window("codex");
    let top = |rt: &rune::Runtime<Desktop>| rt.state.workspace.find.rows.start;
    // Rows: ask, work, reply, ask, work, reply.
    assert_eq!(top(&rt), 5);
    press(&mut rt, "prompt-previous");
    assert_eq!(top(&rt), 3);
    press(&mut rt, "prompt-previous");
    assert_eq!(top(&rt), 0);
    press(&mut rt, "prompt-next");
    assert_eq!(top(&rt), 3);
    press(&mut rt, "reading-start");
    poll_at(&mut rt, 1.);
    assert_eq!(top(&rt), 0);
    press(&mut rt, "reading-latest");
    assert_eq!(top(&rt), 5);
}

#[test]
fn one_row_of_tabs_leads_through_the_views_of_a_chat() {
    let mut rt = window("muse");
    press(&mut rt, "checks-timeline");
    assert!(rt.state.workspace.timeline && rt.presented("timeline-show").is_some());
    press(&mut rt, "checks-log");
    assert!(rt.state.workspace.timeline_filters.technical());
    press(&mut rt, "checks-goal");
    assert!(rt.state.workspace.goal);
    press(&mut rt, "checks-conversation");
    assert!(reading::shown(&rt.state));
    assert!(rt.presented("conversation-rows").is_some());
}
