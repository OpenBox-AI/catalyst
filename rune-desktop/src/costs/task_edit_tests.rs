use super::*;
use crate::{Section, runtime::Failure, startup::Route};
use serde_json::json;

fn page(section: Section) -> Desktop {
    let mut s = Desktop::default();
    s.go(section);
    s.scope = Route::Ready;
    s.loading = false;
    s.changes.script = Some(Default::default());
    let list = json!({"schema_version":1,"kind":"items","data":{"sequence":3,"items":[
        {"id":"w1","title":"Fix login","status":"in_progress","provenance":"provisional","title_source":"model"}]}});
    s.docs.insert("items", list.clone());
    s.docs.insert("session_items", list);
    s
}
fn usage() -> Option<Value> {
    Some(json!({"schema_version":1,"kind":"status","data":{"epoch":2,"revision":7}}))
}
fn inputs(s: &Desktop) -> Vec<Value> {
    let script = s.changes.script.as_ref().unwrap();
    script
        .sent
        .iter()
        .map(|c| {
            assert_eq!(c.argv.join(" "), "finops mutate --json --request-stdin");
            serde_json::from_str(c.input.as_deref().unwrap()).unwrap()
        })
        .collect()
}
fn saved() -> Value {
    json!({"schema_version":1,"kind":"mutate","data":{"epoch":2,"revision":8,"duplicate":false}})
}
fn rename(s: &mut Desktop, name: &str) {
    s.task_editor.rename = Some(Rename {
        id: "w1".into(),
        text: TextEdit::new(name),
        error: None,
    });
}

#[test]
fn a_status_change_names_the_revision_read_just_before_it() {
    let mut s = page(Section::Workspace);
    set_status(&mut s, "w1", "completed");
    assert!(inputs(&s).is_empty(), "the revision is read first");
    assert!(!editable(&s));
    set_status(&mut s, "w1", "abandoned");
    s.seen(vec![usage()]);
    let sent = inputs(&s);
    assert_eq!(sent.len(), 1, "one change at a time");
    let mut sent = sent[0].clone();
    let id = sent["operation_id"].take();
    assert!(id.as_str().unwrap().len() == 32);
    assert_eq!(
        sent,
        json!({"operation_id":null,"epoch":2,"expected_revision":7,"action":"update",
            "work_item_id":"w1","status":"completed"})
    );
    s.answer(Ok(saved()));
    assert!(editable(&s) && s.task_editor.error().is_none());
    assert_eq!(
        s.docs["session_items"]["data"]["items"][0]["status"],
        "completed"
    );
    assert!(decided(&s, "w1"), "its suggestion was answered");
}

#[test]
fn a_status_that_could_not_be_saved_says_why_and_changes_nothing() {
    for (failure, words) in [
        (
            Failure::new("revision_conflict", "conflict"),
            "The list changed while you were choosing, so we’ve refreshed it. Try again.",
        ),
        (
            Failure::new("busy", "The store is busy."),
            "The store is busy.",
        ),
    ] {
        let mut s = page(Section::Workspace);
        set_status(&mut s, "w1", "completed");
        s.seen(vec![usage()]);
        s.answer(Err(failure));
        assert_eq!(s.task_editor.error(), Some(words));
        assert_eq!(
            s.docs["session_items"]["data"]["items"][0]["status"],
            "in_progress"
        );
    }
    let mut s = page(Section::Workspace);
    set_status(&mut s, "w1", "completed");
    s.seen(vec![None]);
    assert!(inputs(&s).is_empty());
    assert_eq!(
        s.task_editor.error(),
        Some("The status could not be changed.")
    );
}

#[test]
fn a_rename_is_sent_trimmed_and_a_failure_keeps_the_dialog() {
    let mut s = page(Section::Workspace);
    rename(&mut s, "  Fix sign-in ");
    save(&mut s);
    s.seen(vec![usage()]);
    assert_eq!(inputs(&s)[0]["title"], "Fix sign-in");
    assert!(inputs(&s)[0].get("status").is_none());
    s.answer(Err(Failure::new("busy", "The store is busy.")));
    let open = s.task_editor.rename.as_ref().unwrap();
    assert_eq!(open.error.as_deref(), Some("The store is busy."));
    assert_eq!(open.text.text, "  Fix sign-in ");
    save(&mut s);
    s.seen(vec![usage()]);
    let sent = inputs(&s);
    assert_ne!(sent[0]["operation_id"], sent[1]["operation_id"]);
    s.answer(Ok(saved()));
    assert!(!s.task_editor.editing());
    let item = &s.docs["session_items"]["data"]["items"][0];
    assert_eq!(item["title"], "Fix sign-in");
    assert_eq!(item["provenance"], "developer");
}

#[test]
fn a_name_the_store_would_refuse_is_never_sent() {
    let mut s = page(Section::Costs);
    rename(&mut s, "two\nlines");
    save(&mut s);
    assert!(s.changes.script.as_ref().unwrap().looked.is_empty());
}
