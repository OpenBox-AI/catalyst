//! Starts the verified Windows update installer. It runs with administrator
//! rights from a folder this account can write, so another program of the
//! same account could put its own file there between the signature check and
//! the start. The installer is therefore held open against writing, renaming
//! and deleting, compared with the verified download through that handle, and
//! held until the installer itself has the file open.
//!
//! The updater plugin's own install step closes the file before it starts it.

use std::ffi::OsString;
use std::fs::File;
use std::io::{self, Read, Write};
use std::path::Path;

/// The installer's command line, as the updater plugin builds it: a progress
/// window only, start the app again, and the arguments to start it with.
fn arguments(app_args: impl IntoIterator<Item = OsString>) -> String {
    let mut line = String::from("/P /UPDATE /R /ARGS");
    // The app starts itself with plain flags only. Anything else, such as a
    // path it was opened with, has no use after an update.
    let plain = |arg: &String| {
        !arg.is_empty() && arg.chars().all(|c| c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | '.' | '='))
    };
    let kept = app_args.into_iter().filter_map(|arg| arg.into_string().ok()).filter(plain);
    for arg in kept.filter(|arg| arg != crate::AUTOMATED_RELAUNCH_FLAG) {
        line.push(' ');
        line.push_str(&arg);
    }
    line.push(' ');
    line.push_str(crate::AUTOMATED_RELAUNCH_FLAG);
    line
}

/// Writes `bytes` to the new file `path` and returns it open, holding exactly
/// those bytes. On Windows nobody can change, rename or delete the file while
/// the handle is open; its folder cannot be renamed either.
fn hold(path: &Path, bytes: &[u8]) -> io::Result<File> {
    // A file open for writing cannot be started, so it is closed and opened
    // again, and what it holds is judged only from then on.
    let mut new = std::fs::OpenOptions::new().write(true).create_new(true).open(path)?;
    new.write_all(bytes)?;
    new.sync_all()?;
    drop(new);
    held(path, bytes)
}

fn held(path: &Path, bytes: &[u8]) -> io::Result<File> {
    let mut options = std::fs::OpenOptions::new();
    options.read(true);
    #[cfg(windows)]
    {
        use std::os::windows::fs::OpenOptionsExt;
        options.share_mode(windows_sys::Win32::Storage::FileSystem::FILE_SHARE_READ);
    }
    let file = options.open(path)?;
    let mut found = Vec::with_capacity(bytes.len());
    (&file).take(bytes.len() as u64 + 1).read_to_end(&mut found)?;
    if found != bytes {
        return Err(io::Error::other("the update installer changed after it was verified"));
    }
    Ok(file)
}

/// Starts the installer in `bytes`, which the caller has verified. On success
/// this ends the app, which the installer replaces and starts again.
#[cfg(windows)]
pub fn start(bytes: &[u8]) -> io::Result<()> {
    if !bytes.starts_with(b"MZ") {
        return Err(io::Error::other("the update is not a Windows installer"));
    }
    let folder = tempfile::Builder::new().prefix("Catalyst-update-").tempdir()?;
    let path = folder.path().join("Catalyst-setup.exe");
    let file = hold(&path, bytes)?;
    let code = run(&path, &arguments(std::env::args_os().skip(1)))?;
    drop(file);
    match code {
        None | Some(0) => std::process::exit(0),
        Some(code) => Err(io::Error::other(format!("the update installer ended with code {code}"))),
    }
}

/// Runs the installer and waits until it ends (its exit code) or has surely
/// opened its own file (None). It reads its contents through a handle it
/// opens as it starts, and usually closes this app long before the wait ends.
#[cfg(windows)]
fn run(path: &Path, arguments: &str) -> io::Result<Option<u32>> {
    use std::os::windows::ffi::OsStrExt;
    use windows_sys::Win32::Foundation::{CloseHandle, WAIT_OBJECT_0};
    use windows_sys::Win32::System::Threading::{GetExitCodeProcess, WaitForSingleObject};
    use windows_sys::Win32::UI::Shell::{ShellExecuteExW, SEE_MASK_NOASYNC, SEE_MASK_NOCLOSEPROCESS, SHELLEXECUTEINFOW};

    const HOLD_MS: u32 = 30_000;
    const SW_SHOW: i32 = 5;
    let wide = |text: &std::ffi::OsStr| text.encode_wide().chain([0]).collect::<Vec<u16>>();
    let (verb, file, parameters) = (wide("open".as_ref()), wide(path.as_os_str()), wide(arguments.as_ref()));
    // SAFETY: a zeroed SHELLEXECUTEINFOW is its documented empty value. The
    // strings outlive the call, and the process handle is closed once.
    unsafe {
        let mut info: SHELLEXECUTEINFOW = std::mem::zeroed();
        info.cbSize = std::mem::size_of::<SHELLEXECUTEINFOW>() as u32;
        info.fMask = SEE_MASK_NOCLOSEPROCESS | SEE_MASK_NOASYNC;
        info.lpVerb = verb.as_ptr();
        info.lpFile = file.as_ptr();
        info.lpParameters = parameters.as_ptr();
        info.nShow = SW_SHOW;
        // Returns once the developer has answered the administrator prompt.
        if ShellExecuteExW(&mut info) == 0 {
            return Err(io::Error::last_os_error());
        }
        if info.hProcess.is_null() {
            return Err(io::Error::other("Windows did not report the update installer's process"));
        }
        let ended = WaitForSingleObject(info.hProcess, HOLD_MS) == WAIT_OBJECT_0;
        let mut code = 0;
        let known = ended && GetExitCodeProcess(info.hProcess, &mut code) != 0;
        CloseHandle(info.hProcess);
        Ok(known.then_some(code))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_installer_gets_the_updater_plugins_arguments() {
        let flag = crate::AUTOMATED_RELAUNCH_FLAG;
        assert_eq!(arguments([]), format!("/P /UPDATE /R /ARGS {flag}"));
        let args = ["--background", flag, r"C:\a file.txt", "/S", "\" /D=C:\\x", ""].map(OsString::from);
        assert_eq!(arguments(args), format!("/P /UPDATE /R /ARGS --background {flag}"));
    }

    #[test]
    fn a_file_that_is_not_the_verified_download_is_not_started() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("setup.exe");
        drop(hold(&path, b"MZ verified").unwrap());
        for swapped in [&b"MZ replaced"[..], b"MZ verified and more", b"MZ"] {
            std::fs::write(&path, swapped).unwrap();
            assert!(held(&path, b"MZ verified").is_err(), "{swapped:?}");
        }
        // A file already waiting at the name is never written through.
        assert!(hold(&path, b"MZ verified").is_err());
    }

    #[cfg(windows)]
    #[test]
    fn the_held_installer_cannot_be_changed_or_moved_but_can_be_read() {
        let dir = tempfile::tempdir().unwrap();
        let folder = dir.path().join("update");
        std::fs::create_dir(&folder).unwrap();
        let path = folder.join("setup.exe");
        let file = hold(&path, b"MZ verified").unwrap();
        assert!(std::fs::write(&path, b"MZ replaced").is_err());
        assert!(std::fs::rename(&path, folder.join("moved.exe")).is_err());
        assert!(std::fs::remove_file(&path).is_err());
        assert!(std::fs::rename(&folder, dir.path().join("moved")).is_err());
        assert_eq!(std::fs::read(&path).unwrap(), b"MZ verified");
        drop(file);
        std::fs::write(&path, b"MZ replaced").unwrap();
    }

    /// Windows starts a program that is held open this way.
    #[cfg(windows)]
    #[test]
    fn a_held_program_starts_and_its_exit_code_is_read() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("setup.exe");
        let system = std::env::var_os("SystemRoot").unwrap();
        let program = std::fs::read(Path::new(&system).join(r"System32\cmd.exe")).unwrap();
        let _file = hold(&path, &program).unwrap();
        assert_eq!(run(&path, "/D /C exit 7").unwrap(), Some(7));
    }
}
