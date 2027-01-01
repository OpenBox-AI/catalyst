use super::*;

fn signed_in(reached: &str) -> Window {
    let mut w = working(Section::Settings);
    w.rt.update(|s, _| organization::sign_in(s, "acme", None));
    w.settle();
    w.answer("prepare_cancellable_run", Ok(json!("one")));
    w.say("run_cancellable", json!({"event":"device_code","verification_uri":"https://login.invalid/","user_code":"AB-CD"}));
    w.shows(&["Finish signing in", "AB-CD"]);
    w.say(
        "run_cancellable",
        json!({"event":"saved_login","organization":reached}),
    );
    let args = w.ends("run_cancellable", json!({"event":"result","ok":true}));
    assert_eq!(args, ["auth"]);
    w
}

#[test]
fn signing_in_to_another_organization_links_nothing() {
    let w = signed_in("other");
    let why = organization::problem(&w.rt.state).unwrap();
    assert!(
        why.starts_with("You signed in to other, not acme."),
        "{why}"
    );
    assert!(w.asked().is_empty());
}

#[test]
fn an_organization_is_reviewed_linked_and_then_confirmed() {
    let mut w = signed_in("Acme");
    w.rt.update(|s, _| s.status["tools"][0]["governed"] = json!(false));
    w.settle();
    w.shows(&[
        "Review organization",
        "Pending",
        "Codex",
        "https://api.openbox.ai",
    ]);
    assert!(w.asked().is_empty(), "nothing changes before Confirm");
    w.click("organization-next");
    let args = w.ends("run_cli", json!({"event":"result","ok":true}));
    assert_eq!(args, ["init", "--provider", "codex"]);
    let args = w.ends("run_cli", json!({"event":"result","ok":true}));
    assert_eq!(args, ["auth", "--login"]);
    // Still personal: the organization's rules do not apply.
    w.ends("run_cli", status());
    w.shows(&["Codex still uses Personal mode."]);
    w.rt.update(|s, _| s.status["tools"][0]["governed"] = json!(true));
    w.settle();
    w.click("organization-next");
    w.ends("run_cli", json!({"event":"result","ok":true}));
    let mut linked = status();
    linked["mode"] = json!("cloud");
    w.ends("run_cli", linked);
    w.shows(&["Connected to Acme."]);
}

#[test]
fn leaving_an_organization_is_asked_first() {
    let mut w = working(Section::Settings);
    w.rt.update(|s, _| organization::disconnect(s));
    w.settle();
    w.shows(&[
        "Switch to the Personal plan?",
        "Codex is set up again in Personal mode.",
    ]);
    assert!(w.asked().is_empty());
    w.click("organization-next");
    let args = w.ends("run_cli", json!({"event":"result","ok":true}));
    assert_eq!(args, ["init", "--provider", "codex", "--standalone"]);
    assert!(!modal(&w.rt.state));
}

#[test]
fn one_more_agent_is_set_up_from_the_protection_page() {
    let mut w = working(Section::Agents);
    w.rt.update(|s, _| protect::protect(s, "muse"));
    let args = w.ends(
        "run_cli",
        json!({"event":"error","code":"x","message":"OpenBox could not write its hooks."}),
    );
    assert_eq!(args, ["init", "--provider", "muse", "--standalone"]);
    assert_eq!(
        protect::protect_error(&w.rt.state),
        Some("Catalyst could not write its hooks.")
    );
}

#[test]
fn a_finding_runs_its_own_fix() {
    let mut w = working(Section::Agents);
    let finding = json!({"fix":{"argv":["openbox","init","--json","--provider","codex"]}});
    w.rt.update(move |s, _| connection::repair(s, &finding));
    let args = w.ends("run_cli", json!({"event":"result","ok":true}));
    assert_eq!(args, ["init", "--provider", "codex"]);
}
