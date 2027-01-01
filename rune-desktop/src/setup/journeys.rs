use super::*;
use rune::Runtime;
use std::path::Path;

fn tap(rt: &mut Runtime<Desktop>, key: &str) {
    let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    rt.frame(0.);
    rt.settle_all();
    rt.frame(0.);
}

fn advance_clock(rt: &mut Runtime<Desktop>, now: f64) {
    rt.update(move |s, tx| {
        crate::poll(s, now, tx);
    });
    rt.frame(0.);
    rt.settle_all();
    rt.frame(0.);
}

pub(crate) fn render(root: &Path, case: &str, dark: bool) -> Desktop {
    let scene = case
        .split('-')
        .next()
        .unwrap()
        .strip_prefix("Onboarding")
        .unwrap();
    let outcome = match scene {
        "AdminCancelled" => "cancelled",
        "SetupFailed" => "failed",
        "AdminFailed" => "signature",
        _ => "result",
    };
    let state = crate::fixtures::onboarding(root, outcome).unwrap();
    let mut rt = Runtime::new(state, crate::view, (960., 680.), rune::Env::new(dark, 1.));
    rt.frame(0.);
    if scene == "Agents" {
        return rt.state;
    }
    tap(&mut rt, "setup-next");
    assert!(rt.state.setup.step == Step::Approval);
    match scene {
        "Approval" => (),
        "Changes" => tap(&mut rt, "setup-changes"),
        "Declined" | "Help" => {
            tap(&mut rt, "setup-decline");
            if scene == "Help" {
                tap(&mut rt, "setup-decline-help")
            }
        }
        _ => {
            tap(&mut rt, "setup-continue");
            advance_clock(&mut rt, 1.);
            if scene == "Running" {
                assert!(rt.state.setup.step == Step::Running)
            } else if scene == "Connecting" {
                for i in 1..=8 {
                    advance_clock(&mut rt, 1. + f64::from(i) * 0.16);
                }
                assert!(rt.state.setup.step == Step::Running);
            } else if scene == "Cancelled" {
                tap(&mut rt, "setup-cancel");
                advance_clock(&mut rt, 10.);
                assert!(rt.state.setup.step == Step::Agents);
            } else {
                for i in 1..18 {
                    advance_clock(&mut rt, 1. + f64::from(i) * 0.16);
                }
                match scene {
                    "AdminFailed" => assert!(rt.state.setup.step == Step::Signature),
                    "SetupFailed" => assert!(rt.state.setup.step == Step::Failed),
                    "AdminCancelled" => assert!(rt.state.setup.step == Step::Rejected),
                    "Activated" => assert!(rt.state.setup.step == Step::Activated),
                    "Overview" | "Workspace" | "Project" | "Reply" | "Muse" => {
                        tap(
                            &mut rt,
                            if scene == "Overview" {
                                "setup-overview"
                            } else {
                                "setup-first-chat"
                            },
                        );
                        assert!(!rt.state.in_setup && rt.state.reader.is_none());
                        assert_eq!(
                            rt.state.nav.current().label(),
                            if scene == "Overview" {
                                "Overview"
                            } else {
                                "Workspace"
                            }
                        );
                        assert!(rt.state.error.is_none(), "{:?}", rt.state.error);
                        if scene != "Overview" {
                            assert!(rt.presented("new-chat-message").is_some());
                            assert_eq!(crate::workspace::toolbar(&rt.state).0, "Workspace");
                            assert!(rt.presented("new-chat-unavailable").is_none());
                            if scene != "Workspace" {
                                tap(&mut rt, "choose-project-folder");
                                tap(&mut rt, "simulated-folder-ok");
                                assert!(rt.presented("first-agent-plan").is_some());
                                if scene == "Reply" {
                                    tap(&mut rt, "draft-send");
                                    for i in 1..20 {
                                        advance_clock(&mut rt, 10. + f64::from(i) * 0.25);
                                    }
                                    assert!(rt.presented("turn-chat-0").is_some());
                                }
                                if scene == "Muse" {
                                    tap(&mut rt, "start-muse");
                                    assert!(rt.presented("first-agent-plan").is_none());
                                }
                            }
                        }
                    }
                    _ => panic!("{scene}"),
                }
            }
        }
    }
    rt.state
}

#[test]
#[ignore = "requires browser onboarding recordings"]
fn onboarding_branches_use_fresh_data_and_never_open_a_cli() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    for scene in [
        "Cancelled",
        "AdminFailed",
        "AdminCancelled",
        "SetupFailed",
        "Overview",
        "Workspace",
        "Reply",
        "Muse",
    ] {
        let s = render(&root, &format!("Onboarding{scene}"), false);
        assert!(s.reader.is_none());
        if scene == "Overview" {
            assert_eq!(s.badge, Some(0));
        }
    }
}

#[test]
#[ignore = "requires browser onboarding recordings"]
fn each_selection_gets_its_own_activated_state_and_only_one_submission() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    for mask in 0..8 {
        let mut s = crate::fixtures::onboarding(&root, "result").unwrap();
        let providers: Vec<_> = ["claude-code", "codex", "muse"]
            .iter()
            .enumerate()
            .filter(|(i, _)| mask & (1 << i) != 0)
            .map(|(_, id)| id.to_string())
            .collect();
        s.setup.picked = Some(providers.clone());
        advance(&mut s);
        if mask == 0 || mask == 4 {
            assert!(s.setup.step == Step::Agents && !can_activate(&s));
            continue;
        }
        assert!(s.setup.step == Step::Approval && can_activate(&s));
        s.setup.changes = true;
        activate(&mut s);
        assert!(s.setup.run.is_none());
        assert!(dismiss(&mut s));
        activate(&mut s);
        assert!(!can_activate(&s));
        let mut rt = Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
        rt.frame(0.);
        for n in 0..14 {
            advance_clock(&mut rt, f64::from(n) * 0.2);
        }
        assert!(rt.state.setup.step == Step::Activated);
        tap(&mut rt, "setup-overview");
        let tools = rt.state.status["tools"].as_array().unwrap();
        assert_eq!(
            tools
                .iter()
                .filter(|t| t["governed"] == true)
                .map(|t| t["provider"].as_str().unwrap())
                .collect::<Vec<_>>(),
            providers
        );
        assert!(rt.state.reader.is_none() && rt.state.error.is_none());
    }
}

#[test]
#[ignore = "requires bundled agent simulator records"]
fn bundled_setup_checks_each_provider_without_background_access() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    for id in ["claude-code", "codex", "muse"] {
        let s = crate::fixtures::onboarding(&root, "agents").unwrap();
        let mut rt = Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
        rt.frame(0.);
        assert!(discovery(&rt.state).unwrap().selected.is_empty());
        tap(&mut rt, &format!("agent-{id}"));
        advance_clock(&mut rt, 1.);
        advance_clock(&mut rt, 2.);
        assert!(matches!(
            bundled::phase(&rt.state, id),
            bundled::Phase::Downloading(20)
        ));
        tap(&mut rt, &format!("agent-download-cancel-{id}"));
        advance_clock(&mut rt, 20.);
        assert_eq!(discovery(&rt.state).unwrap().pending, [id]);
        assert!(rt.find(&format!("agent-sign-in-{id}")).is_none());
        for _ in 0..2 {
            tap(&mut rt, &format!("agent-{id}"));
        }
        advance_clock(&mut rt, 21.);
        advance_clock(&mut rt, 26.);
        tap(&mut rt, &format!("agent-sign-in-{id}"));
        advance_clock(&mut rt, 27.);
        tap(&mut rt, &format!("agent-sign-in-cancel-{id}"));
        advance_clock(&mut rt, 36.);
        assert!(!discovery(&rt.state).unwrap().ready());
        tap(&mut rt, &format!("agent-sign-in-{id}"));
        advance_clock(&mut rt, 37.);
        advance_clock(&mut rt, 44.);
        assert!(discovery(&rt.state).unwrap().ready());
        tap(&mut rt, "setup-next");
        advance_clock(&mut rt, 45.);
        tap(&mut rt, "setup-check-cancel");
        advance_clock(&mut rt, 46.);
        assert!(rt.state.setup.step == Step::Agents);
        tap(&mut rt, "setup-next");
        advance_clock(&mut rt, 47.);
        advance_clock(&mut rt, 48.);
        assert!(rt.state.setup.step == Step::Approval && can_activate(&rt.state));
        tap(&mut rt, "setup-continue");
        for t in 49..64 {
            advance_clock(&mut rt, f64::from(t));
        }
        assert!(rt.state.setup.step == Step::Activated);
        tap(&mut rt, "setup-overview");
        assert!(rt.state.reader.is_none() && !rt.state.in_setup && rt.state.error.is_none());
        let tools = rt.state.status["tools"].as_array().unwrap();
        assert_eq!(
            tools
                .iter()
                .filter(|t| t["governed"] == true)
                .map(|t| t["provider"].as_str().unwrap())
                .collect::<Vec<_>>(),
            [id]
        );
    }
}

pub(crate) fn agents(root: &Path, case: &str, dark: bool) -> Desktop {
    let scene = case
        .split('-')
        .next()
        .unwrap()
        .strip_prefix("AgentSetup")
        .unwrap();
    let fail = matches!(
        scene,
        "DownloadFailed"
            | "Retry"
            | "Cancelled"
            | "SignInCancelled"
            | "SignInFailed"
            | "SignInDetails"
    );
    let state =
        crate::fixtures::onboarding(root, if fail { "agents-failure" } else { "agents" }).unwrap();
    let mut rt = Runtime::new(state, crate::view, (960., 680.), rune::Env::new(dark, 1.));
    rt.frame(0.);
    if scene == "Missing" {
        return rt.state;
    }
    if fail {
        tap(&mut rt, "agent-codex");
        advance_clock(&mut rt, 1.);
        advance_clock(&mut rt, 2.6);
        assert!(matches!(
            bundled::phase(&rt.state, "codex"),
            bundled::Phase::DownloadFailed(_)
        ));
        if scene == "DownloadFailed" {
            return rt.state;
        }
        for _ in 0..2 {
            tap(&mut rt, "agent-codex")
        }
        advance_clock(&mut rt, 3.);
        advance_clock(&mut rt, 4.);
        if scene == "Retry" {
            return rt.state;
        }
        tap(&mut rt, "agent-download-cancel-codex");
        if scene == "Cancelled" {
            return rt.state;
        }
        for _ in 0..2 {
            tap(&mut rt, "agent-codex")
        }
        advance_clock(&mut rt, 5.);
        advance_clock(&mut rt, 11.);
        tap(&mut rt, "agent-sign-in-codex");
        advance_clock(&mut rt, 12.);
        tap(&mut rt, "agent-sign-in-cancel-codex");
        if scene == "SignInCancelled" {
            return rt.state;
        }
        tap(&mut rt, "agent-sign-in-codex");
        advance_clock(&mut rt, 13.);
        advance_clock(&mut rt, 20.);
        assert!(matches!(
            bundled::phase(&rt.state, "codex"),
            bundled::Phase::SignInFailed(_)
        ));
        if scene == "SignInDetails" {
            tap(&mut rt, "agent-details-codex");
        }
        return rt.state;
    }
    for id in ["claude-code", "codex", "muse"] {
        tap(&mut rt, &format!("agent-{id}"))
    }
    advance_clock(&mut rt, 1.);
    advance_clock(&mut rt, 2.1);
    if scene == "Downloading" {
        for id in ["claude-code", "codex", "muse"] {
            assert_eq!(
                bundled::phase(&rt.state, id),
                bundled::Phase::Downloading(20)
            );
        }
        return rt.state;
    }
    advance_clock(&mut rt, 6.3);
    if scene == "Downloaded" {
        return rt.state;
    }
    if matches!(
        scene,
        "Partial" | "Subset" | "Workspace" | "ClaudeModelOptions"
    ) || scene.starts_with("Landing")
        || scene.starts_with("Model") && scene != "Models"
    {
        tap(&mut rt, "agent-sign-in-codex");
        advance_clock(&mut rt, 7.);
        advance_clock(&mut rt, 14.);
        if scene == "Partial" {
            return rt.state;
        }
        tap(&mut rt, "setup-ready-only");
        assert_eq!(discovery(&rt.state).unwrap().selected, ["codex"]);
        if scene == "Subset" {
            return rt.state;
        }
        tap(&mut rt, "setup-next");
        advance_clock(&mut rt, 15.);
        advance_clock(&mut rt, 16.);
        assert!(can_activate(&rt.state));
        tap(&mut rt, "setup-continue");
        for n in 17..32 {
            advance_clock(&mut rt, f64::from(n));
        }
        tap(&mut rt, "setup-overview");
        assert_eq!(rt.state.nav.current(), crate::Section::Agents);
        assert!(rt.state.error.is_none());
        if scene == "Landing" {
            return rt.state;
        }
        tap(&mut rt, "check-model-codex");
        if scene == "ModelDialog" {
            return rt.state;
        }
        tap(&mut rt, "account-model-trigger");
        if scene == "ModelOptions" {
            return rt.state;
        }
        tap(&mut rt, "option1");
        if scene == "ModelSelected" {
            return rt.state;
        }
        tap(&mut rt, "account-verify");
        advance_clock(&mut rt, 32.);
        if scene == "ModelRunning" {
            return rt.state;
        }
        advance_clock(&mut rt, 33.);
        assert!(rt.presented("account-checked").is_some());
        if scene == "ModelChecked" {
            return rt.state;
        }
        tap(&mut rt, "account-model-close");
        tap(&mut rt, "sign-in-claude-code");
        advance_clock(&mut rt, 34.);
        if scene == "LandingSignIn" {
            return rt.state;
        }
        advance_clock(&mut rt, 41.);
        assert!(rt.find("setup-claude-code").is_some());
        if scene == "LandingSignedIn" {
            return rt.state;
        }
        if scene == "ClaudeModelOptions" {
            tap(&mut rt, "check-model-claude-code");
            tap(&mut rt, "account-model-trigger");
            return rt.state;
        }
        assert_eq!(scene, "Workspace");
        tap(&mut rt, "workspace-codex");
        assert_eq!(rt.state.nav.current(), crate::Section::Workspace);
        assert!(rt.find("new-chat-message").is_some());
        return rt.state;
    }
    for (i, (id, case)) in [
        ("claude-code", "ClaudeSignIn"),
        ("codex", "CodexSignIn"),
        ("muse", "MuseSignIn"),
    ]
    .iter()
    .enumerate()
    {
        tap(&mut rt, &format!("agent-sign-in-{id}"));
        let now = 7. + i as f64 * 8.;
        advance_clock(&mut rt, now);
        advance_clock(&mut rt, now + 0.35);
        if scene == *case {
            return rt.state;
        }
        tap(&mut rt, &format!("agent-browser-{id}"));
        tap(&mut rt, &format!("agent-browser-done-{id}"));
        advance_clock(&mut rt, now + 6.75);
    }
    assert!(discovery(&rt.state).unwrap().ready());
    if scene == "Ready" {
        return rt.state;
    }
    tap(&mut rt, "setup-model-trigger");
    if scene == "Models" {
        return rt.state;
    }
    let option = match scene {
        "CodexChecking" => "option2",
        "MuseChecking" => "option3",
        _ => "option0",
    };
    tap(&mut rt, option);
    tap(&mut rt, "setup-next");
    assert!(bundled::checking(&rt.state));
    if scene.ends_with("Checking") {
        return rt.state;
    }
    advance_clock(&mut rt, 31.);
    advance_clock(&mut rt, 32.);
    assert!(can_activate(&rt.state));
    if scene == "Approval" {
        return rt.state;
    }
    assert_eq!(scene, "Activated");
    tap(&mut rt, "setup-continue");
    for i in 0..15 {
        advance_clock(&mut rt, 33. + 0.16 * f64::from(i))
    }
    assert!(rt.state.setup.step == Step::Activated);
    rt.state
}

#[test]
#[ignore = "requires bundled agent simulator records"]
fn deselecting_installed_agents_does_not_remove_their_accounts() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut rt = Runtime::new(
        crate::fixtures::onboarding(&root, "agents").unwrap(),
        crate::view,
        (960., 680.),
        rune::Env::new(false, 1.),
    );
    rt.frame(0.);
    for id in ["claude-code", "codex", "muse"] {
        tap(&mut rt, &format!("agent-{id}"));
    }
    advance_clock(&mut rt, 1.);
    advance_clock(&mut rt, 6.);
    for id in ["claude-code", "codex"] {
        tap(&mut rt, &format!("agent-sign-in-{id}"));
    }
    advance_clock(&mut rt, 7.);
    advance_clock(&mut rt, 14.);
    tap(&mut rt, "setup-ready-only");
    assert_eq!(
        discovery(&rt.state).unwrap().selected,
        ["claude-code", "codex"]
    );
    tap(&mut rt, "agent-claude-code");
    tap(&mut rt, "setup-next");
    advance_clock(&mut rt, 15.);
    advance_clock(&mut rt, 16.);
    assert!(can_activate(&rt.state));
    tap(&mut rt, "setup-continue");
    for n in 17..32 {
        advance_clock(&mut rt, f64::from(n));
    }
    tap(&mut rt, "setup-overview");
    let tools = rt.state.status["tools"].as_array().unwrap();
    for (id, sign_in) in [
        ("claude-code", "signed_in"),
        ("codex", "signed_in"),
        ("muse", "signed_out"),
    ] {
        let tool = tools.iter().find(|v| v["provider"] == id).unwrap();
        assert_eq!(tool["governed"], id == "codex");
        assert_eq!(tool["installed"], true, "{id}");
        assert_eq!(tool["sign_in"], sign_in, "{id}");
    }
}

#[test]
#[ignore = "requires recorded post-activation agent controls"]
fn bundled_accounts_can_check_models_and_connect_without_enabling_checks() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let s = agents(&root, "AgentSetupLanding", false);
    let mut rt = Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    tap(&mut rt, "check-model-codex");
    assert!(rt.find("account-verify").is_none());
    tap(&mut rt, "account-model-trigger");
    tap(&mut rt, "option1");
    tap(&mut rt, "account-verify");
    advance_clock(&mut rt, 1.);
    tap(&mut rt, "account-cancel-check");
    advance_clock(&mut rt, 2.);
    assert!(rt.find("account-checked").is_none());
    tap(&mut rt, "account-verify");
    advance_clock(&mut rt, 3.);
    advance_clock(&mut rt, 4.);
    assert!(rt.presented("account-checked").is_some());
    tap(&mut rt, "account-model-close");
    tap(&mut rt, "sign-in-claude-code");
    advance_clock(&mut rt, 5.);
    advance_clock(&mut rt, 12.);
    assert!(rt.find("setup-claude-code").is_some());
    assert!(rt.find("workspace-claude-code").is_none());
    tap(&mut rt, "setup-claude-code");
    advance_clock(&mut rt, 13.);
    advance_clock(&mut rt, 15.);
    assert!(rt.find("workspace-claude-code").is_some());
    assert!(rt.state.reader.is_none());
}

#[test]
#[ignore = "requires browser recordings for every bundled agent combination"]
fn all_bundled_runs_restore_the_corresponding_discovery_and_protection_state() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut s = crate::fixtures::onboarding(&root, "agents").unwrap();
    let source = s.preview.clone().unwrap();
    let wizard = source.wizard().unwrap().0;
    let mut count = 0;
    for run in wizard["runs"]
        .as_array()
        .unwrap()
        .iter()
        .chain(wizard["alternatives"].as_array().unwrap())
    {
        s.setup = State::default();
        s.docs.insert("setup", run["discovery"].clone());
        let providers: Vec<String> =
            serde_json::from_value(run["request"]["providers"].clone()).unwrap();
        s.setup.picked = Some(providers.clone());
        let mut rt = Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
        advance(&mut rt.state);
        assert!(bundled::checking(&rt.state));
        advance_clock(&mut rt, 1.);
        advance_clock(&mut rt, 2.);
        assert!(can_activate(&rt.state), "{providers:?}");
        activate(&mut rt.state);
        assert!(rt.state.setup.step == Step::Running);
        for n in 3..17 {
            advance_clock(&mut rt, f64::from(n));
        }
        assert!(rt.state.setup.step == Step::Activated);
        tap(&mut rt, "setup-overview");
        assert_eq!(rt.state.nav.current(), crate::Section::Agents);
        assert!(rt.state.reader.is_none() && rt.state.error.is_none());
        let actual = rt.state.status["tools"].as_array().unwrap();
        for tool in run["discovery"]["tools"].as_array().unwrap() {
            let row = actual
                .iter()
                .find(|v| v["provider"] == tool["provider"])
                .unwrap();
            assert_eq!(row["installed"], tool["installed"]);
            assert_eq!(row["sign_in"], tool["sign_in"]);
            assert_eq!(
                row["governed"],
                providers.iter().any(|id| tool["provider"] == id.as_str())
            );
        }
        s = Desktop::default();
        s.preview = Some(source.clone());
        s.in_setup = true;
        s.scope = crate::startup::Route::Ready;
        count += 1;
    }
    assert_eq!(count, 37);
}
