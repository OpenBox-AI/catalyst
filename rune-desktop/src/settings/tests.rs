use super::*;

#[test]
fn changing_appearance_and_tips_is_transactional() {
    let mut s = Desktop::default();
    s.go(Section::Settings);
    s.settings.appearance = Some(Some(true));
    s.settings.suggestions = Some(!s.team_suggestions);
    assert!(s.settings.dirty());
    request_tab(&mut s, "privacy");
    assert_eq!(s.settings_tab, "");
    assert_eq!(s.settings.pending.as_deref(), Some("privacy"));
    assert_ne!(s.dark, Some(true));
    let tips = s.team_suggestions;
    save(&mut s);
    assert!(!s.settings.dirty());
    assert_eq!(s.dark, Some(true));
    assert_eq!(s.team_suggestions, !tips);
    assert_eq!(s.settings_tab, "privacy");
    s.settings.appearance = Some(None);
    s.settings.discard();
    assert_eq!(s.dark, Some(true));
    assert!(!s.settings.dirty());
}

#[test]
fn failed_save_keeps_draft_and_blocks_pending_navigation() {
    let mut s = Desktop::default();
    s.go(Section::Settings);
    s.settings.appearance = Some(Some(true));
    s.preference_error = Some("unavailable".into());
    request_tab(&mut s, "safety");
    save(&mut s);
    assert_eq!(s.dark, None);
    assert!(s.settings.dirty());
    assert_eq!(s.settings_tab, "");
}

#[test]
fn personal_rules_warn_except_for_an_administrator_lock() {
    assert_eq!(mode("enforce", true, false), "Warn");
    assert_eq!(mode("enforce", true, true), "Block");
    assert_eq!(mode("enforce", false, false), "Block");
    assert_eq!(mode("off", true, true), "Off");
    assert_eq!(mode("unexpected", true, false), "Unknown");
}

#[test]
fn legacy_tab_names_use_their_current_destinations() {
    let mut s = Desktop::default();
    request_tab(&mut s, "checks");
    assert_eq!(s.settings_tab, "safety");
    for old in ["account", "upgrade", "uninstall", "general"] {
        request_tab(&mut s, old);
        assert!(s.settings_tab.is_empty());
    }
}

fn click(rt: &mut rune::Runtime<Desktop>, name: &str) {
    rt.update(|_, tx| tx.scroll_into_view(name.to_owned()));
    rt.frame(0.);
    rt.settle_all();
    rt.frame(0.);
    let (x, y) = rt.find(name).unwrap_or_else(|| panic!("missing {name}"));
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
}

fn browser_settings() -> Desktop {
    let path = std::env::var_os("RUNE_DOCUMENTS").unwrap();
    let source: Value = serde_json::from_slice(&std::fs::read(path).unwrap()).unwrap();
    let mut s = Desktop::default();
    s.go(Section::Settings);
    s.loading = false;
    s.team_suggestions = true;
    for key in ["status", "config", "safety", "schema"] {
        s.docs.insert(key, source[key].clone());
    }
    s
}

#[test]
#[ignore = "requires exported browser documents from parity/export-fixtures.mjs"]
fn browser_settings_tabs_and_appearance_picker() {
    let mut s = browser_settings();
    for (id, key) in [
        ("privacy", "retention-trigger"),
        ("claude-code", "settings-advanced"),
        ("", "appearance-trigger"),
    ] {
        request_tab(&mut s, id);
        let mut rt = rune::Runtime::new(
            s,
            |s, _| view(s, Palette::new(false), &crate::theme::kit(false), 960.),
            (736., 1040.),
            rune::Env::new(false, 1.),
        );
        rt.frame(0.);
        assert!(rt.presented(key).is_some(), "{id} should expose {key}");
        if id.is_empty() {
            click(&mut rt, "appearance-trigger");
            click(&mut rt, "option2");
            assert_eq!(rt.state.settings.appearance, Some(Some(true)));
            click(&mut rt, "team-suggestions");
            assert_eq!(rt.state.settings.count(), 2);
            click(&mut rt, "discard-settings");
            assert!(!rt.state.settings.dirty());
            assert!(rt.state.team_suggestions);
        }
        s = std::mem::take(&mut rt.state);
    }
}

#[test]
fn outside_navigation_waits_for_save_or_discard() {
    for commit in [false, true] {
        let mut s = Desktop::default();
        s.go(Section::Settings);
        s.settings.appearance = Some(Some(true));
        s.go(Section::Activity);
        assert_eq!(s.nav.current(), Section::Settings);
        assert_eq!(s.nav.pending(), Some(Section::Activity));
        if commit {
            save(&mut s)
        } else {
            s.settings.discard();
            s.finish_leave()
        }
        assert_eq!(s.dark, commit.then_some(true));
        assert_eq!(s.nav.current(), Section::Activity);
        assert!(!s.settings.dirty());
        assert_eq!(s.nav.pending(), None);
    }
}

#[test]
fn sidebar_upgrade_honors_the_draft_before_opening_general() {
    let mut s = Desktop::default();
    s.go(Section::Settings);
    s.settings.appearance = Some(Some(true));
    open_plan(&mut s);
    assert!(s.settings.info.is_none());
    assert!(s.settings.pending.is_some());
    save(&mut s);
    assert!(matches!(s.settings.info, Some(Info::Team)));
    assert!(s.settings_tab.is_empty());
    assert_eq!(s.dark, Some(true));
}

#[test]
fn window_shortcut_waits_for_unsaved_settings() {
    let mut rt =
        rune::App::new(crate::spec()).headless_runtime((960., 680.), rune::Env::new(false, 1.));
    rt.state.nav.go(Section::Settings);
    rt.state.settings.appearance = Some(Some(true));
    rt.frame(0.);
    rt.key(rune::KeyEvent {
        key: rune::Key::Command('w'),
        mods: rune::Mods {
            cmd: true,
            ..Default::default()
        },
    });
    rt.frame(1. / 60.);
    assert!(rt.state.close_held);
    assert!(rt.state.settings.dirty());
    assert!(rt.presented("leave-settings-dialog").is_some());
}

#[test]
fn recovery_interrupts_data_display_without_losing_the_draft_or_blocking_window_close() {
    let mut s = Desktop::default();
    s.nav.go(Section::Settings);
    s.settings.appearance = Some(Some(true));
    s.block_profile(0, crate::startup::Route::BackupRecovery);
    assert_eq!(s.request_close(), rune::CloseResponse::Defer);
    assert!(s.settings.dirty());
    let mut rt = rune::Runtime::new(
        s,
        |state, _| crate::recovery::view(state, false, 960.),
        (960., 680.),
        rune::Env::new(false, 1.),
    );
    rt.frame(0.);
    assert!(rt.presented("leave-settings-dialog").is_some());
    assert!(rt.presented("sidebar").is_none());
}

#[test]
#[ignore = "requires exported browser documents from parity/export-fixtures.mjs"]
fn browser_team_overview_connect_and_privacy_dialogs() {
    let s = browser_settings();
    let config = s.docs["config"].clone();
    let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    click(&mut rt, "manage-plan");
    assert!(rt.presented("team-benefits").is_some());
    click(&mut rt, "team-connect-intro");
    assert!(rt.presented("team-server").is_some());
    click(&mut rt, "team-connect");
    assert!(rt.presented("team-name-error").is_some());
    click(&mut rt, "team-organization");
    rt.key(rune::KeyEvent {
        key: rune::Key::Text("example.org".into()),
        mods: Default::default(),
    });
    rt.frame(1. / 60.);
    assert!(rt.presented("team-name-error").is_none());
    click(&mut rt, "team-back");
    click(&mut rt, "team-connect-intro");
    assert_eq!(rt.state.settings.team.organization.text, "example.org");
    click(&mut rt, "team-back");
    click(&mut rt, "team-connect-intro");
    click(&mut rt, "team-connect");
    assert!(rt.presented("signin-org").is_some());
    click(&mut rt, "signin-self-hosted");
    assert!(rt.presented("signin-dashboard").is_some());
    assert!(rt.presented("signin-data").is_some());
    click(&mut rt, "signin-cancel");
    assert!(rt.state.settings.team.organization.text.is_empty());
    assert!(rt.state.settings.info.is_none());
    assert!(!rt.state.settings.dirty());
    rt.update(|s, _| request_tab(s, "privacy"));
    rt.frame(0.);
    click(&mut rt, "what-is-sent");
    for key in ["sent-model", "sent-device", "sent-personal"] {
        assert!(rt.presented(key).is_some(), "missing {key}");
    }
    assert!(rt.presented("sent-organization").is_none());
    click(&mut rt, "settings-info-done");
    assert!(rt.state.settings.info.is_none());
    assert_eq!(rt.state.docs["config"], config);
}

#[test]
fn dashboard_address_selects_self_hosted_sign_in_only_for_a_custom_server() {
    for (server, custom) in [
        ("", false),
        (" https://api.openbox.ai ", false),
        (" https://dashboard.example.org ", true),
    ] {
        let mut s = Desktop::default();
        s.settings.team.organization = rune::TextEdit::new("  example.org  ");
        s.settings.team.server = rune::TextEdit::new(server);
        team::validate(&mut s);
        assert_eq!(s.settings.team.organization.text, "example.org");
        assert_eq!(s.settings.team.self_hosted, custom);
        assert_eq!(s.settings.team.server.text, server.trim());
    }
}

#[test]
fn privacy_disclosure_fills_the_dialog_between_its_horizontal_insets() {
    let mut s = Desktop::default();
    s.nav.go(Section::Settings);
    s.settings.info = Some(Info::Sent);
    let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    let [x, _, width, _] = rt.presented("sent-model").unwrap().0;
    assert_eq!((x, width), (265., 430.));
    assert_eq!(rt.presented("sent-model-copy").unwrap().0[2], 430.);
}

#[test]
fn closing_window_discards_unsubmitted_organization_fields() {
    let mut s = Desktop::default();
    s.settings.info = Some(Info::Team);
    s.settings.team.organization = rune::TextEdit::new("example.org");
    s.settings.team.server = rune::TextEdit::new("https://dashboard.example.org");
    s.window_closed();
    assert!(s.settings.team.organization.text.is_empty());
    assert!(s.settings.team.server.text.is_empty());
    assert!(s.settings.info.is_none());
}

#[test]
#[ignore = "requires exported browser documents from parity/export-fixtures.mjs"]
fn browser_team_dialog_uses_the_window_height_and_reference_line_boxes() {
    for (height, dark) in [(680., false), (724., true)] {
        let mut rt = rune::Runtime::new(
            browser_settings(),
            crate::view,
            (960., height),
            rune::Env::new(dark, 1.),
        );
        rt.frame(0.);
        click(&mut rt, "manage-plan");
        let [x, y, w, _] = rt.presented("team-benefits").unwrap().0;
        assert_eq!((x, w), (45., 870.));
        assert!((y - (height / 24. + 155.)).abs() < 1., "benefits y = {y}");
        click(&mut rt, "team-connect-intro");
        assert_eq!(
            rt.presented("team-organization").unwrap().0,
            [64., height / 2. + 26., 832., 36.]
        );
        click(&mut rt, "team-connect");
        assert_eq!(rt.presented("team-name-error").unwrap().0[3], 18.);
        assert_eq!(
            rt.presented("team-server").unwrap().0,
            [64., height / 2. + 114., 832., 36.]
        );
    }
}

/// The words both dialogs show are the Catalyst app's own.
#[test]
fn disclosures_match_the_catalyst_app() {
    use crate::disclosures::{ANALYTICS_COUNTED, ANALYTICS_NOTICE, sent};
    let app = concat!(
        include_str!("../../../desktop/src/ui/what-is-sent.tsx"),
        include_str!("../../../desktop/src/screens/Analytics.tsx")
    )
    .replace("${device}", "Mac")
    .replace("{provider}", "Codex")
    .replace("${provider}", "Codex");
    let counted = ANALYTICS_COUNTED
        .strip_suffix(" Off: Catalyst stops sending usage data.")
        .unwrap();
    assert!(app.contains(counted) && app.contains(ANALYTICS_NOTICE));
    for organization in [false, true] {
        let rows = sent("Codex", "Mac", organization, true);
        assert_eq!(rows.len(), 4);
        for (_, title, about) in rows {
            assert!(app.contains(&title), "{title}");
            assert!(app.contains(&about), "{about}");
        }
        assert_eq!(sent("Codex", "Mac", organization, false).len(), 3);
    }
}

#[test]
fn secondary_team_card_tints_match_the_browser_surfaces() {
    for (dark, expected) in [(false, "#fbfcfeff"), (true, "#151e2fff")] {
        assert_eq!(team::benefit_fill(Palette::new(dark)).hex(), expected);
    }
}

#[test]
fn asking_to_save_dims_the_whole_window() {
    let mut s = Desktop::default();
    s.go(Section::Settings);
    s.settings.appearance = Some(Some(true));
    request_tab(&mut s, "privacy");
    let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    rt.settle_all();
    rt.frame(0.);
    let [x, y, w, h] = rt.presented("settings-leave-dialog").unwrap().0;
    assert!((x + w / 2. - 480.).abs() <= 1., "{x} {w}");
    assert!((y + h / 2. - 340.).abs() <= 1., "{y} {h}");
}
