use serde::Serialize;
use serde_json::{json, Value};
use std::collections::BTreeMap;
use std::path::Path;
use std::sync::{Arc, Mutex};
use std::time::Duration;
use tauri::{AppHandle, Emitter, Manager};
use tokio::sync::watch;

const EVENT: &str = "openbox://agent-download";
const PROVIDERS: [&str; 3] = ["claude-code", "codex", "muse"];

#[derive(Clone, Debug, Serialize)]
pub struct Download {
    provider: String,
    phase: &'static str,
    received: u64,
    total: u64,
    #[serde(skip_serializing_if = "Option::is_none")]
    error: Option<String>,
}

struct Job {
    download: watch::Sender<Download>,
    cancel: watch::Sender<bool>,
}

impl Job {
    fn new(provider: String) -> Self {
        Self {
            download: watch::Sender::new(Download {
                provider,
                phase: "downloading",
                received: 0,
                total: 0,
                error: None,
            }),
            cancel: watch::Sender::new(false),
        }
    }

    fn active(&self) -> bool {
        matches!(self.download.borrow().phase, "downloading" | "cancelling")
    }

    fn request_cancel(&self) -> bool {
        let changed = self.download.send_if_modified(|view| {
            if view.phase != "downloading" {
                return false;
            }
            view.phase = "cancelling";
            true
        });
        if changed {
            self.cancel.send_replace(true);
        }
        changed
    }

    fn publish(&self, app: &AppHandle) {
        let _ = app.emit(EVENT, self.download.borrow().clone());
    }

    fn progress(&self, line: &str) -> bool {
        let Ok(doc) = serde_json::from_str::<Value>(line) else {
            return false;
        };
        if doc["schema_version"] != 1 || doc["event"] != "progress" {
            return false;
        }
        let (Some(received), Some(total)) = (doc["received"].as_u64(), doc["total"].as_u64())
        else {
            return false;
        };
        if total == 0 || received > total {
            return false;
        }
        self.download.send_modify(|view| {
            view.received = received;
            view.total = total;
        });
        true
    }

    async fn finished(&self) {
        let _ = self
            .download
            .subscribe()
            .wait_for(|view| !matches!(view.phase, "downloading" | "cancelling"))
            .await;
    }
}

#[derive(Default)]
pub struct Jobs {
    state: Mutex<State>,
}

#[derive(Default)]
struct State {
    jobs: BTreeMap<String, Arc<Job>>,
    closing: bool,
}

#[tauri::command]
pub fn runtime_downloads(app: AppHandle) -> Vec<Download> {
    app.state::<Jobs>()
        .state
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .jobs
        .values()
        .map(|job| job.download.borrow().clone())
        .collect()
}

fn request(action: &str, provider: &str) -> Result<(crate::argv::Command, String), String> {
    let input = json!({"action": action, "provider": provider}).to_string();
    let args = ["setup", "runtime"].map(str::to_owned);
    let mut command = crate::argv::validate(&args).map_err(|e| e.to_string())?;
    command.mutating =
        crate::argv::setup_runtime_action(Some(&input)).map_err(|e| e.to_string())? != "status";
    Ok((command, input))
}

#[tauri::command]
pub fn start_runtime_download(app: AppHandle, provider: String) -> Result<Download, String> {
    if !PROVIDERS.contains(&provider.as_str()) {
        return Err("Unknown agent".into());
    }
    let _setup_gate = crate::setup::ordinary_operation(&app)?;
    if crate::setup::active(&app) || crate::setup::cleanup_started(&app) {
        return Err("Wait for Catalyst setup or cleanup to finish".into());
    }
    let bin = crate::install::app_paths(&app)?.bundled_cli;
    let (job, initial) = {
        let jobs = app.state::<Jobs>();
        let mut state = jobs.state.lock().unwrap_or_else(|p| p.into_inner());
        if state.closing {
            return Err("Catalyst is quitting".into());
        }
        if let Some(job) = state.jobs.get(&provider).filter(|job| job.active()) {
            return Ok(job.download.borrow().clone());
        }
        let job = Arc::new(Job::new(provider.clone()));
        let initial = job.download.borrow().clone();
        state.jobs.insert(provider.clone(), job.clone());
        (job, initial)
    };
    job.publish(&app);
    tauri::async_runtime::spawn(run(app, bin, provider, job));
    Ok(initial)
}

#[tauri::command]
pub fn cancel_runtime_download(app: AppHandle, provider: String) {
    if let Some(job) = app
        .state::<Jobs>()
        .state
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .jobs
        .get(&provider)
    {
        if job.request_cancel() {
            job.publish(&app);
        }
    }
}

async fn stop_jobs(jobs: &Jobs, closing: bool, mut update: impl FnMut(&Job)) {
    let active: Vec<_> = {
        let mut state = jobs.state.lock().unwrap_or_else(|p| p.into_inner());
        state.closing |= closing;
        state
            .jobs
            .values()
            .filter(|job| job.active())
            .cloned()
            .collect()
    };
    for job in &active {
        if job.request_cancel() {
            update(job);
        }
    }
    for job in active {
        job.finished().await;
    }
}

pub async fn drain(app: &AppHandle) {
    stop_jobs(&app.state::<Jobs>(), false, |job| job.publish(app)).await;
}

pub async fn shutdown(app: &AppHandle) {
    stop_jobs(&app.state::<Jobs>(), true, |job| job.publish(app)).await;
}

async fn run(app: AppHandle, bin: std::path::PathBuf, provider: String, job: Arc<Job>) {
    execute(&bin, &provider, &job, |job| job.publish(&app)).await;
}

async fn execute(bin: &Path, provider: &str, job: &Job, update: impl Fn(&Job) + Send + Sync) {
    let result = run_install(bin, provider, job, |line| {
        if job.progress(line) {
            update(job);
        }
    })
    .await;
    job.download.send_modify(|view| match result {
        Ok(()) => view.phase = "ready",
        Err(_) if *job.cancel.borrow() => view.phase = "cancelled",
        Err(error) => {
            view.phase = "failed";
            view.error = Some(error);
        }
    });
    update(job);
}

async fn run_install(
    bin: &Path,
    provider: &str,
    job: &Job,
    mut on_line: impl FnMut(&str) + Send,
) -> Result<(), String> {
    let (command, input) = request("install", provider)?;
    let runner = crate::cli::Runner::new();
    let mut ready = false;
    let install = runner.run(bin, &command, Some(input), |line| {
        on_line(&line);
        if let Ok(doc) = serde_json::from_str::<Value>(&line) {
            ready |=
                doc["schema_version"] == 1 && doc["state"] == "ready" && doc["installed"] == true;
        }
    });
    let mut cancel = job.cancel.subscribe();
    // Cancellation can be requested before this task is first polled.
    if *cancel.borrow() {
        return Err("Download cancelled".into());
    }
    let exit = {
        tokio::pin!(install);
        tokio::select! {
            result = &mut install => result,
            _ = async { let _ = cancel.wait_for(|requested| *requested).await; } => {
                tokio::select! {
                    result = &mut install => result,
                    _ = cancel_agent(bin, provider, &runner) => {
                        install.await
                    }
                }
            }
        }
        .map_err(|err| err.to_string())?
    };
    if exit.code == Some(0) && ready {
        Ok(())
    } else {
        let reason = exit
            .stderr
            .trim()
            .strip_prefix("error: ")
            .unwrap_or(exit.stderr.trim());
        Err(if reason.is_empty() {
            "Try downloading this agent again.".into()
        } else {
            reason.into()
        })
    }
}

async fn cancel_agent(bin: &Path, provider: &str, install: &crate::cli::Runner) {
    if let Ok((command, input)) = request("cancel", provider) {
        let runner = crate::cli::Runner::new();
        // An early request may arrive before the CLI writes its active marker.
        let polite = async {
            loop {
                let _ = runner.run(bin, &command, Some(input.clone()), |_| {}).await;
                tokio::time::sleep(Duration::from_millis(200)).await;
            }
        };
        let _ = tokio::time::timeout(Duration::from_secs(4), polite).await;
        let _ = runner.cancel_setup_commands().await;
    }
    let _ = install.cancel_setup_commands().await;
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn runtime_requests_classify_mutations() {
        assert!(!request("status", "codex").unwrap().0.mutating);
        assert!(request("install", "codex").unwrap().0.mutating);
        assert!(request("cancel", "codex").unwrap().0.mutating);
        assert!(request("install", "other").is_err());
    }

    #[cfg(unix)]
    async fn cancel_running_download(quit: bool) {
        use std::fs;
        use std::os::unix::fs::PermissionsExt;
        let temp = tempfile::tempdir().unwrap();
        let program = temp.path().join("download-fixture");
        fs::write(
            &program,
            r#"#!/bin/sh
IFS= read -r request || :
case "$request" in
    *'"action":"install"'*)
        echo '{"schema_version":1,"event":"progress","provider":"codex","received":25,"total":100}'
        while [ ! -f "$0.cancelled" ]; do sleep 0.02; done
        echo "error: Download cancelled" >&2
        exit 1
        ;;
    *'"action":"cancel"'*)
        touch "$0.cancelled"
        ;;
esac
"#,
        )
        .unwrap();
        fs::set_permissions(&program, fs::Permissions::from_mode(0o700)).unwrap();
        let jobs = Jobs::default();
        let job = Arc::new(Job::new("codex".into()));
        jobs.state
            .lock()
            .unwrap()
            .jobs
            .insert("codex".into(), job.clone());
        let launched = job.clone();
        let child_program = program.clone();
        let child =
            tokio::spawn(async move { execute(&child_program, "codex", &launched, |_| {}).await });
        let mut views = job.download.subscribe();
        tokio::time::timeout(Duration::from_secs(3), async {
            let _ = views.wait_for(|view| view.received == 25).await;
        })
        .await
        .expect("the fixture must reach the download loop");
        if quit {
            tokio::time::timeout(Duration::from_secs(3), stop_jobs(&jobs, true, |_| {}))
                .await
                .expect("quit must wait for the download worker");
            assert!(jobs.state.lock().unwrap().closing);
        } else {
            assert!(job.request_cancel());
            assert_eq!(job.download.borrow().phase, "cancelling");
            tokio::time::timeout(Duration::from_secs(3), job.finished())
                .await
                .expect("cancel must stop the download worker");
        }
        child.await.unwrap();
        assert_eq!(job.download.borrow().phase, "cancelled");
        assert!(temp.path().join("download-fixture.cancelled").is_file());
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn cancel_stops_the_owned_download_process() {
        cancel_running_download(false).await;
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn quit_stops_the_owned_download_process() {
        cancel_running_download(true).await;
    }
}
