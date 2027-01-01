use super::*;
mod activity;
mod changes;
mod costs;
pub(crate) mod evidence;
mod rules_editor;
mod security_check;
mod session_edits;
mod timeline;
use rune::{Env, Runtime};

#[test]
fn shell_tracks_the_browser_sidebar_at_the_breakpoint() {
    for (width, expected) in [(900., 80.), (901., 224.), (960., 224.)] {
        let mut rt = Runtime::new(Desktop::default(), view, (width, 680.), Env::new(false, 1.));
        rt.frame(0.);
        assert_eq!(rt.presented("sidebar").unwrap().0[2], expected);
    }
}
#[test]
fn stale_result_cannot_replace_the_active_page() {
    let mut app = Desktop::default();
    app.go(Section::Workspace);
    let stale = app.generation;
    app.go(Section::Activity);
    app.accept(stale, Err("late error".into()));
    assert!(app.error.is_none());
}
#[test]
fn all_destinations_have_real_requests() {
    for section in navigation::ALL {
        let requests = data::queries(section, &Default::default());
        assert!(!requests.is_empty());
        for q in requests {
            let cmd = rune_argv::validate(&q.args).unwrap();
            assert!(!cmd.mutating);
            rune_argv::validate_input(&cmd, q.input.as_deref()).unwrap();
        }
    }
}

#[test]
fn costs_do_not_claim_zero_for_unknown_pricing() {
    let doc: serde_json::Value = serde_json::from_str(include_str!(
        "../../desktop/src/cli/testdata/finops-summary.json"
    ))
    .unwrap();
    assert_eq!(pages::cost(&doc["data"]["coding"]), "—");
    assert_eq!(
        pages::cost(&serde_json::json!({"priced_units":1,"estimated_usd_nanos":9999999})),
        "<$0.01"
    );
    assert_eq!(
        pages::cost(&serde_json::json!({"priced_units":1,"estimated_usd_nanos":1005000000})),
        "$1.01"
    );
}
#[test]
fn every_read_passes_the_shipping_validator_with_selected_filters() {
    use data::Filters;
    for section in [Section::Activity, Section::Decisions, Section::Workspace] {
        for provider in ["claude-code", "codex", "muse"] {
            let f = Filters {
                resolved: true,
                week: true,
                provider: Some(provider.into()),
                search: "local text".into(),
                ..Default::default()
            };
            for q in data::queries(section, &f) {
                assert!(!q.args.iter().any(|a| a.contains("local text")));
                let cmd = rune_argv::validate(&q.args).unwrap();
                rune_argv::validate_input(&cmd, q.input.as_deref()).unwrap();
            }
        }
    }
}

#[test]
fn tray_restarts_take_priority_and_counts_do_not_invent_a_zero() {
    let mut doc: serde_json::Value = serde_json::from_str(include_str!(
        "../../desktop/src/cli/__fixtures__/status__pending.json.golden"
    ))
    .unwrap();
    assert_eq!(tray::health(&doc), ("Checks on".into(), false));
    doc["tools"][0]["hooks_state"] = serde_json::json!("pending");
    assert_eq!(
        tray::health(&doc),
        ("Claude Code needs a restart".into(), true)
    );
    assert_eq!(tray::waiting(None), None);
    assert_eq!(tray::waiting(Some(0)), None);
    assert_eq!(tray::waiting(Some(1)).unwrap(), "1 decision waiting");
    assert_eq!(tray::waiting(Some(34)).unwrap(), "34 decisions waiting");
}

// Invoked in a fresh process per image. The application's real entry point has no fixture mode.
#[test]
#[ignore = "requires exported browser fixtures and an output file"]
fn fixture_snapshot() {
    let path = std::env::var("RUNE_DOCUMENTS").unwrap();
    let source: std::collections::BTreeMap<String, serde_json::Value> =
        serde_json::from_slice(&std::fs::read(&path).unwrap()).unwrap();
    let case = std::env::var("RUNE_CASE").unwrap();
    let name = std::env::var("RUNE_SECTION").unwrap();
    let section = navigation::ALL
        .into_iter()
        .find(|s| s.label() == name)
        .unwrap();
    let mut state = Desktop::default();
    state.windows = case == "windows";
    state.team_suggestions = true;
    state.machine.fixture_now = Some(
        chrono::DateTime::parse_from_rfc3339("2026-12-24T09:00:00+07:00")
            .unwrap()
            .timestamp_millis(),
    );
    state.nav.go(section);
    if case == "collapsed" {
        state.nav.toggle_rail()
    }
    if case == "expanded" {
        state.nav.toggle_rail();
        state.nav.toggle_rail()
    }
    state.filters.period = 1;
    state.in_setup = matches!(case.as_str(), "setup" | "signed-out");
    if case.ends_with("-recovery") {
        // The browser bridge reports available history before Connect agents.
        state.scope = startup::decide(
            source.get("setup"),
            startup::Evidence {
                backup: startup::Backup::Restored,
                uninstall_pending: Some(false),
                setup_pending: Some(false),
                ..Default::default()
            },
        );
        assert_eq!(state.scope, startup::Route::Restored);
    }
    if let Some(failure) = source.get("failure") {
        state.error = Some(failure["code"].as_str().unwrap().to_owned())
    }
    for key in [
        "status",
        "sessions",
        "waiting",
        "on_track",
        "attention",
        "activity",
        "summary",
        "items",
        "config",
        "rules",
        "resources",
        "storage",
        "vault",
        "safety",
        "setup",
        "options",
        "review",
        "schema",
        "hooks",
        "rule_review",
        "today",
        "attention_other",
    ] {
        if let Some(doc) = source.get(key) {
            assert!(
                matches!(key, "setup" | "options") || data::valid(key, doc),
                "Unexpected browser contract for {key}"
            );
            state.docs.insert(key, doc.clone());
        }
    }
    if matches!(section, Section::Activity | Section::Rules)
        && let Some(all) = source.get("all_sessions")
    {
        state.docs.insert("sessions", all.clone());
    }
    if let Some(reviews) = source.get("storage_reviews") {
        state.docs.insert("storage_reviews", reviews.clone());
    }
    if let Some(inspections) = source.get("inspections") {
        state.docs.insert("inspections", inspections.clone());
    }
    if let Some(commits) = source.get("commits") {
        state.docs.insert("commits", commits.clone());
    }
    if let Some(status) = source.get("status") {
        state.status = status.clone()
    }
    state.badge = source
        .get("attention")
        .and_then(|d| d["total_items"].as_u64());
    if section == Section::Rules {
        crate::rules::loaded(&mut state)
    }
    // Navigate through actual handlers before the renderer takes the snapshot.
    let chat;
    let mut codex_taps = Vec::new();
    let taps: &[&str] = match case.split('-').next().unwrap() {
        name if name.starts_with("Evidence") => {
            state = evidence::render(
                std::path::Path::new(&path).parent().unwrap(),
                &case,
                std::env::var("RUNE_THEME").unwrap() == "dark",
            );
            &[]
        }
        name if name.starts_with("Changes") => {
            let dark = std::env::var("RUNE_THEME").unwrap() == "dark";
            let root = std::path::Path::new(&path).parent().unwrap();
            state = changes::render(root, state, &case, dark);
            &[]
        }
        // Plain "Costs" is the page as exported, without a journey.
        name if name.starts_with("Costs") && name != "Costs" => {
            state = costs::render(
                std::path::Path::new(&path).parent().unwrap(),
                &case,
                std::env::var("RUNE_THEME").unwrap() == "dark",
            );
            &[]
        }
        name if name.starts_with("Timeline") => {
            state = timeline::render(
                std::path::Path::new(&path).parent().unwrap(),
                &case,
                std::env::var("RUNE_THEME").unwrap() == "dark",
            );
            &[]
        }
        name if name.starts_with("Activity") && name != "Activity" => {
            state = activity::render(
                std::path::Path::new(&path).parent().unwrap(),
                &case,
                std::env::var("RUNE_THEME").unwrap() == "dark",
            );
            &[]
        }
        name if name.starts_with("RulesEditor") => {
            state = rules_editor::render(
                std::path::Path::new(&path).parent().unwrap(),
                &case,
                std::env::var("RUNE_THEME").unwrap() == "dark",
            );
            &[]
        }
        name if name.starts_with("Security") => {
            state = security_check::render(
                std::path::Path::new(&path).parent().unwrap(),
                &case,
                std::env::var("RUNE_THEME").unwrap() == "dark",
            );
            &[]
        }
        name if name.starts_with("AgentSetup") => {
            state = setup::journeys::agents(
                std::path::Path::new(&path).parent().unwrap(),
                &case,
                std::env::var("RUNE_THEME").unwrap() == "dark",
            );
            &[]
        }
        name if name.starts_with("Onboarding") => {
            state = setup::journeys::render(
                std::path::Path::new(&path).parent().unwrap(),
                &case,
                std::env::var("RUNE_THEME").unwrap() == "dark",
            );
            &[]
        }
        name if name.starts_with("Session")
            || name.starts_with("Handoff")
            || name.starts_with("RuleStatus") =>
        {
            state = session_edits::render(
                std::path::Path::new(&path).parent().unwrap(),
                &case,
                std::env::var("RUNE_THEME").unwrap() == "dark",
            );
            &[]
        }
        "ReferenceStart" | "ReferenceReply" | "ReferenceError" | "ReferenceLiteral"
        | "ReferenceEdited" => {
            state = fixtures::open(std::path::Path::new(&path).parent().unwrap()).unwrap();
            state.go(Section::Workspace);
            match case.split('-').next().unwrap() {
                "ReferenceStart" => &["new-chat"],
                "ReferenceReply" => &["new-chat", "draft-send"],
                "ReferenceError" => &["new-chat", "draft-send", "draft-preview-reference"],
                "ReferenceLiteral" => &[
                    "new-chat",
                    "draft-send",
                    "draft-preview-reference",
                    "draft-literal-references",
                ],
                _ => &[
                    "new-chat",
                    "draft-send",
                    "draft-preview-reference",
                    "draft-literal-references",
                    "new-chat-message",
                ],
            }
        }
        "SavedWaiting" | "SavedAllowed" | "SavedAnswered" | "SavedExpanded" | "SavedChat" => {
            state = fixtures::simulator(std::path::Path::new(&path).parent().unwrap()).unwrap();
            match case.split('-').next().unwrap() {
                "SavedWaiting" => &["nav-Decisions"],
                "SavedAllowed" => &["nav-Decisions", "inbox-allow"],
                "SavedAnswered" => &["nav-Decisions", "inbox-allow", "history-tab-1"],
                "SavedExpanded" => &[
                    "nav-Decisions",
                    "inbox-allow",
                    "history-tab-1",
                    "decision-attention-q-9e3779",
                ],
                _ => &[
                    "nav-Decisions",
                    "inbox-allow",
                    "history-tab-1",
                    "decision-attention-q-9e3779",
                    "decision-open-attention-q-9e3779",
                ],
            }
        }
        "RuleInbox" | "RuleInboxBlocked" | "RuleInboxChat" | "RuleChecks"
        | "RuleChecksTimeline" | "RuleChecksChanges" => {
            state = fixtures::simulator(std::path::Path::new(&path).parent().unwrap()).unwrap();
            match case.split('-').next().unwrap() {
                "RuleInbox" => &["new-chat", "draft-send", "nav-Decisions"],
                "RuleInboxBlocked" => &["new-chat", "draft-send", "nav-Decisions", "inbox-block"],
                "RuleInboxChat" => &[
                    "new-chat",
                    "draft-send",
                    "nav-Decisions",
                    "inbox-block",
                    "nav-Workspace",
                ],
                "RuleChecks" => &["new-chat", "draft-send", "chat-checks"],
                "RuleChecksTimeline" => &[
                    "new-chat",
                    "draft-send",
                    "chat-checks",
                    "check-view-Timeline",
                ],
                _ => &[
                    "new-chat",
                    "draft-send",
                    "chat-checks",
                    "check-view-Changes made",
                ],
            }
        }
        "RuleWaiting" | "RuleBlocked" | "RuleAllowed" | "LiveNow" => {
            state = fixtures::simulator(std::path::Path::new(&path).parent().unwrap()).unwrap();
            match case.split('-').next().unwrap() {
                "LiveNow" => &["live-now"],
                "RuleWaiting" => &["new-chat", "draft-send"],
                "RuleBlocked" => &["new-chat", "draft-send", "rule-block"],
                _ => &[
                    "new-chat",
                    "draft-send",
                    "rule-block",
                    "draft-send",
                    "rule-allow",
                ],
            }
        }
        "PasteWorkspace" => &["new-chat", "new-chat-message"],
        "PasteFeedback" => {
            state = fixtures::simulator(std::path::Path::new(&path).parent().unwrap()).unwrap();
            &["nav-feedback", "feedback-message"]
        }
        "Feedback" => {
            state = fixtures::simulator(std::path::Path::new(&path).parent().unwrap()).unwrap();
            &["nav-feedback"]
        }
        "Receipts" => {
            state = fixtures::simulator(std::path::Path::new(&path).parent().unwrap()).unwrap();
            chat = format!(
                "chat-false-{}",
                state.docs["sessions"]["sessions"][0]["session_ref"]
                    .as_str()
                    .unwrap()
            );
            &[
                chat.as_str(),
                "chat-checks",
                "check-view-Changes made",
                "open-changes",
            ]
        }
        "Chat" | "ChatMenu" | "Checks" => {
            state = fixtures::open(std::path::Path::new(&path).parent().unwrap()).unwrap();
            state.go(Section::Workspace);
            chat = format!(
                "chat-false-{}",
                state.docs["sessions"]["sessions"][0]["session_ref"]
                    .as_str()
                    .unwrap()
            );
            if case.starts_with("Checks-") {
                &[chat.as_str(), "chat-checks"]
            } else if case.starts_with("ChatMenu-") {
                &[chat.as_str(), "chat-more-trigger"]
            } else {
                &[chat.as_str()]
            }
        }
        "CodexSkills" | "CodexPermission" | "CodexDeclined" => {
            state = fixtures::open(std::path::Path::new(&path).parent().unwrap()).unwrap();
            state.go(Section::Workspace);
            codex_taps.extend([
                "new-chat",
                "draft-send",
                "turn-allow",
                "draft-send",
                "turn-stop",
                "new-chat",
                "draft-agent-trigger",
                "choose-codex",
                "draft-send",
                "turn-reload",
                "new-chat-message",
            ]);
            if !case.starts_with("CodexSkills-") {
                codex_taps.extend(["chat-command-review", "draft-send"]);
            }
            if case.starts_with("CodexDeclined-") {
                codex_taps.push("turn-decline");
            }
            &codex_taps
        }
        "ScrollAway" | "ScrollLatest" => {
            state = fixtures::open(std::path::Path::new(&path).parent().unwrap()).unwrap();
            state.go(Section::Workspace);
            chat = format!(
                "chat-true-{}",
                state.docs["sessions"]["sessions"][0]["session_ref"]
                    .as_str()
                    .unwrap()
            );
            if case.starts_with("ScrollAway-") {
                &[
                    "new-chat",
                    "draft-send",
                    "turn-allow",
                    chat.as_str(),
                    "turn-chat-0",
                ]
            } else {
                &[
                    "new-chat",
                    "draft-send",
                    "turn-allow",
                    chat.as_str(),
                    "turn-chat-0",
                    "turn-latest",
                ]
            }
        }
        "TurnPermission" | "TurnComplete" | "TurnFollowUp" | "TurnStopped" => {
            state = fixtures::open(std::path::Path::new(&path).parent().unwrap()).unwrap();
            state.go(Section::Workspace);
            match case.split('-').next().unwrap() {
                "TurnPermission" => &["new-chat", "draft-send"],
                "TurnComplete" => &["new-chat", "draft-send", "turn-allow"],
                "TurnFollowUp" => &["new-chat", "draft-send", "turn-allow", "draft-send"],
                _ => &[
                    "new-chat",
                    "draft-send",
                    "turn-allow",
                    "draft-send",
                    "turn-stop",
                ],
            }
        }
        "Mode" => &["new-chat", "draft-mode-trigger"],
        "Image" => &["new-chat", "draft-attach"],
        "ImageExpanded" => &["new-chat", "draft-attach", "draft-review-0"],
        "Frames" => &["new-chat", "draft-attach", "draft-review-0", "draft-attach"],
        "NewChat" => &["new-chat"],
        "Help" => &["nav-Help"],
        "Directory" => &["nav-Help", "help-explore"],
        "Welcome" => &["nav-Help", "help-welcome"],
        "Team" => &["manage-plan"],
        "Connect" => &["manage-plan", "team-connect-intro"],
        "MissingName" => &["manage-plan", "team-connect-intro", "team-connect"],
        "Privacy" => &["settings-Privacy", "what-is-sent"],
        // Only the simulator keeps settings for every agent.
        tab @ ("ScreenClaude" | "ScreenCodex" | "ScreenSafety") => {
            state = fixtures::simulator(std::path::Path::new(&path).parent().unwrap()).unwrap();
            state.go(Section::Settings);
            match tab {
                "ScreenClaude" => &["settings-Claude Code"],
                "ScreenCodex" => &["settings-Codex"],
                _ => &["settings-Safety checks"],
            }
        }
        "ScreenCounted" => &["settings-Privacy", "what-is-counted"],
        "ScreenUnsaved" => &["team-suggestions"],
        "ScreenLeave" => &["team-suggestions", "settings-Privacy"],
        "ScreenTask" => {
            state = fixtures::simulator(std::path::Path::new(&path).parent().unwrap()).unwrap();
            chat = format!(
                "chat-false-{}",
                state.docs["sessions"]["sessions"][0]["session_ref"]
                    .as_str()
                    .unwrap()
            );
            &[
                chat.as_str(),
                "chat-checks",
                "check-view-Changes made",
                "open-changes",
                "session-task",
            ]
        }
        _ => &[],
    };
    if !taps.is_empty() {
        let mut rt = Runtime::new(
            state,
            view,
            (960., 680.),
            Env::new(std::env::var("RUNE_THEME").unwrap() == "dark", 1.),
        );
        rt.frame(0.);
        let mut attached = false;
        let mut tick = 0.;
        let mut sent = 0;
        for key in taps {
            if *key == "draft-send" && !case.starts_with("Reference") {
                let (x, y) = rt.find("new-chat-message").unwrap();
                rt.pointer_down(x, y);
                rt.pointer_up(x, y);
                rt.frame(0.);
                rt.ime(rune::Ime::Commit(
                    match sent {
                        _ if case.starts_with("Rule") => "Review the protected README",
                        0 => "Fix the README",
                        1 => "Explain the setup",
                        2 => "Read README",
                        _ => "fix the README",
                    }
                    .into(),
                ));
                rt.frame(0.);
            }
            if *key == "team-connect-intro" {
                rt.update(|_, tx| tx.scroll_into_view(*key));
                rt.frame(0.);
                rt.settle_all();
                rt.frame(0.);
            }
            // A task's own row is named after its recorded id.
            let row = (*key == "session-task").then(|| {
                let items = &rt.state.docs["session_items"]["data"]["items"];
                format!("session-task-{}", items[0]["id"].as_str().unwrap())
            });
            let key = &row.as_deref().unwrap_or(key);
            let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            rt.frame(1. / 60.);
            rt.settle_all();
            rt.frame(0.);
            if matches!(*key, "new-chat-message" | "feedback-message") && case.starts_with("Paste")
            {
                let image = rune::ClipboardImage::from_png(
                    include_bytes!("../../desktop/src-tauri/icons/128x128.png").as_slice(),
                )
                .unwrap();
                rt.paste_content(
                    rune::ClipboardContent::new("Review this screenshot").with_image(image),
                );
                rt.frame(0.);
                let deadline = std::time::Instant::now() + std::time::Duration::from_secs(10);
                loop {
                    let mut done = false;
                    rt.update(|s, tx| {
                        done = if *key == "feedback-message" {
                            feedback::poll(s, tx)
                        } else {
                            workspace::poll_attachments(s, tx)
                        }
                    });
                    if done {
                        break;
                    }
                    assert!(std::time::Instant::now() < deadline);
                    std::thread::sleep(std::time::Duration::from_millis(5));
                }
                rt.frame(0.);
                rt.settle_all();
                rt.frame(0.);
            }
            if case.starts_with("Reference") && matches!(*key, "new-chat" | "new-chat-message") {
                if *key == "new-chat-message" {
                    rt.key(rune::KeyEvent {
                        key: rune::Key::End,
                        mods: Default::default(),
                    });
                    rt.frame(0.);
                }
                rt.ime(rune::Ime::Commit(
                    if *key == "new-chat" {
                        "Check @README.md:1-2"
                    } else {
                        " again"
                    }
                    .into(),
                ));
                rt.frame(0.);
                rt.settle_all();
                rt.frame(0.);
            }
            if *key == "new-chat-message" && case.starts_with("Codex") {
                rt.ime(rune::Ime::Commit("$re".into()));
                rt.frame(0.);
            }
            if matches!(
                *key,
                "draft-send"
                    | "turn-allow"
                    | "turn-stop"
                    | "turn-decline"
                    | "rule-allow"
                    | "rule-block"
                    | "inbox-block"
            ) {
                let steps = match *key {
                    "draft-send" => {
                        sent += 1;
                        if sent == 2 { 1 } else { 8 }
                    }
                    "turn-allow" => 3,
                    "turn-decline" | "rule-allow" | "rule-block" | "inbox-block" => 2,
                    _ => 1,
                };
                for _ in 0..steps {
                    tick += 1.;
                    rt.update(|s, tx| {
                        crate::poll(s, tick, tx);
                    });
                    rt.frame(0.);
                }
                rt.settle_all();
                rt.frame(0.);
            }
            if case.starts_with("Scroll") && *key == "turn-allow" {
                let [x, y, _, _] = rt.presented("turn-log").unwrap().0;
                rt.wheel(x + 40., y + 50., 10000.);
                rt.frame(1. / 60.);
                rt.frame(1. / 60.);
                assert!(rt.presented("turn-latest").is_some());
            }
            if *key == "draft-attach" {
                let file = if attached {
                    rune_media::video::enable_playback();
                    std::path::PathBuf::from(std::env::var_os("RUNE_RGBW_VIDEO").unwrap())
                } else {
                    std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
                        .join("../desktop/src-tauri/icons/128x128.png")
                };
                rt.resolve_file_dialog_files(Some(vec![file])).unwrap();
                rt.frame(0.);
                let deadline = std::time::Instant::now() + std::time::Duration::from_secs(45);
                loop {
                    let mut done = false;
                    rt.update(|s, tx| done = workspace::poll_attachments(s, tx));
                    if done && !rt.state.workspace.preparing_attachments() {
                        break;
                    }
                    assert!(std::time::Instant::now() < deadline);
                    std::thread::sleep(std::time::Duration::from_millis(10));
                }
                rt.frame(0.);
                rt.settle_all();
                rt.frame(0.);
                attached = true;
            }
        }
        let presented = match taps.last().copied() {
            Some("inbox-allow") => "decision-notice",
            Some("history-tab-1") => "decision-attention-q-9e3779",
            Some("decision-attention-q-9e3779") => "decision-open-attention-q-9e3779",
            Some("decision-open-attention-q-9e3779") => "checks-goal",
            Some("nav-Decisions") => "inbox-block",
            Some("inbox-block") => "history-panel",
            Some("nav-Workspace") => "turn-log",
            Some("chat-checks") if case.starts_with("RuleChecks") => "linked-rules",
            Some("check-view-Timeline") => "linked-timeline",
            Some("check-view-Changes made") => "linked-cost",
            Some("live-now") => "live-peers",
            Some("draft-send") if case.starts_with("Rule") => "rule-question",
            Some("rule-block") => "rule-blocked",
            Some("rule-allow") => "rule-allowed",
            Some("feedback-message") => "remove-image-0",
            Some("new-chat-message") if case.starts_with("Paste") => "draft-thumbnail-0",
            Some("new-chat-message") if case.starts_with("Reference") => "draft-preview-reference",
            Some("draft-send") if case.starts_with("Reference") => "draft-preview-reference",
            Some("draft-preview-reference" | "draft-literal-references") => {
                "draft-attachment-error"
            }
            Some("new-chat-message") => "chat-command-review",
            Some("turn-chat-0") => "turn-latest",
            Some("turn-latest") => "turn-patch",
            Some("turn-decline") => "turn-reload",
            Some("draft-send") if case.starts_with("CodexPermission-") => "turn-allow",
            Some("draft-send") if case.starts_with("TurnPermission-") => "turn-allow",
            Some("draft-send") => "turn-stop",
            Some("turn-allow") => "turn-patch",
            Some("turn-stop") => "turn-stopped",
            Some("draft-mode-trigger") => "draft-mode-explanation",
            Some("draft-attach") if case.starts_with("Frames-") => "select-frame-90",
            Some("draft-attach") => "draft-thumbnail-0",
            Some("draft-review-0") => "draft-image-0",
            Some(key) if key.starts_with("chat-false-") => "recorded-timeline",
            Some("nav-feedback") => "feedback-dialog",
            Some("open-changes") => "receipt-metrics",
            Some("chat-checks") => "checks-refresh",
            Some("chat-more-trigger") => "chat-favorite",
            Some("nav-Help") => "help-menu",
            Some("help-explore") => "feature-directory",
            Some("help-welcome") => "show-around",
            Some("manage-plan") => "team-benefits",
            Some("team-connect-intro") => "team-organization",
            Some("team-connect") => "team-name-error",
            Some("what-is-sent") => "sent-model",
            Some("what-is-counted") => "settings-info-done",
            Some("team-suggestions") => "save-settings",
            Some("settings-Privacy") => "settings-leave-dialog",
            Some(key) if key.starts_with("settings-") => "settings-page",
            Some("session-task") => "receipt-timeline",
            _ => "new-chat-message",
        };
        assert!(rt.presented(presented).is_some(), "{case}");
        state = std::mem::take(&mut rt.state);
    }
    let args = vec![
        "--theme".into(),
        std::env::var("RUNE_THEME").unwrap(),
        "--snap".into(),
        std::env::var("RUNE_PNG").unwrap(),
        "--scale".into(),
        "1".into(),
        "--size".into(),
        std::env::var("RUNE_SIZE").unwrap(),
        "--settle".into(),
    ];
    App::new(spec())
        .font_smoothing(measured_smoothing())
        .args(args)
        .init(move || state)
        .try_run()
        .unwrap();
}

#[test]
fn setup_holds_navigation_and_resumes_previous_section() {
    let mut s = Desktop::default();
    s.go(Section::Agents);
    s.enter_setup();
    s.go(Section::Rules);
    assert_eq!(s.nav.current(), Section::Agents);
    s.exit_setup();
    assert!(!s.in_setup);
    assert_eq!(s.nav.current(), Section::Agents);
}
#[test]
fn missing_history_is_not_an_empty_history() {
    assert!(!data::valid(
        "attention",
        &serde_json::json!({"schema_version":1})
    ));
    assert!(!data::valid(
        "sessions",
        &serde_json::json!({"schema_version":1,"sessions":{}})
    ));
    assert!(!data::valid(
        "summary",
        &serde_json::json!({"schema_version":1,"kind":"items","data":{}})
    ));
}

#[test]
fn a_profile_change_cannot_apply_to_a_fixture() {
    let mut app = Desktop::default();
    app.toggle_rail();
    app.set_dark(Some(true));
    assert!(app.nav.rail_chosen());
    assert_eq!(app.dark, Some(true));
    assert!(app.preference_error.is_none());
}
#[test]
fn a_missing_status_does_not_hide_the_entire_settings_tab_bar() {
    let mut app = Desktop::default();
    app.nav.go(Section::Storage);
    app.status = serde_json::from_str(include_str!(
        "../../desktop/src/cli/__fixtures__/status__observed.json.golden"
    ))
    .unwrap();
    let mut rt = Runtime::new(app, view, (960., 680.), Env::new(false, 1.));
    rt.frame(0.);
    let tree = rt.elements();
    assert!(
        tree.iter()
            .any(|e| e.label.as_deref() == Some("Claude Code"))
    );
    assert_eq!(rt.presented("settings-tabs").unwrap().0[3], 36.);
}

#[test]
fn pointer_navigation_opens_workspace_and_preserves_selection_when_collapsing() {
    let mut rt = Runtime::new(Desktop::default(), view, (960., 680.), Env::new(false, 1.));
    rt.frame(0.);
    for key in [
        "nav-Workspace",
        "rail",
        "rail",
        "nav-Settings",
        "nav-Overview",
    ] {
        let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
        if key == "rail" {
            assert_eq!(rt.state.nav.current(), Section::Workspace)
        } else {
            assert_eq!(
                rt.state.nav.current().label(),
                key.strip_prefix("nav-").unwrap()
            )
        }
    }
    assert!(!rt.state.nav.rail_chosen());
}

#[test]
fn app_text_uses_the_browser_antialiasing_contract() {
    assert!(
        include_str!("../../desktop/src/styles/theme.css")
            .contains("-webkit-font-smoothing: antialiased;")
    );
    if cfg!(target_os = "macos") {
        assert_eq!(font_smoothing(), rune::FontSmoothing::Off);
    }
}

#[test]
fn overview_metrics_follow_container_breakpoints() {
    for (width, expected) in [
        (899., 2),
        (900., 2),
        (960., 2),
        (1099., 2),
        (1100., 4),
        (1440., 4),
    ] {
        let mut s = Desktop::default();
        s.docs.insert(
            "sessions",
            serde_json::json!({"sessions":[{"session_ref":"one"}]}),
        );
        let mut rt = Runtime::new(s, view, (width, 680.), Env::new(false, 1.));
        rt.frame(0.);
        let bounds = |key| rt.presented(key).unwrap().0;
        assert_eq!(bounds("Active chats")[1], bounds("Blocked today")[1]);
        assert_eq!(
            bounds("Active chats")[3],
            if width < 900. { 88. } else { 82. }
        );
        assert_eq!(
            bounds("Active chats")[1] == bounds("Cost this week")[1],
            expected == 4
        );
    }
}

#[test]
fn costs_use_real_input_filters_and_keep_search_off_argv() {
    let filters = Filters {
        period: 3,
        cost_start: Some("2026-12-21".into()),
        cost_end: Some("2026-12-24".into()),
        cost_type: "feature".into(),
        cost_model: "test".into(),
        cost_project: "p".into(),
        cost_group: "provider".into(),
        cost_size: 25,
        page: 3,
        search: "  Invoice  ".into(),
        provider: Some("codex".into()),
        cost_item: Some("work-one".into()),
        ..Default::default()
    };
    let q = data::queries(Section::Costs, &filters);
    let input = |idx: usize| {
        serde_json::from_str::<serde_json::Value>(q[idx].input.as_deref().unwrap()).unwrap()
    };
    assert_eq!(input(0)["group_by"], "provider");
    assert_eq!(input(0)["work_type"], "feature");
    assert_eq!(input(0)["provider"], "codex");
    assert_eq!(input(1)["offset"], 50);
    assert_eq!(input(1)["text"], "invoice");
    assert!(input(0).get("text").is_none());
    assert!(
        q.iter()
            .all(|q| q.args.iter().all(|a| !a.contains("Invoice")))
    );
    assert_eq!(q.last().unwrap().name, "receipt");
    for query in q {
        let validated = rune_argv::validate(&query.args).unwrap();
        rune_argv::validate_input(&validated, query.input.as_deref()).unwrap();
    }
}

#[test]
fn rule_reads_respect_organization_scope_even_if_no_provider_is_available() {
    use serde_json::json;
    let path = "/workspace/project with spaces";
    let managed = json!({"mode":"cloud","tools":[{"provider":"muse","installed":true}]});
    let q = data::rule_reads(&managed, path, None).unwrap();
    assert_eq!(
        q[0].args,
        ["rules", "show", "--provider", "muse", "--repo", path]
    );
    assert!(data::rule_reads(&json!({"mode":"cloud","tools":[]}), path, None).is_err());
    let q = data::rule_reads(&json!({"mode":"standalone"}), path, None).unwrap();
    assert_eq!(q[0].args, ["rules", "show", "--local", "--repo", path]);
}

#[test]
fn card_and_callout_geometry_matches_the_960_point_browser_content() {
    let mut state = Desktop::default();
    state.badge = Some(34);
    state.docs.insert(
        "summary",
        serde_json::from_str(include_str!(
            "../../desktop/src/cli/testdata/finops-summary.json"
        ))
        .unwrap(),
    );
    let mut rt = Runtime::new(state, view, (960., 680.), Env::new(false, 1.));
    rt.frame(0.);
    for (id, rect) in [
        ("Active chats", [256., 77., 328., 82.]),
        ("Findings today", [256., 175., 328., 100.]),
        ("waiting-callout", [256., 299., 672., 66.]),
    ] {
        assert_eq!(rt.presented(id).expect(id).0, rect, "{id}");
    }
    assert_eq!(rt.presented("recent-chats").unwrap().0[1], 389.);
}

#[test]
fn compact_navigation_distinguishes_manual_and_responsive_rails() {
    for (width, manual, y) in [(900., false, 58.), (960., true, 94.)] {
        let mut s = Desktop::default();
        s.badge = Some(34);
        s.status = serde_json::from_str(include_str!(
            "../../desktop/src/cli/__fixtures__/status__observed.json.golden"
        ))
        .unwrap();
        if manual {
            s.toggle_rail()
        }
        let mut rt = Runtime::new(s, view, (width, 680.), Env::new(false, 1.));
        rt.frame(0.);
        assert_eq!(rt.presented("nav-Overview").unwrap().0, [8., y, 63., 32.]);
        assert_eq!(rt.presented("nav-Help").unwrap().0, [23.5, 604., 32., 32.]);
        assert!(
            rt.elements()
                .iter()
                .any(|e| e.label.as_deref() == Some("Decisions, 34"))
        );
        assert!(rt.presented("plan-button").is_some());
        assert_eq!(rt.presented("rail").is_some(), manual);
    }
}

#[test]
fn cost_receipt_and_outcome_are_bound_to_requested_task() {
    let f = Filters {
        cost_item: Some("work-one".to_owned()),
        ..Default::default()
    };
    let qs = data::queries(Section::Costs, &f);
    let outcome = qs.iter().find(|q| q.name == "outcome").unwrap();
    assert_eq!(
        outcome.args,
        ["finops", "outcome", "--work-item", "work-one"]
    );
    assert_eq!(
        serde_json::from_str::<serde_json::Value>(qs.last().unwrap().input.as_deref().unwrap())
            .unwrap()["work_item_id"],
        "work-one"
    );
}

#[test]
fn warning_surfaces_are_not_translucent_badges() {
    let dark = theme::Palette::new(true);
    assert_eq!(dark.warning_surface.hex(), "#451a03ff");
    assert_eq!(dark.sunken.hex(), "#1b293fff");
    assert_ne!(dark.warning_surface.hex(), dark.warning.bg.hex());
    assert_eq!(
        theme::Palette::new(false).warning_surface.hex(),
        "#fffbebff"
    );
}

#[test]
fn late_cost_work_cannot_replace_a_newer_task_page() {
    let mut s = Desktop::default();
    s.go(Section::Costs);
    let generation = s.generation;
    s.docs
        .insert("items", serde_json::json!({"data":{"sequence":4}}));
    s.accept_commits(generation, 4, 7);
    assert_eq!(s.docs["commits"], 7);
    s.refresh();
    s.docs
        .insert("items", serde_json::json!({"data":{"sequence":5}}));
    s.accept_commits(generation, 4, 9);
    s.accept_commits(s.generation, 4, 10);
    assert!(!s.docs.contains_key("commits"));
}
#[test]
fn stale_index_flags_are_visible_and_reloads_are_rate_limited() {
    let mut docs = Documents::new();
    docs.insert("sessions", serde_json::json!({"index":{"stale":true}}));
    assert!(data::stale(&docs));
    let mut gate = reader::RefreshGate::default();
    let now = std::time::Instant::now();
    let quick = std::time::Duration::ZERO;
    assert!(gate.due(now, quick));
    gate.finished(now);
    let after = |seconds| now + std::time::Duration::from_secs(seconds);
    assert!(!gate.due(after(9), quick));
    assert!(gate.due(after(10), quick));
    // A read of 14 seconds is not made to repeat itself without a rest.
    let slow = std::time::Duration::from_secs(14);
    assert!(!gate.due(after(41), slow) && gate.due(after(42), slow));
    docs.insert("sessions", serde_json::json!({"index":{"stale":"true"}}));
    assert!(!data::stale(&docs));
}

// Each mode is exercised by a separate headless renderer process. Production
// always uses the platform choice in main.rs.
fn measured_smoothing() -> rune::FontSmoothing {
    use rune::FontSmoothing::*;
    match std::env::var("RUNE_TEST_SMOOTHING").as_deref() {
        Err(std::env::VarError::NotPresent) => font_smoothing(),
        Ok("On") => On,
        Ok("Off") => Off,
        Ok("DirectWrite") => DirectWrite,
        Ok("Windfoil") => Windfoil,
        Ok("WindfoilChromium") => WindfoilChromium,
        Ok("Slug") => Slug,
        Ok("HintedGpu") => HintedGpu,
        Ok("Hinted") => Hinted,
        Ok("WindfoilRgb") => WindfoilRgb,
        Ok("ClearType") => ClearType,
        _ => panic!("unknown Rune font rasterizer"),
    }
}

#[test]
fn profile_scope_limits_before_runtime_dispatch() {
    use startup::Route;
    for route in [
        Route::Unknown,
        Route::Setup,
        Route::SetupRecovery,
        Route::Uninstall,
        Route::BackupRecovery,
    ] {
        let q = data::scoped(Section::Overview, &Filters::default(), route);
        assert!(q.is_empty());
    }
    let status = data::scoped(Section::Settings, &Filters::default(), Route::Restored);
    assert!(status.iter().all(|q| {
        !q.args
            .iter()
            .any(|a| a == "--provider" || a == "--checker-options")
    }));
    let rules = data::scoped(Section::Rules, &Filters::default(), Route::Restored);
    assert_eq!(
        rules.iter().map(|q| q.name).collect::<Vec<_>>(),
        ["status", "sessions", "safety"]
    );
}

fn observed(backup: &str) -> startup::Probe {
    let raw = serde_json::json!({"schema_version":1,"backup":backup,"setup_pending":false,"uninstall_pending":false});
    startup::Probe::parse(&serde_json::to_vec(&raw).unwrap()).unwrap()
}

#[test]
fn cold_start_checks_twice_and_discards_racing_restore() {
    use startup::Route;
    let result = guarded_read(
        Route::Unknown,
        || Ok(observed("recovery")),
        || panic!("discovery must not run"),
    );
    assert!(matches!(result, Err(Route::BackupRecovery)));
    let mut probes = [observed("clear"), observed("restored")].into_iter();
    let result = guarded_read(
        Route::Unknown,
        || Ok(probes.next().unwrap()),
        || Ok(Documents::new()),
    );
    assert!(matches!(result, Err(Route::Unknown)));
    let denied = guarded_read(
        Route::Restored,
        || Ok(observed("clear")),
        || panic!("archive vanished"),
    );
    assert!(matches!(denied, Err(Route::Unknown)));
    let denied = guarded_read(
        Route::Ready,
        || Err("failed".into()),
        || panic!("failed closed"),
    );
    assert!(matches!(denied, Err(Route::Unknown)));
}
#[test]
fn no_part_of_a_page_is_shown_once_the_profile_changed() {
    use runtime::guest::Standing;
    use startup::Route;
    let guest = |standing| {
        let mut probe = observed("clear");
        probe.standing = standing;
        probe
    };
    let doc = |name| Documents::from([(name, serde_json::json!({}))]);
    // The first document is confirmed. Before the second one may be shown the
    // Catalyst app starts an update, a restore begins, or it can't be told.
    for (after, route) in [
        (
            Ok(guest(Standing::Upgrading)),
            Route::Elsewhere(Standing::Upgrading),
        ),
        (Ok(guest(Standing::Owner)), Route::Unknown),
        (Ok(observed("recovery")), Route::BackupRecovery),
        (Err("failed".to_owned()), Route::Unknown),
    ] {
        let same = guest(Standing::Guest);
        let mut looks = [Ok(same), Ok(same), after].into_iter();
        let cancel = AtomicBool::new(false);
        let (shown, seen) = std::sync::mpsc::channel();
        let mut all = Vec::new();
        let result = recovery::guarded_parts(
            Route::Ready,
            || looks.next().unwrap(),
            &cancel,
            std::time::Duration::ZERO,
            move |part| {
                part(doc("first"));
                seen.recv().unwrap();
                part(doc("second"));
                Ok(doc("second"))
            },
            |docs| {
                all.extend(docs.into_keys());
                shown.send(()).unwrap();
            },
        );
        assert!(matches!(result, Err(found) if found == route), "{route:?}");
        assert_eq!(all, ["first"]);
        assert!(cancel.load(Ordering::Acquire), "{route:?}");
    }
    // Nothing is read at all where nothing may be.
    let denied = recovery::guarded_parts(
        Route::Ready,
        || Ok(guest(Standing::Unfinished)),
        &AtomicBool::new(false),
        std::time::Duration::ZERO,
        |_| panic!("the setup is not finished"),
        |_| panic!("nothing was read"),
    );
    assert!(matches!(
        denied,
        Err(Route::Elsewhere(Standing::Unfinished))
    ));
}

#[test]
fn an_answer_without_a_document_is_confirmed_too() {
    use startup::Route;
    let mut looks = [observed("clear"), observed("recovery")].into_iter();
    let result = recovery::guarded_parts(
        Route::Ready,
        || Ok(looks.next().unwrap()),
        &AtomicBool::new(false),
        std::time::Duration::ZERO,
        |_| Err("cli_failed".into()),
        |_| panic!("nothing was read"),
    );
    assert!(matches!(result, Err(Route::BackupRecovery)));
}

#[test]
fn stale_recovery_reports_do_not_replace_a_new_profile() {
    let mut s = Desktop::default();
    s.generation = 4;
    s.scope = startup::Route::Restored;
    s.badge = Some(12);
    s.status = serde_json::json!({"health":"ok"});
    s.last_scan = Some(serde_json::json!({}));
    s.block_profile(3, startup::Route::BackupRecovery);
    assert_eq!(s.badge, Some(12));
    s.block_profile(4, startup::Route::BackupRecovery);
    assert_eq!(s.scope, startup::Route::BackupRecovery);
    assert!(s.badge.is_none() && s.last_scan.is_none() && s.status.is_null());
    assert!(!s.loading && !s.in_setup);
}
#[test]
fn restored_discovery_keeps_the_resume_banner_and_restricted_scope() {
    let mut s = Desktop::default();
    let mut docs = Documents::new();
    docs.insert("setup",serde_json::json!({"schema_version":1,"recovery_required":false,"tools":[],"checker_options":[]}));
    s.accept_discovery(0, observed("restored"), Ok(docs));
    assert_eq!(s.scope, startup::Route::Restored);
    assert!(!s.in_setup);
    assert!(s.loading);
    s.accept(s.generation, Ok(Documents::new()));
    assert_eq!(s.docs["setup"]["setup_complete"], false);
    let mut malformed = Documents::new();
    malformed.insert(
        "setup",
        serde_json::json!({"schema_version":1,"tools":true}),
    );
    s.accept_discovery(s.generation, observed("clear"), Ok(malformed));
    assert_eq!(s.scope, startup::Route::Unknown);
}

#[test]
fn older_timeline_pages_bind_both_page_cursor_and_snapshot() {
    let id = format!("sref1_{}", "1".repeat(64));
    let mut f = Filters {
        session: Some(id.clone()),
        timeline_cursor: Some("lines_11_36".into()),
        ..Default::default()
    };
    assert_eq!(
        data::queries(Section::Workspace, &f)
            .last()
            .unwrap()
            .args
            .last()
            .unwrap(),
        "--from-end"
    );
    f.timeline_snapshot = Some("visual_snapshot".into());
    let queries = data::queries(Section::Workspace, &f);
    assert_eq!(
        queries.last().unwrap().args,
        [
            "timeline",
            "--session-ref",
            &id,
            "--snapshot",
            "visual_snapshot",
            "--cursor",
            "lines_11_36",
            "--page-size",
            "500"
        ]
    );
    // Without its length it is a read the Catalyst app may ask for too.
    f.short_pages = true;
    let queries = data::queries(Section::Workspace, &f);
    let read = rune_argv::validate(&queries.last().unwrap().args).unwrap();
    assert!(!read.mutating);
}

#[test]
fn blocked_startup_can_only_recheck_the_profile() {
    for scope in [
        startup::Route::BackupRecovery,
        startup::Route::Uninstall,
        startup::Route::SetupRecovery,
        startup::Route::Unknown,
    ] {
        let mut state = Desktop::default();
        state.block_profile(0, scope);
        let mut rt = Runtime::new(
            state,
            |s, _| crate::recovery::view(s, false, 960.),
            (960., 680.),
            Env::new(false, 1.),
        );
        rt.frame(0.);
        let (x, y) = rt.find("retry-discovery").unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        assert!(rt.state.loading);
        assert_eq!(rt.state.scope, startup::Route::Unknown);
        assert!(rt.state.docs.is_empty());
        rt.settle_all();
        rt.frame(0.);
        assert!(rt.presented("retry-discovery").is_none());
    }
}

#[test]
fn browser_dark_input_and_segment_surfaces_use_distinct_tokens() {
    let k = theme::kit(true);
    let p = theme::Palette::new(true);
    let fill = theme::control_fill(&k);
    assert!((fill.a - 0.15).abs() < 0.0001);
    assert_eq!(theme::control_fill(&theme::kit(false)).hex(), "#ffffffff");
    assert_eq!(theme::group_fill(&k, p).hex(), "#1b293fff");
    assert_eq!(
        theme::group_fill(&theme::kit(false), theme::Palette::new(false)).hex(),
        "#f6f8fcff"
    );
}

#[test]
fn file_shortcuts_open_rules_from_another_section() {
    for ch in ['n', 'o'] {
        let mut rt = Runtime::new(Desktop::default(), view, (960., 680.), Env::new(false, 1.));
        rt.on_key = Some(key);
        rt.frame(0.);
        rt.key(KeyEvent {
            key: Key::Command(ch),
            mods: Default::default(),
        });
        rt.frame(1. / 60.);
        assert_eq!(rt.state.nav.current(), Section::Rules);
        assert!(rt.state.loading);
        assert_eq!(rt.state.nav.take_command(), None);
    }
}

#[test]
fn shifted_refresh_does_not_discard_loaded_documents() {
    let mut rt = Runtime::new(Desktop::default(), view, (960., 680.), Env::new(false, 1.));
    rt.on_key = Some(key);
    rt.frame(0.);
    let mut event = KeyEvent {
        key: Key::Command('r'),
        mods: Default::default(),
    };
    event.mods.shift = true;
    rt.key(event);
    rt.frame(1. / 60.);
    assert_eq!(rt.state.generation, 0);
}

#[test]
fn about_version_follows_release_and_development_wording() {
    for (version, expected) in [
        ("", "Version unknown"),
        ("0.0.0-dev", "Development build"),
        (
            "0.0.0-dev.internal.9000000003+1a2b3c4d",
            "Development build, build 9000000003, commit 1a2b3c4d",
        ),
        ("0.0.0-dev+abcdef", "Development build, commit abcdef"),
        ("0.0.0-dev+g", "Version 0.0.0-dev+g"),
        ("1.4.0-rc.1", "Version 1.4.0-rc.1"),
    ] {
        assert_eq!(app_menu::version_line(version), expected)
    }
}

#[test]
#[ignore = "requires exported browser documents and a headless graphics adapter"]
fn fixture_application_menu_routes_through_the_running_window() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut s = fixtures::open(&root).unwrap();
    let dir = std::env::temp_dir().join(format!("rune-menu-{}", std::process::id()));
    std::fs::create_dir(&dir).unwrap();
    let script = dir.join("actions.json");
    let tree = dir.join("tree.json");
    std::fs::write(
        &script,
        r#"[
        {"t":0.25,"menu":"section:sessions"},
        {"t":0.50,"type":"click","key":"chat-list-toggle"},
        {"t":0.75,"menu":"find"},
        {"t":1.00,"type":"click","key":"chat-filter","wait_s":1},
        {"t":1.25,"menu":"about"},
        {"t":1.50,"type":"click","key":"about-close"},
        {"t":1.75,"menu":"tour:product"},
        {"t":2.00,"type":"click","key":"replay-close"},
        {"t":2.25,"menu":"new-rule"}
    ]"#,
    )
    .unwrap();
    let app = App::new(spec()).standard_menus().args(
        [
            "--script",
            script.to_str().unwrap(),
            "--tree",
            tree.to_str().unwrap(),
        ]
        .map(String::from),
    );
    let handle = app.handle();
    app.init(move || {
        app_menu::attach(&mut s, handle);
        s
    })
    .try_run()
    .unwrap();
    let dump: serde_json::Value = serde_json::from_slice(&std::fs::read(&tree).unwrap()).unwrap();
    std::fs::remove_dir_all(dir).unwrap();
    assert!(
        dump["elements"]
            .as_array()
            .unwrap()
            .iter()
            .any(|node| node["key"] == "rule-editor-text")
    );
}

#[test]
fn dark_controls_over_a_card_match_the_composited_browser_color() {
    let dark = theme::kit(true);
    assert_eq!(theme::control_on_card(&dark).hex(), "#273040ff");
    assert_eq!(
        theme::control_on_card(&theme::kit(false)).hex(),
        "#ffffffff"
    );
}

#[test]
fn workspace_menu_returns_to_list_from_a_selected_chat() {
    let mut s = Desktop::default();
    s.nav.go(Section::Workspace);
    s.filters.session = Some("open".into());
    s.docs
        .insert("timeline", serde_json::json!({"session_ref":"open"}));
    let mut rt = Runtime::new(s, view, (960., 680.), Env::new(false, 1.));
    rt.update(|s, tx| app_menu::dispatch(s, "section:sessions", tx));
    assert!(rt.state.filters.session.is_none());
    assert!(!rt.state.docs.contains_key("timeline"));
}

#[test]
fn chat_menu_requires_matching_details_and_excludes_read_only_sessions() {
    let mut s = Desktop::default();
    s.nav.go(Section::Workspace);
    s.filters.session = Some("selected".into());
    s.docs.insert("sessions",serde_json::json!({"sessions":[{"session_ref":"selected","session_id":"first","tool":"codex","project_root":"/work"}]}));
    assert!(workspace::actions::detail(&s).is_none());
    s.docs.insert("session_detail",serde_json::json!({"schema_version":1,"session_ref":"selected","session_id":"other","project_root":"/work","tool":"codex","goal":{"text":"A"},"constraints":[]}));
    assert!(workspace::actions::detail(&s).is_none());
    s.docs.get_mut("session_detail").unwrap()["session_id"] = "first".into();
    assert!(workspace::actions::detail(&s).is_some());
    assert!(workspace::actions::menu(&s).is_some());
    s.scope = startup::Route::Restored;
    assert!(workspace::actions::menu(&s).is_none());
    s.scope = startup::Route::Ready;
    s.docs.get_mut("sessions").unwrap()["sessions"][0]["archived"] = true.into();
    assert!(workspace::actions::menu(&s).is_none());
}

#[test]
fn recorded_inspector_lookups_never_start_live_reads() {
    let s = Desktop::default();
    assert!(s.recorded(&["timeline", "--session-ref", "none"]).is_none());
    assert_eq!(s.generation, 0);
}

#[test]
#[ignore = "requires isolated browser simulator export"]
fn simulator_chat_actions_are_bound_to_the_selected_session_and_never_write() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut s = fixtures::simulator(&root).unwrap();
    let list = s.docs["sessions"]["sessions"].as_array().unwrap().clone();
    assert!(!list.is_empty());
    for row in &list {
        s.filters.session = row["session_ref"].as_str().map(str::to_owned);
        s.refresh();
        let doc = workspace::actions::detail(&s).expect("simulator detail");
        assert_eq!(doc["session_id"], row["session_id"]);
        assert!(workspace::actions::menu(&s).unwrap().protect);
        assert!(s.docs.contains_key("timeline"));
    }
    let generation = s.generation;
    let before = s.docs.clone();
    let mut rt = Runtime::new(s, view, (960., 680.), Env::new(false, 1.));
    rt.frame(0.);
    for (id, field) in [
        ("session:edit-goal", "session-draft"),
        ("session:add-rule", "session-draft"),
        ("session:protect-files", "session-draft"),
        ("session:release", "session-release"),
    ] {
        rt.update(|s, tx| app_menu::dispatch(s, id, tx));
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
        assert!(rt.presented(field).is_some(), "{id}");
        if id == "session:protect-files" {
            rt.ime(rune::Ime::Commit("../outside".into()));
            rt.frame(0.);
            assert!(rt.presented("session-path-error").is_some());
        }
        let (x, y) = rt.find("cancel-session-action").unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
        assert!(rt.presented("cancel-session-action").is_none());
        assert_eq!(rt.state.generation, generation);
        assert_eq!(rt.state.docs, before);
    }
}

#[test]
fn selected_chat_exposes_checks_as_a_sheet_or_adjacent_panel_and_favorites_survive_return() {
    for width in [960., 1199., 1200., 1440.] {
        let mut s = Desktop::default();
        s.nav.go(Section::Workspace);
        s.filters.session = Some("active".into());
        s.docs.insert("sessions",serde_json::json!({"page":{"number":1,"as_of":"now","pages":1},"sessions":[{"session_ref":"active","tool":"codex","project_root":"/work","goal":{"text":"Review"}}]}));
        let mut rt = Runtime::new(s, view, (width, 680.), Env::new(false, 1.));
        rt.frame(0.);
        for name in [
            "chat-more-trigger",
            "chat-favorite",
            "chat-checks",
            "close-checks",
        ] {
            let (x, y) = rt.find(name).unwrap_or_else(|| panic!("missing {name}"));
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            rt.frame(1. / 60.);
            rt.settle_all();
            rt.frame(0.);
            if name == "chat-more-trigger" {
                assert_eq!(rt.presented("chat-favorite").unwrap().0[3], 32.);
            }
            if name == "chat-checks" {
                assert_eq!(rt.presented("checks-sheet").is_some(), width < 1200.);
                assert_eq!(rt.presented("checks-aside").is_some(), width >= 1200.);
                assert!(rt.presented("checks-refresh").is_some());
            }
        }
        assert!(rt.presented("checks-refresh").is_none());
        assert!(rt.presented("favorite-active").is_some());
        rt.update(|s, _| s.go(Section::Overview));
        rt.update(|s, _| s.go(Section::Workspace));
        assert!(rt.state.workspace.favorite("active"));
    }
}

#[test]
#[ignore = "requires both browser recording profiles"]
fn feedback_is_available_only_in_the_simulator_and_discards_cancelled_input() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    for (app, enabled) in [
        (fixtures::open(&root).unwrap(), false),
        (fixtures::simulator(&root).unwrap(), true),
    ] {
        let mut rt = Runtime::new(app, view, (960., 680.), Env::new(false, 1.));
        rt.on_key = Some(key);
        rt.frame(0.);
        assert_eq!(rt.find("nav-feedback").is_some(), enabled);
        if !enabled {
            continue;
        }
        let tap = |rt: &mut Runtime<Desktop>, id: &str| {
            let (x, y) = rt.find(id).unwrap_or_else(|| panic!("missing {id}"));
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            rt.frame(1. / 60.);
            rt.settle_all();
            rt.frame(0.);
        };
        tap(&mut rt, "nav-feedback");
        assert_eq!(rt.presented("feedback-dialog").unwrap().0[2], 480.);
        assert_eq!(rt.presented("feedback-message").unwrap().0[3], 64.);
        // Wide enough for every label in full.
        assert!((rt.presented("feedback-kind").unwrap().0[2] - 360.).abs() < 2.);
        rt.ime(rune::Ime::Commit("Local draft".into()));
        rt.frame(0.);
        tap(&mut rt, "feedback-cancel");
        assert!(rt.presented("feedback-dialog").is_none());
        tap(&mut rt, "nav-Help");
        tap(&mut rt, "help-feedback");
        tap(&mut rt, "feedback-send");
        assert!(rt.presented("feedback-simulated").is_none());
        tap(&mut rt, "feedback-message");
        rt.ime(rune::Ime::Commit("Draft only".into()));
        rt.frame(0.);
        tap(&mut rt, "feedback-send");
        assert!(rt.presented("feedback-simulated").is_some());
        tap(&mut rt, "feedback-another");
        tap(&mut rt, "feedback-cancel");
        assert!(rt.state.reader.is_none());
    }
}

#[test]
fn escape_closes_what_only_informs() {
    let escape = || KeyEvent {
        key: Key::Escape,
        mods: Default::default(),
    };
    let mut rt = rune::Runtime::new(
        Desktop::default(),
        view,
        (960., 680.),
        rune::Env::new(false, 1.),
    );
    rt.update(|s, tx| {
        s.menu.about = true;
        assert!(key(s, &escape(), tx));
        assert!(!s.menu.about);
        help::toggle(s, tx);
        help::explore(s, tx);
        assert!(s.help);
        key(s, &escape(), tx);
        assert!(!s.help);
    });
}

#[test]
fn toolbars_fit_every_window() {
    let mut past = Vec::new();
    for width in [720., 860., 960., 1100., 1280.] {
        for (section, state) in [
            (Section::Costs, None),
            (Section::Activity, None),
            (Section::Activity, Some("rules")),
            (Section::Decisions, None),
        ] {
            let mut s = Desktop::default();
            s.go(section);
            s.loading = false;
            s.filters.state = state.map(str::to_owned);
            if section == Section::Costs {
                s.filters.period = 3;
                s.filters.cost_start = Some("2026-11-28".into());
                s.filters.cost_end = Some("2026-12-29".into());
                s.filters.cost_type = "bugfix".into();
            }
            let counts = serde_json::json!({"claude-code":1,"codex":2,"muse":3});
            let doc = serde_json::json!({"groups":[],"page":{},"provider_counts":counts});
            s.docs.insert("attention", doc);
            let mut rt = rune::Runtime::new(s, view, (width, 680.), rune::Env::new(false, 1.));
            rt.frame(0.);
            let controls = rt
                .elements()
                .into_iter()
                .filter(|e| e.focusable && e.rect[1] < 120.);
            let row: Vec<_> = controls.map(|e| (e.rect, e.label)).collect();
            assert!(row.len() > 3);
            for ([x, _, w, _], name) in &row {
                if x + w > width + 0.5 {
                    past.push(format!(
                        "{section:?} {state:?} at {width}: {name:?} ends at {}",
                        x + w
                    ));
                }
            }
        }
    }
    assert!(past.is_empty(), "{past:#?}");
}
