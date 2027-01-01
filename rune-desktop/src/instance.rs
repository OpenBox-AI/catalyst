//! One running copy of this app. A second launch brings the first forward.
//! The Catalyst app has its own lock, so both can run beside each other.
use crate::identity::APP_ID;
use std::{fs, path::Path, time::Duration};

const LOCK: &str = "running.lock";
/// Left by an app that is about to start itself again.
const AGAIN: &str = "relaunching";
/// How the Windows installer and earlier releases start the app again.
const FLAG: &str = "--automated-relaunch";
/// A note that is older than this belongs to a start that never came.
const RECENT: Duration = Duration::from_secs(120);

/// Notes that the next start is this app's own, not the developer's.
pub fn relaunching() {
    if let Some(folder) = crate::preferences::directory() {
        let _ = fs::write(folder.join(AGAIN), "");
    }
}
/// Whether this start follows an update. It answers once.
pub fn relaunched() -> bool {
    let noted = crate::preferences::directory().is_some_and(|folder| noted(&folder));
    noted || std::env::args_os().any(|arg| arg == FLAG)
}
fn noted(folder: &Path) -> bool {
    let note = folder.join(AGAIN);
    let written = note.symlink_metadata().and_then(|info| info.modified());
    let _ = fs::remove_file(note);
    written.is_ok_and(|at| at.elapsed().is_ok_and(|age| age < RECENT))
}

/// Held for as long as this copy runs. The system lets go of it when the
/// process ends, however it ends.
pub struct Held(#[allow(dead_code)] Option<fs::File>);

fn claim(folder: &Path) -> Option<Held> {
    let open = || {
        fs::create_dir_all(folder)?;
        fs::File::options()
            .create(true)
            .truncate(false)
            .write(true)
            .open(folder.join(LOCK))
    };
    let Ok(file) = open() else {
        // Nowhere to keep a lock is no sign of another copy.
        return Some(Held(None));
    };
    match file.try_lock() {
        Err(fs::TryLockError::WouldBlock) => None,
        _ => Some(Held(Some(file))),
    }
}

/// None when another copy already runs.
pub fn only() -> Option<Held> {
    if !rune::single_instance(APP_ID) {
        return None;
    }
    // On a Mac the call above always says yes to a bundled app, and
    // `open -n` can still start a second copy.
    match crate::preferences::directory() {
        Some(folder) => claim(&folder),
        None => Some(Held(None)),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn a_second_copy_is_refused_until_the_first_has_ended() {
        let folder = tempfile::tempdir().unwrap();
        let own = folder.path().join("state");
        let first = claim(&own).expect("nothing runs yet");
        assert!(claim(&own).is_none());
        drop(first);
        assert!(claim(&own).is_some());
    }

    #[test]
    fn a_start_after_an_update_is_told_apart_once() {
        let folder = tempfile::tempdir().unwrap();
        assert!(!noted(folder.path()));
        fs::write(folder.path().join(AGAIN), "").unwrap();
        assert!(noted(folder.path()));
        assert!(!noted(folder.path()));
        // An old note is from a start that never came.
        let old = fs::File::create(folder.path().join(AGAIN)).unwrap();
        let then = std::time::SystemTime::now() - RECENT * 2;
        old.set_modified(then).unwrap();
        assert!(!noted(folder.path()));
    }
}
