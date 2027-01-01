use super::*;
use serde_json::json;

fn tool(id: &str, name: &str, target: &str, minute: u32) -> Value {
    json!({"activity_id":id,"kind":"tool","tool":name,"status":"ok","execution":"succeeded",
        "occurred_at":format!("2026-12-24T09:{minute:02}:00Z"),"preview":target,
        "governance":[],"content_availability":{"input":{"state":"captured"}}})
}
fn chat() -> Value {
    let mut blocked = tool("d", "Bash", "rm x", 5);
    blocked["status"] = "blocked".into();
    blocked["execution"] = "prevented".into();
    let items = json!([
        tool("a", "Read", "/one.rs", 1),
        tool("b", "Read", "/one.rs", 2),
        tool("c", "Bash", "make", 3),
        blocked,
        tool("e", "Edit", "/two.rs", 6)
    ]);
    json!({"schema_version":1,"projection_version":2,"mode":"list","session_ref":"chat",
    "snapshot":"snap","items":items,"page":{"size":25,"total":5,"next_cursor":""},
    "groups":[{"kind":"turn","turn_id":"t","activity_ids":["a","b","c","d","e"],
        "continued_before":false,"continued_after":false,
        "prompt":{"state":"captured","text":"Fix the export"},"summary":{"actions":5},
        "entries":[
            {"kind":"message","activity_id":"m","at":"2026-12-24T09:04:00Z","text":"Looking."},
            {"kind":"reply","activity_id":"r","at":"2026-12-24T09:09:00Z","text":"Cut","truncated":true}
        ]}]})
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
    s.docs.insert("timeline", chat());
    let mut rt = rune::Runtime::new(s, crate::view, (1200., 860.), rune::Env::new(false, 1.));
    rt.frame(0.);
    rt.settle_all();
    rt.frame(0.);
    rt
}

#[test]
fn work_between_messages_is_one_line_and_a_blocked_action_keeps_its_own() {
    let doc = chat();
    let steps: Vec<_> = rows(&doc, "Codex")
        .into_iter()
        .map(|row| row.step)
        .collect();
    assert_eq!(
        steps,
        [
            Step::Prompt,
            Step::Work(vec![0, 1, 2]),
            Step::Entry { at: 0, named: true },
            Step::Work(vec![3]),
            Step::Work(vec![4]),
            Step::Entry {
                at: 1,
                named: false
            },
        ]
    );
    let actions: Vec<_> = array(&doc["items"])[..3]
        .iter()
        .map(|item| Action::new(item, "Codex", ""))
        .collect();
    assert_eq!(log::work_line(&actions), "Read 1 file, ran 1 command");
    // A call that never reported back is not called finished work.
    let mut sent = tool("s", "Bash", "make", 1);
    sent["execution"] = "started".into();
    let sent = Action::new(&sent, "Codex", "");
    assert_eq!(log::work_line(&[sent]), "Called 1 tool");
}

#[test]
fn a_line_of_work_opens_in_place_for_every_agent() {
    for agent in ["claude_code", "codex", "muse"] {
        let mut rt = window(agent);
        assert!(rt.presented("work:c").is_some(), "{agent}");
        assert!(rt.presented("activity-a").is_none(), "{agent}");
        rt.update(|_, tx| tx.focus("work:c", true));
        rt.frame(0.);
        rt.key(KeyEvent {
            key: Key::Enter,
            mods: Default::default(),
        });
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
        assert!(rt.presented("activity-a").is_some(), "{agent}");
        assert!(!rt.state.workspace.timeline);
    }
}

#[test]
fn rows_keep_their_keys_when_an_older_page_arrives() {
    let keys =
        |doc: &Value| -> Vec<String> { rows(doc, "Codex").into_iter().map(|r| r.key).collect() };
    let whole = chat();
    let mut newer = chat();
    newer["items"].as_array_mut().unwrap().remove(0);
    newer["groups"][0]["activity_ids"]
        .as_array_mut()
        .unwrap()
        .remove(0);
    newer["groups"][0]["continued_before"] = true.into();
    let (before, after) = (keys(&newer), keys(&whole));
    assert_eq!(after.len(), before.len() + 1);
    assert_eq!(after[1..], before[..]);
}

#[test]
fn a_warning_is_counted_on_the_line_of_its_work() {
    let mut doc = chat();
    doc["items"][1]["status"] = "warning".into();
    assert_eq!(rows(&doc, "Codex")[1].step, Step::Work(vec![0, 1, 2]));
    // One whose work was only partly saved still asks for a look.
    doc["items"][1]["snapshot_partial"] = true.into();
    assert_eq!(rows(&doc, "Codex")[1].step, Step::Work(vec![0]));
}

#[test]
fn details_stand_beside_the_conversation_for_every_agent() {
    for agent in ["claude_code", "codex", "muse"] {
        let mut rt = window(agent);
        let press = |rt: &mut rune::Runtime<Desktop>, focus: &'static str| {
            rt.update(move |_, tx| tx.focus(focus, true));
            rt.frame(0.);
            rt.key(KeyEvent {
                key: Key::Enter,
                mods: Default::default(),
            });
            rt.frame(1. / 60.);
            rt.settle_all();
            rt.frame(0.);
        };
        press(&mut rt, "work:c");
        assert!(rt.presented("chat-list").is_some(), "{agent}");
        press(&mut rt, "activity-a");
        assert!(rt.presented("activity-detail-aside").is_some(), "{agent}");
        assert!(rt.presented("activity-detail-dialog").is_none(), "{agent}");
        // This window is too narrow for the list as well.
        assert!(rt.presented("chat-list").is_none(), "{agent}");
        // The conversation stays usable: another action replaces the first.
        press(&mut rt, "activity-c");
        assert!(inspector::selected(&rt.state, "c"), "{agent}");
        rt.update(|s, tx| {
            let escape = KeyEvent {
                key: Key::Escape,
                mods: Default::default(),
            };
            assert!(crate::key(s, &escape, tx));
        });
        rt.settle_all();
        rt.frame(0.);
        assert!(rt.presented("activity-detail-aside").is_none(), "{agent}");
        assert!(rt.presented("chat-list").is_some(), "{agent}");
        assert_eq!(rt.presented_focus_key(), Some("activity-c"), "{agent}");
    }
}
