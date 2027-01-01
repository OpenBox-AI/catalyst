//! Signing in, proving a chat is checked, feedback, and what the window only
//! asks about.
use super::*;

#[test]
fn a_sign_in_takes_one_code_and_can_be_stopped() {
    let lab = Lab::new();
    let mut window = lab.set_up();
    let begin = |window: &mut Window, provider: &str| {
        let handle = window.ask("prepare_cancellable_run", json!({}))["ok"].take();
        let args = ["lms", "login", "--provider", provider, "--require-bundled"];
        let ask = json!({"handle":handle,"args":args,"stdin":null});
        let id = window.send("run_cancellable", ask);
        (handle, id)
    };
    let line = |id: u64, words: &'static str| {
        move |v: &Value| {
            let line = v["progress"]["line"].as_str();
            v["id"] == id && line.is_some_and(|line| line.contains(words))
        }
    };
    let (handle, id) = begin(&mut window, "claude-code");
    window.wait("the page", line(id, "paste_code"));
    let code = format!("code-{}", std::process::id());
    let submit = json!({"handle":handle,"code":code});
    let sent = window.ask("submit_claude_login_code", submit.clone());
    assert!(sent["error"].is_null(), "{sent}");
    assert!(window.reply(id)["error"].is_null());
    let length = fs::read_to_string(lab.at("code-length")).unwrap();
    assert_eq!(length, code.len().to_string());
    assert!(!lab.log().contains(&code), "the code stays off argv");
    let again = window.ask("submit_claude_login_code", submit);
    assert!(again["error"].is_string());

    let (handle, id) = begin(&mut window, "codex");
    window.wait("the page", line(id, "open_url"));
    let began = Instant::now();
    window.ask("cancel_cancellable_run", json!({"handle":handle}));
    window.reply(id);
    assert!(began.elapsed() < LONG, "the sign-in was stopped");

    // A command that is not a sign-in or a check never runs this way.
    let handle = window.ask("prepare_cancellable_run", json!({}))["ok"].take();
    let ask = json!({"handle":handle,"args":["uninstall"],"stdin":null});
    assert!(window.ask("run_cancellable", ask)["error"].is_string());
    window.quit();
}

/// With the developer's own copy, so that no Terminal window opens.
#[test]
fn a_fresh_chat_proves_an_agent_is_checked() {
    let lab = Lab::new();
    let mut window = lab.set_up();
    let ask = json!({"provider":"codex","workspace":null,"external":true});
    let begun = window.ask("launch_bundled_agent", ask);
    let folder = begun["ok"]["workspace"].as_str();
    assert!(folder.is_some_and(|f| f.ends_with("fresh")), "{begun}");
    let attempt = json!({"attempt":begun["ok"]["attempt"]});
    let proof = window.ask("bundled_protection_status", attempt.clone());
    assert_eq!(proof["ok"]["verified"], false, "{proof}");
    lab.tell("seen", "s1");
    let proof = window.ask("bundled_protection_status", attempt.clone());
    assert_eq!(proof["ok"], json!({"verified":true,"session_id":"s1"}));
    // Only an attempt with Catalyst's own copy can be opened again.
    let again = window.ask("restart_bundled_protection", attempt.clone());
    assert!(again["error"].is_string());
    let ended = window.ask("cancel_bundled_protection", attempt);
    assert!(ended["error"].is_null(), "{ended}");
    let odd = json!({"provider":"codex","workspace":"/tmp","external":true});
    let odd = window.ask("launch_bundled_agent", odd);
    assert_eq!(odd["error"], "Invalid coding session request.");
    window.quit();
}

#[test]
fn what_the_window_only_asks_about_is_answered() {
    let lab = Lab::new();
    let mut window = lab.set_up();
    let phase = |reply: &Value| reply["ok"]["phase"].as_str().map(str::to_owned);
    let end = Instant::now() + LONG;
    loop {
        // The app looks at the services by itself after setup.
        let status = window.ask("protection_lifecycle_status", json!({}));
        if phase(&status).as_deref() == Some("active") {
            break;
        }
        assert!(Instant::now() < end, "{status}");
        std::thread::sleep(Duration::from_millis(50));
    }
    let engine = window.ask("managed_engine_status", json!({}));
    assert!(engine["ok"]["state"].is_string(), "{engine}");
    let again = window.ask("retry_startup_upgrade", json!({}));
    assert_eq!(phase(&again).as_deref(), Some("ready"), "{again}");
    // Only the question. The step itself would raise a real prompt.
    let ready = window.ask("admin_readiness", json!({}));
    assert!(ready["ok"]["ready"].is_boolean(), "{ready}");
    // Nothing is left over, so there is nothing to ask an administrator for.
    let left = window.ask("remove_setup_admin_hooks", json!({}));
    assert_eq!(phase(&left).as_deref(), Some("complete"), "{left}");
    assert!(window.ask("cancel_backup", json!({}))["error"].is_null());
    let event = json!({"name":"app_opened","props":null});
    assert!(window.ask("analytics_track", event)["error"].is_null());
    let odd = json!({"name":"a path /work","props":null});
    assert!(window.ask("analytics_track", odd)["error"].is_string());
    window.ask("open_notification_settings", json!({}));
    let page = window.wait("settings", |v| v["signal"] == "url");
    let page = page["url"].as_str().unwrap();
    assert!(page.ends_with("?id=ai.openbox.rune.test"), "{page}");
    window.quit();
}

#[test]
fn the_installed_helper_is_replaced_only_by_this_apps_own() {
    let lab = Lab::new();
    let mut window = lab.set_up();
    let own = fs::read(lab.at("app/openbox")).unwrap();
    let installed = lab.at(".local/bin/openbox");
    for command in ["use_bundled_cli", "update_provider_cli"] {
        let view = window.ask(command, json!({}));
        assert!(view["error"].is_null(), "{command}: {view}");
        assert!(fs::read(&installed).unwrap() == own, "{command}");
    }
    let status = window.ask("install_status", json!({}));
    assert!(status["error"].is_null(), "{status}");
    window.quit();
}

#[test]
fn a_download_can_be_stopped() {
    let lab = Lab::new();
    let mut window = lab.set_up();
    lab.tell("slow", "download");
    window.ask("start_runtime_download", json!({"provider":"codex"}));
    let reply = window.ask("cancel_runtime_download", json!({"provider":"codex"}));
    assert!(reply["error"].is_null(), "{reply}");
    let end = window.wait("end", |v| {
        let phase = v["payload"]["phase"].as_str();
        matches!(phase, Some("cancelled" | "ready" | "failed"))
    });
    assert_eq!(end["payload"]["phase"], "cancelled");
    window.quit();
}

/// Feedback changes nothing on the computer, so a guest may send it as well.
/// Without an address this build offers none and watches no shortcut.
#[test]
fn feedback_goes_only_where_this_build_says() {
    use std::io::Read;
    let lab = Lab::new();
    lab.tell("guest", "");
    let mut window = Window::new(&lab);
    let id = window.send("feedback", json!({}));
    assert_eq!(window.reply(id)["ok"]["enabled"], false);
    assert!(!window.kept.iter().any(|v| v["signal"] == "shortcut"));
    window.quit();

    let server = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let place = format!("http://{}/", server.local_addr().unwrap());
    let heard = std::thread::spawn(move || {
        let (mut stream, _) = server.accept().unwrap();
        let mut all = Vec::new();
        let mut part = [0; 4096];
        while !String::from_utf8_lossy(&all).contains("\"images\":[]}") {
            let n = stream.read(&mut part).unwrap();
            assert!(n > 0, "the note was cut off");
            all.extend_from_slice(&part[..n]);
        }
        let body = "{\"ok\":true}";
        write!(
            stream,
            "HTTP/1.1 200 OK\r\ncontent-type: application/json\r\ncontent-length: {}\r\n\r\n{body}",
            body.len()
        )
        .unwrap();
        String::from_utf8(all).unwrap()
    });
    let mut window = Window::with(&lab, &[("OPENBOX_FEEDBACK_URL", &place)]);
    let id = window.send("feedback", json!({}));
    assert_eq!(window.reply(id)["ok"]["enabled"], true);
    let keys = window.wait("shortcut", |v| v["signal"] == "shortcut");
    assert_eq!(keys["keys"], "Shift+CmdOrCtrl+F");
    let empty = window.send("feedback_send", json!({"message":" "}));
    assert_eq!(window.reply(empty)["error"], "Write a message first.");
    let note = json!({"message":"It broke","kind":"broke","include_versions":false});
    let id = window.send("feedback_send", note);
    let reply = window.reply(id);
    assert!(reply["error"].is_null(), "{reply}");
    let sent = heard.join().unwrap();
    assert!(sent.contains("\"message\":\"It broke\""), "{sent}");
    assert!(sent.contains("\"app_version\":\"\""), "{sent}");
    window.quit();
}
