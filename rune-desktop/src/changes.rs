//! What a control does when it changes something: submit it, stay busy until
//! the CLI answers, then show the result or why nothing changed.
//!
//! Every change needs the profile to be ready and no recovery to be pending.
//! The worker checks that again just before it runs the command.
use crate::{
    Desktop, data,
    runtime::{
        self, Failure,
        changes::{Change, Quit, Stop},
    },
    startup::Route,
};
use serde_json::Value;
use std::{
    collections::{HashMap, HashSet},
    sync::{
        Arc,
        atomic::{AtomicBool, AtomicUsize, Ordering},
        mpsc,
    },
    thread::JoinHandle,
    time::{Duration, Instant},
};

pub(crate) type Answer = Result<Value, Failure>;
type Done = Box<dyn FnOnce(&mut Desktop, Answer) + Send>;

/// How long quitting waits for a change that is still running.
const QUIT_GRACE: Duration = Duration::from_secs(60);

struct Job {
    change: Change,
    stop: Arc<Stop>,
    reply: Box<dyn FnOnce(Result<Answer, Route>) + Send>,
}

fn perform(job: Job) {
    let checked = match runtime::probe(&AtomicBool::new(false)) {
        Ok(probe) if probe.permits(Route::Ready) => Ok(probe.standing),
        Ok(probe) => Err(probe.hold().unwrap_or(Route::Unknown)),
        Err(_) => Err(Route::Unknown),
    };
    (job.reply)(checked.map(|standing| runtime::changes::run(&job.change, &job.stop, standing)));
}

/// Runs submitted changes in order on its own thread.
struct Port {
    jobs: mpsc::Sender<Job>,
    handle: rune::AppHandle<Desktop>,
    quit: Arc<Quit>,
    /// Checks of one rule, which run beside the ordered changes.
    beside: Arc<AtomicUsize>,
}

/// The app's side of the worker, kept until the process ends.
pub(crate) struct Worker {
    thread: JoinHandle<()>,
    quit: Arc<Quit>,
    beside: Arc<AtomicUsize>,
}

impl Worker {
    /// Call after the window loop ended. No new change starts from here on.
    pub(crate) fn finish(self) {
        let idle = || self.thread.is_finished() && self.beside.load(Ordering::Acquire) == 0;
        let wait = || {
            let deadline = Instant::now() + QUIT_GRACE;
            while !idle() && Instant::now() < deadline {
                std::thread::sleep(Duration::from_millis(20));
            }
        };
        self.quit.closing.store(true, Ordering::Release);
        wait();
        self.quit.terminate.store(true, Ordering::Release);
        wait();
    }
}

/// The CLI calls the app OpenBox. The app's own words say Catalyst, except in
/// a path, a longer name, or the name of the organization's platform.
pub(crate) fn in_app_words(message: &str) -> String {
    const NAME: &str = "OpenBox";
    const KEEP: [&str; 8] = [
        " platform",
        " organisation",
        " organization",
        " account",
        " administrator",
        " team",
        " sign-in",
        " Team",
    ];
    let part = |c: char| c.is_ascii_alphanumeric() || "_/.-".contains(c);
    let mut out = String::with_capacity(message.len());
    let mut rest = message;
    while let Some(at) = rest.find(NAME) {
        let after = &rest[at + NAME.len()..];
        out.push_str(&rest[..at]);
        let joined = out.chars().next_back().is_some_and(part) || after.starts_with(part);
        let kept = joined || KEEP.iter().any(|word| after.starts_with(word));
        out.push_str(if kept { NAME } else { "Catalyst" });
        rest = after;
    }
    out + rest
}

#[derive(Default)]
pub(crate) struct Changes {
    port: Option<Port>,
    /// A change made for a profile that has since closed is not reported.
    epoch: u64,
    pending: HashSet<String>,
    errors: HashMap<String, Failure>,
    running: HashMap<String, Arc<Stop>>,
    /// The latest lines a running or finished command said about its progress.
    progress: HashMap<String, Vec<Value>>,
    #[cfg(test)]
    pub(crate) script: Option<Script>,
}

/// Tests answer changes themselves, so a pending state can be looked at.
#[cfg(test)]
#[derive(Default)]
pub(crate) struct Script {
    pub(crate) sent: Vec<Change>,
    waiting: std::collections::VecDeque<Done>,
    pub(crate) looked: Vec<Vec<data::Query>>,
    looking: std::collections::VecDeque<Seen>,
}
#[cfg(test)]
type Seen = Box<dyn FnOnce(&mut Desktop, Vec<Option<Value>>) + Send>;

pub(crate) fn start(handle: rune::AppHandle<Desktop>) -> (Changes, Worker) {
    let (jobs, queue) = mpsc::channel::<Job>();
    let quit = Arc::new(Quit::default());
    let beside = Arc::new(AtomicUsize::new(0));
    let closed = quit.clone();
    let thread = std::thread::spawn(move || {
        while !closed.closing.load(Ordering::Acquire) {
            match queue.recv_timeout(Duration::from_millis(100)) {
                Ok(job) => perform(job),
                Err(mpsc::RecvTimeoutError::Timeout) => {}
                Err(mpsc::RecvTimeoutError::Disconnected) => break,
            }
        }
    });
    let port = Port {
        jobs,
        handle,
        quit: quit.clone(),
        beside: beside.clone(),
    };
    (
        Changes {
            port: Some(port),
            ..Default::default()
        },
        Worker {
            thread,
            quit,
            beside,
        },
    )
}

impl Changes {
    pub(crate) fn busy(&self, key: &str) -> bool {
        self.pending.contains(key)
    }
    pub(crate) fn error(&self, key: &str) -> Option<&Failure> {
        self.errors.get(key)
    }
    pub(crate) fn progress(&self, key: &str) -> &[Value] {
        self.progress.get(key).map_or(&[], Vec::as_slice)
    }
    pub(crate) fn heard(&mut self, key: &str, event: Value) {
        const KEPT: usize = 200;
        let lines = self.progress.entry(key.to_owned()).or_default();
        if lines.len() == KEPT {
            lines.remove(0);
        }
        lines.push(event);
    }
    /// Whether the developer asked a running command to stop.
    pub(crate) fn stopping(&self, key: &str) -> bool {
        let stop = self.running.get(key);
        stop.is_some_and(|stop| stop.cancelled.load(Ordering::Acquire))
    }
    /// The command answered, but not with what this control can trust.
    pub(crate) fn distrust(&mut self, key: &str, message: &str) {
        self.errors
            .insert(key.to_owned(), Failure::new("unexpected_reply", message));
    }
    /// The screen that asked is gone, and so is where its error would show.
    pub(crate) fn leave(&mut self) {
        self.errors.clear();
    }
    pub(crate) fn close(&mut self) {
        self.leave();
        for stop in self.running.values() {
            stop.cancelled.store(true, Ordering::Release);
        }
        self.epoch += 1;
        self.pending.clear();
        self.running.clear();
    }
    /// Stops a rule check. A change that has started always finishes.
    pub(crate) fn cancel(&mut self, key: &str) {
        if let Some(stop) = self.running.get(key) {
            stop.cancelled.store(true, Ordering::Release);
        }
    }
}

impl Desktop {
    /// Why a control that belongs to the owner of the setup is off here.
    pub(crate) fn why_off(&self, otherwise: &'static str) -> &'static str {
        if self.guest {
            runtime::guest::OWNER_ONLY
        } else {
            otherwise
        }
    }

    /// Whether this window may change the machine it shows.
    pub(crate) fn can_change(&self) -> bool {
        #[cfg(test)]
        if self.changes.script.is_some() {
            return self.scope == Route::Ready;
        }
        self.changes.port.is_some() && self.scope == Route::Ready
    }

    /// Submits one change. `key` names the control: it is busy until the
    /// answer arrives, and a failure stays with it until the next attempt.
    pub(crate) fn change(
        &mut self,
        key: impl Into<String>,
        args: &[&str],
        input: Option<Value>,
        done: impl FnOnce(&mut Desktop, Answer) + Send + 'static,
    ) {
        let key = key.into();
        if !self.can_change() || self.changes.busy(&key) {
            return;
        }
        self.changes.errors.remove(&key);
        let args: Vec<String> = args.iter().map(|arg| (*arg).to_owned()).collect();
        let checked = if self.guest && runtime::guest::owner_only(&args) {
            Err(runtime::guest::refused())
        } else {
            runtime::changes::validate(&args, input.as_ref())
        };
        let change = match checked {
            Ok(change) => change,
            Err(failure) => {
                self.changes.errors.insert(key, failure.clone());
                done(self, Err(failure));
                return;
            }
        };
        // Saving a checked rule keeps what its check said.
        if change.cancellable {
            self.changes.progress.remove(&key);
        }
        self.changes.pending.insert(key.clone());
        let name = key.clone();
        let epoch = self.changes.epoch;
        let settle = move |s: &mut Desktop, answer: Answer| {
            if s.changes.epoch != epoch {
                return;
            }
            s.changes.pending.remove(&key);
            s.changes.running.remove(&key);
            if let Err(failure) = &answer
                && failure.code != "cancelled"
            {
                s.changes.errors.insert(key, failure.clone());
            }
            done(s, answer);
        };
        #[cfg(test)]
        if let Some(script) = &mut self.changes.script {
            script.sent.push(change);
            script.waiting.push_back(Box::new(settle));
            return;
        }
        self.dispatch(name, change, Box::new(settle));
    }

    fn dispatch(&mut self, key: String, change: Change, settle: Done) {
        let port = self.changes.port.as_ref().expect("checked by can_change");
        let handle = port.handle.clone();
        let ordered = change.ordered;
        let beside = port.beside.clone();
        let (teller, name) = (handle.clone(), key.clone());
        let epoch = self.changes.epoch;
        let progress = move |event| {
            let name = name.clone();
            teller.update(move |s, _| {
                if s.changes.epoch == epoch && s.changes.busy(&name) {
                    s.changes.heard(&name, event)
                }
            });
        };
        let stop = Arc::new(Stop {
            quit: port.quit.clone(),
            progress: change.cancellable.then(|| Box::new(progress) as _),
            ..Default::default()
        });
        if change.cancellable {
            self.changes.running.insert(key, stop.clone());
        }
        let job = Job {
            change,
            stop,
            reply: Box::new(move |outcome| {
                handle.update(move |s, _| match outcome {
                    Ok(answer) => settle(s, answer),
                    Err(route) => {
                        settle(
                            s,
                            Err(Failure::new(
                                "setup_required",
                                "Catalyst needs to finish something else first. Nothing was changed.",
                            )),
                        );
                        s.block_profile(s.generation, route);
                    }
                });
            }),
        };
        if ordered {
            let _ = port.jobs.send(job);
        } else {
            beside.fetch_add(1, Ordering::AcqRel);
            std::thread::spawn(move || {
                perform(job);
                beside.fetch_sub(1, Ordering::AcqRel);
            });
        }
    }

    /// Reads a few documents beside the page, each on its own: one that fails
    /// or does not fit is missing, and the others still arrive.
    pub(crate) fn look(
        &mut self,
        queries: Vec<data::Query>,
        done: impl FnOnce(&mut Desktop, Vec<Option<Value>>) + Send + 'static,
    ) {
        if !self.can_change() {
            return;
        }
        let epoch = self.changes.epoch;
        let settle = move |s: &mut Desktop, docs| {
            if s.changes.epoch == epoch {
                done(s, docs)
            }
        };
        #[cfg(test)]
        if let Some(script) = &mut self.changes.script {
            script.looked.push(queries);
            script.looking.push_back(Box::new(settle));
            return;
        }
        let port = self.changes.port.as_ref().expect("checked by can_change");
        let handle = port.handle.clone();
        std::thread::spawn(move || {
            let cancel = AtomicBool::new(false);
            let permitted = runtime::probe(&cancel).is_ok_and(|p| p.permits(Route::Ready));
            let read = |q: &data::Query| {
                let values = match q.input.as_deref() {
                    Some(input) => runtime::read_query(&q.args, input, &cancel),
                    None => runtime::read(&q.args, &cancel),
                };
                match values.ok()?.as_slice() {
                    [doc] if data::valid(q.name, doc) => Some(doc.clone()),
                    _ => None,
                }
            };
            let docs = queries
                .iter()
                .map(|q| if permitted { read(q) } else { None })
                .collect();
            handle.update(move |s, _| settle(s, docs));
        });
    }

    #[cfg(test)]
    pub(crate) fn seen(&mut self, docs: Vec<Option<Value>>) {
        let done = self
            .changes
            .script
            .as_mut()
            .and_then(|script| script.looking.pop_front())
            .expect("nothing is being read");
        done(self, docs);
    }

    #[cfg(test)]
    pub(crate) fn answer(&mut self, answer: Answer) {
        let done = self
            .changes
            .script
            .as_mut()
            .and_then(|script| script.waiting.pop_front())
            .expect("no change is waiting for an answer");
        done(self, answer);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn ready() -> Desktop {
        let mut s = Desktop::default();
        s.scope = Route::Ready;
        s.changes.script = Some(Script::default());
        s
    }
    const PIN: &[&str] = &["resources", "pin", "srv:1"];

    #[test]
    fn a_control_is_busy_until_the_answer_and_cannot_be_pressed_twice() {
        let mut s = ready();
        s.change("pin", PIN, None, |s, answer| {
            s.help = answer.is_ok();
        });
        s.change("pin", PIN, None, |_, _| panic!("sent twice"));
        assert!(s.changes.busy("pin"));
        assert_eq!(s.changes.script.as_ref().unwrap().sent.len(), 1);
        s.answer(Ok(json!({"ok":true})));
        assert!(!s.changes.busy("pin") && s.help);
    }

    #[test]
    fn a_failure_stays_with_its_control_until_the_next_attempt() {
        let mut s = ready();
        s.change("pin", PIN, None, |_, _| {});
        s.answer(Err(Failure::new("not_confirmed", "Nothing was changed")));
        assert_eq!(
            s.changes.error("pin").unwrap().text(),
            "Nothing was changed"
        );
        assert!(s.changes.error("other").is_none());
        s.change("pin", PIN, None, |_, _| {});
        assert!(s.changes.error("pin").is_none());
        s.answer(Err(Failure::new("cancelled", "Canceled")));
        assert!(s.changes.error("pin").is_none(), "a cancel is not an error");
    }

    #[test]
    fn nothing_is_sent_before_setup_during_recovery_or_from_restored_history() {
        for scope in [
            Route::Unknown,
            Route::Setup,
            Route::Restored,
            Route::BackupRecovery,
            Route::SetupRecovery,
            Route::Uninstall,
        ] {
            let mut s = ready();
            s.scope = scope;
            s.change("pin", PIN, None, move |_, _| panic!("ran in {scope:?}"));
            assert!(s.changes.script.as_ref().unwrap().sent.is_empty());
        }
    }

    #[test]
    fn a_recovery_hold_drops_the_answer_of_an_earlier_change() {
        let mut s = ready();
        s.change("pin", PIN, None, |_, _| {
            panic!("reported to a closed profile")
        });
        s.block_profile(s.generation, Route::SetupRecovery);
        assert!(!s.changes.busy("pin"));
        s.answer(Ok(json!({"ok":true})));
    }

    #[test]
    fn messages_name_the_app_and_leave_paths_and_the_platform_alone() {
        for (said, shown) in [
            ("OpenBox kept it", "Catalyst kept it"),
            ("report OpenBox finding", "report Catalyst finding"),
            ("your OpenBox account", "your OpenBox account"),
            ("/Library/OpenBox/bin", "/Library/OpenBox/bin"),
            ("ends with OpenBox.", "ends with OpenBox."),
        ] {
            assert_eq!(in_app_words(said), shown);
        }
    }

    #[test]
    fn a_refused_command_reports_at_once_and_starts_nothing() {
        let mut s = ready();
        s.change("bad", &["uninstall", "--purge-home"], None, |s, answer| {
            s.help = answer.is_err();
        });
        assert!(s.help && !s.changes.busy("bad"));
        assert!(s.changes.script.as_ref().unwrap().sent.is_empty());
        assert_eq!(s.changes.error("bad").unwrap().code, "invalid_request");
    }
}
