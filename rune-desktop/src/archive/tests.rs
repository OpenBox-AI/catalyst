use super::*;

fn root() -> std::path::PathBuf {
    std::env::var_os("RUNE_SETUP_FIXTURES").unwrap().into()
}

#[test]
#[ignore = "requires saved-copy browser recordings"]
fn every_recorded_copy_is_bound_to_the_selected_activity() {
    let mut state = crate::fixtures::preservation(&root()).unwrap();
    let tape = state.preview.clone().unwrap();
    let traces = tape.evidence["traces"].as_array().unwrap();
    assert_eq!(traces.len(), 926);
    let mut partial = 0;
    for t in traces {
        let session = t["session_ref"].as_str().unwrap();
        let id = t["activity_id"].as_str().unwrap();
        let stamp = t["snapshot"].as_str().unwrap();
        let doc = tape
            .lookup(&[
                "timeline",
                "--session-ref",
                session,
                "--snapshot",
                stamp,
                "--activity-id",
                id,
            ])
            .unwrap();
        assert!(matches_copy(t, session, stamp, id, doc));
        assert!(!matches_copy(t, session, "other", id, doc));
        assert!(!matches_copy(t, session, stamp, "another activity", doc));
        assert!(valid_item(&t["item"]));
        assert!(valid_bundle(&t["preserve"], "preserve", session));
        if t["item"]["completeness"] == "partial" {
            partial += 1
        }
    }
    assert_eq!(partial, 16);
    state.go(Section::Settings);
    state.settings_tab = "privacy".into();
    assert_eq!(list(&state).unwrap()["used_bytes"], 0);
}

#[test]
#[ignore = "requires saved-copy browser recordings"]
fn malformed_archive_responses_never_display_cross_session_evidence() {
    let s = crate::fixtures::preservation(&root()).unwrap();
    let t = &s.preview.as_ref().unwrap().evidence["traces"][0];
    let mut doc = t["preserve"].clone();
    let session = t["session_ref"].as_str().unwrap();
    assert!(!valid_bundle(&doc, "show", session));
    doc["bundle"]["session_ref"] = json!(format!("sref1_{}", "0".repeat(64)));
    assert!(!valid_bundle(&doc, "preserve", session));
    let mut listing = t["after"].clone();
    listing["items"] = json!([t["item"], t["item"]]);
    assert!(!valid_list(&listing, ""));
    listing["items"] = json!([]);
    listing["budget_bytes"] = 0.into();
    assert!(!valid_list(&listing, ""));
    let mut item = t["item"].clone();
    item["id"] = "ar1_invalid".into();
    assert!(!valid_item(&item));
}

#[test]
#[ignore = "requires simulator timeline evidence"]
fn a_timeline_interrupt_opens_only_its_own_feedback() {
    let state = crate::tests::evidence::render(&root(), "EvidenceSimDetail", false);
    let mut rt = rune::Runtime::new(state, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    assert!(rt.find("evidence-wrong-0").is_some());
    assert!(rt.find("evidence-wrong-1").is_some());
    assert!(rt.find("evidence-submit").is_none());
}

#[test]
#[ignore = "requires the preservation-enabled offline fixture"]
fn deleting_one_copy_requires_confirmation_and_keeps_the_original_activity() {
    let mut state = crate::tests::evidence::render(&root(), "EvidenceDetail", false);
    let session = state.filters.session.clone().unwrap();
    let stamp = state.docs["timeline"]["snapshot"]
        .as_str()
        .unwrap()
        .to_owned();
    let id = format!("a1_{:064x}", 0x1000036);
    let before = crate::workspace::inspector::source(&state, &session, &stamp, &id)
        .unwrap()
        .clone();
    preserve(&mut state, &session, "obsolete", &id);
    assert!(state.archive.saved.is_none());
    preserve(&mut state, &session, &stamp, &id);
    preserve(&mut state, &session, &stamp, &id);
    assert_eq!(state.archive.copies.len(), 1);
    clear_message(&mut state);
    preserve(&mut state, &session, &stamp, &id);
    assert_eq!(state.archive.copies.len(), 2);
    state.go(Section::Settings);
    state.settings_tab = "privacy".into();
    let first = state.archive.copies[0].item["id"]
        .as_str()
        .unwrap()
        .to_owned();
    let second = state.archive.copies[1].item["id"]
        .as_str()
        .unwrap()
        .to_owned();
    assert_ne!(first, second);
    show(&mut state, &first);
    delete(&mut state, &first);
    assert_eq!(state.archive.copies.len(), 2);
    state.archive.confirming = Some(first.clone());
    delete(&mut state, &second);
    assert_eq!(state.archive.copies.len(), 2);
    delete(&mut state, &first);
    assert!(state.archive.selected.is_none());
    assert_eq!(state.archive.copies.len(), 1);
    let doc = list(&state).unwrap();
    assert_eq!(doc["items"][0]["id"], second);
    assert_eq!(doc["used_bytes"], doc["items"][0]["bytes"]);
    assert_eq!(
        state.recorded(&[
            "timeline",
            "--session-ref",
            &session,
            "--snapshot",
            &stamp,
            "--activity-id",
            &id
        ]),
        Some(&before)
    );
    show(&mut state, &second);
    assert!(state.archive.selected.is_some());
    state.go(Section::Overview);
    assert!(state.archive.selected.is_none());
}

#[test]
fn invalid_archive_reads_refuse_duplicate_keys_before_dispatch() {
    let id = format!("sref1_{}", "a".repeat(64));
    let repeated = format!(r#"{{"session_ref":"{id}","session_ref":"{id}"}}"#);
    assert!(!valid_request("list", Some(&repeated)));
    assert!(!valid_request("show", Some("[]")));
    assert!(!valid_request("list", Some("null")));
}
