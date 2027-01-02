use super::*;
use crate::runtime::Failure;
use serde_json::json;

type Page = rune::Runtime<Desktop>;

fn chat() -> String {
    format!("sref1_{}", "a".repeat(64))
}
fn waiting(provider: &str, kind: &str, action: Value) -> Value {
    let mut item = json!({"id":"one","kind":kind,"provider":provider,"session_ref":chat(),
        "question_id":action["question_id"],"summary":"Edit billing","reason":"Outside the task",
        "asked_at":"2026-12-07T09:00:00Z","action":action});
    item["action"]["session_ref"] = json!(chat());
    item
}
fn question(provider: &str) -> Value {
    waiting(
        provider,
        "rule",
        json!({"type":"answer","question_id":"Q-1"}),
    )
}
fn queue(items: Vec<Value>) -> Value {
    let provider = items
        .first()
        .map_or(json!("codex"), |i| i["provider"].clone());
    let count = items.len();
    json!({"schema_version":1,"total_groups":usize::from(count > 0),"total_items":count,
        "page":{"page":1,"pages":1,"total":count},
        "groups":if count == 0 { json!([]) } else { json!([{"session_ref":chat(),"project":"openbox",
            "project_root":"/work/openbox","provider":provider,"goal":"Fix login",
            "remaining_items":0,"items":items}]) }})
}
fn session(asked: bool) -> Value {
    json!({"schema_version":1,"session_ref":chat(),"session_id":"s","tool":"codex",
        "project_root":"/work/openbox","goal":{},"constraints":[],
        "questions":if asked { json!([{"id":"one"}]) } else { json!([]) }})
}
fn page(item: Value) -> Page {
    let mut s = Desktop::default();
    s.go(Section::Decisions);
    s.scope = crate::startup::Route::Ready;
    s.changes.script = Some(Default::default());
    s.docs.insert("attention", queue(vec![item]));
    s.loading = false;
    let mut rt = rune::Runtime::new(s, crate::view, (1200., 1400.), rune::Env::new(false, 1.));
    settled(&mut rt);
    rt
}
fn settled(rt: &mut Page) {
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
}
fn usable(rt: &Page, name: &str) -> Vec<[f32; 4]> {
    rt.elements()
        .into_iter()
        .filter(|e| e.role == "button" && e.focusable && !e.inert && !e.exiting)
        .filter(|e| e.label.as_deref() == Some(name))
        .map(|e| e.rect)
        .collect()
}
fn press(rt: &mut Page, name: &str) {
    let found = usable(rt, name);
    assert_eq!(found.len(), 1, "usable buttons named {name}");
    let [x, y, w, h] = found[0];
    rt.pointer_down(x + w / 2., y + h / 2.);
    rt.pointer_up(x + w / 2., y + h / 2.);
    settled(rt);
}
fn sent(rt: &Page) -> Vec<String> {
    let script = rt.state.changes.script.as_ref().unwrap();
    script.sent.iter().map(|c| c.argv.join(" ")).collect()
}
fn answered(rt: &mut Page, answer: crate::changes::Answer) {
    rt.update(|s, _| s.answer(answer));
    settled(rt);
}
fn seen(rt: &mut Page, docs: Vec<Option<Value>>) {
    rt.update(|s, _| s.seen(docs));
    settled(rt);
}
fn shows(rt: &Page, words: &str) -> bool {
    rt.elements()
        .iter()
        .any(|e| !e.exiting && e.text.as_deref().is_some_and(|t| t.contains(words)))
}
const ALLOW: &str = "Allow one retry: Edit billing";
const BLOCK: &str = "Keep blocked: Edit billing";

#[test]
fn an_answer_reaches_the_right_question_for_every_agent() {
    for (provider, name) in [
        ("claude-code", "Claude Code"),
        ("codex", "Codex"),
        ("muse", "Muse Code"),
    ] {
        for (button, verdict, said) in [
            (ALLOW, "continue", format!("Go back to {name}")),
            (BLOCK, "stop", format!("{name} was told not to do this")),
        ] {
            let mut rt = page(question(provider));
            press(&mut rt, button);
            assert_eq!(
                sent(&rt),
                [format!(
                    "session answer --json --session-ref {} Q-1 {verdict}",
                    chat()
                )]
            );
            assert!(usable(&rt, ALLOW).is_empty() && usable(&rt, BLOCK).is_empty());
            answered(
                &mut rt,
                Ok(json!({"schema_version":1,"event":"result","ok":true})),
            );
            assert!(shows(&rt, &said), "{provider} {verdict}");
            // Until the list catches up, the same question cannot be answered twice.
            assert!(usable(&rt, ALLOW).is_empty());
        }
    }
}

#[test]
fn a_note_goes_with_the_answer_and_a_required_one_is_waited_for() {
    let mut item = question("codex");
    item["action"]["reason_required"] = json!(true);
    let mut rt = page(item);
    assert!(
        usable(&rt, ALLOW).is_empty(),
        "the organization wants a reason"
    );
    rt.update(|s, _| {
        s.history
            .notes
            .insert("one".into(), TextEdit::new(" part of the task "));
    });
    settled(&mut rt);
    press(&mut rt, ALLOW);
    let argv = &rt.state.changes.script.as_ref().unwrap().sent[0].argv;
    assert!(argv.contains(&"--reason=part of the task".to_owned()));
}

#[test]
fn a_refused_answer_is_checked_and_never_sent_again() {
    let mut rt = page(question("codex"));
    press(&mut rt, ALLOW);
    let refusal = json!({"code":"already_resolved","answered_via":"agent_chat"});
    answered(
        &mut rt,
        Err(Failure {
            code: "already_resolved".into(),
            message: "already answered".into(),
            body: Some(refusal),
        }),
    );
    assert!(usable(&rt, ALLOW).is_empty(), "its status is being read");
    seen(
        &mut rt,
        vec![Some(queue(vec![])), Some(session(false)), None],
    );
    assert!(shows(
        &rt,
        "Already resolved in the agent’s chat. Your choice wasn’t applied."
    ));
    assert_eq!(sent(&rt).len(), 1);
}

#[test]
fn a_lost_reply_says_whether_the_question_still_waits() {
    let lost = || Err(Failure::new("cli_failed", "stopped"));
    let mut rt = page(question("codex"));
    press(&mut rt, BLOCK);
    answered(&mut rt, lost());
    let still = queue(vec![question("codex")]);
    seen(&mut rt, vec![Some(still), Some(session(true)), None]);
    assert!(shows(
        &rt,
        "This request is still waiting, so you can choose again."
    ));
    assert_eq!(usable(&rt, ALLOW).len(), 1);

    let mut rt = page(question("codex"));
    press(&mut rt, BLOCK);
    answered(&mut rt, lost());
    seen(&mut rt, vec![None, None, None]);
    assert!(shows(&rt, "Check again before choosing."));
    assert!(usable(&rt, ALLOW).is_empty());
    press(&mut rt, "Check again");
    let still = queue(vec![question("codex")]);
    seen(&mut rt, vec![Some(still), Some(session(true)), None]);
    assert_eq!(usable(&rt, ALLOW).len(), 1);
    assert_eq!(sent(&rt).len(), 1, "checking sends no answer");
}

#[test]
fn work_outside_the_goal_is_allowed_for_one_goal_revision() {
    let item = waiting(
        "claude-code",
        "drift",
        json!({"type":"allow_drift_once","question_id":"D-7A3F19C2B4E60D18","goal_revision":3}),
    );
    let mut rt = page(item.clone());
    press(&mut rt, "Allow one retry");
    assert_eq!(
        sent(&rt),
        [format!(
            "session drift allow-once --json --session-ref {} --goal-revision 3 D-7A3F19C2B4E60D18",
            chat()
        )]
    );
    let mut rt = page(item);
    press(&mut rt, BLOCK);
    assert!(sent(&rt).is_empty(), "unanswered, it is already blocked");
    assert!(shows(&rt, "can’t do this unless you allow it."));
}

#[test]
fn a_handover_is_decided_only_for_the_work_that_was_checked() {
    let binding = "b".repeat(64);
    let item = waiting(
        "muse",
        "handoff",
        json!({"type":"review_handoff","question_id":binding}),
    );
    for (button, verb) in [
        ("Dismiss handover", "dismiss-handoff"),
        ("Return for correction", "return-handoff"),
        ("Allow this handover once", "authorize-handoff"),
        ("Review again", "recheck-handoff"),
    ] {
        let mut rt = page(item.clone());
        press(&mut rt, button);
        assert_eq!(
            sent(&rt),
            [format!("session {verb} --json {} {binding}", chat())]
        );
    }
    let mut rt = page(item);
    press(&mut rt, "Allow this handover once");
    let changed = Failure::new("refused", "The rules or checkout changed since the review");
    answered(&mut rt, Err(changed));
    assert!(shows(&rt, "Choose Review again to check the current work"));
    assert!(usable(&rt, "Allow this handover once").is_empty());
    assert_eq!(usable(&rt, "Review again").len(), 1);
}

#[test]
fn letting_an_agent_decide_is_confirmed_and_taking_it_back_is_not() {
    for on in [false, true] {
        let mut rt = page(question("codex"));
        rt.update(|s, _| {
            s.docs.insert(
                "deciding",
                json!({"schema_version":1,"values":[{"key":DECIDES,"value":on}]}),
            );
        });
        settled(&mut rt);
        let click = |rt: &mut Page, key: &str| {
            let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            settled(rt);
        };
        click(&mut rt, "agent-decides");
        if !on {
            assert!(sent(&rt).is_empty() && shows(&rt, "Let your agent decide?"));
            click(&mut rt, "agent-decides-confirm");
        }
        let change = &rt.state.changes.script.as_ref().unwrap().sent[0];
        assert_eq!(change.argv.join(" "), "config set --json");
        let input: Value = serde_json::from_str(change.input.as_deref().unwrap()).unwrap();
        assert_eq!(input, json!({"changes":{DECIDES:!on}}));
    }
}

#[test]
fn unfinished_verification_can_be_tried_again_or_sent_back() {
    let item = waiting(
        "codex",
        "handoff",
        json!({"type":"review_handoff","question_id":"unverified"}),
    );
    let mut rt = page(item.clone());
    press(&mut rt, "Return for correction");
    assert_eq!(
        sent(&rt),
        [format!(
            "session return-handoff --json {} unverified",
            chat()
        )]
    );
    let reply = |session: String, pending: &str| {
        Ok(json!({"schema_version":1,"ok":true,
            "session":{"session_ref":session,"pending_handoff":pending}}))
    };
    let digest = "c".repeat(64);
    for (answer, said) in [
        (reply(chat(), &digest), "Verification finished."),
        (reply(chat(), ""), "No handover decision is pending."),
        (reply(chat(), "unverified"), "The check hasn’t finished."),
        (
            reply("another".into(), ""),
            "Couldn’t read the updated handover.",
        ),
        (Ok(json!({"ok":false})), "Couldn’t check again."),
        (
            Err(Failure::new("refused", "The chat has ended")),
            "The chat has ended",
        ),
    ] {
        let mut rt = page(item.clone());
        press(&mut rt, "Retry verification");
        assert_eq!(
            sent(&rt),
            [format!("session review-handoff --json {}", chat())]
        );
        assert!(
            usable(&rt, "Retry verification").is_empty(),
            "one at a time"
        );
        answered(&mut rt, answer);
        assert!(shows(&rt, said), "{said}");
    }
}

fn numbered(id: &str) -> Value {
    let mut item = question("codex");
    item["id"] = json!(id);
    item["question_id"] = json!(id);
    item["action"]["question_id"] = json!(id);
    item["summary"] = json!(format!("Edit {id}"));
    item
}
/// A page that shows two of four decisions of one chat.
fn preview() -> Page {
    let mut rt = page(numbered("Q-1"));
    rt.update(|s, _| {
        let mut doc = queue(vec![numbered("Q-1"), numbered("Q-2")]);
        doc["groups"][0]["remaining_items"] = json!(2);
        s.docs.insert("attention", doc);
    });
    settled(&mut rt);
    rt
}
fn whole() -> Value {
    queue(["Q-1", "Q-2", "Q-3", "Q-4"].map(numbered).to_vec())
}

#[test]
fn every_decision_of_a_chat_can_be_shown_and_answered_on_the_page() {
    let mut rt = preview();
    assert!(shows(&rt, "4 waiting"));
    press(&mut rt, "Show 2 more in this chat");
    let asked = queries(Section::Decisions, &rt.state.filters);
    let last = asked.last().unwrap();
    assert_eq!(last.name, "attention_chat");
    assert_eq!(last.args, ["attention", "--session-ref", &chat()]);
    assert!(rt.state.nav.current() == Section::Decisions);
    rt.update(|s, _| {
        s.docs.insert("attention_chat", whole());
        s.loading = false;
    });
    settled(&mut rt);
    assert!(shows(&rt, "Edit Q-4") && shows(&rt, "4 waiting"));
    assert!(!shows(&rt, "more in this chat"));
    // Only the last one is open, so that its buttons are in the window.
    rt.update(|s, _| {
        s.history.expand(&["Q-1".into()], false);
        s.history.expand(&["Q-4".into()], true);
    });
    settled(&mut rt);
    press(&mut rt, "Allow one retry: Edit Q-4");
    assert!(sent(&rt)[0].ends_with("Q-4 continue"), "{:?}", sent(&rt));
    answered(
        &mut rt,
        Ok(json!({"schema_version":1,"event":"result","ok":true})),
    );
    // The list from before the answer still holds it.
    assert!(!shows(&rt, "Edit Q-4") && shows(&rt, "Edit Q-3"));
}

#[test]
fn decisions_that_could_not_be_read_can_be_asked_for_again() {
    let mut rt = preview();
    press(&mut rt, "Show 2 more in this chat");
    rt.update(|s, _| s.loading = false);
    settled(&mut rt);
    assert!(shows(&rt, "Couldn’t load the other decisions."));
    assert!(shows(&rt, "4 waiting") && shows(&rt, "Edit Q-2"));
    assert_eq!(usable(&rt, "Try again").len(), 1);
}

#[test]
fn answered_decisions_open_their_chat_for_the_rest() {
    let mut rt = preview();
    rt.update(|s, _| s.filters.resolved = true);
    settled(&mut rt);
    assert_eq!(usable(&rt, "Open chat to see 2 more").len(), 1);
}

fn focused(rt: &mut Page) -> Option<String> {
    let mut key = None;
    rt.update(|_, tx| key = tx.focused().map(str::to_owned));
    key
}

#[test]
fn the_keyboard_moves_to_the_next_decision_after_an_answer() {
    let mut rt = page(numbered("Q-1"));
    rt.update(|s, _| {
        let doc = queue(vec![numbered("Q-1"), numbered("Q-2")]);
        s.docs.insert("attention", doc);
    });
    settled(&mut rt);
    press(&mut rt, "Keep blocked: Edit Q-1");
    let done = || Ok(json!({"schema_version":1,"event":"result","ok":true}));
    answered(&mut rt, done());
    rt.update(|s, tx| assert!(poll(s, tx)));
    settled(&mut rt);
    assert_eq!(focused(&mut rt).as_deref(), Some("decision-Q-2"));
    // After the last one the message about it is read.
    rt.update(|s, _| {
        s.docs.insert("attention", queue(vec![numbered("Q-2")]));
        s.loading = false;
        s.history.expand(&["Q-2".into()], true);
    });
    settled(&mut rt);
    press(&mut rt, "Keep blocked: Edit Q-2");
    answered(&mut rt, done());
    rt.update(|s, tx| assert!(poll(s, tx)));
    settled(&mut rt);
    assert_eq!(focused(&mut rt).as_deref(), Some("decision-notice"));
}

#[test]
fn back_returns_to_the_decision_a_chat_was_opened_from() {
    let mut rt = page(numbered("Q-1"));
    rt.update(|s, _| {
        s.filters.provider = Some("codex".into());
        s.history.expand(&["Q-1".into()], true);
    });
    settled(&mut rt);
    press(&mut rt, "Open chat");
    assert!(rt.state.nav.current() == Section::Workspace);
    assert_eq!(rt.state.filters.session, Some(chat()));
    rt.update(|s, tx| assert!(crate::pages::return_to_origin(s, tx)));
    rt.update(|s, _| {
        s.docs.insert("attention", queue(vec![numbered("Q-1")]));
        s.loading = false;
    });
    settled(&mut rt);
    assert!(rt.state.nav.current() == Section::Decisions);
    assert_eq!(rt.state.filters.provider.as_deref(), Some("codex"));
    assert_eq!(rt.state.filters.session, None);
    assert_eq!(focused(&mut rt).as_deref(), Some("decision-Q-1"));
    // Another page forgets where the chat came from.
    press(&mut rt, "Open chat");
    rt.update(|s, _| s.go(Section::Costs));
    rt.update(|s, _| s.go(Section::Workspace));
    rt.update(|s, tx| assert!(!crate::pages::return_to_origin(s, tx)));
}

/// Answered with three pages, where the read of page 2 has just failed.
fn later_page(agent: Option<&str>, error: &str) -> Page {
    let mut rt = page(question("codex"));
    rt.update(|s, _| {
        s.filters.resolved = true;
        s.filters.provider = agent.map(str::to_owned);
        let doc = s.docs.get_mut("attention").unwrap();
        doc["history_snapshot"] = json!("TOKEN1");
        doc["page"] = json!({"number":1,"pages":3,"total":60,"as_of":"2026-12-07T09:00:00Z"});
        assert!(set_page(s, 2, false, "2026-12-07T09:00:00Z"));
        s.refresh();
        assert_eq!(s.filters.history_snapshot.as_deref(), Some("TOKEN1"));
        let generation = s.generation;
        s.accept(generation, Err(error.into()));
    });
    settled(&mut rt);
    rt
}
fn asks(s: &Desktop) -> String {
    queries(Section::Decisions, &s.filters)[0].args.join(" ")
}

#[test]
fn an_expired_page_of_answers_starts_over_by_itself_once() {
    for agent in [None, Some("claude-code"), Some("codex"), Some("muse")] {
        for error in ["snapshot_expired", "invalid_snapshot"] {
            let mut rt = later_page(agent, error);
            assert!(rt.state.loading && rt.state.error.is_none());
            assert_eq!(rt.state.filters.page, 1);
            assert_eq!(rt.state.filters.provider.as_deref(), agent);
            assert!(!asks(&rt.state).contains("TOKEN1"));
            rt.update(|s, _| {
                let generation = s.generation;
                let docs = [("attention", queue(vec![question("codex")]))];
                s.accept(generation, Ok(crate::data::Documents::from(docs)));
            });
            settled(&mut rt);
            assert!(shows(&rt, "This list was updated"));

            let mut rt = later_page(agent, error);
            rt.update(|s, _| {
                let generation = s.generation;
                s.accept(generation, Err(error.into()));
                assert_eq!(s.generation, generation, "no second try");
            });
            settled(&mut rt);
            assert!(shows(&rt, "couldn’t load this page"));
        }
    }
}

#[test]
fn a_failed_page_of_answers_keeps_its_tabs_and_tries_the_first_page() {
    let mut rt = later_page(None, "cli_failed");
    assert!(shows(&rt, "couldn’t load this page"));
    assert_eq!(rt.state.filters.page, 2);
    let tabs = |rt: &Page| {
        let all = rt.elements();
        all.iter()
            .filter(|e| e.role == "tab" && e.focusable && !e.inert)
            .count()
    };
    assert_eq!(tabs(&rt), 2, "Waiting and Answered");
    press(&mut rt, "Try again");
    assert_eq!(rt.state.filters.page, 1);
    assert!(rt.state.loading && !asks(&rt.state).contains("TOKEN1"));
}
