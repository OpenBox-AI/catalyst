//! Holds the main window's close while its page has unsaved changes.
//!
//! Settings reports through `set_close_held` whether it has unsaved changes. A
//! close request (the red button, ⌘W) while it does is prevented, and the page
//! is sent `openbox://close-requested` to ask Save, Discard or Cancel; once the
//! changes are saved or discarded the page calls `close_main_window`, which
//! drops the hold and closes the window through the same request, now allowed.
//! Without unsaved changes a close goes through untouched. Quitting the app
//! (⌘Q, the tray's Quit) does not pass through here.

use std::sync::atomic::{AtomicBool, Ordering};

use tauri::{AppHandle, Emitter, Manager, Runtime, WebviewWindow};

use crate::tray::MAIN_WINDOW;

/// Sent to the main window when a close was held for its unsaved changes.
pub const CLOSE_REQUESTED_EVENT: &str = "openbox://close-requested";

/// What a request to close the main window does.
#[derive(Debug, PartialEq, Eq)]
pub enum Decision {
    /// Nothing is unsaved: the window closes as it always has.
    Close,
    /// The page has unsaved changes: the close is prevented and the page asked.
    Ask,
}

/// Whether the main window's page has unsaved changes, as it last reported.
#[derive(Default)]
pub struct CloseGuard {
    held: AtomicBool,
}

impl CloseGuard {
    pub fn decide(&self) -> Decision {
        if self.held.load(Ordering::SeqCst) {
            Decision::Ask
        } else {
            Decision::Close
        }
    }

    pub fn set_held(&self, held: bool) {
        self.held.store(held, Ordering::SeqCst);
    }
}

fn main_window_only(window: &WebviewWindow) -> Result<(), String> {
    if window.label() == MAIN_WINDOW {
        Ok(())
    } else {
        Err("only the main window holds its own close".into())
    }
}

/// The page reports whether closing the window should wait for it.
#[tauri::command]
pub fn set_close_held(
    window: WebviewWindow,
    guard: tauri::State<'_, CloseGuard>,
    held: bool,
) -> Result<(), String> {
    main_window_only(&window)?;
    guard.set_held(held);
    Ok(())
}

/// The page has saved or discarded its changes: the window closes now.
#[tauri::command]
pub fn close_main_window(
    window: WebviewWindow,
    guard: tauri::State<'_, CloseGuard>,
) -> Result<(), String> {
    main_window_only(&window)?;
    guard.set_held(false);
    window.close().map_err(|e| e.to_string())
}

/// A close was requested for the main window: true when it must be prevented,
/// in which case the page has been asked.
pub fn on_close_requested<R: Runtime>(app: &AppHandle<R>) -> bool {
    let decision = app
        .try_state::<CloseGuard>()
        .map_or(Decision::Close, |g| g.decide());
    if decision == Decision::Close {
        return false;
    }
    if let Err(e) = app.emit_to(MAIN_WINDOW, CLOSE_REQUESTED_EVENT, ()) {
        // A page that cannot be asked cannot answer: let the window close rather than stick open.
        eprintln!("openbox-desktop: could not ask the window about unsaved changes: {e}");
        return false;
    }
    true
}

/// The main window is gone, and its page with it: nothing it reported is unsaved any more.
pub fn window_destroyed<R: Runtime>(app: &AppHandle<R>) {
    if let Some(guard) = app.try_state::<CloseGuard>() {
        guard.set_held(false);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::atomic::AtomicUsize;
    use std::sync::Arc;
    use tauri::test::{mock_builder, mock_context, noop_assets};
    use tauri::Listener;

    /// A mock app with the guard and a main window, counting the asks the page receives.
    fn app_with_window() -> (tauri::App<tauri::test::MockRuntime>, Arc<AtomicUsize>) {
        let app = mock_builder().build(mock_context(noop_assets())).unwrap();
        app.manage(CloseGuard::default());
        tauri::WebviewWindowBuilder::new(&app, MAIN_WINDOW, Default::default())
            .build()
            .unwrap();
        let asked = Arc::new(AtomicUsize::new(0));
        let count = Arc::clone(&asked);
        app.listen_any(CLOSE_REQUESTED_EVENT, move |_| {
            count.fetch_add(1, Ordering::SeqCst);
        });
        (app, asked)
    }

    #[test]
    fn a_dirty_page_prevents_the_close_and_is_asked() {
        let (app, asked) = app_with_window();
        app.state::<CloseGuard>().set_held(true);
        assert!(on_close_requested(app.handle()));
        assert_eq!(asked.load(Ordering::SeqCst), 1);
    }

    #[test]
    fn a_clean_page_lets_the_close_through_without_asking() {
        let (app, asked) = app_with_window();
        assert!(!on_close_requested(app.handle()));
        app.state::<CloseGuard>().set_held(true);
        app.state::<CloseGuard>().set_held(false);
        assert!(!on_close_requested(app.handle()));
        assert_eq!(asked.load(Ordering::SeqCst), 0);
    }

    #[test]
    fn a_destroyed_window_forgets_what_its_page_reported() {
        let (app, _) = app_with_window();
        app.state::<CloseGuard>().set_held(true);
        window_destroyed(app.handle());
        assert_eq!(app.state::<CloseGuard>().decide(), Decision::Close);
    }

    #[test]
    fn a_window_with_nothing_unsaved_closes_as_before() {
        assert_eq!(CloseGuard::default().decide(), Decision::Close);
    }

    #[test]
    fn unsaved_changes_hold_the_close_until_the_page_drops_them() {
        let guard = CloseGuard::default();
        guard.set_held(true);
        assert_eq!(guard.decide(), Decision::Ask);
        guard.set_held(false);
        assert_eq!(guard.decide(), Decision::Close);
    }
}
