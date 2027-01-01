//! Live chats with an installed agent.
use super::{conversation, new_chat};
use crate::{Desktop, startup::Route};
use rune::Tx;
use serde_json::Value;
use std::path::PathBuf;

mod port;
pub(super) mod start;
pub(super) mod store;
use port::Answer;
pub(crate) use port::{Closer, Hosting, Port};
pub(super) use store::Row;

pub(super) struct State {
    port: Option<Port>,
    hosting: Option<Hosting>,
    pub(super) store: store::Store,
    start: start::State,
}
impl Default for State {
    fn default() -> Self {
        Self {
            port: None,
            hosting: None,
            store: store::Store::new(port::id),
            start: Default::default(),
        }
    }
}

pub(crate) fn prepare(s: &mut Desktop, hosting: Hosting) {
    s.workspace.live_chats.hosting = Some(hosting)
}
/// The profile may be used, so its chats can be too.
pub(crate) fn profile_opened(s: &mut Desktop) {
    let live = &mut s.workspace.live_chats;
    if live.port.is_none() {
        live.port = live.hosting.as_ref().and_then(Hosting::start);
    }
}

/// A window whose agents are programs in a throwaway folder.
#[cfg(test)]
pub(super) fn attach_stand_ins(s: &mut Desktop, folder: &std::path::Path) -> port::Closer {
    use std::sync::{Arc, atomic::AtomicBool, atomic::Ordering};
    let ready = Arc::new(AtomicBool::new(false));
    let gate = ready.clone();
    let cli = folder.join("openbox");
    let host = rune_workspace_host::Workspace::new(rune_workspace_host::Installation {
        stable: cli.clone(),
        cli: Arc::new(move || Some(cli.clone())),
        ready: Arc::new(move || gate.load(Ordering::Acquire)),
    })
    .unwrap();
    let port = Port::new(host, ready, Arc::new(|| {}));
    let closer = port.closer();
    s.workspace.live_chats.port = Some(port);
    closer
}

/// Whether this window can run chats at all.
pub(super) fn available(s: &Desktop) -> bool {
    s.workspace.live_chats.port.is_some() && s.scope == Route::Ready && !s.in_setup
}
/// The host asks this before every message, start and answer.
pub(super) fn guard(s: &Desktop) {
    if let Some(port) = &s.workspace.live_chats.port {
        port.allow(available(s))
    }
}

/// Delivers what the store asked for. Its answers come back through
/// [`receive`].
pub(super) fn post(s: &mut Desktop, requests: Vec<store::Outgoing>) {
    let live = &mut s.workspace.live_chats;
    let mut requests = std::collections::VecDeque::from(requests);
    while let Some(next) = requests.pop_front() {
        match &live.port {
            Some(port) => port.chat(next.ticket, next.request),
            None => requests.extend(live.store.receive(&next.ticket, Err(()))),
        }
    }
}

/// Asks the host for something outside a chat's own order.
pub(super) fn ask(
    s: &mut Desktop,
    request: Value,
    folder: Option<PathBuf>,
    then: impl FnOnce(&mut Desktop, &Value) + Send + 'static,
) {
    if let Some(port) = &mut s.workspace.live_chats.port {
        port.ask(request, folder, then)
    }
}

/// Another account signed in: nothing on screen may go to it.
pub(super) fn forget(s: &mut Desktop) {
    let closing = s.workspace.live_chats.store.dispose();
    post(s, closing);
    conversation::connected::sync(s);
    s.workspace.draft.take_message();
}

/// Takes every answer the host has sent. True when something may look
/// different.
pub(super) fn receive(s: &mut Desktop, _: &mut Tx) -> bool {
    let mut changed = false;
    while let Some(answer) = s
        .workspace
        .live_chats
        .port
        .as_ref()
        .and_then(|port| port.next())
    {
        changed = true;
        match answer {
            Answer::Chat(ticket, reply) => {
                let next = s.workspace.live_chats.store.receive(&ticket, Ok(reply));
                post(s, next);
            }
            Answer::Asked(id, reply) => {
                let port = s.workspace.live_chats.port.as_mut();
                if let Some(then) = port.and_then(|port| port.then(&id)) {
                    then(s, &reply)
                }
            }
            Answer::Support(provider, doc) => start::supports(s, provider, doc),
        }
    }
    if changed {
        conversation::connected::sync(s)
    }
    changed
}

/// A chat started: it opens with the message still in its editor until the
/// agent took it.
fn opened(
    s: &mut Desktop,
    started: store::Started,
    folder: store::Folder,
    provider: &'static str,
    account: String,
) {
    let run = started.run.clone();
    let draft = draft_of(&s.workspace.draft);
    let first = s
        .workspace
        .live_chats
        .store
        .add(started, folder, provider, draft, Some(account));
    conversation::connected::open(s, &run);
    post(s, first);
    conversation::connected::sync(s);
}

/// The message as the store checks and sends it.
pub(super) fn draft_of(draft: &new_chat::Draft) -> store::Draft {
    store::Draft {
        text: draft.text.text.clone(),
        attachments: draft.payloads(),
        selection: None,
        literal_references: draft.literal(),
        preparing: draft.preparing(),
    }
}
