//! Commands that change Catalyst's state. Reads stay in the parent module.
//!
//! The rules follow the shipping host's runner (desktop/src-tauri/src/cli.rs):
//! changes run one at a time, nothing times them out because a system prompt
//! can wait for the developer, and quitting lets a running change finish
//! before asking it to stop. A change is never killed.
use super::{Failure, granted, guest};
use serde_json::Value;
use std::io::{BufRead, BufReader, Read, Write};
use std::path::Path;
use std::process::{Child, Stdio};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{Duration, Instant};

const STDERR_CAP: u64 = 64 << 10;
const STDERR_TAIL: usize = 2000;
const FINOPS_CAP: usize = 64 << 10;
/// Something the command started can still hold its output open.
const DRAIN: Duration = Duration::from_secs(2);
const TICK: Duration = Duration::from_millis(10);

/// Why a command this app knows is not run from here.
fn held_back(argv: &[String]) -> bool {
    let word = |i: usize| argv.get(i).map_or("", String::as_str);
    matches!(
        (word(0), word(1)),
        // Installation, sign-in, routing and removal need their own coordinator.
        (
            "auth" | "init" | "uninstall" | "relay" | "admin-finalize" | "setup",
            _
        ) | ("lms", "login" | "verify" | "migrate")
    )
}

#[derive(Clone, Debug, PartialEq)]
pub struct Change {
    pub argv: Vec<String>,
    pub input: Option<String>,
    /// Waits its turn behind other changes. A check of one rule does not.
    pub ordered: bool,
    /// The developer can stop it. Only checking rules can be.
    pub cancellable: bool,
}

/// The shipping allowlist and stdin limits decide. This never widens them.
pub fn validate(args: &[String], input: Option<&Value>) -> Result<Change, Failure> {
    let refuse = |_| Failure::new("invalid_request", "This action isn’t available.");
    let cmd = rune_argv::validate(args).map_err(refuse)?;
    let compile = cmd.argv.get(..2).is_some_and(|a| a == ["rules", "compile"]);
    // Previews of a change are part of making it.
    let preview = cmd.argv.get(..2).is_some_and(|a| a == ["rules", "scope"]);
    if held_back(&cmd.argv) || !(cmd.mutating || compile || preview) {
        return Err(refuse(rune_argv::ArgvError::Empty));
    }
    let input = input.map(Value::to_string);
    rune_argv::validate_input(&cmd, input.as_deref()).map_err(refuse)?;
    let object = input
        .as_deref()
        .is_none_or(|text| text.starts_with('{') && !text.contains('\0'));
    let finops = cmd.argv[0] == "finops";
    if !object || (finops && input.as_ref().is_none_or(|text| text.len() > FINOPS_CAP)) {
        return Err(refuse(rune_argv::ArgvError::Empty));
    }
    Ok(Change {
        ordered: cmd.mutating,
        cancellable: compile,
        argv: cmd.argv,
        input,
    })
}

/// How a running command is asked to stop.
#[derive(Default)]
pub struct Stop {
    /// The developer cancelled a rule check: ask, then end it after 3 seconds.
    pub cancelled: AtomicBool,
    pub quit: Arc<Quit>,
    /// Hears how far a long command has come, one line at a time.
    pub progress: Option<Box<dyn Fn(Value) + Send + Sync>>,
}
/// The app is quitting. What changes nothing stops at once.
#[derive(Default)]
pub struct Quit {
    pub closing: AtomicBool,
    /// The grace period for a running change is over: ask, never kill.
    pub terminate: AtomicBool,
}

impl Stop {
    fn cancelled(&self, change: &Change) -> bool {
        change.cancellable && self.cancelled.load(Ordering::Acquire)
            || !change.ordered && self.quit.closing.load(Ordering::Acquire)
    }
}

/// `checked` is the standing the caller made sure of. If it is another one by
/// now, or none, the change was not meant for what would run it.
pub fn run(change: &Change, stop: &Stop, checked: guest::Standing) -> Result<Value, Failure> {
    // The window already keeps these controls off. This is what refuses them.
    let moved = || {
        Failure::new(
            "setup_required",
            "Catalyst needs to finish something else first. Nothing was changed.",
        )
    };
    let grant = granted().map_err(|_| moved())?;
    if grant.standing != guest::Standing::Owner && guest::owner_only(&change.argv) {
        return Err(guest::refused());
    }
    if grant.standing != checked {
        return Err(moved());
    }
    let result = supervise(&grant.program, change, stop);
    // Even a change that failed may have written something.
    if change.ordered {
        super::stored::changed();
    }
    result
}

#[cfg(unix)]
fn signal(pid: u32, signal: libc::c_int) {
    // SAFETY: process_group(0) made this child its group's leader, and it has
    // not been reaped, so its id cannot name another group.
    unsafe {
        libc::kill(-(pid as libc::pid_t), signal);
    }
}

fn terminate(child: &mut Child) {
    #[cfg(unix)]
    signal(child.id(), libc::SIGTERM);
    // Windows cannot ask a console process politely, so a change is left to
    // finish. Its work is written atomically by the CLI.
    #[cfg(not(unix))]
    let _ = child;
}

fn kill(child: &mut Child) {
    #[cfg(unix)]
    signal(child.id(), libc::SIGKILL);
    let _ = child.kill();
}

pub(super) fn supervise(cli: &Path, change: &Change, stop: &Stop) -> Result<Value, Failure> {
    if stop.cancelled(change) {
        return Err(Failure::cancelled());
    }
    if stop.quit.terminate.load(Ordering::Acquire) {
        return Err(Failure::new("closing", "Catalyst is quitting."));
    }
    let mut command = rune_argv::no_console::command(cli);
    command
        .args(&change.argv)
        .stdin(if change.input.is_some() {
            Stdio::piped()
        } else {
            Stdio::null()
        })
        .stdout(Stdio::piped())
        .stderr(Stdio::piped());
    #[cfg(unix)]
    std::os::unix::process::CommandExt::process_group(&mut command, 0);
    let mut child = command.spawn().map_err(|_| Failure::missing())?;
    let stdout = child.stdout.take().expect("piped stdout");
    let stderr = child.stderr.take().expect("piped stderr");
    let (lines, received) = std::sync::mpsc::channel();
    std::thread::spawn(move || {
        for line in BufReader::new(stdout).lines() {
            let failed = line.is_err();
            if lines.send(line.map_err(drop)).is_err() || failed {
                break;
            }
        }
    });
    let (diagnostics, noted) = std::sync::mpsc::channel();
    std::thread::spawn(move || {
        let mut text = Vec::new();
        let mut capped = stderr.take(STDERR_CAP);
        let _ = capped.read_to_end(&mut text);
        let _ = diagnostics.send(String::from_utf8_lossy(&text).into_owned());
        // Keep reading so a talkative command never blocks on a full pipe.
        let _ = std::io::copy(&mut capped.into_inner(), &mut std::io::sink());
    });
    if let (Some(input), Some(mut pipe)) = (change.input.clone(), child.stdin.take()) {
        // A command that exits before reading its input reports that itself.
        std::thread::spawn(move || {
            let _ = pipe.write_all(input.as_bytes());
        });
    }

    let mut outcome = Reading::default();
    let mut asked = None;
    let status = loop {
        while let Ok(line) = received.try_recv() {
            if let (Some(event), Some(progress)) = (outcome.take(line), &stop.progress) {
                progress(event)
            }
        }
        match child.try_wait() {
            Ok(Some(status)) => break status,
            Ok(None) => {}
            Err(_) => return Err(Failure::broken()),
        }
        let cancelled = stop.cancelled(change);
        if asked.is_none() && (cancelled || stop.quit.terminate.load(Ordering::Acquire)) {
            asked = Some(Instant::now());
            terminate(&mut child);
        }
        if cancelled && asked.is_some_and(|at| at.elapsed() >= Duration::from_secs(3)) {
            kill(&mut child);
        }
        std::thread::sleep(TICK);
    };
    let deadline = Instant::now() + DRAIN;
    while let Ok(line) = received.recv_timeout(deadline.saturating_duration_since(Instant::now())) {
        outcome.take(line);
    }
    if stop.cancelled(change) {
        return Err(Failure::cancelled());
    }
    let stderr = noted.recv_timeout(DRAIN).unwrap_or_default();
    outcome.finish(status.code(), &stderr)
}

/// One result, one error, or the documents a command printed.
#[derive(Default)]
struct Reading {
    documents: Vec<Value>,
    result: Option<Value>,
    error: Option<Value>,
    broken: Option<Failure>,
}

impl Reading {
    /// Keeps a line of the answer, or gives back one that tells of progress.
    fn take(&mut self, line: Result<String, ()>) -> Option<Value> {
        if self.broken.is_some() {
            return None;
        }
        let Ok(line) = line else {
            self.broken = Some(Failure::broken());
            return None;
        };
        if line.trim().is_empty() {
            return None;
        }
        let value: Value = match serde_json::from_str(&line) {
            Ok(value @ Value::Object(_)) => value,
            _ => {
                self.broken = Some(Failure::broken());
                return None;
            }
        };
        if value["schema_version"].as_f64().map(f64::trunc) != Some(1.) {
            self.broken = Some(Failure::new(
                "upgrade_required",
                "Parts of Catalyst are out of step. Update Catalyst, then reopen it.",
            ));
            return None;
        }
        match value["event"].as_str() {
            Some("error") => self.error = Some(value),
            Some("result") => self.result = Some(value),
            Some(_) => return Some(value),
            None => self.documents.push(value),
        }
        None
    }

    fn finish(self, code: Option<i32>, stderr: &str) -> Result<Value, Failure> {
        if let Some(broken) = self.broken {
            return Err(broken);
        }
        if let Some(error) = self.error {
            return Err(Failure {
                code: error["code"].as_str().unwrap_or("cli_failed").to_owned(),
                message: error["message"].as_str().unwrap_or_default().to_owned(),
                body: Some(error),
            });
        }
        if let Some(result) = self.result {
            return Ok(result);
        }
        let stderr = stderr.trim();
        let start = stderr
            .char_indices()
            .rev()
            .nth(STDERR_TAIL - 1)
            .map_or(0, |(i, _)| i);
        if code != Some(0) {
            return Err(Failure::new("cli_failed", &stderr[start..]));
        }
        let mut documents = self.documents;
        match documents.len() {
            1 => Ok(documents.remove(0)),
            0 => Err(Failure::new("no_output", &stderr[start..])),
            _ => Err(Failure::broken()),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn args(s: &str) -> Vec<String> {
        s.split_whitespace().map(str::to_owned).collect()
    }

    #[test]
    fn the_shipping_allowlist_decides_which_changes_run() {
        let session = format!("sref1_{}", "a".repeat(64));
        for request in [
            "safety preset recommended".to_owned(),
            "safety set threat_in_prompt monitor".into(),
            "rules arm --repo /work no-force-push".into(),
            "session constraint remove --session abc C-1".into(),
            "session answer --session-ref REF Q-1 continue".replace("REF", &session),
            "restore abcdef12 --dry-run".into(),
            "storage config --total-gib 5".into(),
            "resources stop srv:48211".into(),
            "vault answer 0123456789ab --deny".into(),
            "analytics disable".into(),
        ] {
            assert!(
                validate(&args(&request), None).unwrap().ordered,
                "{request}"
            );
        }
        // Reads keep their own path, and unknown or malformed changes stop here.
        for request in [
            "status",
            "session list",
            "rules show --local",
            "config edit",
            "safety preset loose",
            "session constraint remove --session abc every-rule",
        ] {
            assert_eq!(
                validate(&args(request), None).unwrap_err().code,
                "invalid_request",
                "{request}"
            );
        }
    }

    #[test]
    fn setup_sign_in_routing_and_removal_are_not_run_from_a_control() {
        for request in [
            "auth",
            "auth --login",
            "init --provider codex",
            "uninstall --purge-home",
            "relay enable",
            "relay disable",
            "admin-finalize --plan /tmp/plan.json",
            "lms login --provider codex",
            "lms verify --provider codex",
            "lms migrate",
        ] {
            assert!(
                validate(&args(request), Some(&json!({}))).is_err(),
                "{request}"
            );
            assert!(validate(&args(request), None).is_err(), "{request}");
        }
        let install = json!({"action":"install","provider":"codex"});
        assert!(validate(&args("setup runtime"), Some(&install)).is_err());
    }

    #[test]
    fn stdin_limits_match_the_shipping_host() {
        let save = args("vault account save");
        let account = |key: &str| json!({"account":{"name":"a"},"material":{"key":key}});
        assert!(validate(&save, Some(&account("k"))).is_ok());
        assert!(validate(&save, None).is_err());
        assert!(validate(&save, Some(&json!({"account":{}}))).is_err());
        assert!(validate(&save, Some(&account(&"k".repeat(64 << 10)))).is_err());
        assert!(validate(&args("vault revoke g0123456789ab"), Some(&json!({}))).is_err());
        assert!(validate(&args("config set"), Some(&json!([]))).is_err());
        let edit = args("finops mutate");
        assert!(validate(&edit, None).is_err());
        assert!(validate(&edit, Some(&json!({"x":"y".repeat(64 << 10)}))).is_err());
    }

    #[test]
    fn a_rule_check_does_not_wait_behind_changes_but_checking_all_rules_does() {
        let input = json!({"text":"Never edit generated files"});
        let one = validate(&args("rules compile --repo /work"), Some(&input)).unwrap();
        assert!(!one.ordered && one.cancellable);
        let all = validate(&args("rules compile --all --repo /work"), None).unwrap();
        assert!(all.ordered && all.cancellable);
        let save = validate(&args("rules arm --repo /work id"), None).unwrap();
        assert!(save.ordered && !save.cancellable);
    }

    #[cfg(unix)]
    mod processes {
        use super::*;
        use std::os::unix::fs::PermissionsExt;

        fn script(body: &str) -> (tempfile::TempDir, std::path::PathBuf) {
            let dir = tempfile::tempdir().unwrap();
            let path = dir.path().join("openbox");
            std::fs::write(&path, format!("#!/bin/sh\n{body}\n")).unwrap();
            std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o755)).unwrap();
            (dir, path)
        }
        fn change(input: Option<&str>, ordered: bool) -> Change {
            Change {
                argv: args("config set --json"),
                input: input.map(str::to_owned),
                ordered,
                cancellable: !ordered,
            }
        }
        fn once(body: &str) -> Result<Value, Failure> {
            let (_dir, cli) = script(body);
            supervise(&cli, &change(None, true), &Stop::default())
        }

        #[test]
        fn the_cli_names_the_outcome() {
            let ok = once(r#"echo '{"schema_version":1,"event":"step","name":"x"}'; echo '{"schema_version":1,"event":"result","ok":true}'"#).unwrap();
            assert_eq!(ok["ok"], true);
            // An error event wins over the exit code and carries the CLI's own words.
            let refused = once(r#"echo '{"schema_version":1,"event":"error","code":"not_confirmed","message":"Nothing was changed"}'; exit 1"#).unwrap_err();
            assert_eq!(
                (refused.code.as_str(), refused.message.as_str()),
                ("not_confirmed", "Nothing was changed")
            );
            let failed = once("echo 'could not save' >&2; exit 3").unwrap_err();
            assert_eq!(
                (failed.code.as_str(), failed.message.as_str()),
                ("cli_failed", "could not save")
            );
            assert_eq!(once("exit 0").unwrap_err().code, "no_output");
            assert_eq!(once("echo private-detail").unwrap_err().code, "protocol");
            assert_eq!(
                once(r#"echo '{"schema_version":2}'"#).unwrap_err().code,
                "upgrade_required"
            );
            assert_eq!(
                once(r#"echo '{"schema_version":1,"n":4}'"#).unwrap()["n"],
                4
            );
        }

        /// What the packaged CLI does with the commands this app sends. Every
        /// file it reads or writes is in the seeded, disposable profile, where
        /// no service listens and no agent is on the path. The environment is
        /// otherwise kept, so inside an agent's shell the CLI's own guard
        /// answers the commands that only a developer may run.
        #[test]
        #[ignore = "requires the packaged CLI and a profile seeded by TestSeedRuneProfile"]
        fn real_commands_change_only_a_disposable_profile() {
            let host =
                std::path::PathBuf::from(std::env::var_os("RUNE_TEST_PACKAGED_HOST").unwrap());
            let real = crate::runtime::sibling(&host).unwrap();
            let root = std::path::PathBuf::from(std::env::var_os("RUNE_SEED_ROOT").unwrap())
                .canonicalize()
                .unwrap();
            let read = |path: std::path::PathBuf| -> Value {
                serde_json::from_slice(&std::fs::read(path).unwrap()).unwrap()
            };
            let seed = read(root.join("seed.json"));
            let project = seed["project"].as_str().unwrap().to_owned();
            assert!(std::path::Path::new(&project).starts_with(&root));
            let quote = |path: &Path| {
                let path = path.to_str().unwrap();
                assert!(!path.contains('\''));
                format!("'{path}'")
            };
            let home = quote(&root);
            let (_dir, cli) = script(&format!(
                "export HOME={home} OPENBOX_HOME={home}/.openbox TMPDIR={home} PATH=/usr/bin:/bin\n\
                 export CLAUDE_CONFIG_DIR={home}/.claude CODEX_HOME={home}/.codex\n\
                 cd {home} && exec {} \"$@\"",
                quote(&real)
            ));
            let inside_agent = std::env::var_os("CLAUDECODE").is_some()
                || std::env::var_os("CODEX_THREAD_ID").is_some();
            let send = |argv: &[&str], input: Option<Value>| {
                let argv: Vec<String> = argv.iter().map(|a| (*a).to_owned()).collect();
                let change = validate(&argv, input.as_ref()).expect("the allowlist takes it");
                let answer = supervise(&cli, &change, &Stop::default());
                let said = match &answer {
                    Ok(_) => "done".to_owned(),
                    Err(e) => format!("{}: {}", e.code, e.text().lines().next().unwrap_or("")),
                };
                println!(
                    "{}\t{said}",
                    argv.iter().take(3).cloned().collect::<Vec<_>>().join(" ")
                );
                answer
            };
            // A command only the developer may run is refused in an agent's shell.
            let own = |argv: &[&str], input: Option<Value>| {
                let answer = send(argv, input);
                if inside_agent {
                    let refused = answer.expect_err("the CLI's guard refuses an agent");
                    let words = refused.text().to_lowercase();
                    assert!(
                        refused.code == "governed_session" || words.contains("agent session"),
                        "{}: {words}",
                        refused.code
                    );
                    None
                } else {
                    Some(answer.unwrap_or_else(|e| panic!("{argv:?}: {} {}", e.code, e.text())))
                }
            };

            // Tasks: create, rename and finish one, then try an old revision.
            let edit = |id: &str, revision: u64, epoch: u64, more: Value| {
                let mut input =
                    json!({"operation_id":id,"epoch":epoch,"expected_revision":revision});
                for (key, value) in more.as_object().unwrap() {
                    input[key] = value.clone();
                }
                send(&["finops", "mutate", "--request-stdin"], Some(input))
            };
            let ask = |argv: &[&str]| -> Value {
                let out = std::process::Command::new(&cli)
                    .args(argv)
                    .output()
                    .unwrap();
                serde_json::from_slice(&out.stdout).unwrap()
            };
            let at = |doc: &Value, key: &str| doc["data"][key].as_u64().unwrap();
            let now = ask(&["finops", "status", "--json"]);
            let first = json!({"action":"create","project":project,"title":"One"});
            let made =
                edit("a", at(&now, "revision"), at(&now, "epoch"), first).expect("a task is made");
            let (epoch, id) = (at(&made, "epoch"), made["data"]["work_item_id"].clone());
            let update =
                json!({"action":"update","work_item_id":id,"title":"Two","status":"completed"});
            let named = edit("b", at(&made, "revision"), epoch, update.clone()).unwrap();
            assert_eq!(named["kind"], "mutate");
            let stale = edit("c", at(&made, "revision"), epoch, update).unwrap_err();
            assert_eq!(stale.code, "revision_conflict");
            let clear = json!({"operation_id":"d","epoch":epoch,
                "expected_revision":at(&named, "revision"),"clear":true});
            let cleared = send(&["finops", "settings", "--request-stdin"], Some(clear)).unwrap();
            assert_eq!(cleared["kind"], "settings");
            assert!(at(&cleared, "epoch") > epoch, "the old records are gone");

            // Files saved before a discard come back, but not over newer work.
            let snapshot = seed["snapshot"].as_str().unwrap();
            let file =
                |name: &str| std::fs::read_to_string(Path::new(&project).join(name)).unwrap();
            std::fs::write(Path::new(&project).join("a.txt"), "newer\n").unwrap();
            let shown = send(&["restore", snapshot, "--dry-run"], None).unwrap();
            assert_eq!(file("b.txt"), "b.txt first\n", "a preview writes nothing");
            let digest = shown["conflicts_digest"].as_str().unwrap().to_owned();
            let back = if own(&["restore", snapshot], None).is_some() {
                "b.txt edited\n"
            } else {
                "b.txt first\n"
            };
            assert_eq!((&*file("a.txt"), &*file("b.txt")), ("newer\n", back));
            let force = [
                "restore",
                snapshot,
                "--overwrite-changed",
                "--conflicts-digest",
                &digest,
            ];
            if let Some(forced) = own(&force, None) {
                assert_eq!(file("a.txt"), "a.txt edited\n");
                assert!(forced["result"]["safety_snapshot"].is_string());
            } else {
                assert_eq!(file("a.txt"), "newer\n");
            }

            // Settings are read back as they were saved.
            let telemetry = || {
                let doc = ask(&["config", "get", "--provider", "codex", "--json"]);
                let rows = doc["values"].as_array().unwrap();
                rows.iter().find(|v| v["key"] == "telemetry").unwrap()["value"].clone()
            };
            assert_eq!(telemetry(), true);
            let input = json!({"provider":"codex","changes":{"telemetry":false}});
            let saved = own(&["config", "set"], Some(input));
            assert_eq!(telemetry(), saved.is_none());

            // Goals and chat rules, for each agent's own session.
            for provider in ["claude-code", "codex", "muse"] {
                let chat = seed["sessions"][provider].as_str().unwrap();
                own(
                    &["session", "goal", "set", "--session", chat, "Fix login"],
                    None,
                );
                own(
                    &[
                        "session",
                        "constraint",
                        "add",
                        "--session",
                        chat,
                        "Keep the tests",
                    ],
                    None,
                );
            }
            // Asked of nobody's session, safety finding or check, these fail plainly.
            for argv in [
                &[
                    "safety",
                    "report",
                    "0123456789abcdef",
                    "false-alarm",
                    "test",
                ][..],
                &["resources", "pin", "srv:1"],
                &["vault", "revoke", "g0123456789ab"],
            ] {
                let refused = send(argv, None).expect_err("there is nothing to change");
                assert!(!refused.text().trim().is_empty(), "{argv:?}");
                assert_ne!(refused.code, "usage", "{argv:?} is well formed");
            }
        }

        #[test]
        fn input_reaches_the_command_and_an_early_exit_is_not_an_error() {
            let (_dir, cli) = script(
                r#"read line; printf '{"schema_version":1,"event":"result","ok":true,"got":%s}\n' "$line""#,
            );
            let sent = change(Some("{\"a\":1}\n"), true);
            assert_eq!(
                supervise(&cli, &sent, &Stop::default()).unwrap()["got"]["a"],
                1
            );
            let (_dir, early) = script(r#"echo '{"schema_version":1,"event":"result","ok":true}'"#);
            let big = "x".repeat(1 << 20);
            assert!(supervise(&early, &change(Some(&big), true), &Stop::default()).is_ok());
        }

        #[test]
        fn cancelling_ends_a_rule_check_but_never_a_change() {
            let slow = r#"sleep 0.6; echo '{"schema_version":1,"event":"result","ok":true}'"#;
            for ordered in [false, true] {
                let (_dir, cli) = script(slow);
                let stop = Arc::new(Stop::default());
                let later = stop.clone();
                std::thread::spawn(move || {
                    std::thread::sleep(Duration::from_millis(150));
                    later.cancelled.store(true, Ordering::Release);
                });
                let result = supervise(&cli, &change(None, ordered), &stop);
                if ordered {
                    assert_eq!(result.unwrap()["ok"], true);
                } else {
                    assert_eq!(result.unwrap_err().code, "cancelled");
                }
            }
        }

        #[test]
        fn quitting_asks_a_long_change_to_stop_and_lets_it_clean_up() {
            let (dir, cli) = script(
                r#"trap 'echo done > "$0.cleaned"; exit 1' TERM; echo > "$0.ready"; while :; do sleep 0.05; done"#,
            );
            let stop = Arc::new(Stop::default());
            let later = stop.clone();
            let ready = dir.path().join("openbox.ready");
            std::thread::spawn(move || {
                while !ready.exists() {
                    std::thread::sleep(TICK);
                }
                later.quit.terminate.store(true, Ordering::Release);
            });
            assert!(supervise(&cli, &change(None, true), &stop).is_err());
            assert!(dir.path().join("openbox.cleaned").exists());
            assert_eq!(
                supervise(&cli, &change(None, true), &stop)
                    .unwrap_err()
                    .code,
                "closing"
            );
        }
    }
}
