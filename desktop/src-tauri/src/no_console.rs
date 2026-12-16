//! Builds every command the app runs on Windows, so that no child opens a
//! console window. The macOS-only commands (`codesign`, `osascript`,
//! `sw_vers`, the approval helper) build their own.
//!
//! The app is a GUI-subsystem program on Windows. The `openbox` CLI is a
//! console program, and Windows gives a console child of a GUI parent a new
//! console window of its own, so each run would flash one in front of the
//! developer. `CREATE_NO_WINDOW` runs the child without one; its piped
//! standard streams are unaffected.

use std::ffi::OsStr;
use std::process::Command;

/// Runs a console child without a console window.
#[cfg(windows)]
const CREATE_NO_WINDOW: u32 = 0x0800_0000;

/// A command for `program` that opens no console window on Windows.
/// Wrap it with `tokio::process::Command::from` for an async child.
pub fn command(program: impl AsRef<OsStr>) -> Command {
    #[allow(unused_mut)]
    let mut cmd = Command::new(program);
    #[cfg(windows)]
    std::os::windows::process::CommandExt::creation_flags(&mut cmd, CREATE_NO_WINDOW);
    cmd
}
