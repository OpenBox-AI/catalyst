use super::new_chat::*;
use super::*;
use serde_json::json;

#[test]
fn launch_basis_excludes_archives_and_unscoped_rows_and_keeps_selected_path() {
    let mut items = vec![
        json!({"session_ref":"a","project_root":"/archived","archived":true}),
        json!({"session_ref":"b","project_root":"/backup","backup_id":"x"}),
        json!({"session_ref":"","project_root":"/not-linked"}),
    ];
    for i in 0..8 {
        items.push(json!({"session_ref":format!("ref{i}"),"project_root":format!("/project{i}")}))
    }
    items.push(json!({"session_ref":"duplicate","project_root":"/project0"}));
    let refs = items.iter().collect::<Vec<_>>();
    let choices = choices(&refs, Some("/project7"));
    assert_eq!(choices.len(), 7);
    assert_eq!(choices[0].path, "/project0");
    assert_eq!(choices[0].reference, "ref0");
    assert_eq!(choices[6].path, "/project7");
}
#[test]
fn selected_chat_prefills_its_actual_project_and_agent() {
    let mut s = Desktop::default();
    s.filters.session = Some("active".into());
    s.docs.insert(
        "sessions",
        json!({"page":{"number":1,"as_of":"now"},"sessions":[
            {"tool":"claude-code","session_ref":"one","project_root":"/one"},
            {"tool":"muse","session_ref":"active","project_root":"/two"}
        ]}),
    );
    begin(&mut s);
    assert!(s.workspace.creating());
    assert_eq!(s.workspace.draft.provider(), "muse");
    assert_eq!(s.workspace.draft.project.as_deref(), Some("/two"));
    assert_eq!(s.filters.session.as_deref(), Some("active"));
}
#[test]
fn draft_recovery_keeps_multiline_text_without_selecting_another_project() {
    let mut s = Desktop::default();
    s.workspace.draft.text = TextEdit::new("review\nthen explain");
    s.workspace.draft.project = Some("/prior".into());
    s.workspace.draft.agent = Some("codex");
    s.workspace.leave_section();
    s.docs.insert("sessions",json!({"page":{"number":1,"as_of":"now"},"sessions":[{"session_ref":"first","project_root":"/other"}]}));
    begin(&mut s);
    assert_eq!(s.workspace.draft.text.text, "review\nthen explain");
    assert_eq!(s.workspace.draft.project.as_deref(), Some("/prior"));
    assert_eq!(s.workspace.draft.provider(), "codex");
}
#[test]
fn native_new_chat_button_opens_prompt_without_launch_or_clear_on_return() {
    let mut app = Desktop::default();
    app.nav.go(crate::Section::Workspace);
    app.docs.insert(
        "sessions",
        json!({"page":{"number":1,"as_of":"now","pages":1},"sessions":[
            {"session_ref":"one","tool":"codex","project_root":"/one","goal":{"text":"Review"}}
        ]}),
    );
    let mut rt = rune::Runtime::new(app, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    let (x, y) = rt.find("new-chat").unwrap();
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
    assert!(rt.state.workspace.creating());
    assert!(rt.presented("new-chat-message").is_some());
    assert!(rt.presented("new-chat-unavailable").is_some());
    assert!(rt.presented("chat-idea-0").is_none());
    rt.key(KeyEvent {
        key: Key::Text("A draft".into()),
        mods: Default::default(),
    });
    rt.frame(1. / 60.);
    rt.key(KeyEvent {
        key: Key::Enter,
        mods: Default::default(),
    });
    rt.frame(1. / 60.);
    assert_eq!(rt.state.workspace.draft.text.text, "A draft");
    assert_eq!(rt.state.generation, 0);
    for key in [
        "draft-agent-trigger",
        "choose-muse",
        "draft-back",
        "new-chat",
    ] {
        let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
        if key == "draft-back" {
            assert!(!rt.state.workspace.creating())
        }
    }
    assert_eq!(rt.state.workspace.draft.provider(), "muse");
    assert_eq!(rt.state.workspace.draft.text.text, "A draft");
    assert_eq!(rt.state.generation, 0);
}
#[test]
fn empty_workspace_uses_source_suggestions_and_agent_support_copy() {
    let mut app = Desktop::default();
    app.nav.go(crate::Section::Workspace);
    app.docs.insert(
        "sessions",
        json!({"page":{"number":1,"as_of":"now","pages":1},"sessions":[]}),
    );
    let mut rt = rune::Runtime::new(app, crate::view, (1280., 960.), rune::Env::new(false, 1.));
    rt.frame(0.);
    assert!(rt.presented("chat-idea-0").is_some());
    let (x, y) = rt.find("chat-idea-0").unwrap();
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    rt.frame(1. / 60.);
    assert_eq!(rt.state.workspace.draft.text.text, SUGGESTIONS[0]);
    assert_eq!(rt.state.generation, 0);
    let source = include_str!("../../../desktop/src/screens/workspace/support.tsx");
    assert!(source.contains(UNAVAILABLE_TITLE));
    assert!(source.contains(UNAVAILABLE_BODY));
    let source = include_str!("../../../desktop/src/screens/workspace/NewSession.tsx");
    assert!(SUGGESTIONS.iter().all(|v| source.contains(v)));
}

#[test]
fn overview_entry_sets_an_agent_without_claiming_a_project_or_overwriting_a_draft() {
    for &(provider, _) in &AGENTS[1..] {
        let mut app = Desktop::default();
        app.enter_setup();
        let generation = app.generation;
        start_from_overview(&mut app, provider);
        assert_eq!(app.generation, generation);
        assert!(!app.workspace.draft.starting);
        app.in_setup = false;
        start_from_overview(&mut app, provider);
        assert_eq!(app.nav.current(), crate::Section::Workspace);
        assert!(app.workspace.draft.starting);
        assert_eq!(app.workspace.draft.provider(), provider);
        assert!(app.workspace.draft.project.is_none());
        assert_eq!(app.workspace.draft.text.text, SUGGESTIONS[0]);
        app.workspace.draft.text = TextEdit::new("My unfinished draft");
        app.go(crate::Section::Overview);
        start_from_overview(&mut app, "codex");
        assert_eq!(app.workspace.draft.text.text, "My unfinished draft");
        assert_eq!(app.workspace.draft.provider(), provider);
    }
}

#[test]
fn first_chat_recent_selection_supports_change_without_starting_a_session() {
    let mut s = Desktop::default();
    start_from_overview(&mut s, "codex");
    s.loading = false;
    s.docs.insert(
        "sessions",
        json!({"page":{"number":1,"as_of":"now","pages":1},"sessions":[
            {"session_ref":"one","project_root":"/a/api","tool":"muse"},
            {"session_ref":"two","project_root":"/b/api","tool":"codex"}
        ]}),
    );
    let mut rt = rune::Runtime::new(s, crate::view, (1280., 960.), rune::Env::new(false, 1.));
    rt.frame(0.);
    for key in [
        "first-project-one",
        "first-change",
        "first-project-two",
        "start-muse",
    ] {
        let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
    }
    assert_eq!(rt.state.workspace.draft.project.as_deref(), Some("/b/api"));
    assert_eq!(rt.state.workspace.draft.provider(), "muse");
    assert_eq!(rt.state.workspace.draft.text.text, SUGGESTIONS[0]);
    assert_eq!(rt.state.generation, 1);
}

#[test]
fn inspection_requires_one_exact_current_project_and_provider_with_no_ticket() {
    let row = json!({"session_ref":"record","project_root":"/projects/api"});
    let mut s = Desktop::default();
    s.workspace.draft.project = Some("/projects/api".into());
    s.workspace.draft.agent = Some("codex");
    let valid = json!({"path":"/projects/api","provider":"codex","reply":{"kind":"disclosure","path":"/projects/api","provider":"codex","resume":false,"apiBilling":false,"signIn":false,"account":"Simulated account"}});
    s.docs.insert("inspections", json!([valid]));
    assert!(matches!(
        inspection(&s, &[&row]),
        Some(Inspection::Disclosure("Simulated account"))
    ));
    s.reader = Some(crate::Reader {
        next: Default::default(),
        wake: std::sync::mpsc::sync_channel(1).0,
    });
    assert!(
        inspection(&s, &[&row]).is_none(),
        "a live reader cannot reuse a recorded disclosure"
    );
    s.reader = None;
    assert!(inspection(&s, &[]).is_none());
    assert!(
        inspection(
            &s,
            &[&json!({"session_ref":"record","project_root":"/projects/api","archived":true})]
        )
        .is_none()
    );
    s.workspace.draft.agent = Some("muse");
    assert!(inspection(&s, &[&row]).is_none());
    s.workspace.draft.agent = Some("codex");
    let mut billing = valid.clone();
    billing["reply"] = json!({"kind":"unsupported","reason":"unknownBilling"});
    s.docs.insert("inspections", json!([billing]));
    assert!(matches!(
        inspection(&s, &[&row]),
        Some(Inspection::Unsupported(
            "Usage charges couldn’t be verified. Live sessions are unavailable."
        ))
    ));
    s.docs.insert("inspections", json!([valid, valid]));
    assert!(inspection(&s, &[&row]).is_none());
    for (key, bad) in [
        ("path", json!("/other/api")),
        ("provider", json!("muse")),
        ("resume", json!(true)),
        ("ticket", json!("unexpected")),
        ("signIn", json!(true)),
        ("apiBilling", json!(true)),
        ("resume", Value::Null),
    ] {
        let mut changed = valid.clone();
        changed["reply"][key] = bad;
        s.docs.insert("inspections", json!([changed]));
        assert!(inspection(&s, &[&row]).is_none(), "{key}");
    }
}

#[test]
fn preview_switches_between_recorded_disclosure_and_provider_error_without_sending() {
    let mut s = Desktop::default();
    s.nav.go(crate::Section::Workspace);
    s.docs.insert(
        "sessions",
        json!({"page":{"number":1,"as_of":"now","pages":1},"sessions":[
            {"session_ref":"record","project_root":"/workspace/api","tool":"codex"}
        ]}),
    );
    s.docs.insert("inspections",json!([
        {"path":"/workspace/api","provider":"claude-code","reply":{"kind":"disclosure","path":"/workspace/api","provider":"claude-code","resume":false,"apiBilling":false,"signIn":false,"account":"Simulated account"}},
        {"path":"/workspace/api","provider":"muse","reply":{"kind":"unsupported","reason":"unavailable"}}
    ]));
    begin(&mut s);
    s.workspace.draft.text = TextEdit::new("Draft");
    let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    assert!(rt.presented("preview-start-note").is_some());
    assert!(rt.presented("new-chat-unavailable").is_none());
    press(&mut rt, "draft-mode-trigger");
    assert!(rt.presented("draft-mode-explanation").is_some());
    let [x, y, w, h] = rt.presented("draft-mode-trigger").unwrap().0;
    let [mx, my, mw, mh] = rt.presented("draft-mode-content").unwrap().0;
    assert!((x + w - mx - mw).abs() < 1. && mw == 288.);
    assert!(
        my >= y + h && my + mh <= 680.,
        "menu at {my} with height {mh}, trigger at {y}"
    );
    press(&mut rt, "draft-mode-execute");
    assert!(rt.presented("draft-mode-explanation").is_none());
    for key in ["draft-send", "draft-agent-trigger", "choose-muse"] {
        let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
    }
    assert!(rt.presented("preview-start-note").is_none());
    assert!(rt.presented("preview-inspection-error").is_some());
    press(&mut rt, "draft-mode-trigger");
    assert!(rt.presented("draft-mode-ask").is_some());
    assert!(rt.presented("draft-mode-explanation").is_none());
    assert_eq!(rt.state.workspace.draft.text.text, "Draft");
    assert_eq!(rt.state.generation, 0);
}

#[test]
fn a_first_chat_says_under_the_message_what_starting_allows_or_what_stops_it() {
    for (agent, note) in [
        ("claude-code", "preview-start-note"),
        ("muse", "preview-inspection-error"),
    ] {
        let mut s = Desktop::default();
        // Opening the Workspace reads it again, so the recording comes after.
        start_from_overview(&mut s, agent);
        s.docs.insert(
            "sessions",
            json!({"page":{"number":1,"as_of":"now","pages":1},"sessions":[
                {"session_ref":"record","project_root":"/workspace/api","tool":"codex"}
            ]}),
        );
        s.docs.insert("inspections", json!([
            {"path":"/workspace/api","provider":"claude-code","reply":{"kind":"disclosure","path":"/workspace/api","provider":"claude-code","resume":false,"apiBilling":false,"signIn":false,"account":"Simulated account"}},
            {"path":"/workspace/api","provider":"muse","reply":{"kind":"unsupported","reason":"unavailable"}}
        ]));
        s.workspace.draft.project = Some("/workspace/api".into());
        s.loading = false;
        let mut rt = rune::Runtime::new(s, crate::view, (960., 1100.), rune::Env::new(false, 1.));
        rt.frame(0.);
        rt.settle_all();
        rt.frame(0.);
        let top = |key: &str| {
            rt.presented(key)
                .unwrap_or_else(|| panic!("{agent}: missing {key}"))
                .0[1]
        };
        assert!(top(note) > top("new-chat-message"), "{agent}");
    }
}

#[test]
fn commands_begin_an_empty_draft_and_refocus_without_replacing_an_existing_message() {
    let mut s = Desktop::default();
    s.nav.go(crate::Section::Workspace);
    s.docs.insert(
        "sessions",
        json!({"sessions":[{"session_ref":"chat","tool":"codex","project_root":"/code"}]}),
    );
    begin(&mut s);
    let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    for suffix in ["compact", " later"] {
        let (x, y) = rt.find("draft-commands").unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
        assert!(rt.presented("draft-command-note").is_some());
        rt.ime(rune::Ime::Commit(suffix.into()));
        rt.frame(0.);
    }
    assert_eq!(rt.state.workspace.draft.text.text, "/compact later");
    assert_eq!(rt.state.generation, 0);
}

#[test]
fn initial_command_guidance_respects_code_fences_paths_and_provider() {
    for (text, codex, other) in [
        ("/", true, true),
        (" /code.review", true, true),
        ("/tmp/project", false, false),
        ("try /file", false, false),
        ("use $review!", true, false),
        ("cost $100", false, false),
        ("~~~sh\n$cmd\n~~~", false, false),
        ("text\n```\n$not_a_command\n```\n$review", true, false),
        ("https://example.org", false, false),
    ] {
        assert_eq!(has_command(text, "codex"), codex, "{text}");
        for provider in ["muse", "claude-code"] {
            assert_eq!(has_command(text, provider), other, "{text}");
        }
    }
}

fn attachment_composer() -> rune::Runtime<Desktop> {
    let mut s = Desktop::default();
    s.nav.go(crate::Section::Workspace);
    s.docs.insert(
        "sessions",
        json!({"sessions":[{"session_ref":"one","tool":"codex","project_root":"/code"}]}),
    );
    begin(&mut s);
    let mut rt = rune::Runtime::new(s, crate::view, (1050., 850.), rune::Env::new(false, 1.));
    rt.frame(0.);
    rt
}

fn press(rt: &mut rune::Runtime<Desktop>, key: &str) {
    rt.settle_all();
    rt.frame(0.);
    let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
}

#[test]
fn file_dialog_reviews_text_and_removes_without_sending() {
    let mut rt = attachment_composer();
    press(&mut rt, "draft-attach");
    assert!(rt.file_dialog_multiple());
    rt.resolve_file_dialog_files(None).unwrap();
    rt.frame(0.);
    assert!(rt.presented("draft-attachments").is_none());
    press(&mut rt, "draft-attach");
    let path = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("Cargo.toml");
    rt.resolve_file_dialog_files(Some(vec![path])).unwrap();
    finish_read(&mut rt);
    rt.frame(0.);
    press(&mut rt, "draft-review-0");
    assert!(rt.presented("draft-contents-0").is_some());
    press(&mut rt, "draft-back");
    press(&mut rt, "new-chat");
    press(&mut rt, "draft-remove-0");
    assert!(rt.presented("draft-attachments").is_none());
    assert_eq!(rt.state.generation, 0);
}

#[test]
fn project_mentions_stay_literal_until_a_live_session_can_read_them() {
    let mut rt = attachment_composer();
    rt.update(|s, _| s.workspace.draft.text = TextEdit::new("See @src/lib.rs:2-9"));
    rt.frame(0.);
    press(&mut rt, "draft-literal-references");
    assert!(rt.presented("draft-literal-references").is_none());
    assert_eq!(rt.state.workspace.draft.text.text, "See @src/lib.rs:2-9");
    assert_eq!(rt.state.generation, 0);
}

fn finish_read(rt: &mut rune::Runtime<Desktop>) {
    // Rune delivers the queued file dialog callback on the next frame.
    rt.frame(0.);
    let deadline = std::time::Instant::now() + std::time::Duration::from_secs(5);
    loop {
        let mut done = false;
        rt.update(|s, tx| done = new_chat::poll_attachments(s, tx));
        if done {
            break;
        }
        assert!(std::time::Instant::now() < deadline);
        std::thread::yield_now();
    }
    rt.frame(0.);
}

#[test]
fn invalid_batch_keeps_prior_attachment_and_never_applies_partial_results() {
    let mut rt = attachment_composer();
    let root = std::path::Path::new(env!("CARGO_MANIFEST_DIR"));
    for files in [
        vec![root.join("Cargo.toml")],
        vec![root.join("Cargo.toml"), root.join(".hidden-test")],
    ] {
        press(&mut rt, "draft-attach");
        rt.resolve_file_dialog_files(Some(files)).unwrap();
        finish_read(&mut rt);
    }
    assert!(rt.presented("draft-attachment-error").is_some());
    assert!(rt.presented("draft-review-0").is_some());
    assert!(rt.presented("draft-review-1").is_none());
}

#[test]
fn leaving_composer_discards_late_selection() {
    let mut rt = attachment_composer();
    press(&mut rt, "draft-attach");
    rt.update(|s, _| s.workspace.draft.cancel_selection());
    let file = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("Cargo.toml");
    rt.resolve_file_dialog_files(Some(vec![file])).unwrap();
    rt.frame(0.);
    assert!(rt.presented("draft-attachments").is_none());
    assert!(rt.presented("draft-preparing").is_none());
}

#[test]
fn folder_selection_requires_an_explicit_file_choice_and_allows_cancel() {
    let mut rt = attachment_composer();
    let dir = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("src/workspace/new_chat");
    for action in ["draft-cancel-selection", "draft-file-0"] {
        press(&mut rt, "draft-folder");
        rt.resolve_file_dialog(Some(dir.clone())).unwrap();
        finish_read(&mut rt);
        assert!(rt.presented("draft-attachments").is_none());
        press(&mut rt, action);
        assert!(rt.presented("draft-folder-files").is_none());
    }
    finish_read(&mut rt);
    assert!(rt.presented("draft-review-0").is_some());
    assert_eq!(rt.state.generation, 0);
}

#[test]
fn rejects_more_than_eight_files_before_starting_a_read() {
    let mut rt = attachment_composer();
    press(&mut rt, "draft-attach");
    let file = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("Cargo.toml");
    rt.resolve_file_dialog_files(Some(vec![file; 9])).unwrap();
    rt.frame(0.);
    assert!(rt.presented("draft-attachment-error").is_some());
    assert!(rt.presented("draft-preparing").is_none());
    assert!(rt.presented("draft-attachments").is_none());
}

#[test]
fn composer_previews_the_encoded_image_and_removes_it_without_dispatch() {
    let mut rt = attachment_composer();
    press(&mut rt, "draft-attach");
    let png = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../desktop/src-tauri/icons/128x128.png");
    rt.resolve_file_dialog_files(Some(vec![png])).unwrap();
    finish_read(&mut rt);
    assert!(rt.presented("draft-thumbnail-0").is_some());
    press(&mut rt, "draft-review-0");
    assert!(rt.presented("draft-image-0").is_some());
    press(&mut rt, "draft-remove-0");
    assert!(rt.presented("draft-attachments").is_none());
    assert_eq!(rt.state.generation, 0);
}

#[test]
#[ignore = "requires the local Rune rgbw.mp4 test fixture"]
fn video_selection_attaches_only_checked_stills_and_preserves_the_draft() {
    rune_media::video::enable_playback();
    let mut rt = attachment_composer();
    rt.update(|s, _| s.workspace.draft.text = TextEdit::new("Please review"));
    rt.frame(0.);
    press(&mut rt, "draft-attach");
    let video = std::path::PathBuf::from(std::env::var_os("RUNE_RGBW_VIDEO").unwrap());
    rt.resolve_file_dialog_files(Some(vec![video.clone()]))
        .unwrap();
    finish_read(&mut rt);
    assert!(rt.presented("frame-time").is_some());
    assert!(
        rt.presented("select-frame-90").is_none(),
        "metadata should render before all frames"
    );
    press(&mut rt, "close-video");
    assert!(rt.presented("video-picker").is_none());
    assert!(rt.presented("draft-attachments").is_none());
    press(&mut rt, "draft-attach");
    rt.resolve_file_dialog_files(Some(vec![video])).unwrap();
    finish_read(&mut rt);
    while rt.state.workspace.preparing_attachments() {
        finish_read(&mut rt);
    }

    assert!(rt.presented("video-picker").is_some());
    assert!(rt.presented("close-video").is_some());
    press(&mut rt, "select-frame-10");
    press(&mut rt, "remove-frame-50");
    press(&mut rt, "frame-time");
    rt.ime(rune::Ime::Commit("0.30".into()));
    rt.frame(0.);
    press(&mut rt, "preview-frame");
    finish_read(&mut rt);
    assert!(rt.presented("select-frame-30").is_some());
    press(&mut rt, "add-frames");
    assert!(rt.presented("video-picker").is_none());
    for key in ["draft-thumbnail-0", "draft-thumbnail-1"] {
        assert!(rt.presented(key).is_some(), "{key}")
    }
    assert!(rt.presented("draft-thumbnail-2").is_none());
    let staged = rt.state.workspace.staged_attachments();
    let items = staged.as_array().unwrap();
    assert_eq!(items.len(), 2);
    for (item, timestamp) in items.iter().zip(["0.30", "0.90"]) {
        assert_eq!(item.as_object().unwrap().len(), 3);
        assert_eq!(item["name"], format!("rgbw.mp4 at {timestamp}s.jpg"));
        assert_eq!(item["mime"], "image/jpeg");
        assert!(item["data"].as_str().unwrap().starts_with("/9j/"));
    }
    assert_eq!(rt.state.workspace.draft.text.text, "Please review");
    assert_eq!(rt.state.generation, 0);
}

#[test]
fn dropping_an_image_on_the_prompt_stages_it_for_each_agent_without_dispatch() {
    let image = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../desktop/src-tauri/icons/128x128.png");
    for &(provider, name) in &AGENTS[1..] {
        let mut rt = attachment_composer();
        press(&mut rt, "draft-agent-trigger");
        press(&mut rt, &format!("choose-{provider}"));
        assert_eq!(rt.state.workspace.draft.provider(), provider);
        let at = rt.find("new-chat-message").unwrap();
        rt.drop_files(vec![image.clone()], Some(at));
        finish_read(&mut rt);
        assert!(rt.presented("draft-thumbnail-0").is_some(), "{name}");
        assert_eq!(rt.state.generation, 0);
    }
}

#[test]
#[ignore = "requires exported offline workspace turns"]
fn recorded_chat_replies_stop_and_resume_without_real_dispatch() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut state = crate::fixtures::open(&root).unwrap();
    state.go(crate::Section::Workspace);
    let mut rt = rune::Runtime::new(state, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    press(&mut rt, "new-chat");
    press(&mut rt, "new-chat-message");
    rt.ime(rune::Ime::Commit("Fix the README".into()));
    rt.frame(0.);
    press(&mut rt, "draft-send");
    assert!(rt.presented("turn-log").is_some());
    assert!(rt.presented("turn-stop").is_some());
    for step in 1..=10 {
        rt.update(|s, tx| {
            crate::poll(s, step as f64, tx);
        });
        rt.frame(0.);
    }
    assert!(rt.presented("turn-allow").is_some());
    press(&mut rt, "turn-allow");
    for step in 11..=15 {
        rt.update(|s, tx| {
            crate::poll(s, step as f64, tx);
        });
        rt.frame(0.);
    }
    assert!(rt.presented("turn-allow").is_none());
    assert!(rt.presented("turn-patch").is_some());
    press(&mut rt, "new-chat-message");
    rt.ime(rune::Ime::Commit("Explain the setup".into()));
    rt.frame(0.);
    rt.key(KeyEvent {
        key: Key::Enter,
        mods: Default::default(),
    });
    rt.frame(0.);
    press(&mut rt, "turn-stop");
    rt.update(|s, tx| {
        crate::poll(s, 20., tx);
    });
    rt.frame(0.);
    assert!(rt.presented("turn-stopped").is_some());
    press(&mut rt, "new-chat");
    assert!(rt.presented("turn-log").is_none());
    press(&mut rt, "turn-chat-0");
    assert!(rt.presented("turn-stopped").is_some());
    assert!(rt.state.reader.is_none());
}

#[test]
#[ignore = "requires exported offline workspace turns"]
fn recorded_agent_choices_gate_local_runs_and_keep_replies_isolated() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut state = crate::fixtures::open(&root).unwrap();
    state.go(crate::Section::Workspace);
    let mut rt = rune::Runtime::new(state, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    press(&mut rt, "new-chat");
    press(&mut rt, "draft-agent-trigger");
    press(&mut rt, "choose-muse");
    press(&mut rt, "new-chat-message");
    rt.ime(rune::Ime::Commit("Read README".into()));
    rt.frame(0.);
    press(&mut rt, "draft-send");
    assert!(rt.presented("preview-inspection-error").is_some());
    assert!(rt.presented("turn-log").is_none());
    assert_eq!(rt.state.workspace.draft.text.text, "Read README");
    press(&mut rt, "draft-agent-trigger");
    press(&mut rt, "choose-codex");
    press(&mut rt, "draft-send");
    let advance = |rt: &mut rune::Runtime<Desktop>, now: u32| {
        rt.update(|s, tx| {
            crate::poll(s, f64::from(now), tx);
        });
        rt.frame(0.);
    };
    for i in 1..=8 {
        advance(&mut rt, i);
    }
    press(&mut rt, "turn-reload");
    advance(&mut rt, 9);
    press(&mut rt, "new-chat-message");
    rt.ime(rune::Ime::Commit("$review ".into()));
    rt.frame(0.);
    press(&mut rt, "draft-send");
    assert!(rt.presented("turn-stop").is_none());
    assert!(rt.presented("turn-command-error").is_some());
    rt.update(|s, _| s.workspace.draft.text = TextEdit::new(""));
    press(&mut rt, "new-chat-message");
    rt.ime(rune::Ime::Commit("$re".into()));
    rt.frame(0.);
    press(&mut rt, "chat-command-review");
    rt.ime(rune::Ime::Commit("fix the README".into()));
    rt.frame(0.);
    press(&mut rt, "draft-send");
    for i in 10..=17 {
        advance(&mut rt, i);
    }
    press(&mut rt, "turn-decline");
    for i in 18..=20 {
        advance(&mut rt, i);
    }
    assert!(rt.presented("turn-patch").is_none());
    assert!(rt.presented("turn-allow").is_none());
    press(&mut rt, "new-chat-message");
    rt.ime(rune::Ime::Commit("Keep draft".into()));
    rt.frame(0.);
    press(&mut rt, "new-chat");
    assert!(rt.state.workspace.draft.text.text.is_empty());
    press(&mut rt, "draft-agent-trigger");
    press(&mut rt, "choose-claude-code");
    press(&mut rt, "new-chat-message");
    rt.ime(rune::Ime::Commit("Read instructions".into()));
    rt.frame(0.);
    press(&mut rt, "draft-send");
    assert!(rt.presented("turn-chat-1").is_some());
    press(&mut rt, "turn-chat-0");
    assert_eq!(rt.state.workspace.draft.text.text, "Keep draft");
    assert_eq!(rt.state.workspace.draft.provider(), "codex");
    let project = rt.state.workspace.draft.project.clone();
    press(&mut rt, "new-chat");
    assert_eq!(
        rt.state.workspace.draft.provider(),
        "codex",
        "start from the selected chat, even after another agent sent a message"
    );
    assert_eq!(rt.state.workspace.draft.project, project);
    assert!(rt.state.workspace.draft.text.text.is_empty());
    press(&mut rt, "turn-chat-0");
    assert_eq!(rt.state.workspace.draft.text.text, "Keep draft");
    press(&mut rt, "chat-more-trigger");
    press(&mut rt, "close-chat");
    assert!(rt.presented("turn-log").is_none());
    assert!(rt.presented("turn-chat-1").is_none());
    assert!(rt.state.reader.is_none());
}

#[test]
#[ignore = "requires exported offline workspace turns"]
fn first_prompt_requires_text_and_sent_previews_belong_to_their_message() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut state = crate::fixtures::open(&root).unwrap();
    state.go(crate::Section::Workspace);
    let mut rt = rune::Runtime::new(state, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    press(&mut rt, "new-chat");
    let image = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../desktop/src-tauri/icons/128x128.png");
    rt.drop_files(vec![image], rt.find("new-chat-message"));
    finish_read(&mut rt);
    press(&mut rt, "draft-send");
    assert!(rt.presented("turn-log").is_none());
    assert!(rt.presented("draft-thumbnail-0").is_some());
    press(&mut rt, "new-chat-message");
    rt.ime(rune::Ime::Commit("Review this".into()));
    rt.frame(0.);
    press(&mut rt, "draft-send");
    assert!(rt.presented("turn-log").is_some());
    assert!(rt.presented("draft-thumbnail-0").is_none());
    assert!(rt.presented("draft-remove-0").is_none());
    press(&mut rt, "turn-files-0-review-0");
    assert!(rt.presented("turn-files-0-image-0").is_some());
    assert!(
        rt.state
            .workspace
            .staged_attachments()
            .as_array()
            .unwrap()
            .is_empty()
    );
}

#[test]
#[ignore = "requires exported offline workspace turns"]
fn earlier_messages_stay_visible_during_replies_and_after_switching_chats() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut state = crate::fixtures::open(&root).unwrap();
    state.go(crate::Section::Workspace);
    let mut rt = rune::Runtime::new(state, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    press(&mut rt, "new-chat");
    press(&mut rt, "new-chat-message");
    rt.ime(rune::Ime::Commit("Fix the README".into()));
    rt.frame(0.);
    press(&mut rt, "draft-send");
    let tick = |rt: &mut rune::Runtime<Desktop>, now: u32| {
        rt.update(|s, tx| {
            crate::poll(s, now as f64, tx);
        });
        rt.frame(0.);
        rt.settle_all();
        rt.frame(0.);
    };
    for i in 1..=8 {
        tick(&mut rt, i);
    }
    press(&mut rt, "turn-allow");
    for i in 9..=11 {
        tick(&mut rt, i);
    }
    assert_eq!(rt.scroll_at_bottom("turn-log"), Some(true));
    assert!(rt.presented("turn-latest").is_none());
    let [left, top, _, _] = rt.presented("turn-log").unwrap().0;
    let (x, y) = (left + 40., top + 50.);
    rt.wheel(x, y, 37.);
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
    assert!(rt.presented("turn-latest").is_some(), "37 points");
    rt.wheel(x, y, -1.);
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
    assert!(rt.presented("turn-latest").is_none(), "36 points");
    rt.wheel(x, y, 10000.);
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
    rt.frame(0.);
    assert_eq!(rt.scroll_at_bottom("turn-log"), Some(false));
    assert!(rt.presented("turn-latest").is_some());
    let start = rt.presented("turn-message-0").unwrap().0[1];
    rt.wheel(x, y, -123.);
    rt.frame(1. / 60.);
    rt.frame(1. / 60.);
    let top = rt.presented("turn-message-0").unwrap().0[1];
    assert!((start - top - 123.).abs() < 1.);
    press(&mut rt, "new-chat-message");
    rt.ime(rune::Ime::Commit("Read the instructions".into()));
    rt.frame(0.);
    press(&mut rt, "draft-send");
    for i in 12..=19 {
        tick(&mut rt, i);
    }
    assert!((top - rt.presented("turn-message-0").unwrap().0[1]).abs() < 1.);
    let id = rt.state.docs["sessions"]["sessions"][0]["session_ref"]
        .as_str()
        .unwrap()
        .to_owned();
    press(&mut rt, &format!("chat-true-{id}"));
    assert!(rt.presented("turn-log").is_none());
    press(&mut rt, "turn-chat-0");
    assert!(rt.presented("turn-latest").is_some());
    assert!((top - rt.presented("turn-message-0").unwrap().0[1]).abs() < 1.);
    press(&mut rt, "turn-latest");
    assert_eq!(rt.scroll_at_bottom("turn-log"), Some(true));
    assert!(rt.presented("turn-latest").is_none());
}

#[test]
fn rich_paste_stages_workspace_files_without_inserting_clipboard_fallback_text() {
    let mut rt = attachment_composer();
    press(&mut rt, "new-chat-message");
    rt.paste("Keep this");
    rt.frame(0.);
    let png = include_bytes!("../../../desktop/src-tauri/icons/128x128.png");
    let image = rune::ClipboardImage::from_png(&png[..]).unwrap();
    rt.paste_content(
        rune::ClipboardContent::new("unwanted image caption").with_image(image.clone()),
    );
    rt.frame(0.);
    assert_eq!(rt.state.workspace.draft.text.text, "Keep this");
    finish_read(&mut rt);
    assert!(rt.presented("draft-thumbnail-0").is_some());
    let staged = rt.state.workspace.staged_attachments();
    assert_eq!(staged[0]["name"], "image.png");
    assert_eq!(staged[0]["mime"], "image/jpeg");
    let path = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("Cargo.toml");
    rt.paste_content(
        rune::ClipboardContent::new("file path")
            .with_files([path])
            .with_image(image),
    );
    finish_read(&mut rt);
    let staged = rt.state.workspace.staged_attachments();
    assert_eq!(staged.as_array().unwrap().len(), 2);
    assert_eq!(staged[1]["name"], "Cargo.toml");
    assert_eq!(staged[1]["mime"], "text/plain");
    assert_eq!(rt.state.workspace.draft.text.text, "Keep this");
    assert_eq!(rt.state.generation, 0);
}

#[test]
fn oversized_paste_keeps_existing_message_and_attachments_intact() {
    let mut rt = attachment_composer();
    press(&mut rt, "new-chat-message");
    let image = rune::ClipboardImage::from_rgba(1, 1, &[0, 0, 0, 255]).unwrap();
    for _ in 0..8 {
        rt.paste_content(rune::ClipboardContent::new("").with_image(image.clone()));
        finish_read(&mut rt);
    }
    rt.paste_content(rune::ClipboardContent::new("not a reply").with_image(image));
    rt.frame(0.);
    assert!(rt.presented("draft-attachment-error").is_some());
    assert_eq!(
        rt.state
            .workspace
            .staged_attachments()
            .as_array()
            .unwrap()
            .len(),
        8
    );
    assert!(rt.state.workspace.draft.text.text.is_empty());
}

#[test]
#[ignore = "requires the workspace browser context recording"]
fn start_with_reference_keeps_the_first_message_unsent_until_literal_choice() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    for provider in ["claude-code", "codex"] {
        let mut s = crate::fixtures::open(&root).unwrap();
        s.go(crate::Section::Workspace);
        let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
        rt.frame(0.);
        press(&mut rt, "new-chat");
        press(&mut rt, "draft-agent-trigger");
        press(&mut rt, &format!("choose-{provider}"));
        press(&mut rt, "new-chat-message");
        let message = "Check @README.md:1-2";
        rt.ime(rune::Ime::Commit(message.into()));
        rt.frame(0.);
        assert!(conversation::can_send(&rt.state));
        assert!(rt.presented("draft-preview-reference").is_none());
        press(&mut rt, "draft-send");
        assert!(rt.presented("turn-log").is_some());
        assert!(rt.presented("turn-message-0").is_none());
        assert!(rt.presented("turn-stop").is_none());
        assert_eq!(rt.state.workspace.draft.text.text, message);
        assert!(!conversation::can_send(&rt.state));
        press(&mut rt, "draft-preview-reference");
        assert!(rt.presented("draft-attachment-error").is_some());
        assert!(
            rt.state
                .workspace
                .staged_attachments()
                .as_array()
                .unwrap()
                .is_empty()
        );
        press(&mut rt, "draft-literal-references");
        assert!(rt.presented("draft-preview-reference").is_none());
        assert!(rt.presented("draft-attachment-error").is_some());
        assert!(conversation::can_send(&rt.state));
        rt.update(|s, tx| {
            let text = &mut s.workspace.draft.text;
            text.set_caret(text.text.len());
            tx.focus_when_shown("new-chat-message", true);
        });
        rt.frame(0.);
        rt.ime(rune::Ime::Commit(" again".into()));
        rt.frame(0.);
        assert_eq!(
            rt.state.workspace.draft.text.text,
            format!("{message} again")
        );
        assert!(rt.presented("draft-preview-reference").is_some());
        assert!(!conversation::can_send(&rt.state));
        press(&mut rt, "draft-literal-references");
        press(&mut rt, "draft-send");
        assert!(rt.presented("turn-message-0").is_some());
        assert!(rt.presented("turn-stop").is_some());
        assert!(rt.state.workspace.draft.text.text.is_empty());
        assert!(rt.state.reader.is_none());
    }
}

#[test]
fn references_match_whole_tokens_and_recheck_after_editing() {
    let mut draft = Draft::default();
    for (message, expected) in [
        ("Hi user@example.org", None),
        (
            "Check @README.md:1- and @src/a.rs:2-4",
            Some("@src/a.rs:2-4"),
        ),
        ("@src/日本語.txt:10 next", Some("@src/日本語.txt:10")),
        ("not\u{85}@path", None),
        ("go\u{feff}@path", Some("@path")),
        ("@@name @a:b", None),
    ] {
        draft.text = TextEdit::new(message);
        assert_eq!(draft.reference(), expected);
    }
}

#[test]
#[ignore = "requires the isolated simulator governance recording"]
fn simulator_rule_decisions_pause_the_matching_chat_and_replay_only_the_answer() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let s = crate::fixtures::simulator(&root).unwrap();
    let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    press(&mut rt, "new-chat");
    let mut clock = 0.;
    for (choice, notice) in [
        ("rule-block", "rule-blocked"),
        ("rule-allow", "rule-allowed"),
    ] {
        press(&mut rt, "new-chat-message");
        rt.ime(rune::Ime::Commit("Review the protected README".into()));
        rt.frame(0.);
        press(&mut rt, "draft-send");
        assert!(rt.presented("turn-log").is_some());
        clock += 1.;
        rt.update(|s, tx| {
            crate::poll(s, clock, tx);
        });
        rt.frame(0.);
        rt.settle_all();
        rt.frame(0.);
        assert!(rt.presented("rule-question").is_some());
        assert_eq!(conversation::decision_badge(&rt.state), Some(6));
        assert!(rt.presented("rule-banner").is_some());
        assert!(rt.presented("rule-copy").is_none());
        press(&mut rt, "rule-details");
        assert!(rt.presented("rule-facts").is_some());
        assert!(rt.presented("rule-copy").is_some());
        press(&mut rt, "rule-details");
        assert!(rt.presented("turn-allow").is_none());
        assert!(rt.presented("turn-stop").is_some());
        assert!(rt.presented("turn-queue").is_some());
        press(&mut rt, choice);
        for _ in 0..3 {
            clock += 1.;
            rt.update(|s, tx| {
                crate::poll(s, clock, tx);
            });
            rt.frame(0.);
        }
        rt.settle_all();
        rt.frame(0.);
        assert!(rt.presented("rule-question").is_none());
        assert_eq!(conversation::decision_badge(&rt.state), Some(5));
        assert!(rt.presented("turn-stop").is_none());
        assert!(rt.presented(notice).is_some());
        assert!(rt.presented("turn-patch").is_none());
        assert!(rt.state.reader.is_none());
    }
}

#[test]
#[ignore = "requires an isolated simulator with governance questions"]
fn decisions_answer_returns_to_the_right_simulation_without_crossing_chats() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let s = crate::fixtures::simulator(&root).unwrap();
    let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    let mut tick = 0.;
    for provider in ["claude-code", "codex"] {
        press(&mut rt, "new-chat");
        press(&mut rt, "draft-agent-trigger");
        press(&mut rt, &format!("choose-{provider}"));
        press(&mut rt, "new-chat-message");
        rt.ime(rune::Ime::Commit("Review the protected README".into()));
        rt.frame(0.);
        press(&mut rt, "draft-send");
        tick += 1.;
        rt.update(|s, tx| {
            crate::poll(s, tick, tx);
        });
        rt.frame(0.);
        rt.settle_all();
        rt.frame(0.);
        assert!(rt.presented("rule-question").is_some());
    }
    assert_eq!(conversation::decision_badge(&rt.state), Some(7));
    press(&mut rt, "nav-Decisions");
    assert_eq!(rt.state.docs["attention"]["total_items"], 7);
    assert_eq!(rt.state.docs["attention"]["page"]["pages"], 2);
    rt.update(|s, _| {
        s.filters.page = 2;
        s.filters.as_of = s.docs["attention"]["as_of"].as_str().map(str::to_owned);
        s.refresh();
    });
    assert_eq!(
        rt.state.docs["attention"]["groups"]
            .as_array()
            .unwrap()
            .len(),
        1
    );
    assert_eq!(
        rt.state.docs["attention"]["groups"][0]["project"],
        "developer-portal"
    );
    rt.update(|s, _| {
        s.filters.page = 1;
        s.filters.as_of = None;
        s.refresh();
    });
    for (provider, count) in [
        (Some("claude-code"), 6),
        (Some("codex"), 6),
        (Some("muse"), 5),
        (None, 7),
    ] {
        rt.update(|s, _| {
            s.filters.provider = provider.map(str::to_string);
            s.refresh();
        });
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
        let matching = rt.state.docs["attention"]["groups"]
            .as_array()
            .unwrap()
            .iter()
            .filter(|g| {
                g["session_ref"]
                    .as_str()
                    .is_some_and(|id| id.starts_with("preview-question-"))
            })
            .collect::<Vec<_>>();
        assert_eq!(matching.len(), (count - 5) as usize);
        if let Some(id) = provider {
            assert!(matching.iter().all(|g| g["provider"] == id));
        }
        assert_eq!(rt.state.docs["attention"]["total_items"], count);
        assert_eq!(conversation::decision_badge(&rt.state), Some(7));
        assert_eq!(
            rt.presented("open-preview-question-1").is_some()
                || rt.presented("open-preview-question-2").is_some(),
            provider != Some("muse")
        );
    }
    press(&mut rt, "inbox-block");
    assert_eq!(conversation::decision_badge(&rt.state), Some(6));
    assert_eq!(rt.state.docs["attention"]["total_items"], 6);
    press(&mut rt, "nav-Workspace");
    for i in 3..6 {
        rt.update(|s, tx| {
            crate::poll(s, i as f64, tx);
        });
        rt.frame(0.);
    }
    assert_eq!(rt.state.workspace.draft.provider(), "codex");
    assert!(rt.presented("turn-log").is_some());
    assert!(rt.presented("rule-question").is_none());
    assert!(rt.presented("rule-blocked").is_none());
    press(&mut rt, "turn-chat-0");
    assert!(rt.presented("rule-question").is_some());
    press(&mut rt, "turn-stop");
    assert_eq!(conversation::decision_badge(&rt.state), Some(5));
    assert!(rt.state.reader.is_none());
}

#[test]
#[ignore = "requires recorded simulator answers"]
fn saved_simulator_answers_move_once_and_leave_unlisted_questions_counted() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let s = crate::fixtures::simulator(&root).unwrap();
    let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    press(&mut rt, "nav-Decisions");
    assert!(rt.presented("decision-settings").is_some());
    let group = rt.state.docs["attention"]["groups"][0].clone();
    let item = &group["items"][0];
    assert_eq!(group["item_count"], 2);
    assert_eq!(rt.state.docs["attention"]["total_items"], 5);
    press(&mut rt, "inbox-allow");
    assert_eq!(conversation::decision_badge(&rt.state), Some(4));
    assert_eq!(rt.state.docs["attention"]["total_items"], 4);
    assert_eq!(rt.state.docs["attention_other"]["total_items"], 0);
    assert_eq!(
        rt.state.docs["attention"]["groups"][0]["remaining_items"],
        1
    );
    press(&mut rt, "history-tab-1");
    let answered = &rt.state.docs["attention"];
    assert_eq!(answered["total_items"], 1);
    assert_eq!(answered["groups"][0]["items"][0]["id"], item["id"]);
    assert_eq!(answered["groups"][0]["items"][0]["outcome"], "once");
    press(&mut rt, "history-tab-0");
    assert_eq!(rt.state.docs["attention"]["total_items"], 4);
    press(&mut rt, "inbox-block");
    assert_eq!(conversation::decision_badge(&rt.state), Some(3));
    assert_eq!(rt.state.docs["attention_other"]["total_items"], 1);
    press(&mut rt, "history-tab-1");
    assert_eq!(rt.state.docs["attention"]["total_items"], 2);
    press(&mut rt, "decision-attention-q-9e3779");
    press(&mut rt, "decision-open-attention-q-9e3779");
    assert_eq!(rt.state.nav.current(), crate::Section::Workspace);
    assert!(rt.presented("checks-goal").is_some());
    assert!(
        !rt.state.docs["session_detail"]["questions"]
            .as_array()
            .unwrap()
            .contains(item)
    );
    assert!(rt.state.reader.is_none());
}

#[test]
#[ignore = "requires saved simulator decisions and a matching session"]
fn saved_chat_can_only_answer_its_own_current_question() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let s = crate::fixtures::simulator(&root).unwrap();
    let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    press(&mut rt, "nav-Decisions");
    let item = rt.state.docs["attention"]["groups"][0]["items"][0].clone();
    let id = item["id"].as_str().unwrap();
    press(&mut rt, &format!("open-{id}"));
    assert!(rt.presented("checks-goal").is_some());
    assert_eq!(
        rt.state.filters.session.as_deref(),
        item["session_ref"].as_str()
    );
    press(&mut rt, &format!("inbox-block-{id}"));
    assert!(
        !rt.state.docs["session_detail"]["questions"]
            .as_array()
            .unwrap()
            .contains(&item)
    );
    assert_eq!(conversation::decision_badge(&rt.state), Some(4));
    press(&mut rt, "nav-Decisions");
    press(&mut rt, "history-tab-1");
    assert_eq!(
        rt.state.docs["attention"]["groups"][0]["items"][0]["outcome"],
        "decline"
    );
    assert!(rt.state.reader.is_none());
}

#[test]
#[ignore = "requires recorded simulator presence and settings"]
fn simulator_live_now_and_settings_open_without_losing_the_draft() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let s = crate::fixtures::simulator(&root).unwrap();
    let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    press(&mut rt, "new-chat");
    press(&mut rt, "new-chat-message");
    rt.ime(rune::Ime::Commit("Unsent".into()));
    rt.frame(0.);
    press(&mut rt, "live-now");
    assert!(rt.presented("live-peers").is_some());
    assert_eq!(toolbar(&rt.state).0, "Live now");
    assert!(rt.presented("new-chat-message").is_none());
    press(&mut rt, "workspace-back");
    assert!(rt.presented("live-peers").is_none());
    press(&mut rt, "new-chat");
    assert_eq!(rt.state.workspace.draft.text.text, "Unsent");
    press(&mut rt, "nav-Decisions");
    rt.update(|_, tx| tx.scroll_into_view("decision-settings"));
    rt.frame(0.);
    rt.settle_all();
    rt.frame(0.);
    press(&mut rt, "decision-settings");
    assert_eq!(rt.state.nav.current(), crate::Section::Settings);
    assert_eq!(rt.state.error, None);
    assert!(rt.state.reader.is_none());
}

#[test]
#[ignore = "requires captured session edit commands"]
fn simulator_session_edits_acknowledge_only_valid_current_drafts() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut rt = rune::Runtime::new(
        crate::fixtures::simulator(&root).unwrap(),
        crate::view,
        (960., 680.),
        rune::Env::new(false, 1.),
    );
    rt.frame(0.);
    for key in [
        "nav-Decisions",
        "inbox-allow",
        "history-tab-1",
        "decision-attention-q-9e3779",
        "decision-open-attention-q-9e3779",
    ] {
        press(&mut rt, key);
    }
    let before = rt.state.docs["session_detail"].clone();
    press(&mut rt, "chat-add-rule");
    assert_eq!(rt.presented("session-draft").unwrap().0[3], 64.);
    rt.ime(rune::Ime::Commit("one\ntwo\nthree\nfour".into()));
    rt.frame(0.);
    rt.settle_all();
    rt.frame(0.);
    let auto = rt.presented("session-draft").unwrap().0[3];
    assert!(auto >= 96., "four rows were clipped at {auto}");
    let (x, y) = rt.find("session-draft-grip").unwrap();
    rt.pointer_down(x, y);
    rt.pointer_move(x, y + 48.);
    rt.pointer_up(x, y + 48.);
    rt.frame(0.);
    rt.settle_all();
    rt.frame(0.);
    assert!(rt.presented("session-draft").unwrap().0[3] >= auto + 46.);
    press(&mut rt, "cancel-session-action");
    for (key, value) in [
        ("chat-edit-goal", "Review the approval queue"),
        ("chat-add-rule", "Keep the existing approval tests"),
        ("edit-rule-C-1", "Leave billing unchanged"),
        ("chat-protect", "docs/**\nREADME.md"),
    ] {
        press(&mut rt, key);
        press(&mut rt, "session-confirm");
        assert!(
            rt.presented("session-draft").is_some(),
            "empty or unchanged {key}"
        );
        assert_eq!(rt.presented("session-draft").unwrap().0[3], 64.);
        press(&mut rt, "session-draft");
        rt.key(KeyEvent {
            key: Key::Command('a'),
            mods: Default::default(),
        });
        rt.ime(rune::Ime::Commit(value.into()));
        rt.frame(0.);
        press(&mut rt, "session-confirm");
        assert!(rt.presented("session-draft").is_none(), "{key}");
        assert_eq!(rt.state.docs["session_detail"], before);
    }
    assert_eq!(
        rt.state.workspace.protection_saved.as_ref().map(|v| v.1),
        before["protection"]["revision"].as_u64()
    );
    press(&mut rt, "chat-protect");
    assert!(
        rt.presented("session-draft").is_none(),
        "a second change needs a fresh protection card"
    );
    press(&mut rt, "checks-timeline");
    press(&mut rt, "checks-goal");
    press(&mut rt, "chat-protect");
    assert!(rt.presented("session-draft").is_some());
    rt.ime(rune::Ime::Commit("../outside".into()));
    rt.frame(0.);
    press(&mut rt, "session-confirm");
    assert!(rt.presented("session-path-error").is_some());
    press(&mut rt, "cancel-session-action");
    let preset = before["protection"]["presets"][0]["id"].as_str().unwrap();
    press(&mut rt, &format!("unprotect-{preset}"));
    press(&mut rt, "chat-protect");
    assert!(rt.presented("session-draft").is_none());
    let key = format!("goal-rule-{}-0", before["session_ref"].as_str().unwrap());
    let generation = rt.state.generation;
    press(&mut rt, &format!("{key}-menu"));
    press(&mut rt, &format!("{key}-remove"));
    assert!(rt.state.generation > generation);
    press(&mut rt, "chat-actions-button");
    press(&mut rt, "session:release");
    press(&mut rt, "session-confirm");
    assert!(rt.presented("session-release").is_none());
    assert_eq!(rt.state.docs["session_detail"], before);
    assert!(rt.state.reader.is_none());
}

#[test]
#[ignore = "requires handoff recordings from the simulator"]
fn handoff_requires_a_distinct_recipient_and_opens_the_returned_receipt() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut rt = rune::Runtime::new(
        crate::fixtures::simulator(&root).unwrap(),
        crate::view,
        (960., 680.),
        rune::Env::new(false, 1.),
    );
    rt.frame(0.);
    for key in [
        "nav-Decisions",
        "inbox-allow",
        "history-tab-1",
        "decision-attention-q-9e3779",
        "decision-open-attention-q-9e3779",
        "chat-actions-button",
        "session:handoff",
    ] {
        press(&mut rt, key);
    }
    press(&mut rt, "session-confirm");
    assert!(rt.presented("handoff-result").is_none());
    press(&mut rt, "handoff-target-trigger");
    assert!(
        rt.presented("handoff-option-claude-code-openbox-01")
            .is_none()
    );
    assert!(
        rt.presented("handoff-option-codex-billing-api-02")
            .is_none()
    );
    press(&mut rt, "handoff-option-codex-openbox-07");
    press(&mut rt, "handoff-details");
    press(&mut rt, "session-confirm");
    assert!(rt.presented("handoff-result").is_some());
    assert!(rt.presented("cancel-session-action").is_none());
    press(&mut rt, "handoff-done");
    assert!(rt.presented("session-action-dialog").is_none());
    assert!(rt.state.reader.is_none());
}
