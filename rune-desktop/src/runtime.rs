//! Synchronous CLI boundary for a background Rune task. The caller owns
//! scheduling, request cancellation and discarding stale results.
use serde_json::Value;
use std::io::{Read, Write};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{Duration, Instant};

pub mod changes;
pub mod flight;
pub mod guest;
pub mod stored;
pub mod watch;

const DOCUMENT_CAP: usize = 2 << 20;
const STREAM_CAP: usize = 16 << 20;
const PROBE_CAP: usize = 4096;

/// Why a change did not happen, in the CLI's own words where it gave any.
#[derive(Clone, Debug, PartialEq)]
pub struct Failure {
    pub code: String,
    pub message: String,
    pub body: Option<Value>,
}

impl Failure {
    pub fn new(code: &str, message: &str) -> Self {
        Self {
            code: code.into(),
            message: message.into(),
            body: None,
        }
    }
    fn missing() -> Self {
        Self::new(
            "cli_unavailable",
            "Catalyst couldn’t find its bundled command-line tool.",
        )
    }
    fn broken() -> Self {
        Self::new(
            "protocol",
            "Something went wrong inside Catalyst. Try again, or send feedback if it keeps happening.",
        )
    }
    fn cancelled() -> Self {
        Self::new("cancelled", "Canceled")
    }
    /// The message a screen shows: the CLI's, or its code when it said nothing.
    pub fn text(&self) -> &str {
        if self.message.is_empty() {
            &self.code
        } else {
            &self.message
        }
    }
}

fn probe_command(cli: &Path) -> Command {
    let mut command = rune_argv::no_console::command(cli);
    command.args(["rune-recovery", "--json"]);
    command
}

pub fn probe(cancel: &AtomicBool) -> Result<crate::startup::Probe, String> {
    if cancel.load(Ordering::Acquire) {
        return Err("cancelled".into());
    }
    let host = std::env::current_exe().map_err(|_| "cli_unavailable")?;
    probe_beside(&sibling(&host)?, cancel)
}

fn probe_beside(own: &Path, cancel: &AtomicBool) -> Result<crate::startup::Probe, String> {
    let looked = regular_program(own)
        .ok()
        .and_then(|()| watch::look(own, cancel));
    let probe = match looked {
        Some(bytes) => Ok(bytes),
        None => run(
            probe_command(own),
            None,
            cancel,
            Duration::from_secs(5),
            PROBE_CAP,
        ),
    }
    .and_then(|bytes| crate::startup::Probe::parse(&bytes));
    // Both programs may be asked for their version. That waits until no setup,
    // removal or recovery is known to be under way. Until then, and whenever
    // this cannot be told, no program may touch the data.
    let Ok(mut probe) = probe else {
        // A look that was called off learned nothing. Others may be reading.
        if !cancel.load(Ordering::Acquire) {
            guest::withdraw();
        }
        return probe;
    };
    if probe.hold().is_none() {
        probe.standing = guest::check(own, |cli| version(cli, cancel));
    } else {
        guest::withdraw();
    }
    Ok(probe)
}

fn version(cli: &Path, cancel: &AtomicBool) -> Option<Value> {
    let mut command = rune_argv::no_console::command(cli);
    command.args(["version", "--json"]);
    let bytes = run(command, None, cancel, Duration::from_secs(5), 64 << 10).ok()?;
    serde_json::from_slice(&bytes).ok()
}

/// The CLI this window may read and change through right now, and as what:
/// the one the Catalyst app installed for a guest, or the one beside this app
/// for its owner. In every other standing there is none.
pub(crate) fn granted() -> Result<guest::Grant, String> {
    let grant = guest::grant().ok_or("setup_required")?;
    regular_program(&grant.program)?;
    Ok(grant)
}

pub fn read(args: &[String], cancel: &AtomicBool) -> Result<Vec<Value>, String> {
    request(args, None, cancel)
}

pub fn read_query(args: &[String], input: &str, cancel: &AtomicBool) -> Result<Vec<Value>, String> {
    request(args, Some(input), cancel)
}

fn request(
    args: &[String],
    input: Option<&str>,
    cancel: &AtomicBool,
) -> Result<Vec<Value>, String> {
    let argv = validate(args, input)?;
    execute(argv, input, cancel)
}

// Preserve the restricted archive path in the shipping CLI bridge. Host-only
// flags are added after validation and cannot be supplied by UI input.
fn restored_argv(args: &[String], input: Option<&str>) -> Result<Vec<String>, String> {
    let mut argv = validate(args, input)?;
    let verb = argv[0].as_str();
    let action = argv[1].as_str();
    match (verb, action) {
        ("status" | "today", _) => argv.push("--restored-read".into()),
        ("attention" | "activity" | "review" | "timeline", _) | ("session", "list") => {}
        ("trace", _) if !argv.iter().any(|a| a == "--against-core") => {}
        ("session", "show") if argv.iter().any(|a| a == "--session-ref") => {}
        ("finops", "summary" | "items" | "receipt" | "status") | ("safety", "show") => {}
        ("config", "schema" | "get") if argv.len() == 3 => {}
        ("rules", "show") if argv.iter().any(|a| a == "--local") => {}
        _ => return Err("setup_required".into()),
    }
    Ok(argv)
}

pub fn restored_read(
    args: &[String],
    input: Option<&str>,
    cancel: &AtomicBool,
) -> Result<Vec<Value>, String> {
    execute(restored_argv(args, input)?, input, cancel)
}

// This operation updates only the CLI read index. It never accepts app or provider arguments.
pub fn refresh_index(cancel: &AtomicBool) -> Result<(), String> {
    let cmd =
        rune_argv::validate(&["index".into(), "refresh".into()]).map_err(|_| "invalid_request")?;
    if cmd.mutating || cmd.argv != ["index", "refresh", "--json"] {
        return Err("invalid_request".into());
    }
    let result = execute(cmd.argv, None, cancel)?;
    if let [doc] = result.as_slice()
        && doc["ran"].is_boolean()
    {
        Ok(())
    } else {
        Err("invalid_response".into())
    }
}

/// Why a read of the resource service failed when that service is not running.
pub(crate) const UNREACHABLE: &str = "not_running";

/// Why a read failed that needs the whole history while it is not indexed yet.
const UNINDEXED: &str = "index_unavailable";

/// Repeats a read until the history it needs is indexed. The CLI reads a large
/// history for a few seconds at a time, and each refresh goes on from there.
/// A page's own reads never write the index, so somebody has to ask.
pub(crate) fn indexed<T>(
    cancel: &AtomicBool,
    mut read: impl FnMut() -> Result<T, String>,
    mut refresh: impl FnMut() -> Result<(), String>,
) -> Result<T, String> {
    let began = Instant::now();
    loop {
        match read() {
            Err(why) if why == UNINDEXED && began.elapsed() < Duration::from_secs(30) => {
                if cancel.load(Ordering::Acquire) {
                    return Err("cancelled".into());
                }
                refresh()?;
                // Another program may be indexing, and then this one was quick.
                std::thread::sleep(Duration::from_millis(100));
            }
            answer => return answer,
        }
    }
}

fn execute(
    argv: Vec<String>,
    input: Option<&str>,
    cancel: &AtomicBool,
) -> Result<Vec<Value>, String> {
    if cancel.load(Ordering::Acquire) {
        return Err("cancelled".into());
    }
    let mut command = rune_argv::no_console::command(granted()?.program);
    command.args(&argv);
    let single = single(&argv[0]);
    let limit = if single { DOCUMENT_CAP + 2 } else { STREAM_CAP };
    let bytes = run(command, input, cancel, Duration::from_secs(30), limit).map_err(|why| {
        if why == UNREACHABLE && argv[0] != "resources" {
            "cli_failed".into()
        } else {
            why
        }
    })?;
    decode(&bytes, single)
}

/// These commands print exactly one document, on one line.
fn single(verb: &str) -> bool {
    matches!(verb, "timeline" | "finops")
}

pub(crate) fn sibling(host: &Path) -> Result<PathBuf, String> {
    let path = host.with_file_name(format!("openbox{}", std::env::consts::EXE_SUFFIX));
    regular_program(&path)?;
    Ok(path)
}

/// Refuses anything another account could have put there or could change.
fn regular_program(path: &Path) -> Result<(), String> {
    let info = path.symlink_metadata().map_err(|_| "cli_unavailable")?;
    if !info.is_file() {
        return Err("cli_unavailable".into());
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let mode = info.permissions().mode();
        if mode & 0o111 == 0 || mode & 0o022 != 0 {
            return Err("cli_unavailable".into());
        }
    }
    #[cfg(windows)]
    {
        use std::os::windows::fs::MetadataExt;
        if info.file_attributes() & 0x400 != 0 {
            return Err("cli_unavailable".into());
        }
    }
    Ok(())
}

/// Asks for long pages of a chat. Only this window does, so the command list
/// it shares with the Catalyst app does not have it.
pub(crate) const LONG_PAGE: [&str; 2] = ["--page-size", "500"];

fn validate(args: &[String], input: Option<&str>) -> Result<Vec<String>, String> {
    let reject = "invalid_request";
    let long = args.ends_with(&LONG_PAGE.map(str::to_owned));
    let (args, extra) = args.split_at(args.len() - if long { LONG_PAGE.len() } else { 0 });
    // It goes with two reads alone: an older page of an open chat, and a
    // search of all of it.
    let whole =
        |args: &[String]| args[5] == "--cursor" || args[5..] == ["--from-end", "--query-stdin"];
    if long && !(args.len() == 7 && args[0] == "timeline" && whole(args)) {
        return Err(reject.into());
    }
    let cmd = rune_argv::validate(args).map_err(|_| reject)?;
    if cmd.mutating || rune_argv::cancellable(&cmd) {
        return Err(reject.into());
    }
    rune_argv::validate_input(&cmd, input).map_err(|_| reject)?;
    let mut argv = cmd.argv;
    let verb = argv[0].as_str();
    let action = argv[1].as_str();
    let has = |flag| argv.iter().any(|s| s == flag);
    if verb == "evidence" {
        if !crate::archive::valid_request(action, input) {
            return Err(reject.into());
        }
    } else if verb == "setup" && action == "runtime" {
        if !rune_argv::runtime_status(input) {
            return Err(reject.into());
        }
    } else if has("--query-stdin") || has("--turns-stdin") {
        let cap = if verb == "finops" {
            64 << 10
        } else {
            rune_argv::QUERY_DOCUMENT_CAP
        };
        let raw = input.filter(|s| s.len() <= cap).ok_or(reject)?;
        if !matches!(serde_json::from_str::<Value>(raw), Ok(Value::Object(_))) {
            return Err(reject.into());
        }
    } else if input.is_some() {
        return Err(reject.into());
    }
    // Some commands classified as reads also refresh the index or start a
    // service. Use the CLI's read-only flags and fail closed on new verbs.
    match (verb, action) {
        ("status" | "attention" | "today" | "activity" | "timeline" | "review" | "trace", _)
        | ("session", "list" | "show")
        | ("checks", "review") => {
            if !has("--no-ingest") && !has("--raw-fresh") {
                // Only trace can end with a positional identifier.
                let index = argv.len() - usize::from(verb == "trace" && !has("--list"));
                argv.insert(index, "--no-ingest".into());
            }
        }
        ("finops", "summary" | "items" | "receipt") => argv.push("--no-worker".into()),
        ("finops", "status" | "outcome")
        | ("session", "peers")
        | ("config", "schema" | "get")
        | ("resources", "status" | "review")
        | ("vault", "status" | "templates")
        | ("storage" | "git-hooks" | "lms", "status")
        | ("rules" | "safety", "show")
        | ("evidence", "list" | "show")
        | ("setup", "runtime" | "prerequisites")
        | ("version" | "doctor" | "scan", _) => {}
        _ => return Err(reject.into()),
    }
    argv.extend_from_slice(extra);
    Ok(argv)
}

fn decode(bytes: &[u8], single: bool) -> Result<Vec<Value>, String> {
    let text = std::str::from_utf8(bytes).map_err(|_| "invalid_response")?;
    if single && text.lines().count() != 1 {
        return Err("invalid_response".into());
    }
    let mut result = Vec::new();
    for line in text.lines() {
        if single && line.len() > DOCUMENT_CAP {
            return Err("response_too_large".into());
        }
        if !single && line.trim().is_empty() {
            continue;
        }
        if line.contains('\r') {
            return Err("invalid_response".into());
        }
        let value: Value = serde_json::from_str(line).map_err(|_| "invalid_response")?;
        if !value.is_object() {
            return Err("invalid_response".into());
        }
        if !value["schema_version"]
            .as_f64()
            .is_some_and(|n| n.trunc() == 1.0)
        {
            return Err("upgrade_required".into());
        }
        result.push(value);
    }
    if result.is_empty() {
        return Err("invalid_response".into());
    }
    Ok(result)
}

// Read and write concurrently. Either pipe can block while the child is
// running, so the supervisor alone owns timeouts and termination.
fn run(
    mut command: Command,
    input: Option<&str>,
    cancel: &AtomicBool,
    timeout: Duration,
    limit: usize,
) -> Result<Vec<u8>, String> {
    command
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .stdin(if input.is_some() {
            Stdio::piped()
        } else {
            Stdio::null()
        });
    #[cfg(unix)]
    std::os::unix::process::CommandExt::process_group(&mut command, 0);
    #[cfg(test)]
    started::note(&command);
    let mut child = command.spawn().map_err(|_| "cli_unavailable")?;
    #[cfg(windows)]
    let stop_group = rune_argv::attach_job(&child);
    #[cfg(unix)]
    let stop_group = {
        let pid = child.id() as libc::pid_t;
        Ok::<_, std::io::Error>(move || {
            // SAFETY: process_group(0) created a group led by this child.
            // Signal only that group, once, immediately on exit or cancellation.
            unsafe {
                libc::kill(-pid, libc::SIGKILL);
            }
        })
    };

    let mut stop_group = stop_group.ok();
    let result = (|| {
        if stop_group.is_none() {
            return Err("cli_unavailable".into());
        }
        let began = Instant::now();
        let deadline = began + timeout;
        let mut stdout = child
            .stdout
            .take()
            .ok_or("cli_failed")?
            .take(limit as u64 + 1);
        let reader = std::thread::Builder::new()
            .spawn(move || {
                let mut bytes = Vec::new();
                stdout.read_to_end(&mut bytes).map_err(|_| "cli_failed")?;
                if bytes.len() > limit {
                    return Err("response_too_large");
                }
                Ok(bytes)
            })
            .map_err(|_| "cli_failed")?;
        let mut writer = if let Some(mut stdin) = child.stdin.take() {
            let bytes = input.unwrap_or_default().as_bytes().to_owned();
            Some(
                std::thread::Builder::new()
                    .spawn(move || stdin.write_all(&bytes))
                    .map_err(|_| "cli_failed")?,
            )
        } else {
            None
        };
        let mut status = None;
        let mut reader = Some(reader);
        let mut output = None;
        loop {
            if cancel.load(Ordering::Acquire) {
                return Err("cancelled".into());
            }
            if Instant::now() >= deadline {
                return Err("request_timeout".into());
            }
            if status.is_none() {
                status = child.try_wait().map_err(|_| "cli_failed")?;
                if status.is_some()
                    && let Some(stop) = stop_group.take()
                {
                    stop();
                }
            }
            if writer.as_ref().is_some_and(|w| w.is_finished()) {
                writer
                    .take()
                    .unwrap()
                    .join()
                    .map_err(|_| "cli_failed")?
                    .map_err(|_| "cli_failed")?;
            }
            if reader.as_ref().is_some_and(|r| r.is_finished()) {
                output = Some(reader.take().unwrap().join().map_err(|_| "cli_failed")??);
            }
            if let Some(exit) = status
                && writer.is_none()
                && let Some(bytes) = output.take()
            {
                if !exit.success() {
                    let why = serde_json::from_slice::<Value>(&bytes);
                    if why.is_ok_and(|doc| doc["code"] == UNINDEXED) {
                        return Err(UNINDEXED.into());
                    }
                    // The CLI's exit code for a background service that did not answer.
                    let away = exit.code() == Some(3);
                    return Err(if away { UNREACHABLE } else { "cli_failed" }.into());
                }
                return Ok(bytes);
            }
            // Most commands end within a tenth of a second.
            let quick = began.elapsed() < Duration::from_millis(300);
            std::thread::sleep(Duration::from_millis(if quick { 1 } else { 10 }));
        }
    })();
    if let Some(stop) = stop_group {
        stop();
    }
    let _ = child.kill();
    let _ = child.wait();
    result
}

#[cfg(test)]
#[path = "runtime/tests.rs"]
mod tests;

/// Which programs this window started, for the test that counts them.
#[cfg(test)]
pub(crate) mod started {
    use std::{process::Command, sync::Mutex};
    static STARTED: Mutex<Vec<String>> = Mutex::new(Vec::new());
    pub(super) fn note(command: &Command) {
        let words: Vec<_> = command.get_args().map(|a| a.to_string_lossy()).collect();
        STARTED.lock().unwrap().push(words.join(" "));
    }
    pub(crate) fn take() -> Vec<String> {
        std::mem::take(&mut STARTED.lock().unwrap())
    }
}
