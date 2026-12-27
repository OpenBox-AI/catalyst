//! Runs the stable CLI one command at a time on behalf of the UI. Commands
//! pass the allow-list in [`crate::argv`] first; state-changing commands are
//! serialised through one async mutex, read-only ones run concurrently. Each
//! child gets its own process group so quitting can stop it together with
//! anything it started. Stdin carries secrets and is never logged.

use std::collections::HashMap;
use std::fmt;
use std::io;
use std::path::Path;
use std::process::Stdio;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex as StdMutex};
use std::time::Duration;

use serde::Serialize;
use tokio::io::{AsyncBufReadExt, AsyncRead, AsyncReadExt, AsyncWriteExt, BufReader};
use tokio::sync::Mutex;

use crate::argv;
#[path = "compilation.rs"]
pub(crate) mod compilation;

/// stderr kept for the error view; the tail is what explains a failure.
const STDERR_CAP: usize = 64 * 1024;
/// How long to keep reading output after the CLI exited, in case something it
/// started still holds the pipe open.
const DRAIN: Duration = Duration::from_secs(2);

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Exit {
    /// None when the process was ended by a signal.
    pub code: Option<i32>,
    pub stderr: String,
}

#[derive(Debug)]
pub enum RunError {
    /// The app is quitting and starts no new command.
    Closing,
    Spawn(io::Error),
    Io(io::Error),
    ResponseTooLarge,
    InvalidTimelineResponse,
    InvalidFinopsRequest,
    RequestTimeout,
}

impl fmt::Display for RunError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            RunError::Closing => write!(f, "Catalyst is quitting"),
            RunError::Spawn(e) => write!(f, "could not start the Catalyst CLI: {e}"),
            RunError::Io(e) => write!(f, "talking to the Catalyst CLI failed: {e}"),
            RunError::ResponseTooLarge => write!(f, "response_too_large"),
            RunError::InvalidTimelineResponse => write!(f, "invalid timeline response"),
            RunError::InvalidFinopsRequest => write!(f, "invalid FinOps request"),
            RunError::RequestTimeout => write!(f, "request_timeout"),
        }
    }
}

impl std::error::Error for RunError {}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub struct Shutdown {
    /// Read-only commands that were stopped.
    pub stopped_read_only: usize,
    /// A state-changing command was still running when quit was asked.
    pub waited_for_change: bool,
    /// It outlived the grace period and was sent SIGTERM.
    pub terminated_change: bool,
}

struct Tracked {
    pid: u32,
    mutating: bool,
    #[cfg(windows)]
    setup_job: Option<crate::setup_job::SetupJob>,
}

#[derive(Default)]
pub struct Runner {
    mutate: Mutex<()>,
    children: Arc<StdMutex<HashMap<u64, Tracked>>>,
    next: AtomicU64,
    closing: AtomicBool,
    compilations: StdMutex<HashMap<String, compilation::Operation>>,
}

/// Removes a child from the registry however its run ends.
struct Registration {
    children: Arc<StdMutex<HashMap<u64, Tracked>>>,
    id: u64,
}

impl Drop for Registration {
    fn drop(&mut self) {
        self.children
            .lock()
            .unwrap_or_else(|p| p.into_inner())
            .remove(&self.id);
    }
}

#[cfg(unix)]
struct StartupProbeGroup(Option<u32>);

#[cfg(unix)]
impl Drop for StartupProbeGroup {
    fn drop(&mut self) {
        if let Some(pid) = self.0 {
            kill_owned_group(pid);
        }
    }
}

/// The largest timeline or FinOps document, without its newline, the UI receives.
pub(crate) const TIMELINE_DOCUMENT_CAP: usize = 2 << 20;

fn validate_finops_input(cmd: &argv::Command, input: Option<&str>) -> Result<(), RunError> {
    // `status` and `outcome` take everything they need from argv.
    if cmd.argv.get(1).is_some_and(|v| v == "status" || v == "outcome") {
        return if input.is_none() { Ok(()) } else { Err(RunError::InvalidFinopsRequest) };
    }
    let input = input.ok_or(RunError::InvalidFinopsRequest)?;
    if input.len() > 64 * 1024 || input.contains('\0') {
        return Err(RunError::InvalidFinopsRequest);
    }
    let value: serde_json::Value = serde_json::from_str(input)
        .map_err(|_| RunError::InvalidFinopsRequest)?;
    if !value.is_object() { return Err(RunError::InvalidFinopsRequest); }
    Ok(())
}

async fn forward_timeline<R: AsyncRead + Unpin>(
    mut reader: R,
    on_line: &mut (impl FnMut(String) + Send),
) -> Result<(), RunError> {
    let mut bytes = Vec::new();
    let mut chunk = [0u8; 8192];
    loop {
        let n = reader.read(&mut chunk).await.map_err(RunError::Io)?;
        if n == 0 {
            break;
        }
        if bytes.len() + n > TIMELINE_DOCUMENT_CAP + 2 {
            return Err(RunError::ResponseTooLarge);
        }
        bytes.extend_from_slice(&chunk[..n]);
        if bytes.len() > TIMELINE_DOCUMENT_CAP && !bytes.ends_with(b"\n") && !bytes.ends_with(b"\r")
        {
            return Err(RunError::ResponseTooLarge);
        }
    }
    if bytes.ends_with(b"\n") {
        bytes.pop();
        if bytes.ends_with(b"\r") {
            bytes.pop();
        }
    }
    if bytes.len() > TIMELINE_DOCUMENT_CAP {
        return Err(RunError::ResponseTooLarge);
    }
    let text = String::from_utf8(bytes).map_err(|_| RunError::InvalidTimelineResponse)?;
    let doc: serde_json::Value =
        serde_json::from_str(&text).map_err(|_| RunError::InvalidTimelineResponse)?;
    if !doc.is_object() || text.contains(['\n', '\r']) {
        return Err(RunError::InvalidTimelineResponse);
    }
    on_line(text);
    Ok(())
}

#[cfg(unix)]
fn kill_owned_group(pid: u32) {
    // Call only during supervisor cleanup; never schedule a later signal after reaping.
    unsafe {
        libc::kill(-(pid as i32), libc::SIGKILL);
    }
}

#[cfg(not(unix))]
fn kill_owned_group(_pid: u32) {}

async fn stop_timeline_child(child: &mut tokio::process::Child, pid: u32) {
    terminate_group(pid);
    tokio::time::sleep(Duration::from_millis(150)).await;
    kill_owned_group(pid);
    let _ = child.start_kill();
    let _ = child.wait().await;
}

async fn supervise_timeline(
    mut child: tokio::process::Child,
    input: Option<String>,
    mut cancelled: tokio::sync::oneshot::Receiver<()>,
    _registration: Registration,
    bounded: bool,
) -> Result<(Exit, String), RunError> {
    let pid = child.id().ok_or(RunError::InvalidTimelineResponse)?;
    let stdout = child.stdout.take().expect("piped timeline stdout");
    let stderr = child.stderr.take().expect("piped timeline stderr");
    let stdin = child.stdin.take();
    let mut stderr_task = tokio::spawn(read_capped(stderr));
    let reading = async move {
        if let (Some(input), Some(mut pipe)) = (input, stdin) {
            if let Err(e) = pipe.write_all(input.as_bytes()).await {
                if e.kind() != io::ErrorKind::BrokenPipe {
                    return Err(RunError::Io(e));
                }
            }
        }
        let mut document = String::new();
        forward_timeline(stdout, &mut |line| document = line).await?;
        Ok(document)
    };
    tokio::pin!(reading);
    let mut document = None;
    let mut reaped = false;
    let deadline = tokio::time::sleep(Duration::from_secs(30));
    tokio::pin!(deadline);
    let result = loop {
        tokio::select! {
            _ = &mut deadline, if bounded => break Err(RunError::RequestTimeout),
            _ = &mut cancelled => break Err(RunError::Closing),
            r = &mut reading, if document.is_none() => match r {
                Ok(value) => document = Some(value),
                Err(error) => break Err(error),
            },
            status = child.wait() => {
                let status = match status { Ok(s) => s, Err(e) => break Err(RunError::Io(e)) };
                reaped = true;
                // A read-only CLI cannot leave background work behind. Signal now,
                // before pipe drainage, without a delayed signal to a reusable ID.
                kill_owned_group(pid);
                let output = match document.take() {
                    Some(s) => s,
                    None => match tokio::time::timeout(DRAIN, &mut reading).await {
                        Ok(Ok(s)) => s,
                        Ok(Err(e)) => break Err(e),
                        Err(_) => break Err(RunError::InvalidTimelineResponse),
                    }
                };
                break Ok((status, output));
            }
        }
    };
    if !reaped {
        stop_timeline_child(&mut child, pid).await;
    }
    let diagnostics = match tokio::time::timeout(DRAIN, &mut stderr_task).await {
        Ok(Ok(text)) => text,
        _ => {
            stderr_task.abort();
            let _ = stderr_task.await;
            String::new()
        }
    };
    result.map(|(status, document)| {
        (
            Exit {
                code: status.code(),
                stderr: diagnostics,
            },
            document,
        )
    })
}

/// Forwards each non-blank line, CR stripped. This is the splitter the UI's
/// tests mirror (`splitLines` in src/cli/bridge.ts).
pub async fn forward_lines<R: AsyncRead + Unpin>(
    reader: R,
    on_line: &mut (impl FnMut(String) + Send),
) -> io::Result<()> {
    let mut lines = BufReader::new(reader).lines();
    while let Some(line) = lines.next_line().await? {
        let line = line.strip_suffix('\r').unwrap_or(&line);
        if !line.trim().is_empty() {
            on_line(line.to_string());
        }
    }
    Ok(())
}

async fn read_capped<R: AsyncRead + Unpin>(mut reader: R) -> String {
    let mut buf = Vec::new();
    let mut chunk = [0u8; 8192];
    loop {
        match reader.read(&mut chunk).await {
            Ok(0) | Err(_) => break,
            Ok(n) => {
                buf.extend_from_slice(&chunk[..n]);
                if buf.len() > STDERR_CAP {
                    buf.drain(..buf.len() - STDERR_CAP);
                }
            }
        }
    }
    let text = String::from_utf8_lossy(&buf);
    let mut start = text.len().saturating_sub(STDERR_CAP);
    while !text.is_char_boundary(start) {
        start += 1;
    }
    text[start..].to_owned()
}

#[cfg(unix)]
fn terminate_group(pid: u32) {
    // The child leads its own group (process_group(0)), so its group id is
    // its pid. SIGTERM only: a state-changing CLI must get to clean up.
    if let Ok(pgid) = i32::try_from(pid) {
        // SAFETY: killpg has no memory-safety preconditions.
        unsafe {
            libc::killpg(pgid, libc::SIGTERM);
        }
    }
}

#[cfg(not(unix))]
fn terminate_group(_pid: u32) {
    // Windows process-tree termination is added with the Windows port.
}

impl Runner {
    pub fn new() -> Self {
        Self::default()
    }

    fn track(&self, pid: u32, mutating: bool) -> Registration {
        let id = self.next.fetch_add(1, Ordering::Relaxed);
        self.children
            .lock()
            .unwrap_or_else(|p| p.into_inner())
            .insert(id, Tracked {
                pid,
                mutating,
                #[cfg(windows)]
                setup_job: None,
            });
        Registration {
            children: Arc::clone(&self.children),
            id,
        }
    }

    fn signal(&self, mutating: bool) -> usize {
        let children = self.children.lock().unwrap_or_else(|p| p.into_inner());
        let mut n = 0;
        for c in children.values().filter(|c| c.mutating == mutating) {
            #[cfg(windows)]
            if let Some(job) = &c.setup_job {
                n += usize::from(job.stop());
                continue;
            }
            terminate_group(c.pid);
            n += 1;
        }
        n
    }

    /// True while a state-changing command runs (or waits to run).
    pub fn changing(&self) -> bool {
        self.mutate.try_lock().is_err()
    }

    /// Runs `program` with the validated argv, writes `stdin` and closes it,
    /// and calls `on_line` for each stdout line as it arrives.
    pub async fn run(
        &self,
        program: &Path,
        cmd: &argv::Command,
        stdin: Option<String>,
        mut on_line: impl FnMut(String) + Send,
    ) -> Result<Exit, RunError> {
        let _turn = if cmd.mutating {
            Some(self.mutate.lock().await)
        } else {
            None
        };
        if self.closing.load(Ordering::SeqCst) {
            return Err(RunError::Closing);
        }

        let finops = cmd.argv.first().is_some_and(|v| v == "finops");
        if finops {
            validate_finops_input(cmd, stdin.as_deref())?;
        }
        if finops || cmd.argv.first().is_some_and(|v| v == "timeline") {
            if !finops && stdin.as_ref().is_some_and(|s| s.len() > argv::QUERY_DOCUMENT_CAP) {
                return Err(RunError::InvalidTimelineResponse);
            }
            let mut proc = tokio::process::Command::from(crate::no_console::command(program));
            proc.args(&cmd.argv)
                .stdin(if stdin.is_some() {
                    Stdio::piped()
                } else {
                    Stdio::null()
                })
                .stdout(Stdio::piped())
                .stderr(Stdio::piped())
                .kill_on_drop(true);
            #[cfg(unix)]
            proc.process_group(0);
            let child = proc.spawn().map_err(RunError::Spawn)?;
            let registration = self.track(child.id().expect("spawned bounded child"), cmd.mutating);
            let (cancel, cancelled) = tokio::sync::oneshot::channel();
            let supervisor =
                tokio::spawn(supervise_timeline(child, stdin, cancelled, registration, finops));
            let result = supervisor
                .await
                .map_err(|_| RunError::InvalidTimelineResponse)?;
            drop(cancel);
            let (exit, document) = result?;
            on_line(document);
            return Ok(exit);
        }

        // Startup can abandon these read-only probes at its deadline.
        let cancellable_probe = !cmd.mutating
            && cmd.argv.get(0..2).is_some_and(|args| {
                (args[0] == "setup"
                    && ["pending", "prerequisites", "managed-engine", "check-lanes"]
                        .contains(&args[1].as_str()))
                    || args == [crate::protection::MENU_ID, "status"]
            });
        let mut proc = tokio::process::Command::from(crate::no_console::command(program));
        proc.args(&cmd.argv)
            .stdin(if stdin.is_some() {
                Stdio::piped()
            } else {
                Stdio::null()
            })
            .stdout(Stdio::piped())
            .stderr(Stdio::piped())
            .kill_on_drop(
                cancellable_probe
                    || cmd.argv.get(0..2).is_some_and(|args| args == ["setup", "runtime"]),
            );
        #[cfg(unix)]
        proc.process_group(0);
        let mut child = proc.spawn().map_err(RunError::Spawn)?;
        let _registration = child.id().map(|pid| self.track(pid, cmd.mutating));
        #[cfg(unix)]
        let mut probe_group = StartupProbeGroup(child.id().filter(|_| cancellable_probe));

        #[cfg(windows)]
        if cmd.argv.first().is_some_and(|verb| verb == "setup")
            && cmd.argv.get(1).is_some_and(|verb| verb == "run" || verb == "prepare-jev" || (verb == "runtime" && cmd.mutating))
        {
            // The Go worker waits for JSON input. Assign it before writing
            // stdin so it cannot mutate or spawn a child outside the job.
            let job = child
                .raw_handle()
                .ok_or_else(|| io::Error::other("missing Windows setup worker handle"))
                .and_then(crate::setup_job::SetupJob::attach);
            match (job, &_registration) {
                (Ok(job), Some(registration)) => {
                    let mut children = self.children.lock().unwrap_or_else(|p| p.into_inner());
                    if self.closing.load(Ordering::SeqCst) {
                        let _ = job.stop();
                    }
                    children.get_mut(&registration.id).expect("tracked setup worker").setup_job =
                        Some(job);
                }
                (result, _) => {
                    let _ = child.start_kill();
                    let _ = child.wait().await;
                    return Err(RunError::Spawn(result.err().unwrap_or_else(|| {
                        io::Error::other("missing Windows setup worker registration")
                    })));
                }
            }
        }

        if let (Some(input), Some(mut pipe)) = (stdin, child.stdin.take()) {
            match pipe.write_all(input.as_bytes()).await {
                Ok(()) => {}
                // A CLI that exits before reading its input reports that itself.
                Err(e) if e.kind() == io::ErrorKind::BrokenPipe => {}
                Err(e) => return Err(RunError::Io(e)),
            }
            drop(pipe);
        }

        let stderr = child.stderr.take().map(|e| tokio::spawn(read_capped(e)));
        let stdout = child
            .stdout
            .take()
            .ok_or_else(|| RunError::Io(io::Error::other("no stdout pipe")))?;

        let reading = forward_lines(stdout, &mut on_line);
        tokio::pin!(reading);
        let mut read_done = false;
        let status = loop {
            tokio::select! {
                r = &mut reading, if !read_done => {
                    r.map_err(RunError::Io)?;
                    read_done = true;
                }
                s = child.wait() => {
                    let status = s.map_err(RunError::Io)?;
                    #[cfg(unix)]
                    {
                        probe_group.0 = None;
                    }
                    break status;
                }
            }
        };
        if !read_done {
            if let Ok(r) = tokio::time::timeout(DRAIN, &mut reading).await {
                r.map_err(RunError::Io)?;
            }
        }
        let stderr = match stderr {
            Some(task) => tokio::time::timeout(DRAIN, task)
                .await
                .ok()
                .and_then(Result::ok)
                .unwrap_or_default(),
            None => String::new(),
        };
        Ok(Exit {
            code: status.code(),
            stderr,
        })
    }

    /// The transaction owner cannot restore files until all its workers stop.
    /// Unlike ordinary quit, explicit setup cancellation escalates for this
    /// private runner only; no Settings or user-owned process is registered here.
    pub(crate) async fn cancel_setup_commands(&self) -> Result<(), String> {
        self.shutdown(Duration::from_millis(150)).await;
        let pids: Vec<u32> = self
            .children
            .lock()
            .unwrap_or_else(|p| p.into_inner())
            .values()
            .map(|c| c.pid)
            .collect();
        for pid in pids {
            kill_owned_group(pid);
        }
        let _finished = tokio::time::timeout(Duration::from_secs(5), self.mutate.lock())
            .await
            .map_err(|_| {
                "Setup's worker has not stopped; recovery will resume after it exits".to_string()
            })?;
        Ok(())
    }

    /// Quit: no new commands start, read-only commands are stopped now, and a
    /// state-changing command gets `grace` to finish before SIGTERM. Never SIGKILL.
    pub async fn shutdown(&self, grace: Duration) -> Shutdown {
        self.closing.store(true, Ordering::SeqCst);
        let mut report = Shutdown {
            stopped_read_only: self.signal(false),
            ..Shutdown::default()
        };
        if self.changing() {
            report.waited_for_change = true;
            if tokio::time::timeout(grace, self.mutate.lock())
                .await
                .is_err()
            {
                report.terminated_change = self.signal(true) > 0;
                let _ = tokio::time::timeout(grace, self.mutate.lock()).await;
            }
        }
        report
    }
}

/// What the UI receives on its channel: each stdout line, then the exit.
#[derive(Debug, Clone, Serialize)]
#[serde(tag = "kind", rename_all = "lowercase")]
pub enum RunnerMessage {
    Line { line: String },
    /// `mutating`: the command could change OpenBox state, so documents read
    /// from the local store trail it until the next ingest.
    Exit {
        code: i32,
        stderr: String,
        mutating: bool,
    },
}

/// The UI's only command for the CLI. Refused argv never starts a process.
#[tauri::command]
pub async fn run_cli(
    app: tauri::AppHandle,
    runner: tauri::State<'_, Arc<Runner>>,
    plans: tauri::State<'_, crate::admin::AdminPlans>,
    args: Vec<String>,
    stdin: Option<String>,
    on_event: tauri::ipc::Channel<RunnerMessage>,
) -> Result<(), String> {
    let mut cmd = argv::validate(&args).map_err(|e| e.to_string())?;
    let uninstall = cmd.argv.first().is_some_and(|arg| arg == "uninstall");
    let (_exclusive, _ordinary) = if uninstall {
        crate::setup::ensure_transfer_ready(&app)?;
        (Some(crate::setup::exclusive_operation(&app)?), None)
    } else {
        (None, Some(crate::setup::ordinary_operation(&app)?))
    };
    if argv::cancellable(&cmd) {
        return Err("this command runs under a cancel handle (run_cancellable)".into());
    }
    argv::validate_input(&cmd, stdin.as_deref()).map_err(|e| e.to_string())?;
    if args.get(0..2).is_some_and(|a| a == ["setup", "runtime"])
        && argv::setup_runtime_action(stdin.as_deref()).map_err(|e| e.to_string())? != "status"
    {
        return Err("Agent downloads run under the download coordinator".into());
    }

    if crate::setup::active(&app) {
        return Err("Setup is applying or restoring changes; wait for it to finish".into());
    }
    if args.first().is_some_and(|v| v == "setup") {
        let program = crate::install::app_paths(&app)?.bundled_cli;
        return run_cli_program(&runner, &plans, &program, &cmd, stdin, on_event).await;
    }
    if uninstall {
        crate::setup::ensure_cleanup_ready(&app).await?;
        crate::setup::start_cleanup(&app);
        crate::runtime_job::drain(&app).await;
    }
    let cleaning_up = crate::setup::cleanup_started(&app);
    let verb = cmd.argv.first().map(String::as_str);
    let removal = uninstall || (cleaning_up && verb == Some("admin-finalize"));
    let recovery = removal || (cleaning_up && verb == Some("status"));
    if !crate::setup::ready(&app) && !recovery && crate::backup::history_available(&app) {
        if restored_workspace_read(&mut cmd) {
            let program = crate::install::app_paths(&app)?.bundled_cli;
            return run_cli_program(&runner, &plans, &program, &cmd, stdin, on_event).await;
        }
        return Err("Connect coding tools in Catalyst before using this feature.".into());
    }
    if !crate::setup::ready(&app) && !recovery {
        return Err("Finish setup first. Prerequisite checks are available before Done.".into());
    }
    let program = if cfg!(target_os = "macos") && removal {
        crate::install::uninstall_program(
            &crate::install::app_paths(&app)?,
            &crate::install::probe_version,
        )?
    } else {
        crate::install::program_for(&app, &cmd.argv, true)?
    };
    run_cli_program(&runner, &plans, &program, &cmd, stdin, on_event).await
}

fn prevent_archive_ingest(command: &mut argv::Command) {
    if !command.argv.iter().any(|arg| matches!(arg.as_str(), "--no-ingest" | "--raw-fresh")) {
        command.argv.push("--no-ingest".into());
    }
}

// A completed restore permits reading the local workspace before a device is
// enrolled. The validated command is still checked against a narrow list:
// setup can be initiated only by the existing native setup flow.
fn restored_workspace_read(command: &mut argv::Command) -> bool {
    if command.mutating {
        return false;
    }
    let argv = &command.argv;
    let verb = argv.first().map(String::as_str);
    let action = argv.get(1).map(String::as_str);
    match (verb, action) {
        (Some("status" | "today"), _) => {
            prevent_archive_ingest(command);
            command.argv.push("--restored-read".into());
        }
        (Some("attention" | "activity" | "review" | "timeline"), _)
        | (Some("session"), Some("list")) => prevent_archive_ingest(command),
        (Some("trace"), _) if !argv.iter().any(|arg| arg == "--against-core") => {
            prevent_archive_ingest(command);
        }
        (Some("session"), Some("show")) if argv.iter().any(|arg| arg == "--session-ref") => {
            prevent_archive_ingest(command);
        },
        (Some("finops"), Some("summary" | "items" | "receipt")) => command.argv.push("--no-worker".into()),
        (Some("safety"), Some("show")) | (Some("finops"), Some("status")) => {}
        (Some("config"), Some("schema" | "get")) if argv.len() == 3 => {},
        (Some("rules"), Some("show")) if argv.iter().any(|arg| arg == "--local") => {},
        _ => return false,
    }
    true
}

async fn run_cli_program(
    runner: &Runner,
    plans: &crate::admin::AdminPlans,
    program: &Path,
    cmd: &argv::Command,
    stdin: Option<String>,
    on_event: tauri::ipc::Channel<RunnerMessage>,
) -> Result<(), String> {
    let lines = on_event.clone();
    let verb = crate::admin::command_name(&cmd.argv);
    let exit = runner
        .run(program, cmd, stdin, move |line| {
            // The only admin plans run_admin will accept are ones the CLI named.
            plans.record_line(&verb, &line);
            let _ = lines.send(RunnerMessage::Line { line });
        })
        .await
        .map_err(|e| e.to_string())?;
    on_event
        .send(RunnerMessage::Exit {
            code: exit.code.unwrap_or(-1),
            stderr: exit.stderr,
            mutating: cmd.mutating,
        })
        .map_err(|e| e.to_string())
}

#[cfg(test)]
mod restored_workspace_tests {
    use super::restored_workspace_read;
    use crate::argv;

    fn validate(args: &[&str]) -> argv::Command {
        argv::validate(&args.iter().map(|arg| (*arg).to_owned()).collect::<Vec<_>>()).unwrap()
    }

    #[test]
    fn restored_workspace_can_read_history_without_ingesting_or_starting_workers() {
        for args in [
            &["attention"][..],
            &["activity"],
            &["review"],
            &["session", "list"],
        ] {
            let mut command = validate(args);
            assert!(restored_workspace_read(&mut command), "{args:?}");
            assert_eq!(command.argv.last().map(String::as_str), Some("--no-ingest"), "{args:?}");
        }
        for args in [&["status", "--summary"][..], &["today"]] {
            let mut command = validate(args);
            assert!(restored_workspace_read(&mut command));
            assert!(command.argv.ends_with(&["--no-ingest".into(), "--restored-read".into()]));
        }
        for verb in ["summary", "items", "receipt"] {
            let mut command = validate(&["finops", verb, "--query-stdin"]);
            assert!(restored_workspace_read(&mut command));
            assert_eq!(command.argv.last().map(String::as_str), Some("--no-worker"));
        }
    }

    #[test]
    fn restored_workspace_does_not_authorize_setup_or_live_actions() {
        for args in [
            &["init", "--provider", "codex"][..],
            &["auth", "--login"],
            &["config", "set"],
            &["config", "get", "--checker-options"],
            &["config", "get", "--provider", "codex"],
            &["lms", "status"],
            &["index", "refresh"],
            &["rules", "show", "--provider", "codex"],
            &["rules", "compile"],
            &["relay", "enable"],
            &["finops", "mutate", "--request-stdin"],
        ] {
            assert!(!restored_workspace_read(&mut validate(args)), "{args:?}");
        }
        let mut trace = argv::Command {
            argv: vec!["trace".into(), "--against-core".into()],
            mutating: false,
        };
        assert!(!restored_workspace_read(&mut trace));
    }
}

#[cfg(all(test, unix))]
mod tests {

    #[test]
    fn archived_reads_add_no_ingest_once_and_preserve_raw_fresh() {
        for (args, expected) in [
            (&["timeline", "--no-ingest"][..], &["timeline", "--no-ingest"][..]),
            (&["timeline", "--raw-fresh"][..], &["timeline", "--raw-fresh"][..]),
            (&["session", "list"][..], &["session", "list", "--no-ingest"][..]),
        ] {
            let mut command = cmd(args, false);
            prevent_archive_ingest(&mut command);
            assert_eq!(command.argv, expected);
        }
    }

    #[test]
    fn finops_stdin_is_bounded_object_only() {
        let command = cmd(&["finops", "mutate", "--request-stdin"], true);
        for bad in [None, Some("[]"), Some("null"), Some("{} {}"), Some("{\"a\":\"\0\"}")] {
            assert!(validate_finops_input(&command, bad).is_err());
        }
        assert!(validate_finops_input(&command, Some(&" ".repeat(65537))).is_err());
        assert!(validate_finops_input(&command, Some("{\"title\":\"local label\"}")).is_ok());
        let status = cmd(&["finops", "status"], false);
        assert!(validate_finops_input(&status, None).is_ok());
        assert!(validate_finops_input(&status, Some("{}")).is_err());
        let outcome = cmd(&["finops", "outcome", "--work-item", "work-1"], false);
        assert!(validate_finops_input(&outcome, None).is_ok());
        assert!(validate_finops_input(&outcome, Some("{}")).is_err());
    }

    #[tokio::test]
    async fn setup_cancel_stops_a_worker_that_ignores_termination() {
        let dir = tempfile::tempdir().unwrap();
        let program = script(
            dir.path(),
            "setup-worker",
            "trap '' TERM\necho ready\nwhile :; do sleep 1; done",
        );
        let runner = Arc::new(Runner::new());
        let owned = runner.clone();
        let (started, receive) = tokio::sync::oneshot::channel();
        let task = tokio::spawn(async move {
            let mut started = Some(started);
            owned
                .run(&program, &cmd(&["setup", "run"], true), None, |_| {
                    if let Some(sender) = started.take() {
                        let _ = sender.send(());
                    }
                })
                .await
        });
        receive.await.unwrap();
        runner.cancel_setup_commands().await.unwrap();
        let exit = tokio::time::timeout(Duration::from_secs(3), task)
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        assert_ne!(exit.code, Some(0));
        assert!(!runner.changing());
    }

    #[tokio::test]
    async fn finops_mutation_returns_one_bounded_document() {
        let dir = tempfile::tempdir().unwrap();
        let program = script(dir.path(), "openbox", "cat >/dev/null\necho '{\"schema_version\":1,\"finops_version\":1}'");
        let runner = Runner::new();
        let mut lines = Vec::new();
        let exit = runner.run(&program, &cmd(&["finops", "mutate"], true), Some("{}".into()), |s| lines.push(s)).await.unwrap();
        assert_eq!(exit.code, Some(0));
        assert_eq!(lines.len(), 1);
        assert!(!runner.changing());
    }

    #[tokio::test]
    async fn timeline_takes_a_history_query_up_to_the_cli_document_cap() {
        let dir = tempfile::tempdir().unwrap();
        let program = script(dir.path(), "openbox", "cat >/dev/null\necho '{\"schema_version\":1,\"mode\":\"search\"}'");
        let runner = Runner::new();
        let timeline = cmd(&["timeline", "--json", "--session-ref", "sref1_x", "--query-stdin"], false);
        let fits = format!("{{\"text\":\"{}\"}}", "a".repeat(argv::QUERY_DOCUMENT_CAP - 11));
        let mut lines = Vec::new();
        let exit = runner.run(&program, &timeline, Some(fits), |s| lines.push(s)).await.unwrap();
        assert_eq!(exit.code, Some(0));
        assert_eq!(lines, ["{\"schema_version\":1,\"mode\":\"search\"}"]);
        let over = format!("{{\"text\":\"{}\"}}", "a".repeat(argv::QUERY_DOCUMENT_CAP - 10));
        assert!(runner.run(&program, &timeline, Some(over), |_| {}).await.is_err());
    }

    #[tokio::test]
    async fn timeline_stream_document_limits() {
        for ending in [b"".as_slice(), b"\n".as_slice(), b"\r\n".as_slice()] {
            let mut bytes = vec![b' '; 2 << 20];
            bytes[0] = b'{';
            bytes[1] = b'}';
            bytes.extend_from_slice(ending);
            let mut lines = Vec::new();
            forward_timeline(bytes.as_slice(), &mut |s| lines.push(s))
                .await
                .unwrap();
            assert_eq!(lines.len(), 1);
            assert_eq!(lines[0].len(), 2 << 20);
        }
        for ending in [b"".as_slice(), b"\n".as_slice(), b"\r\n".as_slice()] {
            let mut bytes = vec![b'x'; (2 << 20) + 1];
            bytes.extend_from_slice(ending);
            let mut lines = Vec::new();
            assert!(forward_timeline(bytes.as_slice(), &mut |s| lines.push(s))
                .await
                .is_err());
            assert!(lines.is_empty());
        }
    }
    use super::*;
    use std::fs;
    use std::os::unix::fs::PermissionsExt;

    #[tokio::test]
    async fn timeline_stderr_decoded_text_respects_byte_cap() {
        for bytes in [vec![0xff; STDERR_CAP], "€".repeat(STDERR_CAP).into_bytes()] {
            let text = read_capped(bytes.as_slice()).await;
            assert!(text.len() <= STDERR_CAP);
            assert!(std::str::from_utf8(text.as_bytes()).is_ok());
        }
    }

    #[tokio::test]
    async fn timeline_success_cleans_remaining_owned_descendants() {
        struct Cleanup(u32);
        impl Drop for Cleanup {
            fn drop(&mut self) {
                kill_owned_group(self.0);
            }
        }
        for redirect in [">/dev/null", ">/dev/null 2>&1"] {
            let dir = tempfile::tempdir().unwrap();
            let pids = dir.path().join("pids");
            let prog = script(
                dir.path(),
                "openbox",
                &format!(
                    "sleep 60 {redirect} &\necho \"$$ $!\" > '{}'\necho '{{\"schema_version\":1}}'",
                    pids.display()
                ),
            );
            let runner = Runner::new();
            let mut lines = Vec::new();
            let exit = runner
                .run(&prog, &cmd(&["timeline"], false), None, |s| lines.push(s))
                .await;
            let ids: Vec<u32> = fs::read_to_string(&pids)
                .unwrap()
                .split_whitespace()
                .map(|s| s.parse().unwrap())
                .collect();
            let _cleanup = Cleanup(ids[0]);
            assert_eq!(exit.unwrap().code, Some(0));
            assert_eq!(lines, ["{\"schema_version\":1}"]);
            let start = Instant::now();
            while alive(ids[1] as i32) && start.elapsed() < Duration::from_secs(3) {
                tokio::time::sleep(Duration::from_millis(20)).await;
            }
            assert!(
                !alive(ids[1] as i32),
                "successful parent left a descendant running"
            );
            assert!(runner.children.lock().unwrap().is_empty());
        }
    }
    use std::path::PathBuf;
    use std::time::Instant;
    use tauri::ipc::{InvokeResponseBody, JavaScriptChannelId};
    use tauri::test::{mock_builder, mock_context, noop_assets};

    const SCAN_PARTIAL: &[u8] =
        include_bytes!("../../../cmd/openbox/testdata/scan/partial.json.golden");

    #[tokio::test]
    async fn timeline_overflow_and_cancellation_reap_owned_groups() {
        for overflow in [true, false] {
            let dir = tempfile::tempdir().unwrap();
            let output = if overflow {
                "head -c 2097153 /dev/zero | tr '\\000' x"
            } else {
                ""
            };
            let body = format!("trap '' TERM\necho $$ > \"${{0%/*}}/parent\"\n(trap '' TERM; sleep 60) &\necho $! > \"${{0%/*}}/child\"\n{output}\nwait");
            let program = script(dir.path(), "openbox", &body);
            let runner = Arc::new(Runner::new());
            let task_runner = Arc::clone(&runner);
            let task = tokio::spawn(async move {
                let mut lines = Vec::new();
                let result = task_runner
                    .run(&program, &cmd(&["timeline"], false), None, |s| {
                        lines.push(s)
                    })
                    .await;
                (result, lines)
            });
            let parent = wait_for_file(&dir.path().join("parent"))
                .await
                .trim()
                .parse::<i32>()
                .unwrap();
            let child = wait_for_file(&dir.path().join("child"))
                .await
                .trim()
                .parse::<i32>()
                .unwrap();
            if overflow {
                let (result, lines) = tokio::time::timeout(Duration::from_secs(5), task)
                    .await
                    .unwrap()
                    .unwrap();
                assert!(matches!(result, Err(RunError::ResponseTooLarge)));
                assert!(lines.is_empty());
            } else {
                task.abort();
                let _ = task.await;
            }
            let start = Instant::now();
            while alive(parent) || alive(child) || !runner.children.lock().unwrap().is_empty() {
                assert!(
                    start.elapsed() < Duration::from_secs(5),
                    "timeline process group survived cleanup"
                );
                tokio::time::sleep(Duration::from_millis(20)).await;
            }
        }
    }

    #[tokio::test]
    async fn timeline_stderr_is_drained_with_bounded_retention() {
        let dir = tempfile::tempdir().unwrap();
        let program = script(
            dir.path(),
            "openbox",
            "head -c 131072 /dev/zero | tr '\\000' x >&2\nprintf '{\"schema_version\":1}'",
        );
        let runner = Runner::new();
        let mut lines = Vec::new();
        let exit = runner
            .run(&program, &cmd(&["timeline"], false), None, |s| {
                lines.push(s)
            })
            .await
            .unwrap();
        assert_eq!(exit.stderr.len(), STDERR_CAP);
        assert_eq!(lines.len(), 1);
        assert!(runner.children.lock().unwrap().is_empty());
    }

    #[tokio::test]
    async fn timeline_max_document_crosses_channel() {
        let fixture: serde_json::Value = serde_json::from_slice(include_bytes!(
            "../../../cmd/openbox/testdata/timeline/list.json.golden"
        ))
        .unwrap();
        let mut bytes = serde_json::to_vec(&fixture).unwrap();
        bytes.resize(TIMELINE_DOCUMENT_CAP, b' ');
        bytes.extend_from_slice(b"\r\n");
        let dir = tempfile::tempdir().unwrap();
        fs::write(dir.path().join("document"), bytes).unwrap();
        let program = script(dir.path(), "openbox", "exec cat \"${0%/*}/document\"");
        let captured = Arc::new(StdMutex::new(Vec::<InvokeResponseBody>::new()));
        let messages = Arc::clone(&captured);
        let app = mock_builder()
            .channel_interceptor(move |_, _, _, body| {
                messages.lock().unwrap().push(body.clone());
                true
            })
            .build(mock_context(noop_assets()))
            .unwrap();
        let webview = tauri::WebviewWindowBuilder::new(&app, "main", Default::default())
            .build()
            .unwrap();
        let channel_id: JavaScriptChannelId = "__CHANNEL__:43".parse().unwrap();
        let channel = channel_id.channel_on(webview.as_ref().clone());
        let args = vec![
            "timeline".into(),
            "--session-ref".into(),
            format!("sref1_{}", "a".repeat(64)),
            "--query-stdin".into(),
        ];
        let command = argv::validate(&args).unwrap();
        assert!(!command.argv.iter().any(|v| v.contains("private-search")));
        run_cli_program(
            &Runner::new(),
            &crate::admin::AdminPlans::default(),
            &program,
            &command,
            Some("{\"query\":\"private-search\"}".into()),
            channel,
        )
        .await
        .unwrap();
        let mut captured = captured.lock().unwrap();
        assert_eq!(captured.len(), 2);
        let line: serde_json::Value = captured.remove(0).deserialize().unwrap();
        assert_eq!(line["line"].as_str().unwrap().len(), TIMELINE_DOCUMENT_CAP);
        assert_eq!(
            serde_json::from_str::<serde_json::Value>(line["line"].as_str().unwrap()).unwrap(),
            fixture
        );
    }

    fn script(dir: &Path, name: &str, body: &str) -> PathBuf {
        let p = dir.join(name);
        fs::write(&p, format!("#!/bin/sh\n{body}\n")).unwrap();
        fs::set_permissions(&p, fs::Permissions::from_mode(0o755)).unwrap();
        p
    }

    fn cmd(args: &[&str], mutating: bool) -> argv::Command {
        argv::Command {
            argv: args.iter().map(|s| s.to_string()).collect(),
            mutating,
        }
    }

    async fn wait_for_file(p: &Path) -> String {
        let start = Instant::now();
        loop {
            if let Ok(s) = fs::read_to_string(p) {
                if s.ends_with('\n') {
                    return s;
                }
            }
            assert!(
                start.elapsed() < Duration::from_secs(10),
                "{} never appeared",
                p.display()
            );
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
    }

    fn alive(pid: i32) -> bool {
        // SAFETY: signal 0 only checks that the process exists.
        unsafe { libc::kill(pid, 0) == 0 }
    }

    #[tokio::test]
    async fn splits_golden_bytes_into_one_document_per_line() {
        for golden in [
            &include_bytes!("../../../cmd/openbox/testdata/today/busy.json.golden")[..],
            include_bytes!("../../../cmd/openbox/testdata/review/week.json.golden"),
            include_bytes!("../../../cmd/openbox/testdata/safety/show.json.golden"),
            include_bytes!("../../../cmd/openbox/testdata/config/schema.json.golden"),
            include_bytes!("../../../cmd/openbox/testdata/scan/clean.json.golden"),
            include_bytes!("../../../cmd/openbox/testdata/scan/findings.json.golden"),
            SCAN_PARTIAL,
            include_bytes!("../../../cmd/openbox/testdata/scan/no-providers.json.golden"),
        ] {
            let mut lines = Vec::new();
            forward_lines(golden, &mut |l| lines.push(l)).await.unwrap();
            assert_eq!(lines.len(), 1);
            assert_eq!(lines[0].as_bytes(), golden.strip_suffix(b"\n").unwrap());
            let doc: serde_json::Value = serde_json::from_str(&lines[0]).unwrap();
            assert_eq!(doc["schema_version"], 1);
        }
        let mut lines = Vec::new();
        forward_lines(&b"{\"a\":1}\r\n\n  \n{\"b\":2}"[..], &mut |l| lines.push(l))
            .await
            .unwrap();
        assert_eq!(lines, ["{\"a\":1}", "{\"b\":2}"]);
    }

    #[tokio::test]
    async fn scan_max_document_crosses_tauri_channel() {
        const MAX_REPORT_BYTES: usize = 16 << 20;
        const CALLBACK_ID: u32 = 42;

        let fixture: serde_json::Value = serde_json::from_slice(SCAN_PARTIAL).unwrap();
        assert_eq!(fixture["scope"]["limits"]["report_bytes"], MAX_REPORT_BYTES);
        let mut document = SCAN_PARTIAL.strip_suffix(b"\n").unwrap().to_vec();
        // Keep the canonical Scan document valid while exercising the byte ceiling.
        assert!(document.len() < MAX_REPORT_BYTES);
        document.resize(MAX_REPORT_BYTES - 1, b' ');
        document.push(b'\n');
        assert_eq!(document.len(), MAX_REPORT_BYTES);

        let dir = tempfile::tempdir().unwrap();
        fs::write(dir.path().join("scan.json"), &document).unwrap();
        let program = script(
            dir.path(),
            "openbox",
            r#"test "$#" -eq 2 && test "$1" = scan && test "$2" = --json || exit 2
exec cat "${0%/*}/scan.json""#,
        );

        let captured = Arc::new(StdMutex::new(Vec::<(usize, InvokeResponseBody)>::new()));
        let messages = Arc::clone(&captured);
        let app = mock_builder()
            .channel_interceptor(move |_, callback, index, body| {
                assert_eq!(callback.0, CALLBACK_ID);
                messages.lock().unwrap().push((index, body.clone()));
                true
            })
            .build(mock_context(noop_assets()))
            .unwrap();
        let webview = tauri::WebviewWindowBuilder::new(&app, "main", Default::default())
            .build()
            .unwrap();
        let channel_id: JavaScriptChannelId = format!("__CHANNEL__:{CALLBACK_ID}").parse().unwrap();
        let channel = channel_id.channel_on(webview.as_ref().clone());

        let cmd = argv::validate(&["scan".to_string()]).unwrap();
        let runner = Runner::new();
        let plans = crate::admin::AdminPlans::default();
        let _mutating_turn = runner.mutate.lock().await;
        tokio::time::timeout(
            Duration::from_secs(10),
            run_cli_program(&runner, &plans, &program, &cmd, None, channel),
        )
        .await
        .expect("the scan must finish while a mutating command holds the runner lock")
        .unwrap();

        let mut captured = captured.lock().unwrap();
        assert_eq!(captured.len(), 2);
        let mut messages = captured.drain(..);
        let (index, line) = messages.next().unwrap();
        let line: serde_json::Value = line.deserialize().unwrap();
        assert_eq!(index, 0);
        assert_eq!(line["kind"], "line");
        let actual = line["line"].as_str().unwrap().as_bytes();
        let expected = document.strip_suffix(b"\n").unwrap();
        assert_eq!(actual.len(), expected.len());
        assert!(
            actual == expected,
            "the scan document changed during transport"
        );

        let (index, exit) = messages.next().unwrap();
        assert_eq!(index, 1);
        assert_eq!(
            exit.deserialize::<serde_json::Value>().unwrap(),
            serde_json::json!({"kind": "exit", "code": 0, "stderr": "", "mutating": false})
        );
    }

    #[tokio::test]
    async fn writes_stdin_then_closes_it_and_streams_stdout() {
        let dir = tempfile::tempdir().unwrap();
        let prog = script(
            dir.path(),
            "openbox",
            "echo \"args=$*\"\ncat\necho oops >&2\nexit 3",
        );
        let runner = Runner::new();
        let mut lines = Vec::new();
        let exit = tokio::time::timeout(
            Duration::from_secs(10),
            runner.run(
                &prog,
                &cmd(&["auth", "--json"], true),
                Some("{\"token\":\"t\"}".into()),
                |l| lines.push(l),
            ),
        )
        .await
        .expect("cat waits for EOF, so stdin was not closed")
        .unwrap();
        assert_eq!(lines, ["args=auth --json", "{\"token\":\"t\"}"]);
        assert_eq!(
            exit,
            Exit {
                code: Some(3),
                stderr: "oops\n".into()
            }
        );
    }

    #[tokio::test]
    async fn without_stdin_the_child_reads_eof() {
        let dir = tempfile::tempdir().unwrap();
        let prog = script(dir.path(), "openbox", "cat\necho done");
        let mut lines = Vec::new();
        let exit = tokio::time::timeout(
            Duration::from_secs(10),
            Runner::new().run(&prog, &cmd(&["status"], false), None, |l| lines.push(l)),
        )
        .await
        .unwrap()
        .unwrap();
        assert_eq!(lines, ["done"]);
        assert_eq!(exit.code, Some(0));
    }

    #[tokio::test]
    async fn spawn_failure_is_reported() {
        let r = Runner::new()
            .run(
                Path::new("/nonexistent/openbox"),
                &cmd(&["status"], false),
                None,
                |_| {},
            )
            .await;
        assert!(matches!(r, Err(RunError::Spawn(_))));
    }

    async fn order_of_two(mutating: bool) -> Vec<String> {
        let dir = tempfile::tempdir().unwrap();
        let log = dir.path().join("log");
        let prog = script(
            dir.path(),
            "openbox",
            &format!(
                "echo start >> {0}\nsleep 0.3\necho end >> {0}",
                log.display()
            ),
        );
        let runner = Runner::new();
        let c = cmd(&["x"], mutating);
        let (a, b) = tokio::join!(
            runner.run(&prog, &c, None, |_| {}),
            runner.run(&prog, &c, None, |_| {})
        );
        a.unwrap();
        b.unwrap();
        fs::read_to_string(log)
            .unwrap()
            .lines()
            .map(String::from)
            .collect()
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn mutating_calls_run_one_at_a_time() {
        assert_eq!(order_of_two(true).await, ["start", "end", "start", "end"]);
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn read_only_calls_run_concurrently() {
        assert_eq!(order_of_two(false).await, ["start", "start", "end", "end"]);
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn quit_terminates_read_only_children_and_their_process_group() {
        let dir = tempfile::tempdir().unwrap();
        let pids = dir.path().join("pids");
        let prog = script(
            dir.path(),
            "openbox",
            &format!("sleep 30 &\necho \"$$ $!\" > {}\nwait", pids.display()),
        );
        let runner = Arc::new(Runner::new());
        let r = runner.clone();
        let task =
            tokio::spawn(async move { r.run(&prog, &cmd(&["status"], false), None, |_| {}).await });

        let line = wait_for_file(&pids).await;
        let ids: Vec<i32> = line
            .split_whitespace()
            .map(|s| s.parse().unwrap())
            .collect();
        let report = runner.shutdown(Duration::from_secs(5)).await;
        assert_eq!(
            report,
            Shutdown {
                stopped_read_only: 1,
                waited_for_change: false,
                terminated_change: false
            }
        );

        let exit = tokio::time::timeout(Duration::from_secs(10), task)
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        assert_eq!(exit.code, None, "the child ends by SIGTERM");
        let start = Instant::now();
        while alive(ids[1]) {
            assert!(
                start.elapsed() < Duration::from_secs(5),
                "the grandchild survived quit"
            );
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert!(matches!(
            runner
                .run(
                    Path::new("/bin/true"),
                    &cmd(&["status"], false),
                    None,
                    |_| {}
                )
                .await,
            Err(RunError::Closing)
        ));
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn quit_waits_for_a_change_to_finish() {
        let dir = tempfile::tempdir().unwrap();
        let started = dir.path().join("started");
        let prog = script(
            dir.path(),
            "openbox",
            &format!("echo up > {}\nsleep 0.5\necho finished", started.display()),
        );
        let runner = Arc::new(Runner::new());
        let r = runner.clone();
        let task = tokio::spawn(async move {
            let mut lines = Vec::new();
            let exit = r
                .run(&prog, &cmd(&["init"], true), None, |l| lines.push(l))
                .await;
            (exit, lines)
        });
        wait_for_file(&started).await;
        let report = runner.shutdown(Duration::from_secs(10)).await;
        assert_eq!(
            report,
            Shutdown {
                stopped_read_only: 0,
                waited_for_change: true,
                terminated_change: false
            }
        );
        let (exit, lines) = task.await.unwrap();
        assert_eq!(exit.unwrap().code, Some(0));
        assert_eq!(lines, ["finished"]);
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn quit_sends_sigterm_to_a_change_that_outlives_the_grace() {
        let dir = tempfile::tempdir().unwrap();
        let started = dir.path().join("started");
        let prog = script(
            dir.path(),
            "openbox",
            &format!("echo up > {}\nsleep 30", started.display()),
        );
        let runner = Arc::new(Runner::new());
        let r = runner.clone();
        let task =
            tokio::spawn(async move { r.run(&prog, &cmd(&["init"], true), None, |_| {}).await });
        wait_for_file(&started).await;
        let report = runner.shutdown(Duration::from_millis(200)).await;
        assert_eq!(
            report,
            Shutdown {
                stopped_read_only: 0,
                waited_for_change: true,
                terminated_change: true
            }
        );
        let exit = tokio::time::timeout(Duration::from_secs(10), task)
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        assert_eq!(exit.code, None);
    }
}
