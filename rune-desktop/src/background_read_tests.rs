//! What is on screen stays there while it is read again.
use super::*;
use crate::{data::lists, poll, view};
use rune::{Env, Runtime};
use serde_json::{Value, json};
use std::sync::mpsc;

const CHAT: &str = "sref1_1111111111111111111111111111111111111111111111111111111111111111";

fn sessions() -> Value {
    json!({"schema_version":1,"page":{"number":1,"pages":1,"total":1,"as_of":"2026-12-27T00:00:00Z"},
        "sessions":[{"session_ref":CHAT,"session_id":"one","tool":"codex","project_root":"/work/demo",
            "goal":{"text":"Tidy the report"},"origin":"user","updated_at":"2026-12-27T00:00:00Z"}]})
}
/// The list as the CLI prints it whole, from which the window cuts its pages.
fn chats(list: Value) -> (&'static str, Value) {
    let args = ["session", "list", "--workspace-view", "all", "--all"];
    (lists::WHOLE, json!({"args":args,"input":null,"list":list}))
}
fn peers() -> Value {
    json!({"schema_version":1,"enabled":true,"repos":[]})
}
/// A window whose reads are taken but never answered, as if each were slow.
fn window(
    section: Section,
    docs: &[(&'static str, Value)],
) -> (Runtime<Desktop>, mpsc::Receiver<()>) {
    let mut s = Desktop::default();
    s.scope = Route::Ready;
    s.filters.period = 1;
    let (wake, taken) = mpsc::sync_channel(64);
    s.reader = Some(Reader {
        wake,
        next: Default::default(),
    });
    s.go(section);
    if section == Section::Overview {
        s.refresh();
    }
    let docs: Documents = docs.iter().cloned().collect();
    s.accept(s.generation, Ok(docs));
    assert!(!s.loading && s.error.is_none());
    let mut rt = Runtime::new(s, view, (1300., 900.), Env::new(false, 1.));
    draw(&mut rt);
    (rt, taken)
}
fn draw(rt: &mut Runtime<Desktop>) {
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
}
fn has(rt: &Runtime<Desktop>, words: &str) -> bool {
    let all = rt.elements();
    all.iter()
        .any(|e| !e.exiting && e.text.as_deref().is_some_and(|t| t.contains(words)))
}

#[test]
fn the_workspace_settles_while_each_read_is_slower_than_the_poll() {
    let (mut rt, _taken) = window(
        Section::Workspace,
        &[("sessions", sessions()), ("peers", peers())],
    );
    assert!(has(&rt, "Recent chats"));
    for second in 0..60 {
        rt.update(|s, tx| {
            poll(s, f64::from(second), tx);
        });
        draw(&mut rt);
        assert!(has(&rt, "Recent chats"), "gone after {second} s");
        assert!(!has(&rt, "Loading chats…"), "loading after {second} s");
    }
}

#[test]
fn a_poll_never_puts_a_section_back_into_loading() {
    for (section, name, doc) in [
        (
            Section::Vault,
            "vault",
            json!({"schema_version":1,"accounts":[]}),
        ),
        (
            Section::Resources,
            "resources",
            json!({"schema_version":1,"mem":{}}),
        ),
    ] {
        let (mut rt, _taken) = window(section, &[(name, doc.clone())]);
        for second in 0..60 {
            rt.update(|s, tx| {
                poll(s, f64::from(second), tx);
            });
            assert!(!rt.state.loading, "{section:?} after {second} s");
            assert_eq!(rt.state.docs.get(name), Some(&doc), "{section:?}");
        }
    }
}

#[test]
fn opening_a_chat_keeps_the_list_beside_it() {
    let (mut rt, _taken) = window(
        Section::Workspace,
        &[("sessions", sessions()), ("peers", peers())],
    );
    rt.update(|s, _| {
        s.filters.session = Some(CHAT.into());
        s.refresh();
    });
    draw(&mut rt);
    assert!(rt.state.docs.contains_key("sessions"));
    assert!(has(&rt, "Tidy the report") && !has(&rt, "Loading chats…"));
}

#[test]
fn reading_the_same_page_again_keeps_it_on_screen() {
    let (mut rt, _taken) = window(
        Section::Workspace,
        &[("sessions", sessions()), ("peers", peers())],
    );
    rt.update(|s, _| s.refresh());
    draw(&mut rt);
    assert!(has(&rt, "Recent chats") && !has(&rt, "Loading chats…"));
}

/// Takes the reads the window sends to its background worker.
fn lane(rt: &mut Runtime<Desktop>) -> mpsc::Receiver<Reread> {
    let (port, jobs) = mpsc::channel();
    rt.update(|s, _| s.background.port = Some(port));
    jobs
}
fn at(rt: &mut Runtime<Desktop>, second: f64) {
    rt.update(|s, tx| {
        poll(s, second, tx);
    });
}
fn names(job: &Reread) -> Vec<&str> {
    let mut names: Vec<_> = job.queries.iter().map(|q| q.name).collect();
    names.sort_unstable();
    names
}

#[test]
fn the_next_wait_begins_when_the_read_before_it_ended() {
    let (mut rt, _taken) = window(
        Section::Workspace,
        &[("sessions", sessions()), ("peers", peers())],
    );
    let jobs = lane(&mut rt);
    at(&mut rt, 0.);
    at(&mut rt, 4.9);
    assert!(jobs.try_recv().is_err());
    at(&mut rt, 5.);
    let job = jobs.try_recv().unwrap();
    assert_eq!(names(&job), ["peers", "sessions"]);
    // It takes far longer than the pace, and no other one starts meanwhile.
    for second in 6..50 {
        at(&mut rt, f64::from(second));
        assert!(jobs.try_recv().is_err(), "a second read after {second} s");
    }
    rt.update(|s, _| {
        s.accept_again(job.page, Documents::from([("peers", peers())]));
        s.read_again();
    });
    at(&mut rt, 50.);
    at(&mut rt, 54.9);
    assert!(jobs.try_recv().is_err());
    at(&mut rt, 55.);
    assert_eq!(names(&jobs.try_recv().unwrap()), ["peers", "sessions"]);
}

#[test]
fn what_changes_slowly_is_read_each_minute_and_when_the_window_comes_back() {
    let status = json!({"schema_version":1,"tools":[],"health":"ok"});
    let docs = [("status", status), ("sessions", sessions())];
    let (mut rt, _taken) = window(Section::Overview, &docs);
    let jobs = lane(&mut rt);
    at(&mut rt, 0.);
    at(&mut rt, 59.);
    assert!(jobs.try_recv().is_err());
    at(&mut rt, 60.);
    let live = [
        "attention",
        "on_track",
        "recent",
        "sessions",
        "status",
        "today",
        "waiting",
    ];
    assert_eq!(names(&jobs.try_recv().unwrap()), live);
    rt.update(|s, _| s.read_again());
    rt.update(|s, _| s.in_front());
    assert_eq!(names(&jobs.try_recv().unwrap()), live);
    // Another page still keeps the sidebar right.
    rt.update(|s, _| {
        s.read_again();
        s.go(Section::Storage);
        s.accept(
            s.generation,
            Ok(Documents::from([("storage", json!({"schema_version":1}))])),
        );
        s.in_front();
    });
    assert_eq!(names(&jobs.try_recv().unwrap()), ["badge", "health"]);
    rt.update(|s, _| {
        let waiting = json!({"schema_version":1,"total_items":3});
        s.accept_again(s.background.page, Documents::from([("badge", waiting)]));
    });
    assert_eq!(rt.state.badge, Some(3));
    assert!(!rt.state.docs.contains_key("badge"));
}

#[test]
fn a_late_answer_is_not_put_on_another_page() {
    let (mut rt, _taken) = window(Section::Vault, &[("vault", json!({"accounts":[]}))]);
    let jobs = lane(&mut rt);
    at(&mut rt, 0.);
    at(&mut rt, 5.);
    let job = jobs.try_recv().unwrap();
    rt.update(|s, _| {
        s.go(Section::Storage);
        s.accept_again(job.page, Documents::from([("vault", json!({}))]));
    });
    assert!(job.cancel.load(Ordering::Acquire));
    assert!(!rt.state.docs.contains_key("vault"));
    // A chat that was left without another read is not opened again.
    let (mut rt, _taken) = window(Section::Workspace, &[("sessions", sessions())]);
    rt.update(|s, _| {
        let detail = json!({"session_ref":CHAT,"session_id":"one"});
        s.accept_again(
            s.background.page,
            Documents::from([("session_detail", detail)]),
        );
    });
    assert!(!rt.state.docs.contains_key("session_detail"));
}

#[test]
fn a_page_shows_each_document_before_the_last_one_came() {
    let (mut rt, _taken) = window(Section::Storage, &[("storage", json!({}))]);
    rt.update(|s, _| s.go(Section::Overview));
    draw(&mut rt);
    assert!(rt.state.loading && has(&rt, "Loading…"));
    rt.update(|s, _| {
        s.accept_part(
            s.generation,
            Documents::from([("sessions", sessions()), ("recent", sessions())]),
        );
    });
    draw(&mut rt);
    assert!(rt.state.loading);
    assert!(has(&rt, "Tidy the report") && has(&rt, "Loading agents…"));
    assert!(!has(&rt, "Loading…"));
}

#[test]
fn a_page_starts_with_the_list_it_had_until_the_profile_closes() {
    let (mut rt, _taken) = window(Section::Workspace, &[chats(sessions()), ("peers", peers())]);
    let jobs = lane(&mut rt);
    let away = |s: &mut Desktop| {
        s.go(Section::Storage);
        let page = Documents::from([("storage", json!({"schema_version":1}))]);
        s.accept(s.generation, Ok(page));
        assert!(!s.docs.contains_key("sessions"));
        s.go(Section::Workspace);
    };
    crate::runtime::stored::changed();
    rt.update(|s, _| away(s));
    draw(&mut rt);
    assert!(has(&rt, "Tidy the report") && !has(&rt, "Loading chats…"));
    // Behind that it is read again, as a change was made here meanwhile.
    let last = std::iter::from_fn(|| jobs.try_recv().ok()).last().unwrap();
    assert_eq!(names(&last), ["peers", "sessions"]);
    assert!(rt.state.shown.unread("sessions"));
    rt.update(|s, _| {
        s.block_profile(s.generation, Route::Unknown);
        s.scope = Route::Ready;
        s.go(Section::Storage);
        s.go(Section::Workspace);
    });
    assert!(!rt.state.docs.contains_key("sessions"));
}

#[test]
fn rules_open_with_the_newest_chats_while_the_whole_list_is_read() {
    let status = json!({"schema_version":1,"tools":[],"health":"ok","mode":"standalone"});
    let docs = [("status", status), chats(sessions())];
    let (mut rt, _taken) = window(Section::Overview, &docs);
    let jobs = lane(&mut rt);
    crate::runtime::stored::changed();
    rt.update(|s, _| s.go(Section::Rules));
    let next = rt
        .state
        .reader
        .as_ref()
        .unwrap()
        .next
        .lock()
        .unwrap()
        .take();
    let page = next.unwrap();
    // Its rules follow from what is known, so nothing waits for the list.
    assert!(page.known.contains_key("status") && page.known.contains_key("sessions"));
    assert!(page.queries.iter().all(|q| q.name != "sessions"));
    let whole = jobs.try_recv().unwrap();
    let list = whole.queries.iter().find(|q| q.name == "sessions").unwrap();
    assert_eq!(
        list.args,
        ["session", "list", "--workspace-view", "all", "--all"]
    );
}

fn rules_page(rt: &mut Runtime<Desktop>, folder: &str) {
    let list = json!({"schema_version":1,"mode":"local","repo":"local/someone/demo","read_for":folder,
        "rules":[{"label":"a","text":"Keep the tests","authority":"repo"}]});
    rt.update(|s, _| s.accept(s.generation, Ok(Documents::from([("rules", list)]))));
    draw(rt);
}
fn job(rt: &Runtime<Desktop>) -> Option<Job> {
    let reader = rt.state.reader.as_ref().unwrap();
    reader.next.lock().unwrap().take()
}

#[test]
fn another_project_in_rules_reads_its_rules_whatever_is_on_screen() {
    let status = json!({"schema_version":1,"tools":[],"health":"ok","mode":"standalone"});
    let (mut rt, _taken) = window(
        Section::Rules,
        &[
            ("status", status),
            ("sessions", sessions()),
            ("safety", json!({"schema_version":1,"checks":[]})),
            ("rule_review", json!({"schema_version":1})),
            ("model", json!({"schema_version":1})),
        ],
    );
    // The CLI names the repository. The folder it was asked about counts.
    rules_page(&mut rt, "/work/demo");
    assert!(has(&rt, "Keep the tests") && !has(&rt, "Couldn’t load rules"));
    drop(job(&rt));
    rt.update(|s, _| {
        s.filters.repo = Some("/work/other".into());
        s.refresh();
    });
    draw(&mut rt);
    let next = job(&rt).expect("nothing reads the rules of the other project");
    assert_eq!(next.rules.unwrap().repo.as_deref(), Some("/work/other"));
    assert!(next.known.contains_key("sessions") && next.known.contains_key("status"));
    assert!(rt.state.loading && !has(&rt, "Couldn’t load rules"));
    rules_page(&mut rt, "/work/other");
    assert!(has(&rt, "Keep the tests"));
}

#[test]
fn rules_follow_the_project_of_the_newest_chat() {
    let status = json!({"schema_version":1,"tools":[],"health":"ok","mode":"standalone"});
    let docs = [("status", status), ("sessions", sessions())];
    let (mut rt, _taken) = window(Section::Rules, &docs);
    rules_page(&mut rt, "/work/demo");
    drop(job(&rt));
    let again = |rt: &mut Runtime<Desktop>, list: Value| {
        rt.update(|s, _| {
            s.accept_again(s.background.page, Documents::from([("sessions", list)]));
        });
    };
    again(&mut rt, sessions());
    assert!(job(&rt).is_none());
    let mut newer = sessions();
    newer["sessions"][0]["project_root"] = "/work/new".into();
    again(&mut rt, newer);
    assert!(job(&rt).is_some());
    assert!(!rt.state.docs.contains_key("rules"));
}

#[test]
fn a_page_that_ends_late_keeps_what_was_read_again_meanwhile() {
    let (mut rt, _taken) = window(Section::Storage, &[("storage", json!({}))]);
    let list = |text: &str| {
        let mut list = sessions();
        list["sessions"][0]["goal"]["text"] = text.into();
        Documents::from([("recent", list)])
    };
    rt.update(|s, _| {
        s.go(Section::Overview);
        s.accept_part(s.generation, list("Older"));
        s.accept_again(s.background.page, list("Newer"));
        s.accept(s.generation, Ok(list("Older")));
    });
    draw(&mut rt);
    assert!(has(&rt, "Newer") && !has(&rt, "Older"));
}

#[test]
fn a_read_beside_the_page_loses_nothing_the_page_still_lacks() {
    let (mut rt, _taken) = window(Section::Workspace, &[("sessions", sessions())]);
    let jobs = lane(&mut rt);
    rt.update(|s, _| {
        s.filters.session = Some(CHAT.into());
        s.workspace.open_timeline(None);
        s.refresh();
    });
    let list = jobs.try_recv().unwrap();
    assert_eq!(names(&list), ["sessions"]);
    // Details are still missing when the timeline alone is asked for again.
    rt.update(|s, _| {
        workspace::filter_for_test(s);
        assert!(list.cancel.load(Ordering::Acquire));
        s.read_again();
    });
    let behind = jobs.try_recv().unwrap();
    assert_eq!(names(&behind), ["peers", "session_detail", "sessions"]);
    // Another read beside the page does not throw its answer away.
    rt.update(|s, _| {
        s.generation += 1;
        s.accept_again(behind.page, Documents::from([("peers", peers())]));
    });
    assert!(rt.state.docs.contains_key("peers"));
}

fn row(n: usize) -> Value {
    json!({"session_ref":format!("ref-{n:02}"),"session_id":format!("chat-{n}"),"tool":"codex",
        "project_root":"/work/demo","goal":{"text":format!("Task {n:02}"),"status":"active"},
        "pending_question":n == 3,"origin":"user","updated_at":"2026-12-27T00:00:00Z"})
}
fn many(rows: impl Iterator<Item = usize>) -> Value {
    let rows: Vec<_> = rows.map(row).collect();
    json!({"schema_version":1,"page":{"number":1,"pages":1,"size":rows.len(),"total":rows.len(),
        "as_of":"2026-12-27T00:00:00Z"},"sessions":rows})
}

#[test]
fn load_more_adds_rows_at_once_and_asks_no_program() {
    let (mut rt, taken) = window(
        Section::Workspace,
        &[chats(many(0..25)), ("peers", peers())],
    );
    let jobs = lane(&mut rt);
    while taken.try_recv().is_ok() {}
    assert!(has(&rt, "Task 09") && !has(&rt, "Task 10"));
    for (last, more) in [(19, true), (24, false)] {
        rt.update(|s, _| workspace::load_more(s));
        draw(&mut rt);
        assert!(!rt.state.loading && !has(&rt, "Loading chats…"));
        assert!(has(&rt, "Task 00") && has(&rt, &format!("Task {last}")));
        assert_eq!(has(&rt, "Load more"), more);
    }
    assert!(taken.try_recv().is_err() && jobs.try_recv().is_err());
    // A newer list keeps as many rows, without a gap or a double.
    let newer = many((0..26).rev());
    rt.update(|s, _| s.accept_again(s.background.page, Documents::from([chats(newer)])));
    draw(&mut rt);
    let shown = rt.elements();
    let count = |words: &str| {
        let of = |e: &&rune::ElementInfo| e.key.as_deref() == Some(&format!("chat-true-{words}"));
        shown.iter().filter(of).count()
    };
    assert_eq!(
        (count("ref-25"), count("ref-00"), count("ref-13")),
        (1, 1, 1)
    );
    assert!(!has(&rt, "The list of chats changed"));
}

#[test]
fn rows_stay_while_a_next_page_has_to_be_read() {
    let (mut rt, _taken) = window(
        Section::Workspace,
        &[chats(many(0..25)), ("peers", peers())],
    );
    rt.update(|s, _| {
        s.shown.forget();
        workspace::load_more(s)
    });
    draw(&mut rt);
    assert!(rt.state.loading && has(&rt, "Task 00") && has(&rt, "Task 09"));
    assert!(has(&rt, "Loading…") && !has(&rt, "Load more") && !has(&rt, "Loading chats…"));
}

#[test]
fn a_filter_answers_from_the_list_that_is_there() {
    let (mut rt, taken) = window(
        Section::Workspace,
        &[chats(many(0..25)), ("peers", peers())],
    );
    while taken.try_recv().is_ok() {}
    rt.update(|s, _| workspace::choose_state(s, 1));
    draw(&mut rt);
    assert!(has(&rt, "Task 03") && !has(&rt, "Task 04") && !rt.state.loading);
    assert!(taken.try_recv().is_err());
    // All activity is another part of that list, with what no person started.
    let mut list = many(0..5);
    list["sessions"][1]["origin"] = "background".into();
    list["sessions"][2]["origin"] = "unknown".into();
    rt.update(|s, _| {
        workspace::choose_state(s, 0);
        s.accept(s.generation, Ok(Documents::from([chats(list)])))
    });
    draw(&mut rt);
    assert!(has(&rt, "Task 00") && !has(&rt, "Task 01") && !has(&rt, "Task 02"));
    rt.update(|s, _| workspace::choose(s, "Workspace view", "all"));
    draw(&mut rt);
    assert!(!rt.state.loading && has(&rt, "Task 01") && has(&rt, "Task 02"));
    rt.update(|s, _| workspace::choose(s, "Workspace view", "chats"));
    draw(&mut rt);
    assert!(has(&rt, "Task 00") && !has(&rt, "Task 01"));
    assert!(taken.try_recv().is_err());
}

#[test]
fn an_empty_list_of_chats_tells_where_the_others_are() {
    let mut list = many(0..2);
    for row in list["sessions"].as_array_mut().unwrap() {
        row["origin"] = "unknown".into();
    }
    let (rt, _taken) = window(Section::Workspace, &[chats(list), ("peers", peers())]);
    assert!(has(&rt, workspace::NO_CHATS) && has(&rt, "See all activity"));
    let (rt, _taken) = window(Section::Workspace, &[chats(many(0..0)), ("peers", peers())]);
    assert!(has(&rt, "No chats yet.") && !has(&rt, workspace::NO_CHATS));
}

#[test]
fn a_search_begins_with_what_the_list_says() {
    let (mut rt, _taken) = window(
        Section::Workspace,
        &[chats(many(0..25)), ("peers", peers())],
    );
    rt.update(|s, _| {
        s.filters.search = "task 07".into();
        workspace::reset(s)
    });
    draw(&mut rt);
    assert!(has(&rt, "Task 07") && !has(&rt, "Task 08"));
    assert!(rt.state.loading && has(&rt, "Updating chats…"));
}

fn waiting() -> Value {
    json!({"schema_version":1,"total_items":1,"total_groups":1,"provider_counts":{},"page":{"number":1,"pages":1},
        "groups":[{"session_ref":CHAT,"provider":"codex","project":"demo","project_root":"/work/demo","goal":"Tidy",
            "items":[{"id":"one","question_id":"Q-1","session_ref":CHAT,"provider":"codex","kind":"rule",
                "summary":"Review requested change","asked_at":"2026-12-27T00:00:00Z",
                "action":{"type":"answer","session_ref":CHAT,"question_id":"Q-1"}}]}]})
}

#[test]
fn a_decision_from_before_is_not_answered_until_it_was_read_again() {
    let (mut rt, _taken) = window(Section::Decisions, &[("attention", waiting())]);
    let jobs = lane(&mut rt);
    let off = |rt: &Runtime<Desktop>| {
        let all = rt.elements();
        let of = |e: &&rune::ElementInfo| e.key.as_deref() == Some("decision-allow-one");
        !all.iter().find(of).expect("the decision").focusable
    };
    rt.update(|s, _| s.changes.script = Some(Default::default()));
    draw(&mut rt);
    assert!(!off(&rt));
    crate::runtime::stored::changed();
    rt.update(|s, _| {
        s.go(Section::Storage);
        s.go(Section::Decisions);
    });
    draw(&mut rt);
    // It is there at once, but may have been answered since.
    assert!(has(&rt, "Review requested change") && has(&rt, "Checking what still waits"));
    assert!(off(&rt));
    let job = std::iter::from_fn(|| jobs.try_recv().ok()).last().unwrap();
    assert!(names(&job).contains(&"attention"));
    rt.update(|s, _| s.accept_again(job.page, Documents::from([("attention", waiting())])));
    draw(&mut rt);
    assert!(!off(&rt) && !has(&rt, "Checking what still waits"));
}

#[test]
fn what_cannot_be_read_again_is_not_shown_on() {
    let (mut rt, _taken) = window(Section::Decisions, &[("attention", waiting())]);
    let _jobs = lane(&mut rt);
    crate::runtime::stored::changed();
    rt.update(|s, _| {
        s.go(Section::Storage);
        s.go(Section::Decisions);
        assert!(s.docs.contains_key("attention"));
        s.background.reading = vec!["attention"];
        s.read_again();
    });
    // It is asked for as on a first visit, where a failure is told.
    assert!(!rt.state.docs.contains_key("attention") && rt.state.loading);
    assert!(rt.state.asked.contains(&"attention"));
}

#[test]
fn another_plan_shows_nothing_from_before() {
    let status = |mode: &str| json!({"schema_version":1,"tools":[],"health":"ok","mode":mode});
    let (mut rt, _taken) = window(Section::Decisions, &[("attention", waiting())]);
    rt.update(|s, _| {
        s.go(Section::Agents);
        s.accept(
            s.generation,
            Ok(Documents::from([("status", status("standalone"))])),
        );
        s.accept_again(
            s.background.page,
            Documents::from([("status", status("cloud"))]),
        );
        s.go(Section::Decisions);
    });
    assert!(!rt.state.docs.contains_key("attention") && rt.state.loading);
}

#[test]
fn a_rule_from_before_is_not_changed_until_it_was_read_again() {
    let status = json!({"schema_version":1,"tools":[],"health":"ok","mode":"standalone"});
    let docs = [("status", status.clone()), chats(sessions())];
    let (mut rt, _taken) = window(Section::Rules, &docs);
    let _jobs = lane(&mut rt);
    rt.update(|s, _| s.changes.script = Some(Default::default()));
    rules_page(&mut rt, "/work/demo");
    let off = |rt: &Runtime<Desktop>| {
        let all = rt.elements();
        let of = |e: &&rune::ElementInfo| e.key.as_deref() == Some("rule-switch-a");
        !all.iter().find(of).expect("the rule").focusable
    };
    assert!(!off(&rt));
    crate::runtime::stored::changed();
    rt.update(|s, _| {
        s.go(Section::Storage);
        s.go(Section::Rules);
    });
    draw(&mut rt);
    assert!(has(&rt, "Keep the tests") && off(&rt));
    rt.update(|s, _| {
        let fresh = Documents::from([("status", status), chats(sessions())]);
        s.accept_again(s.background.page, fresh);
    });
    assert!(off(&rt));
    rules_page(&mut rt, "/work/demo");
    assert!(!off(&rt));
}

#[test]
fn a_timeline_filter_does_not_break_the_list_that_is_still_read() {
    let (mut rt, _taken) = window(Section::Workspace, &[("peers", peers())]);
    let _jobs = lane(&mut rt);
    rt.update(|s, _| {
        s.background.reading = vec!["sessions"];
        s.background.running = true;
    });
    draw(&mut rt);
    assert!(!rt.state.loading);
    assert!(has(&rt, "Loading chats…") && !has(&rt, "The list of chats changed"));
}

#[test]
fn a_list_from_before_the_rebuild_is_read_again_by_the_next_page() {
    let mut older = sessions();
    older[crate::runtime::stored::LAST_KNOWN] = true.into();
    let (mut rt, _taken) = window(Section::Overview, &[chats(older)]);
    let jobs = lane(&mut rt);
    rt.update(|s, _| s.go(Section::Workspace));
    assert!(rt.state.docs.contains_key("sessions"));
    assert!(names(&jobs.try_recv().unwrap()).contains(&"sessions"));
}

#[test]
fn nothing_of_restored_history_is_shown_once_setup_is_done() {
    let (mut rt, _taken) = window(Section::Workspace, &[chats(sessions()), ("peers", peers())]);
    rt.update(|s, _| {
        s.go(Section::Storage);
        s.enter_ready(json!({}));
        s.go(Section::Workspace);
    });
    assert!(!rt.state.docs.contains_key("sessions") && rt.state.loading);
}
