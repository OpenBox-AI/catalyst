//! Plays the Catalyst CLI for the setup tests. It keeps what it was told in
//! one file of a throwaway home and writes nowhere else.
use serde_json::{json, Value};
use std::{
    io::{Read, Write},
    path::PathBuf,
    process::exit,
    time::Duration,
};

fn home() -> PathBuf {
    let home = PathBuf::from(std::env::var_os("HOME").unwrap());
    assert!(home.join("only-for-tests").is_file());
    home
}
/// A file in the home changes one answer.
fn told(name: &str) -> Option<String> {
    std::fs::read_to_string(home().join(name))
        .ok()
        .map(|v| v.trim().to_owned())
}
fn state() -> Value {
    told("cli-state")
        .and_then(|v| serde_json::from_str(&v).ok())
        .unwrap_or_else(|| json!({"governed":[],"phase":"active"}))
}
fn keep(state: &Value) {
    std::fs::write(home().join("cli-state"), state.to_string()).unwrap();
}
fn say(mut value: Value) {
    value["schema_version"] = json!(1);
    println!("{value}");
    std::io::stdout().flush().unwrap();
}
fn result(mut more: Value) {
    more["event"] = json!("result");
    more["ok"] = json!(true);
    say(more);
}
fn fail(code: &str, message: &str) -> ! {
    say(json!({"event":"error","code":code,"message":message}));
    exit(1)
}
fn input() -> Value {
    let mut text = String::new();
    std::io::stdin().read_to_string(&mut text).unwrap();
    serde_json::from_str(&text).unwrap_or_default()
}

fn main() {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let words: Vec<&str> = args.iter().map(String::as_str).collect();
    let own = std::env::current_exe().unwrap();
    let place = if own.starts_with(home().canonicalize().unwrap().join(".local")) {
        "installed"
    } else {
        "bundled"
    };
    let mut log = std::fs::File::options()
        .create(true)
        .append(true)
        .open(home().join("log"))
        .unwrap();
    writeln!(log, "{place} {}", words.join(" ")).unwrap();
    match words.as_slice() {
        ["version", ..] => say(version()),
        ["setup", verb, ..] => setup(verb),
        ["protection-lifecycle", action, ..] => protection(action),
        ["desktop-transfer", verb, rest @ ..] => transfer(verb, rest),
        ["status", ..] => {
            // The real one brings the store up to date when it opens it.
            store();
            let state = state();
            let tools: Vec<_> = tools(&state);
            say(
                json!({"tools":tools,"health":"ok","lanes":[],"admin_pending":false,
                "mode":"standalone",
                "relay":{"active":false,"vpn_active":false,"consent":"not_asked"},
                "analytics":{"consent":"not_asked"},"protection_lifecycle":if state["phase"] == "active" { Value::Null } else { state["phase"].clone() }}),
            )
        }
        ["attention", "notifications", ..] => {
            let items = told("decision").map_or(json!([]), |summary| {
                json!([{"id":told("decision-id").unwrap_or_else(|| "n1".into()),"question_id":"Q-1","reason":"Your rule","kind":"rule","provider":"codex","session_ref":"s","summary":summary}])
            });
            say(json!({"items":items,"next_after":"c1","has_more":false}))
        }
        ["attention", ..] => say(json!({"total_items":2,"groups":[]})),
        ["uninstall", ..] => {
            let mut state = state();
            state["governed"] = json!([]);
            keep(&state);
            result(json!({}))
        }
        ["lms", verb, rest @ ..] => account(verb, rest),
        ["jev-warmup"] => {}
        _ => result(json!({})),
    }
}

fn version() -> Value {
    json!({"version":told("version").unwrap_or_else(|| "0.3.0".into()),"session_protection_version":1,
        "provider_runtime_manifest_sha256":"ab".repeat(32),
        "commit":"test","build_channel":"development",
        "local_store":{"schema":21,"oldest":1,"read_contract":"1"}})
}
fn store() {
    let data = home().join(".openbox/store");
    std::fs::create_dir_all(&data).unwrap();
    let db = rusqlite::Connection::open(data.join("openbox.db")).unwrap();
    db.execute_batch(
        "CREATE TABLE IF NOT EXISTS meta(key TEXT PRIMARY KEY, value TEXT);
         INSERT OR REPLACE INTO meta VALUES('schema_version','21'),('read_contract','1');",
    )
    .unwrap();
}
fn tools(state: &Value) -> Vec<Value> {
    ["claude-code", "codex", "muse"]
        .iter()
        .map(|p| {
            let on = state["governed"].as_array().unwrap().contains(&json!(p));
            json!({"provider":p,"installed":true,"selected":on,"sign_in":"signed_in",
                "governed":on && state["phase"] == "active"})
        })
        .collect()
}

fn setup(verb: &str) {
    let mut state = state();
    let open = state["transaction"].is_string();
    match verb {
        "pending" => say(json!({"recovery_required":open,"transaction":state["transaction"]})),
        "prerequisites" => {
            let models = json!([{"model":"m1","efforts":["low","high"]}]);
            let options: Vec<_> = ["claude-code", "codex", "muse"]
                .iter()
                .map(|p| json!({"provider":p,"available":true,"models":models}))
                .collect();
            say(
                json!({"tools":tools(&state),"checker_options":options,"recovery_required":open,
                "transaction":state["transaction"],"protection_suspended":state["phase"] != "active"}),
            )
        }
        "managed-engine" => {
            let engine = told("engine").unwrap_or_else(|| "current".into());
            result(json!({"managed_engine":{"state":engine}}))
        }
        "update-managed-engine" => {
            if told("engine").as_deref() == Some("declined") {
                return result(json!({"declined":true}));
            }
            std::fs::write(home().join("engine"), "current").unwrap();
            result(json!({}))
        }
        "protection-attempt" => attempt(),
        "check-lanes" => result(json!({"needs_reconcile":false})),
        "begin" => {
            // What stood there before comes back when setup is undone.
            let before: Vec<_> = input()["files"]
                .as_array()
                .unwrap()
                .iter()
                .map(|file| {
                    let path = file["path"].as_str().unwrap();
                    assert!(PathBuf::from(path).starts_with(home()), "{path}");
                    json!({"path":path,"was":std::fs::read(path).ok()})
                })
                .collect();
            state["transaction"] = json!("tx-1");
            state["before"] = json!(before);
            state["was"] = state["governed"].clone();
            keep(&state);
            result(json!({"transaction":"tx-1","prepare_jev":told("jev").is_some()}))
        }
        "prepare-jev" => {
            for n in 1..=3 {
                say(json!({"event":"jev_progress","transaction":"tx-1","received":n,"total":3}));
                std::thread::sleep(Duration::from_millis(20));
            }
            result(json!({}))
        }
        "run" => step(state),
        "verify" => {
            if told("break").as_deref() == Some("verify") {
                fail("not_checked", "Codex isn’t being checked yet.")
            }
            result(json!({}))
        }
        "commit" => {
            let state = json!({"governed":state["governed"],"phase":"active"});
            keep(&state);
            if told("break").as_deref() == Some("commit-reply") {
                exit(9) // Saved, but nobody heard.
            }
            result(json!({}))
        }
        "outcome" => say(json!({"status":if open { "pending" } else { "committed" }})),
        "rollback" => {
            if told("break").as_deref() == Some("rollback") {
                fail("busy", "A file is in use.")
            }
            for file in state["before"].as_array().unwrap() {
                let path = file["path"].as_str().unwrap();
                match serde_json::from_value::<Option<Vec<u8>>>(file["was"].clone()).unwrap() {
                    Some(bytes) => std::fs::write(path, bytes).unwrap(),
                    None => drop(std::fs::remove_file(path)),
                }
            }
            keep(&json!({"governed":state["was"],"phase":"active"}));
            result(json!({}))
        }
        "runtime" => {
            let ask = input();
            let ready = json!({"provider":ask["provider"],"state":"ready","installed":true});
            match ask["action"].as_str() {
                Some("install") => {
                    for n in 1..=3 {
                        say(
                            json!({"event":"progress","phase":"downloading","received":n * 100,"total":300}),
                        );
                        let slow = told("slow").as_deref() == Some("download");
                        std::thread::sleep(Duration::from_millis(if slow { 2000 } else { 30 }));
                    }
                    say(ready)
                }
                _ => say(ready),
            }
        }
        _ => result(json!({})),
    }
}

/// One choice of setup, by the command it wraps.
fn step(mut state: Value) {
    let ask = input();
    let args: Vec<&str> = ask["args"]
        .as_array()
        .unwrap()
        .iter()
        .filter_map(Value::as_str)
        .collect();
    let mut log = std::fs::File::options()
        .append(true)
        .open(home().join("log"))
        .unwrap();
    writeln!(log, "step {}", args.join(" ")).unwrap();
    if told("break").as_deref() == Some(args[0]) {
        fail("failed", "Codex settings could not be written.")
    }
    if told("slow").as_deref() == Some(args[0]) {
        std::thread::sleep(Duration::from_millis(1500));
    }
    match args.as_slice() {
        ["init", "--provider", provider, ..] => {
            let mut governed = state["governed"].as_array().unwrap().clone();
            governed.push(json!(provider));
            state["governed"] = json!(governed);
            keep(&state);
            result(json!({}))
        }
        ["auth", "--login"] => {
            say(
                json!({"event":"device_code","verification_uri":"https://login.invalid/device","user_code":"ABCD-EFGH"}),
            );
            std::thread::sleep(Duration::from_millis(300));
            result(json!({}))
        }
        ["admin-hooks-plan", ..] if told("administrator").is_some() => {
            let plan = home().join("plan.json");
            say(
                json!({"event":"step","name":"managed_hooks","status":"needs_admin","plan":plan,"tools":["codex"]}),
            );
            result(json!({"needs_admin":true}))
        }
        ["admin-hooks-plan", ..] => result(json!({"needs_admin":false})),
        _ => result(json!({})),
    }
}

/// A chat that proves an agent is checked.
fn attempt() {
    let ask = input();
    let id = "0123456789abcdef";
    say(match ask["action"].as_str().unwrap() {
        "start" => json!({"attempt":id,"provider":ask["provider"],"surface":ask["surface"],
            "workspace":home().join("fresh")}),
        "status" => {
            json!({"attempt":id,"verified":told("seen").is_some(),"session_id":told("seen")})
        }
        _ => json!({"attempt":id}),
    })
}

/// Signing an agent in, and a short question to its model.
fn account(verb: &str, words: &[&str]) {
    let provider = words[words.iter().position(|w| *w == "--provider").unwrap() + 1];
    if verb == "verify" {
        return result(json!({"provider":provider,"model":"m1","verified":true,
            "auth_mode":"subscription","runtime_source":"bundled"}));
    }
    say(json!({"event":"open_url","url":"https://login.invalid/page"}));
    if provider != "claude-code" {
        // Waits for a browser that never comes.
        std::thread::sleep(Duration::from_secs(60));
    }
    say(json!({"event":"paste_code","url":"https://login.invalid/code"}));
    let mut line = String::new();
    std::io::stdin().read_line(&mut line).unwrap();
    std::fs::write(home().join("code-length"), line.trim().len().to_string()).unwrap();
    result(json!({}))
}

fn protection(action: &str) {
    let mut state = state();
    if told("break").as_deref() == Some(action) {
        fail("failed", "A service did not answer.")
    }
    match action {
        "pause" => state["phase"] = json!("paused"),
        "resume" => state["phase"] = json!("active"),
        _ => {}
    }
    keep(&state);
    let shown = json!({"phase":state["phase"],"eligible":true,"pending_admin":false,"message":""});
    let mut shown = shown;
    shown["resume_on_launch"] = json!(true);
    result(shown)
}

fn transfer(verb: &str, words: &[&str]) {
    let flag = |name: &str| {
        let i = words.iter().position(|w| *w == name)?;
        Some(PathBuf::from(words[i + 1]))
    };
    let refuse = |error: &str| -> ! {
        println!("{}", json!({"error":error}));
        exit(1)
    };
    // Like the real one, it knows this app's folder and no other.
    if flag("--desktop-state") != Some(home().join("state")) {
        refuse("invalid_request")
    }
    let restored = home().join("restored");
    match verb {
        "recover" => {
            if told("break").as_deref() == Some("recover") {
                refuse("transfer_failed")
            }
            println!("{}", json!({"historyAvailable":restored.exists()}))
        }
        "export" => {
            let secret = input()["passphrase"].as_str().unwrap().to_owned();
            std::fs::write(flag("--output").unwrap(), format!("PK {secret}")).unwrap();
            println!("{{}}")
        }
        "preview" => {
            let secret = input()["passphrase"].as_str().unwrap().to_owned();
            let saved = std::fs::read_to_string(flag("--archive").unwrap()).unwrap_or_default();
            if saved != format!("PK {secret}") {
                refuse("invalid_backup")
            }
            println!(
                "{}",
                json!({"populated":true,"createdAt":"2026-12-24T01:00:00Z","sourceVersion":"0.3.0",
                "retentionDays":90,"destinationRetentionDays":30,"entries":12,"sessions":4})
            )
        }
        "apply" => {
            input();
            std::fs::write(&restored, "1").unwrap();
            println!("{}", json!({"appearance":"dark"}))
        }
        _ => refuse("invalid_request"),
    }
}
