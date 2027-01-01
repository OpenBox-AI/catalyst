use super::*;
use crate::disclosures::ANALYTICS_NOTICE;

fn setup(w: &mut Window, state: Value) {
    w.hear("openbox://setup", state)
}
/// Past both pages that change nothing.
fn started() -> Window {
    let mut w = choosing(prerequisites());
    w.click("setup-next");
    w.shows(&["Allow background checks?", ANALYTICS_NOTICE]);
    assert!(w.asked().iter().all(|a| a != "finish_onboarding"));
    w.click("setup-continue");
    w
}

#[test]
fn setup_asks_shows_each_stage_and_ends_in_the_main_window() {
    let mut w = started();
    w.shows(&["Preparing local checks", "Getting ready"]);
    setup(
        &mut w,
        json!({"phase":"running","jev":{"received":120_000_000u64,"total":480_000_000u64},
        "progress":{"done":1,"total":6,"label":"Preparing local checks"}}),
    );
    w.shows(&["Downloading local checks", "120 MB of 480 MB"]);
    setup(
        &mut w,
        json!({"phase":"running","progress":{"done":3,"total":6,"label":"Turning on checks"}}),
    );
    w.shows(&["Turning on Catalyst", "Catalyst is connecting Codex."]);
    let mut done = prerequisites();
    done["tools"][0]["governed"] = json!(true);
    done["setup_complete"] = json!(true);
    let state = json!({"phase":"complete","mode":"standalone"});
    let asked = w.answer("finish_onboarding", Ok(state));
    assert_eq!(
        asked["request"],
        json!({"providers":["codex"],"mode":"standalone","organization":null,
            "default_model":{"provider":"codex","model":"gpt-6","effort":"default"},
            "notifications":true,"analytics":true})
    );
    w.shows(&[
        "Catalyst is activated",
        "Checks are on for Codex.",
        "Waiting for Codex’s first action…",
    ]);
    w.answer("setup_prerequisites", Ok(done));

    // The first action is looked for every few seconds, and only then named.
    w.after(1.);
    let args = w.ends("run_cli", json!({"sessions":[]}));
    assert_eq!(args, ["session", "list", "--all"]);
    w.after(61.);
    w.shows(&["Nothing yet. Send a message in Codex, or open the Workspace."]);
    // A chat from before setup finished is no sign of it.
    let chat = |at: &str| json!({"sessions":[{"tool":"codex","updated_at":at}]});
    w.ends("run_cli", chat("2026-01-02T03:04:05Z"));
    w.shows(&["Nothing yet. Send a message in Codex, or open the Workspace."]);
    w.after(66.);
    w.ends("run_cli", chat("2999-01-02T03:04:05Z"));
    w.shows(&["We can see Codex."]);
    w.click("setup-overview");
    assert!(w.rt.state.scope == Route::Ready && !w.rt.state.in_setup);
}

#[test]
fn analytics_turned_off_earlier_stay_off() {
    let mut w = choosing(prerequisites());
    w.rt.state
        .docs
        .insert("status", json!({"analytics":{"consent":"declined"}}));
    w.click("setup-next");
    w.shows(&["Allow background checks?"]);
    assert!(!w.has(ANALYTICS_NOTICE));
    w.click("setup-continue");
    let asked = w.answer(
        "finish_onboarding",
        Ok(json!({"phase":"complete","mode":"standalone"})),
    );
    assert_eq!(asked["request"]["analytics"], false);
}
#[test]
fn the_password_is_announced_first_and_not_now_is_passed_on() {
    let mut w = started();
    setup(&mut w, json!({"phase":"running","awaiting_admin":"hooks"}));
    w.shows(&[
        "Allow administrator access",
        "needs an administrator’s approval",
    ]);
    w.click("setup-admin-no");
    assert_eq!(
        w.answer("answer_admin_access", Ok(Value::Null)),
        json!({"allow":false})
    );
    // It cannot be answered twice while setup reacts.
    w.click("setup-admin-yes");
    assert!(!w.asked().contains(&"answer_admin_access".to_owned()));
    let state = json!({"phase":"rolled_back","message":"","admin_failure":
        {"kind":"cancelled","detail":"(-128)","may_have_applied":false}});
    w.answer("finish_onboarding", Ok(state));
    w.shows(&[
        "Permission declined",
        "No background checks were enabled.",
        "The administrator step made no changes",
    ]);
    w.click("setup-retry");
    w.shows(&["Allow background checks?"]);
}

#[test]
fn a_failure_says_what_was_left_and_can_be_cleaned_up() {
    let mut w = started();
    let state = json!({"phase":"rolled_back","message":"","error":"Codex settings could not be written.",
        "admin_cleanup":["codex"],"events":[{"event":"step","name":"hooks","status":"failed","detail":"codex"}]});
    w.answer("finish_onboarding", Ok(state));
    w.shows(&[
        "Setup couldn’t finish",
        "Codex settings could not be written.",
        "Catalyst’s checks for Codex are still installed",
    ]);
    w.click("setup-steps");
    w.shows(&["hooks"]);
    w.click("setup-remove-checks");
    let state =
        json!({"phase":"rolled_back","message":"","error":"Codex settings could not be written."});
    w.answer("remove_setup_admin_hooks", Ok(state));
    assert!(!w.has("still installed"));
    w.shows(&["Changes from this attempt were restored."]);
}

#[test]
fn every_kind_of_administrator_failure_has_its_own_words() {
    for (kind, title) in [
        ("not_admin", "This account can’t approve the install"),
        (
            "engine_signature",
            "This copy of Catalyst can’t finish setup",
        ),
        ("apply_failed", "Catalyst’s checks couldn’t be installed"),
        ("failed", "The administrator step couldn’t start"),
    ] {
        let mut w = started();
        let state = json!({"phase":"rolled_back","admin_failure":
            {"kind":kind,"detail":"raw","may_have_applied":true}});
        w.answer("finish_onboarding", Ok(state));
        w.shows(&[title, "Some changes may already be in place."]);
    }
}

#[test]
fn a_lost_answer_never_counts_as_rolled_back() {
    let mut w = started();
    w.answer("finish_onboarding", Err("the channel closed".into()));
    w.answer("setup_status", Err("the channel closed".into()));
    w.shows(&[
        "Setup was interrupted",
        "We couldn’t tell whether setup finished.",
    ]);
    w.click("setup-recover");
    w.answer(
        "retry_setup_recovery",
        Ok(json!({"phase":"rolled_back","message":""})),
    );
    w.shows(&["Setup couldn’t finish"]);
}

#[test]
fn cancelling_returns_to_the_agents_once_everything_is_back() {
    let mut w = started();
    w.click("setup-cancel");
    setup(&mut w, json!({"phase":"rolling_back"}));
    w.shows(&["Restoring your settings"]);
    assert!(w.rt.find("setup-cancel").is_none());
    w.answer(
        "cancel_setup",
        Ok(json!({"phase":"rolled_back","message":""})),
    );
    w.shows(&["Choose your agents"]);
}

#[test]
fn an_agent_is_downloaded_signed_in_and_checked_before_setup_goes_on() {
    let mut w = choosing(own_copy(false, false));
    w.shows(&["Not installed on this"]);
    // It was selected before. Ticking it again is what downloads it.
    w.click("agent-codex");
    w.click("agent-codex");
    assert_eq!(
        w.answer(
            "start_runtime_download",
            Ok(json!({"phase":"downloading","received":0,"total":10}))
        ),
        json!({"provider":"codex"})
    );
    w.hear(
        "openbox://agent-download",
        json!({"provider":"codex","phase":"downloading","received":4,"total":10}),
    );
    w.shows(&["Downloading…", "40%"]);
    w.click("agent-download-cancel-codex");
    w.answer("cancel_runtime_download", Ok(Value::Null));
    w.hear(
        "openbox://agent-download",
        json!({"provider":"codex","phase":"cancelling","received":4,"total":10}),
    );
    w.shows(&["Cancelling…"]);
    w.hear(
        "openbox://agent-download",
        json!({"provider":"codex","phase":"failed","error":"The network went away."}),
    );
    w.shows(&["Couldn’t download", "The network went away."]);
    w.hear(
        "openbox://agent-download",
        json!({"provider":"codex","phase":"ready","received":10,"total":10}),
    );
    w.answer("setup_prerequisites", Ok(own_copy(true, false)));
    w.shows(&["Signed out"]);

    w.click("agent-sign-in-codex");
    w.answer("prepare_cancellable_run", Ok(json!("one")));
    w.say("run_cancellable", json!({"event":"device_code","verification_uri":"https://login.invalid/","user_code":"AB-CD"}));
    w.shows(&[
        "AB-CD",
        "https://login.invalid/",
        "Waiting for the sign-in in your browser…",
    ]);
    let args = w.ends("run_cancellable", json!({"event":"result","ok":true}));
    assert_eq!(
        args,
        ["lms", "login", "--provider", "codex", "--require-bundled"]
    );
    w.answer("setup_prerequisites", Ok(own_copy(true, true)));
    w.shows(&["Signed in · Ready"]);

    // The model has to answer first. A wrong account is not good enough.
    w.click("setup-next");
    w.shows(&["Checking the model…"]);
    w.answer("prepare_cancellable_run", Ok(json!("two")));
    let reply = |mode: &str| {
        json!({"event":"result","ok":true,"verified":true,"auth_mode":mode,
        "runtime_source":"bundled","provider":"codex","model":"gpt-6","subscription_verified":true})
    };
    w.ends("run_cancellable", reply("api_key"));
    w.shows(&[
        "Choose your agents",
        "Couldn’t confirm your plan covers this model",
    ]);
    w.click("setup-next");
    w.answer("prepare_cancellable_run", Ok(json!("three")));
    let args = w.ends("run_cancellable", reply("subscription"));
    assert_eq!(args[..2], ["lms", "verify"]);
    assert_eq!(args.last().unwrap(), "--require-bundled");
    w.shows(&["Allow background checks?", "Everything’s ready to turn on."]);
}

#[test]
fn a_sign_in_can_be_stopped_and_a_code_is_never_kept() {
    let mut doc = own_copy(true, false);
    doc["tools"][0]["provider"] = json!("claude-code");
    doc["checker_options"][0]["provider"] = json!("claude-code");
    let mut w = choosing(doc);
    w.click("agent-sign-in-claude-code");
    w.answer("prepare_cancellable_run", Ok(json!("one")));
    w.say(
        "run_cancellable",
        json!({"event":"open_url","url":"https://login.invalid/a"}),
    );
    w.say(
        "run_cancellable",
        json!({"event":"paste_code","url":"https://login.invalid/b"}),
    );
    w.shows(&[
        "If Claude asks you to copy a code, paste it here.",
        "Open code page",
    ]);
    w.type_in("agent-code", "typed-here");
    w.click("agent-code-submit");
    let asked = w.answer("submit_claude_login_code", Ok(Value::Null));
    assert_eq!(asked, json!({"handle":"one","code":"typed-here"}));
    w.shows(&["Finishing Claude Code sign-in…"]);
    assert!(!w.has("typed-here"));

    w.click("agent-sign-in-cancel-claude-code");
    assert_eq!(
        w.answer("cancel_cancellable_run", Ok(Value::Null)),
        json!({"handle":"one"})
    );
    w.answer("run_cancellable", Err("cancelled".into()));
    w.shows(&["The sign-in was canceled."]);
}

#[test]
fn an_earlier_setup_is_put_back_before_a_new_one() {
    let mut w = Window::new(|s| {
        s.owner.startup = json!({"phase":"ready"});
        crate::setup::live::recover(s)
    });
    let state =
        json!({"phase":"recovery_required","message":"Restoring Codex settings did not finish."});
    assert_eq!(
        w.answer("setup_status", Ok(state)),
        json!({"checkRecovery":true})
    );
    w.shows(&[
        "Setup was interrupted",
        "Restoring Codex settings did not finish.",
    ]);
    w.click("setup-recover");
    w.answer("retry_setup_recovery", Err("The helper is busy.".into()));
    w.shows(&["The helper is busy."]);
}

#[test]
fn a_reconnect_keeps_its_organization_and_asks_which_one() {
    let mut doc = prerequisites();
    doc["mode"] = json!("cloud");
    doc["tools"][0]["governed"] = json!(true);
    let mut w = choosing(doc);
    w.shows(&["Organization ID", "Enter your organization ID."]);
    w.type_in("setup-organization", "acme");
    w.click("setup-next");
    w.click("setup-continue");
    setup(
        &mut w,
        json!({"phase":"awaiting_browser","browser":{"url":"https://login.invalid/","code":"AB-CD"}}),
    );
    w.shows(&["Sign in to your organization in your browser", "AB-CD"]);
    let asked = w.answer(
        "finish_onboarding",
        Ok(json!({"phase":"rolled_back","message":""})),
    );
    assert_eq!(asked["request"]["mode"], "org");
    assert_eq!(asked["request"]["organization"]["organization"], "acme");
    assert_eq!(
        asked["request"]["organization"]["backend_url"],
        "https://api.openbox.ai"
    );
}
