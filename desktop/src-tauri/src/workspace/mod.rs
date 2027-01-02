//! Window-scoped, memory-only session host. Provider adapters supply verified
//! local evidence. No executable, environment or working directory comes from IPC.
mod adapters;
mod attachments;
mod checkpoints;
mod context;
mod interaction;
mod process;
mod project;
mod qualification;
mod review;
mod review_git;
mod run;
mod wire;
use run::Run;
use serde_json::Value;
use std::{
    collections::HashMap,
    hash::{BuildHasher, RandomState},
    path::PathBuf,
    sync::{Arc, Mutex},
    time::Duration,
};
use tauri::Manager;
use tokio::time::timeout;
use wire::*;

fn token() -> String {
    uuid::Uuid::new_v4().to_string()
}

#[derive(Clone, PartialEq, Eq)]
struct Profile {
    executable: PathBuf,
    agent_version: String,
    source: String,
    account: String,
    identity: String,
    account_generation: String,
    sign_in: bool,
    api_billing: Option<bool>,
    items: Vec<String>,
    #[cfg(test)]
    args: Vec<String>,
    env: Vec<(String, String)>,
    // Only an adapter with a verified thread binding and exclusive writer
    // may report a resumable session. Never derive identity from a path.
    resume: Option<Binding>,
}
#[derive(Clone, PartialEq, Eq)]
struct Binding {
    session_ref: String,
    thread: String,
    account: String,
    root: PathBuf,
    exclusive: bool,
}

impl Profile {
    fn modes(&self) -> Vec<Mode> {
        let mut modes = vec![Mode::Execute];
        for (item, mode) in [("ask", Mode::Ask), ("plan", Mode::Plan)] {
            if self.items.iter().any(|v| v == item) {
                modes.push(mode)
            }
        }
        modes
    }
    fn validate(&self, root: &std::path::Path, reference: Option<&str>) -> Result<(), Reason> {
        if !self.executable.is_absolute() || !self.executable.is_file() {
            return Err(Reason::Unavailable);
        }
        if self.account.trim().is_empty() {
            return Err(Reason::AccountChanged);
        }
        if self.api_billing.is_none() {
            return Err(Reason::UnknownBilling);
        }
        match (&self.resume, reference) {
            (None, None) => Ok(()),
            (Some(b), Some(r))
                if !r.is_empty()
                    && b.session_ref == r
                    && !b.thread.is_empty()
                    && b.account == self.account
                    && b.root == root
                    && b.exclusive =>
            {
                Ok(())
            }
            _ => Err(Reason::UnsafeResume),
        }
    }
}

#[derive(Clone)]
struct Ticket {
    provider: Provider,
    project: String,
    path: PathBuf,
    profile: Profile,
    session_ref: Option<String>,
}

trait Resolver: Sync {
    fn app(&self) -> Option<tauri::AppHandle> {
        None
    }
    async fn inspect(
        &self,
        provider: Provider,
        root: &std::path::Path,
        reference: Option<&str>,
    ) -> Result<Profile, Reason>;
}
impl Resolver for tauri::AppHandle {
    fn app(&self) -> Option<tauri::AppHandle> {
        Some(self.clone())
    }
    async fn inspect(
        &self,
        provider: Provider,
        _: &std::path::Path,
        reference: Option<&str>,
    ) -> Result<Profile, Reason> {
        if !crate::setup::ready(self) || crate::setup::cleanup_started(self) {
            return Err(Reason::Unavailable);
        }
        crate::install::require_provider_runtime_compatible(self)
            .await
            .map_err(|_| Reason::Unavailable)?;
        qualification::inspect(self, provider, reference).await
    }
}

#[derive(Default)]
struct Sessions {
    tickets: HashMap<String, Ticket>,
    runs: HashMap<String, Run>,
    generation: u32,
    // Mutations never age out and become executable a second time.
    receipts: HashMap<String, (u64, Reply)>,
    fingerprints: RandomState,
}
#[derive(Default)]
pub struct Host {
    projects: Arc<Mutex<project::Projects>>,
    sessions: tokio::sync::Mutex<Sessions>,
    picking: tokio::sync::Mutex<()>,
    checking: tokio::sync::Mutex<()>,
    closed: std::sync::atomic::AtomicBool,
}
impl Host {
    async fn root(&self, project: &str) -> Result<PathBuf, Reason> {
        let projects = self.projects.clone();
        let key = project.to_owned();
        tokio::task::spawn_blocking(move || {
            projects
                .lock()
                .map_err(|_| Reason::Closed)?
                .resolve(crate::tray::MAIN_WINDOW, &key)
                .map_err(|_| Reason::ProjectChanged)
        })
        .await
        .map_err(|_| Reason::Unavailable)?
    }
    /// Answers about the chosen folder alone. No agent is asked or started, so a
    /// first message can be checked before its chat begins.
    async fn files(&self, a: Action) -> Result<Reply, Reason> {
        if self.closed.load(std::sync::atomic::Ordering::Acquire) {
            return Err(Reason::Closed);
        }
        let projects = self.projects.clone();
        tokio::task::spawn_blocking(move || {
            let projects = projects.lock().map_err(|_| Reason::Closed)?;
            let owner = crate::tray::MAIN_WINDOW;
            match a {
                Action::CheckFiles { project, paths } if paths.len() <= 64 => Ok(Reply::Files {
                    present: projects.check_files(owner, &project, &paths)?,
                }),
                Action::PreviewFile {
                    project,
                    path,
                    start,
                    end,
                } => Ok(Reply::Context {
                    text: projects.read_context(owner, &project, &path, start, end)?,
                }),
                _ => Err(Reason::Invalid),
            }
        })
        .await
        .map_err(|_| Reason::Unavailable)?
    }
    async fn check(&self, r: &impl Resolver, t: &Ticket) -> Result<(), Reason> {
        let path = self.root(&t.project).await?;
        if path != t.path {
            return Err(Reason::ProjectChanged);
        }
        let mut now = r
            .inspect(t.provider, &path, t.session_ref.as_deref())
            .await?;
        // The chat keeps the environment it started with. Only the login PATH can
        // differ later, when a slow shell answers a second try.
        now.env.clone_from(&t.profile.env);
        now.validate(&path, t.session_ref.as_deref())?;
        if now.agent_version != t.profile.agent_version
            || now.source != t.profile.source
            || now.executable != t.profile.executable
        {
            return Err(Reason::Stale);
        }
        if now != t.profile {
            return Err(Reason::AccountChanged);
        }
        Ok(())
    }
    async fn request(&self, r: &impl Resolver, id: String, a: Action) -> Result<Reply, Reason> {
        let urgent = matches!(a, Action::Cancel { .. } | Action::Close { .. });
        let mut s = if urgent {
            self.sessions.lock().await
        } else {
            self.sessions.try_lock().map_err(|_| Reason::Busy)?
        };
        if self.closed.load(std::sync::atomic::Ordering::Acquire) {
            return Err(Reason::Closed);
        }
        // Bind acknowledgement replay to the whole request without retaining prompts.
        let fingerprint = s.fingerprints.hash_one(&a);
        if let Some((previous, old)) = s.receipts.get(&id) {
            if *previous != fingerprint {
                return Err(Reason::Invalid);
            }
            return Ok(old.clone());
        }
        // Polling only reads this run's memory. Explicit reconnect and mutations
        // revalidate the account without holding the session lock during a probe.
        let mut point = None;
        if let Action::Reconnect {
            run, generation, ..
        }
        | Action::Review {
            run, generation, ..
        }
        | Action::RequestRevision {
            run, generation, ..
        }
        | Action::ExecutePlan {
            run, generation, ..
        }
        | Action::Send {
            run, generation, ..
        }
        | Action::Invoke {
            run, generation, ..
        }
        | Action::ReadContext {
            run, generation, ..
        }
        | Action::Capabilities { run, generation }
        | Action::Reload { run, generation }
        | Action::Permission {
            run, generation, ..
        } = &a
        {
            let _checking = self.checking.try_lock().map_err(|_| Reason::Busy)?;
            let current = s
                .runs
                .get(run)
                .filter(|x| x.generation == *generation)
                .ok_or(Reason::Stale)?;
            if matches!(a, Action::ReadContext { .. }) {
                current.live()?;
            }
            let ticket = current.ticket.clone();
            drop(s);
            timeout(Duration::from_secs(12), self.check(r, &ticket))
                .await
                .map_err(|_| Reason::Unavailable)??;
            if matches!(
                a,
                Action::Review { .. }
                    | Action::RequestRevision { .. }
                    | Action::Send { .. }
                    | Action::Invoke { .. }
            ) {
                let source = checkpoints::Source {
                    projects: self.projects.clone(),
                    project: ticket.project.clone(),
                };
                point = Some(
                    timeout(Duration::from_secs(8), source.capture())
                        .await
                        .map_err(|_| Reason::Unavailable)??,
                );
            }
            let context = match &a {
                Action::ReadContext {
                    path, start, end, ..
                } => {
                    let projects = self.projects.clone();
                    let (path, start, end) = (path.clone(), *start, *end);
                    let project = ticket.project.clone();
                    Some(
                        tokio::task::spawn_blocking(move || {
                            projects.lock().map_err(|_| Reason::Closed)?.read_context(
                                crate::tray::MAIN_WINDOW,
                                &project,
                                &path,
                                start,
                                end,
                            )
                        })
                        .await
                        .map_err(|_| Reason::Unavailable)??,
                    )
                }
                Action::Send {
                    attachments: items, ..
                } if !items.is_empty() => {
                    let projects = self.projects.clone();
                    let project = ticket.project.clone();
                    let items = items.clone();
                    tokio::task::spawn_blocking(move || {
                        attachments::validate(&items, |path, start, end| {
                            projects.lock().map_err(|_| Reason::Closed)?.read_context(
                                crate::tray::MAIN_WINDOW,
                                &project,
                                path,
                                start,
                                end,
                            )
                        })
                    })
                    .await
                    .map_err(|_| Reason::Unavailable)??;
                    None
                }
                _ => None,
            };
            s = self.sessions.lock().await;
            if self.closed.load(std::sync::atomic::Ordering::Acquire) {
                return Err(Reason::Closed);
            }
            if s.receipts.contains_key(&id) {
                return Err(Reason::Invalid);
            }
            if let Some(text) = context {
                s.runs
                    .get(run)
                    .filter(|x| x.generation == *generation)
                    .ok_or(Reason::Stale)?
                    .live()?;
                return Ok(Reply::Context { text });
            }
        }
        let write = !matches!(
            a,
            Action::Poll { .. }
                | Action::Review { .. }
                | Action::ReadContext { .. }
                | Action::Catalog { .. }
                | Action::Reconnect { .. }
                | Action::Capabilities { .. }
                | Action::Inspect { .. }
        );
        if write {
            if s.receipts.len() >= 16384
                && !matches!(a, Action::Close { .. } | Action::Cancel { .. })
            {
                return Err(Reason::Busy);
            }
            s.receipts.insert(
                id.clone(),
                (
                    fingerprint,
                    Reply::Unsupported {
                        reason: Reason::Ambiguous,
                    },
                ),
            );
        }
        let result = timeout(
            Duration::from_secs(12),
            self.dispatch(r, &mut s, &id, a, point),
        )
        .await
        .map_err(|_| Reason::Ambiguous)?;
        if write {
            match &result {
                Ok(reply) => {
                    s.receipts.insert(id, (fingerprint, reply.clone()));
                }
                Err(_) => {
                    s.receipts.remove(&id);
                }
            }
        }
        result
    }
    async fn launch(
        &self,
        r: &impl Resolver,
        s: &mut Sessions,
        t: Ticket,
        mode: Mode,
        first: Option<(&str, String)>,
    ) -> Result<Reply, Reason> {
        if !t.profile.modes().contains(&mode) || (mode != Mode::Execute && t.session_ref.is_some())
        {
            return Err(Reason::Unqualified);
        }
        if s.runs.len() >= 4 {
            return Err(Reason::Busy);
        }
        self.check(r, &t).await?;
        let mut cmd = crate::no_console::command(&t.profile.executable);
        cmd.current_dir(self.root(&t.project).await?)
            .env_clear()
            .envs(t.profile.env.iter().cloned());
        let resume = t.profile.resume.as_ref().map(|b| b.thread.as_str());
        let mut adapter = Some(adapters::Session::bound(
            t.provider,
            t.path.to_str().ok_or(Reason::ProjectChanged)?,
            resume,
            &t.profile.identity,
        ));
        #[cfg(test)]
        if !t.profile.args.is_empty() {
            cmd.args(&t.profile.args);
            adapter = None;
        }
        if let Some(session) = &mut adapter {
            if mode != Mode::Execute {
                session.restrict()?;
            }
            cmd.args(session.args());
        }
        let run = token();
        let generation = s.generation.checked_add(1).ok_or(Reason::Closed)?;
        if self.closed.load(std::sync::atomic::Ordering::Acquire) {
            return Err(Reason::Closed);
        }
        let source = checkpoints::Source {
            projects: self.projects.clone(),
            project: t.project.clone(),
        };
        let initial = source.capture().await?;
        let mut child = process::Process::spawn(cmd)
            .await
            .map_err(|_| Reason::Unavailable)?;
        if let Some(session) = &mut adapter {
            if let Err(reason) = session.initialize(&mut child, resume).await {
                child.stop().await;
                return Err(reason);
            }
        }
        s.generation = generation;
        let marker = r.app().map(|app| interaction::Binding::from_ticket(app, &t));
        let next = Run::launch(
            t,
            mode,
            run.clone(),
            generation,
            child,
            adapter,
            (source, initial, marker),
        );
        if let Some((id, text)) = first {
            let point = match next.source.capture().await {
                Ok(p) => p,
                Err(e) => {
                    next.stop().await;
                    return Err(e);
                }
            };
            if let Err(reason) = next.apply_at(
                Some(point),
                &run,
                id,
                Action::Send {
                    run: run.clone(),
                    generation,
                    text,
                    attachments: vec![],
                },
            ) {
                next.stop().await;
                return Err(reason);
            }
        }
        s.runs.insert(run.clone(), next);
        Ok(Reply::Started {
            run,
            generation,
            mode,
        })
    }
    async fn dispatch(
        &self,
        r: &impl Resolver,
        s: &mut Sessions,
        id: &str,
        a: Action,
        point: Option<Arc<checkpoints::Point>>,
    ) -> Result<Reply, Reason> {
        let resume = matches!(a, Action::Resume { .. });
        match a {
            Action::PickProject {}
            | Action::SelectProject { .. }
            | Action::CheckFiles { .. }
            | Action::PreviewFile { .. }
            | Action::ReadContext { .. } => Err(Reason::Invalid),
            Action::Inspect {
                provider,
                project,
                session_ref,
            } => {
                let path = self.root(&project).await?;
                let profile = r.inspect(provider, &path, session_ref.as_deref()).await?;
                profile.validate(&path, session_ref.as_deref())?;
                let ticket = token();
                let reply = Reply::Disclosure {
                    ticket: ticket.clone(),
                    provider,
                    path: path.to_string_lossy().into_owned(),
                    account: profile.account.clone(),
                    sign_in: profile.sign_in,
                    api_billing: profile.api_billing.ok_or(Reason::UnknownBilling)?,
                    resume: session_ref.is_some(),
                    modes: profile.modes(),
                };
                // New disclosures invalidate any previous confirmation dialog.
                s.tickets.clear();
                s.tickets.insert(
                    ticket,
                    Ticket {
                        provider,
                        project,
                        path,
                        profile,
                        session_ref,
                    },
                );
                Ok(reply)
            }
            Action::Start {
                ticket,
                trust,
                consent,
                mode,
            }
            | Action::Resume {
                ticket,
                trust,
                consent,
                mode,
            } => {
                let t = s.tickets.remove(&ticket).ok_or(Reason::Stale)?;
                if !trust
                    || (!consent && (t.profile.sign_in || t.profile.api_billing != Some(false)))
                {
                    return Err(Reason::ConsentRequired);
                }
                if t.session_ref.is_some() != resume
                    || (resume
                        && s.runs
                            .values()
                            .any(|x| x.ticket.session_ref == t.session_ref))
                {
                    return Err(Reason::UnsafeResume);
                }
                self.launch(r, s, t, mode, None).await
            }
            Action::ExecutePlan {
                run,
                generation,
                turn,
                text,
            } => {
                let t = s
                    .runs
                    .get_mut(&run)
                    .filter(|x| x.generation == generation)
                    .ok_or(Reason::Stale)?
                    .reserve_approval(&turn, &text)?;
                // Keep the reservation on timeout or uncertain delivery. A definite
                // refusal before the first send permits another explicit approval.
                let result = self.launch(r, s, t, Mode::Execute, Some((id, text))).await;
                if let Err(reason) = &result {
                    if *reason != Reason::Ambiguous {
                        if let Some(plan) = s.runs.get_mut(&run) {
                            plan.release_approval(&turn);
                        }
                    }
                }
                result
            }
            Action::Close { run, generation } => {
                if s.runs.get(&run).map(|x| x.generation) != Some(generation) {
                    return Err(Reason::Stale);
                }
                s.runs.remove(&run).ok_or(Reason::Stale)?.stop().await;
                Ok(Reply::Closed)
            }
            Action::Review {
                ref run,
                generation,
                ..
            }
            | Action::RequestRevision {
                ref run,
                generation,
                ..
            }
            | Action::Poll {
                ref run,
                generation,
                ..
            }
            | Action::Catalog {
                ref run,
                generation,
            }
            | Action::Invoke {
                ref run,
                generation,
                ..
            }
            | Action::Reload {
                ref run,
                generation,
            }
            | Action::Send {
                ref run,
                generation,
                ..
            }
            | Action::Permission {
                ref run,
                generation,
                ..
            }
            | Action::Capabilities {
                ref run,
                generation,
            }
            | Action::Reconnect {
                ref run,
                generation,
                ..
            }
            | Action::Cancel {
                ref run,
                generation,
                ..
            } => {
                let key = run.clone();
                let x = s
                    .runs
                    .get(&key)
                    .filter(|x| x.generation == generation)
                    .ok_or(Reason::Stale)?;

                x.apply_at(point, &key, id, a)
            }
        }
    }
    async fn drain(&self) {
        self.closed
            .store(true, std::sync::atomic::Ordering::Release);
        let mut s = self.sessions.lock().await;
        s.tickets.clear();
        let mut tasks = tokio::task::JoinSet::new();
        for (_, run) in s.runs.drain() {
            tasks.spawn(run.stop());
        }
        while tasks.join_next().await.is_some() {}
    }
}
// The Windows installer can exit without another Tauri shutdown event.
// Hold admission until the install fails or the application relaunches.
impl Host {
    pub(crate) fn before_install(&self) -> Result<impl Drop + '_, String> {
        let sessions = self
            .sessions
            .try_lock()
            .map_err(|_| "Wait for Workspace to finish and try again.")?;
        if !sessions.runs.is_empty() {
            return Err("Close active Workspace sessions before installing the update.".into());
        }
        Ok(sessions)
    }
    pub(crate) fn installed(&self) {
        self.closed
            .store(true, std::sync::atomic::Ordering::Release)
    }
}

pub(crate) async fn shutdown(app: &tauri::AppHandle) {
    app.state::<Host>().drain().await;
}

fn parse(mut request: Value) -> Result<(String, Action), Reason> {
    if request.to_string().len() > 128 * 1024 {
        return Err(Reason::Invalid);
    }
    let obj = request.as_object_mut().ok_or(Reason::Invalid)?;
    if obj.remove("version") != Some(Value::from(1)) {
        return Err(Reason::Invalid);
    }
    let Some(Value::String(id)) = obj.remove("id") else {
        return Err(Reason::Invalid);
    };
    if uuid::Uuid::parse_str(&id).is_err() {
        return Err(Reason::Invalid);
    }
    Ok((
        id,
        serde_json::from_value(request).map_err(|_| Reason::Invalid)?,
    ))
}
async fn handle(window: tauri::WebviewWindow, request: Value) -> Result<Reply, Reason> {
    if window.label() != crate::tray::MAIN_WINDOW {
        return Err(Reason::Invalid);
    }
    let (id, a) = parse(request)?;
    let host = window.state::<Host>();
    if matches!(a, Action::PickProject {} | Action::SelectProject { .. }) {
        let _pick = host.picking.try_lock().map_err(|_| Reason::Busy)?;
        if host.closed.load(std::sync::atomic::Ordering::Acquire) {
            return Err(Reason::Closed);
        }
        let selection = if let Action::SelectProject { session_ref } = a {
            if !crate::argv::is_session_ref(&session_ref) {
                return Err(Reason::Invalid);
            }
            timeout(
                Duration::from_secs(12),
                project::recorded(window.app_handle(), &session_ref),
            )
            .await
            .map_err(|_| Reason::Unavailable)??
        } else {
            let Some(selection) = project::pick(&window)
                .await
                .map_err(|_| Reason::ProjectChanged)?
            else {
                return Ok(Reply::Cancelled);
            };
            selection
        };
        let (project, path) = host
            .projects
            .try_lock()
            .map_err(|_| Reason::Busy)?
            .insert(window.label(), selection)
            .map_err(|_| Reason::ProjectChanged)?;
        return Ok(Reply::Project { project, path });
    }
    if matches!(a, Action::CheckFiles { .. } | Action::PreviewFile { .. }) {
        return host.files(a).await;
    }
    host.request(window.app_handle(), id, a).await
}

/// Whether the Workspace can run an agent as installed: its version, source and required CLI capabilities.
#[tauri::command]
pub async fn workspace_agent_support(app: tauri::AppHandle, provider: String) -> Result<Value, String> {
    let provider = match provider.as_str() {
        "claude-code" => Provider::ClaudeCode,
        "codex" => Provider::Codex,
        "muse" => Provider::Muse,
        _ => return Err("Unknown agent".into()),
    };
    Ok(qualification::support(&app, provider).await)
}

#[tauri::command]
pub async fn workspace_session(window: tauri::WebviewWindow, request: Value) -> Reply {
    handle(window, request)
        .await
        .unwrap_or_else(|reason| Reply::Unsupported { reason })
}

#[cfg(test)]
mod tests;
