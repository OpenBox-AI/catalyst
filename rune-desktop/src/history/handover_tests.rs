use super::*;
use serde_json::json;

const ASKED: &str = "2026-12-07T10:00:00Z";

fn pending() -> Value {
    json!({
        "title": "Preserve the schema and keep every existing field in the response.",
        "source": "session", "constraint_id": "C-1", "count": 1, "refs": ["R-one"],
        "outstanding": true, "applicability": "applies", "verification": "pending",
        "applies_because": "Requested in this session.", "reason": "No evidence yet.",
        "next_step": "Compare both responses.",
    })
}
fn changed(changes: Value) -> Value {
    let mut review = pending();
    for (key, value) in changes.as_object().unwrap() {
        if value.is_null() {
            review.as_object_mut().unwrap().remove(key);
        } else {
            review[key] = value.clone();
        }
    }
    review
}

/// A chat's Goal & rules page, with this in its record.
fn chat(extra: Value) -> rune::Runtime<Desktop> {
    let mut s = Desktop::default();
    s.go(Section::Workspace);
    s.scope = crate::startup::Route::Ready;
    s.filters.session = Some("chat".into());
    s.workspace.tour_tab(true);
    s.loading = false;
    s.docs.insert(
        "sessions",
        json!({"page":{"number":1,"as_of":"now","pages":1},"sessions":[
            {"session_ref":"chat","session_id":"one","tool":"codex","project_root":"/one"}
        ]}),
    );
    let mut doc = json!({"schema_version":1,"session_id":"one","session_ref":"chat","tool":"codex",
        "project_root":"/one","goal":{"text":"Review"},"constraints":[]});
    for (key, value) in extra.as_object().unwrap() {
        doc[key] = value.clone();
    }
    s.docs.insert("session_detail", doc);
    let mut rt = rune::Runtime::new(
        s,
        crate::view as fn(&Desktop, &mut rune::Cx<Desktop>) -> El,
        (1100., 2400.),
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
fn shown(rt: &rune::Runtime<Desktop>) -> Vec<String> {
    rt.elements()
        .into_iter()
        .filter(|e| !e.exiting)
        .filter_map(|e| e.text)
        .collect()
}
fn has(rt: &rune::Runtime<Desktop>, words: &str) -> bool {
    shown(rt).iter().any(|t| t.contains(words))
}
fn open(rt: &mut rune::Runtime<Desktop>, name: &str) {
    let found = rt
        .elements()
        .into_iter()
        .find(|e| e.role == "button" && e.label.as_deref() == Some(name))
        .unwrap_or_else(|| panic!("missing {name} in {:?}", shown(rt)));
    let [x, y, w, h] = found.rect;
    rt.pointer_down(x + w / 2., y + h / 2.);
    rt.pointer_up(x + w / 2., y + h / 2.);
    settle(rt);
}

#[test]
fn a_chat_with_nothing_to_hand_over_has_no_card() {
    let rt = chat(json!({}));
    assert!(!has(&rt, "Ready to hand over?"));
}

#[test]
fn rules_are_counted_once_and_unclear_ones_apart_from_pending_ones() {
    let rt = &mut chat(json!({
        "readiness_complete": true, "readiness_checked_at": ASKED,
        "rule_reviews": [
            pending(),
            changed(json!({"title":"Run tests","source":"repo","constraint_id":null,"verification":"verified",
                "outstanding":false,"count":3,"refs":["R-one","R-two","R-three"]})),
            changed(json!({"title":"Review styles","source":"personal","constraint_id":null,
                "applicability":"uncertain","refs":["R-four"]})),
            changed(json!({"title":"Check layout","applicability":"not_applicable","refs":["R-five"],
                "outstanding":false,"reason":"No interface changes."})),
        ],
    }));
    for words in [
        "Ready to hand over?",
        "2 of 3 verified · 1 needs review",
        "C-1",
        "Pending",
        "Personal",
        "Check what this covers",
        "Requested in this session.",
        "Next step · Compare both responses.",
    ] {
        assert!(has(rt, words), "{words} in {:?}", shown(rt));
    }
    assert!(!has(rt, "Run tests") && !has(rt, "Check layout"));
    open(rt, "Verified (2)");
    assert!(has(rt, "Run tests") && has(rt, "Repository") && has(rt, "2 checks"));
    open(rt, "Not applicable (1)");
    assert!(has(rt, "No interface changes."));
}

#[test]
fn an_unfinished_check_never_says_that_no_rules_apply() {
    assert!(has(
        &chat(json!({"readiness_complete": true})),
        "No rules apply right now"
    ));
    let rt = chat(json!({"readiness_complete": false}));
    assert!(has(&rt, "Last check incomplete") && !has(&rt, "No rules apply"));
    assert!(has(
        &rt,
        "Last check unavailable. Catalyst checks the current work again before handover."
    ));
}

#[test]
fn old_results_say_so_instead_of_giving_a_count() {
    let rt = chat(json!({
        "history_gap": "unavailable",
        "rule_reviews": [
            {"title":"C 2","reason":"Review this instruction.","next_step":"","refs":["legacy"],"count":1,"outstanding":true},
            changed(json!({"outstanding":false,"verification":"verified"})),
        ],
    }));
    for words in ["Rule for this chat", "C-2", "Showing previous results"] {
        assert!(has(&rt, words), "{words}");
    }
    assert!(!has(&rt, "1 of 1 verified"));
}

#[test]
fn a_waiting_handover_shows_its_reference_and_receipts_only_when_asked() {
    let rt = &mut chat(json!({
        "pending_handoff": "a".repeat(64),
        "tracked_rules": [
            {"ref":"R-test","rule_uid":"guide-check","mode":"reminder","outcome":"unverified","acknowledged":true},
        ],
    }));
    assert!(has(rt, "then return the work for correction"));
    assert!(has(rt, "Rule descriptions are unavailable."));
    assert!(!has(rt, "guide-check"));
    open(rt, "Handover technical details");
    assert!(has(rt, "guide-check") && has(rt, "Reminder · Acknowledged · Unverified"));
    assert!(has(rt, &"a".repeat(64)));
    let clipboard = rune::clipboard::memory();
    rt.use_clipboard(&clipboard);
    open(rt, "Copy handover reference");
    assert_eq!(rt.state.history.copied, Some("a".repeat(64)));
    assert!(has(rt, "Copied"));
    let rt = chat(json!({"pending_handoff": "unverified"}));
    assert!(has(&rt, "Open Decisions to try again or send it back."));
}

#[test]
fn earlier_violations_stay_out_of_the_count() {
    let rt = &mut chat(json!({
        "readiness_complete": true, "rule_reviews": [pending()],
        "retired_violations": [
            {"source":"repo","ref":"R-original","checked_at":ASKED}, {"source":"personal","ref":"R-retired"},
        ],
    }));
    assert!(has(rt, "0 of 1 verified") && !has(rt, "R-original"));
    open(rt, "Earlier violations (2)");
    assert!(has(rt, "R-original") && has(rt, "Repository · ") && has(rt, "R-retired"));
    assert!(has(rt, "0 of 1 verified"));
}

#[test]
fn a_record_with_broken_reviews_is_not_shown() {
    let doc = |review: Value| {
        json!({"schema_version":1,"session_ref":format!("sref1_{}", "a".repeat(64)),"session_id":"one",
            "tool":"codex","project_root":"/one","goal":{},"constraints":[],"rule_reviews":[review]})
    };
    assert!(crate::data::valid("session_detail", &doc(pending())));
    for broken in [
        json!({"count": 2}),
        json!({"refs": []}),
        json!({"applicability": "maybe"}),
        json!({"outstanding": null}),
    ] {
        assert!(!crate::data::valid("session_detail", &doc(changed(broken))));
    }
}

#[test]
fn a_waiting_decision_lists_its_rules_without_a_total() {
    let mut s = Desktop::default();
    let item = json!({"id":"h","kind":"handoff","question_id":"b".repeat(64),"reason":"Old words",
        "rule_reviews":[pending()]});
    s.go(Section::Decisions);
    fn scene(s: &Desktop, _: &mut rune::Cx<Desktop>) -> El {
        let k = crate::theme::kit(false);
        waiting(s, Palette::new(false), &k, &s.docs["attention"])
    }
    let shown = |mut s: Desktop, item: Value| {
        s.docs.insert("attention", item);
        let view = scene as fn(&Desktop, &mut rune::Cx<Desktop>) -> El;
        let mut rt = rune::Runtime::new(s, view, (800., 900.), rune::Env::new(false, 1.));
        rt.frame(0.);
        rt.elements()
            .into_iter()
            .filter_map(|e| e.text)
            .collect::<Vec<_>>()
            .join("\n")
    };
    s.history
        .details
        .insert("handover-h-Handover technical details".into());
    let words = shown(s, item.clone());
    assert!(words.contains("Preserve the schema") && words.contains("Pending"));
    assert!(!words.contains("verified") && !words.contains("Old words"));
    // An older CLI sends a reason and no reviews.
    let mut s = Desktop::default();
    s.history
        .details
        .insert("handover-h-Handover technical details".into());
    let mut old = item;
    old.as_object_mut().unwrap().remove("rule_reviews");
    assert!(shown(s, old).contains("Old words"));
}

#[test]
fn a_transfer_notice_names_its_state_and_deadline() {
    let review = json!({"status":"pending","expires_at":"2999-01-01T00:00:00Z"});
    let rt = chat(json!({"transfer_review": review}));
    assert!(has(&rt, "Transfer review · Waiting for confirmation"));
    assert!(has(&rt, "Review deadline "));
    let rt = chat(json!({"transfer_review": {"status":"odd","expires_at":"later"}}));
    assert!(has(&rt, "Transfer review · Review unverified") && !has(&rt, "Review deadline"));
}
