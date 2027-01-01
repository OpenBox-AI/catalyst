use super::*;
use crate::runtime::Failure;

fn session() -> String {
    format!("sref1_{}", "a".repeat(64))
}
fn id(n: u8) -> String {
    format!("ar1_{}_{:048x}", "a".repeat(64), n)
}
fn item(n: u8) -> Value {
    json!({"id":id(n),"session_ref":session(),"source_kind":"activity","source_id":"act-1",
        "completeness":"complete","saved_at":"2026-12-07T09:00:00Z","bytes":1024})
}
fn listed(scope: &str, items: Vec<Value>) -> Value {
    json!({"schema_version":1,"mode":"list","session_ref":scope,"used_bytes":1024,
        "budget_bytes":104857600,"items":items,"unavailable":[]})
}
fn ready() -> Desktop {
    let mut s = Desktop::default();
    s.scope = Route::Ready;
    s.loading = false;
    s.changes.script = Some(Default::default());
    s
}
fn sent(s: &Desktop) -> Vec<(String, Value)> {
    let script = s.changes.script.as_ref().unwrap();
    let input = |c: &crate::runtime::changes::Change| {
        serde_json::from_str(c.input.as_deref().unwrap()).unwrap()
    };
    script
        .sent
        .iter()
        .map(|c| (c.argv.join(" "), input(c)))
        .collect()
}
fn settings() -> Desktop {
    let mut s = ready();
    s.go(Section::Settings);
    s.scope = Route::Ready;
    s.settings_tab = "privacy".into();
    s.docs.insert(
        "status",
        json!({"schema_version":1,"retention":{"preservation_available":true}}),
    );
    s.archive.catalog = Some(listed("", vec![item(1), item(2)]));
    s
}

#[test]
fn a_saved_copy_is_deleted_only_after_the_question() {
    let mut s = settings();
    delete(&mut s, &id(1));
    assert!(sent(&s).is_empty(), "nobody was asked");
    s.archive.confirming = Some(id(1));
    delete(&mut s, &id(1));
    delete(&mut s, &id(1));
    assert_eq!(
        sent(&s),
        [(
            "evidence delete --json".to_owned(),
            json!({"session_ref":session(),"id":id(1)})
        )]
    );
    s.answer(Ok(
        json!({"schema_version":1,"mode":"delete","session_ref":session(),
        "id":id(1),"deleted":true}),
    ));
    assert!(s.archive.confirming.is_none() && !s.archive.busy);
    let left = s.archive.catalog.as_ref().unwrap()["items"].clone();
    assert_eq!(left, json!([item(2)]));
}

#[test]
fn a_copy_that_was_not_deleted_stays_listed_with_the_reason() {
    let refusals = [
        (
            Err(Failure::new("busy", "The archive is busy.")),
            "The archive is busy.",
        ),
        (
            Ok(
                json!({"schema_version":1,"mode":"delete","session_ref":session(),
                "id":id(2),"deleted":true}),
            ),
            KEPT,
        ),
    ];
    for (answer, words) in refusals {
        let mut s = settings();
        s.archive.confirming = Some(id(1));
        delete(&mut s, &id(1));
        s.answer(answer);
        assert_eq!(s.archive.error.as_deref(), Some(words));
        assert_eq!(s.archive.confirming, Some(id(1)));
        let left = &s.archive.catalog.as_ref().unwrap()["items"];
        assert_eq!(left.as_array().unwrap().len(), 2);
    }
}

#[test]
fn the_room_for_copies_belongs_to_the_chat_it_was_read_for() {
    let mut s = ready();
    s.filters.session = Some(session());
    measure(&mut s, &session());
    s.seen(vec![Some(listed(&session(), vec![]))]);
    assert_eq!(storage(&s), Some((1024, 104857600)));
    s.filters.session = Some(format!("sref1_{}", "b".repeat(64)));
    assert_eq!(storage(&s), None);

    measure(&mut s, &session());
    s.seen(vec![Some(listed("", vec![]))]);
    assert_eq!(s.archive.save_error.as_deref(), Some(READ_ERROR));
}
