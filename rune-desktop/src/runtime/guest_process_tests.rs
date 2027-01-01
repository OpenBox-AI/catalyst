//! A guest from its evidence to its commands, with two programs that only
//! write down what they were asked. The profile is found through the
//! environment, so the guest runs as a process of its own.
use super::{
    super::{changes, probe_beside, read},
    *,
};
use crate::startup::Route;
use std::{os::unix::fs::PermissionsExt, process::Command, sync::atomic::AtomicBool};

const PROGRAM: &str = r#"#!/bin/sh
echo "NAME $*" >> "$HOME/log"
case "$1 $2" in
"rune-recovery --watch") exit 2;;
"rune-recovery --json")
  [ -f "$HOME/silent" ] && exit 1
  pending=false; [ -f "$HOME/pending" ] && pending=true
  echo "{\"schema_version\":1,\"backup\":\"clear\",\"setup_pending\":$pending,\"uninstall_pending\":false}";;
"version --json") echo '{"schema_version":1,"version":"0.3.0","local_store":{"schema":21,"oldest":1,"read_contract":"a"}}';;
"setup prerequisites") echo '{"schema_version":1,"recovery_required":false,"checker_options":[],"tools":[{"provider":"codex","selected":true,"governed":true}]}';;
*) echo '{"schema_version":1,"event":"result","ok":true}';;
esac
"#;

/// What was asked beyond looking at the setup itself.
fn data_commands(log: &str) -> Vec<String> {
    let looking = |line: &&str| {
        !line.contains("rune-recovery") && !line.contains("version") && !line.contains("prerequis")
    };
    log.lines().filter(looking).map(str::to_owned).collect()
}
fn data_folder() -> &'static str {
    if cfg!(target_os = "macos") {
        "Library/Application Support"
    } else {
        ".local/share"
    }
}
fn words(s: &str) -> Vec<String> {
    s.split(' ').map(str::to_owned).collect()
}

#[test]
#[ignore = "started by the test below with its own home"]
fn guest_process() {
    let home = PathBuf::from(std::env::var_os("HOME").unwrap());
    let own = home.join("rune/openbox");
    let cancel = AtomicBool::new(false);
    let probe = probe_beside(&own, &cancel).unwrap();
    assert!(probe.guest(), "{probe:?}");
    let installed = Grant {
        standing: Standing::Guest,
        program: home.join(".local/bin/openbox"),
    };
    assert_eq!(grant(), Some(installed.clone()));

    // Reading asks the installed program.
    let setup = read(&words("setup prerequisites"), &cancel).unwrap();
    assert_eq!(probe.route(&setup[0]), Route::Ready);
    let log = || fs::read_to_string(home.join("log")).unwrap();
    assert!(log().contains("installed setup prerequisites"));

    // What the store keeps ready is read from it, and starts nothing.
    let queries = || vec![crate::data::session_list("sessions", "all", &[])];
    let load = || {
        let page = crate::data::Page {
            queries: queries(),
            rules: None,
            known: Default::default(),
            scope: Route::Ready,
        };
        let old = AtomicBool::new(false);
        let docs = crate::data::load(page, &cancel, &old, &mut |_| {});
        (docs, old.into_inner())
    };
    let before = log();
    let (docs, old) = load();
    let whole = &docs.unwrap()[crate::data::lists::WHOLE]["list"];
    assert!(!whole["sessions"].as_array().unwrap().is_empty());
    assert!(old, "nothing keeps this store current");
    assert_eq!(log(), before);

    // No owner's command reaches a program, not even past the window.
    let before = log();
    for args in [
        "init --provider codex",
        "auth openbox",
        "setup begin",
        "setup recover",
        "relay disable",
        "uninstall --yes",
        "admin-finalize",
        "lms migrate",
        "vault answer 0123456789ab --deny",
        "vault account remove aws",
        "resources approve R-1",
        "resources deny R-1",
    ] {
        let change = changes::Change {
            argv: words(args),
            input: None,
            ordered: true,
            cancellable: false,
        };
        let refusal = changes::run(&change, &Default::default(), Standing::Guest).unwrap_err();
        assert_eq!(refusal.text(), OWNER_ONLY, "{args}");
    }
    assert_eq!(log(), before);

    // Ordinary work goes to the installed program.
    let change = changes::validate(&words("analytics disable"), None).unwrap();
    changes::run(&change, &Default::default(), Standing::Guest).unwrap();
    assert!(log().contains("installed analytics disable"));

    // The Catalyst app starts an update: closed until it ended.
    let marker = home.join(".openbox").join(UPGRADING);
    fs::write(&marker, "1").unwrap();
    let probe = probe_beside(&own, &cancel).unwrap();
    assert_eq!(probe.hold(), Some(Route::Elsewhere(Standing::Upgrading)));
    assert_eq!(grant(), None);
    let before = log();
    assert!(load().0.is_err(), "the store is closed like the commands");
    assert_eq!(log(), before);
    fs::remove_file(&marker).unwrap();
    assert!(probe_beside(&own, &cancel).unwrap().guest());

    // Between the check and the start another thread finds something else.
    // Neither program may run then: no read, no change, and no owner's
    // command that would slip past the refusal.
    let receipt = home.join(data_folder()).join(APP).join(RECEIPT);
    let finished = fs::read_to_string(&receipt).unwrap();
    type Act<'a> = Box<dyn Fn() + 'a>;
    let lost: [(&str, Act, Act); 4] = [
        (
            "upgrading",
            Box::new(|| fs::write(&marker, "1").unwrap()),
            Box::new(|| fs::remove_file(&marker).unwrap()),
        ),
        (
            "unfinished",
            Box::new(|| fs::write(&receipt, "{}").unwrap()),
            Box::new(|| fs::write(&receipt, &finished).unwrap()),
        ),
        (
            "recovering",
            Box::new(|| fs::write(home.join("pending"), "1").unwrap()),
            Box::new(|| fs::remove_file(home.join("pending")).unwrap()),
        ),
        (
            "unreadable",
            Box::new(|| fs::write(home.join("silent"), "1").unwrap()),
            Box::new(|| fs::remove_file(home.join("silent")).unwrap()),
        ),
    ];
    for (name, lose, restore) in &lost {
        let checked = probe_beside(&own, &cancel).unwrap();
        assert!(checked.permits(Route::Ready), "{name}");
        lose();
        std::thread::scope(|scope| {
            scope.spawn(|| drop(probe_beside(&own, &cancel)));
        });
        let before = data_commands(&log());
        assert!(read(&words("status"), &cancel).is_err(), "{name}");
        for args in ["analytics disable", "vault answer 0123456789ab --deny"] {
            let change = changes::Change {
                argv: words(args),
                input: None,
                ordered: true,
                cancellable: false,
            };
            let stop = Default::default();
            let refusal = changes::run(&change, &stop, checked.standing);
            assert_eq!(refusal.unwrap_err().code, "setup_required", "{name}");
        }
        assert!(grant().is_none(), "{name}");
        assert_eq!(data_commands(&log()), before, "{name}");
        restore();
    }
    // A change that was checked for the owner never runs for a guest.
    assert!(probe_beside(&own, &cancel).unwrap().guest());
    let stop = Default::default();
    let refusal = changes::run(&change, &stop, Standing::Owner).unwrap_err();
    assert_eq!(refusal.code, "setup_required");
}

/// A home the Catalyst app has set up, with both programs in it.
fn profile(program: &str) -> (tempfile::TempDir, PathBuf) {
    let folder = tempfile::tempdir().unwrap();
    let home = folder.path().canonicalize().unwrap();
    let app = home.join(data_folder()).join(APP);
    for dir in [
        &app,
        &home.join(".local/bin"),
        &home.join(".openbox"),
        &home.join("rune"),
    ] {
        fs::create_dir_all(dir).unwrap();
    }
    let store = home.join(".openbox/store");
    fs::create_dir(&store).unwrap();
    let kept = include_bytes!("../../../cmd/openbox/testdata/doccache/openbox.db");
    fs::write(store.join("openbox.db"), kept).unwrap();
    let receipt = r#"{"schema_version":1,"complete":true,"mode":"standalone"}"#;
    fs::write(app.join(RECEIPT), receipt).unwrap();
    for (name, path) in [("own", "rune/openbox"), ("installed", ".local/bin/openbox")] {
        let path = home.join(path);
        fs::write(&path, program.replace("NAME", name)).unwrap();
        fs::set_permissions(&path, fs::Permissions::from_mode(0o755)).unwrap();
    }
    (folder, home)
}
/// Runs one of the ignored tests here as this app, beside its own program.
fn as_the_app(home: &Path, test: &str) {
    // The app finds its program beside itself.
    let app = home.join("rune/window");
    fs::copy(std::env::current_exe().unwrap(), &app).unwrap();
    let result = Command::new(app)
        .args(["--ignored", "--exact"])
        .arg(format!("runtime::guest::process_tests::{test}"))
        .env("HOME", home)
        .env_remove("OPENBOX_HOME")
        .env_remove("XDG_DATA_HOME")
        .output()
        .unwrap();
    let said = String::from_utf8_lossy(&result.stdout);
    let passed = result.status.success() && said.contains("1 passed");
    assert!(
        passed,
        "{said}\n{}",
        String::from_utf8_lossy(&result.stderr)
    );
}

#[test]
fn a_guest_reads_and_changes_through_the_installed_program_only() {
    let (_folder, home) = profile(PROGRAM);
    as_the_app(&home, "guest_process");

    // This app's own program only answered what a guest may ask it.
    let log = fs::read_to_string(home.join("log")).unwrap();
    for line in log.lines().filter(|line| line.starts_with("own ")) {
        let allowed = matches!(
            line,
            "own rune-recovery --watch" | "own rune-recovery --json" | "own version --json"
        );
        assert!(allowed, "{line}");
    }
}

/// Answers like `PROGRAM`, but its list of chats takes longer than the window
/// waits between two reads of it.
fn slow_program() -> String {
    let list = r#"{"schema_version":1,"page":{"number":1,"pages":1,"total":1,"as_of":"2026-12-27T00:00:00Z"},"sessions":[{"session_ref":"one","session_id":"one","tool":"codex","project_root":"/work/demo","goal":{"text":"Tidy the report"},"origin":"user","updated_at":"2026-12-27T00:00:00Z"}]}"#;
    let peers = r#"{"schema_version":1,"enabled":true,"repos":[]}"#;
    PROGRAM.replace(
        "*) echo",
        &format!(
            "\"session list\") sleep 1; echo '{list}'; echo ended >> \"$HOME/log\";;\n\"session peers\") echo '{peers}';;\n*) echo"
        ),
    )
}

#[test]
#[ignore = "started by the test below with its own home"]
fn slow_window_process() {
    use crate::{Section, reader, view};
    use std::{
        sync::{Arc, mpsc},
        time::{Duration, Instant},
    };
    let (sender, changes) = mpsc::channel();
    let post: reader::Post = Arc::new(move |change| drop(sender.send(change)));
    let index = Arc::new(reader::Index::default());
    let (reader, _) = reader::Reader::start(post.clone(), index.clone());
    let (background, _) = reader::Background::start(post, index.clone());
    let mut s = crate::Desktop::default();
    (s.reader, s.background, s.scope) = (Some(reader), background, Route::Ready);
    s.go(Section::Workspace);
    let mut rt = rune::Runtime::new(s, view, (1300., 900.), rune::Env::new(false, 1.));
    let began = Instant::now();
    let mut settled = None;
    let mut complete = false;
    // Ten seconds of the window pass in one, so a list is due after half of it.
    while began.elapsed() < Duration::from_secs(8) {
        if let Ok(change) = changes.recv_timeout(Duration::from_millis(20)) {
            rt.update(|s, _| change(s));
        }
        let now = began.elapsed().as_secs_f64() * 10.;
        rt.update(|s, tx| {
            crate::poll(s, now, tx);
        });
        rt.frame(1. / 60.);
        let all = rt.elements();
        let has = |words: &str| {
            let mut texts = all.iter().filter(|e| !e.exiting);
            texts.any(|e| e.text.as_deref().is_some_and(|t| t.contains(words)))
        };
        if settled.is_none() && has("Recent chats") {
            settled = Some(began.elapsed());
        }
        if settled.is_some() {
            assert!(!has("Loading chats…") && has("Tidy the report"));
            complete |= !rt.state.loading;
            assert!(!(complete && rt.state.loading));
        }
    }
    assert!(complete, "the list never came");
    let home = PathBuf::from(std::env::var_os("HOME").unwrap());
    let log = fs::read_to_string(home.join("log")).unwrap();
    // It went on reading, and never two lists at once.
    let mut running = 0;
    let mut ended = 0;
    for line in log.lines() {
        match line {
            "ended" => (running, ended) = (running - 1, ended + 1),
            line if line.starts_with("installed session list") => running += 1,
            _ => continue,
        }
        assert!(running <= 1, "{log}");
    }
    assert!(ended >= 3, "{log}");
    drop(rt);
    index.finish();
}

#[test]
fn a_command_line_slower_than_the_poll_still_lets_the_workspace_settle() {
    let (_folder, home) = profile(&slow_program());
    // Without the store every list has to come from the command.
    fs::remove_dir_all(home.join(".openbox/store")).unwrap();
    as_the_app(&home, "slow_window_process");
}

/// Leaves the store as it is while the service prepares a newer list: the
/// kept one was built `age` ago, and an ingest has begun since.
fn rebuilding(store: &Path, age: std::time::Duration, format: &str) {
    let conn = rusqlite::Connection::open(store).unwrap();
    let now = SystemTime::now()
        .duration_since(SystemTime::UNIX_EPOCH)
        .unwrap();
    let nanos = |at: std::time::Duration| i64::try_from(at.as_nanos()).unwrap();
    let built = nanos(now.checked_sub(age).unwrap());
    let set = |sql: &str, value: &str| assert!(conn.execute(sql, [value]).unwrap() > 0);
    conn.execute("UPDATE doc_cache SET built_at=?1, checked_at=?1", [built])
        .unwrap();
    set(
        "UPDATE meta SET value=?1 WHERE key='ingest_heartbeat_at'",
        &nanos(now).to_string(),
    );
    set(
        "UPDATE meta SET value=?1 WHERE key='schema_version'",
        format,
    );
}

#[test]
fn only_a_recent_list_of_a_known_store_is_shown_in_advance() {
    use std::time::Duration;
    let (_folder, home) = profile(PROGRAM);
    let store = home.join(".openbox/store/openbox.db");
    let last = |line: &str| rune_owner::last_list(&store, &words(line), SystemTime::now());
    let minute = Duration::from_secs(60);
    rebuilding(&store, minute, "21");
    assert!(last("session list").unwrap().contains("doc-newer"));
    assert!(last("session list --all").is_some());
    assert!(last("session list --workspace-view all --all").is_some());
    // Nothing else the store keeps, and nothing it does not.
    let timeline = format!("timeline --session-ref sref1_{} --from-end", "a".repeat(64));
    assert!(last(&timeline).is_none());
    assert!(last("session list --workspace-view chats").is_none());
    rebuilding(&store, minute * 11, "21");
    assert!(last("session list").is_none(), "too old");
    rebuilding(&store, minute, "22");
    assert!(last("session list").is_none(), "another format");
}

#[test]
#[ignore = "started by the test below with its own home"]
fn rebuilding_process() {
    use super::super::stored;
    use crate::{Section, reader, view};
    use std::{
        sync::{Arc, mpsc},
        time::{Duration, Instant},
    };
    let (sender, changes) = mpsc::channel();
    let post: reader::Post = Arc::new(move |change| drop(sender.send(change)));
    let index = Arc::new(reader::Index::default());
    let (reader, _) = reader::Reader::start(post, index);
    let mut s = crate::Desktop::default();
    (s.reader, s.scope) = (Some(reader), Route::Ready);
    s.go(Section::Workspace);
    crate::workspace::choose(&mut s, "Workspace view", "all");
    let mut rt = rune::Runtime::new(s, view, (1300., 900.), rune::Env::new(false, 1.));
    let began = Instant::now();
    let mut first = None;
    while rt.state.loading {
        let change = changes.recv_timeout(Duration::from_secs(20)).unwrap();
        rt.update(|s, _| change(s));
        rt.frame(1. / 60.);
        let older = rt.state.docs.get("sessions").is_some_and(|list| {
            let rows = list["sessions"].as_array().unwrap();
            rows.iter().any(|row| row["session_id"] == "doc-newer")
        });
        let all = rt.elements();
        let has = |words: &str| {
            let mut texts = all.iter().filter(|e| !e.exiting);
            texts.any(|e| e.text.as_deref().is_some_and(|t| t.contains(words)))
        };
        if older {
            assert!(has("Recent chats") && has("Updating chats…"));
            first.get_or_insert(began.elapsed());
        }
        if !rt.state.loading {
            assert!(!older && has("Tidy the report") && !has("Updating chats…"));
        }
    }
    let first = first.expect("the list from before was not shown");
    assert!(first < Duration::from_millis(1500), "{first:?}");
    assert!(began.elapsed() >= Duration::from_secs(3));
    // After a change made here the list from before is not shown again.
    let list = words("session list --workspace-view all --all");
    assert!(stored::last_known(&list).is_some());
    stored::changed();
    assert!(stored::last_known(&list).is_none());
}

#[test]
fn a_page_opened_during_a_rebuild_begins_with_the_list_from_before() {
    let slow = slow_program().replace("sleep 1;", "sleep 3;");
    let (_folder, home) = profile(&slow);
    let store = home.join(".openbox/store/openbox.db");
    rebuilding(&store, std::time::Duration::from_secs(60), "21");
    as_the_app(&home, "rebuilding_process");
}
