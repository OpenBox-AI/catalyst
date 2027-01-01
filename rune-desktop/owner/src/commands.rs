//! The native commands by the names the shipping window uses for them.
use crate::{
    analytics, approval, async_runtime, backup, cli, feedback, feedback_capture, install,
    ipc::Channel, notify, protection, provider_session, runtime_job, setup, shell::WebviewWindow,
    startup_upgrade, store, update, workspace, AppHandle, Embedding, Manager,
};
use serde::{de::DeserializeOwned, Serialize};
use serde_json::{json, Value};
use std::{sync::Arc, time::Duration};

type Reply = Result<Value, String>;
/// Hears what a running command reports, one message at a time.
pub type Told = Arc<dyn Fn(Value) + Send + Sync>;

/// How long quitting waits for a running setup step.
const QUIT_GRACE: Duration = Duration::from_secs(60);

fn arg<T: DeserializeOwned>(args: &Value, name: &str) -> Result<T, String> {
    serde_json::from_value(args[name].clone()).map_err(|e| format!("{name}: {e}"))
}
fn said<T: Serialize>(value: T) -> Reply {
    serde_json::to_value(value).map_err(|e| e.to_string())
}
/// Errors reach the window as Tauri would send them: a string, or an object.
fn told<T: Serialize, E: Serialize>(result: Result<T, E>) -> Reply {
    match result {
        Ok(value) => said(value),
        Err(e) => Err(match serde_json::to_value(e) {
            Ok(Value::String(e)) => e,
            Ok(e) => e.to_string(),
            Err(e) => e.to_string(),
        }),
    }
}

/// The owner's side of one app process.
pub struct Owner {
    app: AppHandle,
    owns: Arc<dyn Fn() -> bool + Send + Sync>,
}

impl Owner {
    pub fn new(mut embedding: Embedding) -> Self {
        let data = embedding.folders.data.clone();
        let before = std::mem::replace(&mut embedding.before_install, Box::new(|| Ok(())));
        let owns = std::mem::replace(&mut embedding.owns, Box::new(|| false));
        let app = AppHandle::new(embedding);
        app.manage(Arc::new(cli::Runner::new()));
        app.manage(protection::Lifecycle::default());
        app.manage(install::InstallState::default());
        app.manage(setup::Setup::default());
        app.manage(runtime_job::Jobs::default());
        app.manage(startup_upgrade::StartupUpgrade::default());
        app.manage(crate::admin::AdminPlans::default());
        app.manage(approval::ApprovalService::default());
        app.manage(backup::BackupState::default());
        app.manage(Arc::new(store::StoreReader::for_home()));
        app.manage(notify::NotificationStore::new(data));
        app.manage(workspace::Host(before));
        Self {
            app,
            owns: owns.into(),
        }
    }

    /// Updates and usage reports, where this build can do them, then the
    /// checks a start makes. `deliberate` is false for a start in the
    /// background, which does not resume paused checks.
    pub fn start(&self, deliberate: bool) {
        if !(self.owns)() {
            return;
        }
        let app = self.app.clone();
        let _inside = async_runtime::runtime().enter();
        let data = self.app.path().app_data_dir().unwrap_or_default();
        update::start(&app, data.clone());
        analytics::start(&app, data);
        if deliberate {
            protection::foreground(&app);
        }
        async_runtime::spawn(async move {
            startup_upgrade::prepare_workspace(&app, false).await;
            let runner = app.state::<Arc<cli::Runner>>().inner().clone();
            let store = app.state::<notify::NotificationStore>().inner().clone();
            notify::start(app, runner, store);
        });
    }

    /// Whether the app can check for updates, so its menu may offer to.
    pub fn updates(&self) -> bool {
        update::enabled(
            self.app.config().plugins.0.get("updater"),
            update::feed_override().is_some(),
        )
    }
    pub fn check_for_updates(&self) {
        if !(self.owns)() {
            return;
        }
        let _inside = async_runtime::runtime().enter();
        update::check_now(&self.app)
    }
    /// The developer opened the app, or came back to it.
    pub fn opened(&self) {
        if !(self.owns)() {
            return;
        }
        let _inside = async_runtime::runtime().enter();
        protection::foreground(&self.app)
    }
    /// The menu bar's Pause or Resume.
    pub fn protection_menu(&self) {
        if !(self.owns)() {
            return;
        }
        let _inside = async_runtime::runtime().enter();
        protection::menu_action(&self.app)
    }
    pub fn window_closed(&self) {
        backup::window_closed(&self.app)
    }
    /// The window got or lost the keyboard. App analytics count that time.
    pub fn focus(&self, focused: bool) {
        if (self.owns)() {
            analytics::window_focus(&self.app, focused)
        }
    }
    /// A step that must not be cut off by quitting, in words.
    pub fn finishing(&self) -> Option<&'static str> {
        if backup::busy(&self.app) {
            Some("Finishing backup operation…")
        } else if startup_upgrade::busy(&self.app) {
            Some("Finishing local Catalyst upgrade…")
        } else if self.app.state::<Arc<cli::Runner>>().changing() {
            Some("Finishing setup…")
        } else {
            None
        }
    }
    /// Lets running work end safely. Call once, after the window loop.
    pub fn shutdown(&self) {
        let app = &self.app;
        async_runtime::runtime().block_on(async {
            protection::shutdown(app).await;
            startup_upgrade::shutdown(app).await;
            backup::shutdown(app).await;
            runtime_job::shutdown(app).await;
            setup::shutdown(app).await;
            approval::stop(app).await;
            app.state::<Arc<cli::Runner>>().shutdown(QUIT_GRACE).await;
        });
    }

    /// Runs one command and hands back its reply from another thread.
    /// `progress` hears what the ones that report on the way have to say.
    pub fn call(
        &self,
        command: &str,
        args: Value,
        progress: Option<Told>,
        done: impl FnOnce(Reply) + Send + 'static,
    ) {
        let app = self.app.clone();
        let command = command.to_owned();
        let owns = self.owns.clone();
        let progress = progress.unwrap_or_else(|| Arc::new(|_| {}));
        async_runtime::spawn(async move {
            // Asked here, right before the command, and not when it was sent.
            done(if owns() {
                run(app, &command, args, progress).await
            } else {
                Err(crate::OWNER_ONLY.into())
            })
        });
    }
}

/// Send feedback. It changes nothing on this computer, so a guest has it too.
pub struct Feedback {
    app: AppHandle,
}
impl Feedback {
    pub fn new(embedding: Embedding) -> Self {
        let app = AppHandle::new(embedding);
        app.manage(feedback_capture::PendingCapture::default());
        Self { app }
    }
    /// Whether this build has somewhere to send it.
    pub fn enabled(&self) -> bool {
        feedback::feedback_enabled(self.app.clone())
    }
    /// Watches the shortcut in the whole system. Only one app can, so a guest
    /// leaves it to the Catalyst app.
    pub fn register(&self) {
        if self.enabled() {
            feedback_capture::register(&self.app)
        }
    }
    /// Whether the system lets this app see other apps. It does not ask.
    pub fn may_capture(&self) -> bool {
        feedback_capture::feedback_capture_allowed()
    }
    /// What the shortcut captured, once.
    pub fn taken(&self) -> Option<String> {
        feedback_capture::feedback_take_capture(self.app.state())
    }
    /// The system's own way to choose an area. None when it was left.
    pub fn capture(&self, done: impl FnOnce(Result<Option<String>, String>) + Send + 'static) {
        async_runtime::spawn(async move { done(feedback_capture::feedback_capture().await) });
    }
    pub fn send(&self, feedback: Value, done: impl FnOnce(Reply) + Send + 'static) {
        let app = self.app.clone();
        async_runtime::spawn(async move {
            let feedback = arg(&json!({"feedback":feedback}), "feedback");
            done(match feedback {
                Ok(feedback) => told(feedback::feedback_send(app, feedback).await),
                Err(why) => Err(why),
            })
        });
    }
}

/// Every command [`Owner::call`] knows.
pub const COMMANDS: &[&str] = &[
    "run_cli",
    "run_admin",
    "admin_readiness",
    "setup_prerequisites",
    "setup_status",
    "finish_onboarding",
    "cancel_setup",
    "answer_admin_access",
    "retry_setup_recovery",
    "remove_setup_admin_hooks",
    "startup_upgrade_status",
    "retry_startup_upgrade",
    "managed_engine_status",
    "reconcile_managed_engine",
    "runtime_downloads",
    "start_runtime_download",
    "cancel_runtime_download",
    "launch_bundled_agent",
    "bundled_protection_status",
    "restart_bundled_protection",
    "cancel_bundled_protection",
    "backup_status",
    "recover_backup",
    "choose_backup",
    "export_backup",
    "preview_backup",
    "apply_backup",
    "cancel_backup",
    "install_status",
    "use_bundled_cli",
    "update_provider_cli",
    "notifications_enabled",
    "set_notifications_enabled",
    "open_notification_settings",
    #[cfg(target_os = "macos")]
    "clear_desktop_state",
    #[cfg(windows)]
    "launch_uninstaller",
    "update_phase",
    "update_choose",
    "update_close",
    "update_install",
    "analytics_track",
    "protection_lifecycle_status",
    "change_protection_lifecycle",
    "prepare_cancellable_run",
    "cancel_cancellable_run",
    "submit_claude_login_code",
    "run_cancellable",
];

async fn run(app: AppHandle, command: &str, args: Value, progress: Told) -> Reply {
    let window = WebviewWindow::new(app.clone());
    let runner = || app.state::<Arc<cli::Runner>>();
    match command {
        "run_cli" => told(
            cli::run_cli(
                app.clone(),
                runner(),
                app.state(),
                arg(&args, "args")?,
                arg(&args, "stdin")?,
                Channel::to(progress),
            )
            .await,
        ),
        "run_admin" => told(
            crate::admin::run_admin(
                app.clone(),
                app.state(),
                arg(&args, "args")?,
                Channel::to(progress),
            )
            .await,
        ),
        "admin_readiness" => said(crate::admin::admin_readiness().await),
        "setup_prerequisites" => {
            told(setup::setup_prerequisites(app.clone(), arg(&args, "completed")?).await)
        }
        "setup_status" => {
            told(setup::setup_status(app.clone(), arg(&args, "checkRecovery")?).await)
        }
        "finish_onboarding" => {
            told(setup::finish_onboarding(app.clone(), arg(&args, "request")?).await)
        }
        "cancel_setup" => told(setup::cancel_setup(app.clone()).await),
        "answer_admin_access" => told(setup::answer_admin_access(
            app.clone(),
            arg(&args, "allow")?,
        )),
        "retry_setup_recovery" => told(setup::retry_setup_recovery(app.clone()).await),
        "remove_setup_admin_hooks" => told(setup::remove_setup_admin_hooks(app.clone()).await),
        "startup_upgrade_status" => said(startup_upgrade::startup_upgrade_status(app.clone())),
        "retry_startup_upgrade" => said(startup_upgrade::retry_startup_upgrade(app.clone()).await),
        "managed_engine_status" => said(startup_upgrade::managed_engine_status(app.clone())),
        "reconcile_managed_engine" => told(
            startup_upgrade::reconcile_managed_engine(
                app.clone(),
                arg(&args, "update")?,
                arg(&args, "recover")?,
            )
            .await,
        ),
        "runtime_downloads" => said(runtime_job::runtime_downloads(app.clone())),
        "start_runtime_download" => told(runtime_job::start_runtime_download(
            app.clone(),
            arg(&args, "provider")?,
        )),
        "cancel_runtime_download" => {
            runtime_job::cancel_runtime_download(app.clone(), arg(&args, "provider")?);
            Ok(Value::Null)
        }
        "launch_bundled_agent" => told(
            provider_session::launch_bundled_agent(
                app.clone(),
                arg(&args, "provider")?,
                arg(&args, "workspace")?,
                arg(&args, "external")?,
            )
            .await,
        ),
        "bundled_protection_status" => told(
            provider_session::bundled_protection_status(app.clone(), arg(&args, "attempt")?).await,
        ),
        "restart_bundled_protection" => told(
            provider_session::restart_bundled_protection(app.clone(), arg(&args, "attempt")?).await,
        ),
        "cancel_bundled_protection" => told(
            provider_session::cancel_bundled_protection(app.clone(), arg(&args, "attempt")?).await,
        ),
        "backup_status" => told(backup::backup_status(window).await),
        "recover_backup" => told(backup::recover_backup(window).await),
        "choose_backup" => told(backup::choose_backup(window).await),
        "export_backup" => told(
            backup::export_backup(window, arg(&args, "passphrase")?, arg(&args, "appearance")?)
                .await,
        ),
        "preview_backup" => told(backup::preview_backup(window, arg(&args, "passphrase")?).await),
        "apply_backup" => told(backup::apply_backup(window, arg(&args, "request")?).await),
        "cancel_backup" => told(backup::cancel_backup(window).await),
        "install_status" => said(install::install_status(app.state())),
        "use_bundled_cli" => told(install::use_bundled_cli(app.clone(), runner()).await),
        "update_provider_cli" => told(install::update_provider_cli(app.clone(), runner()).await),
        "notifications_enabled" => said(notify::notifications_enabled(app.state())),
        "set_notifications_enabled" => told(
            notify::set_notifications_enabled(app.clone(), app.state(), arg(&args, "enabled")?)
                .await,
        ),
        "open_notification_settings" => told(notify::open_notification_settings(app.clone())),
        #[cfg(target_os = "macos")]
        "clear_desktop_state" => told(notify::clear_desktop_state(app.clone(), app.state()).await),
        #[cfg(windows)]
        "launch_uninstaller" => told(crate::uninstaller::launch_uninstaller(app.clone()).await),
        "update_phase" => said(update::update_phase(app.clone())),
        "update_choose" => told(update::update_choose(app.clone(), arg(&args, "choice")?)),
        "update_close" => {
            update::update_close(app.clone());
            Ok(Value::Null)
        }
        "update_install" => told(update::update_install(app.clone()).await),
        "analytics_track" => told(analytics::analytics_track(
            app.clone(),
            arg(&args, "name")?,
            arg(&args, "props")?,
        )),
        "protection_lifecycle_status" => said(protection::protection_lifecycle_status(app.clone())),
        "change_protection_lifecycle" => {
            told(protection::change_protection_lifecycle(app.clone(), arg(&args, "action")?).await)
        }
        "prepare_cancellable_run" => {
            told(cli::compilation::prepare_cancellable_run(runner(), window))
        }
        "cancel_cancellable_run" => told(cli::compilation::cancel_cancellable_run(
            runner(),
            window,
            arg(&args, "handle")?,
        )),
        "submit_claude_login_code" => told(cli::compilation::submit_claude_login_code(
            runner(),
            window,
            arg(&args, "handle")?,
            arg(&args, "code")?,
        )),
        "run_cancellable" => told(
            cli::compilation::run_cancellable(
                app.clone(),
                runner(),
                window,
                arg(&args, "handle")?,
                arg(&args, "args")?,
                arg(&args, "stdin")?,
                Channel::to(progress),
            )
            .await,
        ),
        other => Err(json!({"unknown": other}).to_string()),
    }
}
