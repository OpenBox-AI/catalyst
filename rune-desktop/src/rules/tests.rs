use super::draft::paths;
use super::*;
use serde_json::json;

#[test]
fn repository_picker_is_stable_and_disambiguates_same_name() {
    let sessions = json!({"sessions":[{"project_root":"/a/app"},{"project_root":"C:\\work\\app"},{"project_root":"/a/app"},{"project_root":"/b/other/"},{"project_root":""}]});
    assert_eq!(
        projects(&sessions, &[], None),
        [
            ("/a/app".into(), "/a/app".into()),
            ("C:\\work\\app".into(), "C:\\work\\app".into()),
            ("/b/other/".into(), "other".into())
        ]
    );
}
#[test]
fn search_uses_only_the_visible_rule_text() {
    let rule = json!({"text":"Never COMMIT secrets","label":"invisible","instruction":"fallback"});
    assert!(matches_rule(&rule, "  commit "));
    assert!(!matches_rule(&rule, "invisible"));
    assert_eq!(
        rule_text(&json!({"text":"","instruction":"fallback"})),
        "fallback"
    );
}
#[test]
fn managed_and_unknown_authorities_are_read_only() {
    let item = json!({"authority":"personal"});
    assert!(editable(&item, true));
    assert!(!editable(&item, false));
    assert!(!editable(&json!({"authority":"org"}), true));
    assert!(!editable(&Value::Null, true));
}
#[test]
fn drafts_start_as_personal_ask_and_keep_file_patterns() {
    let draft = Draft::new("Review", "/a");
    assert!(draft.personal);
    assert_eq!(draft.mode, 1);
    assert_eq!(paths("  a/* , b\n\nc "), ["a/*", "b", "c"]);
    let existing = Draft::edit(
        &json!({"label":"needed","authority":"repo","trigger":{"paths":["src/**","docs/**"]},"on_violation":"warn"}),
        "/a",
    );
    assert_eq!(existing.mode, 0);
    assert!(!existing.personal);
    assert_eq!(paths(&existing.paths.text), ["src/**", "docs/**"]);
}
#[test]
fn hook_success_requires_current_repository_and_both_hooks() {
    let hooks = json!({"repository":"/a","ready":true,"hooks":[{"name":"post-commit","state":"ready"},{"name":"prepare-commit-msg","state":"ready"}]});
    assert!(ready(&hooks, "/a"));
    assert!(!ready(&hooks, "/b"));
    assert!(!ready(
        &json!({"repository":"/a","ready":true,"hooks":[]}),
        "/a"
    ));
}

#[test]
fn activity_editor_only_uses_selected_repository_and_preserves_existing_drafts() {
    let mut app = Desktop::default();
    app.go(Section::Rules);
    app.filters.repo = Some("/one".into());
    app.docs.insert("status", json!({"mode":"standalone"}));
    app.docs.insert(
        "rules",
        json!({"repo":"/two","rules":[{"label":"r","authority":"repo","text":"outside"}]}),
    );
    app.rules.wanted = Some("r".to_owned());
    loaded(&mut app);
    assert!(app.rules.drafts.is_empty());
    app.docs.insert(
        "rules",
        json!({"repo":"/one","rules":[{"label":"r","authority":"repo","text":"first"}]}),
    );
    app.rules.wanted = Some("r".to_owned());
    loaded(&mut app);
    assert_eq!(app.rules.drafts["/one"].text.text, "first");
    start(&mut app, "new example");
    assert_eq!(app.rules.drafts["/one"].text.text, "first");
    app.filters.repo = Some("/two".into());
    start(&mut app, "second");
    assert_eq!(app.rules.drafts["/two"].text.text, "second");
    assert_eq!(app.rules.drafts.len(), 2);
}

#[test]
fn model_warning_occupies_the_reference_alert_bounds() {
    let mut rt = rune::Runtime::new(
        Desktop::default(),
        |s, cx| {
            let p = Palette::new(cx.system_dark());
            rune::col()
                .w_full()
                .h_full()
                .child(model(s, p, &crate::theme::kit(cx.system_dark())))
        },
        (672., 300.),
        rune::Env::new(false, 1.),
    );
    rt.frame(0.);
    assert_eq!(rt.presented("model-warning").unwrap().0[3], 68.);
}

#[test]
fn confirmed_navigation_delivers_the_rule_command_only_once() {
    let mut s = Desktop::default();
    s.nav.go(Section::Settings);
    s.nav.set_dirty(true);
    s.nav.command("choose-repository");
    s.nav.resolve_leave(false);
    assert!(!s.rules.picker);
    s.nav.command("choose-repository");
    s.finish_leave();
    assert!(s.rules.picker);
    s.rules.picker = false;
    s.finish_leave();
    assert!(!s.rules.picker);
}

#[test]
fn a_long_dialog_keeps_a_twenty_fourth_of_the_window_clear_and_a_short_one_fits_its_words() {
    for (size, long) in [((960., 680.), true), ((960., 1400.), false)] {
        let mut s = Desktop::default();
        s.go(Section::Rules);
        s.filters.repo = Some("/one".into());
        s.docs.insert("status", json!({"mode":"standalone"}));
        s.docs.insert("rules", json!({"repo":"/one","rules":[]}));
        let mut draft = Draft::new("Never edit generated files", "/one");
        draft.full = true;
        draft.mode = 2;
        s.rules.drafts.insert("/one".into(), draft);
        let mut rt = rune::Runtime::new(s, crate::view, size, rune::Env::new(false, 1.));
        rt.frame(0.);
        rt.settle_all();
        rt.frame(0.);
        let [_, y, _, h] = rt.presented("rule-editor").unwrap().0;
        assert!((y + h / 2. - size.1 / 2.).abs() < 1., "{size:?}: {y} {h}");
        let most = size.1 * 11. / 12.;
        if long {
            assert!((h - most).abs() < 1., "{size:?}: {h}");
        } else {
            assert!(h < most - 200., "{size:?}: {h}");
        }
    }
}

fn preview() -> Desktop {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut s = crate::fixtures::simulator(&root).unwrap();
    s.go(Section::Rules);
    assert!(s.error.is_none(), "{:?}", s.error);
    assert!(can_write(&s));
    s
}

#[test]
#[ignore = "requires recorded project rules"]
fn simulated_writes_keep_their_scope_and_reject_changed_reviews() {
    let mut s = preview();
    let repo = current(&s).unwrap().to_owned();
    assert_eq!(repo, "/workspace/openbox");
    let initial = doc(&s, "rules").clone();
    start(&mut s, "Ask before updating the package");
    let form = s.rules.drafts.get_mut(&repo).unwrap();
    form.mode = 2;
    draft::submit(&mut s);
    assert_eq!(doc(&s, "rules"), &initial);
    draft::resolve(&mut s);
    assert!(s.rules.softened);
    assert!(
        list(&doc(&s, "rules")["rules"])
            .iter()
            .any(|r| r["authority"] == "personal"
                && rule_text(r) == "Ask before updating the package"
                && r["on_violation"] == "acknowledge")
    );
    start(&mut s, "Never edit files");
    let d = s.rules.drafts.get_mut(&repo).unwrap();
    d.personal = false;
    d.full = true;
    d.paths = TextEdit::new("generated/**, dist/**");
    d.mode = 2;
    draft::submit(&mut s);
    draft::resolve(&mut s);
    assert!(s.rules.drafts[&repo].review.is_some());
    let saved = doc(&s, "rules").clone();
    draft::submit(&mut s);
    s.rules.drafts.get_mut(&repo).unwrap().text = TextEdit::new("Changed after preview");
    draft::resolve(&mut s);
    assert_eq!(doc(&s, "rules"), &saved);
    s.rules.drafts.get_mut(&repo).unwrap().invalidate();
    draft::submit(&mut s);
    draft::resolve(&mut s);
    draft::submit(&mut s);
    draft::resolve(&mut s);
    assert!(
        list(&doc(&s, "rules")["rules"])
            .iter()
            .any(|r| rule_text(r) == "Changed after preview"
                && r["trigger"]["paths"] == json!(["generated/**", "dist/**"]))
    );
    s.filters.repo = Some("/workspace/billing-api".into());
    s.refresh();
    let rows = list(&doc(&s, "rules")["rules"]);
    assert!(
        rows.iter()
            .any(|r| rule_text(r) == "Ask before updating the package")
    );
    assert!(!rows.iter().any(|r| rule_text(r) == "Changed after preview"));
    s.scope = crate::startup::Route::Restored;
    assert!(!can_write(&s));
}

#[test]
#[ignore = "requires recorded project rules"]
fn pending_preview_cannot_write_into_another_repository() {
    let mut s = preview();
    let first = current(&s).unwrap().to_owned();
    let original = doc(&s, "rules").clone();
    start(&mut s, "Never edit docs");
    draft::submit(&mut s);
    s.filters.repo = Some("/workspace/billing-api".into());
    s.refresh();
    let second = doc(&s, "rules").clone();
    draft::resolve(&mut s);
    assert_eq!(&second, doc(&s, "rules"));
    s.filters.repo = Some(first);
    s.refresh();
    assert_eq!(&original, doc(&s, "rules"));
}

#[test]
#[ignore = "requires recorded project rules"]
fn leaving_rules_cancels_a_pending_change_and_keeps_the_draft() {
    let mut s = preview();
    let original = doc(&s, "rules").clone();
    start(&mut s, "Check before deploying");
    draft::submit(&mut s);
    assert!(draft::active_mut(&mut s).unwrap().busy());
    s.go(Section::Activity);
    s.go(Section::Rules);
    let draft = draft::active_mut(&mut s).unwrap();
    assert!(!draft.busy());
    assert_eq!(draft.text.text, "Check before deploying");
    draft::resolve(&mut s);
    assert_eq!(doc(&s, "rules"), &original);
}

#[test]
fn a_narrow_window_folds_the_search_until_it_is_used() {
    let mut s = Desktop::default();
    s.nav.go(crate::navigation::Section::Rules);
    let mut rt = rune::Runtime::new(s, crate::view, (720., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    let [x, y, w, h] = rt.presented("rules-search").unwrap().0;
    assert_eq!(w, 36.);
    rt.pointer_down(x + w / 2., y + h / 2.);
    rt.pointer_up(x + w / 2., y + h / 2.);
    rt.frame(0.);
    rt.frame(0.);
    assert_eq!(rt.presented("rules-search").unwrap().0[2], 160.);
}
