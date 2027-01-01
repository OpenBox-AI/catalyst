use super::*;

fn lifecycle(phase: &str) -> Value {
    json!({"phase":phase,"eligible":phase=="active","busy":false,"reason":"","message":""})
}

#[test]
fn pausing_says_so_everywhere_until_it_is_resumed() {
    let mut w = working(Section::Settings);
    w.shows(&["Pause Catalyst"]);
    w.click("protection-change");
    let asked = w.answer("change_protection_lifecycle", Ok(lifecycle("paused")));
    assert_eq!(asked, json!({"action":"pause"}));
    w.shows(&["Catalyst is paused", "Agents aren’t being checked."]);
    w.click("paused-resume");
    let asked = w.answer(
        "change_protection_lifecycle",
        Err("The helper is busy.".into()),
    );
    assert_eq!(asked, json!({"action":"resume"}));
    w.shows(&["The helper is busy."]);
    w.click("protection-change");
    w.answer("change_protection_lifecycle", Ok(lifecycle("active")));
    assert!(!w.has("Agents aren’t being checked."));
}

#[test]
fn the_background_service_is_updated_only_when_asked_and_repaired_after_a_warning() {
    let mut w = working(Section::Workspace);
    w.rt.update(|s, _| {
        s.owner.engine = json!({"state":"available","message":"A newer helper is ready.",
        "components":[{"name":"Checks","state":"stale"}]})
    });
    w.settle();
    w.shows(&[
        "Catalyst update available",
        "A newer helper is ready.\nChecks · Update needed",
    ]);
    w.click("engine-action");
    let recovery = json!({"state":"recovery","message":"The helper is damaged.",
        "recovery_impact":"Running chats stop."});
    let asked = w.answer("reconcile_managed_engine", Ok(recovery));
    assert_eq!(asked, json!({"update":true,"recover":false}));
    w.click("engine-action");
    w.shows(&["Repair Catalyst?", "Running chats stop."]);
    assert!(w.asked().is_empty());
    w.click("engine-repair");
    let asked = w.answer(
        "reconcile_managed_engine",
        Ok(json!({"state":"current","message":""})),
    );
    assert_eq!(asked, json!({"update":false,"recover":true}));
    w.shows(&["Catalyst is up to date"]);
}

#[test]
fn a_backup_needs_the_same_passphrase_twice() {
    let mut w = working(Section::Settings);
    w.click("backup-export");
    w.type_in("transfer-secret", "correct horse");
    w.type_in("transfer-again", "two");
    w.click("transfer-next");
    w.shows(&["Enter the same recovery passphrase in both fields."]);
    assert!(w.asked().is_empty());
    w.type_in("transfer-secret", "correct horse");
    w.type_in("transfer-again", "correct horse");
    assert!(!w.has("correct horse"), "a passphrase is never shown");
    w.click("transfer-next");
    w.shows(&["Saving the encrypted backup…"]);
    let asked = w.answer("export_backup", Err("protected_destination".into()));
    assert_eq!(
        asked,
        json!({"passphrase":"correct horse","appearance":"system"})
    );
    w.shows(&["Choose a folder Catalyst doesn’t use itself, such as Documents."]);
    w.type_in("transfer-secret", "correct horse");
    w.type_in("transfer-again", "correct horse");
    w.click("transfer-next");
    w.answer("export_backup", Ok(json!("saved")));
    w.shows(&["Backup saved."]);
    w.click("transfer-close");
    assert!(!modal(&w.rt.state) && w.asked().is_empty());
}

fn preview() -> Value {
    json!({"handle":"h","populated":true,"createdAt":"2026-12-26T10:00:00Z","sourceVersion":"0.3.0",
        "retentionDays":90,"destinationRetentionDays":30,"entries":12,"sessions":4,
        "repositories":["/work/app"],"sourceMode":"standalone","sessionsOutsideDestinationRetention":1,
        "rules":{"added":[],"changed":[],"removed":[{"id":"r1","title":"Ask before pushing"}],"loosening":true}})
}

#[test]
fn restoring_pauses_first_and_replaces_only_what_was_agreed_to() {
    let mut w = Window::sized((1000., 1800.), false, |s| {
        s.scope = Route::Ready;
        s.status = status();
        s.docs.insert("status", status());
        s.nav.go(Section::Settings);
        s.owner.startup = json!({"phase":"ready"});
    });
    for _ in 0..4 {
        w.after(1.);
    }
    w.quiet();
    w.click("backup-restore");
    w.click("transfer-next");
    w.answer("choose_backup", Ok(json!("selected")));
    w.type_in("transfer-secret", "correct horse");
    w.click("transfer-next");
    w.answer("preview_backup", Ok(preview()));
    w.shows(&[
        "4 sessions · 12 backup entries",
        "/work/app",
        "1 session falls outside",
        "including “Ask before pushing”",
        "Pause Catalyst before replacing data.",
    ]);
    w.click("transfer-next");
    w.answer("change_protection_lifecycle", Ok(lifecycle("paused")));
    // Paused, but not agreed to yet.
    w.click("transfer-next");
    assert!(w.asked().is_empty());
    w.click("transfer-understood");
    w.click("transfer-next");
    w.shows(&["Restoring Catalyst data…"]);
    let asked = w.answer("apply_backup", Err("rules_loosening_unconfirmed".into()));
    assert_eq!(
        asked,
        json!({"request":{"handle":"h","keepRetention":true}})
    );
    w.shows(&["The restore wasn’t confirmed, so nothing was changed."]);
    w.click("transfer-next");
    w.answer("apply_backup", Ok(json!({"appearance":"dark"})));
    assert!(w.rt.state.owner.transfer.is_none() && w.rt.state.dark == Some(true));
    assert!(
        w.asked().contains(&"backup_status".to_owned()),
        "{:?}",
        w.asked()
    );
}

#[test]
fn cancelling_a_restore_lets_go_of_the_chosen_backup() {
    let mut w = working(Section::Settings);
    w.click("backup-restore");
    w.click("transfer-close");
    assert_eq!(w.asked(), ["cancel_backup"]);
}

#[test]
fn an_update_is_offered_and_each_answer_is_passed_on() {
    let mut w = working(Section::Overview);
    w.rt.update(|s, _| update::check(s));
    w.settle();
    w.shows(&["Checking for updates…"]);
    assert_eq!(*w.host.deeds.lock().unwrap(), [Deed::CheckForUpdates]);
    let offer = json!({"phase":"available","current":"0.3.0","version":"0.4.0"});
    w.hear("openbox://update", offer);
    w.shows(&["Catalyst 0.4.0 is available. You have version 0.3.0."]);
    w.shows(&["Skip this version", "Cancel", "Update now"]);
    w.click("update-later");
    assert_eq!(
        w.answer("update_choose", Ok(Value::Null)),
        json!({"choice":"later"})
    );
    w.rt.key(rune::KeyEvent {
        key: rune::Key::Escape,
        mods: Default::default(),
    });
    w.settle();
    assert_eq!(
        w.answer("update_choose", Ok(Value::Null)),
        json!({"choice":"later"}),
        "Escape is Cancel"
    );
    w.click("update-skip");
    assert_eq!(
        w.answer("update_choose", Ok(Value::Null)),
        json!({"choice":"skip"})
    );
    w.click("update-next");
    assert_eq!(
        w.answer("update_choose", Ok(Value::Null)),
        json!({"choice":"install"})
    );
    w.hear(
        "openbox://update",
        json!({"phase":"downloading","version":"0.4.0","downloaded":5_000_000,"total":10_000_000}),
    );
    w.shows(&["5.0 MB of 10.0 MB"]);
    w.hear(
        "openbox://update",
        json!({"phase":"ready","version":"0.4.0","reason":"Close the chat first."}),
    );
    w.shows(&["Ready to install", "Close the chat first."]);
    w.click("update-next");
    w.answer("update_install", Err("A chat is still working.".into()));
    w.shows(&["Ready to install", "A chat is still working."]);
    w.hear(
        "openbox://update",
        json!({"phase":"failed","message":"The download was damaged."}),
    );
    w.click("update-next");
    w.answer("update_close", Ok(Value::Null));
    w.hear("openbox://update", json!({"phase":"idle"}));
    assert!(!modal(&w.rt.state));
}

#[test]
fn notifications_are_saved_with_the_other_settings_and_read_back() {
    let mut w = working(Section::Settings);
    w.click("setting-notifications");
    assert!(w.asked().is_empty(), "a switch only changes the draft");
    w.click("save-settings");
    assert_eq!(
        w.answer("set_notifications_enabled", Ok(Value::Null)),
        json!({"enabled":false})
    );
    w.answer("notifications_enabled", Ok(json!(true)));
    w.shows(&["Couldn’t save notification settings. Try again."]);
    w.click("save-settings");
    w.answer("set_notifications_enabled", Ok(Value::Null));
    w.answer("notifications_enabled", Ok(json!(false)));
    assert!(!w.rt.state.settings.dirty());
    w.click("notification-settings");
    assert_eq!(w.asked(), ["open_notification_settings"]);
}

#[test]
fn a_fresh_chat_proves_the_connection() {
    let mut w = working(Section::Overview);
    w.rt.update(|s, _| connection::begin(s, "codex"));
    w.settle();
    w.click("connection-own");
    let asked = w.answer(
        "launch_bundled_agent",
        Ok(json!({"attempt":"a1","workspace":"/tmp/test"})),
    );
    assert_eq!(
        asked,
        json!({"provider":"codex","workspace":null,"external":true})
    );
    w.shows(&[
        "/tmp/test",
        "Waiting for a fresh action from the existing app…",
    ]);
    w.after(1.);
    w.answer(
        "bundled_protection_status",
        Ok(json!({"verified":true,"session_id":null})),
    );
    assert!(!w.has("Catalyst can see Codex"), "no session is no proof");
    w.after(3.);
    w.answer(
        "bundled_protection_status",
        Ok(json!({"verified":true,"session_id":"s"})),
    );
    w.shows(&["Catalyst can see Codex", "View chats"]);
    w.click("connection-close");
    assert!(!w.asked().contains(&"cancel_bundled_protection".to_owned()));
}

#[test]
fn leaving_a_connection_check_ends_its_chat() {
    let mut w = working(Section::Overview);
    w.rt.update(|s, _| connection::begin(s, "muse"));
    w.settle();
    w.click("connection-next");
    w.answer(
        "launch_bundled_agent",
        Ok(json!({"attempt":"a1","workspace":"/tmp/test"})),
    );
    w.shows(&["Reopen test chat"]);
    w.after(1.);
    w.after(301.);
    w.shows(&["Catalyst hasn’t seen an action yet."]);
    w.click("connection-close");
    assert_eq!(
        w.answer("cancel_bundled_protection", Ok(Value::Null)),
        json!({"attempt":"a1"})
    );
}

#[test]
fn a_newer_helper_is_replaced_only_after_a_second_press() {
    let mut w = working(Section::Workspace);
    w.hear(
        "openbox://install",
        json!({"report":{"decision":{"action":"installed_newer"},"installed_version":"0.5.0",
            "bundled_version":"0.4.0","cli_path":"/h/openbox"},"error":null,"reinit_errors":[]}),
    );
    w.shows(&["A newer version of Catalyst is installed (0.5.0)."]);
    w.click("helper-action");
    assert!(w.asked().is_empty());
    w.shows(&["Replace with 0.4.0"]);
    w.click("helper-action");
    w.answer("use_bundled_cli", Err("The helper is in use.".into()));
    w.shows(&["The helper is in use."]);
}

#[test]
fn agents_that_use_another_copy_are_moved_one_by_one() {
    let mut w = working(Section::Workspace);
    let mut old = status();
    old["hook_cli_path"] = json!("/elsewhere/openbox");
    let shown = old.clone();
    w.rt.update(|s, _| s.status = shown);
    w.hear(
        "openbox://install",
        json!({"report":{"decision":{"action":"current"},"cli_path":"/h/openbox"},"reinit_errors":[]}),
    );
    w.shows(&["Your agents are being checked by another copy of Catalyst."]);
    w.click("helper-action");
    assert_eq!(w.ends("run_cli", old), ["status", "--summary"]);
    let args = w.ends("run_cli", json!({"event":"result","ok":true}));
    assert_eq!(args, ["init", "--provider", "codex", "--standalone"]);
    assert!(w.asked().is_empty());
}

#[test]
fn restored_agent_settings_wait_to_be_applied() {
    let mut w = Window::sized((1000., 1800.), false, |s| {
        s.scope = Route::Ready;
        s.status = status();
        s.docs.insert("status", status());
        s.nav.go(Section::Settings);
        s.owner.startup = json!({"phase":"ready"});
        s.owner.backup = json!({"historyAvailable":true,"setupChoices":[
            {"provider":"codex","changes":{"finops":true,"local_constraints.action":"block"}},
            {"provider":"muse","changes":{"finops":false}}]});
    });
    w.shows(&[
        "Restored agent settings",
        "Model cost tracking",
        "Reconnect this tool before applying its preferences.",
    ]);
    w.click("restored-muse");
    w.click("restored-codex");
    let sent = &w.rt.state.changes.script.as_ref().unwrap().sent;
    assert_eq!(
        sent.len(),
        1,
        "an agent that is not checked cannot take them"
    );
    assert_eq!(sent[0].argv[..2], ["config", "set"]);
}

// --- removal ------------------------------------------------------------------

fn removing() -> Window {
    let mut w = working(Section::Settings);
    w.rt.update(|s, _| removal::begin(s));
    w.settle();
    w.shows(&["Uninstall Catalyst?", "Keep a copy first?"]);
    assert!(w.asked().is_empty());
    w.click("removal-continue");
    w
}
fn gone() -> Value {
    json!({"tools":[{"provider":"codex","governed":false}],"lanes":[],"admin_pending":false,
        "relay":{"active":false,"consent":"not_asked"},"analytics":{"consent":"not_asked"}})
}

#[cfg(not(windows))]
#[test]
fn removal_is_only_done_once_nothing_is_left() {
    let mut w = removing();
    assert!(
        w.rt.state.scope == Route::Uninstall,
        "nothing else reads the profile now"
    );
    w.say("run_cli", json!({"event":"step","item":"a","name":"removed","outcome":"removed","detail":"Codex hooks"}));
    let args = w.ends("run_cli", json!({"event":"result","ok":true}));
    assert_eq!(args, ["uninstall", "--purge-home"]);
    let mut left = gone();
    left["tools"][0]["governed"] = json!(true);
    let args = w.ends("run_cli", left);
    assert_eq!(args, ["status", "--summary"]);
    w.shows(&[
        "Removal is incomplete.",
        "Catalyst checks for Codex",
        "Codex hooks",
    ]);
    w.click("removal-next");
    w.ends("run_cli", json!({"event":"result","ok":true}));
    w.ends("run_cli", gone());
    w.answer("clear_desktop_state", Err("disk".into()));
    w.shows(&["its history couldn’t be cleared"]);
    w.click("removal-next");
    w.answer("clear_desktop_state", Ok(Value::Null));
    w.shows(&["Catalyst has been removed"]);
}

#[cfg(not(windows))]
#[test]
fn an_unfinished_removal_shows_its_details_and_comes_back() {
    let idle = || Ok(json!({"phase":"idle"}));
    let mut w = removing();
    w.ends(
        "run_cli",
        json!({"event":"result","ok":false,"message":"no"}),
    );
    w.answer("setup_status", idle());
    w.shows(&["Remove Catalyst", "Removal is incomplete."]);
    w.click("removal-diagnostics");
    w.answer("setup_status", idle());
    w.shows(&[
        "Protection · Removal details",
        "No setup recovery is pending.",
    ]);
    w.click("diagnostics-back");
    w.shows(&["Removal is incomplete.", "Resume removal"]);
}

#[test]
fn a_question_opens_its_answer_over_the_dialog_that_asks_it() {
    let mut w = working(Section::Settings);
    w.rt.update(|s, _| removal::begin(s));
    w.after(1.);
    assert_eq!(w.rt.state.owner.focused, Some("removal-cancel"));
    w.click("explain");
    w.after(1.);
    w.shows(&["Copies you exported separately stay where you saved them."]);
    assert_eq!(w.rt.state.owner.focused, Some("explain-done"));
    w.click("explain-done");
    w.after(1.);
    w.shows(&["Uninstall Catalyst?"]);
    assert!(!w.has("Copies you exported separately"));
}

/// Browser chats are still on, from a release that offered them.
fn watching() -> Window {
    let mut w = working(Section::Settings);
    w.rt.update(|s, _| {
        s.status["relay"] = json!({"consent":"granted","active":true,"providers":["codex"]});
        s.settings_tab = "relay".into();
    });
    w.settle();
    w
}
#[test]
fn browser_chats_can_be_turned_off_where_they_are_still_on() {
    let mut w = watching();
    w.shows(&["Browser chats", "Watching Codex"]);
    w.click("setting-relay");
    w.shows(&["Save to turn off"]);
    assert!(w.asked().is_empty(), "nothing changes before it is saved");
    w.rt.update(|s, _| crate::settings::save(s));
    w.settle();
    w.shows(&["Turn off browser chats?"]);
    w.click("relay-continue");
    let args = w.ends("run_cli", json!({"event":"result","ok":true}));
    assert_eq!(args, ["relay", "disable"]);
    let args = w.ends(
        "run_cli",
        json!({"relay":{"consent":"declined","active":false}}),
    );
    assert_eq!(args, ["status", "--summary"]);
    assert_eq!(w.asked().len(), 0);
    assert!(w.has("Browser chats"));
    assert!(!w.has("Couldn’t confirm the change."));
}
#[test]
fn browser_chats_are_not_offered_where_they_are_off() {
    let w = working(Section::Settings);
    assert!(!w.has("Browser chats"));
}

#[test]
fn an_agent_that_did_not_open_in_terminal_says_what_to_do() {
    let mut w = working(Section::Settings);
    w.rt.update(|s, _| terminal::open(s, "codex".into(), "/work/app".into()));
    let args = w.answer(
        "launch_bundled_agent",
        Err("Terminal could not open the coding session.".into()),
    );
    let expected = json!({"provider":"codex","workspace":"/work/app","external":false});
    assert_eq!(args, expected);
    let (why, todo, details) = terminal::explained(&w.rt.state).unwrap();
    assert!(why.starts_with("Catalyst opens Codex in Terminal"));
    assert!(todo.starts_with("Try again."));
    assert!(details.contains("open-agent-terminal") && details.contains("/work/app"));
}

#[cfg(not(windows))]
#[test]
fn removal_waits_for_an_unfinished_setup_or_pause() {
    let mut w = removing();
    w.ends(
        "run_cli",
        json!({"event":"error","code":"uninstall_protection_pending","message":"busy"}),
    );
    w.answer("setup_status", Ok(json!({"phase":"idle"})));
    w.shows(&["A protection change is unfinished."]);
    w.click("removal-next");
    assert_eq!(
        w.answer("change_protection_lifecycle", Ok(lifecycle("active"))),
        json!({"action":"resume"})
    );
    w.shows(&["Resume removal"]);
    w.click("removal-next");
    w.ends(
        "run_cli",
        json!({"event":"error","code":"setup_pending","message":"Setup is unfinished."}),
    );
    w.answer(
        "setup_status",
        Ok(json!({"phase":"recovery_required","message":"Codex was not restored."})),
    );
    w.shows(&["Codex was not restored. Then retry uninstall."]);
    w.click("removal-next");
    w.answer("retry_setup_recovery", Ok(json!({"phase":"rolled_back"})));
    w.shows(&["Resume removal"]);
}

/// Only the explanation, a copy that cannot do it, and Not now. Continue would
/// be the system's own prompt, so no test presses it.
#[cfg(not(windows))]
#[test]
fn an_administrator_step_is_explained_and_can_wait() {
    let step = json!({"event":"step","status":"needs_admin","name":"managed_hooks","plan":"/p","manual":["sudo x"]});
    let mut w = removing();
    w.say("run_cli", step.clone());
    w.ends(
        "run_cli",
        json!({"event":"result","ok":true,"pending_admin":true}),
    );
    w.shows(&[
        "Administrator approval needed",
        "so an agent can’t turn them off",
    ]);
    let refused = json!({"ready":false,"reason":"not signed"});
    w.answer("admin_readiness", Ok(refused));
    w.shows(&[
        "This copy of Catalyst can’t make system changes",
        "not signed",
    ]);
    assert!(w.rt.find("admin-continue").is_none());
    w.click("admin-close");
    w.shows(&["Removal is incomplete."]);
    assert!(!w.asked().contains(&"run_admin".to_owned()));
}

#[test]
fn a_guest_or_a_preview_shows_none_of_this() {
    let mut s = Desktop::default();
    s.scope = Route::Ready;
    s.guest = true;
    s.docs.insert("status", status());
    s.nav.go(Section::Settings);
    let mut rt = Runtime::new(s, view, (1000., 1400.), Env::new(false, 1.));
    rt.frame(0.);
    rt.settle_all();
    for key in [
        "protection-change",
        "backup-export",
        "backup-restore",
        "uninstall",
        "setting-notifications",
    ] {
        assert!(rt.find(key).is_none(), "{key}");
    }
    rt.update(|s, _| {
        s.own("x", "finish_onboarding", json!({}), |_, _| {
            panic!("nothing answers")
        });
        s.own_cli("y", &["uninstall"], None, |_, _| panic!("nothing answers"));
        backup::begin(s, true);
        connection::begin(s, "codex");
        assert!(!modal(s) && !s.owner.busy("x"));
    });
}
