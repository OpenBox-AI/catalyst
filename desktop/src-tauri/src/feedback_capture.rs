//! Feedback from anywhere: ⇧⌘F, a system-wide shortcut, runs macOS's own
//! interactive screenshot (an area by default; space picks a window; esc
//! cancels), then opens Send Feedback with the capture attached. Only the area
//! the developer selected is kept, in memory, until the form takes it.
//!
//! Capturing other apps needs macOS's Screen Recording permission. It is asked
//! for the first time the shortcut is used, never during setup; until it is
//! given, the shortcut opens the form with the app's own window capture.

use std::sync::Mutex;

use base64::Engine as _;
use tauri::{AppHandle, Manager};

/// The shortcut, as the global-shortcut plugin and the menu write it.
pub const SHORTCUT: &str = "Shift+CmdOrCtrl+F";

/// The last capture the shortcut took, until Send Feedback takes it.
#[derive(Default)]
pub struct PendingCapture(Mutex<Option<String>>);

/// Why a capture brought nothing back.
#[derive(Debug, PartialEq)]
pub enum CaptureError {
    /// macOS has not given OpenBox Screen Recording; it was just asked.
    NotAllowed,
    /// `screencapture` could not run or wrote something unreadable.
    Failed(String),
}

impl CaptureError {
    fn sentence(&self) -> String {
        match self {
            CaptureError::NotAllowed => "not_allowed".into(),
            CaptureError::Failed(why) => format!("Catalyst couldn't take the screenshot: {why}"),
        }
    }
}

/// A PNG's bytes as the `data:` URL Send Feedback attaches.
pub fn data_url(png: &[u8]) -> String {
    format!(
        "data:image/png;base64,{}",
        base64::engine::general_purpose::STANDARD.encode(png)
    )
}

#[cfg(target_os = "macos")]
mod mac {
    #[link(name = "CoreGraphics", kind = "framework")]
    unsafe extern "C" {
        fn CGPreflightScreenCaptureAccess() -> bool;
        fn CGRequestScreenCaptureAccess() -> bool;
    }

    /// Whether macOS lets OpenBox capture other apps' windows.
    pub fn allowed() -> bool {
        // SAFETY: takes no arguments and only reads the app's privacy state.
        unsafe { CGPreflightScreenCaptureAccess() }
    }

    /// Asks macOS for Screen Recording: the system prompt the first time, the
    /// developer's answer after that.
    pub fn request() -> bool {
        // SAFETY: takes no arguments; macOS shows its own prompt.
        unsafe { CGRequestScreenCaptureAccess() }
    }
}

/// Runs macOS's interactive screenshot and returns the selected area as a PNG
/// `data:` URL, or `None` when the developer pressed esc.
#[cfg(target_os = "macos")]
pub fn capture_area() -> Result<Option<String>, CaptureError> {
    if !mac::allowed() && !mac::request() {
        return Err(CaptureError::NotAllowed);
    }
    // Each interactive capture owns a temporary directory, including on failure.
    let dir = tempfile::tempdir().map_err(|e| CaptureError::Failed(e.to_string()))?;
    let file = dir.path().join("capture.png");
    // -i interactive (area; space for a window; esc cancels), -x no sound,
    // -o no window shadow, -t png.
    let status = std::process::Command::new("/usr/sbin/screencapture")
        .args(["-i", "-x", "-o", "-t", "png"])
        .arg(&file)
        .status()
        .map_err(|e| CaptureError::Failed(e.to_string()))?;
    if !status.success() {
        return Err(CaptureError::Failed(format!("screencapture exited with {status}")));
    }
    // A cancelled capture writes no file.
    match std::fs::read(&file) {
        Ok(bytes) if !bytes.is_empty() => Ok(Some(data_url(&bytes))),
        Ok(_) => Ok(None),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(None),
        Err(e) => Err(CaptureError::Failed(e.to_string())),
    }
}

#[cfg(not(target_os = "macos"))]
pub fn capture_area() -> Result<Option<String>, CaptureError> {
    Err(CaptureError::NotAllowed)
}

/// What the shortcut does: capture, keep it for the form, and open Send
/// Feedback. Esc opens nothing. Without Screen Recording the form opens with
/// the app's own window capture instead.
pub fn on_shortcut(app: &AppHandle) {
    let app = app.clone();
    std::thread::spawn(move || match capture_area() {
        Ok(Some(url)) => {
            if let Some(pending) = app.try_state::<PendingCapture>() {
                *pending.0.lock().unwrap_or_else(|e| e.into_inner()) = Some(url);
            }
            crate::app_menu::deliver_command(&app, "feedback");
        }
        Ok(None) => {}
        Err(CaptureError::NotAllowed) => crate::app_menu::deliver_command(&app, "feedback"),
        Err(e) => {
            eprintln!("openbox-desktop: feedback capture failed: {e:?}");
            crate::app_menu::deliver_command(&app, "feedback");
        }
    });
}

/// Registers ⇧⌘F for the whole system. A build with nowhere to send feedback
/// registers nothing.
pub fn register(app: &AppHandle) {
    use tauri_plugin_global_shortcut::{GlobalShortcutExt, ShortcutState};
    let result = app.global_shortcut().on_shortcut(SHORTCUT, |app, _shortcut, event| {
        if event.state == ShortcutState::Pressed {
            on_shortcut(app);
        }
    });
    if let Err(e) = result {
        // Another app may hold the shortcut; Help > Send Feedback still works.
        eprintln!("openbox-desktop: could not register {SHORTCUT}: {e}");
    }
}

/// The capture the shortcut took, once: the form attaches it as it opens.
#[tauri::command]
pub fn feedback_take_capture(pending: tauri::State<'_, PendingCapture>) -> Option<String> {
    pending.0.lock().unwrap_or_else(|e| e.into_inner()).take()
}

/// Retake, from the form: the same interactive capture. `Ok(None)` when the
/// developer pressed esc; `Err("not_allowed")` when Screen Recording is off.
#[tauri::command]
pub async fn feedback_capture() -> Result<Option<String>, String> {
    tauri::async_runtime::spawn_blocking(capture_area)
        .await
        .map_err(|e| e.to_string())?
        .map_err(|e| e.sentence())
}

/// Whether macOS lets OpenBox capture other apps, for the form to say so.
#[tauri::command]
pub fn feedback_capture_allowed() -> bool {
    #[cfg(target_os = "macos")]
    return mac::allowed();
    #[cfg(not(target_os = "macos"))]
    false
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_capture_is_a_png_data_url() {
        assert_eq!(data_url(&[0x89, b'P', b'N', b'G']), "data:image/png;base64,iVBORw==");
    }

    #[test]
    fn the_form_takes_a_capture_once() {
        let pending = PendingCapture::default();
        *pending.0.lock().unwrap() = Some("data:image/png;base64,AA==".into());
        assert_eq!(pending.0.lock().unwrap().take().as_deref(), Some("data:image/png;base64,AA=="));
        assert_eq!(pending.0.lock().unwrap().take(), None);
    }

    #[test]
    fn a_refused_permission_reads_as_its_code() {
        assert_eq!(CaptureError::NotAllowed.sentence(), "not_allowed");
    }
}
