//! One program that stays open to look at the profile.
//!
//! Every read is checked before and after, and a program start costs more than
//! the look itself. This keeps the package's own program open and asks it
//! again each time. It answers with a fresh look by the same code. Whenever it
//! cannot, the caller starts a program for one look as before.
use super::PROBE_CAP;
use std::{
    fs::Metadata,
    io::{BufRead, BufReader, Read, Write},
    path::{Path, PathBuf},
    process::{Child, ChildStdin, Stdio},
    sync::{
        Mutex,
        atomic::{AtomicBool, Ordering},
        mpsc,
    },
    time::{Duration, Instant, SystemTime},
};

/// Which file the program was started from.
#[derive(Clone, Debug, PartialEq)]
struct File(PathBuf, u64, Option<SystemTime>);
fn file(path: &Path) -> Option<File> {
    let info: Metadata = path.symlink_metadata().ok()?;
    Some(File(path.to_owned(), info.len(), info.modified().ok()))
}

struct Watch {
    file: File,
    child: Child,
    ask: Option<ChildStdin>,
    answers: mpsc::Receiver<Vec<u8>>,
    #[cfg(windows)]
    _stop: Box<dyn FnOnce() + Send>,
}
impl Watch {
    fn start(file: File) -> Option<Self> {
        let mut command = rune_argv::no_console::command(&file.0);
        command.args(["rune-recovery", "--watch"]);
        command
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null());
        #[cfg(unix)]
        std::os::unix::process::CommandExt::process_group(&mut command, 0);
        #[cfg(test)]
        super::started::note(&command);
        let mut child = command.spawn().ok()?;
        #[cfg(windows)]
        let stop = match rune_argv::attach_job(&child) {
            Ok(stop) => Box::new(stop),
            Err(_) => {
                let _ = child.kill();
                let _ = child.wait();
                return None;
            }
        };
        let (ask, out) = (child.stdin.take(), child.stdout.take()?);
        let (send, answers) = mpsc::channel();
        std::thread::spawn(move || {
            let mut out = BufReader::new(out);
            loop {
                let mut line = Vec::new();
                let read = (&mut out)
                    .take(PROBE_CAP as u64 + 1)
                    .read_until(b'\n', &mut line);
                // An answer without its end is no answer.
                if read.is_err() || line.last() != Some(&b'\n') || send.send(line).is_err() {
                    return;
                }
            }
        });
        Some(Self {
            file,
            child,
            ask,
            answers,
            #[cfg(windows)]
            _stop: stop,
        })
    }

    fn look(&mut self, cancel: &AtomicBool, until: Instant) -> Option<Vec<u8>> {
        // Nothing may wait here that was not asked for now.
        if self.answers.try_recv().is_ok() {
            return None;
        }
        self.ask.as_mut()?.write_all(b"\n").ok()?;
        loop {
            match self.answers.recv_timeout(Duration::from_millis(10)) {
                Ok(line) => return Some(line),
                Err(mpsc::RecvTimeoutError::Disconnected) => return None,
                Err(mpsc::RecvTimeoutError::Timeout) => {}
            }
            if cancel.load(Ordering::Acquire) || Instant::now() >= until {
                return None;
            }
        }
    }
}
impl Drop for Watch {
    fn drop(&mut self) {
        // It ends with its input. One that hangs is stopped.
        self.ask.take();
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

#[derive(Default)]
struct Lane {
    open: Option<Watch>,
    /// A program that does not know this way of asking is not tried again.
    refused: Option<File>,
    closed: bool,
}
static LANE: Mutex<Lane> = Mutex::new(Lane {
    open: None,
    refused: None,
    closed: false,
});

/// A look at the profile by the open program. None says only that the caller
/// has to look another way.
pub(super) fn look(own: &Path, cancel: &AtomicBool) -> Option<Vec<u8>> {
    let now = file(own)?;
    let mut lane = LANE.lock().ok()?;
    if lane.closed || lane.refused.as_ref() == Some(&now) {
        return None;
    }
    if lane.open.as_ref().is_some_and(|w| w.file != now) {
        lane.open = None;
    }
    let fresh = lane.open.is_none();
    if fresh {
        lane.open = Watch::start(now.clone());
    }
    let until = Instant::now() + Duration::from_secs(5);
    let answer = lane.open.as_mut().and_then(|w| w.look(cancel, until));
    if answer.is_none() {
        lane.open = None;
        if fresh && !cancel.load(Ordering::Acquire) {
            lane.refused = Some(now);
        }
    }
    answer
}

/// The app is ending.
pub fn finish() {
    if let Ok(mut lane) = LANE.lock() {
        lane.closed = true;
        lane.open = None;
    }
}
