use crate::setup_job::SetupJob;
use tokio::process::{Child, Command};
use windows_sys::Win32::{
    Foundation::{CloseHandle, INVALID_HANDLE_VALUE},
    System::{
        Diagnostics::ToolHelp::{
            CreateToolhelp32Snapshot, Thread32First, Thread32Next, TH32CS_SNAPTHREAD, THREADENTRY32,
        },
        Threading::{
            OpenThread, ResumeThread, CREATE_NO_WINDOW, CREATE_SUSPENDED, THREAD_SUSPEND_RESUME,
        },
    },
};

pub(super) fn suspend(command: &mut Command) {
    command.creation_flags(CREATE_NO_WINDOW | CREATE_SUSPENDED);
}

// Unlike setup workers, providers may spawn descendants before reading stdin.
// Tokio exposes the process handle but not the initial suspended thread.
pub(super) fn attach(child: &Child) -> Result<SetupJob, ()> {
    let pid = child.id().ok_or(())?;
    let job = SetupJob::attach(child.raw_handle().ok_or(())?).map_err(|_| ())?;
    // SAFETY: the child stays alive through lookup. Only the initial thread
    // of this suspended process is resumed. Close each acquired handle once.
    unsafe {
        let snapshot = CreateToolhelp32Snapshot(TH32CS_SNAPTHREAD, 0);
        if snapshot == INVALID_HANDLE_VALUE {
            return Err(());
        }
        let mut entry = THREADENTRY32 {
            dwSize: std::mem::size_of::<THREADENTRY32>() as u32,
            ..Default::default()
        };
        let mut found = Thread32First(snapshot, &mut entry);
        while found != 0 && entry.th32OwnerProcessID != pid {
            found = Thread32Next(snapshot, &mut entry);
        }
        CloseHandle(snapshot);
        if found == 0 {
            return Err(());
        }
        let thread = OpenThread(THREAD_SUSPEND_RESUME, 0, entry.th32ThreadID);
        if thread.is_null() {
            return Err(());
        }
        let count = ResumeThread(thread);
        CloseHandle(thread);
        if count != 1 {
            return Err(());
        }
    }
    Ok(job)
}
