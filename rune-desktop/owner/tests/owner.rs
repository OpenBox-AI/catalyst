//! The shipping setup, protection, backup and update source, run whole in a
//! throwaway home. The CLI is a stand-in, no system prompt can appear, and
//! nothing outside the home is written.
#![cfg(target_os = "macos")]
use serde_json::{json, Value};
use std::{
    fs,
    io::{BufRead, BufReader, Write},
    os::unix::fs::PermissionsExt,
    path::PathBuf,
    process::{Child, ChildStdin, Command, Stdio},
    sync::mpsc::{channel, Receiver},
    time::{Duration, Instant},
};

#[path = "parts/asking.rs"]
mod asking;

const LONG: Duration = Duration::from_secs(20);

struct Lab {
    folder: tempfile::TempDir,
}
impl Lab {
    fn new() -> Self {
        let folder = tempfile::tempdir().unwrap();
        let built = std::env::current_exe().unwrap();
        let examples = built.ancestors().nth(2).unwrap().join("examples");
        let lab = Self { folder };
        fs::write(lab.at("only-for-tests"), "").unwrap();
        fs::create_dir(lab.at("app")).unwrap();
        for (from, to) in [("window", "app/window"), ("cli", "app/openbox")] {
            fs::copy(examples.join(from), lab.at(to)).expect("build the examples first");
        }
        // The confirmation helper only has to be there.
        let helper = lab.at("app/openbox-confirm");
        fs::write(&helper, "#!/bin/sh\nexit 1\n").unwrap();
        fs::set_permissions(&helper, fs::Permissions::from_mode(0o755)).unwrap();
        lab
    }
    fn at(&self, path: &str) -> PathBuf {
        self.folder.path().canonicalize().unwrap().join(path)
    }
    fn tell(&self, name: &str, value: &str) {
        fs::write(self.at(name), value).unwrap();
    }
    fn forget(&self, name: &str) {
        fs::remove_file(self.at(name)).unwrap();
    }
    fn log(&self) -> String {
        fs::read_to_string(self.at("log")).unwrap_or_default()
    }
    fn receipt(&self) -> bool {
        self.at("state/setup-complete.json").exists()
    }
    fn installed(&self) -> bool {
        self.at(".local/bin/openbox").exists()
    }
    /// The app opens, and has checked what a start checks.
    fn open(&self) -> Window {
        let mut window = Window::new(self);
        window.send("start", json!({"deliberate":true}));
        window.heard("openbox://startup-upgrade", |p| {
            matches!(p["phase"].as_str(), Some("ready" | "blocked"))
        });
        window
    }
    /// The app after a finished setup.
    fn set_up(&self) -> Window {
        let mut window = self.open();
        window.ask("setup_prerequisites", json!({"completed":false}));
        let done = window.finish("standalone");
        assert_eq!(done["ok"]["phase"], "complete", "{done}");
        window
    }
}

struct Window {
    child: Child,
    input: Option<ChildStdin>,
    said: Receiver<Value>,
    /// Everything heard that was not being waited for.
    kept: Vec<Value>,
    next: u64,
}
impl Window {
    fn new(lab: &Lab) -> Self {
        Self::with(lab, &[])
    }
    /// With more in its environment.
    fn with(lab: &Lab, more: &[(&str, &str)]) -> Self {
        let mut child = Command::new(lab.at("app/window"))
            .env_clear()
            .env("HOME", lab.at(""))
            .env("PATH", "/usr/bin:/bin")
            .env("TMPDIR", lab.at(""))
            .envs(more.iter().copied())
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .spawn()
            .unwrap();
        let (tx, said) = channel();
        let out = child.stdout.take().unwrap();
        std::thread::spawn(move || {
            for line in BufReader::new(out).lines().map_while(Result::ok) {
                if tx.send(serde_json::from_str(&line).unwrap()).is_err() {
                    return;
                }
            }
        });
        let input = child.stdin.take();
        Self {
            child,
            input,
            said,
            kept: Vec::new(),
            next: 0,
        }
    }
    fn send(&mut self, command: &str, args: Value) -> u64 {
        self.next += 1;
        let line = json!({"id":self.next,"command":command,"args":args});
        writeln!(self.input.as_mut().unwrap(), "{line}").unwrap();
        self.next
    }
    fn wait(&mut self, what: &str, found: impl Fn(&Value) -> bool) -> Value {
        if let Some(i) = self.kept.iter().position(&found) {
            return self.kept.remove(i);
        }
        let end = Instant::now() + LONG;
        loop {
            let left = end.saturating_duration_since(Instant::now());
            let Ok(value) = self.said.recv_timeout(left) else {
                panic!("no {what}; heard {:#?}", self.kept)
            };
            if found(&value) {
                return value;
            }
            self.kept.push(value);
        }
    }
    fn reply(&mut self, id: u64) -> Value {
        self.wait("reply", |v| v["id"] == id && v.get("progress").is_none())
    }
    /// Asks again while a check from the start still holds what it needs.
    fn ask(&mut self, command: &str, args: Value) -> Value {
        let end = Instant::now() + Duration::from_secs(5);
        loop {
            let id = self.send(command, args.clone());
            let reply = self.reply(id);
            let busy = reply["error"]
                .as_str()
                .is_some_and(|e| e.contains("is busy") || e.contains("operation is in progress"));
            if !busy || Instant::now() > end {
                return reply;
            }
            std::thread::sleep(Duration::from_millis(50));
        }
    }
    fn finish(&mut self, mode: &str) -> Value {
        self.ask("finish_onboarding", json!({"request":request(mode)}))
    }
    fn heard(&mut self, event: &str, found: impl Fn(&Value) -> bool) -> Value {
        self.wait(event, |v| v["event"] == event && found(&v["payload"]))["payload"].take()
    }
    fn stage(&mut self, label: &str) {
        self.heard("openbox://setup", |p| p["progress"]["label"] == label);
    }
    fn quit(mut self) {
        drop(self.input.take());
        self.wait("end", |v| v["signal"] == "ended");
        assert!(self.child.wait().unwrap().success());
    }
}
impl Drop for Window {
    fn drop(&mut self) {
        drop(self.input.take());
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

fn request(mode: &str) -> Value {
    let organization = json!({"backend_url":"https://api.example.invalid",
        "core_url":"https://core.example.invalid","organization":"team"});
    json!({"providers":["codex"],"mode":mode,
        "default_model":{"provider":"codex","model":"m1","effort":"low"},
        "organization":if mode == "org" { organization } else { Value::Null },
        "notifications":true,"analytics":false})
}

#[test]
fn setup_installs_and_checks_the_chosen_agent_and_a_later_start_knows_it() {
    let lab = Lab::new();
    lab.tell("jev", "1");
    let mut window = lab.open();
    let before = window.ask("setup_prerequisites", json!({"completed":false}));
    assert_eq!(before["ok"]["setup_complete"], false);
    assert!(!lab.installed(), "looking installs nothing");

    let done = window.finish("standalone");
    assert_eq!(done["ok"]["phase"], "complete", "{done}");
    let progress = &done["ok"]["progress"];
    assert_eq!(progress["done"], progress["total"]);
    assert!(lab.installed() && lab.receipt());
    // The window heard each stage, and how far the model had come.
    window.stage("Preparing Codex");
    window.heard("openbox://setup", |p| p["jev"]["total"] == 3);
    let log = lab.log();
    let steps: Vec<_> = log
        .lines()
        .filter_map(|l| l.strip_prefix("step "))
        .collect();
    assert_eq!(
        steps,
        [
            "lms migrate",
            "init --provider codex --standalone",
            "config set",
            "analytics disable",
            "admin-hooks-plan"
        ]
    );
    window.quit();

    let mut window = lab.open();
    let after = window.ask("setup_prerequisites", json!({"completed":false}));
    assert_eq!(after["ok"]["setup_complete"], true, "{after}");
    window.quit();
}

#[test]
fn an_organization_signs_in_through_the_browser() {
    let lab = Lab::new();
    let mut window = lab.open();
    window.ask("setup_prerequisites", json!({"completed":false}));
    // An address that could be read on the way is refused at once.
    let mut open = request("org");
    open["organization"]["backend_url"] = json!("http://api.example.invalid");
    let reply = window.ask("finish_onboarding", json!({"request":open}));
    assert!(reply["error"].is_string(), "{reply}");

    let id = window.send("finish_onboarding", json!({"request":request("org")}));
    let shown = window.heard("openbox://setup", |p| p["phase"] == "awaiting_browser");
    assert_eq!(shown["browser"]["url"], "https://login.invalid/device");
    assert_eq!(shown["browser"]["code"], "ABCD-EFGH");
    let done = window.reply(id);
    assert_eq!(done["ok"]["phase"], "complete", "{done}");
    assert_eq!(done["ok"]["mode"], "org");
    window.quit();
}

#[test]
fn whatever_goes_wrong_puts_everything_back() {
    for (broken, why) in [
        ("init", "Codex settings could not be written."),
        ("verify", "Codex isn’t being checked yet."),
    ] {
        let lab = Lab::new();
        lab.tell("break", broken);
        let mut window = lab.open();
        window.ask("setup_prerequisites", json!({"completed":false}));
        let failed = window.finish("standalone");
        assert_eq!(failed["ok"]["phase"], "rolled_back", "{failed}");
        assert_eq!(failed["ok"]["error"], why);
        assert!(!lab.installed() && !lab.receipt(), "{broken}");
        // It can be tried again.
        lab.forget("break");
        let done = window.finish("standalone");
        assert_eq!(done["ok"]["phase"], "complete", "{done}");
        window.quit();
    }
}

#[test]
fn a_recovery_that_failed_is_kept_and_offered_again_after_a_restart() {
    let lab = Lab::new();
    lab.tell("break", "rollback");
    lab.tell("slow", "config");
    let mut window = lab.open();
    window.ask("setup_prerequisites", json!({"completed":false}));
    let id = window.send(
        "finish_onboarding",
        json!({"request":request("standalone")}),
    );
    window.stage("Saving your default model");
    window.ask("cancel_setup", json!({}));
    let stopped = window.reply(id);
    assert_eq!(stopped["ok"]["phase"], "recovery_required", "{stopped}");
    window.quit();

    lab.forget("break");
    let mut window = lab.open();
    let state = window.ask("setup_status", json!({"checkRecovery":true}));
    assert_eq!(state["ok"]["phase"], "recovery_required", "{state}");
    assert!(window.finish("standalone")["error"].is_string());
    let state = window.ask("retry_setup_recovery", json!({}));
    assert_eq!(state["ok"]["phase"], "rolled_back", "{state}");
    assert!(!lab.installed());
    window.quit();
}

#[test]
fn a_saved_setup_whose_answer_was_lost_is_not_undone() {
    let lab = Lab::new();
    lab.tell("break", "commit-reply");
    let mut window = lab.open();
    window.ask("setup_prerequisites", json!({"completed":false}));
    let done = window.finish("standalone");
    assert_eq!(done["ok"]["phase"], "complete", "{done}");
    assert!(!lab.log().contains("rollback"));
    window.quit();
}

#[test]
fn saying_not_now_to_the_administrator_step_undoes_setup_without_a_prompt() {
    let lab = Lab::new();
    lab.tell("administrator", "1");
    let mut window = lab.open();
    window.ask("setup_prerequisites", json!({"completed":false}));
    let id = window.send(
        "finish_onboarding",
        json!({"request":request("standalone")}),
    );
    window.heard("openbox://setup", |p| p["awaiting_admin"] == "hooks");
    window.ask("answer_admin_access", json!({"allow":false}));
    let stopped = window.reply(id);
    assert_eq!(stopped["ok"]["phase"], "rolled_back", "{stopped}");
    assert_eq!(stopped["ok"]["admin_failure"]["kind"], "cancelled");
    assert_eq!(stopped["ok"]["admin_failure"]["prompted"], false);
    assert!(!lab.installed());
    let late = window.ask("answer_admin_access", json!({"allow":false}));
    assert!(late["error"].is_string());
    window.quit();
}

#[test]
fn pausing_holds_until_resumed_and_the_next_start_resumes_by_itself() {
    let lab = Lab::new();
    let mut window = lab.set_up();
    let change = |window: &mut Window, action: &str| {
        window.ask("change_protection_lifecycle", json!({"action":action}))
    };
    let paused = change(&mut window, "pause");
    assert_eq!(paused["ok"]["phase"], "paused", "{paused}");
    let resumed = change(&mut window, "resume");
    assert_eq!(resumed["ok"]["phase"], "active", "{resumed}");
    assert!(change(&mut window, "stop")["error"].is_string());
    lab.tell("break", "pause");
    let failed = change(&mut window, "pause");
    assert_eq!(failed["ok"]["phase"], "active");
    assert_eq!(failed["ok"]["message"], "A service did not answer.");
    lab.forget("break");
    change(&mut window, "pause");
    window.quit();

    // The developer opens the app again.
    let mut window = lab.open();
    window.wait("resume", |v| {
        v["signal"] == "protection" && v["status"]["phase"] == "active"
    });
    window.quit();
}

#[test]
fn a_repackaged_app_brings_the_installed_helper_up_to_date() {
    let lab = Lab::new();
    lab.set_up().quit();
    let installed = lab.at(".local/bin/openbox");
    // The same version with other contents.
    let mut bytes = fs::read(lab.at("app/openbox")).unwrap();
    bytes.extend_from_slice(b"repackaged");
    fs::write(lab.at("app/openbox"), &bytes).unwrap();
    let mut window = lab.open();
    let status = window.ask("startup_upgrade_status", json!({}));
    assert_eq!(status["ok"]["phase"], "ready", "{status}\n{}", lab.log());
    window.quit();
    assert!(fs::read(&installed).unwrap() == bytes, "{}", lab.log());
    assert!(!lab.at(".openbox/desktop-upgrade-pending.json").exists());
}

#[test]
fn the_managed_engine_is_updated_only_when_asked() {
    let lab = Lab::new();
    let mut window = lab.set_up();
    lab.tell("engine", "available");
    let mut reconcile = |update: bool| {
        window.ask(
            "reconcile_managed_engine",
            json!({"update":update,"recover":false}),
        )
    };
    let looked = reconcile(false);
    assert_eq!(looked["ok"]["state"], "available", "{looked}");
    let updated = reconcile(true);
    assert_eq!(updated["ok"]["state"], "current", "{updated}");
    window.quit();
}

#[test]
fn an_agent_downloads_with_progress() {
    let lab = Lab::new();
    let mut window = lab.set_up();
    let started = window.ask("start_runtime_download", json!({"provider":"codex"}));
    assert_eq!(started["ok"]["phase"], "downloading", "{started}");
    let about = |v: &Value| v["payload"]["provider"] == "codex";
    window.wait("progress", |v| about(v) && v["payload"]["received"] == 200);
    window.wait("end", |v| about(v) && v["payload"]["phase"] == "ready");
    let all = window.ask("runtime_downloads", json!({}));
    assert_eq!(all["ok"][0]["phase"], "ready");
    let odd = window.ask("start_runtime_download", json!({"provider":"other"}));
    assert!(odd["error"].is_string());
    window.quit();
}

#[test]
fn a_backup_is_written_read_back_and_restored() {
    let lab = Lab::new();
    let mut window = lab.set_up();
    // Any words do; these differ on every run.
    let words = format!("run {}", std::process::id());
    let saved = window.ask(
        "export_backup",
        json!({"passphrase":words,"appearance":"dark"}),
    );
    assert_eq!(saved["ok"], "saved", "{saved}");
    let name = fs::read_dir(lab.at(""))
        .unwrap()
        .filter_map(|e| e.ok()?.file_name().into_string().ok())
        .find(|n| n.starts_with("openbox-backup-") && n.ends_with(".zip"))
        .expect("the backup file");
    let mode = fs::metadata(lab.at(&name)).unwrap().permissions().mode();
    assert_eq!(mode & 0o077, 0, "only its owner may read it");
    fs::rename(lab.at(&name), lab.at("backup.zip")).unwrap();

    assert_eq!(window.ask("choose_backup", json!({}))["ok"], "selected");
    let other = window.ask("preview_backup", json!({"passphrase":"other words"}));
    assert!(other["error"].is_string(), "{other}");
    let review = window.ask("preview_backup", json!({"passphrase":words}));
    assert_eq!(review["ok"]["sessions"], 4, "{review}");
    let mut apply = |handle: Value| {
        window.ask(
            "apply_backup",
            json!({"request":{"handle":handle,"keepRetention":true}}),
        )
    };
    let stale = apply(json!("11111111-1111-4111-8111-111111111111"));
    assert_eq!(stale["error"], "preview_changed");
    let applied = apply(review["ok"]["handle"].clone());
    assert_eq!(applied["ok"]["status"], "restored", "{applied}");
    assert!(!lab.log().contains(&words), "the words stay off argv");
    window.quit();
}

#[test]
fn an_interrupted_restore_holds_everything_else() {
    let lab = Lab::new();
    lab.set_up().quit();
    lab.tell("break", "recover");
    let mut window = lab.open();
    let status = window.ask("backup_status", json!({}));
    assert_eq!(status["ok"]["recoveryRequired"], true, "{status}");
    for (command, args) in [
        (
            "finish_onboarding",
            json!({"request":request("standalone")}),
        ),
        ("start_runtime_download", json!({"provider":"codex"})),
        (
            "run_cli",
            json!({"args":["safety","preset","recommended"],"stdin":null}),
        ),
    ] {
        let reply = window.ask(command, args);
        assert!(reply["error"].is_string(), "{command}: {reply}");
    }
    lab.forget("break");
    let status = window.ask("recover_backup", json!({}));
    assert_eq!(status["ok"]["recoveryRequired"], false, "{status}");
    window.quit();
}

#[test]
fn update_now_fetches_installs_and_relaunches_without_another_question() {
    let lab = Lab::new();
    lab.tell("feed", "0.4.0\nthe new app");
    let mut window = lab.set_up();
    window.send("check_for_updates", json!({}));
    let offer = window.heard("openbox://update", |p| p["phase"] == "available");
    assert_eq!(offer["version"], "0.4.0");
    window.wait("news", |v| {
        v["signal"] == "notify" && v["title"] == "Catalyst 0.4.0 is available"
    });
    assert!(!lab.at("feed.installed").exists(), "it waits for an answer");
    window.ask("update_choose", json!({"choice":"install"}));
    window.wait("restart", |v| {
        v["signal"] == "exit" && v["relaunch"] == true
    });
    let placed = fs::read_to_string(lab.at("feed.installed")).unwrap();
    assert_eq!(placed, "the new app");
    window.quit();
}

#[test]
fn an_update_held_back_by_a_chat_says_why_and_installs_when_asked_again() {
    let lab = Lab::new();
    lab.tell("feed", "0.4.0\nthe new app");
    lab.tell("chatting", "");
    let mut window = lab.set_up();
    window.send("check_for_updates", json!({}));
    window.heard("openbox://update", |p| p["phase"] == "available");
    window.ask("update_choose", json!({"choice":"install"}));
    let held = window.heard("openbox://update", |p| p["phase"] == "ready");
    assert_eq!(held["reason"], "A chat is still working.");
    assert!(!lab.at("feed.installed").exists());
    lab.forget("chatting");
    window.send("update_install", json!({}));
    window.wait("restart", |v| {
        v["signal"] == "exit" && v["relaunch"] == true
    });
    assert!(lab.at("feed.installed").exists());
    window.quit();
}

#[test]
fn a_damaged_update_is_never_installed_and_a_skipped_one_is_remembered() {
    let lab = Lab::new();
    lab.tell("feed", "0.4.0\ndamaged");
    let mut window = lab.set_up();
    window.send("check_for_updates", json!({}));
    window.heard("openbox://update", |p| p["phase"] == "available");
    window.ask("update_choose", json!({"choice":"install"}));
    let failed = window.heard("openbox://update", |p| p["phase"] == "failed");
    let words = "Couldn’t download the update. Try again later.";
    assert_eq!(failed["message"], words);
    assert!(window.ask("update_install", json!({}))["error"].is_string());
    // Closing it waits a day, or the next hourly check would ask again.
    window.ask("update_close", json!({}));
    let state = fs::read_to_string(lab.at("state/update-state.json")).unwrap();
    assert!(!state.contains(r#""remind_after":null"#), "{state}");
    window.send("check_for_updates", json!({}));
    window.heard("openbox://update", |p| p["phase"] == "available");
    window.ask("update_choose", json!({"choice":"skip"}));
    window.quit();
    let state = fs::read_to_string(lab.at("state/update-state.json")).unwrap();
    assert!(state.contains(r#""skipped":"0.4.0""#), "{state}");

    // Without a feed this build never checks at all.
    lab.forget("feed");
    let mut window = lab.open();
    window.send("check_for_updates", json!({}));
    let phase = window.ask("update_phase", json!({}));
    assert_eq!(phase["ok"]["phase"], "idle");
    window.quit();
}

#[test]
fn a_waiting_decision_is_announced_unless_notifications_are_off() {
    let lab = Lab::new();
    let waiting = |v: &Value| v["signal"] == "health" && v["waiting"] == 2;
    let mut window = lab.set_up();
    let off = window.ask("set_notifications_enabled", json!({"enabled":false}));
    assert!(off.get("error").is_none(), "{off}");
    assert_eq!(window.ask("notifications_enabled", json!({}))["ok"], false);
    window.quit();
    lab.tell("decision", "Edit package.json");

    let mut window = lab.open();
    window.wait("count", waiting);
    std::thread::sleep(Duration::from_millis(500));
    window.ask("set_notifications_enabled", json!({"enabled":true}));
    let told = window.kept.iter().any(|v| v["signal"] == "notify");
    assert!(!told, "{:?}", window.kept);
    window.quit();

    // What was missed is not announced late. Something new is.
    lab.tell("decision-id", "n2");
    let mut window = lab.open();
    window.wait("news", |v| v["signal"] == "notify");
    window.quit();
}

#[test]
fn removal_takes_out_the_agents_and_this_apps_own_state() {
    let lab = Lab::new();
    let mut window = lab.set_up();
    let ended = window.ask("run_cli", json!({"args":["uninstall"],"stdin":null}));
    assert!(ended.get("error").is_none(), "{ended}");
    let cleared = window.ask("clear_desktop_state", json!({}));
    assert!(cleared.get("error").is_none(), "{cleared}\n{}", lab.log());
    assert!(!lab.receipt());
    let after = window.ask("setup_prerequisites", json!({"completed":false}));
    assert_eq!(after["ok"]["setup_complete"], false, "{after}");
    window.quit();
}

#[test]
fn quitting_during_setup_puts_things_back_first() {
    let lab = Lab::new();
    lab.tell("slow", "config");
    let mut window = lab.open();
    window.ask("setup_prerequisites", json!({"completed":false}));
    window.send(
        "finish_onboarding",
        json!({"request":request("standalone")}),
    );
    window.stage("Saving your default model");
    window.quit();
    assert!(!lab.installed() && !lab.receipt());
    assert!(lab.log().contains("setup rollback"));
}

/// Every native command, and every way in beside them, once the setup turned
/// out to be the Catalyst app's.
#[test]
fn a_guest_is_refused_at_every_entry_point() {
    let lab = Lab::new();
    lab.tell("guest", "");
    let mut window = Window::new(&lab);
    for way in ["start", "opened", "check_for_updates", "protection_menu"] {
        window.send(way, json!({"deliberate":true}));
    }
    let id = window.send("commands", json!({}));
    let commands = window.reply(id)["ok"].take();
    assert!(commands.as_array().unwrap().len() > 43, "{commands}");
    for command in commands.as_array().unwrap() {
        let command = command.as_str().unwrap();
        let id = window.send(command, json!({}));
        let reply = window.reply(id);
        assert_eq!(
            reply["error"], "Use the Catalyst app for this.",
            "{command}"
        );
    }
    window.quit();
    assert_eq!(lab.log(), "", "no program was started");
    assert!(!lab.installed() && !lab.at("state").exists());
}
