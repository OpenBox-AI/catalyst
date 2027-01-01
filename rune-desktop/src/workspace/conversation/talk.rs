//! One conversation, whichever side it comes from: an installed agent, or the
//! browser recording the offline preview replays.
use super::*;
use crate::workspace::live::Row;
use std::sync::Arc;

pub(in crate::workspace) enum Talk {
    Live(Box<Live>),
    #[cfg(any(test, feature = "fixture-preview"))]
    Tape(Box<Run>),
}

/// What the window shows of a live chat. The chat store owns the original.
pub(in crate::workspace) struct Live {
    pub row: Row,
    messages: Vec<Message>,
    entries: Vec<Value>,
    pub revision: Arc<()>,
}

impl Live {
    pub fn new(row: Row) -> Self {
        let mut live = Self {
            row,
            messages: Vec::new(),
            entries: Vec::new(),
            revision: Default::default(),
        };
        live.read();
        live
    }
    /// Takes the store's newest state of the same chat.
    pub fn follow(&mut self, row: Row) {
        let old = self.row.catalog.as_ref().map(|c| c.revision.clone());
        if old != row.catalog.as_ref().map(|c| c.revision.clone()) {
            self.revision = Default::default();
        }
        self.row = row;
        self.read();
    }
    fn read(&mut self) {
        self.messages.clear();
        for message in &self.row.messages {
            self.messages.push(Message::User(message.text.clone()));
            let events = self.row.events.iter().filter(|e| e.turn == message.turn);
            self.messages.extend(events.map(|e| {
                Message::Event(Event {
                    kind: e.kind,
                    text: e.text.clone(),
                    action_id: e.action_id.clone(),
                    detail: e.detail.clone(),
                })
            }));
        }
        let entries = self.row.catalog.iter().flat_map(|c| &c.entries);
        self.entries = entries
            .map(|e| {
                serde_json::json!({"id":e.id,"label":e.label,"trigger":e.trigger,"enabled":e.enabled,
                    "description":e.description,"source":e.source,"hint":e.hint})
            })
            .collect();
    }
    /// Where the message that opened this turn stands.
    pub fn index(&self, turn: &str) -> Option<usize> {
        let n = self.row.messages.iter().position(|m| m.turn == turn)?;
        let users = self.messages.iter().enumerate();
        users
            .filter(|(_, m)| matches!(m, Message::User(_)))
            .nth(n)
            .map(|(i, _)| i)
    }
    /// Nothing may be written or answered until this settles.
    pub fn held(&self) -> bool {
        let row = &self.row;
        row.busy
            || row.cancelling
            || row.disconnected
            || row.refreshing_failed
            || row.uncertain_turn.is_some()
    }
}

/// Either side's answer to the same question.
macro_rules! either {
    ($self:expr, $live:ident => $now:expr, $tape:ident => $then:expr) => {
        match $self {
            Self::Live($live) => $now,
            #[cfg(any(test, feature = "fixture-preview"))]
            Self::Tape($tape) => $then,
        }
    };
}

impl Talk {
    pub fn path(&self) -> &str {
        either!(self, live => &live.row.folder.path, tape => &tape.path)
    }
    pub fn provider(&self) -> &str {
        either!(self, live => &live.row.provider, tape => &tape.provider)
    }
    pub fn messages(&self) -> &[Message] {
        either!(self, live => &live.messages, tape => &tape.messages)
    }
    pub fn entries(&self) -> &[Value] {
        either!(self, live => &live.entries, tape => tape.entries())
    }
    pub fn revision(&self) -> &Arc<()> {
        either!(self, live => &live.revision, tape => &tape.revision)
    }
    /// The agent is working, or waits for an answer.
    pub fn busy(&self) -> bool {
        either!(self, live => live.row.turn.is_some(), tape => tape.busy())
    }
    /// The agent's own question about an action is open.
    pub fn permission(&self) -> bool {
        either!(self, live => live.row.pending.is_some(), tape => tape.permission())
    }
    /// A rule of the recorded project holds the turn.
    pub fn question(&self) -> Option<&Value> {
        either!(self, _live => None, tape => tape.question())
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    pub fn decision_key(&self) -> Option<Arc<()>> {
        either!(self, _live => None, tape => tape.decision_key())
    }
    pub fn linked_goal(&self) -> Option<(&Value, &[Value])> {
        either!(self, _live => None, tape => tape.linked_goal())
    }
    pub fn live(&self) -> Option<&Live> {
        either!(self, live => Some(live), _tape => None)
    }
    pub fn live_mut(&mut self) -> Option<&mut Live> {
        either!(self, live => Some(live), _tape => None)
    }
    /// The recording, for what only the offline preview does.
    #[cfg(any(test, feature = "fixture-preview"))]
    pub fn tape(&mut self) -> Option<&mut Run> {
        match self {
            Self::Tape(tape) => Some(tape),
            Self::Live(_) => None,
        }
    }
}
