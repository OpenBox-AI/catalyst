use super::*;
use std::{cell::Cell, collections::VecDeque, panic::Location};

/// The host's own request types, so every request here is one it can read.
#[rustfmt::skip]
#[path = "../../../../desktop/src-tauri/src/workspace/wire.rs"]
#[allow(dead_code)]
mod host_wire;

const PROVIDERS: [&str; 3] = ["claude-code", "codex", "muse"];

fn id() -> String {
    thread_local!(static NEXT: Cell<u32> = const { Cell::new(0) });
    let n = NEXT.get() + 1;
    NEXT.set(n);
    format!("00000000-0000-4000-8000-{n:012}")
}

fn folder() -> Folder {
    Folder {
        project: "key".into(),
        path: "/app".into(),
    }
}

fn started(run: &str) -> Started {
    Started {
        run: run.into(),
        generation: 3,
        mode: Mode::Execute,
    }
}

/// `base` with the given fields replaced.
fn with(mut base: Value, fields: Value) -> Value {
    let Value::Object(fields) = fields else {
        panic!("expected fields")
    };
    base.as_object_mut().unwrap().extend(fields);
    base
}

fn snapshot(fields: Value) -> Value {
    with(
        json!({"kind": "snapshot", "run": "a", "generation": 3, "sequence": 0,
            "disconnected": false, "events": [], "gap": false}),
        fields,
    )
}

fn catalog(fields: Value) -> Value {
    with(
        json!({"kind": "catalog", "revision": "1", "provider": "codex", "project": "key", "entries": []}),
        fields,
    )
}

fn completion(fields: Value) -> Value {
    with(
        json!({"run": "a", "generation": 3, "sequence": 1, "turn": "first", "type": "completed", "text": ""}),
        fields,
    )
}

fn terminal(fields: Value) -> Value {
    with(
        snapshot(json!({"sequence": 1, "events": [completion(json!({}))]})),
        fields,
    )
}

fn accepted(turn: &str) -> Value {
    json!({"kind": "accepted", "turn": turn})
}

fn unsupported(reason: &str) -> Value {
    json!({"kind": "unsupported", "reason": reason})
}

fn file(name: &str, data: &str) -> Attachment {
    Attachment {
        name: name.into(),
        mime: "text/plain".into(),
        data: data.into(),
    }
}

enum Answer {
    Reply(Value),
    /// Accepts the turn under the request's own ID, as the host does.
    Accept,
    Lost,
    /// The answer arrives when the test calls `release`.
    Later,
}

/// A host that answers each request in order and records what it was asked.
struct Host {
    store: Store,
    sent: Vec<Outgoing>,
    answers: VecDeque<Answer>,
    held: VecDeque<String>,
}

impl Host {
    fn new(answers: impl IntoIterator<Item = Answer>) -> Self {
        Self {
            store: Store::new(id),
            sent: Vec::new(),
            answers: answers.into_iter().collect(),
            held: VecDeque::new(),
        }
    }

    fn replies(answers: impl IntoIterator<Item = Value>) -> Self {
        Self::new(answers.into_iter().map(Answer::Reply))
    }

    fn then(&mut self, answer: Value) -> &mut Self {
        self.answer(Answer::Reply(answer))
    }

    fn answer(&mut self, answer: Answer) -> &mut Self {
        self.answers.push_back(answer);
        self
    }

    #[track_caller]
    fn deliver(&mut self, requests: Vec<Outgoing>) {
        let caller = Location::caller();
        let mut requests = VecDeque::from(requests);
        while let Some(request) = requests.pop_front() {
            assert_readable(&request);
            self.sent.push(request.clone());
            // Nothing in a chat depends on the answer to a close it no longer owns.
            let answer = self.answers.pop_front().unwrap_or_else(|| {
                assert_eq!(request.request["action"], "close", "unanswered: {caller}");
                Answer::Reply(json!({"kind": "closed"}))
            });
            let reply = match answer {
                Answer::Reply(value) => Ok(value),
                Answer::Accept => Ok(accepted(request.request["id"].as_str().unwrap())),
                Answer::Lost => Err(()),
                Answer::Later => {
                    self.held.push_back(request.ticket);
                    continue;
                }
            };
            requests.extend(self.store.receive(&request.ticket, reply));
        }
    }

    #[track_caller]
    fn release(&mut self, reply: Value) {
        let ticket = self.held.pop_front().expect("a held request");
        let out = self.store.receive(&ticket, Ok(reply));
        self.deliver(out);
    }

    #[track_caller]
    fn add(&mut self, run: &str, provider: &str, draft: Draft) {
        let out = self
            .store
            .add(started(run), folder(), provider, draft, None);
        self.deliver(out);
    }

    #[track_caller]
    fn refresh(&mut self) {
        let out = self.store.refresh("a");
        self.deliver(out);
    }

    #[track_caller]
    fn reconnect(&mut self) {
        let out = self.store.reconnect("a");
        self.deliver(out);
    }

    #[track_caller]
    fn send(&mut self) {
        let out = self.store.send("a");
        self.deliver(out);
    }

    #[track_caller]
    fn act(&mut self, act: Act) {
        let out = self.store.act("a", act);
        self.deliver(out);
    }

    #[track_caller]
    fn execute(&mut self, turn: &str, text: &str) {
        let out = self.store.execute_plan("a", turn, text);
        self.deliver(out);
    }

    #[track_caller]
    fn revise(&mut self, input: Revision) {
        let out = self.store.request_revision("a", input);
        self.deliver(out);
    }

    fn queue(&mut self, text: &str) {
        self.store.edit("a", Draft::new(text));
        self.store.enqueue("a");
    }

    fn row(&self) -> &Row {
        self.store.row("a").unwrap()
    }

    fn queued(&self) -> Vec<&str> {
        self.row()
            .queue
            .iter()
            .map(|item| item.draft.text.as_str())
            .collect()
    }

    fn actions(&self) -> Vec<&str> {
        self.sent
            .iter()
            .map(|sent| sent.request["action"].as_str().unwrap())
            .collect()
    }

    fn sends(&self) -> usize {
        self.actions().iter().filter(|a| **a == "send").count()
    }

    fn sent_id(&self, index: usize) -> &str {
        self.sent[index].request["id"].as_str().unwrap()
    }
}

// The envelope checks the host makes before it reads the action.
#[track_caller]
fn assert_readable(sent: &Outgoing) {
    let mut request = sent.request.clone();
    let fields = request.as_object_mut().unwrap();
    // A comment uses this name for the reviewed snapshot instead.
    if fields["action"] != "requestRevision" {
        assert_eq!(fields.remove("version"), Some(json!(1)));
    }
    assert_eq!(fields.remove("id"), Some(json!(sent.ticket)));
    assert_eq!(fields["run"], sent.run);
    if let Err(problem) = serde_json::from_value::<host_wire::Action>(request) {
        panic!("the host cannot read {}: {problem}", sent.request);
    }
}

fn permission(action_id: &str) -> Act {
    Act::Permission {
        generation: 3,
        turn: "t".into(),
        action_id: action_id.into(),
        allow: true,
    }
}

fn cancel(turn: &str) -> Act {
    Act::Cancel {
        generation: 3,
        turn: turn.into(),
    }
}

/// A working chat with two messages waiting.
fn queued_chat(provider: &str) -> Host {
    let mut host = Host::replies([
        snapshot(json!({"turn": "first"})),
        catalog(json!({"provider": provider})),
    ]);
    host.add("a", provider, Draft::default());
    host.refresh();
    host.queue("next");
    host.queue("later");
    host
}

/// A chat whose first turn proposed a complete plan.
fn planned_chat() -> Host {
    let mut host = Host::replies([
        accepted("first"),
        snapshot(json!({"sequence": 3, "events": [
            completion(json!({"type": "text", "text": "First "})),
            completion(json!({"type": "text", "sequence": 2, "text": "plan"})),
            completion(json!({"sequence": 3})),
        ]})),
        catalog(json!({})),
    ]);
    let started = Started {
        mode: Mode::Plan,
        ..started("a")
    };
    let out = host.store.add(
        started,
        folder(),
        "codex",
        Draft::new("Propose"),
        Some("Test".into()),
    );
    host.deliver(out);
    host.refresh();
    host
}

fn comment() -> Revision {
    Revision {
        turn: None,
        version: "snapshot".into(),
        path: "src/notes.ts".into(),
        line: 2,
        side: Side::After,
        text: "Revise this".into(),
    }
}

#[test]
fn keeps_one_first_send_in_flight_and_preserves_a_rejected_draft_across_sessions() {
    let mut host = Host::new([Answer::Later]);
    host.add("a", "codex", Draft::new("Review"));
    host.add("a", "codex", Draft::new("Duplicate"));
    host.send();
    host.add("b", "claude-code", Draft::default());
    host.store.edit("b", Draft::new("Other"));
    host.release(unsupported("busy"));
    assert_eq!(host.sent.len(), 1);
    let drafts: Vec<_> = host.store.rows().iter().map(|r| &r.draft.text).collect();
    assert_eq!(drafts, ["Other", "Review"]);
    assert!(host.row().error.as_ref().unwrap().contains("busy"));
}

#[test]
fn ignores_stale_reads_during_send_and_refreshes_idle_catalog_revisions_without_a_turn() {
    let mut host = Host::new([
        Answer::Later,
        Answer::Reply(accepted("first")),
        Answer::Reply(snapshot(json!({}))),
        Answer::Reply(catalog(json!({}))),
        Answer::Reply(snapshot(json!({"catalogRevision": "2"}))),
        Answer::Reply(catalog(json!({"revision": "2"}))),
    ]);
    host.add("a", "codex", Draft::default());
    host.refresh();
    host.store.edit("a", Draft::new("hello"));
    host.send();
    host.release(snapshot(json!({})));
    assert_eq!(host.row().turn.as_deref(), Some("first"));
    host.refresh();
    host.refresh();
    assert_eq!(host.row().catalog.as_ref().unwrap().revision, "2");
}

#[test]
fn binds_one_permission_to_its_run_and_turn_and_rejects_cross_project_catalogs() {
    let mut host = Host::replies([
        accepted("t"),
        snapshot(json!({"turn": "t", "pendingActionId": "edit"})),
        catalog(json!({"project": "other"})),
        accepted("t"),
    ]);
    host.add("a", "codex", Draft::new("Update README"));
    host.refresh();
    assert_eq!(host.row().catalog, None);
    host.act(permission("expired"));
    assert_eq!(host.sent.len(), 3);
    let once = host.store.act("a", permission("edit"));
    assert_eq!(host.store.act("a", permission("edit")), []);
    host.deliver(once);
    assert_eq!(host.sent.len(), 4);
    assert_eq!(
        host.sent[3].request,
        json!({"version": 1, "id": host.sent_id(3), "action": "permission", "run": "a",
            "generation": 3, "turn": "t", "actionId": "edit", "allow": true})
    );
}

#[test]
fn reconnects_only_to_the_original_run_and_prevents_stale_cancellations_and_permissions() {
    let active = snapshot(json!({"turn": "first", "pendingActionId": "edit",
        "providerSessionId": "native", "sessionRef": "record"}));
    let mut host = Host::replies([
        with(active.clone(), json!({"disconnected": true})),
        with(active.clone(), json!({"generation": 4})),
        active,
        catalog(json!({})),
        accepted("first"),
    ]);
    host.add("a", "codex", Draft::default());
    host.refresh();
    host.act(cancel("first"));
    host.reconnect();
    assert!(host.row().disconnected);
    assert_eq!(host.row().session_ref.as_deref(), Some("record"));
    assert_eq!(host.row().provider_session_id.as_deref(), Some("native"));
    assert_eq!(
        host.sent.last().unwrap().request,
        json!({"version": 1, "id": host.sent_id(1), "action": "reconnect", "run": "a",
            "generation": 3, "after": 0})
    );
    host.reconnect();
    host.act(cancel("old"));
    host.act(Act::Permission {
        generation: 2,
        turn: "first".into(),
        action_id: "edit".into(),
        allow: true,
    });
    assert_eq!(host.sent.len(), 4);
    host.act(cancel("first"));
    host.act(cancel("first"));
    assert_eq!(host.sent.len(), 5);
    assert!(host.row().cancelling);
}

#[test]
fn reconciles_uncertain_delivery_only_with_matching_native_evidence_and_never_retries() {
    let mut host = Host::replies([
        unsupported("ambiguous"),
        snapshot(json!({})),
        catalog(json!({})),
    ]);
    host.add("a", "codex", Draft::new("Inspect"));
    let turn = host.sent_id(0).to_owned();
    host.refresh();
    host.send();
    assert_eq!(host.row().uncertain_turn.as_ref(), Some(&turn));
    host.then(terminal(
        json!({"events": [completion(json!({"turn": turn}))]}),
    ));
    host.refresh();
    assert_eq!(host.row().uncertain_turn, None);
    assert_eq!(host.row().draft.text, "");
    assert_eq!(host.row().messages.len(), 1);
    assert_eq!(host.actions(), ["send", "poll", "catalog", "poll"]);
}

#[test]
fn requires_a_current_snapshot_after_lost_reads_or_a_stale_permission() {
    let active = snapshot(json!({"turn": "t", "pendingActionId": "edit"}));
    let mut host = Host::new([
        Answer::Reply(active.clone()),
        Answer::Reply(catalog(json!({}))),
        Answer::Lost,
        Answer::Reply(active),
        Answer::Reply(unsupported("stale")),
        Answer::Reply(snapshot(json!({}))),
    ]);
    host.add("a", "codex", Draft::default());
    host.refresh();
    host.refresh();
    host.act(permission("edit"));
    assert_eq!(host.sent.len(), 3);
    host.refresh();
    host.act(permission("edit"));
    host.act(permission("edit"));
    assert_eq!(host.sent.len(), 5);
    host.refresh();
    assert_eq!(host.row().pending, None);
}

#[test]
fn clears_all_transient_data_on_account_change_and_invalidates_in_flight_replies() {
    let mut host = Host::new([Answer::Later, Answer::Reply(unsupported("accountChanged"))]);
    host.add("a", "codex", Draft::new("private"));
    host.add("b", "codex", Draft::new("also private"));
    assert!(host.store.rows().is_empty());
    assert_eq!(host.actions(), ["send", "send", "close", "close"]);
    let again = Started {
        generation: 4,
        ..started("a")
    };
    let out = host
        .store
        .add(again, folder(), "codex", Draft::default(), None);
    host.deliver(out);
    host.release(accepted("late"));
    assert_eq!(host.row().messages, []);
    assert_eq!(host.row().turn, None);
}

#[test]
fn preserves_the_last_verified_identifiers_when_reconnect_returns_others() {
    for mismatch in [
        json!({"providerSessionId": "different"}),
        json!({"sessionRef": "different"}),
    ] {
        let last = snapshot(json!({"sessionRef": "record", "providerSessionId": "native"}));
        let other = with(
            last.clone(),
            json!({"sequence": 7, "pendingActionId": "wrong"}),
        );
        let mut host = Host::replies([
            with(last, json!({"disconnected": true})),
            with(other, mismatch.clone()),
        ]);
        host.add("a", "codex", Draft::default());
        host.refresh();
        host.reconnect();
        let row = host.row();
        assert!(row.disconnected, "{mismatch}");
        assert_eq!(row.sequence, 0);
        assert_eq!(row.session_ref.as_deref(), Some("record"));
        assert_eq!(row.provider_session_id.as_deref(), Some("native"));
        assert_eq!(row.pending, None);
    }
}

#[test]
fn pins_the_first_verified_record_and_clears_every_draft_when_foreground_identity_changes() {
    let mut host = Host::replies([
        snapshot(json!({"providerSessionId": "confirmed"})),
        catalog(json!({})),
        unsupported("accountChanged"),
    ]);
    host.add("a", "codex", Draft::default());
    host.refresh();
    host.store.bind("a", 3, "wrong", "unverified");
    assert_eq!(host.row().session_ref, None);
    host.store.bind("a", 3, "confirmed", "verified");
    host.store.bind("a", 3, "confirmed", "replacement");
    assert_eq!(host.row().session_ref.as_deref(), Some("verified"));
    host.store.edit("a", Draft::new("Private draft"));
    let out = host.store.verify_accounts();
    host.deliver(out);
    assert!(host.store.rows().is_empty());
    assert_eq!(host.actions(), ["poll", "catalog", "reconnect", "close"]);
}

#[test]
fn rechecks_a_disconnected_account() {
    let mut host = Host::new([
        Answer::Reply(snapshot(json!({"disconnected": true}))),
        Answer::Later,
    ]);
    host.add("a", "codex", Draft::default());
    host.refresh();
    let out = host.store.verify_accounts();
    host.deliver(out);
    host.release(unsupported("accountChanged"));
    assert_eq!(host.actions()[1], "reconnect");
    assert!(host.store.rows().is_empty());
}

#[test]
fn does_not_skip_the_foreground_check_when_a_read_is_in_flight() {
    let mut host = Host::new([Answer::Later, Answer::Reply(unsupported("accountChanged"))]);
    host.add("a", "codex", Draft::default());
    host.refresh();
    let out = host.store.verify_accounts();
    host.deliver(out);
    assert_eq!(host.actions()[1], "reconnect");
    host.release(snapshot(json!({})));
    assert!(host.store.rows().is_empty());
}

#[test]
fn rejects_reordered_duplicate_and_foreign_event_batches_before_accepting_a_turn_outcome() {
    let first = completion(json!({"turn": "t", "type": "text", "text": "part"}));
    let last = completion(json!({"turn": "t", "sequence": 2}));
    let foreign = with(first.clone(), json!({"run": "b"}));
    for events in [
        json!([last, first]),
        json!([first, first, last]),
        json!([foreign, last]),
        json!([first]),
    ] {
        let mut host = Host::replies([snapshot(json!({"sequence": 2, "events": events}))]);
        host.add("a", "codex", Draft::default());
        host.refresh();
        assert_eq!(host.row().sequence, 0, "{events}");
        assert_eq!(host.row().events, []);
        assert!(host.row().disconnected);
    }
}

#[test]
fn replaces_evicted_history_with_the_retained_window_and_accepts_coalesced_text() {
    let event = |sequence: u64, text: &str| {
        completion(json!({"turn": "t", "type": "text", "sequence": sequence, "text": text}))
    };
    let mut host = Host::replies([
        snapshot(json!({"sequence": 2, "events": [event(1, "part"), event(2, "part")]})),
        catalog(json!({})),
        snapshot(
            json!({"gap": true, "sequence": 8, "events": [event(2, "part"), event(8, "combined")]}),
        ),
    ]);
    host.add("a", "codex", Draft::default());
    host.refresh();
    host.refresh();
    assert!(host.row().gap);
    assert_eq!(host.row().sequence, 8);
    let seen: Vec<_> = host
        .row()
        .events
        .iter()
        .map(|e| (e.sequence, e.text.as_str()))
        .collect();
    assert_eq!(seen, [(2, "part"), (8, "combined")]);
}

#[test]
fn keeps_attachments_intact_through_rejection_and_a_deliberate_retry() {
    for provider in PROVIDERS {
        let mut host = Host::replies([unsupported("invalid"), accepted("ok")]);
        let draft = Draft {
            attachments: vec![file("log.txt", "failed")],
            ..Draft::default()
        };
        host.add("a", provider, draft.clone());
        assert_eq!(host.row().draft, draft);
        host.send();
        assert_eq!(host.sent.len(), 2);
        assert_eq!(
            host.sent[1].request,
            json!({"version": 1, "id": host.sent_id(1), "action": "send", "run": "a", "generation": 3,
                "text": "", "attachments": [{"name": "log.txt", "mime": "text/plain", "data": "failed"}]})
        );
        assert_eq!(
            host.row().messages,
            [Message {
                turn: "ok".into(),
                text: String::new(),
                skill: false,
                attachments: draft.attachments,
            }]
        );
        assert_eq!(host.row().draft, Draft::default());
    }
}

#[test]
fn sends_each_follow_up_once_after_its_own_completion_without_replacing_the_draft() {
    for provider in PROVIDERS {
        let mut host = queued_chat(provider);
        let draft = Draft {
            attachments: vec![file("other", "unshared")],
            ..Draft::new("not queued")
        };
        host.store.edit("a", draft.clone());
        host.then(terminal(json!({}))).answer(Answer::Accept);
        let once = host.store.refresh("a");
        assert_eq!(host.store.refresh("a"), []);
        host.deliver(once);
        assert_eq!(host.sent[3].request["action"], "send");
        assert_eq!(host.sent[3].request["text"], "next");
        assert_eq!(host.sent[3].request.get("attachments"), None);
        assert_eq!(host.row().draft, draft);
        assert_eq!(host.queued(), ["later"]);
        let turn = host.row().turn.clone().unwrap();
        assert_eq!(host.row().last_queued_turn.as_ref(), Some(&turn));
        host.then(terminal(json!({"turn": turn, "events": []})))
            .then(terminal(json!({"sequence": 2,
                "events": [completion(json!({"turn": turn, "sequence": 2}))]})))
            .answer(Answer::Accept);
        host.refresh();
        host.refresh();
        assert_eq!(host.sends(), 2);
        let sent: Vec<_> = host.row().messages.iter().map(|m| &m.text).collect();
        assert_eq!(sent, ["next", "later"]);
        assert_eq!(host.row().queue, []);
        assert_eq!(host.row().draft, draft);
    }
}

#[test]
fn bounds_queues_per_run_and_pauses_editing_while_preserving_the_selected_attachment() {
    let mut host = queued_chat("codex");
    host.store.edit(
        "a",
        Draft {
            attachments: vec![file("@a.txt:1", "chosen")],
            ..Draft::new("review")
        },
    );
    host.store.enqueue("a");
    let id = host.row().queue[2].id.clone();
    host.store.change_queued("a", &id, QueueChange::Up);
    host.store.change_queued("a", &id, QueueChange::Up);
    let second = host.row().queue[1].id.clone();
    host.store.change_queued("a", &second, QueueChange::Remove);
    host.store
        .change_queued("a", &id, QueueChange::Text("changed".into()));
    for i in 0..7 {
        host.queue(&format!("more {i}"));
    }
    assert_eq!(host.row().queue.len(), 8);
    assert_eq!(host.row().draft.text, "more 6");
    assert_eq!(
        host.row().error.as_deref(),
        Some("Too many messages waiting. Remove one, or wait for Codex to finish.")
    );
    host.then(terminal(json!({})));
    host.refresh();
    assert_eq!(host.sent.len(), 3);
    host.answer(Answer::Accept);
    let once = host.store.resume_queue("a");
    assert_eq!(host.store.resume_queue("a"), []);
    host.deliver(once);
    assert_eq!(host.sent.len(), 4);
    assert_eq!(host.sent[3].request["text"], "changed");
    assert_eq!(host.sent[3].request["attachments"][0]["data"], "chosen");
    assert_eq!(host.row().draft.text, "more 6");
}

#[test]
fn pauses_on_missing_conflicting_or_unsafe_completion_evidence() {
    let mut replies = vec![
        snapshot(json!({})),
        terminal(json!({"gap": true})),
        terminal(json!({"disconnected": true})),
        terminal(json!({"pendingActionId": "edit"})),
        terminal(json!({"generation": 4})),
        terminal(json!({"events": [completion(json!({"turn": "other"}))]})),
    ];
    for kind in ["cancelled", "error", "permission", "completed"] {
        replies.push(terminal(json!({"sequence": 2, "events": [
            completion(json!({"type": kind})), completion(json!({"sequence": 2}))]})));
    }
    for reply in replies {
        let mut host = queued_chat("codex");
        host.then(reply.clone());
        host.refresh();
        assert!(host.row().queue_paused, "{reply}");
        assert_eq!(host.row().queue.len(), 2);
        assert_eq!(host.sent.len(), 3);
    }
}

#[test]
fn never_replays_a_queued_send_after_a_lost_acknowledgement_or_matching_late_evidence() {
    let mut host = queued_chat("codex");
    host.then(terminal(json!({}))).answer(Answer::Lost);
    host.refresh();
    let turn = host.sent_id(3).to_owned();
    assert_eq!(host.row().uncertain_turn.as_ref(), Some(&turn));
    assert_eq!(host.queued(), ["later"]);
    let out = host.store.resume_queue("a");
    host.deliver(out);
    host.then(terminal(json!({"sequence": 2,
        "events": [completion(json!({"turn": turn, "sequence": 2}))]})));
    host.refresh();
    assert_eq!(host.row().uncertain_turn, None);
    assert!(host.row().queue_paused);
    assert_eq!(host.sends(), 1);
}

#[test]
fn pauses_on_reconnect_stop_changed_catalog_or_a_rejected_attachment() {
    for signal in ["reconnect", "cancel", "revision", "projectChanged"] {
        let mut host = queued_chat("codex");
        if signal == "cancel" {
            host.then(accepted("first"));
            host.act(cancel("first"));
        }
        if signal == "revision" {
            host.then(terminal(json!({"catalogRevision": "2"})))
                .then(catalog(json!({"revision": "2"})));
        } else {
            host.then(terminal(json!({})));
        }
        if signal == "projectChanged" {
            host.then(unsupported("projectChanged"));
        }
        if signal == "reconnect" {
            host.reconnect();
        } else {
            host.refresh();
        }
        assert!(host.row().queue_paused, "{signal}");
        assert_eq!(host.queued()[0], "next");
        assert_eq!(host.sends(), usize::from(signal == "projectChanged"));
    }
}

#[test]
fn uses_the_live_queue_after_a_slow_poll_and_never_sends_a_removed_draft() {
    let mut host = queued_chat("codex");
    host.answer(Answer::Later);
    host.refresh();
    let first = host.row().queue[0].id.clone();
    host.store.change_queued("a", &first, QueueChange::Remove);
    let second = host.row().queue[0].id.clone();
    host.store
        .change_queued("a", &second, QueueChange::Text("editing".into()));
    host.release(terminal(json!({})));
    assert_eq!(host.sent.len(), 3);
    assert!(host.row().queue_paused);
    assert_eq!(host.queued(), ["editing"]);
}

#[test]
fn retires_a_mismatched_queued_acknowledgement_without_treating_it_as_accepted() {
    let mut host = queued_chat("codex");
    host.then(terminal(json!({}))).then(accepted("foreign"));
    host.refresh();
    assert!(host.row().queue_paused);
    assert_eq!(host.row().uncertain_turn.as_deref(), Some(host.sent_id(3)));
    assert_eq!(host.row().turn, None);
    assert_eq!(host.queued(), ["later"]);
}

#[test]
fn cannot_release_another_runs_queue_or_retain_it_after_account_invalidation() {
    let mut host = queued_chat("codex");
    host.add("b", "muse", Draft::default());
    host.then(terminal(
        json!({"run": "b", "events": [completion(json!({"run": "b"}))]}),
    ))
    .then(catalog(json!({"provider": "muse"})));
    let out = host.store.refresh("b");
    host.deliver(out);
    assert_eq!(host.store.rows()[0].run, "b");
    assert_eq!(host.store.rows()[1].queue.len(), 2);
    assert_eq!(host.sends(), 0);
    host.then(unsupported("accountChanged"));
    host.refresh();
    assert!(host.store.rows().is_empty());
}

#[test]
fn executes_only_an_explicitly_approved_current_plan_once_under_a_new_run() {
    let mut host = planned_chat();
    host.execute("old", "obsolete");
    host.execute("first", " ");
    host.execute("first", &"é".repeat(32769));
    assert_eq!(host.sent.len(), 3);
    assert_eq!(completed_plan(host.row()).unwrap().text, "First plan");
    let text = "  Edited plan\nOnly this file.\n";
    host.then(json!({"kind": "started", "run": "b", "generation": 4, "mode": "execute"}));
    let once = host.store.execute_plan("a", "first", text);
    assert_eq!(host.store.execute_plan("a", "first", text), []);
    host.deliver(once);
    host.execute("first", text);
    assert_eq!(host.sent.len(), 4);
    assert_eq!(
        host.sent[3].request,
        json!({"version": 1, "id": host.sent_id(3), "action": "executePlan", "run": "a",
            "generation": 3, "turn": "first", "text": text})
    );
    let next = &host.store.rows()[0];
    assert_eq!((next.run.as_str(), next.generation), ("b", 4));
    assert_eq!(
        (next.mode, next.provider.as_str()),
        (Mode::Execute, "codex")
    );
    assert_eq!(next.folder, folder());
    assert_eq!(next.account.as_deref(), Some("Test"));
    assert_eq!(next.turn.as_deref(), Some(host.sent_id(3)));
    assert_eq!(
        next.messages,
        [Message {
            turn: host.sent_id(3).into(),
            text: text.into(),
            skill: false,
            attachments: vec![],
        }]
    );
    assert_eq!(
        host.store.rows()[1].executed_plan,
        Some(ExecutedPlan {
            turn: "first".into(),
            run: "b".into(),
        })
    );
}

#[test]
fn blocks_a_previous_revision_when_a_new_turn_starts_or_the_execution_reply_is_uncertain() {
    let mut host = planned_chat();
    host.then(accepted("second"));
    host.store.edit("a", Draft::new("Revise"));
    host.send();
    host.execute("first", "obsolete");
    assert_eq!(host.sent.len(), 4);
    let mut host = planned_chat();
    host.answer(Answer::Lost);
    host.execute("first", "approved");
    host.execute("first", "approved");
    assert_eq!(host.row().uncertain_plan.as_deref(), Some("first"));
    assert_eq!(host.sent.len(), 4);
}

#[test]
fn cleans_up_a_late_execution_acknowledgement_after_account_disposal() {
    let mut host = planned_chat();
    host.answer(Answer::Later);
    host.execute("first", "approved");
    let out = host.store.dispose();
    host.deliver(out);
    host.release(json!({"kind": "started", "run": "new", "generation": 4}));
    assert!(host.store.rows().is_empty());
    let last = &host.sent.last().unwrap().request;
    assert_eq!(
        (&last["action"], &last["run"], &last["generation"]),
        (&json!("close"), &json!("new"), &json!(4))
    );
}

#[test]
fn binds_a_revision_to_its_run_and_preserves_the_unsent_draft() {
    for provider in PROVIDERS {
        let mut host = Host::new([Answer::Accept]);
        host.add("a", provider, Draft::default());
        host.store.edit("a", Draft::new("Unsent"));
        host.revise(comment());
        assert_eq!(host.row().turn.as_deref(), Some(host.sent_id(0)));
        host.revise(comment());
        assert_eq!(host.sent.len(), 1);
        assert_eq!(
            host.sent[0].request,
            json!({"version": "snapshot", "id": host.sent_id(0), "action": "requestRevision",
                "run": "a", "generation": 3, "path": "src/notes.ts", "line": 2, "side": "after",
                "text": "Revise this"})
        );
        assert_eq!(host.row().draft.text, "Unsent");
        let message = host.row().messages.last().unwrap();
        assert_eq!(message.turn, host.sent_id(0));
        assert_eq!(
            message.text,
            "{\"path\":\"src/notes.ts\",\"side\":\"after\",\"line\":2,\"version\":\"snapshot\"}\nRevise this"
        );
    }
}

#[test]
fn prevents_duplicate_comments_after_a_lost_revision_acknowledgement() {
    let mut host = Host::new([Answer::Lost]);
    host.add("a", "codex", Draft::default());
    host.revise(comment());
    assert_eq!(host.row().uncertain_turn.as_deref(), Some(host.sent_id(0)));
    host.revise(comment());
    assert_eq!(host.sent.len(), 1);
}

#[test]
fn allows_explicit_approval_again_after_a_definite_launch_refusal() {
    let mut host = planned_chat();
    host.then(unsupported("busy"))
        .then(json!({"kind": "started", "run": "b", "generation": 4, "mode": "execute"}));
    host.execute("first", "approved");
    assert_eq!(host.sent.len(), 4);
    assert_eq!(
        host.row().plan_failure.as_ref().unwrap().message,
        "The agent is busy. Try again shortly."
    );
    host.execute("first", "revised");
    assert_eq!(host.row().executed_plan.as_ref().unwrap().run, "b");
    assert_eq!(host.sent.len(), 5);
}

#[test]
fn a_late_reply_after_disposal_or_a_repeated_ticket_changes_nothing() {
    let mut host = Host::replies([accepted("ok")]);
    host.add("a", "codex", Draft::new("Review"));
    let before = host.row().clone();
    let ticket = host.sent[0].ticket.clone();
    for ticket in [ticket.as_str(), "unknown"] {
        let out = host
            .store
            .receive(ticket, Ok(unsupported("accountChanged")));
        assert_eq!(out, []);
    }
    assert_eq!(host.row().messages, before.messages);
    assert_eq!(host.row().turn, before.turn);

    for reply in [Ok(accepted("late")), Err(()), Ok(snapshot(json!({})))] {
        let mut store = Store::new(id);
        let sent = store.add(started("a"), folder(), "codex", Draft::new("Review"), None);
        assert_eq!(store.dispose().len(), 1);
        assert_eq!(store.receive(&sent[0].ticket, reply), []);
        assert!(store.rows().is_empty());
    }
}

#[test]
fn a_draft_edited_during_delivery_is_kept_even_when_the_text_is_the_same() {
    for answer in [Some(accepted("ok")), None] {
        let mut host = Host::new([Answer::Later]);
        host.add("a", "codex", Draft::new("Review"));
        host.store.edit("a", Draft::new("Review"));
        let ticket = host.held.pop_front().unwrap();
        assert_eq!(host.store.receive(&ticket, answer.ok_or(())), []);
        assert_eq!(host.row().draft.text, "Review");
        assert_eq!(host.row().messages.len(), 1);
    }
}

#[test]
fn an_unreadable_reply_to_a_send_is_uncertain_and_is_not_sent_again() {
    let mut host = Host::replies([json!({"kind": "accepted"})]);
    host.add("a", "codex", Draft::new("Review"));
    assert_eq!(host.row().uncertain_turn.as_deref(), Some(host.sent_id(0)));
    host.store.edit("a", Draft::new("Review"));
    host.send();
    assert_eq!(host.sent.len(), 1);
}

#[test]
fn a_chosen_command_is_invoked_with_its_arguments_and_catalog_revision() {
    let entry = json!({"id": "codex$review", "trigger": "$", "label": "review", "description": "",
        "source": "", "hint": "", "enabled": true});
    let mut host = Host::replies([
        snapshot(json!({})),
        catalog(json!({"entries": [entry]})),
        unsupported("stale"),
    ]);
    host.add("a", "codex", Draft::default());
    host.refresh();
    host.store.edit("a", Draft::new("$review this"));
    host.send();
    assert_eq!(
        host.row().error.as_deref(),
        Some("Select a command or skill from the suggestions before sending.")
    );
    let chosen = Draft {
        selection: Some(Selection {
            entry: "codex$review".into(),
            revision: "1".into(),
            start: 0,
            end: 7,
        }),
        ..Draft::new("$review")
    };
    host.store.edit(
        "a",
        chosen.edited("$review this").edited("Đọc $review this"),
    );
    host.send();
    assert_eq!(
        host.sent[2].request,
        json!({"version": 1, "id": host.sent_id(2), "action": "invoke", "run": "a", "generation": 3,
            "entry": "codex$review", "revision": "1", "text": "Đọc this"})
    );
    // A stale choice needs a fresh catalog before it can be sent again.
    assert_eq!(host.row().catalog, None);
    host.send();
    assert_eq!(host.sent.len(), 3);
    assert_eq!(
        host.row().error.as_deref(),
        Some("This choice changed or is unavailable. Select it again.")
    );
    assert_eq!(chosen.edited("$explain").selection, None);
}

#[test]
fn drafts_that_cannot_be_sent_explain_why() {
    let long = "a".repeat(65537);
    let attached = |name: &str, data: &str, count: usize| Draft {
        attachments: vec![file(name, data); count],
        ..Draft::default()
    };
    let mut host = Host::new([]);
    host.add("a", "codex", Draft::default());
    for (draft, problem) in [
        (
            Draft::new(" \u{feff}\n"),
            "Enter a message or attach a file.",
        ),
        (
            Draft::new("See @src/a.rs:2-4"),
            "Check the linked file before sending.",
        ),
        (attached("a", "b", 9), "Attach up to eight items at a time."),
        (
            attached("a", "", 1),
            "Files can’t be empty, and names must be shorter.",
        ),
        (
            attached("a", &long, 2),
            "The message is too large. Remove an attachment or select a smaller area.",
        ),
        (
            Draft::new(long.clone()),
            "Shorten the message to 64 KiB or less.",
        ),
        (
            Draft {
                preparing: true,
                ..Draft::new("Hi")
            },
            "Finish reviewing attachments before sending.",
        ),
        (
            Draft {
                text: "/compact".into(),
                ..attached("a", "b", 1)
            },
            "Send attachments separately from commands and skills.",
        ),
        (
            Draft::new("$one $two"),
            "Choose only one command or skill per message.",
        ),
    ] {
        host.store.edit("a", draft);
        host.send();
        assert_eq!(host.row().error.as_deref(), Some(problem));
    }
    for text in [
        "Costs $5",
        "see /usr/bin",
        "~~~\n$review\n~~~",
        "me@example.org",
    ] {
        assert!(
            draft::validate(host.row(), &Draft::new(text)).is_ok(),
            "{text}"
        );
    }
    let literal = Draft {
        literal_references: true,
        ..Draft::new("Ask @someone")
    };
    assert!(draft::validate(host.row(), &literal).is_ok());
    assert_eq!(host.sent, []);
}

#[test]
fn account_checks_run_one_at_a_time_and_wait_for_a_write_to_end() {
    let mut host = Host::new([Answer::Later, Answer::Later]);
    for run in ["b", "c"] {
        host.add(run, "codex", Draft::default());
    }
    host.add("a", "codex", Draft::new("Review"));
    let out = host.store.verify_accounts();
    host.deliver(out);
    let runs = |host: &Host| host.sent.iter().map(|s| s.run.clone()).collect::<Vec<_>>();
    assert_eq!(runs(&host), ["a", "c"]);
    // The write to "a" ends and its delayed check starts.
    host.answer(Answer::Later);
    host.release(accepted("first"));
    assert_eq!(runs(&host), ["a", "c", "a"]);
    assert_eq!(host.actions(), ["send", "reconnect", "reconnect"]);
    // Only once "c" has been checked does "b" start.
    host.answer(Answer::Later);
    host.release(snapshot(json!({"run": "c", "disconnected": true})));
    assert_eq!(runs(&host), ["a", "c", "a", "b"]);
}

#[test]
fn reload_and_close_name_their_run_and_apply_only_to_an_answered_request() {
    let mut host = Host::replies([
        snapshot(json!({})),
        catalog(json!({})),
        json!({"kind": "reloading"}),
    ]);
    host.add("a", "codex", Draft::default());
    host.refresh();
    host.act(Act::Reload);
    assert_eq!(host.row().catalog, None);
    assert_eq!(
        host.sent[2].request,
        json!({"version": 1, "id": host.sent_id(2), "action": "reload", "run": "a", "generation": 3})
    );
    host.answer(Answer::Lost);
    host.act(Act::Close);
    assert!(host.row().refreshing_failed);
    host.act(Act::Reload);
    assert_eq!(host.sent.len(), 4);
    host.then(unsupported("closed"));
    host.act(Act::Close);
    assert!(host.store.rows().is_empty());
    assert_eq!(
        host.sent[4].request,
        json!({"version": 1, "id": host.sent_id(4), "action": "close", "run": "a", "generation": 3})
    );
}

#[test]
fn a_planning_chat_can_refuse_an_action_but_never_allow_it() {
    let mut host = Host::replies([
        snapshot(json!({"turn": "t", "pendingActionId": "edit"})),
        catalog(json!({})),
        accepted("t"),
    ]);
    let plan = Started {
        mode: Mode::Plan,
        ..started("a")
    };
    let out = host
        .store
        .add(plan, folder(), "codex", Draft::default(), None);
    host.deliver(out);
    host.refresh();
    host.act(permission("edit"));
    assert_eq!(host.sent.len(), 2);
    host.act(Act::Permission {
        generation: 3,
        turn: "t".into(),
        action_id: "edit".into(),
        allow: false,
    });
    assert_eq!(host.sent[2].request["allow"], false);
    assert_eq!(host.row().pending, None);
}
