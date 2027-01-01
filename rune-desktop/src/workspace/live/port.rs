//! Carries the chats' requests to their host and brings each answer back to
//! the window. The host owns every agent process; the window only asks.
use crate::{Desktop, runtime, startup::Route};
use rune_workspace_host::{Installation, Workspace};
use serde_json::{Value, json};
use std::{
    collections::HashMap,
    path::PathBuf,
    sync::{
        Arc, Mutex,
        atomic::{AtomicBool, Ordering},
        mpsc::{Receiver, Sender, channel},
    },
};

type Then = Box<dyn FnOnce(&mut Desktop, &Value) + Send>;
type Wake = Arc<dyn Fn() + Send + Sync>;

pub(super) enum Answer {
    /// For the chat store, under the ticket it gave.
    Chat(String, Value),
    /// For whoever asked with [`Port::ask`].
    Asked(String, Value),
    Support(String, Option<Value>),
}

pub(crate) struct Port {
    host: Arc<Mutex<Option<Workspace>>>,
    /// The window shows a profile whose setup is complete.
    ready: Arc<AtomicBool>,
    answers: Receiver<Answer>,
    answer: Sender<Answer>,
    wake: Wake,
    asked: HashMap<String, Then>,
}

/// Ends every agent once the window loop is over.
#[derive(Clone)]
pub(crate) struct Closer(Arc<Mutex<Option<Workspace>>>);
impl Closer {
    /// Whether an update may replace the app now.
    pub(crate) fn may_update(&self) -> Result<(), String> {
        let host = self
            .0
            .lock()
            .map_err(|_| "Restart Catalyst and try again.")?;
        host.as_ref().map_or(Ok(()), Workspace::may_update)
    }
    pub(crate) fn close(self) {
        let host = self.0.lock().ok().and_then(|mut host| host.take());
        if let Some(host) = host {
            host.close()
        }
    }
}

pub(super) fn id() -> String {
    // The host accepts only UUIDs, and tells a repeated request by it.
    rune_workspace_host::request_id()
}

/// Starts the chats' host once it is known whose CLI it uses.
pub(crate) struct Hosting {
    handle: rune::AppHandle<Desktop>,
    host: Arc<Mutex<Option<Workspace>>>,
}
impl Hosting {
    pub(crate) fn new(handle: rune::AppHandle<Desktop>) -> Self {
        Self {
            handle,
            host: Default::default(),
        }
    }
    pub(crate) fn closer(&self) -> Closer {
        Closer(self.host.clone())
    }
    /// None where there is no CLI to run the chats with.
    pub(super) fn start(&self) -> Option<Port> {
        runtime::granted().ok()?;
        let home = std::env::var_os(if cfg!(windows) { "USERPROFILE" } else { "HOME" })?;
        let stable = PathBuf::from(home)
            .join(".local/bin")
            .join(format!("openbox{}", std::env::consts::EXE_SUFFIX));
        let ready = Arc::new(AtomicBool::new(false));
        let gate = ready.clone();
        let host = Workspace::new(Installation {
            // Never a fixed program: what may run can change while a chat is
            // open, and then nothing runs in its place.
            cli: Arc::new(|| runtime::granted().ok().map(|grant| grant.program)),
            stable,
            // The profile itself is asked each time: setup, removal or a
            // restore can start in another window while a chat is open here.
            ready: Arc::new(move || {
                gate.load(Ordering::Acquire)
                    && runtime::probe(&AtomicBool::new(false))
                        .is_ok_and(|p| p.permits(Route::Ready))
            }),
        })
        .ok()?;
        let handle = self.handle.clone();
        let wake: Wake = Arc::new(move || {
            handle.update(|s, tx| {
                super::receive(s, tx);
            })
        });
        *self.host.lock().ok()? = Some(host);
        Some(Port::with(self.host.clone(), ready, wake))
    }
}

impl Port {
    #[cfg(test)]
    pub(super) fn new(host: Workspace, ready: Arc<AtomicBool>, wake: Wake) -> Self {
        Self::with(Arc::new(Mutex::new(Some(host))), ready, wake)
    }
    fn with(host: Arc<Mutex<Option<Workspace>>>, ready: Arc<AtomicBool>, wake: Wake) -> Self {
        let (answer, answers) = channel();
        Self {
            host,
            ready,
            answers,
            answer,
            wake,
            asked: HashMap::new(),
        }
    }
    #[cfg(test)]
    pub(super) fn closer(&self) -> Closer {
        Closer(self.host.clone())
    }

    pub(super) fn allow(&self, ready: bool) {
        self.ready.store(ready, Ordering::Release)
    }

    fn call(
        &self,
        request: Value,
        folder: Option<PathBuf>,
        answer: impl FnOnce(Value) -> Answer + Send + 'static,
    ) {
        let (tx, wake) = (self.answer.clone(), self.wake.clone());
        let host = self.host.lock().ok();
        if let Some(host) = host.as_ref().and_then(|host| host.as_ref()) {
            host.call(request, folder, move |reply| {
                if tx.send(answer(reply)).is_ok() {
                    wake()
                }
            });
        }
    }
    pub(super) fn chat(&self, ticket: String, request: Value) {
        self.call(request, None, |reply| Answer::Chat(ticket, reply))
    }
    /// A request outside any chat's own order: inspecting, starting, reading a
    /// file or a review. `then` hears the reply unless the window moved on.
    pub(super) fn ask(
        &mut self,
        mut request: Value,
        folder: Option<PathBuf>,
        then: impl FnOnce(&mut Desktop, &Value) + Send + 'static,
    ) {
        let id = id();
        request["version"] = json!(1);
        request["id"] = json!(id);
        self.asked.insert(id.clone(), Box::new(then));
        self.call(request, folder, |reply| Answer::Asked(id, reply))
    }
    pub(super) fn support(&self, provider: &str) {
        let (tx, wake, name) = (self.answer.clone(), self.wake.clone(), provider.to_owned());
        let host = self.host.lock().ok();
        if let Some(host) = host.as_ref().and_then(|host| host.as_ref()) {
            host.support(provider.to_owned(), move |doc| {
                if tx.send(Answer::Support(name, doc)).is_ok() {
                    wake()
                }
            });
        }
    }
    pub(super) fn next(&self) -> Option<Answer> {
        self.answers.try_recv().ok()
    }
    pub(super) fn then(&mut self, id: &str) -> Option<Then> {
        self.asked.remove(id)
    }
}
