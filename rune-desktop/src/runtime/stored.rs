//! Documents the CLI keeps ready in its store, read without starting it.
//!
//! The shipping reader does the work: it opens the store read-only, checks
//! its contract and gives up after 50 ms. Whatever it cannot answer, the CLI
//! does. This adds only what the window decides: who may read, and that a
//! document is not older than a change this window made.
use rune_owner::{StoreRead, StoreReader};
use serde_json::Value;
use std::{
    sync::{
        OnceLock,
        atomic::{AtomicBool, AtomicU64, Ordering},
        mpsc,
    },
    time::{Duration, Instant, SystemTime},
};

/// When this window's latest change ended, until the store has seen it.
static CHANGED: AtomicU64 = AtomicU64::new(0);

/// A document, and whether nothing is keeping the store current.
pub struct Stored {
    pub values: Vec<Value>,
    pub old: bool,
}

/// Whether the store could hold the answer, so it is worth asking first.
pub fn kept(args: &[String], input: Option<&str>) -> bool {
    rune_owner::cached_read(args, input).is_some()
}

pub fn read(args: &[String], input: Option<&str>) -> Option<Stored> {
    // The same evidence that lets a program run lets its store be read.
    super::granted().ok()?;
    super::validate(args, input).ok()?;
    static READER: OnceLock<StoreReader> = OnceLock::new();
    let reader = READER.get_or_init(StoreReader::for_home);
    let answer = reader.read(args, input, SystemTime::now());
    // Windows cannot replace a file that is open, as a restore does.
    if cfg!(windows) {
        reader.close_connection();
    }
    accept(answer, args, &CHANGED)
}

/// The list of chats before the one being prepared, marked as such. It is for
/// showing while the present one is read, and never after a change made here.
pub fn last_known(args: &[String]) -> Option<Value> {
    super::granted().ok()?;
    super::validate(args, None).ok()?;
    if CHANGED.load(Ordering::Acquire) != 0 {
        return None;
    }
    let body = rune_owner::last_list(&rune_owner::home_store()?, args, SystemTime::now())?;
    let mut values = super::decode(body.as_bytes(), false).ok()?;
    let mut list = values.pop().filter(|_| values.is_empty())?;
    list[LAST_KNOWN] = true.into();
    Some(list)
}
/// Set on a list that is shown until the present one was read.
pub const LAST_KNOWN: &str = "last_known";

/// How often the store is asked again while a command works on the answer.
const AGAIN: Duration = Duration::from_millis(250);

/// The store's document, or else the command's. While the service prepares a
/// new document the store has none, and a long list then takes the command
/// many seconds. Whichever of the two is ready first answers.
pub fn first(
    stored: impl Fn() -> Option<Stored>,
    command: impl FnOnce(&AtomicBool) -> Result<Vec<Value>, String> + Send,
    cancel: &AtomicBool,
) -> Result<Stored, String> {
    if let Some(ready) = stored() {
        return Ok(ready);
    }
    let stop = AtomicBool::new(false);
    std::thread::scope(|threads| {
        let (done, answer) = mpsc::channel();
        let halt = &stop;
        threads.spawn(move || {
            let _ = done.send(command(halt));
        });
        let mut asked = Instant::now();
        loop {
            match answer.recv_timeout(Duration::from_millis(10)) {
                Ok(values) => return values.map(|values| Stored { values, old: false }),
                Err(mpsc::RecvTimeoutError::Disconnected) => return Err("worker_stopped".into()),
                Err(mpsc::RecvTimeoutError::Timeout) => {}
            }
            if cancel.load(Ordering::Acquire) {
                stop.store(true, Ordering::Release);
                return Err("cancelled".into());
            }
            if asked.elapsed() >= AGAIN {
                if let Some(ready) = stored() {
                    stop.store(true, Ordering::Release);
                    return Ok(ready);
                }
                asked = Instant::now();
            }
        }
    })
}

fn accept(answer: StoreRead, args: &[String], last: &AtomicU64) -> Option<Stored> {
    let StoreRead::Document {
        body,
        heartbeat_at_ms,
        heartbeat_old,
    } = answer
    else {
        return None;
    };
    let changed = last.load(Ordering::Acquire);
    if changed != 0 {
        if heartbeat_at_ms <= changed {
            return None;
        }
        // A change that ended meanwhile keeps its own time.
        let _ = last.compare_exchange(changed, 0, Ordering::AcqRel, Ordering::Acquire);
    }
    let single = args.first().is_some_and(|verb| super::single(verb));
    let values = super::decode(body.as_bytes(), single).ok()?;
    Some(Stored {
        values,
        old: heartbeat_old,
    })
}

/// Counts the changes made here, so a read knows which it could see.
static CHANGES: AtomicU64 = AtomicU64::new(0);
pub fn changes() -> u64 {
    CHANGES.load(Ordering::Acquire)
}

/// A change ended. The store is not asked again until it was written since.
pub fn changed() {
    let now = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH);
    let now = now.map_or(0, |d| d.as_millis() as u64);
    CHANGED.fetch_max(now, Ordering::AcqRel);
    CHANGES.fetch_add(1, Ordering::AcqRel);
}

#[cfg(test)]
mod tests {
    use super::*;

    fn words(line: &str) -> Vec<String> {
        line.split(' ').map(str::to_owned).collect()
    }
    fn document(heartbeat_at_ms: u64) -> StoreRead {
        StoreRead::Document {
            body: "{\"schema_version\":1,\"sessions\":[]}\n".into(),
            heartbeat_at_ms,
            heartbeat_old: false,
        }
    }

    #[test]
    fn a_document_older_than_the_last_change_goes_to_the_command_line() {
        let list = words("session list");
        let last = AtomicU64::new(0);
        assert_eq!(accept(document(5), &list, &last).unwrap().values.len(), 1);
        last.store(1_000, Ordering::Release);
        assert!(accept(document(1_000), &list, &last).is_none());
        assert!(accept(document(1_001), &list, &last).is_some());
        assert_eq!(last.load(Ordering::Acquire), 0);
        // A change this window makes moves that time to now.
        changed();
        assert!(CHANGED.load(Ordering::Acquire) > 1_001);
        CHANGED.store(0, Ordering::Release);
    }

    #[test]
    fn a_long_command_ends_as_soon_as_the_store_has_the_answer() {
        let ready = |old| Stored {
            values: vec![Value::Null],
            old,
        };
        let never = |_: &AtomicBool| panic!("the store had it");
        assert!(
            first(|| Some(ready(true)), never, &AtomicBool::new(false))
                .unwrap()
                .old
        );
        // It becomes ready while the command works, which is then stopped.
        let asked = std::cell::Cell::new(0);
        let later = || {
            asked.set(asked.get() + 1);
            (asked.get() > 2).then(|| ready(false))
        };
        let long = |stop: &AtomicBool| {
            while !stop.load(Ordering::Acquire) {
                std::thread::sleep(Duration::from_millis(1));
            }
            Err("cancelled".to_owned())
        };
        assert_eq!(
            first(later, long, &AtomicBool::new(false))
                .unwrap()
                .values
                .len(),
            1
        );
        // A quick command is not kept waiting for the store.
        let quick = |_: &AtomicBool| Ok(vec![Value::Null, Value::Null]);
        let began = Instant::now();
        assert_eq!(
            first(|| None, quick, &AtomicBool::new(false))
                .unwrap()
                .values
                .len(),
            2
        );
        assert!(began.elapsed() < AGAIN);
        // Leaving the page ends both.
        assert_eq!(
            first(|| None, long, &AtomicBool::new(true)).err().unwrap(),
            "cancelled"
        );
    }

    #[test]
    fn only_what_the_store_keeps_is_asked_there() {
        for args in [
            "session list",
            "session list --all",
            "session list --state on-track",
        ] {
            assert!(kept(&words(args), None), "{args}");
        }
        assert!(kept(&words("finops summary --query-stdin"), Some("{}")));
        for args in [
            "status --summary",
            "session peers",
            "session list --workspace-view chats",
        ] {
            assert!(!kept(&words(args), None), "{args}");
        }
    }

    #[test]
    fn nothing_is_read_before_the_setup_was_checked() {
        super::super::guest::withdraw();
        assert!(read(&words("session list"), None).is_none());
    }
}
