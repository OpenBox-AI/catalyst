use crate::{Desktop, Section};
use rune::{AppHandle, Tray, TrayEvent, TrayIcon, TrayItem, TraySpec};
use serde_json::Value;
use std::io::Cursor;

pub fn health(doc: &Value) -> (String, bool) {
    if doc["protection_lifecycle"] == "paused" {
        return ("Checks paused".into(), true);
    }
    let restart: Vec<_> = doc["tools"]
        .as_array()
        .into_iter()
        .flatten()
        .filter(|t| t["governed"] == true && t["hooks_state"] == "pending")
        .filter_map(|t| t["provider"].as_str())
        .map(crate::pages::provider)
        .collect();
    match restart.as_slice() {
        [one] => (format!("{one} needs a restart"), true),
        [_, _, ..] => (format!("{} agents need a restart", restart.len()), true),
        [] => match doc["health"].as_str() {
            Some("ok") => ("Checks on".into(), false),
            Some("warn") => ("Catalyst needs attention".into(), true),
            Some(_) => ("Checks off".into(), true),
            None => ("Checking Catalyst…".into(), false),
        },
    }
}
pub fn waiting(n: Option<u64>) -> Option<String> {
    match n? {
        0 => None,
        1 => Some("1 decision waiting".into()),
        n => Some(format!("{n} decisions waiting")),
    }
}
/// Pause and Resume, and whether the item can be chosen now.
fn protection(state: &Value) -> (&'static str, bool) {
    let free = state["busy"] != true;
    let asks = state["pending_admin"] == true;
    match state["phase"].as_str() {
        Some("active") => ("Pause Catalyst…", state["eligible"] == true && free),
        Some("paused") => ("Resume Catalyst", free),
        Some("uninstalling") => ("Removal in Progress", false),
        Some("pausing") if !asks => ("Retry Pause", free),
        Some("pausing" | "preparing") => ("Retry Pause…", free),
        Some("resuming") if asks => ("Try Resuming Again…", free),
        Some("resuming" | "recovery_required") => ("Retry Resume", free),
        _ => ("Pause Catalyst…", false),
    }
}
/// While the checks change, the menu says so instead of how they stand.
fn progress(state: &Value) -> Option<String> {
    let message = state["message"].as_str().unwrap_or_default();
    if state["busy"] == true || !message.is_empty() {
        return Some(message.to_owned());
    }
    let words = if state["pending_admin"] == true {
        "Administrator approval needed"
    } else {
        match state["phase"].as_str()? {
            "paused" => "Catalyst paused",
            "active" | "checking" => return None,
            _ => "Catalyst needs attention",
        }
    };
    Some(words.into())
}

/// The whole menu for the owner of a setup. A guest and a window that has
/// opened nothing yet get the first part.
fn full(s: &Desktop) -> Vec<TrayItem> {
    let mut items = menu(&s.status, s.badge);
    if !s.owner.connected() {
        return items;
    }
    let state = &s.owner.lifecycle;
    let quitting = s.owner.quitting.map(str::to_owned);
    if let Some(words) = quitting.or_else(|| progress(state)) {
        items[0] = TrayItem::action("health", words).enabled(false);
    }
    let after = items.len() - 2;
    let (title, on) = protection(state);
    items.insert(after, TrayItem::action("protection", title).enabled(on));
    if s.owner.updates() {
        let check = TrayItem::action("check-updates", "Check for Updates…");
        items.insert(after + 1, check);
    }
    items
}
pub fn menu(status: &Value, n: Option<u64>) -> Vec<TrayItem> {
    let (title, active) = health(status);
    let mut items = vec![TrayItem::action("health", title).enabled(active)];
    if let Some(title) = waiting(n) {
        items.push(TrayItem::action("decisions", title))
    }
    items.extend([
        TrayItem::Separator,
        TrayItem::action("open", "Open Catalyst"),
        TrayItem::action("settings", "Settings…"),
        TrayItem::Separator,
        TrayItem::action("quit", "Quit Catalyst"),
    ]);
    items
}
/// Draws the menu again after something in it changed.
pub fn refresh(s: &Desktop) {
    if let Some(tray) = &s.tray {
        tray.set_menu(full(s))
    }
}
fn icon() -> Result<TrayIcon, String> {
    let png = include_bytes!("../../desktop/src-tauri/icons/tray-template.png");
    let mut reader = png::Decoder::new(Cursor::new(png))
        .read_info()
        .map_err(|e| e.to_string())?;
    let mut pixels = vec![
        0;
        reader
            .output_buffer_size()
            .ok_or("invalid tray image size")?
    ];
    let info = reader.next_frame(&mut pixels).map_err(|e| e.to_string())?;
    if info.color_type != png::ColorType::Rgba || info.bit_depth != png::BitDepth::Eight {
        return Err("expected RGBA tray icon".into());
    }
    Ok(TrayIcon::rgba(info.width, info.height, pixels).template(cfg!(target_os = "macos")))
}
pub fn start(handle: AppHandle<Desktop>) -> Result<Tray, String> {
    let spec = TraySpec::new(crate::identity::APP_ID, "Catalyst", icon()?)
        .tooltip(if cfg!(debug_assertions) {
            "Catalyst Rune test build"
        } else {
            "Catalyst"
        })
        .menu(menu(&Value::Null, None));
    Tray::new(spec, move |event| {
        let section = match event {
            TrayEvent::Activate { .. } => None,
            TrayEvent::Menu(id) => match id.as_str() {
                "open" => None,
                "settings" => Some(Section::Settings),
                "decisions" => Some(Section::Decisions),
                "health" => Some(Section::Agents),
                "quit" => {
                    handle.quit();
                    return;
                }
                "protection" => {
                    handle.update(|s, _| s.owner.tell(crate::owner::Deed::ProtectionMenu));
                    return;
                }
                "check-updates" => {
                    handle.open();
                    handle.focus();
                    handle.update(|s, _| crate::owner::update::check(s));
                    return;
                }
                _ => return,
            },
            _ => return,
        };
        handle.open();
        handle.focus();
        if let Some(section) = section {
            handle.update(move |s, _| s.go(section))
        }
    })
    .map_err(|e| e.to_string())
}
