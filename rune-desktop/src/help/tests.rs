use super::*;

#[test]
fn directory_uses_complete_register_in_handbook_order() {
    let d = register();
    assert_eq!(d.areas.len(), 8);
    assert_eq!(d.features.len(), 48);
    for (i, f) in d.features.iter().enumerate() {
        assert_eq!(f.id, format!("F{:02}", i + 1));
        assert!(d.areas.contains(&f.area));
        assert!(!f.name.is_empty() && !f.benefit.is_empty());
        assert_eq!(f.destination(false).is_some(), f.kind.is_none());
    }
}
#[test]
fn aligned_search_folds_accents_and_crosses_fields_without_searching_limits() {
    let d = register();
    for (query, id) in [
        ("  f35 FINóPS  usage ", "F35"),
        ("API KEYS vault", "F25"),
        ("MúltiPlayer agent", "F17"),
        ("MCP Safety", "F23"),
        ("PrObaTion", "F12"),
    ] {
        let shown = d.search(query, None, None);
        assert_eq!(shown.len(), 1, "query {query:?}");
        assert_eq!(shown[0].id, id);
    }
    assert!(d.search("F34 passphrase", None, None).is_empty());
    assert!(d.search("MúltiPlayer agents", None, None).is_empty());
    assert!(d.search("F10", Some("Safety"), None).is_empty());
    assert_eq!(
        d.search("", None, Some(&["F23".into(), "F09".into()]))[0].id,
        "F09"
    );
}
#[test]
fn guide_setup_and_unsupported_pages_do_not_get_open_actions() {
    for id in ["F04", "F28", "F45", "F48"] {
        assert!(register().feature(id).unwrap().destination(false).is_none());
    }
    for id in ["F25", "F26", "F39", "F40"] {
        let feature = register().feature(id).unwrap();
        assert!(feature.destination(false).is_some());
        let vault = feature.destination(false) == Some(Section::Vault);
        assert_eq!(feature.destination(true).is_none(), vault, "{id}");
    }
    assert_eq!(
        register().feature("F13").unwrap().destination(true),
        Some(Section::Decisions)
    );
}
#[test]
fn pin_order_is_oldest_first_and_outside_release_is_excluded() {
    let mut state = State::default();
    for id in ["F48", "F03", "F28", "unknown", "F04", "F03", "F03"] {
        state.pin(id)
    }
    assert_eq!(state.pins, ["F48", "F04", "F03"]);
    assert!(valid_pin("F45"));
    assert!(!valid_pin("F28"));
}
#[test]
fn every_tour_retains_the_original_step_count_bounds() {
    for section in crate::navigation::ALL {
        let steps = tours::page(section);
        assert!(
            (4..=6).contains(&steps.len()),
            "{section:?} tour had {} steps",
            steps.len()
        );
        assert!(
            steps
                .iter()
                .all(|step| !step.title.is_empty() && !step.description.is_empty())
        );
    }
    assert_eq!(tours::welcome().len(), 4);
}
#[test]
fn help_popover_follows_rail_or_expanded_trigger() {
    assert_eq!(menu_position([8., 604., 207., 32.]), (8., 485.));
    assert_eq!(menu_position([24., 604., 32., 32.]), (60., 521.));
}

#[test]
fn directory_keeps_the_native_viewport_footer_and_handbook_row_spacing() {
    for (height, dark) in [(680., false), (680., true), (480., false)] {
        let mut app = Desktop::default();
        app.help = true;
        app.help_state.surface = Surface::Directory;
        let mut rt = rune::Runtime::new(app, crate::view, (960., height), rune::Env::new(dark, 1.));
        rt.frame(0.);
        rt.settle_all();
        rt.frame(0.);
        let bounds = |key: &str| {
            rt.presented(key)
                .unwrap_or_else(|| panic!("missing {key}"))
                .0
        };
        let [x, y, w, h] = bounds("feature-directory");
        assert_eq!((x, w), (160., 640.));
        assert!((h - height * 11. / 12.).abs() < 1.);
        assert!((y - height / 24.).abs() < 1.);
        let [sx, sy, sw, sh] = bounds("feature-search");
        assert_eq!((sx, sw, sh), (185., 347., 32.));
        assert!((sy - y - 72.).abs() < 1.);
        let footer = bounds("feature-close");
        assert_eq!((footer[0], footer[2], footer[3]), (703., 72., 36.));
        assert!((footer[1] + footer[3] + 25. - (y + h)).abs() < 1.);
        assert!(footer[1] + footer[3] < height);
        let first = bounds("feature-F01");
        assert_eq!((first[0], first[2], first[3]), (185., 590., 102.));
        assert!((first[1] - y - 127.).abs() < 1.);
        assert_eq!(bounds("feature-F02")[3], 126.);
    }
}

#[test]
fn help_trigger_opens_directory_and_routes_a_feature_from_both_sidebar_widths() {
    for width in [900., 960.] {
        let mut rt = rune::Runtime::new(
            Desktop::default(),
            crate::view,
            (width, 680.),
            rune::Env::new(false, 1.),
        );
        rt.frame(0.);
        for key in ["nav-Help", "help-explore", "pin-F01", "open-F01"] {
            let (x, y) = rt
                .find(key)
                .unwrap_or_else(|| panic!("missing {key} at {width}"));
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            rt.frame(1. / 60.);
            rt.settle_all();
            rt.frame(0.);
            match key {
                "nav-Help" => {
                    assert!(rt.state.help);
                    let rect = rt.presented("help-menu").unwrap().0;
                    assert_eq!((rect[2], rect[3]), (182., 115.));
                }
                "help-explore" => assert!(rt.presented("feature-search").is_some()),
                "pin-F01" => {
                    assert_eq!(rt.state.help_state.pins, ["F01"]);
                    assert_ne!(rt.find("pinned-open-F01"), rt.find("open-F01"));
                }
                _ => assert_eq!(rt.state.nav.current(), Section::Agents),
            }
        }
        assert!(!rt.state.help);
    }
}

#[test]
fn directory_requires_explicit_close_and_restores_help_focus() {
    let mut rt = rune::Runtime::new(
        Desktop::default(),
        crate::view,
        (960., 680.),
        rune::Env::new(false, 1.),
    );
    rt.frame(0.);
    for key in ["nav-Help", "help-explore"] {
        let (x, y) = rt.find(key).unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
    }
    rt.key(KeyEvent {
        key: Key::Escape,
        mods: Default::default(),
    });
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
    assert!(rt.state.help);
    let (x, y) = rt.find("feature-close").unwrap();
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
    assert!(!rt.state.help);
    assert_eq!(rt.presented_focus_key(), Some("nav-Help"));
    rt.key(KeyEvent {
        key: Key::Text(" ".into()),
        mods: Default::default(),
    });
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
    assert!(rt.presented("help-menu").is_some());
}

#[test]
fn welcome_replay_tracks_sidebar_targets_and_skip_restores_focus() {
    for width in [900., 960.] {
        let mut rt = rune::Runtime::new(
            Desktop::default(),
            crate::view,
            (width, 680.),
            rune::Env::new(false, 1.),
        );
        rt.frame(0.);
        for (button, target) in [
            ("nav-Help", None),
            ("help-welcome", None),
            ("show-around", Some("nav-Workspace")),
            ("tour-stage", Some("nav-Decisions")),
            ("tour-next", Some("nav-Help")),
            ("tour-back", Some("nav-Decisions")),
            ("tour-skip", None),
        ] {
            let (x, y) = rt
                .find(button)
                .unwrap_or_else(|| panic!("missing {button}"));
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            for _ in 0..3 {
                rt.update(|s, tx| tour::poll(s, tx.clock(), tx));
                rt.frame(1. / 60.);
            }
            rt.settle_all();
            rt.frame(0.);
            if button == "help-welcome" {
                assert!(rt.find("replay-close").is_some());
                assert!(rt.find("nav-Help").is_none());
                assert!(!rt.state.in_setup);
            }
            if let Some(target) = target {
                let [x, y, w, h] = rt.presented(target).unwrap().0;
                assert_eq!(
                    rt.presented("tour-stage").unwrap().0,
                    [x - 4., y - 4., w + 8., h + 8.]
                );
                let [left, top, width, height] = rt.presented("help-tour").unwrap().0;
                assert!(left > x + w && top >= 0. && top + height <= 680. && width == 320.);
                assert_eq!(rt.find("tour-skip").is_none(), target == "nav-Help");
                assert_eq!(rt.presented_focus_key(), Some("tour-next"));
            }
        }
        assert!(!rt.state.help);
        assert_eq!(rt.state.nav.current(), Section::Overview);
        assert_eq!(rt.presented_focus_key(), Some("nav-Help"));
    }
}

#[test]
fn closing_welcome_from_a_different_page_returns_to_overview_without_installing() {
    let mut app = Desktop::default();
    app.nav.go(Section::Decisions);
    let mut rt = rune::Runtime::new(app, crate::view, (960., 680.), rune::Env::new(true, 1.));
    rt.frame(0.);
    for name in ["nav-Help", "help-welcome", "replay-close"] {
        let (x, y) = rt.find(name).unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
    }
    assert!(!rt.state.help && !rt.state.in_setup);
    assert_eq!(rt.state.nav.current(), Section::Overview);
    assert_eq!(rt.presented_focus_key(), Some("nav-Help"));
}

#[test]
fn session_tour_requires_the_timeline_and_a_practice_answer_without_running_a_command() {
    let mut s = Desktop::default();
    s.nav.go(Section::Workspace);
    s.filters.session = Some("chat".into());
    s.docs.insert("sessions",serde_json::json!({"page":{"number":1,"pages":1},"sessions":[{"session_ref":"chat","tool":"codex","project_root":"/example","goal":{"text":"review"}}]}));
    let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.on_key = Some(crate::key);
    rt.frame(0.);
    for action in [
        "nav-Help",
        "help-page",
        "tour-next",
        "checks-timeline",
        "tour-next",
        "practice-retry",
        "practice-block",
        "tour-next",
        "tour-next",
    ] {
        let (x, y) = rt
            .find(action)
            .unwrap_or_else(|| panic!("missing {action}"));
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        for _ in 0..3 {
            rt.update(|s, tx| tour::poll(s, tx.clock(), tx));
            rt.frame(1. / 60.);
        }
        rt.settle_all();
        rt.frame(0.);
        if action == "help-page" {
            assert!(rt.presented("checks-goal").is_some())
        }
        if action == "checks-timeline" {
            assert!(rt.presented("tour-back").is_none())
        }
        if rt.presented("practice-retry").is_some() && action == "tour-next" {
            rt.key(KeyEvent {
                key: Key::Right,
                mods: Default::default(),
            });
            rt.frame(0.);
            assert!(rt.presented("practice-block").is_some());
        }
        if action.starts_with("practice-") {
            assert!(rt.presented("practice-feedback").is_some());
            assert_eq!(rt.presented_focus_key(), Some("tour-next"));
        }
    }
    assert!(!rt.state.help);
    assert_eq!(rt.state.filters.session.as_deref(), Some("chat"));
    assert_eq!(rt.state.generation, 0);
}
