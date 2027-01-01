//! One long list at a time, whoever asks for it.
//!
//! The command that prints all chats can take many seconds. A page that asks
//! for the list joins a read of it that is under way, and leaving the page
//! does not end that read: the next page needs the same answer.
use serde_json::Value;
use std::{
    sync::{
        Arc, Mutex,
        atomic::{AtomicBool, Ordering},
    },
    time::{Duration, Instant},
};

type Answer = Result<Vec<Value>, String>;

struct Flight {
    question: (Vec<String>, Option<String>),
    /// Which of the changes made here the read already saw.
    since: u64,
    cancel: AtomicBool,
    answer: Mutex<Option<Answer>>,
}

/// The app is ending, so nothing starts any more.
static CLOSED: AtomicBool = AtomicBool::new(false);
static UNDER_WAY: Mutex<Vec<Arc<Flight>>> = Mutex::new(Vec::new());

/// The answer of `read`, or of the same read that has already begun.
pub fn shared(
    args: &[String],
    input: Option<&str>,
    cancel: &AtomicBool,
    read: impl Fn(&AtomicBool) -> Answer + Clone + Send + 'static,
) -> Answer {
    loop {
        let answer = join(args, input, cancel, read.clone());
        // One that was ended for another reader, as after a change, says
        // nothing about this one, which still waits.
        let ended = answer.as_ref().is_err_and(|e| e == "cancelled");
        if !ended || cancel.load(Ordering::Acquire) || CLOSED.load(Ordering::Acquire) {
            return answer;
        }
    }
}

fn join(
    args: &[String],
    input: Option<&str>,
    cancel: &AtomicBool,
    read: impl FnOnce(&AtomicBool) -> Answer + Send + 'static,
) -> Answer {
    let question = (args.to_vec(), input.map(str::to_owned));
    let since = super::stored::changes();
    let flight = {
        let mut all = UNDER_WAY.lock().unwrap();
        let same = |f: &&Arc<Flight>| {
            f.question == question && f.since == since && !f.cancel.load(Ordering::Acquire)
        };
        if let Some(flight) = all.iter().find(same) {
            flight.clone()
        } else {
            // One from before a change would only be read again.
            for old in all.iter().filter(|f| f.question == question) {
                old.cancel.store(true, Ordering::Release);
            }
            let flight = Arc::new(Flight {
                question,
                since,
                cancel: AtomicBool::new(false),
                answer: Mutex::new(None),
            });
            all.push(flight.clone());
            let own = flight.clone();
            std::thread::spawn(move || {
                let run = std::panic::AssertUnwindSafe(|| read(&own.cancel));
                let answer = std::panic::catch_unwind(run);
                *own.answer.lock().unwrap() =
                    Some(answer.unwrap_or_else(|_| Err("worker_stopped".into())));
                UNDER_WAY.lock().unwrap().retain(|f| !Arc::ptr_eq(f, &own));
            });
            flight
        }
    };
    loop {
        if let Some(answer) = flight.answer.lock().unwrap().as_ref() {
            return answer.clone();
        }
        if cancel.load(Ordering::Acquire) {
            return Err("cancelled".into());
        }
        std::thread::sleep(Duration::from_millis(5));
    }
}

/// Ends every read. The data may not be touched any more.
pub fn abandon() {
    for flight in UNDER_WAY.lock().unwrap().iter() {
        flight.cancel.store(true, Ordering::Release);
    }
}
/// The same, and waits until the programs are gone.
pub fn finish() {
    CLOSED.store(true, Ordering::Release);
    abandon();
    let until = Instant::now() + Duration::from_secs(5);
    while !UNDER_WAY.lock().unwrap().is_empty() && Instant::now() < until {
        std::thread::sleep(Duration::from_millis(5));
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::{atomic::AtomicUsize, mpsc};

    #[test]
    fn a_read_outlives_the_page_that_began_it() {
        static STARTED: AtomicUsize = AtomicUsize::new(0);
        let args = vec!["one long list".to_owned()];
        let (release, held) = mpsc::channel::<()>();
        let held = Arc::new(Mutex::new(held));
        let gone = AtomicBool::new(true);
        let first = shared(&args, None, &gone, move |_| {
            STARTED.fetch_add(1, Ordering::AcqRel);
            held.lock().unwrap().recv().unwrap();
            Ok(vec![Value::from(1)])
        });
        assert_eq!(first.unwrap_err(), "cancelled");
        release.send(()).unwrap();
        // The next page gets that answer, or reads for itself once it ended.
        let next = shared(&args, None, &AtomicBool::new(false), |_| {
            STARTED.fetch_add(1, Ordering::AcqRel);
            Ok(vec![Value::from(1)])
        });
        assert_eq!(next.unwrap(), [Value::from(1)]);
        assert!(STARTED.load(Ordering::Acquire) <= 2);
    }

    #[test]
    fn a_page_still_waiting_gets_the_answer_after_a_change() {
        let args = vec!["overtaken list".to_owned()];
        // It ends only when it is told to, but the read after a change answers.
        let slow = |cancel: &AtomicBool| {
            if super::super::stored::changes() > 0 && cancel.load(Ordering::Acquire) {
                return Err("cancelled".to_owned());
            }
            let until = Instant::now() + Duration::from_millis(400);
            while Instant::now() < until {
                if cancel.load(Ordering::Acquire) {
                    return Err("cancelled".to_owned());
                }
                std::thread::sleep(Duration::from_millis(2));
            }
            Ok(vec![Value::Null])
        };
        std::thread::scope(|threads| {
            let first = threads.spawn(|| shared(&args, None, &AtomicBool::new(false), slow));
            std::thread::sleep(Duration::from_millis(50));
            super::super::stored::changed();
            assert!(shared(&args, None, &AtomicBool::new(false), slow).is_ok());
            assert!(first.join().unwrap().is_ok());
        });
    }

    #[test]
    fn two_that_ask_the_same_share_one_read() {
        let started = Arc::new(AtomicUsize::new(0));
        let args = vec!["shared list".to_owned()];
        std::thread::scope(|threads| {
            for _ in 0..4 {
                let (args, started) = (&args, started.clone());
                threads.spawn(move || {
                    let read = move |_: &AtomicBool| {
                        started.fetch_add(1, Ordering::AcqRel);
                        std::thread::sleep(Duration::from_millis(300));
                        Ok(vec![Value::Null])
                    };
                    shared(args, None, &AtomicBool::new(false), read).unwrap();
                });
            }
        });
        assert_eq!(started.load(Ordering::Acquire), 1);
    }
}
