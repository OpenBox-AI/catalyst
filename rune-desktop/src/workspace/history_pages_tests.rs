use super::*;
use serde_json::json;

fn page(n: u8) -> Value {
    let id = format!("a1_{n:064x}");
    let mut doc = json!({
        "mode":"list","session_ref":"selected","schema_version":1,"projection_version":2,
        "recorded_as_of":"2026-11-20T01:20:00Z","snapshot":"stable","page":{"size":25,"total":3,"next_cursor":if n==3{""}else{"next"}},
        "items":[{"activity_id":id,"kind":"tool"}],
        "groups":[{"kind":"turn","turn_id":"same","thread_id":"thread","prompt":{"state":"captured","text":"Plan"},
            "entries":[],"summary":{"actions":3},"continued_before":n>1,"continued_after":n<3,"activity_ids":[id]}]
    });
    if n > 1 {
        doc["page"]["previous_cursor"] = json!(format!("older{n}"))
    }
    doc
}

#[test]
fn a_split_turn_keeps_one_prompt_and_the_outer_edges_until_complete() {
    let mut shown = page(3);
    assert!(prepend(&mut shown, page(2)));
    assert_eq!(shown["groups"][0]["continued_before"], true);
    assert_eq!(shown["groups"][0]["continued_after"], false);
    assert!(prepend(&mut shown, page(1)));
    assert_eq!(array(&shown["groups"]).len(), 1);
    assert_eq!(shown["groups"][0]["continued_before"], false);
    assert_eq!(shown["groups"][0]["prompt"]["text"], "Plan");
    assert_eq!(array(&shown["items"]).len(), 3);
    assert_eq!(array(&shown["groups"][0]["activity_ids"]).len(), 3);
    assert!(shown["page"].get("previous_cursor").is_none());
}

#[test]
fn mismatched_or_overlapping_pages_cannot_change_the_displayed_history() {
    for (path, value) in [
        ("/session_ref", json!("other")),
        ("/snapshot", json!("changed")),
        ("/projection_version", json!(1)),
        ("/groups/0/turn_id", json!("other")),
        ("/groups/0/thread_id", json!("other")),
        ("/groups/0/continued_after", json!(false)),
        ("/groups/0/prompt/state", json!("withheld")),
        ("/groups/0/entries", json!([{"text":"different"}])),
        ("/page/previous_cursor", json!("older3")),
        ("/page/previous_cursor", json!("invalid token")),
        ("/page/total", json!(4)),
    ] {
        let mut older = page(2);
        *older.pointer_mut(path).unwrap() = value;
        let mut shown = page(3);
        assert!(!prepend(&mut shown, older), "{path}");
        assert_eq!(shown, page(3));
    }
    let mut duplicate = page(2);
    duplicate["items"] = page(3)["items"].clone();
    duplicate["groups"][0]["activity_ids"] = page(3)["groups"][0]["activity_ids"].clone();
    assert!(!prepend(&mut page(3), duplicate));
}

/// An installed program from before long pages is asked again, once, for a
/// short one. Whatever else goes wrong is said.
#[test]
fn a_refused_long_page_is_asked_for_again_as_a_short_one() {
    let mut s = Desktop::default();
    let (wake, _rx) = std::sync::mpsc::sync_channel(1);
    s.reader = Some(crate::Reader {
        wake,
        next: Default::default(),
    });
    s.scope = crate::startup::Route::Ready;
    s.nav.go(crate::Section::Workspace);
    s.loading = false;
    s.filters.session = Some("selected".into());
    s.docs.insert("timeline", page(3));
    let asked = |s: &Desktop| {
        let next = s.reader.as_ref().unwrap().next.lock().unwrap();
        let queries = &next.as_ref().unwrap().queries;
        queries.last().unwrap().args.join(" ")
    };
    let short = "timeline --session-ref selected --snapshot stable --cursor older3";
    let long = format!("{short} --page-size 500");
    load_older(&mut s);
    assert_eq!(asked(&s), long);
    s.accept(s.generation, Err("cli_failed".into()));
    assert!(s.loading && !s.workspace.history.failed);
    assert_eq!(asked(&s), short);
    s.accept(s.generation, Err("cli_failed".into()));
    assert!(!s.loading && s.workspace.history.failed);
    load_older(&mut s);
    s.accept(s.generation, Ok(Documents::from([("timeline", page(2))])));
    assert_eq!(array(&s.docs["timeline"]["items"]).len(), 2);
}

#[test]
fn repeated_clicks_late_pages_and_reload_are_generation_scoped() {
    let mut s = Desktop::default();
    s.nav.go(crate::Section::Workspace);
    s.filters.session = Some("selected".into());
    s.docs.insert("timeline", page(3));
    load_older(&mut s);
    let pending = s.generation;
    load_older(&mut s);
    assert_eq!(s.generation, pending);
    assert_eq!(s.filters.timeline_cursor.as_deref(), Some("older3"));
    s.accept(pending, Err("snapshot_expired".into()));
    assert!(s.workspace.history.failed);
    assert_eq!(s.docs["timeline"], page(3));
    load_older(&mut s);
    s.accept(s.generation, Ok(Documents::from([("timeline", page(2))])));
    assert_eq!(array(&s.docs["timeline"]["items"]).len(), 2);
    load_older(&mut s);
    let stale = s.generation;
    s.filters.session = Some("other".into());
    s.refresh();
    assert!(s.filters.timeline_cursor.is_none() && s.filters.timeline_snapshot.is_none());
    s.accept(stale, Ok(Documents::from([("timeline", page(1))])));
    assert!(!s.docs.contains_key("timeline"));
}

#[test]
#[ignore = "requires recorded browser timeline pages"]
fn recorded_browser_history_loads_all_earlier_items_once() {
    let dir = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut s = crate::fixtures::open(&dir).unwrap();
    s.go(crate::Section::Workspace);
    let rows = s.docs["sessions"].clone();
    let mut totals = HashSet::new();
    for row in array(&rows["sessions"]) {
        s.filters.session = Some(reference(row).into());
        s.refresh();
        assert!(s.error.is_none());
        let total = s.docs["timeline"]["page"]["total"].as_u64().unwrap() as usize;
        if total < 61 {
            continue;
        }
        let snapshot = s.docs["timeline"]["snapshot"].clone();
        totals.insert(total);
        let mut remaining = total;
        while s.docs["timeline"]["page"].get("previous_cursor").is_some() {
            let count = array(&s.docs["timeline"]["items"]).len();
            assert!(total - count < remaining);
            remaining = total - count;
            load_older(&mut s);
            assert!(!s.workspace.history.failed);
            assert_eq!(s.docs["timeline"]["snapshot"], snapshot);
            assert_eq!(s.docs["sessions"], rows);
        }
        let doc = &s.docs["timeline"];
        let ids: Vec<_> = array(&doc["items"])
            .iter()
            .map(|r| field(r, "activity_id"))
            .collect();
        assert_eq!(ids.len(), total);
        assert_eq!(ids.iter().collect::<HashSet<_>>().len(), total);
        let groups = array(&doc["groups"]);
        assert!(
            groups
                .iter()
                .all(|g| g["continued_before"] == false && g["continued_after"] == false)
        );
        assert!(
            groups
                .iter()
                .flat_map(|g| array(&g["activity_ids"]))
                .map(|id| id.as_str().unwrap())
                .eq(ids)
        );
        assert!(s.reader.is_none());
    }
    assert!(totals.contains(&61) && totals.contains(&181));
}

#[test]
fn return_follows_the_recorded_tool_link_and_reloads_older_history() {
    let mut s = Desktop::default();
    s.nav.go(crate::Section::Workspace);
    s.scope = crate::startup::Route::Ready;
    s.filters.session = Some("selected".into());
    s.docs.insert(
        "sessions",
        json!({"page":{"number":1,"as_of":"now","pages":1},"sessions":[
            {"session_ref":"selected","tool":"muse","project_root":"/workspace/example"}
        ]}),
    );
    let mut initial = page(3);
    initial["items"][0]["title"] = json!("Read");
    let id = field(&initial["items"][0], "activity_id").to_owned();
    s.docs.insert("timeline", initial);
    let mut rt = rune::Runtime::new(s, crate::view, (1100., 800.), rune::Env::new(false, 1.));
    rt.frame(0.);
    let enter = |rt: &mut rune::Runtime<Desktop>, target: &str| {
        for _ in 0..60 {
            if rt.presented_focus_key() == Some(target) {
                break;
            }
            rt.key(KeyEvent {
                key: Key::Tab,
                mods: Default::default(),
            });
            rt.frame(0.);
        }
        assert_eq!(rt.presented_focus_key(), Some(target));
        rt.key(KeyEvent {
            key: Key::Enter,
            mods: Default::default(),
        });
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
    };
    // The action's own line opens its details, and the timeline is a tab away.
    enter(&mut rt, &format!("activity-{id}"));
    assert!(rt.state.workspace.inspector.is_some() && !rt.state.workspace.timeline);
    rt.update(|s, _| {
        inspector::close(s);
        s.workspace.open_timeline(Some(id.clone()))
    });
    rt.frame(0.);
    assert!(rt.state.workspace.timeline);
    assert_eq!(rt.state.workspace.activity.as_ref(), Some(&id));
    enter(&mut rt, "checks-goal");
    assert!(rt.state.workspace.goal);
    enter(&mut rt, "checks-timeline");
    assert!(!rt.state.workspace.goal);
    assert_eq!(rt.state.workspace.activity.as_ref(), Some(&id));
    // The top of the log is in view, so the page before it is already loading.
    assert!(rt.state.loading);
    assert!(rt.state.filters.timeline_cursor.is_some());
    let generation = rt.state.generation;
    rt.update(|s, _| s.accept(generation, Err("snapshot_expired".into())));
    rt.frame(0.);
    assert!(!rt.state.loading);
    // A failed read waits for the developer to retry it.
    enter(&mut rt, "load-older-history");
    assert!(rt.state.loading);
    assert_eq!(rt.state.generation, generation + 1);
    rt.update(|s, _| s.refresh());
    assert!(rt.state.filters.timeline_cursor.is_none());
    assert!(rt.state.filters.timeline_snapshot.is_none());
    assert_eq!(rt.state.generation, generation + 2);
}

#[test]
fn group_order_can_differ_from_record_order_but_membership_must_be_exact() {
    let mut doc = page(3);
    let other = page(2);
    doc["items"]
        .as_array_mut()
        .unwrap()
        .push(other["items"][0].clone());
    doc["groups"][0]["activity_ids"]
        .as_array_mut()
        .unwrap()
        .insert(0, other["items"][0]["activity_id"].clone());
    assert!(valid_list(&doc));
    let mut duplicate = doc.clone();
    duplicate["groups"][0]["activity_ids"][1] = duplicate["groups"][0]["activity_ids"][0].clone();
    assert!(!valid_list(&duplicate));
    let mut unknown = doc.clone();
    unknown["groups"][0]["activity_ids"][1] = "unrelated".into();
    assert!(!valid_list(&unknown));
    doc["items"][1] = doc["items"][0].clone();
    assert!(!valid_list(&doc));
}
