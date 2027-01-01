//! Telling Catalyst a finding or a check was wrong.
use super::*;
use crate::{runtime::Failure, startup::Route};
use rune::TextEdit;
use serde_json::json;

fn page(tab: &str) -> Desktop {
    let mut s = Desktop::default();
    s.go(Section::Activity);
    s.scope = Route::Ready;
    s.loading = false;
    s.filters.state = Some(tab.into());
    s.changes.script = Some(Default::default());
    s
}
fn entry() -> Value {
    json!({"finding_id":"F-1","kind":"safety","outcome":"blocked","verdict":"BLOCK",
        "rule_id":"r1","ts":"2026-12-07T09:00:00Z"})
}
fn sent(s: &Desktop) -> Vec<Vec<String>> {
    let script = s.changes.script.as_ref().unwrap();
    script.sent.iter().map(|c| c.argv.clone()).collect()
}
fn saved() -> Value {
    json!({"schema_version":1,"event":"result","ok":true})
}
fn reporting(why: &str) -> Desktop {
    let mut s = page("findings");
    s.docs.insert(
        "today",
        json!({"schema_version":1,"blocked":[entry()],"allowed":[]}),
    );
    finding::open(&mut s, entry());
    finding::choose(&mut s, "false-alarm");
    s.history.report.reason = TextEdit::new(why);
    s
}

#[test]
fn a_report_needs_a_reason_and_closes_the_finding_once_recorded() {
    let mut s = reporting("   ");
    finding::submit(&mut s);
    assert!(sent(&s).is_empty());
    s.history.report.reason = TextEdit::new(" It was a test. ");
    finding::submit(&mut s);
    finding::submit(&mut s);
    assert_eq!(sent(&s).len(), 1);
    assert_eq!(sent(&s)[0][..2], ["safety", "report"]);
    assert!(sent(&s)[0].ends_with(&["F-1".into(), "false-alarm".into(), "It was a test.".into()]));
    assert!(s.history.report.busy() && s.finding.is_some());
    s.answer(Ok(saved()));
    assert!(s.finding.is_none());
}

#[test]
fn a_refused_report_keeps_the_reason_and_a_late_answer_closes_nothing_else() {
    let mut s = reporting("It was a test.");
    finding::submit(&mut s);
    s.answer(Err(Failure::new("busy", "The store is busy.")));
    assert!(s.finding.is_some() && !s.history.report.busy());
    assert_eq!(s.history.report.reason.text, "It was a test.");

    finding::submit(&mut s);
    finding::close(&mut s);
    let mut other = entry();
    other["finding_id"] = json!("F-2");
    finding::open(&mut s, other.clone());
    s.answer(Ok(saved()));
    assert_eq!(s.finding, Some(other));
}

#[test]
fn restored_history_takes_no_report() {
    let mut s = reporting("It was a test.");
    s.scope = Route::Restored;
    finding::submit(&mut s);
    assert!(sent(&s).is_empty());
}
