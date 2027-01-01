//! The host replies a chat acts on.
use rune_argv::workspace::Kind;
use serde::Deserialize;
use serde_json::Value;

#[derive(Clone, Copy, Debug, Default, Deserialize, PartialEq)]
#[serde(rename_all = "camelCase")]
pub enum Mode {
    Ask,
    Plan,
    #[default]
    Execute,
}
impl Mode {
    pub fn wire(self) -> &'static str {
        match self {
            Self::Ask => "ask",
            Self::Plan => "plan",
            Self::Execute => "execute",
        }
    }
    pub fn name(self) -> &'static str {
        match self {
            Self::Ask => "Ask",
            Self::Plan => "Plan only",
            Self::Execute => "Make changes",
        }
    }
}

#[derive(Clone, Debug, Deserialize, PartialEq)]
pub struct Started {
    pub run: String,
    pub generation: u32,
    #[serde(default)]
    pub mode: Mode,
}

#[derive(Clone, Debug, Deserialize, PartialEq)]
#[serde(rename_all = "camelCase")]
pub struct Event {
    pub run: String,
    pub generation: u32,
    pub turn: String,
    pub sequence: u64,
    pub action_id: Option<String>,
    #[serde(rename = "type")]
    pub kind: Kind,
    pub detail: Option<Value>,
    pub text: String,
}

impl Event {
    pub(super) fn has_detail(&self, kind: &str) -> bool {
        self.detail.as_ref().is_some_and(|d| d["kind"] == kind)
    }
}

#[derive(Clone, Debug, Deserialize, PartialEq)]
pub struct Command {
    pub id: String,
    pub trigger: String,
    pub label: String,
    pub description: String,
    pub source: String,
    pub hint: String,
    pub enabled: bool,
}

#[derive(Clone, Debug, Deserialize, PartialEq)]
pub struct Catalog {
    pub provider: String,
    pub project: String,
    pub revision: String,
    pub entries: Vec<Command>,
}

#[derive(Clone, Debug, Deserialize, PartialEq)]
#[serde(rename_all = "camelCase")]
pub struct Snapshot {
    pub run: String,
    pub generation: u32,
    pub gap: bool,
    pub disconnected: bool,
    pub pending_action_id: Option<String>,
    pub catalog_revision: Option<String>,
    pub sequence: u64,
    pub events: Vec<Event>,
    pub session_ref: Option<String>,
    pub provider_session_id: Option<String>,
    pub turn: Option<String>,
}

#[derive(Clone, Copy, Debug, Deserialize, PartialEq)]
#[serde(rename_all = "camelCase")]
pub enum Reason {
    EngineMismatch,
    Unqualified,
    Unavailable,
    Browser,
    UnknownBilling,
    Invalid,
    AccountChanged,
    ProjectChanged,
    Busy,
    ConsentRequired,
    Closed,
    Stale,
    Ambiguous,
    Protocol,
    UnsafeResume,
}

#[derive(Clone, Debug, Deserialize, PartialEq)]
#[serde(tag = "kind", rename_all = "camelCase")]
pub enum Reply {
    Unsupported {
        reason: Reason,
    },
    Started(Started),
    Accepted {
        turn: String,
    },
    Closed,
    Reloading,
    Catalog(Catalog),
    Snapshot(Box<Snapshot>),
    /// A reply that never answers a request made here.
    #[serde(other)]
    Other,
}

impl Reply {
    pub(super) fn refused(&self, expected: Reason) -> bool {
        matches!(self, Self::Unsupported { reason } if *reason == expected)
    }
}

pub fn explanation(reply: &Reply) -> &'static str {
    let Reply::Unsupported { reason } = reply else {
        return "The agent returned an unexpected response.";
    };
    match reason {
        Reason::EngineMismatch => {
            "This version of Catalyst can’t start chats until its checks on this computer are updated. Open Agents to see whether your agents are protected."
        }
        Reason::Unqualified => {
            "Catalyst couldn’t verify the features needed for this Workspace session. Check the agent again."
        }
        Reason::Unavailable => "Check agent installation, sign-in and hooks in Protection.",
        Reason::Browser => "Open the desktop app to connect a local agent.",
        Reason::UnknownBilling => {
            "Usage charges couldn’t be verified. Live sessions are unavailable."
        }
        Reason::Invalid => "Check the selected project and message.",
        Reason::AccountChanged => {
            "The agent signed out or changed accounts. Check sign-in in Protection."
        }
        Reason::ProjectChanged => "The project changed. Choose its folder again.",
        Reason::Busy => "The agent is busy. Try again shortly.",
        Reason::ConsentRequired => "Review the account and permissions before connecting.",
        Reason::Closed => "This session is closed.",
        Reason::Stale => "This selection expired. Check the project or select the command again.",
        Reason::Ambiguous => "Couldn’t confirm the request. Check the agent before trying again.",
        Reason::Protocol => "The agent returned an unreadable response.",
        Reason::UnsafeResume => "This session can only be viewed.",
    }
}
