//! Commands the UI can cancel (`argv::cancellable`: a rule compilation, an
//! agent sign-in) run under a server-issued handle scoped to the requesting
//! window. Cancelling closes a held stdin (`argv::holds_stdin`), the cancel
//! every OS delivers, then sends SIGTERM to the group and kills it 3 s later.
use super::*;
use tokio::sync::{oneshot, watch};

const MAX_AUTHORIZATION_CODE_BYTES: usize = 4096;

pub(super) struct Operation {
    owner: String,
    created: std::time::Instant,
    started: bool,
    /// Its command holds stdin (an agent sign-in): it ends with its window.
    holds_stdin: bool,
    cancel: watch::Sender<bool>,
    authorization_code: Option<oneshot::Sender<String>>,
}

struct OperationGuard {
    runner: Arc<Runner>,
    id: String,
}
impl Drop for OperationGuard {
    fn drop(&mut self) {
        self.runner
            .compilations
            .lock()
            .unwrap_or_else(|p| p.into_inner())
            .remove(&self.id);
    }
}

impl Runner {
    fn prepare_compilation(&self, owner: &str) -> Result<String, String> {
        let mut operations = self.compilations.lock().unwrap_or_else(|p| p.into_inner());
        operations.retain(|_, op| op.started || op.created.elapsed() < Duration::from_secs(60));
        if operations.len() >= 8 || self.closing.load(Ordering::SeqCst) {
            return Err("too many cancellable runs at once".into());
        }
        let id = uuid::Uuid::new_v4().to_string();
        let (cancel, _) = watch::channel(false);
        operations.insert(
            id.clone(),
            Operation {
                owner: owner.into(),
                created: std::time::Instant::now(),
                started: false,
                holds_stdin: false,
                cancel,
                authorization_code: None,
            },
        );
        Ok(id)
    }

    /// Cancels every run `owner` started that holds stdin (an agent sign-in),
    /// when that window goes away: no sign-in outlives the screen that showed
    /// it. A rule compilation keeps running, as it always has.
    fn cancel_held_by(&self, owner: &str) -> usize {
        let operations = self.compilations.lock().unwrap_or_else(|p| p.into_inner());
        let mut n = 0;
        for op in operations
            .values()
            .filter(|op| op.owner == owner && op.started && op.holds_stdin)
        {
            op.cancel.send_replace(true);
            n += 1;
        }
        n
    }

    fn cancel_compilation(&self, owner: &str, id: &str) -> Result<(), String> {
        let operations = self.compilations.lock().unwrap_or_else(|p| p.into_inner());
        let op = operations.get(id).ok_or("the run already finished")?;
        if op.owner != owner {
            return Err("the run belongs to another window".into());
        }
        op.cancel.send_replace(true);
        Ok(())
    }

    fn accept_claude_code(&self, id: &str, sender: oneshot::Sender<String>) {
        let mut operations = self.compilations.lock().unwrap_or_else(|p| p.into_inner());
        if let Some(op) = operations
            .get_mut(id)
            .filter(|op| op.started && op.holds_stdin && !*op.cancel.borrow())
        {
            op.authorization_code = Some(sender);
        }
    }

    fn submit_claude_code(&self, owner: &str, id: &str, code: String) -> Result<(), String> {
        if code.is_empty()
            || code.len() > MAX_AUTHORIZATION_CODE_BYTES
            || !code.bytes().all(|byte| byte.is_ascii_graphic())
        {
            return Err("Enter the one-time code from the Claude Code sign-in page.".into());
        }
        let mut operations = self.compilations.lock().unwrap_or_else(|p| p.into_inner());
        let sender = operations
            .get_mut(id)
            .filter(|op| op.owner == owner && !*op.cancel.borrow())
            .and_then(|op| op.authorization_code.take())
            .ok_or("This sign-in is no longer accepting a code.")?;
        sender
            .send(code)
            .map_err(|_| "This sign-in is no longer accepting a code.".into())
    }

    fn claim_compilation(
        self: &Arc<Self>,
        owner: &str,
        id: &str,
        holds_stdin: bool,
    ) -> Result<(watch::Receiver<bool>, OperationGuard), String> {
        let mut operations = self.compilations.lock().unwrap_or_else(|p| p.into_inner());
        let op = operations.get_mut(id).ok_or("cancel handle expired")?;
        if op.owner != owner || op.started || op.created.elapsed() >= Duration::from_secs(60) {
            return Err("cancel handle is not available".into());
        }
        op.started = true;
        op.holds_stdin = holds_stdin;
        Ok((
            op.cancel.subscribe(),
            OperationGuard {
                runner: Arc::clone(self),
                id: id.into(),
            },
        ))
    }

    async fn compile_owned(
        &self,
        program: &Path,
        cmd: &argv::Command,
        input: Option<String>,
        mut cancelled: watch::Receiver<bool>,
        mut authorization_code: Option<oneshot::Receiver<String>>,
        mut on_line: impl FnMut(String) + Send,
    ) -> Result<Exit, RunError> {
        let cancelled_exit = || Exit {
            code: Some(1),
            stderr: "Canceled".into(),
        };
        if *cancelled.borrow() {
            return Ok(cancelled_exit());
        }
        let _turn = if cmd.mutating {
            tokio::select! {
                guard = self.mutate.lock() => Some(guard),
                _ = cancelled.changed() => return Ok(cancelled_exit()),
            }
        } else {
            None
        };
        if *cancelled.borrow() {
            return Ok(cancelled_exit());
        }
        if self.closing.load(Ordering::SeqCst) {
            return Err(RunError::Closing);
        }
        let hold = argv::holds_stdin(cmd);
        let mut proc = tokio::process::Command::from(crate::no_console::command(program));
        proc.args(&cmd.argv)
            .stdin(if input.is_some() || hold {
                Stdio::piped()
            } else {
                Stdio::null()
            })
            .stdout(Stdio::piped())
            .stderr(Stdio::piped())
            .kill_on_drop(false);
        if hold && matches!(cmd.argv.get(..2), Some([a, b]) if a == "lms" && b == "verify") {
            proc.env("OPENBOX_LMS_VERIFY_CANCEL_ON_EOF", "1");
        }
        #[cfg(unix)]
        proc.process_group(0);
        let mut child = proc.spawn().map_err(RunError::Spawn)?;
        let pid = child.id().expect("spawned compilation");
        let mut registration = Some(self.track(pid, cmd.mutating));
        let stdout = child.stdout.take().expect("piped stdout");
        let stderr = child.stderr.take().expect("piped stderr");
        // Held open until the run ends or is cancelled; dropping it is the cancel.
        let mut held = if hold { child.stdin.take() } else { None };
        let stdin = child.stdin.take();
        let mut diagnostics = tokio::spawn(read_capped(stderr));
        let reading = async {
            if let (Some(data), Some(mut pipe)) = (input, stdin) {
                if let Err(e) = pipe.write_all(data.as_bytes()).await {
                    if e.kind() != io::ErrorKind::BrokenPipe {
                        return Err(e);
                    }
                }
            }
            forward_lines(stdout, &mut on_line).await
        };
        tokio::pin!(reading);
        let mut read_done = false;
        let mut stopping = false;
        let mut read_error = None;
        let cleanup = tokio::time::sleep(Duration::from_secs(3));
        tokio::pin!(cleanup);
        let mut exited = tokio::time::interval(Duration::from_millis(20));
        let status = loop {
            tokio::select! {
                biased;
                _ = exited.tick() => {
                    let exited = match compilation_exited(&mut child, pid) {
                        Ok(exited) => exited,
                        Err(error) => {
                            drop(registration.take());
                            diagnostics.abort();
                            let _ = diagnostics.await;
                            // ECHILD means the PID is no longer ours. Other waitid
                            // errors leave our unreaped child safe to terminate.
                            if !child_already_reaped(&error) {
                                kill_owned_group(pid);
                                let _ = child.wait().await;
                            }
                            return Err(error);
                        }
                    };
                    if exited {
                        // Keep the leader unreaped until its group is gone. Its PID
                        // cannot be reused between observing exit and signalling.
                        kill_owned_group(pid);
                        drop(registration.take());
                        break child.wait().await.map_err(RunError::Io);
                    }
                },
                _ = cancelled.changed(), if !stopping => {
                    stopping = true;
                    drop(held.take());
                    terminate_group(pid);
                    cleanup.as_mut().reset(tokio::time::Instant::now()+Duration::from_secs(3));
                },
                code = async { authorization_code.as_mut().expect("open code channel").await }, if !stopping && authorization_code.is_some() => {
                    authorization_code = None;
                    if let (Ok(mut code), Some(pipe)) = (code, held.as_mut()) {
                        code.push('\n');
                        let written = tokio::time::timeout(Duration::from_secs(1), pipe.write_all(code.as_bytes())).await;
                        let error = match written {
                            Ok(Ok(())) => None,
                            Ok(Err(err)) if err.kind() == io::ErrorKind::BrokenPipe => None,
                            Ok(Err(err)) => Some(err),
                            Err(_) => Some(io::Error::new(io::ErrorKind::TimedOut, "could not send the sign-in code")),
                        };
                        if let Some(error) = error {
                            read_error = Some(error);
                            stopping = true;
                            drop(held.take());
                            terminate_group(pid);
                            cleanup.as_mut().reset(tokio::time::Instant::now()+Duration::from_secs(3));
                        }
                    }
                },
                _ = &mut cleanup, if stopping => {
                    kill_owned_group(pid);
                    let _ = child.start_kill();
                    drop(registration.take());
                    break child.wait().await.map_err(RunError::Io);
                },
                result = &mut reading, if !read_done => {
                    read_done = true;
                    if let Err(e) = result {
                        read_error = Some(e);
                        if !stopping { stopping=true; terminate_group(pid); cleanup.as_mut().reset(tokio::time::Instant::now()+Duration::from_secs(3)); }
                    }
                },
            }
        };
        drop(held);
        if !read_done {
            let _ = tokio::time::timeout(Duration::from_secs(1), &mut reading).await;
        }
        let stderr = match tokio::time::timeout(Duration::from_secs(1), &mut diagnostics).await {
            Ok(Ok(text)) => text,
            _ => {
                diagnostics.abort();
                let _ = diagnostics.await;
                String::new()
            }
        };
        if let Some(e) = read_error {
            return Err(RunError::Io(e));
        }
        Ok(Exit {
            code: status?.code(),
            stderr,
        })
    }
}

#[cfg(unix)]
fn compilation_exited(_child: &mut tokio::process::Child, pid: u32) -> Result<bool, RunError> {
    exited_unreaped(pid)
}

#[cfg(unix)]
fn exited_unreaped(pid: u32) -> Result<bool, RunError> {
    let mut info: libc::siginfo_t = unsafe { std::mem::zeroed() };
    let result = unsafe {
        libc::waitid(
            libc::P_PID,
            pid,
            &mut info,
            libc::WEXITED | libc::WNOHANG | libc::WNOWAIT,
        )
    };
    if result != 0 {
        let e = io::Error::last_os_error();
        if e.kind() == io::ErrorKind::Interrupted {
            return Ok(false);
        }
        return Err(RunError::Io(e));
    }
    Ok(unsafe { info.si_pid() } != 0
        && matches!(
            info.si_code,
            libc::CLD_EXITED | libc::CLD_KILLED | libc::CLD_DUMPED
        ))
}

#[cfg(not(unix))]
fn compilation_exited(child: &mut tokio::process::Child, _pid: u32) -> Result<bool, RunError> {
    child
        .try_wait()
        .map(|status| status.is_some())
        .map_err(RunError::Io)
}
#[cfg(unix)]
fn child_already_reaped(error: &RunError) -> bool {
    matches!(error, RunError::Io(e) if e.raw_os_error() == Some(libc::ECHILD))
}
#[cfg(not(unix))]
fn child_already_reaped(_error: &RunError) -> bool {
    false
}

/// A window closed: cancel the sign-ins it started.
pub fn window_closed(app: &tauri::AppHandle, label: &str) {
    use tauri::Manager;
    if let Some(runner) = app.try_state::<Arc<Runner>>() {
        runner.cancel_held_by(label);
    }
}

#[tauri::command]
pub fn prepare_cancellable_run(
    runner: tauri::State<'_, Arc<Runner>>,
    window: tauri::WebviewWindow,
) -> Result<String, String> {
    runner.prepare_compilation(window.label())
}

#[tauri::command]
pub fn cancel_cancellable_run(
    runner: tauri::State<'_, Arc<Runner>>,
    window: tauri::WebviewWindow,
    handle: String,
) -> Result<(), String> {
    runner.cancel_compilation(window.label(), &handle)
}

#[tauri::command]
pub fn submit_claude_login_code(
    runner: tauri::State<'_, Arc<Runner>>,
    window: tauri::WebviewWindow,
    handle: String,
    code: String,
) -> Result<(), String> {
    runner.submit_claude_code(window.label(), &handle, code)
}

fn claude_login_accepts_code(cmd: &argv::Command) -> bool {
    argv::bundled_account_action(cmd)
        && cmd.argv.get(1).is_some_and(|arg| arg == "login")
        && cmd
            .argv
            .windows(2)
            .any(|pair| pair[0] == "--provider" && pair[1] == "claude-code")
}

fn requests_paste_code(line: &str) -> bool {
    serde_json::from_str::<serde_json::Value>(line)
        .is_ok_and(|doc| doc["schema_version"] == 1 && doc["event"] == "paste_code")
}

#[tauri::command]
pub async fn run_cancellable(
    app: tauri::AppHandle,
    runner: tauri::State<'_, Arc<Runner>>,
    window: tauri::WebviewWindow,
    handle: String,
    args: Vec<String>,
    stdin: Option<String>,
    on_event: tauri::ipc::Channel<RunnerMessage>,
) -> Result<(), String> {
    let workflow = crate::setup::ordinary_operation(&app)?;
    let cmd = argv::validate(&args).map_err(|e| e.to_string())?;
    let bundled = argv::bundled_account_action(&cmd);
    if crate::setup::active(&app) || (!crate::setup::ready(&app) && !bundled) {
        return Err("Finish setup before starting this operation".into());
    }
    if !argv::cancellable(&cmd) {
        return Err("only a cancellable command can use this handle".into());
    }
    if argv::holds_stdin(&cmd) && stdin.is_some() {
        return Err("This provider operation does not take input.".into());
    }
    if stdin.as_ref().is_some_and(|s| s.len() > 256 * 1024) {
        return Err("compilation input too large".into());
    }
    let (cancelled, guard) =
        runner.claim_compilation(window.label(), &handle, argv::holds_stdin(&cmd))?;
    let program = if bundled {
        crate::setup::ensure_cleanup_ready(&app).await?;
        if crate::setup::ready(&app) {
            crate::install::require_provider_runtime_compatible(&app).await?;
        }
        crate::install::app_paths(&app)?.bundled_cli
    } else {
        crate::install::cli_path().map_err(|e| e.to_string())?
    };
    let owned = Arc::clone(&runner);
    let (mut code_sender, code_receiver) = if claude_login_accepts_code(&cmd) {
        let (sender, receiver) = oneshot::channel();
        (Some(sender), Some(receiver))
    } else {
        (None, None)
    };
    // The supervisor survives a dropped IPC future and always reaps its child.
    tokio::spawn(async move {
        let _workflow = workflow;
        let _guard = guard;
        let lines = on_event.clone();
        let code_runner = Arc::clone(&owned);
        let exit = owned
            .compile_owned(
                &program,
                &cmd,
                stdin,
                cancelled,
                code_receiver,
                move |line| {
                    if code_sender.is_some() && requests_paste_code(&line) {
                        if let Some(sender) = code_sender.take() {
                            code_runner.accept_claude_code(&handle, sender);
                        }
                    }
                    let _ = lines.send(RunnerMessage::Line { line });
                },
            )
            .await
            .map_err(|e| e.to_string())?;
        on_event
            .send(RunnerMessage::Exit {
                code: exit.code.unwrap_or(-1),
                stderr: exit.stderr,
                mutating: cmd.mutating,
            })
            .map_err(|e| e.to_string())
    })
    .await
    .map_err(|e| e.to_string())?
}

#[cfg(all(test, unix))]
mod tests {
    use super::*;
    use std::fs;
    use std::os::unix::fs::PermissionsExt;
    use std::time::Instant;

    fn script(dir: &Path, body: &str) -> std::path::PathBuf {
        let path = dir.join("compile-fixture");
        fs::write(&path, format!("#!/bin/sh\n{body}\n")).unwrap();
        fs::set_permissions(&path, fs::Permissions::from_mode(0o700)).unwrap();
        path
    }

    fn command(mutating: bool) -> argv::Command {
        argv::Command {
            argv: vec![],
            mutating,
        }
    }

    #[test]
    fn stopped_compilation_child_is_not_reported_as_exited() {
        struct OwnedChild(std::process::Child);
        impl Drop for OwnedChild {
            fn drop(&mut self) {
                let _ = self.0.kill();
                let _ = self.0.wait();
            }
        }
        let mut child = OwnedChild(
            std::process::Command::new("/bin/sh")
                .args(["-c", "kill -STOP $$; exit 23"])
                .spawn()
                .unwrap(),
        );
        let pid = child.0.id();
        let began = Instant::now();
        loop {
            let mut info: libc::siginfo_t = unsafe { std::mem::zeroed() };
            let rc = unsafe {
                libc::waitid(
                    libc::P_PID,
                    pid,
                    &mut info,
                    libc::WSTOPPED | libc::WNOHANG | libc::WNOWAIT,
                )
            };
            assert_eq!(rc, 0, "{}", io::Error::last_os_error());
            if info.si_code == libc::CLD_STOPPED {
                break;
            }
            assert!(
                began.elapsed() < Duration::from_secs(2),
                "fixture did not stop"
            );
            std::thread::sleep(Duration::from_millis(5));
        }
        assert!(!exited_unreaped(pid).unwrap());
        assert_eq!(unsafe { libc::kill(pid as i32, libc::SIGCONT) }, 0);
        assert_eq!(child.0.wait().unwrap().code(), Some(23));
    }

    #[test]
    fn compilation_handles_are_opaque_window_owned_and_single_use() {
        let runner = Arc::new(Runner::new());
        let handle = runner.prepare_compilation("main").unwrap();
        assert_eq!(uuid::Uuid::parse_str(&handle).unwrap().get_version_num(), 4);
        assert!(runner.cancel_compilation("other", &handle).is_err());
        assert!(runner.claim_compilation("other", &handle, false).is_err());
        let (cancelled, guard) = runner.claim_compilation("main", &handle, false).unwrap();
        assert!(!*cancelled.borrow());
        assert!(runner.claim_compilation("main", &handle, false).is_err());
        runner.cancel_compilation("main", &handle).unwrap();
        assert!(*cancelled.borrow());
        drop(guard);
        assert!(runner.cancel_compilation("main", &handle).is_err());
        assert!(runner.claim_compilation("main", &handle, false).is_err());
    }

    #[test]
    fn compilation_expired_handles_cannot_be_claimed() {
        let runner = Arc::new(Runner::new());
        let handle = runner.prepare_compilation("main").unwrap();
        runner
            .compilations
            .lock()
            .unwrap()
            .get_mut(&handle)
            .unwrap()
            .created = Instant::now() - Duration::from_secs(61);
        assert!(runner.claim_compilation("main", &handle, false).is_err());
    }

    #[tokio::test]
    async fn compilation_cancel_before_spawn_never_launches() {
        let runner = Arc::new(Runner::new());
        let handle = runner.prepare_compilation("main").unwrap();
        runner.cancel_compilation("main", &handle).unwrap();
        let (cancelled, _guard) = runner.claim_compilation("main", &handle, false).unwrap();
        let exit = runner
            .compile_owned(
                Path::new("/missing/compile-fixture"),
                &command(true),
                None,
                cancelled,
                None,
                |_| {},
            )
            .await
            .unwrap();
        assert_ne!(exit.code, Some(0));
        assert!(runner.children.lock().unwrap().is_empty());
    }

    #[tokio::test]
    async fn compilation_cancel_while_waiting_for_mutation_never_launches() {
        let runner = Arc::new(Runner::new());
        let lock = runner.mutate.lock().await;
        let handle = runner.prepare_compilation("main").unwrap();
        let (cancelled, _guard) = runner.claim_compilation("main", &handle, false).unwrap();
        let owned = Arc::clone(&runner);
        let task = tokio::spawn(async move {
            owned
                .compile_owned(
                    Path::new("/missing/compile-fixture"),
                    &command(true),
                    None,
                    cancelled,
                    None,
                    |_| {},
                )
                .await
        });
        tokio::task::yield_now().await;
        assert!(!task.is_finished());
        runner.cancel_compilation("main", &handle).unwrap();
        let exit = tokio::time::timeout(Duration::from_secs(1), task)
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        assert_ne!(exit.code, Some(0));
        assert!(runner.children.lock().unwrap().is_empty());
        drop(lock);
    }

    #[tokio::test]
    async fn compilation_normal_exit_streams_output_and_releases_registry() {
        let dir = tempfile::tempdir().unwrap();
        let program = script(
            dir.path(),
            "cat >/dev/null\necho progress\necho diagnostic >&2\nexit 7",
        );
        let runner = Runner::new();
        let (_cancel, cancelled) = watch::channel(false);
        let mut lines = Vec::new();
        let exit = runner
            .compile_owned(
                &program,
                &command(true),
                Some("input".into()),
                cancelled,
                None,
                |line| lines.push(line),
            )
            .await
            .unwrap();
        assert_eq!(exit.code, Some(7));
        assert_eq!(exit.stderr.trim(), "diagnostic");
        assert_eq!(lines, ["progress"]);
        assert!(runner.children.lock().unwrap().is_empty());
        assert!(runner.mutate.try_lock().is_ok());
    }

    fn sign_in() -> argv::Command {
        argv::validate(&[
            "lms".into(),
            "login".into(),
            "--provider".into(),
            "codex".into(),
        ])
        .unwrap()
    }

    fn claude_sign_in(bundled: bool) -> argv::Command {
        let mut args = vec![
            "lms".into(),
            "login".into(),
            "--provider".into(),
            "claude-code".into(),
        ];
        if bundled {
            args.push("--require-bundled".into());
        }
        argv::validate(&args).unwrap()
    }

    #[test]
    fn claude_authorization_code_is_accepted_only_once_and_by_the_run_owner() {
        let runner = Arc::new(Runner::new());
        let handle = runner.prepare_compilation("main").unwrap();
        let (_cancelled, _guard) = runner.claim_compilation("main", &handle, true).unwrap();
        assert!(claude_login_accepts_code(&claude_sign_in(true)));
        assert!(!claude_login_accepts_code(&claude_sign_in(false)));
        assert!(!claude_login_accepts_code(&sign_in()));
        assert!(runner
            .submit_claude_code("main", &handle, "fixture".into())
            .is_err());
        let (sender, mut receiver) = oneshot::channel();
        runner.accept_claude_code(&handle, sender);
        assert!(runner
            .submit_claude_code("other", &handle, "fixture".into())
            .is_err());
        assert!(runner
            .submit_claude_code("main", &handle, "two\nlines".into())
            .is_err());
        assert!(runner
            .submit_claude_code(
                "main",
                &handle,
                "a".repeat(MAX_AUTHORIZATION_CODE_BYTES + 1)
            )
            .is_err());
        runner
            .submit_claude_code("main", &handle, "fixture".into())
            .unwrap();
        assert!(runner
            .submit_claude_code("main", &handle, "fixture".into())
            .is_err());
        assert_eq!(receiver.try_recv().unwrap(), "fixture");
    }

    #[tokio::test]
    async fn claude_authorization_code_reaches_the_same_sidecar_without_closing_stdin() {
        let dir = tempfile::tempdir().unwrap();
        let program = script(
            dir.path(),
            r#"echo '{"schema_version":1,"event":"paste_code"}'
IFS= read -r code
[ "$code" = 'fixture#state' ] || exit 3
echo delivered
cat >/dev/null
"#,
        );
        let runner = Arc::new(Runner::new());
        let handle = runner.prepare_compilation("main").unwrap();
        let (cancelled, _guard) = runner.claim_compilation("main", &handle, true).unwrap();
        let (sender, receiver) = oneshot::channel();
        let mut sender = Some(sender);
        let mut delivered = false;
        let exit = tokio::time::timeout(
            Duration::from_secs(5),
            runner.compile_owned(
                &program,
                &claude_sign_in(true),
                None,
                cancelled,
                Some(receiver),
                |line| {
                    if requests_paste_code(&line) {
                        runner.accept_claude_code(&handle, sender.take().unwrap());
                        runner
                            .submit_claude_code("main", &handle, "fixture#state".into())
                            .unwrap();
                    } else if line == "delivered" {
                        delivered = true;
                        runner.cancel_compilation("main", &handle).unwrap();
                    }
                },
            ),
        )
        .await
        .unwrap()
        .unwrap();
        assert!(delivered);
        assert!(exit.stderr.is_empty());
        assert!(runner.children.lock().unwrap().is_empty());
    }

    // A sign-in's stdin stays open while it waits, and closing it is the
    // cancel the CLI sees even where SIGTERM is not delivered.
    #[tokio::test]
    async fn sign_in_stdin_is_held_open_and_closed_on_cancel() {
        let dir = tempfile::tempdir().unwrap();
        let eof = dir.path().join("eof");
        let program = script(
            dir.path(),
            &format!(
                "trap '' TERM\necho waiting\ncat >/dev/null\necho eof > \"{}\"",
                eof.display()
            ),
        );
        let runner = Runner::new();
        let (cancel, cancelled) = watch::channel(false);
        let began = Instant::now();
        let mut lines = Vec::new();
        let exit = runner
            .compile_owned(&program, &sign_in(), None, cancelled, None, |line| {
                if line == "waiting" {
                    std::thread::sleep(Duration::from_millis(300));
                    cancel.send_replace(true);
                }
                lines.push(line);
            })
            .await
            .unwrap();
        assert!(
            began.elapsed() >= Duration::from_millis(300),
            "stdin closed before the cancel"
        );
        assert!(
            began.elapsed() < Duration::from_secs(2),
            "closing stdin did not end the run"
        );
        assert_eq!(exit.code, Some(0));
        assert_eq!(fs::read_to_string(eof).unwrap().trim(), "eof");
        assert!(runner.children.lock().unwrap().is_empty());
    }

    // Closing a window cancels the sign-ins it started, and nothing else: a
    // rule compilation keeps running, and another window's runs are its own.
    #[test]
    fn a_closed_window_cancels_only_its_own_sign_ins() {
        let runner = Arc::new(Runner::new());
        let sign_in = runner.prepare_compilation("main").unwrap();
        let compile = runner.prepare_compilation("main").unwrap();
        let elsewhere = runner.prepare_compilation("other").unwrap();
        let (sign_in_cancelled, _a) = runner.claim_compilation("main", &sign_in, true).unwrap();
        let (compile_cancelled, _b) = runner.claim_compilation("main", &compile, false).unwrap();
        let (elsewhere_cancelled, _c) =
            runner.claim_compilation("other", &elsewhere, true).unwrap();
        assert_eq!(runner.cancel_held_by("main"), 1);
        assert!(*sign_in_cancelled.borrow());
        assert!(!*compile_cancelled.borrow());
        assert!(!*elsewhere_cancelled.borrow());
    }

    // End to end: a sign-in waiting on its held stdin ends promptly once its
    // window closes.
    #[tokio::test]
    async fn a_closed_window_ends_a_running_sign_in() {
        let dir = tempfile::tempdir().unwrap();
        let program = script(dir.path(), "trap '' TERM\necho waiting\ncat >/dev/null");
        let runner = Arc::new(Runner::new());
        let handle = runner.prepare_compilation("main").unwrap();
        let (cancelled, _guard) = runner.claim_compilation("main", &handle, true).unwrap();
        let closer = Arc::clone(&runner);
        let began = Instant::now();
        let exit = runner
            .compile_owned(&program, &sign_in(), None, cancelled, None, move |line| {
                if line == "waiting" {
                    closer.cancel_held_by("main");
                }
            })
            .await
            .unwrap();
        assert!(
            began.elapsed() < Duration::from_secs(2),
            "the sign-in outlived its window"
        );
        assert_eq!(exit.code, Some(0));
        assert!(runner.children.lock().unwrap().is_empty());
    }

    #[tokio::test]
    async fn compilation_cancel_allows_graceful_cleanup() {
        let dir = tempfile::tempdir().unwrap();
        let cleaned = dir.path().join("cleaned");
        let program = script(dir.path(), &format!(
            "trap 'echo cleaned > \"{}\"; exit 0' TERM\necho ready\nwhile :; do sleep 0.02; done", cleaned.display()
        ));
        let runner = Runner::new();
        let (cancel, cancelled) = watch::channel(false);
        let began = Instant::now();
        let _exit = runner
            .compile_owned(&program, &command(true), None, cancelled, None, |line| {
                if line == "ready" {
                    cancel.send_replace(true);
                }
            })
            .await
            .unwrap();
        assert!(began.elapsed() < Duration::from_secs(2));
        assert_eq!(fs::read_to_string(cleaned).unwrap().trim(), "cleaned");
        assert!(runner.children.lock().unwrap().is_empty());
    }

    #[tokio::test]
    async fn compilation_cancel_escalates_after_three_seconds() {
        let dir = tempfile::tempdir().unwrap();
        let late = dir.path().join("late");
        let program = script(
            dir.path(),
            &format!(
                "trap '' TERM\necho ready\nsleep 4\necho late > '{}'",
                late.display()
            ),
        );
        let runner = Runner::new();
        let (cancel, cancelled) = watch::channel(false);
        let began = Instant::now();
        let exit = runner
            .compile_owned(&program, &command(true), None, cancelled, None, |line| {
                if line == "ready" {
                    cancel.send_replace(true);
                }
            })
            .await
            .unwrap();
        assert!(began.elapsed() >= Duration::from_secs(3));
        assert!(began.elapsed() < Duration::from_secs(5));
        assert_ne!(exit.code, Some(0));
        tokio::time::sleep(Duration::from_millis(1100)).await;
        assert!(
            !late.exists(),
            "cancelled compilation wrote after returning"
        );
        assert!(runner.children.lock().unwrap().is_empty());
    }

    #[tokio::test]
    async fn compilation_success_cleans_descendants_before_returning() {
        let dir = tempfile::tempdir().unwrap();
        let late = dir.path().join("late");
        let program = script(
            dir.path(),
            &format!(
                "(trap '' TERM; sleep 0.5; echo late > '{}') >/dev/null 2>&1 &\necho done\nexit 0",
                late.display()
            ),
        );
        let runner = Runner::new();
        let (_cancel, cancelled) = watch::channel(false);
        let exit = runner
            .compile_owned(&program, &command(false), None, cancelled, None, |_| {})
            .await
            .unwrap();
        assert_eq!(exit.code, Some(0));
        tokio::time::sleep(Duration::from_millis(700)).await;
        assert!(!late.exists(), "descendant survived successful compilation");
        assert!(runner.children.lock().unwrap().is_empty());
    }

    #[tokio::test]
    async fn compilation_cancel_cleans_descendants_when_leader_exits_promptly() {
        let dir = tempfile::tempdir().unwrap();
        let late = dir.path().join("late");
        let ready = dir.path().join("child-ready");
        let program = script(dir.path(), &format!(
            "trap 'exit 0' TERM\n(trap '' TERM; touch '{}'; sleep 0.5; echo late > '{}') >/dev/null 2>&1 &\nwhile [ ! -f '{}' ]; do sleep 0.01; done\necho ready\nwhile :; do sleep 0.01; done",
            ready.display(), late.display(), ready.display()
        ));
        let runner = Runner::new();
        let (cancel, cancelled) = watch::channel(false);
        let began = Instant::now();
        runner
            .compile_owned(&program, &command(true), None, cancelled, None, |line| {
                if line == "ready" {
                    cancel.send_replace(true);
                }
            })
            .await
            .unwrap();
        assert!(began.elapsed() < Duration::from_secs(5));
        tokio::time::sleep(Duration::from_millis(700)).await;
        assert!(
            !late.exists(),
            "descendant survived cancellation after parent exit"
        );
        assert!(runner.children.lock().unwrap().is_empty());
    }
}
