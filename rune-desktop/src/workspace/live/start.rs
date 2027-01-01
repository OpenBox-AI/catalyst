//! Starting a chat: the project and agent are chosen, the host checks that
//! agent for that folder, and what it found is shown before the first message.
use super::store;
use crate::Desktop;
use serde_json::{Value, json};
use std::collections::HashMap;

pub(in crate::workspace) struct Disclosure {
    pub ticket: String,
    pub account: String,
    pub sign_in: bool,
    pub api_billing: bool,
    pub modes: Vec<store::Mode>,
}
impl Disclosure {
    fn read(reply: &Value, provider: &str, path: &str) -> Option<Self> {
        let fits = reply["kind"] == "disclosure"
            && reply["provider"] == provider
            && reply["path"] == path
            && reply["resume"] == false;
        fits.then_some(())?;
        Some(Self {
            ticket: reply["ticket"].as_str()?.into(),
            account: reply["account"].as_str()?.into(),
            sign_in: reply["signIn"].as_bool()?,
            api_billing: reply["apiBilling"].as_bool()?,
            modes: serde_json::from_value(reply["modes"].clone()).ok()?,
        })
    }
    fn modes_allow(&self, mode: store::Mode) -> bool {
        mode == store::Mode::Execute || self.modes.contains(&mode)
    }
    /// Charges or a new sign-in need a yes first.
    pub(in crate::workspace) fn needs_consent(&self) -> bool {
        self.api_billing || self.sign_in
    }
}

#[derive(Default)]
enum Stage {
    #[default]
    Idle,
    Checking,
    Ready(store::Folder, Disclosure),
    Failed(String),
}

#[derive(Clone, Default, PartialEq)]
struct Choice {
    path: String,
    provider: String,
    attempt: u32,
}

#[derive(Default)]
pub(super) struct State {
    choice: Option<Choice>,
    attempt: u32,
    stage: Stage,
    consent: bool,
    mode: store::Mode,
    busy: bool,
    /// Folders the host already knows, by path.
    folders: HashMap<String, store::Folder>,
    support: HashMap<String, Value>,
    checking: usize,
    asked: bool,
}

/// What stands under the message, or in place of the agent.
pub(in crate::workspace) enum Shown<'a> {
    /// This agent cannot run here.
    Blocked(&'a Value),
    Checking,
    Ready(&'a Disclosure),
    Failed(&'a str),
}

fn state(s: &Desktop) -> &State {
    &s.workspace.live_chats.start
}
/// Shows what the host would have said about the chosen agent.
#[cfg(test)]
pub(in crate::workspace) fn hold(s: &mut Desktop, support: &[Value], reply: &Value) {
    let path = s.workspace.draft.project.clone().unwrap_or_default();
    let provider = s.workspace.draft.provider();
    let folder = store::Folder {
        project: "p1".into(),
        path: path.clone(),
    };
    let start = state_mut(s);
    for doc in support {
        let name = doc["provider"].as_str().unwrap_or_default();
        start.support.insert(name.into(), doc.clone());
    }
    start.stage = match Disclosure::read(reply, provider, &path) {
        Some(info) => Stage::Ready(folder, info),
        None => Stage::Failed(explain(reply)),
    };
}

fn state_mut(s: &mut Desktop) -> &mut State {
    &mut s.workspace.live_chats.start
}

pub(in crate::workspace) fn explain(reply: &Value) -> String {
    let reply = serde_json::from_value(reply.clone()).unwrap_or(store::Reply::Other);
    store::explanation(&reply).into()
}
fn refused(reply: &Value, reason: &str) -> bool {
    reply["kind"] == "unsupported" && reply["reason"] == reason
}
pub(in crate::workspace) fn version<'a>(s: &'a Desktop, provider: &str) -> Option<&'a str> {
    state(s).support.get(provider)?["version"].as_str()
}
pub(in crate::workspace) fn blocked<'a>(s: &'a Desktop, provider: &str) -> Option<&'a Value> {
    state(s)
        .support
        .get(provider)
        .filter(|doc| doc["ok"] != true)
}
pub(in crate::workspace) fn supported(s: &Desktop, provider: &str) -> bool {
    state(s)
        .support
        .get(provider)
        .is_some_and(|doc| doc["ok"] == true)
}
/// This whole build cannot run live chats, whatever agent is chosen.
pub(in crate::workspace) fn unavailable(s: &Desktop) -> bool {
    let state = state(s);
    let trial = |id: &str| {
        state
            .support
            .get(id)
            .is_some_and(|doc| doc["missing"] == "trial")
    };
    state.checking == 0 && ["claude-code", "codex", "muse"].into_iter().all(trial)
}
pub(in crate::workspace) fn checking_support(s: &Desktop) -> bool {
    state(s).checking > 0
}
pub(in crate::workspace) fn busy(s: &Desktop) -> bool {
    state(s).busy
}
pub(in crate::workspace) fn consent(s: &Desktop) -> bool {
    state(s).consent
}
pub(in crate::workspace) fn set_consent(s: &mut Desktop, yes: bool) {
    state_mut(s).consent = yes
}

pub(in crate::workspace) fn mode(s: &Desktop) -> store::Mode {
    state(s).mode
}
pub(in crate::workspace) fn allows(s: &Desktop, mode: store::Mode) -> bool {
    match &state(s).stage {
        Stage::Ready(_, info) => info.modes_allow(mode),
        _ => mode == store::Mode::Execute,
    }
}
pub(in crate::workspace) fn set_mode(s: &mut Desktop, mode: store::Mode) {
    if allows(s, mode) {
        state_mut(s).mode = mode
    }
}

/// None where live chats have no host, so the caller says why.
pub(in crate::workspace) fn shown(s: &Desktop) -> Option<Shown<'_>> {
    super::available(s).then_some(())?;
    if let Some(doc) = blocked(s, s.workspace.draft.provider()) {
        return Some(Shown::Blocked(doc));
    }
    Some(match &state(s).stage {
        Stage::Idle | Stage::Checking => Shown::Checking,
        Stage::Ready(_, info) => Shown::Ready(info),
        Stage::Failed(reason) => Shown::Failed(reason),
    })
}

pub(super) fn supports(s: &mut Desktop, provider: String, doc: Option<Value>) {
    let state = state_mut(s);
    state.checking = state.checking.saturating_sub(1);
    match doc {
        Some(doc) => state.support.insert(provider, doc),
        None => state.support.remove(&provider),
    };
}
pub(in crate::workspace) fn check_support(s: &mut Desktop) {
    if state(s).checking > 0 || !super::available(s) {
        return;
    }
    state_mut(s).asked = true;
    for (provider, _) in &crate::workspace::AGENTS[1..] {
        state_mut(s).checking += 1;
        if let Some(port) = &s.workspace.live_chats.port {
            port.support(provider)
        }
    }
}
/// Checks the same agent and project again.
pub(in crate::workspace) fn again(s: &mut Desktop) {
    state_mut(s).attempt += 1;
}

/// Keeps the check in step with what is chosen. Called on every frame that
/// shows a new chat, and does nothing until something changed.
pub(in crate::workspace) fn follow(s: &mut Desktop, session_ref: Option<String>, armed: bool) {
    if !super::available(s) {
        return;
    }
    if !state(s).asked {
        check_support(s)
    }
    if !armed {
        return;
    }
    let draft = &s.workspace.draft;
    let choice = draft.project.clone().map(|path| Choice {
        path,
        provider: draft.provider().into(),
        attempt: state(s).attempt,
    });
    if state(s).busy || state(s).choice == choice {
        return;
    }
    let start = state_mut(s);
    start.choice.clone_from(&choice);
    start.consent = false;
    start.stage = Stage::Idle;
    let Some(choice) = choice else { return };
    start.stage = Stage::Checking;
    if let Some(folder) = start.folders.get(&choice.path).cloned() {
        return inspect(s, choice, folder);
    }
    // A folder picked in the system's window is offered to the host as is; a
    // recorded one is looked up again from its chat, never from its path.
    let picked = s.workspace.draft.picked_folder(&choice.path);
    let (request, folder) = match (picked, session_ref) {
        (Some(path), _) => (json!({"action":"pickProject"}), Some(path)),
        (None, Some(session)) => (json!({"action":"selectProject","sessionRef":session}), None),
        (None, None) => return fail(s, &choice, "Choose the project’s folder again.".into()),
    };
    super::ask(s, request, folder, move |s, reply| {
        if state(s).choice.as_ref() != Some(&choice) {
            return;
        }
        let folder = store::Folder {
            project: reply["project"].as_str().unwrap_or_default().into(),
            path: reply["path"].as_str().unwrap_or_default().into(),
        };
        if reply["kind"] != "project" || folder.project.is_empty() {
            return fail(s, &choice, explain(reply));
        }
        state_mut(s)
            .folders
            .insert(choice.path.clone(), folder.clone());
        inspect(s, choice, folder);
    });
}

fn fail(s: &mut Desktop, choice: &Choice, reason: String) {
    let state = state_mut(s);
    if state.choice.as_ref() == Some(choice) {
        state.stage = Stage::Failed(reason);
        // A moved or replaced folder has to be chosen again.
        state.folders.remove(&choice.path);
    }
}

fn inspect(s: &mut Desktop, choice: Choice, folder: store::Folder) {
    let request = json!({"action":"inspect","project":folder.project,"provider":choice.provider});
    super::ask(s, request, None, move |s, reply| {
        if state(s).choice.as_ref() != Some(&choice) {
            return;
        }
        if refused(reply, "accountChanged") {
            super::forget(s)
        }
        match Disclosure::read(reply, &choice.provider, &folder.path) {
            Some(info) => state_mut(s).stage = Stage::Ready(folder, info),
            None => fail(s, &choice, explain(reply)),
        }
    });
}

pub(in crate::workspace) fn ready(s: &Desktop) -> bool {
    let draft = &s.workspace.draft;
    let Stage::Ready(folder, info) = &state(s).stage else {
        return false;
    };
    let words = super::draft_of(draft);
    let chosen = state(s).choice.as_ref();
    !state(s).busy
        && super::available(s)
        && blocked(s, draft.provider()).is_none()
        && chosen.is_some_and(|c| {
            Some(&c.path) == draft.project.as_ref() && c.provider == draft.provider()
        })
        && !folder.project.is_empty()
        && (!info.needs_consent() || state(s).consent)
        && !draft.text.text.trim().is_empty()
        && store::command_problem(&words, None, draft.provider()).is_none()
        && info.modes_allow(state(s).mode)
}

/// Starts the agent, then sends it the first message.
pub(in crate::workspace) fn start(s: &mut Desktop) {
    if !ready(s) {
        return;
    }
    let provider = s.workspace.draft.provider();
    let name = crate::pages::provider(provider);
    let consent = state(s).consent;
    let stage = std::mem::take(&mut state_mut(s).stage);
    let Stage::Ready(folder, info) = stage else {
        return;
    };
    let mode = state(s).mode;
    state_mut(s).busy = true;
    // A ticket is used once. Whatever comes back, the next start checks again.
    let mut request = json!({"action":"start","ticket":info.ticket,"trust":true,"consent":consent});
    if mode != store::Mode::Execute {
        request["mode"] = json!(mode.wire())
    }
    super::ask(s, request, None, move |s, reply| {
        state_mut(s).busy = false;
        state_mut(s).choice = None;
        if refused(reply, "accountChanged") {
            super::forget(s)
        }
        let started = serde_json::from_value(reply.clone());
        let Ok(store::Reply::Started(started)) = started else {
            let choice = Choice {
                path: folder.path.clone(),
                provider: provider.into(),
                attempt: state(s).attempt,
            };
            state_mut(s).choice = Some(choice.clone());
            return fail(s, &choice, explain(reply));
        };
        // The window went elsewhere while the agent started: end it unsent.
        let here = crate::workspace::new_chat::showing(s);
        if !here || started.mode != mode {
            let close = json!({"action":"close","run":started.run,"generation":started.generation});
            super::ask(s, close, None, |_, _| {});
            if here {
                let choice = Choice {
                    path: folder.path.clone(),
                    provider: provider.into(),
                    attempt: state(s).attempt,
                };
                state_mut(s).choice = Some(choice.clone());
                fail(
                    s,
                    &choice,
                    format!(
                        "{name} didn’t switch to {}, so your message wasn’t sent. Try again.",
                        mode.name()
                    ),
                );
            }
            return;
        }
        super::opened(s, started, folder, provider, info.account);
    });
}
