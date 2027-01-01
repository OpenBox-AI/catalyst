//! Every live chat and what may be sent to its agent next.
//!
//! This is a pure state machine. An operation returns the requests to deliver;
//! the caller sends each one and passes its answer to [`Store::receive`] with
//! the same ticket. A lost answer is an error, never a reason to send again.
use serde::Serialize;
use serde_json::{Value, json};
use std::collections::{HashMap, HashSet};

mod answers;
mod draft;
mod wire;
pub use draft::{Attachment, Draft, Selection, command_problem};
use draft::{TEXT_LIMIT, blank, validate};
use rune_argv::workspace::Kind;
pub use wire::{Catalog, Event, Mode, Reason, Reply, Snapshot, Started, explanation};

#[cfg(test)]
#[path = "store_tests.rs"]
mod tests;

const QUEUE_LIMIT: usize = 8;

#[derive(Clone, Debug, PartialEq)]
pub struct Folder {
    pub project: String,
    pub path: String,
}

#[derive(Clone, Debug, PartialEq)]
pub struct Message {
    pub turn: String,
    pub text: String,
    pub skill: bool,
    pub attachments: Vec<Attachment>,
}

#[derive(Clone, Debug, PartialEq)]
pub struct Queued {
    pub id: String,
    pub draft: Draft,
}

/// A plan turn and the separate run started to carry it out.
#[derive(Clone, Debug, PartialEq)]
pub struct ExecutedPlan {
    pub turn: String,
    pub run: String,
}

#[derive(Clone, Debug, PartialEq)]
pub struct PlanFailure {
    pub turn: String,
    pub message: String,
}

#[derive(Clone, Debug, PartialEq)]
pub struct Plan {
    pub turn: String,
    pub text: String,
}

#[derive(Clone, Debug)]
pub struct Row {
    pub run: String,
    pub generation: u32,
    pub provider: String,
    pub mode: Mode,
    pub account: Option<String>,
    pub folder: Folder,
    pub draft: Draft,
    pub catalog: Option<Catalog>,
    pub messages: Vec<Message>,
    pub events: Vec<Event>,
    pub sequence: u64,
    pub turn: Option<String>,
    pub pending: Option<String>,
    pub session_ref: Option<String>,
    pub provider_session_id: Option<String>,
    pub uncertain_turn: Option<String>,
    pub cancelling: bool,
    pub busy: bool,
    pub disconnected: bool,
    pub gap: bool,
    pub refreshing_failed: bool,
    pub error: Option<String>,
    pub queue: Vec<Queued>,
    pub queue_paused: bool,
    pub queue_sending: Option<String>,
    pub last_queued_turn: Option<String>,
    pub executed_plan: Option<ExecutedPlan>,
    pub uncertain_plan: Option<String>,
    pub plan_failure: Option<PlanFailure>,
    /// Changes on every edit, so a draft edited during delivery is not cleared.
    draft_revision: u64,
}

impl Row {
    fn new(
        started: Started,
        folder: Folder,
        provider: &str,
        draft: Draft,
        account: Option<String>,
    ) -> Self {
        Self {
            run: started.run,
            generation: started.generation,
            provider: provider.into(),
            mode: started.mode,
            account,
            folder,
            draft,
            catalog: None,
            messages: Vec::new(),
            events: Vec::new(),
            sequence: 0,
            turn: None,
            pending: None,
            session_ref: None,
            provider_session_id: None,
            uncertain_turn: None,
            cancelling: false,
            busy: false,
            disconnected: false,
            gap: false,
            refreshing_failed: false,
            error: None,
            queue: Vec::new(),
            queue_paused: false,
            queue_sending: None,
            last_queued_turn: None,
            executed_plan: None,
            uncertain_plan: None,
            plan_failure: None,
            draft_revision: 0,
        }
    }

    fn set_draft(&mut self, draft: Draft) {
        self.draft = draft;
        self.draft_revision += 1;
    }

    fn pause(&mut self) {
        self.queue_paused |= !self.queue.is_empty();
    }

    // Any problem holds the queue until the developer resumes it.
    fn fail(&mut self, message: impl Into<String>) {
        self.error = Some(message.into());
        self.pause();
    }

    fn unsettled(&self) -> bool {
        self.busy
            || self.cancelling
            || self.disconnected
            || self.refreshing_failed
            || self.uncertain_turn.is_some()
    }

    // Native text coalescing can skip numbers. A replay gap returns the entire
    // retained window.
    fn valid_window(&self, reply: &Snapshot) -> bool {
        let mut cursor = if reply.gap { 0 } else { self.sequence };
        for event in &reply.events {
            if event.run != self.run
                || event.generation != self.generation
                || event.sequence <= cursor
            {
                return false;
            }
            cursor = event.sequence;
        }
        cursor == reply.sequence
    }
}

/// Only a whole, completed answer to the latest request is a plan candidate.
/// An earlier plan must not become executable again after a failed revision.
pub fn completed_plan(row: &Row) -> Option<Plan> {
    let last = row.events.last()?;
    if row.mode != Mode::Plan
        || row.turn.is_some()
        || row.gap
        || row.uncertain_turn.is_some()
        || row.uncertain_plan.is_some()
        || last.kind != Kind::Completed
        || last.sequence != row.sequence
        || row.messages.last().is_none_or(|m| m.turn != last.turn)
        || row
            .executed_plan
            .as_ref()
            .is_some_and(|p| p.turn == last.turn)
    {
        return None;
    }
    let mut text = String::new();
    for event in row.events.iter().filter(|e| e.turn == last.turn) {
        if event.run != row.run
            || event.generation != row.generation
            || event.has_detail("userQuestion")
        {
            return None;
        }
        match event.kind {
            Kind::Text => text.push_str(&event.text),
            Kind::Completed => (),
            _ => return None,
        }
    }
    (!blank(&text)).then(|| Plan {
        turn: last.turn.clone(),
        text,
    })
}

pub fn can_approve(row: &Row) -> bool {
    !row.busy
        && row.pending.is_none()
        && !row.cancelling
        && !row.disconnected
        && !row.refreshing_failed
        && row.queue.is_empty()
        && row.queue_sending.is_none()
        && row.error.is_none()
}

/// One request for the host. Its answer goes to [`Store::receive`].
#[derive(Clone, Debug, PartialEq)]
pub struct Outgoing {
    pub ticket: String,
    pub run: String,
    pub request: Value,
}

#[derive(Clone, Debug, PartialEq)]
pub enum QueueChange {
    Up,
    Down,
    Remove,
    Text(String),
}

#[derive(Clone, Copy, Debug, PartialEq, Serialize)]
#[serde(rename_all = "camelCase")]
pub enum Side {
    Before,
    After,
}

/// A comment on one line of a reviewed change.
#[derive(Clone, Debug, PartialEq)]
pub struct Revision {
    pub turn: Option<String>,
    pub version: String,
    pub path: String,
    pub line: usize,
    pub side: Side,
    pub text: String,
}

/// A decision names the turn it was shown for, so a late press cannot reach another.
#[derive(Clone, Debug, PartialEq)]
pub enum Act {
    Close,
    Reload,
    Cancel {
        generation: u32,
        turn: String,
    },
    Permission {
        generation: u32,
        turn: String,
        action_id: String,
        allow: bool,
    },
}

fn outgoing(id: String, run: &str, generation: u32, action: &str, fields: Value) -> Outgoing {
    let mut request = json!({
        "version": 1,
        "id": id,
        "action": action,
        "run": run,
        "generation": generation,
    });
    if let (Value::Object(request), Value::Object(fields)) = (&mut request, fields) {
        request.extend(fields);
    }
    Outgoing {
        ticket: id,
        run: run.into(),
        request,
    }
}

/// The operation that currently speaks for a run.
struct Op {
    run: String,
    id: String,
    /// Blocks other writes until it ends. A poll does not.
    busy: bool,
    /// Runs whose account is checked once this one is settled.
    then: Vec<String>,
}

/// What an operation does when its answer arrives.
enum Next {
    Read,
    Catalog {
        release: bool,
    },
    Deliver {
        draft: Draft,
        revision: u64,
        queued: bool,
        skill: bool,
    },
    Revision {
        text: String,
    },
    Plan {
        turn: String,
        text: String,
    },
    Act(Act),
}

pub struct Store {
    rows: Vec<Row>,
    ids: fn() -> String,
    /// The operation in charge of each run. Answers to any other are stale.
    current: HashMap<String, String>,
    waiting: HashMap<String, (Op, Next)>,
    verify_after_write: HashSet<String>,
}

impl Store {
    /// `ids` returns a fresh UUID each time; the host refuses anything else.
    pub fn new(ids: fn() -> String) -> Self {
        Self {
            rows: Vec::new(),
            ids,
            current: HashMap::new(),
            waiting: HashMap::new(),
            verify_after_write: HashSet::new(),
        }
    }

    /// Holds a chat in one given state, to look at.
    #[cfg(test)]
    pub fn hold(&mut self, state: &serde_json::Value) {
        let read = |key: &str| state[key].as_str().map(str::to_owned);
        let list = |key: &str| state[key].as_array().cloned().unwrap_or_default();
        let files = |v: &Value| -> Vec<Attachment> {
            let all = v["attachments"].as_array().cloned().unwrap_or_default();
            all.iter()
                .map(|a| Attachment {
                    name: a["name"].as_str().unwrap().into(),
                    mime: a["mime"].as_str().unwrap().into(),
                    data: a["data"].as_str().unwrap().into(),
                })
                .collect()
        };
        let mut row = Row::new(
            serde_json::from_value(state.clone()).unwrap(),
            Folder {
                project: state["folder"]["project"].as_str().unwrap().into(),
                path: state["folder"]["path"].as_str().unwrap().into(),
            },
            state["provider"].as_str().unwrap(),
            Draft::default(),
            read("account"),
        );
        row.catalog = serde_json::from_value(state["catalog"].clone()).unwrap();
        row.events = serde_json::from_value(state["events"].clone()).unwrap();
        row.sequence = state["sequence"].as_u64().unwrap();
        row.messages = list("messages")
            .iter()
            .map(|m| Message {
                turn: m["turn"].as_str().unwrap().into(),
                text: m["text"].as_str().unwrap().into(),
                skill: m["skill"] == true,
                attachments: files(m),
            })
            .collect();
        row.queue = list("queue")
            .iter()
            .map(|q| Queued {
                id: q["id"].as_str().unwrap().into(),
                draft: Draft {
                    attachments: files(&q["draft"]),
                    ..Draft::new(q["draft"]["text"].as_str().unwrap())
                },
            })
            .collect();
        row.turn = read("turn");
        row.pending = read("pending");
        row.session_ref = read("sessionRef");
        row.provider_session_id = read("providerSessionId");
        row.disconnected = state["disconnected"] == true;
        row.gap = state["gap"] == true;
        self.rows.insert(0, row);
    }

    /// Newest first.
    pub fn rows(&self) -> &[Row] {
        &self.rows
    }

    pub fn row(&self, run: &str) -> Option<&Row> {
        self.rows.iter().find(|row| row.run == run)
    }

    fn row_mut(&mut self, run: &str) -> Option<&mut Row> {
        self.rows.iter_mut().find(|row| row.run == run)
    }

    /// Forgets every chat and closes its run.
    pub fn dispose(&mut self) -> Vec<Outgoing> {
        self.current.clear();
        self.verify_after_write.clear();
        // An approved plan may still start a run that nothing here would own.
        self.waiting
            .retain(|_, (_, next)| matches!(next, Next::Plan { .. }));
        std::mem::take(&mut self.rows)
            .into_iter()
            .map(|row| self.close(row.run, row.generation))
            .collect()
    }

    fn close(&self, run: String, generation: u32) -> Outgoing {
        outgoing((self.ids)(), &run, generation, "close", json!({}))
    }

    /// Adds a started run and sends its first message when that is ready.
    pub fn add(
        &mut self,
        started: Started,
        folder: Folder,
        provider: &str,
        draft: Draft,
        account: Option<String>,
    ) -> Vec<Outgoing> {
        if self.row(&started.run).is_some() {
            return Vec::new();
        }
        let ready = !draft.is_empty() && !draft.unresolved_reference();
        let run = started.run.clone();
        self.rows
            .insert(0, Row::new(started, folder, provider, draft, account));
        if ready { self.send(&run) } else { Vec::new() }
    }

    /// Links the run to its recorded session, once, and only when the agent's
    /// own session identifier agrees.
    pub fn bind(
        &mut self,
        run: &str,
        generation: u32,
        provider_session_id: &str,
        session_ref: &str,
    ) {
        if let Some(row) = self.row_mut(run)
            && row.session_ref.is_none()
            && row.generation == generation
            && row.provider_session_id.as_deref() == Some(provider_session_id)
        {
            row.session_ref = Some(session_ref.into());
        }
    }

    pub fn edit(&mut self, run: &str, draft: Draft) {
        if let Some(row) = self.row_mut(run) {
            row.set_draft(draft);
        }
    }

    /// Carries out an approved plan in a new run. On success the plan's row
    /// names that run in `executed_plan`.
    pub fn execute_plan(&mut self, run: &str, turn: &str, text: &str) -> Vec<Outgoing> {
        let Some(row) = self.row_mut(run) else {
            return Vec::new();
        };
        if !can_approve(row)
            || completed_plan(row).is_none_or(|plan| plan.turn != turn)
            || blank(text)
            || text.contains('\0')
            || text.len() > TEXT_LIMIT
        {
            return Vec::new();
        }
        row.plan_failure = None;
        let next = Next::Plan {
            turn: turn.into(),
            text: text.into(),
        };
        self.begin(
            run,
            true,
            "executePlan",
            json!({"turn": turn, "text": text}),
            next,
        )
    }

    /// Holds the current draft until the agent finishes its turn.
    pub fn enqueue(&mut self, run: &str) {
        let id = (self.ids)();
        let Some(row) = self.row_mut(run) else { return };
        if row.turn.is_none() || row.unsettled() {
            return;
        }
        if row.pending.is_some() {
            return row.fail("Review the pending action before queuing a message.");
        }
        if row.queue.len() >= QUEUE_LIMIT {
            let agent = crate::pages::provider(&row.provider);
            return row.fail(format!(
                "Too many messages waiting. Remove one, or wait for {agent} to finish."
            ));
        }
        if let Err(problem) = validate(row, &row.draft) {
            return row.fail(problem);
        }
        row.queue_paused &= !row.queue.is_empty();
        let draft = row.draft.clone();
        row.queue.push(Queued { id, draft });
        row.set_draft(Draft::default());
        row.error = None;
    }

    pub fn change_queued(&mut self, run: &str, id: &str, change: QueueChange) {
        let Some(row) = self.row_mut(run) else { return };
        let Some(index) = row.queue.iter().position(|item| item.id == id) else {
            return;
        };
        if row.busy {
            return;
        }
        match change {
            QueueChange::Text(text) => {
                if text.encode_utf16().count() > TEXT_LIMIT {
                    return;
                }
                let item = &mut row.queue[index];
                item.draft = item.draft.edited(&text);
                row.queue_paused = true;
            }
            QueueChange::Remove => {
                row.queue.remove(index);
                row.queue_paused &= !row.queue.is_empty();
            }
            QueueChange::Up if index > 0 => row.queue.swap(index, index - 1),
            QueueChange::Down if index + 1 < row.queue.len() => row.queue.swap(index, index + 1),
            QueueChange::Up | QueueChange::Down => (),
        }
    }

    pub fn pause_queue(&mut self, run: &str) {
        if let Some(row) = self.row_mut(run) {
            row.pause();
        }
    }

    /// Releases a held queue. An idle agent gets the first message now.
    pub fn resume_queue(&mut self, run: &str) -> Vec<Outgoing> {
        let Some(row) = self.row_mut(run) else {
            return Vec::new();
        };
        let Some(first) = row.queue.first() else {
            return Vec::new();
        };
        if !row.queue_paused || row.pending.is_some() || row.unsettled() {
            return Vec::new();
        }
        if let Err(problem) = validate(row, &first.draft) {
            row.fail(problem);
            return Vec::new();
        }
        row.queue_paused = false;
        row.error = None;
        if row.turn.is_some() {
            return Vec::new();
        }
        self.deliver(run, true)
    }

    /// Revalidates the account and reads the run again, even when disconnected.
    pub fn reconnect(&mut self, run: &str) -> Vec<Outgoing> {
        self.read(run, true, Vec::new())
    }

    /// Reads new events. It never suppresses a reconnect or a write.
    pub fn refresh(&mut self, run: &str) -> Vec<Outgoing> {
        self.read(run, false, Vec::new())
    }

    /// Checks every chat's account, one after another. It never resends input
    /// or starts a replacement process.
    pub fn verify_accounts(&mut self) -> Vec<Outgoing> {
        let runs = self.rows.iter().map(|row| row.run.clone()).collect();
        self.verify(runs)
    }

    fn verify(&mut self, runs: Vec<String>) -> Vec<Outgoing> {
        let mut runs = runs.into_iter();
        while let Some(run) = runs.next() {
            match self.row(&run) {
                None => (),
                Some(row) if row.busy => {
                    self.verify_after_write.insert(run);
                }
                Some(_) => return self.read(&run, true, runs.collect()),
            }
        }
        Vec::new()
    }

    fn read(&mut self, run: &str, reconnect: bool, then: Vec<String>) -> Vec<Outgoing> {
        let polling = self.current.contains_key(run);
        let Some(row) = self.row_mut(run) else {
            return Vec::new();
        };
        if row.busy || (!reconnect && (row.disconnected || polling)) {
            return Vec::new();
        }
        if reconnect {
            row.pause();
        }
        let action = if reconnect { "reconnect" } else { "poll" };
        let fields = json!({"after": row.sequence});
        let out = self.begin(run, reconnect, action, fields, Next::Read);
        if let Some(id) = self.current.get(run)
            && let Some((op, _)) = self.waiting.get_mut(id)
        {
            op.then = then;
        }
        out
    }

    /// Comments on a reviewed change. On success the row has a new turn.
    pub fn request_revision(&mut self, run: &str, input: Revision) -> Vec<Outgoing> {
        #[derive(Serialize)]
        struct Place<'a> {
            path: &'a str,
            side: Side,
            line: usize,
            version: &'a str,
        }
        let Some(row) = self.row(run) else {
            return Vec::new();
        };
        if row.unsettled()
            || row.turn.is_some()
            || row.pending.is_some()
            || !row.queue.is_empty()
            || row.mode != Mode::Execute
        {
            return Vec::new();
        }
        // A struct keeps the field order the conversation shows.
        let place = serde_json::to_string(&Place {
            path: &input.path,
            side: input.side,
            line: input.line,
            version: &input.version,
        })
        .expect("strings and numbers always serialize");
        let text = format!("{place}\n{}", input.text);
        // The host names both the reviewed snapshot and its request format
        // `version`. The snapshot wins here: losing it would let a comment
        // reach files that have since changed.
        let mut fields = json!({
            "version": input.version,
            "path": input.path,
            "line": input.line,
            "side": input.side,
            "text": input.text,
        });
        if let Some(turn) = input.turn {
            fields["turn"] = turn.into();
        }
        self.begin(
            run,
            true,
            "requestRevision",
            fields,
            Next::Revision { text },
        )
    }

    /// Sends the current draft.
    pub fn send(&mut self, run: &str) -> Vec<Outgoing> {
        self.deliver(run, false)
    }

    fn deliver(&mut self, run: &str, queued: bool) -> Vec<Outgoing> {
        let Some(row) = self.row_mut(run) else {
            return Vec::new();
        };
        if row.unsettled() || row.turn.is_some() || row.pending.is_some() {
            return Vec::new();
        }
        let first = row.queue.first();
        if queued && (row.queue_paused || first.is_none()) {
            return Vec::new();
        }
        let sending = first.filter(|_| queued).map(|item| item.id.clone());
        let draft = match first {
            Some(item) if queued => item.draft.clone(),
            _ => row.draft.clone(),
        };
        let input = match validate(row, &draft) {
            Ok(input) => input,
            Err(problem) => {
                row.fail(problem);
                return Vec::new();
            }
        };
        if !queued {
            row.pause();
        }
        row.queue_sending = sending;
        let revision = row.draft_revision;
        let skill = input.command.is_some();
        let mut fields = json!({"text": input.text});
        let action = if let Some((entry, revision)) = input.command {
            fields["entry"] = entry.into();
            fields["revision"] = revision.into();
            "invoke"
        } else {
            if !draft.attachments.is_empty() {
                fields["attachments"] = json!(draft.attachments);
            }
            "send"
        };
        let next = Next::Deliver {
            draft,
            revision,
            queued,
            skill,
        };
        self.begin(run, true, action, fields, next)
    }

    /// Closes, reloads or answers a run. A decision that no longer matches
    /// what the run is waiting for sends nothing.
    pub fn act(&mut self, run: &str, act: Act) -> Vec<Outgoing> {
        let Some(row) = self.row_mut(run) else {
            return Vec::new();
        };
        if row.busy || (act != Act::Close && row.unsettled()) {
            return Vec::new();
        }
        let shown = |generation: u32, turn: &String| {
            generation == row.generation && Some(turn) == row.turn.as_ref()
        };
        let (allowed, action, fields) = match &act {
            Act::Close => (true, "close", json!({})),
            Act::Reload => (
                row.turn.is_none() && row.provider == "codex",
                "reload",
                json!({}),
            ),
            Act::Cancel { generation, turn } => {
                (shown(*generation, turn), "cancel", json!({"turn": turn}))
            }
            Act::Permission {
                generation,
                turn,
                action_id,
                allow,
            } => (
                shown(*generation, turn)
                    && row.pending.as_ref() == Some(action_id)
                    && !(*allow && row.mode != Mode::Execute),
                "permission",
                json!({"turn": turn, "actionId": action_id, "allow": allow}),
            ),
        };
        if !allowed {
            return Vec::new();
        }
        row.pause();
        self.begin(run, true, action, fields, Next::Act(act))
    }

    // A write supersedes any outstanding poll, even if it finishes before the
    // poll returns.
    fn begin(
        &mut self,
        run: &str,
        busy: bool,
        action: &str,
        fields: Value,
        next: Next,
    ) -> Vec<Outgoing> {
        let id = (self.ids)();
        let Some(row) = self.row_mut(run) else {
            return Vec::new();
        };
        if busy {
            row.busy = true;
            row.error = None;
        }
        let sent = outgoing(id.clone(), run, row.generation, action, fields);
        self.current.insert(run.into(), id.clone());
        let op = Op {
            run: run.into(),
            id: id.clone(),
            busy,
            then: Vec::new(),
        };
        self.waiting.insert(id, (op, next));
        vec![sent]
    }

    /// Continues the operation that sent `ticket`. An error, or an answer that
    /// cannot be read, means the outcome is unknown.
    pub fn receive(&mut self, ticket: &str, reply: Result<Value, ()>) -> Vec<Outgoing> {
        let Some((op, next)) = self.waiting.remove(ticket) else {
            return Vec::new();
        };
        let reply = reply
            .ok()
            .and_then(|value| serde_json::from_value::<Reply>(value).ok());
        if self.current.get(&op.run) != Some(&op.id) {
            return match (next, reply) {
                (Next::Plan { .. }, Some(Reply::Started(orphan)))
                    if self.row(&orphan.run).is_none() =>
                {
                    vec![self.close(orphan.run, orphan.generation)]
                }
                _ => Vec::new(),
            };
        }
        if reply
            .as_ref()
            .is_some_and(|r| r.refused(Reason::AccountChanged))
        {
            return self.dispose();
        }
        let mut out = Vec::new();
        match next {
            Next::Read => {
                let read = self.snapshot(&op, reply);
                if read.catalog
                    && let Some(row) = self.row(&op.run)
                {
                    let id = (self.ids)();
                    let request = outgoing(id, &op.run, row.generation, "catalog", json!({}));
                    let release = read.release;
                    self.waiting
                        .insert(request.ticket.clone(), (op, Next::Catalog { release }));
                    return vec![request];
                }
                if read.release {
                    out = self.deliver(&op.run, true);
                }
            }
            Next::Catalog { release } => {
                if self.catalog(&op, reply) && release {
                    out = self.deliver(&op.run, true);
                }
            }
            Next::Deliver {
                draft,
                revision,
                queued,
                skill,
            } => self.delivered(&op, reply, draft, revision, queued, skill),
            Next::Revision { text } => self.revised(&op, reply, text),
            Next::Plan { turn, text } => self.executed(&op, reply, turn, text),
            Next::Act(act) => self.acted(&op, reply, act),
        }
        out.extend(self.finish(op));
        out
    }

    fn finish(&mut self, op: Op) -> Vec<Outgoing> {
        let mut out = Vec::new();
        if self.current.get(&op.run) == Some(&op.id) {
            self.current.remove(&op.run);
            if op.busy
                && let Some(row) = self.row_mut(&op.run)
            {
                row.busy = false;
            }
            if self.verify_after_write.remove(&op.run) {
                out = self.reconnect(&op.run);
            }
        }
        out.extend(self.verify(op.then));
        out
    }
}
