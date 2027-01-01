use super::*;

#[test]
fn nothing_opens_before_the_starts_own_checks_have_ended() {
    let mut w = Window::new(open);
    w.shows(&["Preparing Catalyst", "Checking your Catalyst setup…"]);
    assert_eq!(w.asked(), ["startup_upgrade_status"]);
    w.hear(
        "openbox://startup-upgrade",
        json!({"phase":"upgrading","message":"Updating Catalyst’s helper…"}),
    );
    w.shows(&["Updating Catalyst’s helper…"]);
    w.after(0.);
    w.after(31.);
    w.shows(&["This is taking longer than usual."]);
    w.after(30.);
    w.shows(&["Catalyst needs more time", "close and reopen Catalyst"]);

    w.hear(
        "openbox://startup-upgrade",
        json!({"phase":"blocked","message":"The helper is busy."}),
    );
    w.shows(&["Catalyst couldn’t finish updating", "The helper is busy."]);
    // The first question was never answered, and a late answer says nothing new.
    w.answer(
        "startup_upgrade_status",
        Ok(json!({"phase":"checking","message":"old"})),
    );
    assert!(!w.has("old"));
    w.click("startup-retry");
    w.shows(&["Preparing Catalyst"]);
    w.answer(
        "retry_startup_upgrade",
        Ok(json!({"phase":"ready","message":""})),
    );
    assert_eq!(w.asked(), ["managed_engine_status", "backup_status"]);
}

#[test]
fn an_agent_that_opened_the_app_cannot_retry() {
    let mut w = Window::new(open);
    let status =
        json!({"phase":"blocked","reason":"governed_session","message":"Opened by an agent."});
    w.answer("startup_upgrade_status", Ok(status));
    w.shows(&["Reopen Catalyst yourself", "Opened by an agent."]);
    assert!(w.rt.find("startup-retry").is_none());
}

fn ready_to_look() -> Window {
    let mut w = Window::new(|s| {
        s.owner.startup = json!({"phase":"ready"});
        open(s)
    });
    w.answer("managed_engine_status", Ok(json!({"state":"current"})));
    w
}

#[test]
fn a_finished_setup_opens_the_main_window() {
    let mut w = ready_to_look();
    w.answer(
        "backup_status",
        Ok(json!({"historyAvailable":false,"recoveryRequired":false})),
    );
    let mut doc = prerequisites();
    doc["tools"][0]["governed"] = json!(true);
    doc["setup_complete"] = json!(true);
    let asked = w.answer("setup_prerequisites", Ok(doc));
    assert_eq!(asked["completed"], false);
    assert!(w.rt.state.scope == Route::Ready && !w.rt.state.in_setup);
    assert!(!w.rt.state.guest);
}

#[test]
fn an_interrupted_restore_is_recovered_before_anything_else() {
    let mut w = ready_to_look();
    w.answer("backup_status", Ok(json!({"recoveryRequired":true})));
    w.shows(&["A restore was interrupted. Choose Retry recovery before doing anything else."]);
    assert!(w.asked().is_empty(), "{:?}", w.asked());
    w.click("backup-recover");
    w.answer("recover_backup", Ok(json!({"recoveryRequired":true})));
    w.shows(&["Close any open agent chats and try again."]);
    w.click("backup-recover");
    w.answer("recover_backup", Err("busy".into()));
    w.shows(&["while another Catalyst operation is in progress"]);
    w.click("backup-recover");
    w.answer("recover_backup", Ok(json!({"recoveryRequired":false})));
    assert!(w.asked().contains(&"backup_status".to_owned()));
}

#[test]
fn a_check_that_failed_says_why_and_can_be_repeated() {
    let mut w = ready_to_look();
    w.answer(
        "backup_status",
        Ok(json!({"historyAvailable":false,"recoveryRequired":false})),
    );
    w.answer(
        "setup_prerequisites",
        Err("The helper did not start.".into()),
    );
    w.shows(&["is ready", "The helper did not start."]);
    w.click("opening-retry");
    assert!(w.asked().contains(&"backup_status".to_owned()));
}

#[test]
fn quitting_waits_for_a_step_that_must_not_be_cut_off() {
    let mut w = working(Section::Overview);
    *w.host.finishing.lock().unwrap() = Some("Finishing backup operation…");
    w.rt.update(|s, tx| assert!(quit_request(s, tx) == rune::QuitResponse::Defer));
    w.settle();
    w.shows(&["Finishing backup operation…"]);
    *w.host.finishing.lock().unwrap() = None;
    w.rt.update(|s, tx| assert!(quit_request(s, tx) == rune::QuitResponse::Quit));
}

#[test]
fn losing_the_setup_ends_the_hosts_own_checks() {
    use crate::runtime::guest::Standing;
    let mut w = working(Section::Settings);
    w.rt.update(|s, _| s.block_profile(s.generation, Route::Elsewhere(Standing::Upgrading)));
    w.settle();
    assert_eq!(w.host.deeds.lock().unwrap().last(), Some(&Deed::Leave));
    assert!(!w.rt.state.owner.connected());
}

#[test]
fn a_page_waits_while_the_setup_is_being_changed() {
    let mut w = working(Section::Overview);
    w.rt.update(|s, _| s.own_cli("protect", &["init", "--provider", "codex"], None, |_, _| {}));
    w.after(0.);
    // The change holds the setup for much longer than an unknown one may.
    for _ in 0..30 {
        w.rt.update(|s, _| s.block_profile(s.generation, Route::Unknown));
        w.after(0.);
        assert!(w.rt.state.scope == Route::Ready);
        assert!(!w.has("Couldn’t check"));
        w.after(1.);
    }
    let before = w.rt.state.generation;
    w.ends("run_cli", json!({"event":"result","ok":true}));
    w.rt.update(|s, _| s.block_profile(s.generation, Route::Unknown));
    w.after(0.);
    w.after(1.);
    assert!(w.rt.state.generation > before + 1, "the page is read again");
    w.rt.update(|s, _| s.accept(s.generation, Ok(Default::default())));
    assert!(w.rt.state.owner.held.is_none());
}

#[test]
fn a_setup_that_stays_unreadable_says_so_with_a_reason() {
    let mut w = working(Section::Overview);
    for _ in 0..super::super::TRIES {
        w.rt.update(|s, _| s.block_profile(s.generation, Route::Unknown));
        assert!(w.rt.state.scope == Route::Ready);
        w.after(0.);
        w.after(1.);
    }
    w.rt.update(|s, _| s.block_profile(s.generation, Route::Unknown));
    w.settle();
    w.shows(&["is ready", "Wait a moment, then check again."]);
    // A state that is known to need something else is never waited for.
    let mut w = working(Section::Overview);
    w.rt.update(|s, _| s.block_profile(s.generation, Route::BackupRecovery));
    assert!(w.rt.state.scope == Route::BackupRecovery);
}

#[test]
fn a_background_update_is_quiet_and_its_end_is_heard() {
    let stale = json!([{"name":"openbox","state":"stale"}]);
    let mut w = working(Section::Settings);
    w.rt.update(|s, _| open_engine(s));
    w.hear(
        "openbox://managed-engine",
        json!({"state":"updating","message":"Updating Catalyst’s checks…","components":stale}),
    );
    assert!(!w.has("Catalyst needs attention") && !w.has("Update needed"));
    w.hear(
        "openbox://managed-engine",
        json!({"state":"available","message":"Approve the update.","components":stale}),
    );
    w.shows(&["Catalyst update available", "Update needed"]);
    w.hear(
        "openbox://managed-engine",
        json!({"state":"current","message":"","components":[]}),
    );
    assert!(!w.has("Catalyst update available"));
}
fn open_engine(s: &mut Desktop) {
    s.owner.engine = json!({"state":"updating","components":[{"name":"openbox","state":"stale"}]})
}
