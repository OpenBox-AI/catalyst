// Keep the shared modules out of test builds of this library. In particular,
// the desktop contract regeneration test must never run from this package.
#![cfg(not(test))]

#[rustfmt::skip]
#[path = "../../../desktop/src-tauri/src/argv.rs"]
mod argv;
pub use argv::*;

#[rustfmt::skip]
#[path = "../../../desktop/src-tauri/src/no_console.rs"]
pub mod no_console;

#[cfg(windows)]
#[rustfmt::skip]
#[path = "../../../desktop/src-tauri/src/setup_job.rs"]
mod setup_job;

#[cfg(windows)]
pub fn attach_job(child: &std::process::Child) -> std::io::Result<impl FnOnce() + use<>> {
    use std::os::windows::io::AsRawHandle;
    let job = setup_job::SetupJob::attach(child.as_raw_handle())?;
    Ok(move || {
        job.stop();
    })
}

pub fn runtime_status(input: Option<&str>) -> bool {
    argv::setup_runtime_action(input).as_deref() == Ok("status")
}

pub mod workspace;
