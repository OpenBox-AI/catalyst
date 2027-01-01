//! What each answer from the host changes. A missing reply means the outcome
//! is unknown.
use super::*;

/// What follows a read: whether to fetch the catalog first, and whether the agent
/// finished cleanly enough to receive the next queued message.
#[derive(Default)]
pub(super) struct Read {
    pub catalog: bool,
    pub release: bool,
}

fn differs(known: Option<&String>, reported: Option<&String>) -> bool {
    matches!((known, reported), (Some(a), Some(b)) if a != b)
}

impl Store {
    pub(super) fn snapshot(&mut self, op: &Op, reply: Option<Reply>) -> Read {
        let Some(row) = self.row_mut(&op.run) else {
            return Read::default();
        };
        let reply = match reply {
            Some(Reply::Snapshot(reply)) => *reply,
            Some(other) => {
                let closed = other.refused(Reason::Closed);
                row.refreshing_failed = !closed;
                row.disconnected |= closed;
                row.fail(explanation(&other));
                return Read::default();
            }
            None => {
                row.refreshing_failed = true;
                row.pause();
                return Read::default();
            }
        };
        if reply.run != row.run
            || reply.generation != row.generation
            || reply.sequence < row.sequence
            || !row.valid_window(&reply)
            || differs(
                row.provider_session_id.as_ref(),
                reply.provider_session_id.as_ref(),
            )
            || differs(row.session_ref.as_ref(), reply.session_ref.as_ref())
        {
            row.disconnected = true;
            row.fail("Couldn’t verify this session. Check the agent.");
            return Read::default();
        }
        let fresh: Vec<&Event> = reply
            .events
            .iter()
            .filter(|e| e.sequence > row.sequence)
            .collect();
        // Inspect only new terminal evidence. An idle snapshot or replayed
        // completion must never release an unsent follow-up.
        let completed = row.turn.is_some()
            && reply.turn.is_none()
            && fresh
                .last()
                .is_some_and(|e| e.kind == Kind::Completed && Some(&e.turn) == row.turn.as_ref())
            && fresh.iter().filter(|e| e.kind == Kind::Completed).count() == 1;
        let new_catalog = differs(
            row.catalog.as_ref().map(|c| &c.revision),
            reply.catalog_revision.as_ref(),
        );
        let interrupted = op.busy
            || reply.disconnected
            || reply.gap
            || row.cancelling
            || row.pending.is_some()
            || reply.pending_action_id.is_some()
            || row.uncertain_turn.is_some()
            || row.refreshing_failed
            || (!completed && row.turn != reply.turn)
            || (row.provider_session_id.is_some() && reply.provider_session_id.is_none())
            || new_catalog
            || fresh.iter().any(|e| {
                matches!(e.kind, Kind::Error | Kind::Permission | Kind::Cancelled)
                    || e.has_detail("userQuestion")
                    || e.has_detail("planRevision")
                    || (e.kind == Kind::Completed && !completed)
                    || (!e.turn.is_empty() && Some(&e.turn) != row.turn.as_ref())
            });
        // The host uses the send request ID as its turn ID. An idle snapshot
        // alone cannot establish whether the agent received the message.
        let confirmed = row.uncertain_turn.as_ref().is_some_and(|turn| {
            reply.turn.as_ref() == Some(turn)
                || fresh
                    .iter()
                    .any(|e| e.turn == *turn && e.kind != Kind::Capabilities)
        });
        let catalog = !reply.disconnected
            && (row.catalog.is_none()
                || new_catalog
                || fresh.iter().any(|e| e.kind == Kind::Capabilities));

        if interrupted {
            row.pause();
        }
        // Reading the same position again keeps the longer history already held.
        let changed = reply.sequence != row.sequence
            || reply.disconnected
            || row.disconnected
            || row.refreshing_failed
            || reply.turn != row.turn
            || reply.pending_action_id != row.pending
            || (reply.gap && !row.gap)
            || (reply.provider_session_id.is_some() && row.provider_session_id.is_none())
            || (reply.session_ref.is_some() && row.session_ref.is_none());
        let read = Read {
            catalog,
            release: completed && !interrupted,
        };
        if !changed {
            return read;
        }
        if confirmed {
            row.uncertain_turn = None;
            row.error = None;
        }
        row.cancelling &= reply.turn == row.turn;
        row.disconnected = reply.disconnected;
        row.refreshing_failed = false;
        row.gap |= reply.gap;
        row.turn = reply.turn;
        row.pending = reply.pending_action_id;
        row.provider_session_id = reply.provider_session_id.or(row.provider_session_id.take());
        row.session_ref = reply.session_ref.or(row.session_ref.take());
        let seen = if reply.gap {
            row.events.clear();
            0
        } else {
            row.sequence
        };
        row.sequence = reply.sequence;
        row.events.extend(
            reply
                .events
                .into_iter()
                .filter(|e| e.sequence > seen && e.kind != Kind::Capabilities),
        );
        read
    }

    /// Whether the catalog was read. A lost read must not release the queue.
    pub(super) fn catalog(&mut self, op: &Op, reply: Option<Reply>) -> bool {
        let Some(row) = self.row_mut(&op.run) else {
            return false;
        };
        let Some(reply) = reply else {
            row.refreshing_failed = true;
            row.pause();
            return false;
        };
        let next = match reply {
            Reply::Catalog(next)
                if next.project == row.folder.project && next.provider == row.provider =>
            {
                Some(next)
            }
            _ => None,
        };
        let unchanged = next.as_ref().is_some_and(|next| {
            row.catalog
                .as_ref()
                .is_none_or(|known| known.revision == next.revision)
        });
        if !unchanged {
            row.pause();
        }
        row.catalog = next;
        true
    }

    pub(super) fn delivered(
        &mut self,
        op: &Op,
        reply: Option<Reply>,
        draft: Draft,
        revision: u64,
        queued: bool,
        skill: bool,
    ) {
        let Some(row) = self.row_mut(&op.run) else {
            return;
        };
        row.queue_sending = None;
        let accepted = match reply {
            Some(Reply::Accepted { turn }) if !queued || turn == op.id => Some(turn),
            Some(reply)
                if !reply.refused(Reason::Ambiguous)
                    && (!queued || matches!(reply, Reply::Unsupported { .. })) =>
            {
                row.catalog = None;
                return row.fail(explanation(&reply));
            }
            _ => None,
        };
        let turn = accepted.clone().unwrap_or_else(|| op.id.clone());
        let skill = skill && accepted.is_some();
        if accepted.is_some() {
            row.turn = accepted;
        } else {
            row.uncertain_turn = Some(turn.clone());
            row.fail("Delivery uncertain. Check the agent before starting another session.");
        }
        // Retire the queued message on acceptance or uncertain delivery only.
        // Never replace the independent composer draft with queued text.
        if queued {
            row.queue.remove(0);
            row.last_queued_turn = Some(turn.clone());
        } else if row.draft_revision == revision {
            row.set_draft(Draft::default());
        }
        row.messages.push(Message {
            turn,
            text: draft.text,
            skill,
            attachments: draft.attachments,
        });
    }

    pub(super) fn revised(&mut self, op: &Op, reply: Option<Reply>, text: String) {
        let Some(row) = self.row_mut(&op.run) else {
            return;
        };
        match reply {
            Some(Reply::Accepted { turn }) if turn == op.id => {
                row.turn = Some(turn);
                row.error = None;
            }
            Some(reply @ Reply::Unsupported { .. }) if !reply.refused(Reason::Ambiguous) => {
                return row.fail(if reply.refused(Reason::Stale) {
                    "Files changed. Refresh the review before sending."
                } else {
                    explanation(&reply)
                });
            }
            _ => {
                row.uncertain_turn = Some(op.id.clone());
                row.fail("Revision delivery uncertain. Check the agent.");
            }
        }
        row.messages.push(Message {
            turn: op.id.clone(),
            text,
            skill: false,
            attachments: Vec::new(),
        });
    }

    pub(super) fn executed(&mut self, op: &Op, reply: Option<Reply>, turn: String, text: String) {
        let known = |run: &str| self.row(run).is_some();
        let started = match reply {
            Some(Reply::Started(s)) if !s.run.is_empty() && !known(&s.run) => Ok(s),
            reply => Err(reply),
        };
        let Some(row) = self.row_mut(&op.run) else {
            return;
        };
        match started {
            Ok(started) if started.generation > row.generation && started.mode == Mode::Execute => {
                row.executed_plan = Some(ExecutedPlan {
                    turn,
                    run: started.run.clone(),
                });
                let mut next = Row::new(
                    started,
                    row.folder.clone(),
                    &row.provider,
                    Draft::default(),
                    row.account.clone(),
                );
                // The host already started the first turn under this request ID.
                next.turn = Some(op.id.clone());
                next.messages.push(Message {
                    turn: op.id.clone(),
                    text,
                    skill: false,
                    attachments: Vec::new(),
                });
                self.rows.insert(0, next);
            }
            Err(Some(reply @ Reply::Unsupported { .. })) if !reply.refused(Reason::Ambiguous) => {
                row.plan_failure = Some(PlanFailure {
                    turn,
                    message: explanation(&reply).into(),
                });
            }
            _ => {
                row.uncertain_plan = Some(turn);
                row.fail(
                    "Couldn’t confirm execution. Check the agent before starting another session.",
                );
            }
        }
    }

    pub(super) fn acted(&mut self, op: &Op, reply: Option<Reply>, act: Act) {
        let Some(row) = self.row_mut(&op.run) else {
            return;
        };
        let Some(reply) = reply else {
            row.refreshing_failed = true;
            return row.fail("Couldn’t confirm the request. Check the agent.");
        };
        match (&act, &reply) {
            (Act::Close, reply) if *reply == Reply::Closed || reply.refused(Reason::Closed) => {
                self.rows.retain(|r| r.run != op.run);
            }
            (Act::Reload, Reply::Reloading) => row.catalog = None,
            (_, Reply::Accepted { turn }) if row.turn.as_ref() == Some(turn) => {
                row.pending = None;
                row.cancelling = matches!(act, Act::Cancel { .. });
                if row.cancelling {
                    row.pause();
                }
            }
            _ => {
                row.refreshing_failed = true;
                row.fail(explanation(&reply));
            }
        }
    }
}
