//! The menu-bar icon (the menu bar extra). A launch opens the main window (a
//! `--background` start does not); "Open OpenBox" opens or focuses it again
//! after it is closed, and "Quit OpenBox" goes through the app's exit path,
//! which lets a running setup step finish first.
//!
//! The menu, in order: a status line with a coloured dot, "N Decisions
//! Waiting" while any are, then Open OpenBox, Settings… and (with an update
//! feed configured) Check for Updates…, then Quit OpenBox. A status line that
//! reports a problem, and the decisions line, open the place that resolves
//! them. Clicks are handled by the app's one menu handler (`app_menu.rs`),
//! since Tauri delivers every menu's events to every handler.
//!
//! The menu-bar icon is always the OpenBox mark, drawn as a macOS template
//! image so it follows the light or dark menu bar.

use std::sync::{Mutex, PoisonError};

use serde_json::Value;
use tauri::image::Image;
use tauri::menu::{IconMenuItem, IsMenuItem, Menu, MenuItem, PredefinedMenuItem};
use tauri::tray::TrayIconBuilder;
use tauri::{AppHandle, Manager, WebviewUrl, WebviewWindowBuilder, WindowEvent, Wry};

pub const MAIN_WINDOW: &str = "main";
const TRAY_ID: &str = "openbox";

/// The status line opens Protection, where a restart or a repair is made.
const STATUS_ID: &str = "section:protection";
/// The decisions line opens Decisions.
const DECISIONS_ID: &str = "section:attention";
/// Where the decisions line sits while it shows: right under the status line.
const DECISIONS_POSITION: usize = 1;

/// The colour of the status line's dot.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Dot {
    Green,
    Yellow,
    Red,
}

impl Dot {
    fn image(self) -> &'static [u8] {
        match self {
            Dot::Green => include_bytes!("../icons/status-ok.png"),
            Dot::Yellow => include_bytes!("../icons/status-warn.png"),
            Dot::Red => include_bytes!("../icons/status-error.png"),
        }
    }
}

/// The status line: its text, its dot, and whether it opens Protection.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct StatusLine {
    pub text: String,
    pub dot: Dot,
    pub actionable: bool,
}

/// The status line for `status.health` and the governed agents that need a
/// restart. A pending restart is the most specific thing to say, so it leads.
pub fn status_line(health: &str, restart: &[String]) -> StatusLine {
    let (text, dot, actionable) = match (restart, health) {
        ([one], _) => (format!("{one} Needs a Restart"), Dot::Yellow, true),
        ([_, _, ..], _) => (
            format!("{} Agents Need a Restart", restart.len()),
            Dot::Yellow,
            true,
        ),
        ([], "ok") => ("Protection On".to_string(), Dot::Green, false),
        ([], "warn") => ("Protection Needs Attention".to_string(), Dot::Yellow, true),
        ([], _) => ("Protection Off".to_string(), Dot::Red, true),
    };
    StatusLine {
        text,
        dot,
        actionable,
    }
}

/// "1 Decision Waiting" or "N Decisions Waiting"; nothing when none are, or
/// when the count could not be read.
pub fn decisions_line(waiting: Option<u64>) -> Option<String> {
    match waiting? {
        0 => None,
        1 => Some("1 Decision Waiting".to_string()),
        n => Some(format!("{n} Decisions Waiting")),
    }
}

/// The governed agents in a `status` document whose hooks are installed but
/// not running yet, by their display names.
pub fn restart_agents(status: &Value) -> Vec<String> {
    status
        .get("tools")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
        .filter(|t| {
            t.get("governed").and_then(Value::as_bool) == Some(true)
                && t.get("hooks_state").and_then(Value::as_str) == Some("pending")
        })
        .filter_map(|t| t.get("provider").and_then(Value::as_str))
        .map(agent_name)
        .collect()
}

pub(crate) fn agent_name(provider: &str) -> String {
    match provider {
        "claude-code" => "Claude Code",
        "codex" => "Codex",
        "muse" => "Muse Code",
        other => other,
    }
    .to_string()
}

/// The menu lines updated by each status poll.
struct StatusItems {
    menu: Menu<Wry>,
    status: IconMenuItem<Wry>,
    decisions: MenuItem<Wry>,
    protection: MenuItem<Wry>,
    /// Whether `decisions` is in the menu now.
    decisions_shown: Mutex<bool>,
}

/// `updates`: an update feed is configured, so the menu offers "Check for Updates…".
pub fn create(app: &AppHandle, updates: bool) -> tauri::Result<()> {
    let status = IconMenuItem::with_id(
        app,
        STATUS_ID,
        "Checking OpenBox…",
        false,
        None,
        None::<&str>,
    )?;
    let decisions = MenuItem::with_id(app, DECISIONS_ID, "", true, None::<&str>)?;
    let open = MenuItem::with_id(app, "open", "Open OpenBox", true, None::<&str>)?;
    let settings = MenuItem::with_id(app, "settings", "Settings…", true, None::<&str>)?;
    let check = MenuItem::with_id(
        app,
        crate::update::MENU_ID,
        crate::update::MENU_LABEL,
        true,
        None::<&str>,
    )?;
    let protection = MenuItem::with_id(
        app,
        crate::protection::MENU_ID,
        "Pause OpenBox…",
        false,
        None::<&str>,
    )?;
    let quit = MenuItem::with_id(app, "quit", "Quit OpenBox", true, None::<&str>)?;
    let (sep1, sep2) = (
        PredefinedMenuItem::separator(app)?,
        PredefinedMenuItem::separator(app)?,
    );
    let mut items: Vec<&dyn IsMenuItem<Wry>> = vec![&status, &sep1, &open, &settings];
    if crate::protection::supported() {
        items.push(&protection);
    }
    if updates {
        items.push(&check);
    }
    items.extend([&sep2 as &dyn IsMenuItem<Wry>, &quit]);
    let menu = Menu::with_items(app, &items)?;
    TrayIconBuilder::with_id(TRAY_ID)
        .icon(Image::from_bytes(include_bytes!(
            "../icons/tray-template.png"
        ))?)
        .icon_as_template(true)
        .tooltip("OpenBox")
        .menu(&menu)
        .show_menu_on_left_click(true)
        .build(app)?;
    app.manage(StatusItems {
        menu,
        status,
        decisions,
        protection,
        decisions_shown: Mutex::new(false),
    });
    Ok(())
}

/// Opens or focuses the main window. While it is open the app also sits in
/// the Dock and the Cmd-Tab switcher; closing it returns to menu-bar only.
pub fn open_main_window(app: &AppHandle) {
    show_in_dock(app, true);
    if let Some(w) = app.get_webview_window(MAIN_WINDOW) {
        let _ = w.unminimize();
        let _ = w.show();
        let _ = w.set_focus();
        crate::app_menu::window_shown(app, false);
        return;
    }
    let builder = WebviewWindowBuilder::new(app, MAIN_WINDOW, WebviewUrl::App("index.html".into()))
        .title("OpenBox")
        .inner_size(960.0, 680.0)
        .min_inner_size(720.0, 480.0)
        // The page takes dropped files itself (images onto Send Feedback).
        .disable_drag_drop_handler();
    // The sidebar runs to the top of the window, under the traffic lights.
    #[cfg(target_os = "macos")]
    let builder = builder
        .title_bar_style(tauri::TitleBarStyle::Overlay)
        .hidden_title(true);
    match builder.build() {
        Ok(w) => {
            let handle = app.clone();
            w.on_window_event(move |event| match event {
                WindowEvent::Focused(focused) => crate::analytics::window_focus(&handle, *focused),
                // Unsaved Settings changes hold the close until the page saves or discards them.
                WindowEvent::CloseRequested { api, .. }
                    if crate::close_guard::on_close_requested(&handle) =>
                {
                    api.prevent_close();
                }
                WindowEvent::Destroyed => {
                    crate::analytics::window_focus(&handle, false);
                    show_in_dock(&handle, false);
                    crate::app_menu::window_closed(&handle);
                    crate::close_guard::window_destroyed(&handle);
                    crate::backup::window_closed(&handle);
                    crate::cli::compilation::window_closed(&handle, MAIN_WINDOW);
                }
                _ => {}
            });
            let _ = w.set_focus();
            if let Ok(focused) = w.is_focused() {
                crate::analytics::window_focus(app, focused);
            }
            crate::app_menu::window_shown(app, true);
            crate::protection::window_opened(app);
        }
        Err(e) => {
            show_in_dock(app, false);
            eprintln!("openbox-desktop: could not open the main window: {e}");
        }
    }
}

#[cfg(target_os = "macos")]
fn show_in_dock(app: &AppHandle, visible: bool) {
    let policy = if visible {
        tauri::ActivationPolicy::Regular
    } else {
        tauri::ActivationPolicy::Accessory
    };
    if let Err(e) = app.set_activation_policy(policy) {
        eprintln!("openbox-desktop: could not change the Dock icon: {e}");
    }
}

#[cfg(not(target_os = "macos"))]
fn show_in_dock(_app: &AppHandle, _visible: bool) {}

/// Shows a short state in the menu's status line, such as "Finishing setup…".
pub fn set_status(app: &AppHandle, text: &str) {
    if let Some(items) = app.try_state::<StatusItems>() {
        let _ = items.status.set_text(text);
        let _ = items.status.set_enabled(false);
    }
    if let Some(tray) = app.tray_by_id(TRAY_ID) {
        let _ = tray.set_tooltip(Some(text));
    }
}

/// Puts `status.health` (ok, warn or error), the agents that need a restart
/// and the number of decisions waiting into the menu.
pub fn set_health(app: &AppHandle, health: &str, restart: &[String], waiting: Option<u64>) {
    if crate::protection::suspended(app) {
        return;
    }
    let line = status_line(health, restart);
    if let Some(items) = app.try_state::<StatusItems>() {
        let _ = items.status.set_text(&line.text);
        let _ = items.status.set_enabled(line.actionable);
        match Image::from_bytes(line.dot.image()) {
            Ok(icon) => {
                let _ = items.status.set_icon(Some(icon));
            }
            Err(e) => eprintln!("openbox-desktop: status icon: {e}"),
        }
        let mut shown = items
            .decisions_shown
            .lock()
            .unwrap_or_else(PoisonError::into_inner);
        let result = match (decisions_line(waiting), *shown) {
            (Some(text), true) => items.decisions.set_text(text),
            (Some(text), false) => items.decisions.set_text(text).and_then(|()| {
                items.menu.insert(&items.decisions, DECISIONS_POSITION)?;
                *shown = true;
                Ok(())
            }),
            (None, true) => items.menu.remove(&items.decisions).map(|()| *shown = false),
            (None, false) => Ok(()),
        };
        if let Err(e) = result {
            eprintln!("openbox-desktop: could not update the decisions line: {e}");
        }
    }
    if let Some(tray) = app.tray_by_id(TRAY_ID) {
        let _ = tray.set_tooltip(Some(&line.text));
    }
}

pub fn set_protection_lifecycle(app: &AppHandle, state: &crate::protection::Status) {
    if let Some(items) = app.try_state::<StatusItems>() {
        let (label, enabled) = state.menu_action();
        let _ = items.protection.set_text(label);
        let _ = items.protection.set_enabled(enabled);
    }
    if state.busy || !state.message.is_empty() {
        set_status(app, &state.message);
    } else if state.pending_admin {
        set_status(app, "Administrator approval needed");
    } else if state.phase == "paused" {
        set_status(app, "OpenBox paused");
    } else if state.phase == "checking" {
        set_status(app, "Checking OpenBox…");
    } else if state.phase == "active" {
        set_status(app, "Checking OpenBox protection…");
    } else {
        set_status(app, "OpenBox protection needs attention");
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn names(list: &[&str]) -> Vec<String> {
        list.iter().map(|s| s.to_string()).collect()
    }

    #[test]
    fn healthy_protection_is_a_quiet_green_line() {
        assert_eq!(
            status_line("ok", &[]),
            StatusLine {
                text: "Protection On".into(),
                dot: Dot::Green,
                actionable: false
            }
        );
    }

    #[test]
    fn a_pending_restart_leads_and_opens_protection() {
        assert_eq!(
            status_line("ok", &names(&["Codex"])),
            StatusLine {
                text: "Codex Needs a Restart".into(),
                dot: Dot::Yellow,
                actionable: true
            }
        );
        assert_eq!(
            status_line("warn", &names(&["Codex", "Claude Code"])).text,
            "2 Agents Need a Restart"
        );
    }

    #[test]
    fn degraded_protection_is_never_reported_as_on() {
        let warn = status_line("warn", &[]);
        assert_eq!((warn.dot, warn.actionable), (Dot::Yellow, true));
        assert_ne!(warn.text, "Protection On");
        for health in ["error", "", "unknown"] {
            let line = status_line(health, &[]);
            assert_eq!(
                line,
                StatusLine {
                    text: "Protection Off".into(),
                    dot: Dot::Red,
                    actionable: true
                },
                "{health:?}"
            );
        }
    }

    #[test]
    fn the_decisions_line_counts_and_hides_at_zero() {
        assert_eq!(decisions_line(None), None);
        assert_eq!(decisions_line(Some(0)), None);
        assert_eq!(
            decisions_line(Some(1)).as_deref(),
            Some("1 Decision Waiting")
        );
        assert_eq!(
            decisions_line(Some(4)).as_deref(),
            Some("4 Decisions Waiting")
        );
    }

    #[test]
    fn only_governed_agents_with_pending_hooks_need_a_restart() {
        let status = json!({"tools": [
            {"provider": "codex", "governed": true, "hooks_state": "pending"},
            {"provider": "claude-code", "governed": true},
            {"provider": "muse", "governed": false, "hooks_state": "pending"},
            {"provider": "muse", "governed": true, "hooks_state": "ok"},
        ]});
        assert_eq!(restart_agents(&status), names(&["Codex"]));
        let both = json!({"tools": [
            {"provider": "claude-code", "governed": true, "hooks_state": "pending"},
            {"provider": "muse", "governed": true, "hooks_state": "pending"},
        ]});
        assert_eq!(restart_agents(&both), names(&["Claude Code", "Muse Code"]));
        assert!(restart_agents(&json!({})).is_empty());
        assert!(restart_agents(&json!({"tools": "not a list"})).is_empty());
    }

    #[test]
    fn the_status_and_decisions_lines_open_their_sections() {
        assert_eq!(
            crate::app_menu::action_for(STATUS_ID),
            crate::app_menu::Action::Emit
        );
        assert_eq!(
            crate::app_menu::action_for(DECISIONS_ID),
            crate::app_menu::Action::Emit
        );
        for id in ["open", "settings", crate::update::MENU_ID, "quit"] {
            assert_ne!(
                crate::app_menu::action_for(id),
                crate::app_menu::Action::Ignore,
                "{id}"
            );
        }
    }
}
