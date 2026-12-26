// No console window next to the app on Windows, in debug builds too: a
// console-subsystem app belongs to its console, and closing that window
// would quit the app. Ignored on other targets.
#![windows_subsystem = "windows"]

mod admin;
mod analytics;
mod app_menu;
mod approval;
mod argv;
mod backup;
mod cli;
mod close_guard;
mod export;
mod feedback;
mod feedback_capture;
mod install;
#[cfg(all(dev, debug_assertions))]
mod login_url;
mod net;
mod no_console;
mod notify;
mod protection;
mod provider_session;
mod setup;
mod runtime_job;
#[cfg(windows)]
mod setup_job;
mod startup_upgrade;
mod store;
mod tray;
mod update;
#[cfg(windows)]
mod uninstaller;
mod workspace;

use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

use tauri::{Emitter, Manager, RunEvent};

/// How long quitting waits for a running setup step before SIGTERM.
const QUIT_GRACE: Duration = Duration::from_secs(60);
const QUITTING_EVENT: &str = "openbox://quitting";

/// Command-line flag for a start that should stay in the menu bar.
const BACKGROUND_FLAG: &str = "--background";
pub(crate) const AUTOMATED_RELAUNCH_FLAG: &str = "--automated-relaunch";
pub(crate) const AUTOMATED_RELAUNCH_CODE: i32 = 75;

/// Reports whether this start asked to stay in the menu bar without a window.
fn launched_in_background(mut args: impl Iterator<Item = String>) -> bool {
    args.any(|a| a == BACKGROUND_FLAG)
}

fn deliberate_launch(args: &[String]) -> bool {
    !args
        .iter()
        .any(|arg| arg == BACKGROUND_FLAG || arg == AUTOMATED_RELAUNCH_FLAG)
}

#[derive(Debug, PartialEq, Eq)]
enum ExitIntent {
    KeepResident,
    Shutdown(i32),
    Relaunch,
}

fn exit_intent(code: Option<i32>) -> ExitIntent {
    match code {
        None => ExitIntent::KeepResident,
        Some(AUTOMATED_RELAUNCH_CODE) => ExitIntent::Relaunch,
        Some(code) => ExitIntent::Shutdown(code),
    }
}

fn main() {
    let runner = Arc::new(cli::Runner::new());
    let quitting = AtomicBool::new(false);
    let quit_ready = Arc::new(AtomicBool::new(false));
    let relaunch = AtomicBool::new(false);

    let builder = tauri::Builder::default()
        // Must be the first plugin: a second launch focuses this instance instead.
        .plugin(tauri_plugin_single_instance::init(|app, argv, _cwd| {
            if deliberate_launch(&argv) {
                protection::foreground(app);
            }
            if !launched_in_background(argv.into_iter()) {
                tray::open_main_window(app);
            }
        }))
        .plugin(tauri_plugin_opener::init())
        .plugin(tauri_plugin_notification::init())
        .plugin(tauri_plugin_dialog::init())
        // ⇧⌘F, from anywhere: feedback with a capture of what the developer selects.
        .plugin(tauri_plugin_global_shortcut::Builder::new().build());
    let context = tauri::generate_context!();
    // Only a build that can verify updates (a signing key in its config) gets the updater.
    let updates = update::enabled(
        context.config().plugins.0.get("updater"),
        update::feed_override().is_some(),
    );
    let builder = if updates {
        builder.plugin(tauri_plugin_updater::Builder::new().build())
    } else {
        builder
    };
    let app = builder
        .manage(runner.clone())
        .manage(protection::Lifecycle::default())
        .manage(install::InstallState::default())
        .manage(setup::Setup::default())
        .manage(runtime_job::Jobs::default())
        .manage(workspace::Host::default())
        .manage(startup_upgrade::StartupUpgrade::default())
        .manage(admin::AdminPlans::default())
        .manage(approval::ApprovalService::default())
        .manage(close_guard::CloseGuard::default())
        .manage(feedback_capture::PendingCapture::default())
        .manage(backup::BackupState::default())
        .manage(Arc::new(store::StoreReader::for_home()))
        .invoke_handler(tauri::generate_handler![
            cli::run_cli,
            #[cfg(all(dev, debug_assertions))]
            login_url::open_dev_login_url,
            setup::setup_prerequisites,
            runtime_job::runtime_downloads,
            runtime_job::start_runtime_download,
            runtime_job::cancel_runtime_download,
            setup::setup_status,
            startup_upgrade::startup_upgrade_status,
            startup_upgrade::managed_engine_status,
            startup_upgrade::reconcile_managed_engine,
            startup_upgrade::retry_startup_upgrade,
            setup::finish_onboarding,
            setup::cancel_setup,
            setup::answer_admin_access,
            setup::retry_setup_recovery,
            setup::remove_setup_admin_hooks,
            provider_session::launch_bundled_agent,
            provider_session::bundled_protection_status,
            provider_session::restart_bundled_protection,
            provider_session::cancel_bundled_protection,
            workspace::workspace_session,
            workspace::workspace_agent_support,
            store::read_store_doc,
            store::store_read_diagnostics,
            backup::backup_status,
            backup::recover_backup,
            backup::choose_backup,
            backup::cancel_backup,
            backup::export_backup,
            backup::preview_backup,
            backup::apply_backup,
            cli::compilation::prepare_cancellable_run,
            cli::compilation::cancel_cancellable_run,
            cli::compilation::submit_claude_login_code,
            cli::compilation::run_cancellable,
            admin::run_admin,
            admin::admin_readiness,
            #[cfg(windows)]
            uninstaller::launch_uninstaller,
            #[cfg(target_os = "macos")]
            notify::clear_desktop_state,
            install::install_status,
            install::use_bundled_cli,
            install::update_provider_cli,
            notify::notifications_enabled,
            notify::set_notifications_enabled,
            notify::open_notification_settings,
            app_menu::quit_app,
            update::update_phase,
            update::update_choose,
            update::update_close,
            update::update_install,
            analytics::analytics_track,
            feedback::feedback_enabled,
            feedback::feedback_send,
            feedback_capture::feedback_take_capture,
            feedback_capture::feedback_capture,
            feedback_capture::feedback_capture_allowed,
            app_menu::set_menu_state,
            protection::protection_lifecycle_status,
            protection::change_protection_lifecycle,
            close_guard::set_close_held,
            close_guard::close_main_window
        ])
        .setup({
            let runner = runner.clone();
            move |app| {
                // A background start (a login item) stays in the menu bar with no Dock
                // icon. Any other launch keeps the default Regular policy from the
                // start: switching to Accessory and straight back to Regular while the
                // app finishes launching leaves macOS without a Dock icon for the open
                // window, although the app reports itself as a foreground app.
                #[cfg(target_os = "macos")]
                if launched_in_background(std::env::args()) {
                    app.set_activation_policy(tauri::ActivationPolicy::Accessory);
                }
                let data_dir = app.path().app_data_dir()?;
                let notification_store = notify::NotificationStore::new(data_dir.clone());
                app.manage(notification_store.clone());
                let updates = update::start(app.handle(), data_dir.clone());
                analytics::start(app.handle(), data_dir.clone());
                // The one menu event handler serves the app menu and the menu
                // bar extra, so it is installed before either menu exists.
                let feedback = feedback::feedback_enabled(app.handle().clone());
                app_menu::install(app.handle(), app_menu::Features { updates, feedback });
                // The shortcut only where feedback has somewhere to go.
                if feedback {
                    feedback_capture::register(app.handle());
                }
                tray::create(app.handle(), updates)?;
                // A launch the developer starts (Launchpad, Finder, Spotlight,
                // `open`) opens the window; only a background start, such as a
                // login item passing --background, stays in the menu bar.
                let args: Vec<_> = std::env::args().collect();
                if deliberate_launch(&args) {
                    protection::foreground(app.handle());
                }
                if !launched_in_background(args.into_iter()) {
                    tray::open_main_window(app.handle());
                }
                let handle = app.handle().clone();
                let poll_runner = runner.clone();
                tauri::async_runtime::spawn(async move {
                    startup_upgrade::prepare_workspace(&handle, false).await;
                    notify::start(handle, poll_runner, notification_store);
                });
                Ok(())
            }
        })
        .build(context)
        .unwrap_or_else(|e| {
            eprintln!("openbox-desktop: could not start: {e}");
            std::process::exit(1);
        });

    app.run(move |handle, event| {
        if matches!(event, RunEvent::Exit) && relaunch.load(Ordering::SeqCst) {
            let mut env = handle.env();
            env.args_os.retain(|arg| arg != AUTOMATED_RELAUNCH_FLAG);
            env.args_os.push(AUTOMATED_RELAUNCH_FLAG.into());
            handle.cleanup_before_exit();
            tauri::process::restart(&env);
        }
        // Opening the app again while it runs (Launchpad, Finder, the Dock)
        // reaches this instance as a reopen, not as a second launch.
        #[cfg(target_os = "macos")]
        if let RunEvent::Reopen { .. } = event {
            protection::foreground(handle);
            tray::open_main_window(handle);
            return;
        }
        let RunEvent::ExitRequested { code, api, .. } = event else {
            return;
        };
        // User Quit and programmatic exits share the same shutdown path.
        let code = match exit_intent(code) {
            ExitIntent::KeepResident => {
                api.prevent_exit();
                return;
            }
            ExitIntent::Shutdown(code) => code,
            ExitIntent::Relaunch => {
                relaunch.store(true, Ordering::SeqCst);
                0
            }
        };
        // Only our own second pass may exit. Repeated quit requests also
        // have to wait for an active restore to leave a verified state.
        if quit_ready.load(Ordering::SeqCst) {
            return;
        }
        api.prevent_exit();
        if quitting.swap(true, Ordering::SeqCst) {
            return;
        }
        let finishing = if backup::busy(handle) {
            Some("Finishing backup operation…")
        } else if startup_upgrade::busy(handle) {
            Some("Finishing local Catalyst upgrade…")
        } else if runner.changing() {
            Some("Finishing setup…")
        } else {
            None
        };
        if let Some(message) = finishing {
            tray::set_status(handle, message);
            if let Some(w) = handle.get_webview_window(tray::MAIN_WINDOW) {
                let _ = w.emit(QUITTING_EVENT, message);
            }
        }
        let (handle, runner, quit_ready) = (handle.clone(), runner.clone(), quit_ready.clone());
        tauri::async_runtime::spawn(async move {
            workspace::shutdown(&handle).await;
            protection::shutdown(&handle).await;
            startup_upgrade::shutdown(&handle).await;
            backup::shutdown(&handle).await;
            runtime_job::shutdown(&handle).await;
            setup::shutdown(&handle).await;
            approval::stop(&handle).await;
            runner.shutdown(QUIT_GRACE).await;
            quit_ready.store(true, Ordering::SeqCst);
            handle.exit(code);
        });
    });
}

#[cfg(test)]
mod tests {
    use super::{
        deliberate_launch, exit_intent, launched_in_background, ExitIntent,
        AUTOMATED_RELAUNCH_CODE, AUTOMATED_RELAUNCH_FLAG, BACKGROUND_FLAG,
    };

    #[test]
    fn last_window_close_keeps_desktop_resident_and_internal_exits_keep_their_code() {
        assert_eq!(exit_intent(None), ExitIntent::KeepResident);
        assert_eq!(exit_intent(Some(0)), ExitIntent::Shutdown(0));
        assert_eq!(
            exit_intent(Some(AUTOMATED_RELAUNCH_CODE)),
            ExitIntent::Relaunch
        );
        assert_eq!(
            exit_intent(Some(tauri::RESTART_EXIT_CODE)),
            ExitIntent::Shutdown(tauri::RESTART_EXIT_CODE)
        );
    }

    #[test]
    fn only_the_user_launch_activates_auto_resume() {
        assert!(deliberate_launch(&["openbox-desktop".into()]));
        for flag in [BACKGROUND_FLAG, AUTOMATED_RELAUNCH_FLAG] {
            assert!(!deliberate_launch(&["openbox-desktop".into(), flag.into()]));
        }
        assert!(!launched_in_background(args(&[
            "openbox-desktop",
            AUTOMATED_RELAUNCH_FLAG,
        ])));
    }

    fn args(list: &[&str]) -> impl Iterator<Item = String> {
        list.iter()
            .map(|s| s.to_string())
            .collect::<Vec<_>>()
            .into_iter()
    }

    #[test]
    fn a_plain_launch_opens_the_window() {
        assert!(!launched_in_background(args(&[
            "/Applications/Catalyst.app/Contents/MacOS/openbox-desktop"
        ])));
        // Finder used to pass a process serial number; it is not a background start.
        assert!(!launched_in_background(args(&[
            "openbox-desktop",
            "-psn_0_12345"
        ])));
    }

    #[test]
    fn a_background_start_stays_in_the_menu_bar() {
        assert!(launched_in_background(args(&[
            "openbox-desktop",
            "--background"
        ])));
    }
}
