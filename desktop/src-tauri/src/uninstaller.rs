//! Open the registered Windows uninstaller beside the desktop executable.
use std::path::{Path, PathBuf};
use std::sync::Mutex;

static ACTIVE: Mutex<Option<shell::Running>> = Mutex::new(None);

#[tauri::command]
pub async fn launch_uninstaller(app: tauri::AppHandle) -> Result<(), String> {
    crate::runtime_job::drain(&app).await;
    tauri::async_runtime::spawn_blocking(|| {
        let mut active = ACTIVE.lock().unwrap_or_else(|p| p.into_inner());
        if let Some(running) = active.as_mut() {
            if running.is_running()? {
                return Ok(());
            }
        }
        let exe = std::env::current_exe().map_err(|e| e.to_string())?;
        *active = Some(shell::launch(&uninstaller_path(&exe)?)?);
        Ok(())
    })
    .await
    .map_err(|e| e.to_string())?
}

fn uninstaller_path(exe: &Path) -> Result<PathBuf, String> {
    Ok(exe
        .parent()
        .ok_or("Could not find the Catalyst installation folder")?
        .join("uninstall.exe"))
}

/// ERROR_CANCELLED: the user declined the Windows administrator prompt.
const ERROR_CANCELLED: i32 = 1223;

fn launch_error(path: &Path, err: std::io::Error) -> String {
    if err.raw_os_error() == Some(ERROR_CANCELLED) {
        return "Uninstall was cancelled at the Windows administrator prompt.".into();
    }
    eprintln!("openbox-desktop: could not open {}: {err}", path.display());
    "Couldn’t start the uninstaller. Use Windows Settings › Apps to remove Catalyst.".into()
}

/// OpenBox installs per machine, under Program Files, so its uninstaller's
/// manifest requires administrator rights. CreateProcessW, which
/// std::process::Command uses, refuses such a program with
/// ERROR_ELEVATION_REQUIRED (740); ShellExecuteExW honours the manifest and
/// shows the UAC prompt.
#[cfg(windows)]
mod shell {
    use std::os::windows::ffi::OsStrExt;
    use std::path::Path;
    use windows_sys::Win32::Foundation::{CloseHandle, GetLastError, HANDLE, WAIT_TIMEOUT};
    use windows_sys::Win32::System::Threading::WaitForSingleObject;
    use windows_sys::Win32::UI::Shell::{
        ShellExecuteExW, SEE_MASK_FLAG_NO_UI, SEE_MASK_NOASYNC, SEE_MASK_NOCLOSEPROCESS,
        SHELLEXECUTEINFOW,
    };

    /// SW_SHOWNORMAL, without the WindowsAndMessaging feature.
    const SHOW_NORMAL: i32 = 1;

    /// The started uninstaller's process handle; null when Windows returned none.
    pub(super) struct Running(HANDLE);

    // A process handle may be waited on and closed from any thread.
    unsafe impl Send for Running {}

    impl Running {
        pub(super) fn is_running(&mut self) -> Result<bool, String> {
            Ok(!self.0.is_null() && unsafe { WaitForSingleObject(self.0, 0) } == WAIT_TIMEOUT)
        }
    }

    impl Drop for Running {
        fn drop(&mut self) {
            if !self.0.is_null() {
                unsafe { CloseHandle(self.0) };
            }
        }
    }

    pub(super) fn launch(path: &Path) -> Result<Running, String> {
        let file: Vec<u16> = path.as_os_str().encode_wide().chain(Some(0)).collect();
        let verb: Vec<u16> = "open".encode_utf16().chain(Some(0)).collect();
        // SAFETY: an all-zero SHELLEXECUTEINFOW is valid (null pointers and handles).
        let mut info: SHELLEXECUTEINFOW = unsafe { std::mem::zeroed() };
        info.cbSize = std::mem::size_of::<SHELLEXECUTEINFOW>() as u32;
        info.fMask = SEE_MASK_NOCLOSEPROCESS | SEE_MASK_NOASYNC | SEE_MASK_FLAG_NO_UI;
        info.lpVerb = verb.as_ptr();
        info.lpFile = file.as_ptr();
        info.nShow = SHOW_NORMAL;
        // SAFETY: info and the wide strings it points at outlive the call.
        if unsafe { ShellExecuteExW(&mut info) } == 0 {
            let code = unsafe { GetLastError() } as i32;
            return Err(super::launch_error(
                path,
                std::io::Error::from_raw_os_error(code),
            ));
        }
        Ok(Running(info.hProcess))
    }
}

#[cfg(not(windows))]
mod shell {
    use std::path::Path;
    use std::process::{Child, Command};

    pub(super) struct Running(Child);

    impl Running {
        pub(super) fn is_running(&mut self) -> Result<bool, String> {
            Ok(self.0.try_wait().map_err(|e| e.to_string())?.is_none())
        }
    }

    pub(super) fn launch(path: &Path) -> Result<Running, String> {
        Command::new(path)
            .spawn()
            .map(Running)
            .map_err(|e| super::launch_error(path, e))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_uninstaller_sits_beside_the_app() {
        let exe = Path::new("install").join("openbox-desktop.exe");
        assert_eq!(
            uninstaller_path(&exe).unwrap(),
            Path::new("install").join("uninstall.exe")
        );
        assert!(uninstaller_path(Path::new("")).is_err());
    }

    #[test]
    fn a_declined_administrator_prompt_says_so() {
        let path = Path::new("uninstall.exe");
        let cancelled = std::io::Error::from_raw_os_error(ERROR_CANCELLED);
        assert_eq!(
            launch_error(path, cancelled),
            "Uninstall was cancelled at the Windows administrator prompt."
        );
        let missing = std::io::Error::new(std::io::ErrorKind::NotFound, "missing");
        assert_eq!(
            launch_error(path, missing),
            "Couldn’t start the uninstaller. Use Windows Settings › Apps to remove Catalyst."
        );
    }
}
