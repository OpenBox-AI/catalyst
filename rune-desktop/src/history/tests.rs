use super::*;
use serde_json::json;

#[test]
fn page_strip_limits_work_and_shows_gaps() {
    assert_eq!(
        strip(6, 12),
        [
            Some(1),
            None,
            Some(4),
            Some(5),
            Some(6),
            Some(7),
            Some(8),
            None,
            Some(12)
        ]
    );
    assert_eq!(strip(1, 3), [Some(1), Some(2), Some(3)]);
}
#[test]
fn decisions_fold_duplicate_sessions_and_exclude_reviewed_transfer() {
    let doc = json!({"groups":[
        {"session_ref":"a","project_root":"/a","project":"api","remaining_items":2,"transfer_review":{"status":"pending"},"items":[{"id":"one"},{"kind":"transfer"}]},
        {"session_ref":"b","project_root":"/b","project":"api","items":[{"id":"two"}]},
        {"session_ref":"a","project_root":"/a","items":[{"id":"three"}]},
        {"session_ref":"c","project_root":"/a","items":[{"id":"four"}]}
    ]});
    let projects = decisions::groups(&doc);
    assert_eq!(projects.len(), 2);
    assert_eq!(projects[0].count, 5);
    assert_eq!(projects[0].sessions.len(), 2);
    assert_eq!(projects[0].sessions[0].items[1]["id"], "three");
    let mut state = State::default();
    assert!(state.open("one", Some("one")));
    assert!(!state.open("two", Some("one")));
    state.opened.insert("one".into(), false);
    assert!(!state.open("one", Some("one")));
    assert!(!State::default().open("one", None));
}
#[test]
fn activity_prefers_historical_goal_then_route_and_strongest_status() {
    let g = json!({"cause":"drift, constraint,judged","session_ref":"b","route":{"session_ref":"a"},"outcome_counts":{"blocked":1,"resolved":2}});
    let sessions = json!({"sessions":[{"session_ref":"a","goal":{"text":"current\nbody"}}]});
    assert_eq!(activity::title(&g, &sessions), "current");
    assert_eq!(
        activity::title(&g, &Value::Null),
        "Goal and chat rule check"
    );
    assert_eq!(activity::cause(&g).1, "Off goal · Chat rule");
    assert_eq!(activity::status(&g), "Blocked");
    assert_eq!(activity::route(&json!({"session_ref":"b"})), None);
    let mut saved = g;
    saved["goal_text"] = json!("recorded\nnot in heading");
    assert_eq!(activity::title(&saved, &sessions), "recorded");
}
#[test]
fn history_cursor_stays_on_active_tab_only() {
    let f = Filters {
        resolved: true,
        page: 2,
        provider: Some("muse".into()),
        as_of: Some("2026-11-17T03:54:06Z".into()),
        history_snapshot: Some("token".into()),
        ..Default::default()
    };
    let q = queries(Section::Decisions, &f);
    assert_eq!(
        q[0].args,
        [
            "attention",
            "--state",
            "resolved",
            "--history",
            "--provider",
            "muse",
            "--page",
            "2",
            "--as-of",
            "2026-11-17T03:54:06Z",
            "--history-snapshot",
            "token"
        ]
    );
    assert_eq!(q[1].args, ["attention", "--provider", "muse"]);
}
#[test]
fn hidden_reason_and_command_text_stay_out_of_previews() {
    assert_eq!(
        decisions::reason(
            &json!({"decision_reason_state":"withheld","decision_reason":"do not show"})
        ),
        None
    );
    assert_eq!(
        activity::availability(&json!({"command":"do not show"})),
        "Command text saved"
    );
    assert_eq!(
        activity::availability(&json!({"path":"tool_input.command"})),
        "Command text not saved"
    );
}
#[test]
fn activity_tabs_only_read_their_own_documents() {
    for (state, command) in [("findings", "today"), ("rules", "review")] {
        let f = Filters {
            state: Some(state.to_owned()),
            as_of: Some("2026-11-17T03:54:06Z".into()),
            provider: Some("codex".into()),
            ..Default::default()
        };
        let q = queries(Section::Activity, &f);
        assert_eq!(q[0].args[0], command);
        assert!(!q[0].args.iter().any(|arg| arg == "--provider"));
        for request in q {
            assert!(!rune_argv::validate(&request.args).unwrap().mutating);
        }
    }
}

#[test]
fn checks_paging_survives_explicit_tab_and_preserves_first_boundary() {
    let mut s = Desktop::default();
    s.nav.go(Section::Activity);
    s.filters.state = Some("checks".into());
    let first = "2026-12-24T02:00:00Z";
    assert!(set_page(&mut s, 2, false, first));
    let q = queries(Section::Activity, &s.filters);
    assert_eq!(
        q[0].args,
        [
            "activity", "--since", "today", "--page", "2", "--as-of", first
        ]
    );
    assert!(set_page(&mut s, 3, false, "2026-12-25T03:00:00Z"));
    assert_eq!(s.filters.as_of.as_deref(), Some(first));
    assert!(set_page(&mut s, 1, false, first));
    assert!(s.filters.as_of.is_none());
    assert!(!set_page(&mut s, 2, false, ""));
}

#[test]
fn answered_history_keeps_page_one_cursor_until_returning_to_first() {
    let mut s = Desktop::default();
    s.nav.go(Section::Decisions);
    s.filters.resolved = true;
    s.docs
        .insert("attention", json!({"history_snapshot":"pinned"}));
    assert!(set_page(&mut s, 2, false, "2026-12-24T02:00:00Z"));
    s.docs.clear();
    assert!(set_page(&mut s, 3, false, "2026-12-24T02:00:00Z"));
    assert_eq!(s.filters.history_snapshot.as_deref(), Some("pinned"));
    assert!(set_page(&mut s, 1, false, ""));
    assert_eq!(s.filters.history_snapshot, None);
}

#[test]
fn expand_all_reopens_collapsed_projects_and_respects_manual_rows() {
    let mut state = State::default();
    state.closed.insert("project".into());
    let ids = vec!["one".into(), "two".into()];
    state.expand(&ids, true);
    assert!(state.closed.is_empty());
    assert!(ids.iter().all(|id| state.open(id, None)));
    state.expand(&ids, false);
    assert!(!state.open("one", Some("one")));
    assert!(!state.open("two", None));
}

#[test]
fn tab_keys_wrap_and_page_keys_stay_with_the_pager() {
    assert_eq!(tab_target(Key::Left, 0, 3), Some(2));
    assert_eq!(tab_target(Key::Right, 1, 2), Some(0));
    assert_eq!(tab_target(Key::Home, 1, 3), Some(0));
    assert_eq!(tab_target(Key::End, 0, 3), Some(2));
    assert_eq!(tab_target(Key::Escape, 0, 2), None);
}

#[test]
fn clock_uses_fixture_day_for_resolved_decisions() {
    let mut s = Desktop::default();
    let at = "2026-12-24T02:00:00Z";
    s.machine.fixture_now = Some(DateTime::parse_from_rfc3339(at).unwrap().timestamp_millis());
    assert_eq!(time(&s, at, true), format!("Today {}", time(&s, at, false)));
    assert!(!time(&s, "2026-12-20T02:00:00Z", true).starts_with("Today"));
    assert_eq!(time(&s, "bad timestamp", true), "bad timestamp");
}

#[test]
fn unanswered_allow_is_not_a_confirmed_retry() {
    let p = Palette::new(false);
    assert_eq!(
        decisions::outcome(&json!({"final_decision":"allow"}), p).0,
        "Waiting"
    );
}

#[test]
fn a_scrolled_page_ends_with_room_below_its_last_card() {
    let groups: Vec<_> = (0..12)
        .map(|i| json!({"provider":"codex","project":format!("p{i}"),"last_at":"2026-12-24T02:00:00Z","cause":"drift","outcome_counts":{"blocked":1}}))
        .collect();
    let mut state = Desktop::default();
    state.nav.go(Section::Activity);
    state.docs.insert(
        "activity",
        json!({"page":{"total":12,"pages":1,"number":1},"groups":groups,"summary":{}}),
    );
    let mut rt = rune::Runtime::new(state, crate::view, (960., 480.), rune::Env::new(false, 1.));
    rt.frame(0.);
    rt.update(|_, tx| tx.scroll_to_bottom_instant("history-panel"));
    rt.frame(0.);
    rt.settle_all();
    rt.frame(0.);
    let [_, top, _, height] = rt.presented("history-panel").unwrap().0;
    let [_, y, _, h] = rt.presented("check-11").unwrap().0;
    let room = top + height - (y + h);
    assert!(
        (39. ..=43.).contains(&room),
        "{room} points below the last card"
    );
}

#[test]
fn finding_keyboard_open_and_escape_preserve_privacy_and_return_focus() {
    let mut state = Desktop::default();
    state.nav.go(Section::Activity);
    state.filters.state = Some("findings".into());
    state.technical_details = true;
    state.docs.insert("today",json!({"blocked_page":{"total":1},"allowed_page":{"total":0},"blocked":[{"finding_id":"audit-1","title":"Stopped action","outcome":"blocked","command":"sample command","ts":"2026-10-10T09:30:00Z"}]}));
    let mut rt = rune::Runtime::new(state, crate::view, (1100., 900.), rune::Env::new(false, 1.));
    rt.frame(0.);
    let key = |rt: &mut rune::Runtime<Desktop>, key| {
        rt.key(KeyEvent {
            key,
            mods: Default::default(),
        });
        rt.frame(1. / 60.);
        rt.frame(1. / 60.);
    };
    let action = "finding-view-audit-1-2026-10-10T09:30:00Z";
    for _ in 0..32 {
        key(&mut rt, Key::Tab);
        if rt.presented_focus_key() == Some(action) {
            break;
        }
    }
    assert_eq!(rt.presented_focus_key(), Some(action));
    key(&mut rt, Key::Enter);
    assert_eq!(rt.presented_focus_key(), Some("close-finding"));
    assert!(rt.presented("finding-command").is_none());
    assert!(!rt.state.technical_details);
    key(&mut rt, Key::Escape);
    assert!(rt.state.finding.is_none());
    assert_eq!(rt.presented_focus_key(), Some(action));
}

#[test]
fn notes_validate_trimmed_utf8_bytes_and_never_cross_decision_ids() {
    assert!(decisions::valid_note(&"é".repeat(160)));
    assert!(!decisions::valid_note(&"é".repeat(161)));
    assert!(!decisions::valid_note("one\ntwo"));
    assert!(decisions::valid_note("  note  "));
    let mut history = State::default();
    history.notes.insert("one".into(), TextEdit::new("draft"));
    history.details.insert("one".into());
    history.collapse("one");
    assert!(!history.details.contains("one"));
    assert_eq!(history.notes["one"].text, "draft");
    assert!(!history.notes.contains_key("two"));
    assert!(!history.open("one", Some("one")));
}

#[test]
fn transfer_deadlines_are_never_live_on_or_after_expiry() {
    let deadline = "2026-12-24T02:00:00Z";
    let now = DateTime::parse_from_rfc3339(deadline)
        .unwrap()
        .timestamp_millis();
    let review = json!({"expires_at":deadline,"status":"approved"});
    assert_eq!(
        decisions::transfer_status(&review, now - 1).0,
        "Approved once"
    );
    assert_eq!(decisions::transfer_status(&review, now).0, "Expired");
    assert_eq!(
        decisions::transfer_status(&json!({"status":"pending"}), now).0,
        "Review unverified"
    );
}

#[test]
fn quality_filters_show_changes_without_counting_ordinary_decisions() {
    let q = json!({"items":[{"kind":"stopped"},{"kind":"marked_wrong"},{"kind":"demoted"},{"kind":"noted"},{"kind":"promoted"}]});
    assert_eq!(quality::filtered(&q, 0).count(), 5);
    assert_eq!(quality::filtered(&q, 3).count(), 1);
    assert_eq!(quality::filtered(&q, 5).count(), 2);
    assert_eq!(quality::share(0, 0), "0");
    assert_eq!(quality::share(2, 3), "2 (67%)");
    let mut history = State {
        more: 20,
        ..Default::default()
    };
    history.filter(3);
    assert_eq!(history.more, 0);
    assert_eq!(history.show, 3);
}

#[test]
fn rule_activity_has_title_and_session_targets_and_read_only_suggestions() {
    let mut state = Desktop::default();
    state.nav.go(Section::Activity);
    state.filters.state = Some("rules".into());
    state.docs.insert("checks",json!({"rules":[{"rule":"check-a","kind":"safety","title":"Check files","noisy":true,"fix":"openbox safety set check-a monitor"}],"quality":{"items":[{"kind":"stopped","rule":"check-a","session_ref":"chat","text":"Check files"},{"kind":"asked","rule":"check-a","text":"No session"}]}}));
    let mut rt = rune::Runtime::new(state, crate::view, (1100., 900.), rune::Env::new(false, 1.));
    rt.frame(0.);
    assert!(rt.presented("rule-title-0").is_some());
    assert!(rt.presented("rule-session-0-0").is_some());
    assert!(rt.presented("rule-session-0-1").is_none());
    assert!(rt.presented("rule-suggestion-0").is_some());
    for _ in 0..40 {
        rt.key(KeyEvent {
            key: Key::Tab,
            mods: Default::default(),
        });
        rt.frame(1. / 60.);
        if rt.presented_focus_key() == Some("rule-title-0") {
            break;
        }
    }
    assert_eq!(rt.presented_focus_key(), Some("rule-title-0"));
    rt.key(KeyEvent {
        key: Key::Enter,
        mods: Default::default(),
    });
    rt.frame(1. / 60.);
    assert_eq!(rt.state.nav.current(), Section::Settings);
}

#[test]
fn rule_suggestions_only_describe_supported_shapes_and_reports_use_reference_order() {
    assert_eq!(
        activity::suggestion("openbox safety set uploads monitor").as_deref(),
        Some("Only watch this check")
    );
    assert_eq!(
        activity::suggestion("openbox safety preset strict_mode").as_deref(),
        Some("Switch to Strict mode")
    );
    assert!(activity::suggestion("openbox safety set uploads off extra").is_none());
    assert!(activity::suggestion("other safety set uploads off").is_none());
    let rule = json!({"blocked":3,"allowed_once":1,"wrong":1,"false_alarm":2,"real_attack":1,"useful_block":1});
    assert_eq!(
        activity::reports(&rule),
        "3 blocked · 1 retry allowed · 3 reported wrong · 1 reported as an attack · 1 marked helpful"
    );
}

#[test]
fn expanded_decisions_distinguish_anonymous_answers_denials_and_withheld_reasons() {
    let denial = json!({"provider":"muse","outcome":"harness_denied"});
    assert_eq!(decisions::actor(&denial), "Muse Code itself");
    assert_eq!(
        decisions::explanation(&denial),
        "Muse Code reported a permission denial without a written reason."
    );
    let answer = json!({"outcome":"decline"});
    assert_eq!(decisions::actor(&answer), "Not recorded");
    assert_eq!(
        decisions::explanation(&answer),
        "The decision was recorded without an explanation."
    );
    let private =
        json!({"outcome":"decline","decision_reason_state":"withheld","decision_reason":"hidden"});
    assert_eq!(
        decisions::explanation(&private),
        "The reason is hidden by your privacy settings (Settings › Privacy)."
    );
    assert_eq!(decisions::explanation(&json!({})), "");
}

#[test]
fn rule_titles_keep_plain_language_and_last_action_names_the_local_day() {
    for code in ["ATR-2026-00217", "AB2026000", "AA_2026 003"] {
        assert_eq!(
            activity::rule_title(&json!({"kind":"safety","title":code})),
            "Built-in check"
        );
    }
    assert_eq!(
        activity::rule_title(&json!({"title":" ATR-upload safeguard "})),
        "ATR-upload safeguard"
    );
    let mut s = Desktop::default();
    let at = "2026-12-24T02:00:00Z";
    s.machine.fixture_now = Some(DateTime::parse_from_rfc3339(at).unwrap().timestamp_millis());
    assert_eq!(
        activity::last_line(&s, &json!({"blocked":1,"last_at":at})),
        format!("Last blocked today at {}", time(&s, at, false))
    );
    assert_eq!(
        activity::last_line(&s, &json!({"last_at":"unknown"})),
        "Last seen unknown"
    );
}

#[test]
fn reports_only_offer_valid_choices_for_unreported_safety_entries() {
    let mut e = json!({"finding_id":"a","outcome":"blocked"});
    assert_eq!(finding::choices(&e).len(), 3);
    e["outcome"] = "held".into();
    assert_eq!(finding::choices(&e).len(), 3);
    e["outcome"] = "allowed_once".into();
    assert_eq!(finding::choices(&e).len(), 2);
    for kind in ["rule", "catalyst"] {
        e["kind"] = kind.into();
        assert!(finding::choices(&e).is_empty());
    }
    e["kind"] = "safety".into();
    e["report"] = "false_alarm".into();
    assert!(finding::choices(&e).is_empty());
}

#[test]
fn findings_show_the_last_security_check_without_claiming_complete_coverage() {
    let mut app = Desktop::default();
    assert_eq!(activity::scan_summary(&app).0, "Not checked yet.");
    app.last_scan = Some(json!({"outcome":"partial","summary":{"findings":1}}));
    assert_eq!(
        activity::scan_summary(&app),
        (
            "1 issue flagged in the items checked. Some items could not be checked.".into(),
            "1 flagged".into()
        )
    );
    app.last_scan = Some(json!({"outcome":"complete","summary":{"findings":0}}));
    assert_eq!(
        activity::scan_summary(&app).0,
        "No issues flagged in the items checked."
    );
}

#[test]
#[ignore = "requires Activity browser fixtures"]
fn pending_feedback_cannot_escape_a_finding_or_close_a_later_drawer() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut s = crate::fixtures::simulator(&root).unwrap();
    s.go(Section::Activity);
    change_tab(&mut s, "findings");
    assert!(s.error.is_none(), "{:?}", s.error);
    let first = s.docs["today"]["blocked"][0].clone();
    let next = s.docs["today"]["allowed"][0].clone();
    finding::open(&mut s, first.clone());
    finding::choose(&mut s, "false-alarm");
    s.history.report.reason = TextEdit::new("   ");
    finding::submit(&mut s);
    assert!(!s.history.report.busy());
    s.history.report.reason = TextEdit::new("Test fixture feedback.");
    finding::submit(&mut s);
    assert!(s.history.report.busy());
    finding::close(&mut s);
    finding::open(&mut s, next.clone());
    assert!(s.history.report.reason.text.is_empty());
    assert!(!s.history.report.busy());
    finding::choose(&mut s, "useful-block");
    assert!(s.history.report.kind.is_none());
    assert_eq!(s.finding, Some(next));
    assert_eq!(s.docs["today"]["blocked"][0], first);
}

#[test]
#[ignore = "requires the standard offline browser fixture"]
fn unsupported_report_keeps_the_reason_and_clears_it_on_dismissal() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut s = crate::fixtures::open(&root).unwrap();
    s.go(Section::Activity);
    change_tab(&mut s, "findings");
    let e = s.docs["today"]["blocked"][0].clone();
    finding::open(&mut s, e.clone());
    finding::choose(&mut s, "false-alarm");
    s.history.report.reason = TextEdit::new("This is a sample.");
    finding::submit(&mut s);
    assert!(s.history.report.busy());
    let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    for now in [1., 1.5] {
        rt.update(|s, tx| {
            crate::poll(s, now, tx);
        });
        rt.frame(0.);
    }
    assert_eq!(rt.state.finding, Some(e));
    assert_eq!(rt.state.history.report.reason.text, "This is a sample.");
    assert!(!rt.state.history.report.busy());
    assert!(rt.elements().iter().any(|node| {
        node.text
            .as_deref()
            .is_some_and(|v| v.contains("visual fixture has no route for safety report"))
    }));
    finding::close(&mut rt.state);
    assert!(rt.state.history.report.reason.text.is_empty());
}
