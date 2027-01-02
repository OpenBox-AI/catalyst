use serde::{Deserialize, Serialize};

#[derive(Clone, Copy, Deserialize, Serialize, PartialEq, Eq, Hash)]
#[serde(rename_all = "kebab-case")]
pub enum Provider {
    ClaudeCode,
    Codex,
    Muse,
}

#[derive(Clone, Copy, Default, Deserialize, Serialize, Hash, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub enum Mode {
    Ask,
    Plan,
    #[default]
    Execute,
}

impl Provider {
    pub(super) fn key(self) -> &'static str {
        match self {
            Self::ClaudeCode => "claude-code",
            Self::Codex => "codex",
            Self::Muse => "muse",
        }
    }
}

#[derive(Clone, Deserialize, Serialize, Hash)]
#[serde(deny_unknown_fields)]
pub(super) struct Attachment {
    pub name: String,
    pub mime: String,
    pub data: String,
}

#[derive(Deserialize, Hash)]
#[serde(
    tag = "action",
    rename_all = "camelCase",
    rename_all_fields = "camelCase",
    deny_unknown_fields
)]
pub(super) enum Action {
    PickProject {},
    SelectProject {
        session_ref: String,
    },
    CheckFiles {
        project: String,
        paths: Vec<String>,
    },
    PreviewFile {
        project: String,
        path: String,
        start: Option<usize>,
        end: Option<usize>,
    },
    Inspect {
        provider: Provider,
        project: String,
        session_ref: Option<String>,
    },
    Start {
        ticket: String,
        trust: bool,
        consent: bool,
        #[serde(default)]
        mode: Mode,
    },
    Resume {
        ticket: String,
        trust: bool,
        consent: bool,
        #[serde(default)]
        mode: Mode,
    },
    Capabilities {
        run: String,
        generation: u32,
    },
    Catalog {
        run: String,
        generation: u32,
    },
    Reload {
        run: String,
        generation: u32,
    },
    Invoke {
        run: String,
        generation: u32,
        revision: String,
        entry: String,
        text: String,
    },
    Poll {
        run: String,
        generation: u32,
        after: u64,
    },
    Reconnect {
        run: String,
        generation: u32,
        after: u64,
    },
    ReadContext {
        run: String,
        generation: u32,
        path: String,
        start: Option<usize>,
        end: Option<usize>,
    },
    Review {
        run: String,
        generation: u32,
        turn: Option<String>,
    },
    RequestRevision {
        run: String,
        generation: u32,
        turn: Option<String>,
        version: String,
        path: String,
        line: usize,
        side: String,
        text: String,
    },
    ExecutePlan {
        run: String,
        generation: u32,
        turn: String,
        text: String,
    },
    Send {
        run: String,
        generation: u32,
        text: String,
        #[serde(default)]
        attachments: Vec<Attachment>,
    },
    Cancel {
        run: String,
        generation: u32,
        turn: String,
    },
    Permission {
        run: String,
        generation: u32,
        turn: String,
        action_id: String,
        allow: bool,
    },
    Close {
        run: String,
        generation: u32,
    },
}

#[derive(Clone, Copy, Serialize, Debug, PartialEq)]
#[serde(rename_all = "camelCase")]
pub enum Reason {
    Invalid,
    Closed,
    Busy,
    ProjectChanged,
    Unavailable,
    Unqualified,
    EngineMismatch,
    AccountChanged,
    UnknownBilling,
    ConsentRequired,
    UnsafeResume,
    Stale,
    Ambiguous,
    Protocol,
}

#[derive(Clone, Serialize)]
#[serde(
    tag = "kind",
    rename_all = "camelCase",
    rename_all_fields = "camelCase"
)]
pub enum Reply {
    Unsupported {
        reason: Reason,
    },
    Cancelled,
    Context {
        text: String,
    },
    /// One answer per word, in the order asked.
    Files {
        present: Vec<bool>,
    },
    Reloading,
    Project {
        project: String,
        path: String,
    },
    Review {
        version: String,
        git: String,
        drift: bool,
        incomplete: bool,
        changes: Vec<ReviewedChange>,
    },
    Disclosure {
        ticket: String,
        provider: Provider,
        account: String,
        path: String,
        sign_in: bool,
        api_billing: bool,
        resume: bool,
        modes: Vec<Mode>,
    },
    Started {
        mode: Mode,
        run: String,
        generation: u32,
    },
    Accepted {
        turn: String,
    },
    Closed,
    Capabilities {
        items: Vec<String>,
        inventory: Box<Inventory>,
    },
    Catalog {
        provider: Provider,
        project: String,
        revision: String,
        entries: Vec<CommandInfo>,
    },
    Snapshot {
        run: String,
        generation: u32,
        gap: bool,
        disconnected: bool,
        #[serde(skip_serializing_if = "Option::is_none")]
        pending_action_id: Option<String>,
        #[serde(skip_serializing_if = "Option::is_none")]
        catalog_revision: Option<String>,
        sequence: u64,
        events: Vec<Event>,
        #[serde(skip_serializing_if = "Option::is_none")]
        session_ref: Option<String>,
        #[serde(skip_serializing_if = "Option::is_none")]
        provider_session_id: Option<String>,
        #[serde(skip_serializing_if = "Option::is_none")]
        turn: Option<String>,
    },
}

#[derive(Clone, Copy, Deserialize, Serialize, PartialEq, Debug)]
#[serde(rename_all = "camelCase")]
pub enum Kind {
    Text,
    ToolStart,
    ToolResult,
    Patch,
    Permission,
    Capabilities,
    Completed,
    Cancelled,
    Error,
}

#[derive(Clone, Deserialize, Serialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Event {
    pub run: String,
    pub generation: u32,
    pub turn: String,
    pub sequence: u64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub action_id: Option<String>,
    #[serde(rename = "type")]
    pub kind: Kind,
    #[serde(skip_deserializing, skip_serializing_if = "Option::is_none")]
    pub detail: Option<Detail>,
    pub text: String,
}

#[derive(Clone, Serialize)]
pub struct CommandInfo {
    pub id: String,
    pub label: String,
    pub trigger: String,
    pub description: String,
    pub hint: String,
    pub source: String,
    pub enabled: bool,
}

// Transport observations only. A declaration does not authorize a send.
// None means no reliable answer, including when the peer omitted the field.
#[derive(Clone, Debug, Default, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Probe {
    pub model: Option<String>,
    pub image: Option<bool>,
    pub video: Option<bool>,
    pub audio: Option<bool>,
    pub embedded_context: Option<bool>,
    pub load_session: Option<bool>,
    pub read_only: Option<bool>,
    pub on_request: Option<bool>,
    pub resumed: Option<bool>,
}

#[derive(Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Inventory {
    pub version: u32,
    pub run: String,
    pub generation: u32,
    pub project: String,
    pub provider: Provider,
    pub source: String,
    pub agent_version: String,
    pub revision: Option<String>,
    pub max_text_bytes: usize,
    pub max_frame_bytes: usize,
    pub probe: Probe,
    pub steering: Option<bool>,
    pub verified_changes: Option<bool>,
    pub provider_limit_bytes: Option<usize>,
}

#[derive(Debug, Clone, PartialEq, Default)]
pub(super) struct Observation {
    pub status: OutcomeStatus,
    pub command: Option<String>,
    pub cwd: Option<String>,
    pub exit_code: Option<i32>,
    pub question: Option<String>,
    pub question_id: Option<String>,
}

// A tool result alone proves neither a successful command nor an applied edit.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase")]
pub enum OutcomeStatus {
    #[default]
    Unknown,
    Started,
    Completed,
    Failed,
    Declined,
    Cancelled,
}

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(
    tag = "kind",
    rename_all = "camelCase",
    rename_all_fields = "camelCase",
    deny_unknown_fields
)]
pub enum Detail {
    ToolProposal {
        tool_id: Option<String>,
    },
    ToolOutcome {
        tool_id: Option<String>,
        proposal_sequence: Option<u64>,
        status: OutcomeStatus,
    },
    CommandStatus {
        tool_id: Option<String>,
        status: OutcomeStatus,
        proposal_sequence: Option<u64>,
        command: Option<String>,
        cwd: Option<String>,
        exit_code: Option<i32>,
    },
    PlanRevision {
        revision: String,
    },
    UserQuestion {
        question_id: Option<String>,
        question: String,
    },
    VerifiedChange {
        change_id: String,
    },
}

#[derive(Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct ReviewedChange {
    pub path: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub previous_path: Option<String>,
    pub status: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub before: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub after: Option<String>,
    pub dirty: bool,
    pub untracked: bool,
}
