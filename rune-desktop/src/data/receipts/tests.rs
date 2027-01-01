use super::super::*;
use crate::startup::Route;

fn fixture(q: &Query) -> Value {
    let source = match q.args[1].as_str() {
        "status" => include_str!("../../../../desktop/src/cli/testdata/finops-status.json"),
        "items" => include_str!("../../../../desktop/src/cli/testdata/finops-items.json"),
        "receipt" => include_str!("../../../../desktop/src/cli/testdata/finops-receipt.json"),
        "outcome" => include_str!("../../../../desktop/src/cli/testdata/finops-outcome.json"),
        _ => unreachable!(),
    };
    serde_json::from_str(source).unwrap()
}
fn session() -> String {
    format!("sref1_{}", "a".repeat(64))
}

#[test]
fn pages_are_scoped_pinned_and_capped_even_when_more_are_available() {
    let session = session();
    let docs = collect(session_receipts(&session,None),None,None,Route::Restored,&AtomicBool::new(false), |q| {
        let mut doc = fixture(q);
        assert!(!rune_argv::validate(&q.args).unwrap().mutating);
        let input:Value = serde_json::from_str(q.input.as_deref().unwrap_or("null")).unwrap();
        match q.name {
            "session_status" => {assert_eq!(q.args,["finops","status"]); assert!(q.input.is_none());}
            "session_receipt" => assert_eq!(input,json!({"session_ref":session,"limit":20})),
            "session_items" => {
                let start = input["offset"].as_u64().unwrap();
                assert!(start < 500);
                assert_eq!(input,json!({"session_ref":session,"limit":50,"offset":start,"snapshot_sequence":4}));
                let rows:Vec<_> = (start..start+50).map(|i|{
                    let mut item=doc["data"]["items"][0].clone();
                    item["id"]=json!(format!("work-{i}"));
                    item
                }).collect();
                doc["data"]["items"]=json!(rows);
                doc["data"]["total"]=json!(501);
            }
            _ => unreachable!(),
        }
        Ok(vec![doc])
    }).unwrap();
    let data = &docs["session_items"]["data"];
    assert_eq!(data["total"], 501);
    assert_eq!(data["items"].as_array().unwrap().len(), 500);
    assert_eq!(data["items"][499]["id"], "work-499");
    assert!(!docs.contains_key("session_outcomes"));
}

#[test]
fn task_reads_whole_task_and_never_attaches_another_tasks_outcome() {
    let id = "work-99170048d1df1c6ac629a26c";
    let run = |correct: bool| {
        collect(
            session_receipts(&session(), Some((id, 4))),
            None,
            None,
            Route::Ready,
            &AtomicBool::new(false),
            |q| {
                let mut doc = fixture(q);
                if q.args[1] == "outcome" {
                    assert_eq!(q.args, ["finops", "outcome", "--work-item", id]);
                    assert!(q.input.is_none());
                    if correct {
                        doc["data"]["work_item_id"] = json!(id);
                    }
                } else {
                    let input: Value = serde_json::from_str(q.input.as_ref().unwrap()).unwrap();
                    let limit = if q.name == "session_task_item" { 1 } else { 20 };
                    assert_eq!(
                        input,
                        json!({"work_item_id":id,"snapshot_sequence":4,"limit":limit})
                    );
                }
                Ok(vec![doc])
            },
        )
        .unwrap()
    };
    let docs = run(false);
    assert_eq!(docs["session_task"]["data"]["item"]["id"], id);
    assert!(docs["session_outcomes"].get(id).is_none());
    assert_eq!(
        run(true)["session_outcomes"][id]["data"]["work_item_id"],
        id
    );
}

#[test]
fn rejects_mixed_pages_duplicate_rows_bad_bounds_and_cancellation() {
    for fault in [
        "sequence",
        "session",
        "duplicate",
        "excess",
        "short",
        "cancel",
    ] {
        let cancel = AtomicBool::new(false);
        let result = collect(
            session_receipts(&session(), None),
            None,
            None,
            Route::Ready,
            &cancel,
            |q| {
                let mut doc = fixture(q);
                if q.name == "session_items" {
                    let data = &mut doc["data"];
                    match fault {
                        "sequence" => data["sequence"] = json!(5),
                        "session" => {
                            data["session_ref"] = json!(format!("sref1_{}", "b".repeat(64)))
                        }
                        "duplicate" | "excess" => {
                            let count = if fault == "duplicate" { 2 } else { 51 };
                            data["total"] = json!(count);
                            data["items"] = json!(vec![data["items"][0].clone(); count]);
                        }
                        "short" => data["total"] = json!(2),
                        "cancel" => cancel.store(true, Ordering::Release),
                        _ => unreachable!(),
                    }
                }
                Ok(vec![doc])
            },
        );
        assert!(result.is_err(), "{fault}");
    }
}
