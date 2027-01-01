use super::*;
use serde_json::json;

fn args(s: &str) -> Vec<String> {
    s.split_whitespace().map(str::to_owned).collect()
}

#[test]
fn preserve_desktop_argv_and_block_background_ingest() {
    for provider in ["claude-code", "codex", "muse"] {
        let request = format!("session list --workspace-view chats --workspace-agent={provider}");
        assert_eq!(
            validate(&args(&request), None).unwrap(),
            args(&format!(
                "session list --json --workspace-view chats --workspace-agent {provider} --no-ingest"
            ))
        );
        assert!(validate(&args(&format!("rules show --provider {provider}")), None).is_ok());
    }
    let timeline = format!("timeline --session-ref sref1_{} --from-end", "a".repeat(64));
    assert!(validate(&args(&timeline), None).is_ok());
    for request in [
        "status --summary",
        "session list --all",
        "session show --session abc",
        "attention --state waiting",
        "config get",
        "resources status",
        "storage status",
        "vault status",
        "rules show --local",
        "version",
    ] {
        assert!(validate(&args(request), None).is_ok(), "{request}");
    }
    assert_eq!(
        validate(&args("attention --no-ingest"), None).unwrap(),
        args("attention --json --no-ingest")
    );
    assert_eq!(
        validate(&args("trace abc"), None).unwrap(),
        args("trace --json --no-ingest abc")
    );
}

#[test]
fn reject_unsafe_or_ambiguous_requests_without_echoing_input() {
    for request in [
        "",
        "private-detail",
        "status --private-detail",
        "index refresh",
        "init --provider codex",
        "config set",
        "rules compile",
        "lms login",
        "finops summary --query-stdin",
        "status --json",
        "auth --login",
        "session list --workspace-agent codex",
    ] {
        assert_eq!(
            read(&args(request), &AtomicBool::new(false)).unwrap_err(),
            "invalid_request",
            "{request}"
        );
    }
    for request in ["setup runtime", "status", "finops status"] {
        assert!(
            validate(
                &args(request),
                Some(r#"{"action":"install","provider":"codex"}"#)
            )
            .is_err()
        );
    }
}

#[test]
fn documents_are_validated_before_spawning() {
    let summary = args("finops summary --query-stdin");
    assert_eq!(
        validate(&summary, Some("{}")).unwrap(),
        args("finops summary --json --query-stdin --no-worker")
    );
    for bad in ["[]", "null", "{}", "invalid"] {
        assert!(validate(&args("status"), Some(bad)).is_err());
    }
    assert!(validate(&summary, Some("[]")).is_err());
    assert!(validate(&summary, Some(&" ".repeat(65537))).is_err());
    assert!(
        validate(
            &args("setup runtime"),
            Some(r#"{"action":"status","provider":"muse"}"#)
        )
        .is_ok()
    );
    assert_eq!(
        read_query(&summary, "{}", &AtomicBool::new(true)).unwrap_err(),
        "cancelled"
    );
}

#[test]
fn enforce_one_document_except_for_streams() {
    let stream = b"{\"schema_version\":1,\"n\":1}\r\n{\"schema_version\":1,\"n\":2}\n";
    assert_eq!(
        decode(stream, false).unwrap(),
        vec![
            json!({"schema_version":1,"n":1}),
            json!({"schema_version":1,"n":2})
        ]
    );
    for bytes in [
        stream.as_slice(),
        b"[]",
        b"",
        b"{\n}",
        b"private-detail",
        b"{}\n\n",
    ] {
        assert_eq!(decode(bytes, true).unwrap_err(), "invalid_response");
    }
    assert!(decode(b"{\"schema_version\":1}\r\n", true).is_ok());
    assert!(decode(b"{\"schema_version\":2}", false).is_err());
    assert!(decode(b"{}\nprivate-detail", false).is_err());
}

#[cfg(unix)]
#[test]
fn never_follow_sibling_symlinks() {
    let dir = std::env::temp_dir().join(format!("rune-runtime-{}", std::process::id()));
    std::fs::create_dir(&dir).unwrap();
    let host = dir.join("catalyst");
    assert!(sibling(&host).is_err());
    std::os::unix::fs::symlink("/bin/sh", dir.join("openbox")).unwrap();
    assert!(sibling(&host).is_err());
    std::fs::remove_file(dir.join("openbox")).unwrap();
    std::fs::remove_dir(dir).unwrap();
}

#[cfg(unix)]
fn shell(
    script: &str,
    input: Option<&str>,
    cancel: &AtomicBool,
    timeout: Duration,
) -> Result<Vec<u8>, String> {
    let mut cmd = std::process::Command::new("/bin/sh");
    cmd.env_clear().args(["-c", script]);
    run(cmd, input, cancel, timeout, 1024)
}

#[cfg(unix)]
#[test]
fn process_io_limits_and_privacy() {
    let cancel = AtomicBool::new(false);
    let timeout = Duration::from_secs(3);
    assert_eq!(
        shell("/bin/cat", Some("{}"), &cancel, timeout).unwrap(),
        b"{}"
    );
    assert_eq!(
        shell("echo private-detail >&2; exit 7", None, &cancel, timeout).unwrap_err(),
        "cli_failed"
    );
    assert_eq!(
        shell("exit 3", None, &cancel, timeout).unwrap_err(),
        UNREACHABLE
    );
    assert_eq!(
        shell("while :; do echo content; done", None, &cancel, timeout).unwrap_err(),
        "response_too_large"
    );
    assert_eq!(
        shell("/bin/sleep 6", None, &cancel, Duration::from_millis(75)).unwrap_err(),
        "request_timeout"
    );
}

#[cfg(unix)]
#[test]
fn cancellation_reaps_child_and_descendants_even_with_blocked_stdin() {
    let cancel = AtomicBool::new(false);
    let start = Instant::now();
    std::thread::scope(|scope| {
        scope.spawn(|| {
            std::thread::sleep(Duration::from_millis(75));
            cancel.store(true, Ordering::Release);
        });
        assert_eq!(
            shell(
                "/bin/sleep 6 & wait",
                Some(&"x".repeat(65536)),
                &cancel,
                Duration::from_secs(4)
            )
            .unwrap_err(),
            "cancelled"
        );
    });
    assert!(start.elapsed() < Duration::from_secs(3));
}

#[test]
fn timeline_receipt_and_document_limits() {
    let turns = args(&format!(
        "timeline --session-ref sref1_{} --turns-stdin",
        "a".repeat(64)
    ));
    assert!(validate(&turns, None).is_err());
    assert!(validate(&turns, Some(r#"{"turn_ids":["t1"]}"#)).is_ok());
    let mut document = String::from(r#"{"schema_version":1}"#);
    document.push_str(&" ".repeat(DOCUMENT_CAP - document.len()));
    assert!(decode(format!("{document}\r\n").as_bytes(), true).is_ok());
    assert_eq!(
        decode(format!("{document} ").as_bytes(), true).unwrap_err(),
        "response_too_large"
    );
}

#[test]
fn restored_sessions_never_ingest_or_contact_providers() {
    for (request, expected) in [
        (
            "status --summary",
            "status --json --summary --no-ingest --restored-read",
        ),
        ("today", "today --json --no-ingest --restored-read"),
        ("session list", "session list --json --no-ingest"),
        ("rules show --local", "rules show --json --local"),
        ("config get", "config get --json"),
        ("finops status", "finops status --json"),
    ] {
        assert_eq!(restored_argv(&args(request), None).unwrap(), args(expected));
    }
    for request in [
        "session show --session abc",
        "rules show --provider codex",
        "config get --provider muse",
        "vault status",
        "resources status",
        "doctor",
        "index refresh",
        "scan",
        "setup prerequisites",
        "uninstall",
        "status --restored-read",
    ] {
        assert!(restored_argv(&args(request), None).is_err(), "{request}");
    }
}

#[test]
fn long_pages_are_for_older_pages_of_a_chat_alone() {
    let chat = format!("timeline --session-ref sref1_{}", "a".repeat(64));
    let older = format!("{chat} --snapshot now --cursor before");
    let argv = validate(&args(&format!("{older} --page-size 500")), None).unwrap();
    assert!(argv.ends_with(&args("--page-size 500")) && argv.contains(&"--no-ingest".into()));
    for refused in [
        format!("{older} --page-size 100"),
        format!("{older} --page-size 500 --raw"),
        format!("{chat} --from-end --page-size 500"),
        "session list --page-size 500".into(),
        "--page-size 500".into(),
    ] {
        assert!(validate(&args(&refused), None).is_err(), "{refused}");
    }
}

#[test]
fn the_rune_probe_is_not_a_generic_ui_verb() {
    for request in [
        "rune-recovery",
        "rune-recovery --json",
        "desktop-transfer recover",
    ] {
        assert!(validate(&args(request), None).is_err());
    }
    assert_eq!(
        probe_command(Path::new("openbox"))
            .get_args()
            .collect::<Vec<_>>(),
        ["rune-recovery", "--json"]
    );
}

#[test]
#[ignore = "requires the development package built with the tagged Go sidecar"]
fn packaged_probe_reads_only_disposable_profiles() {
    use crate::startup::{Probe, Route};
    let host = PathBuf::from(std::env::var_os("RUNE_TEST_PACKAGED_HOST").unwrap());
    let cli = sibling(&host).unwrap();
    let lab = PathBuf::from(std::env::var_os("RUNE_PROBE_TEST_ROOT").unwrap())
        .canonicalize()
        .unwrap();
    let root = lab.join(format!("profile-{}", std::process::id()));
    std::fs::create_dir(&root).unwrap();
    let home = root.join(".openbox");
    let launch = || {
        let mut child = probe_command(&cli);
        child.current_dir(&root);
        Command::env_clear(&mut child);
        Command::envs(
            &mut child,
            [
                ("HOME", &root),
                ("USERPROFILE", &root),
                ("OPENBOX_HOME", &home),
                ("TMPDIR", &root),
                ("TMP", &root),
                ("TEMP", &root),
            ],
        );
        #[cfg(windows)]
        Command::envs(
            &mut child,
            [("SystemRoot", std::env::var_os("SystemRoot").unwrap())],
        );
        let bytes = run(
            child,
            None,
            &AtomicBool::new(false),
            Duration::from_secs(5),
            4096,
        )
        .unwrap();
        Probe::parse(&bytes).unwrap()
    };
    let setup =
        json!({"schema_version":1,"tools":[],"checker_options":[],"recovery_required":false});
    assert_eq!(launch().route(&setup), Route::Setup);
    assert_eq!(std::fs::read_dir(&root).unwrap().count(), 0);
    std::fs::create_dir(&home).unwrap();
    let path = home.join("desktop-transfer.json");
    let metadata=br#"{"id":"abababababababababababababababab","createdAt":"2026-11-25T09:30:00Z","sourceVersion":"0.9.0","retentionDays":60,"sessions":12}"#;
    std::fs::write(&path, metadata).unwrap();
    assert_eq!(launch().route(&setup), Route::Restored);
    let interrupted = home.join("transfer-recovery");
    std::fs::create_dir(&interrupted).unwrap();
    assert_eq!(launch().hold(), Some(Route::BackupRecovery));
    assert!(interrupted.is_dir());
    assert_eq!(std::fs::read(&path).unwrap(), metadata);
    assert_eq!(std::fs::read_dir(&home).unwrap().count(), 2);
    std::fs::remove_dir(&interrupted).unwrap();
    std::fs::write(&path, b"{").unwrap();
    assert_eq!(launch().hold(), Some(Route::Unknown));
    assert_eq!(std::fs::read(&path).unwrap(), b"{");
    std::fs::remove_file(&path).unwrap();
    std::fs::remove_dir(home).unwrap();
    std::fs::remove_dir(root).unwrap();
}

#[test]
fn local_workspace_attachments_use_the_receiving_contract_without_file_access() {
    use rune_argv::workspace::LocalAttachment;
    for name in [
        "../file",
        "bad//file",
        " ",
        "path\\file",
        "@README:1-2",
        "@absolute",
        "bad\nname",
    ] {
        assert!(
            LocalAttachment::prepare(name.into(), "text/plain", "test".into()).is_none(),
            "{name}"
        );
    }
    for (mime, value) in [
        ("text/plain", "\0"),
        ("image/jpeg", "AA=="),
        ("image/png", "AA=="),
        ("video/mp4", "sample"),
    ] {
        assert!(LocalAttachment::prepare("file".into(), mime, value.into()).is_none());
    }
    let item = LocalAttachment::prepare("docs/README.md".into(), "text/plain", "read this".into())
        .unwrap();
    assert_eq!(
        serde_json::to_vec(&item).unwrap(),
        br#"{"name":"docs/README.md","mime":"text/plain","data":"read this"}"#
    );
}

#[test]
fn archive_reader_requires_a_matching_session_and_identifier() {
    let digest = "a".repeat(64);
    let scope = format!("sref1_{digest}");
    let id = format!("ar1_{digest}_{}", "f".repeat(48));
    let input = json!({"session_ref":scope,"id":id}).to_string();
    assert_eq!(
        validate(&args("evidence list"), Some("{}")).unwrap(),
        args("evidence list --json")
    );
    assert_eq!(
        validate(&args("evidence show"), Some(&input)).unwrap(),
        args("evidence show --json")
    );
    assert!(validate(&args("evidence show"), Some("{}")).is_err());
    assert!(validate(&args("evidence list"), Some(&input)).is_err());
    for rejected in [
        json!({"id":id,"session_ref":format!("sref1_{}","b".repeat(64))}),
        json!({"id":id,"session_ref":scope,"path":"preview"}),
        json!({"id":"ar1_x","session_ref":scope}),
    ] {
        assert!(validate(&args("evidence show"), Some(&rejected.to_string())).is_err())
    }
    for verb in ["delete", "preserve"] {
        assert!(validate(&args(&format!("evidence {verb}")), Some(&input)).is_err());
    }
}

#[test]
fn a_read_waits_for_a_history_that_is_not_indexed_yet() {
    use std::cell::Cell;
    let cancel = AtomicBool::new(false);
    let refreshed = Cell::new(0);
    let refresh = || {
        refreshed.set(refreshed.get() + 1);
        Ok(())
    };
    // Two passes finish the history.
    let read = || match refreshed.get() {
        2 => Ok("page"),
        _ => Err(UNINDEXED.to_owned()),
    };
    assert_eq!(indexed(&cancel, read, refresh), Ok("page"));
    // Any other failure is told at once.
    let failed = || Err::<(), _>("cli_failed".to_owned());
    assert_eq!(indexed(&cancel, failed, refresh), Err("cli_failed".into()));
    assert_eq!(refreshed.get(), 2);
    // Nobody waits for a page that was left.
    cancel.store(true, Ordering::Release);
    let unread = || Err::<(), _>(UNINDEXED.to_owned());
    assert_eq!(indexed(&cancel, unread, refresh), Err("cancelled".into()));
}
