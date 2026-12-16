use std::{
    io,
    mem::{size_of, zeroed},
    os::windows::io::{AsRawHandle, FromRawHandle, OwnedHandle, RawHandle},
    ptr::null,
};
use windows_sys::Win32::System::JobObjects::{
    AssignProcessToJobObject, CreateJobObjectW, JobObjectExtendedLimitInformation,
    SetInformationJobObject, TerminateJobObject, JOBOBJECT_EXTENDED_LIMIT_INFORMATION,
    JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
};

/// Each setup worker has its own job. Its independent recovery
/// watcher is launched by the separate begin command and must survive app exit.
pub(crate) struct SetupJob(OwnedHandle);

impl SetupJob {
    pub(crate) fn attach(process: RawHandle) -> io::Result<Self> {
        // SAFETY: null args create an unnamed, non-inheritable job. Take
        // ownership only after checking the returned handle.
        unsafe {
            let raw = CreateJobObjectW(null(), null());
            if raw.is_null() {
                return Err(io::Error::last_os_error());
            }
            let handle = OwnedHandle::from_raw_handle(raw);
            let mut limits: JOBOBJECT_EXTENDED_LIMIT_INFORMATION = zeroed();
            limits.BasicLimitInformation.LimitFlags = JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE;
            if SetInformationJobObject(
                handle.as_raw_handle(),
                JobObjectExtendedLimitInformation,
                (&limits as *const JOBOBJECT_EXTENDED_LIMIT_INFORMATION).cast(),
                size_of::<JOBOBJECT_EXTENDED_LIMIT_INFORMATION>() as u32,
            ) == 0
                || AssignProcessToJobObject(handle.as_raw_handle(), process) == 0
            {
                return Err(io::Error::last_os_error());
            }
            Ok(Self(handle))
        }
    }

    pub(crate) fn stop(&self) -> bool {
        // SAFETY: the job handle remains open through the call.
        unsafe { TerminateJobObject(self.0.as_raw_handle(), 1) != 0 }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::{
        path::PathBuf,
        process::Stdio,
        thread,
        time::{Duration, Instant},
    };

    #[test]
    fn closing_job_stops_setup_process() {
        let cmd = PathBuf::from(std::env::var_os("SystemRoot").expect("Windows SystemRoot"))
            .join("System32")
            .join("cmd.exe");
        let mut child = crate::no_console::command(cmd)
            .args(["/d", "/c", "set /p input="])
            .stdin(Stdio::piped())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .spawn()
            .expect("spawn test worker");
        let job = match SetupJob::attach(child.as_raw_handle()) {
            Ok(job) => job,
            Err(err) => {
                let _ = child.kill();
                let _ = child.wait();
                panic!("attach test job: {err}");
            }
        };
        assert!(child.try_wait().unwrap().is_none());
        drop(job);
        let deadline = Instant::now() + Duration::from_secs(3);
        while child.try_wait().unwrap().is_none() {
            if Instant::now() >= deadline {
                let _ = child.kill();
                let _ = child.wait();
                panic!("job close did not stop test worker");
            }
            thread::sleep(Duration::from_millis(10));
        }
    }
}
