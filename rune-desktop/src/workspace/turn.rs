//! What a conversation holds: what the developer wrote and what the agent did.
use rune_argv::workspace::Kind;
use serde::Deserialize;
use serde_json::Value;

#[cfg(any(test, feature = "fixture-preview"))]
mod tape;
#[cfg(any(test, feature = "fixture-preview"))]
pub(super) use tape::Run;

#[derive(Clone, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub(super) struct Event {
    #[serde(rename = "type")]
    pub kind: Kind,
    pub text: String,
    pub action_id: Option<String>,
    /// What the host could tell about the action. A recording has none.
    #[serde(skip)]
    pub detail: Option<Value>,
}

pub(super) enum Message {
    User(String),
    Event(Event),
}
