//! Each owned child has one writer and one ordered replay window. The webview
//! can disappear between requests without owning the lifetime of either.
use super::checkpoints::{Book, Point, Source};
use super::interaction::Binding;
use super::{adapters::Session, process::Process, wire::*, Ticket};
use serde_json::{json, Value};
use std::{
    collections::{HashMap, VecDeque},
    sync::{Arc, Mutex},
    time::Duration,
};
use tokio::{
    sync::mpsc,
    task::JoinHandle,
    time::{sleep_until, timeout, Instant},
};

const MAX_TEXT_BYTES: usize = 65536;
const HISTORY: usize = 128;
const TEXT: usize = 16 * 1024;
const GRACE: Duration = Duration::from_secs(2);

#[derive(Default)]
struct Stream {
    adapter: Option<Session>,
    sequence: u64,
    published: u64,
    last_evicted: u64,
    events: VecDeque<Event>,
    // Keep tombstones until turn end. Reused or out-of-order IDs are ambiguous.
    proposals: HashMap<String, Option<u64>>,
    turn: Option<String>,
    permission: Option<String>,
    cancelling: bool,
    dead: bool,
    account_changed: bool,
}

impl Stream {
    fn has_gap(&self, after: u64) -> bool {
        // Unpublished text may span several sequence numbers without losing data.
        after > self.sequence || after < self.last_evicted
    }
    fn outbound(&mut self, frame: Value) -> Result<Vec<Value>, Reason> {
        match self.adapter.as_mut() {
            Some(adapter) => adapter.encode(&frame["body"]),
            None => Ok(vec![frame]),
        }
    }
    fn detail(&mut self, kind: Kind, tool_id: Option<String>) -> Option<Detail> {
        let tool_id = tool_id.filter(|id| {
            !id.trim().is_empty() && id.len() <= 256 && !id.contains(char::is_control)
        });
        // Adapters attach an ID to a patch only for a proposed edit, never a diff update.
        let proposal = match kind {
            Kind::ToolStart => true,
            Kind::Patch if tool_id.is_some() => true,
            Kind::ToolResult => false,
            _ => return None,
        };
        let mut proposal_sequence = None;
        if let Some(id) = tool_id.as_ref() {
            if let Some(slot) = self.proposals.get_mut(id) {
                proposal_sequence = slot.take();
            } else if self.proposals.len() < HISTORY {
                self.proposals
                    .insert(id.clone(), proposal.then_some(self.sequence + 1));
            }
        }
        Some(if proposal {
            Detail::ToolProposal { tool_id }
        } else {
            Detail::ToolOutcome {
                tool_id,
                proposal_sequence,
                status: OutcomeStatus::Unknown,
            }
        })
    }
    fn observed_detail(
        &mut self,
        kind: Kind,
        id: Option<String>,
        observation: Option<Observation>,
    ) -> Option<Detail> {
        let Some(mut o) = observation else {
            return self.detail(kind, id);
        };
        let bounded = |s: &String| !s.is_empty() && s.len() <= TEXT && !s.contains('\0');
        if let Some(question) = o.question.filter(bounded) {
            return Some(Detail::UserQuestion {
                question,
                question_id: o
                    .question_id
                    .filter(|s| s.len() <= 256 && !s.contains(char::is_control)),
            });
        }
        let mut detail = self.detail(kind, id)?;
        if let Detail::ToolOutcome {
            status,
            proposal_sequence,
            ..
        } = &mut detail
        {
            if proposal_sequence.is_none() {
                o.status = OutcomeStatus::Unknown;
                o.exit_code = None;
            } else if o.status == OutcomeStatus::Completed
                && o.exit_code.is_some_and(|code| code != 0)
            {
                o.status = OutcomeStatus::Failed;
            }
            *status = o.status.clone();
        }
        if o.command.is_none() && o.cwd.is_none() && o.exit_code.is_none() {
            return Some(detail);
        }
        let (tool_id, proposal_sequence) = match detail {
            Detail::ToolProposal { tool_id } => (tool_id, None),
            Detail::ToolOutcome {
                tool_id,
                proposal_sequence,
                ..
            } => (tool_id, proposal_sequence),
            _ => return Some(detail),
        };
        Some(Detail::CommandStatus {
            tool_id,
            proposal_sequence,
            status: o.status,
            command: o.command.filter(bounded),
            cwd: o.cwd.filter(bounded),
            exit_code: o.exit_code,
        })
    }
    fn inbound(&mut self, run: &str, generation: u32, bytes: &[u8]) -> Result<Vec<Value>, Reason> {
        if let Some(adapter) = self.adapter.as_mut() {
            let (writes, events) = adapter.receive(bytes)?;
            for (kind, text, action_id, tool_id, observation) in events {
                let turn = self.turn.clone().ok_or(Reason::Stale)?;
                let detail = self.observed_detail(kind, tool_id, observation);
                self.record(Event {
                    detail,
                    run: run.into(),
                    generation,
                    turn,
                    sequence: self.sequence + 1,
                    kind,
                    text,
                    action_id,
                })?;
            }
            Ok(writes)
        } else {
            let event: Event = serde_json::from_slice(bytes).map_err(|_| Reason::Protocol)?;
            if event.run != run || event.generation != generation {
                return Err(Reason::Stale);
            }
            self.record(event)?;
            Ok(vec![])
        }
    }
    fn record(&mut self, mut e: Event) -> Result<(), Reason> {
        if e.sequence <= self.sequence {
            return Ok(());
        }
        if self.sequence.checked_add(1) != Some(e.sequence)
            || self.turn.as_ref() != Some(&e.turn)
            || e.text.len() > TEXT
            || e.action_id
                .as_ref()
                .is_some_and(|s| s.is_empty() || s.len() > 256)
        {
            return Err(Reason::Protocol);
        }
        match e.kind {
            Kind::ToolResult if e.action_id.is_some() && e.action_id == self.permission => {
                self.permission = None;
            }
            Kind::Permission => {
                if self.permission.is_some() {
                    return Err(Reason::Protocol);
                }
                self.permission = Some(e.action_id.clone().ok_or(Reason::Protocol)?);
            }
            Kind::Cancelled | Kind::Completed | Kind::Error => {
                if e.kind == Kind::Error {
                    e.text.clear()
                }
                self.proposals.clear();
                self.turn = None;
                self.permission = None;
                self.cancelling = false;
            }
            Kind::Text if self.events.len() >= HISTORY / 2 => {
                if let Some(last) = self.events.back_mut().filter(|x| {
                    x.sequence > self.published
                        && x.kind == Kind::Text
                        && x.turn == e.turn
                        && x.action_id == e.action_id
                        && x.text.len() + e.text.len() <= TEXT
                }) {
                    last.text.push_str(&e.text);
                    last.sequence = e.sequence;
                    self.sequence = e.sequence;
                    return Ok(());
                }
            }
            _ => {}
        }
        if self.events.len() == HISTORY {
            let pos = self
                .events
                .iter()
                .position(|x| {
                    !matches!(
                        x.kind,
                        Kind::Permission | Kind::Completed | Kind::Cancelled | Kind::Error
                    )
                })
                .unwrap_or(0);
            let removed = self.events.remove(pos).unwrap();
            self.last_evicted = self.last_evicted.max(removed.sequence);
        }
        self.sequence = e.sequence;
        self.events.push_back(e);
        Ok(())
    }
}

pub(super) struct Run {
    pub ticket: Ticket,
    pub source: Source,
    book: Arc<Mutex<Book>>,
    mode: Mode,
    approved: Option<String>,
    pub generation: u32,
    state: Arc<Mutex<Stream>>,
    tx: mpsc::Sender<Vec<Value>>,
    task: JoinHandle<()>,
}
impl Run {
    pub fn launch(
        ticket: Ticket,
        mode: Mode,
        id: String,
        generation: u32,
        child: Process,
        adapter: Option<Session>,
        (source, initial, binding): (Source, Arc<Point>, Option<Binding>),
    ) -> Self {
        let (tx, rx) = mpsc::channel(4);
        let state = Arc::new(Mutex::new(Stream {
            adapter,
            ..Default::default()
        }));
        let book = Arc::new(Mutex::new(Book::new(initial)));
        let task = tokio::spawn(drive(
            child,
            rx,
            state.clone(),
            id,
            generation,
            source.clone(),
            (book.clone(), binding),
        ));
        Self {
            ticket,
            source,
            book,
            mode,
            approved: None,
            generation,
            state,
            tx,
            task,
        }
    }
    pub async fn stop(mut self) {
        drop(self.tx);
        if timeout(GRACE + Duration::from_secs(2), &mut self.task)
            .await
            .is_err()
        {
            self.task.abort();
            let _ = self.task.await;
        }
    }
    pub fn reserve_approval(&mut self, turn: &str, text: &str) -> Result<Ticket, Reason> {
        self.live()?;
        let s = self.state.lock().map_err(|_| Reason::Closed)?;
        if self.mode != Mode::Plan
            || self.approved.as_deref() == Some(turn)
            || s.turn.is_some()
            || s.permission.is_some()
            || s.cancelling
            || !s
                .events
                .back()
                .is_some_and(|e| e.turn == turn && e.kind == Kind::Completed)
            || !s
                .events
                .iter()
                .any(|e| e.turn == turn && e.kind == Kind::Text && !e.text.trim().is_empty())
        {
            return Err(Reason::Stale);
        }
        if text.trim().is_empty() || text.len() > MAX_TEXT_BYTES {
            return Err(Reason::Invalid);
        }
        self.approved = Some(turn.to_owned());
        Ok(self.ticket.clone())
    }
    pub fn release_approval(&mut self, turn: &str) {
        if self.approved.as_deref() == Some(turn) {
            self.approved = None;
        }
    }
    pub fn live(&self) -> Result<(), Reason> {
        let s = self.state.lock().map_err(|_| Reason::Closed)?;
        if s.account_changed {
            return Err(Reason::AccountChanged);
        }
        if s.dead || self.tx.is_closed() {
            return Err(Reason::Closed);
        }
        Ok(())
    }
    pub fn apply_at(
        &self,
        point: Option<Arc<Point>>,
        run: &str,
        id: &str,
        mut action: Action,
    ) -> Result<Reply, Reason> {
        let mut s = self.state.lock().map_err(|_| Reason::Closed)?;
        let generation = self.generation;
        if s.account_changed {
            return Err(Reason::AccountChanged);
        }
        if let Action::Review { turn, .. } = action {
            return self
                .book
                .lock()
                .map_err(|_| Reason::Closed)?
                .review(turn, point.ok_or(Reason::Unavailable)?);
        }
        if matches!(action, Action::RequestRevision { .. }) {
            if self.mode != Mode::Execute {
                return Err(Reason::Unqualified);
            }
            let text = self
                .book
                .lock()
                .map_err(|_| Reason::Closed)?
                .revision(&action, point.as_deref().ok_or(Reason::Unavailable)?)?;
            action = Action::Send {
                run: run.into(),
                generation,
                text,
                attachments: vec![],
            };
        }
        if let Action::Reconnect { after, .. } | Action::Poll { after, .. } = action {
            s.published = s.sequence;
            let gap = s.has_gap(after);
            return Ok(Reply::Snapshot {
                run: run.into(),
                generation,
                gap,
                disconnected: s.dead || self.tx.is_closed(),
                pending_action_id: s.permission.clone(),
                catalog_revision: s.adapter.as_ref().map(|adapter| adapter.revision.clone()),
                sequence: s.sequence,
                events: s
                    .events
                    .iter()
                    .filter(|e| gap || e.sequence > after)
                    .cloned()
                    .collect(),
                session_ref: self.ticket.session_ref.clone(),
                provider_session_id: s
                    .adapter
                    .as_ref()
                    .and_then(Session::confirmed_thread)
                    .map(str::to_owned),
                turn: s.turn.clone(),
            });
        }
        if s.dead || self.tx.is_closed() {
            return Err(Reason::Closed);
        }
        if let Action::Capabilities { .. } = action {
            return Ok(Reply::Capabilities {
                items: self.ticket.profile.items.clone(),
                inventory: Box::new(Inventory {
                    version: 1,
                    run: run.into(),
                    generation,
                    project: self.ticket.project.clone(),
                    provider: self.ticket.provider,
                    source: self.ticket.profile.source.clone(),
                    agent_version: self.ticket.profile.agent_version.clone(),
                    revision: s.adapter.as_ref().map(|a| a.revision.clone()),
                    max_text_bytes: MAX_TEXT_BYTES,
                    max_frame_bytes: super::process::MAX_FRAME,
                    probe: s.adapter.as_ref().map(Session::probe).unwrap_or_default(),
                    steering: None,
                    verified_changes: None,
                    provider_limit_bytes: None,
                }),
            });
        }
        if matches!(action, Action::Catalog { .. } | Action::Reload { .. }) {
            if matches!(action, Action::Reload { .. }) {
                if s.turn.is_some() {
                    return Err(Reason::Busy);
                }
                let slot = self.tx.try_reserve().map_err(|_| Reason::Busy)?;
                let frames = s
                    .adapter
                    .as_mut()
                    .ok_or(Reason::Unavailable)?
                    .encode(&json!({"type":"reload"}))?;
                slot.send(frames);
                return Ok(Reply::Reloading);
            }
            return Ok(s
                .adapter
                .as_ref()
                .ok_or(Reason::Unavailable)?
                .catalog(self.ticket.provider, &self.ticket.project));
        }
        if s.cancelling {
            return Err(Reason::Busy);
        }
        if self.mode != Mode::Execute
            && matches!(
                action,
                Action::Permission { allow: true, .. } | Action::Invoke { .. }
            )
        {
            return Err(Reason::Unqualified);
        }
        let (turn, body) = match action {
            Action::Invoke {
                revision,
                entry,
                text,
                ..
            } => {
                if text.len() > MAX_TEXT_BYTES || s.adapter.is_none() {
                    return Err(Reason::Invalid);
                }
                if s.turn.is_some() {
                    return Err(Reason::Busy);
                }
                (
                    id.to_owned(),
                    json!({"type":"send","entry":entry,"revision":revision,"text":text}),
                )
            }
            Action::Send {
                text, attachments, ..
            } => {
                if (text.trim().is_empty() && attachments.is_empty()) || text.len() > MAX_TEXT_BYTES
                {
                    return Err(Reason::Invalid);
                }
                if s.turn.is_some() {
                    return Err(Reason::Busy);
                }
                let mut body = json!({"type":"send","text":text});
                if !attachments.is_empty() {
                    body["attachments"] = json!(attachments);
                }
                (id.to_owned(), body)
            }
            Action::Permission {
                turn,
                action_id,
                allow,
                ..
            } if s.turn.as_ref() == Some(&turn) && s.permission.as_ref() == Some(&action_id) => (
                turn,
                json!({"type":"permission","actionId":action_id,"allow":allow}),
            ),
            Action::Cancel { turn, .. } if s.turn.as_ref() == Some(&turn) => {
                (turn, json!({"type":"cancel"}))
            }
            _ => return Err(Reason::Stale),
        };
        let frame = json!({"run":run,"generation":generation,"turn":turn,"id":id,"body":body});
        let slot = self.tx.try_reserve().map_err(|_| Reason::Busy)?;
        let frames = s.outbound(frame)?;
        if body["type"] == "send" {
            self.book
                .lock()
                .map_err(|_| Reason::Closed)?
                .begin(turn.clone(), point.ok_or(Reason::Unavailable)?);
        }
        slot.send(frames);
        s.turn = Some(turn.clone());
        s.permission = None;
        s.cancelling = body["type"] == "cancel";
        Ok(Reply::Accepted { turn })
    }
}

async fn drive(
    mut child: Process,
    mut rx: mpsc::Receiver<Vec<Value>>,
    state: Arc<Mutex<Stream>>,
    run: String,
    generation: u32,
    source: Source,
    (book, mut binding): (Arc<Mutex<Book>>, Option<Binding>),
) {
    let mut deadline = None;
    let mut closing = false;
    loop {
        let end = deadline.unwrap_or_else(|| Instant::now() + GRACE);
        let mut finished = None;
        let messages = tokio::select! {
            biased;
            _=sleep_until(end), if deadline.is_some()=>break,
            msg=rx.recv(),if !closing=>{
                let mut stream=state.lock().unwrap();
                let frames=match msg {
                    Some(data)=>data,
                    None=>{
                        closing=true;
                        let Some(turn)=stream.turn.clone() else {break};
                        if deadline.is_some(){continue}
                        let Ok(frames)=stream.outbound(json!({"run":run,"generation":generation,"turn":turn,"body":{"type":"cancel"}})) else {break};
                        frames
                    }
                };
                if stream.cancelling || closing {deadline.get_or_insert_with(||Instant::now()+GRACE);}
                frames
            }
            frame=child.read()=>{
                let Ok(bytes)=frame else {break};
                let mut stream=state.lock().unwrap();
                let active=stream.turn.clone();
                let frames=match stream.inbound(&run,generation,&bytes) {
                    Ok(frames) => frames,
                    Err(Reason::AccountChanged) => {
                        stream.account_changed = true;
                        stream.events.clear();
                        stream.permission = None;
                        break;
                    }
                    Err(_) => break,
                };
                if stream.turn.is_none(){finished=active;if closing {break} deadline=None;}
                frames
            }
        };
        if let Some(turn) = finished {
            if let Ok(after) = source.capture().await {
                book.lock().unwrap().finish(&turn, after)
            }
            // Only a completed interactive turn with an adapter-confirmed thread
            // can bind history. Inspecting or polling a session is insufficient.
            if let Some(marker) = binding.as_ref() {
                let thread = {
                    let stream = state.lock().unwrap();
                    stream.events.back()
                        .filter(|event| event.turn == turn && event.kind == Kind::Completed)
                        .and_then(|_| stream.adapter.as_ref()?.confirmed_thread())
                        .map(str::to_owned)
                };
                if let Some(thread) = thread {
                    if marker.record(&thread).await {
                        binding = None;
                    }
                }
            }
        }
        let mut failed = false;
        for message in messages {
            if child.send(message.to_string().as_bytes()).await.is_err() {
                failed = true;
                break;
            }
        }
        if failed {
            break;
        }
    }
    let failed_turn;
    {
        let mut s = state.lock().unwrap();
        failed_turn = s.turn.clone();
        s.dead = true;
        if let Some(turn) = s.turn.clone() {
            let sequence = s.sequence.saturating_add(1);
            let _ = s.record(Event {
                run,
                generation,
                turn,
                sequence,
                action_id: None,
                kind: Kind::Error,
                detail: None,
                text: String::new(),
            });
        }
    }
    child.stop().await;
    if let Some(turn) = failed_turn {
        if let Ok(after) = source.capture().await {
            book.lock().unwrap().finish(&turn, after)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn pressure_preserves_decisions_and_rejects_gaps() {
        let mut s = Stream {
            turn: Some("turn".into()),
            ..Stream::default()
        };
        let e = |sequence, kind| Event {
            run: "run".into(),
            generation: 1,
            turn: "turn".into(),
            sequence,
            kind,
            action_id: Some("action".into()),
            detail: None,
            text: "x".into(),
        };
        s.record(e(1, Kind::Permission)).unwrap();
        for n in 2..500 {
            s.record(e(n, Kind::Text)).unwrap();
            if n == 64 {
                s.published = 64
            }
            if n == 65 {
                assert_eq!(s.events.back().unwrap().text, "x")
            }
        }
        assert!(s.events.len() <= HISTORY);
        assert_eq!(s.events.front().unwrap().kind, Kind::Permission);
        assert_eq!(s.events.back().unwrap().sequence, 499);
        assert_eq!(s.events.back().unwrap().text, "x".repeat(435));
        assert!(!s.has_gap(0));
        assert!(!s.has_gap(64));
        assert!(s.has_gap(500));
        assert_eq!(s.record(e(501, Kind::Completed)), Err(Reason::Protocol));
        s.record(e(500, Kind::Completed)).unwrap();
        s.record(e(500, Kind::Completed)).unwrap();
        assert_eq!(s.events.back().unwrap().kind, Kind::Completed);
        assert!(s.turn.is_none());

        // The oldest permission survives eviction of the next event.
        s.turn = Some("turn".into());
        for _ in s.events.len()..=HISTORY {
            s.published = s.sequence;
            s.record(e(s.sequence + 1, Kind::Text)).unwrap();
        }
        assert_eq!(s.events.len(), HISTORY);
        assert_eq!(s.events.front().unwrap().kind, Kind::Permission);
        assert!(s.has_gap(1));
        assert!(!s.has_gap(2));
    }
}

#[cfg(test)]
mod correlation_tests {
    use super::*;

    fn outcome(s: &mut Stream, id: Option<&str>, expected: Option<u64>) {
        let detail = s.detail(Kind::ToolResult, id.map(str::to_owned)).unwrap();
        assert_eq!(
            serde_json::to_value(detail).unwrap(),
            json!({
                "kind":"toolOutcome","toolId":id,"proposalSequence":expected,"status":"unknown"
            })
        );
    }

    #[test]
    fn only_unique_in_order_tool_ids_correlate_within_the_turn() {
        let mut s = Stream {
            turn: Some("a".into()),
            ..Stream::default()
        };
        let start = |s: &mut Stream, id: &str| {
            let detail = s.detail(Kind::ToolStart, Some(id.into())).unwrap();
            assert_eq!(
                serde_json::to_value(detail).unwrap(),
                json!({"kind":"toolProposal","toolId":id})
            );
        };
        start(&mut s, "edit");
        outcome(&mut s, None, None);
        outcome(&mut s, Some("other"), None);
        outcome(&mut s, Some("edit"), Some(1));
        outcome(&mut s, Some("edit"), None);
        start(&mut s, "other");
        outcome(&mut s, Some("other"), None);
        start(&mut s, "duplicate");
        start(&mut s, "duplicate");
        outcome(&mut s, Some("duplicate"), None);
        start(&mut s, "old");
        s.inbound(
            "run",
            1,
            br#"{"run":"run","turn":"a","generation":1,"sequence":1,"type":"completed","text":""}"#,
        )
        .unwrap();
        s.turn = Some("b".into());
        outcome(&mut s, Some("old"), None);
        assert!(s.detail(Kind::Patch, None).is_none());
        assert!(matches!(
            s.detail(Kind::Patch, Some("edit".into())),
            Some(Detail::ToolProposal { .. })
        ));
        outcome(&mut s, Some("edit"), Some(2));
    }

    #[test]
    fn command_outcomes_require_matching_evidence_and_preserve_nonzero_exit() {
        let mut stream = Stream::default();
        let completed = || {
            Some(Observation {
                command: Some("run tests".into()),
                cwd: Some("/project".into()),
                exit_code: Some(2),
                status: OutcomeStatus::Completed,
                ..Default::default()
            })
        };
        stream.detail(Kind::ToolStart, Some("cmd".into()));
        let observed = stream.observed_detail(Kind::ToolResult, Some("cmd".into()), completed());
        assert!(matches!(
            observed,
            Some(Detail::CommandStatus {
                status: OutcomeStatus::Failed,
                exit_code: Some(2),
                proposal_sequence: Some(1),
                ..
            })
        ));
        for id in ["cmd", "unmatched"] {
            let duplicate = stream.observed_detail(Kind::ToolResult, Some(id.into()), completed());
            assert!(matches!(
                duplicate,
                Some(Detail::CommandStatus {
                    status: OutcomeStatus::Unknown,
                    exit_code: None,
                    proposal_sequence: None,
                    ..
                })
            ));
        }
        let question = stream.observed_detail(
            Kind::ToolStart,
            None,
            Some(Observation {
                question: Some("Which file?".into()),
                ..Default::default()
            }),
        );
        assert!(matches!(question, Some(Detail::UserQuestion { .. })));
        assert!(stream.permission.is_none());
    }

    #[test]
    fn peer_cannot_inject_verified_evidence() {
        let mut s = Stream {
            turn: Some("a".into()),
            ..Stream::default()
        };
        let forged = br#"{"run":"run","turn":"a","generation":1,"sequence":1,"type":"patch","text":"","detail":{"kind":"verifiedChange","changeId":"fake"}}"#;
        assert_eq!(s.inbound("run", 1, forged), Err(Reason::Protocol));
        assert!(s.events.is_empty());
    }
}
