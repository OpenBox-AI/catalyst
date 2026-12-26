//! Private protocol translation. A codec belongs to exactly one verified process.
mod claude;
mod codex;
mod muse;
pub(super) use codex::account_identity;

use super::{process::Process, token, wire::*};
use serde_json::{json, Value};

#[derive(Clone, Debug, PartialEq)]
struct Entry {
    name: String,
    description: String,
    source: String,
    hint: String,
    trigger: String,
    key: String,
    enabled: bool,
}

enum Input<'a> {
    Send {
        text: &'a str,
        selection: Option<&'a Entry>,
        attachments: Vec<Attachment>,
    },
    Cancel,
    Permission {
        action_id: &'a str,
        allow: bool,
    },
    Reload,
}

// The host has already validated the bytes. Preserve the selected order and
// label each image separately so timestamped frames keep their context.
fn prompt_blocks(
    text: &str,
    attachments: &[Attachment],
    image: impl Fn(&str, &str) -> Result<Value, Reason>,
) -> Result<Vec<Value>, Reason> {
    let mut blocks = Vec::new();
    if !text.is_empty() || attachments.is_empty() {
        blocks.push(json!({"type":"text","text":text}));
    }
    for item in attachments {
        let label = format!("Attachment: {}\n", item.name);
        match item.mime.as_str() {
            "text/plain" => blocks.push(json!({"type":"text","text":label + &item.data})),
            "image/png" | "image/jpeg" => {
                blocks.push(json!({"type":"text","text":label}));
                blocks.push(image(&item.mime, &item.data)?);
            }
            _ => return Err(Reason::Invalid),
        }
    }
    Ok(blocks)
}

// Check the exact encoded request before reserving an active turn.
fn check_frame(frame: &Value) -> Result<(), Reason> {
    if frame.to_string().len() > super::process::MAX_FRAME {
        return Err(Reason::Invalid);
    }
    Ok(())
}

#[derive(Debug)]
enum Output {
    Write(Value),
    Ready(String),
    Catalog(Vec<Entry>),
    Event(Kind, String, Option<String>, Option<String>),
    Observed(Kind, String, Option<String>, Observation),
}

fn observed_text(value: &Value) -> Option<String> {
    value
        .as_str()
        .filter(|s| !s.trim().is_empty() && s.len() <= 12_000)
        .map(str::to_owned)
}

fn exit_code(value: &Value) -> Option<i32> {
    value.as_i64().and_then(|n| i32::try_from(n).ok())
}

// Do not turn a question into a permission prompt or manufacture an answer.
// Only expose the question itself, never secret inputs or preselected answers.
fn questions(items: &Value) -> Vec<Output> {
    items.as_array().into_iter().flatten().take(16).filter_map(|item| {
        let question = if item["isSecret"] == true {
            "The agent requested private input.".to_owned()
        } else {
            observed_text(&item["question"])?
        };
        Some(Output::Observed(Kind::ToolStart,
            format!("{question}\nNo answer was sent. This connection can’t answer interactive questions."),
            None, Observation { question: Some(question), question_id: identifier(&item["id"]), ..Default::default() }))
    }).collect()
}

fn identifier(value: &Value) -> Option<String> {
    value
        .as_str()
        .filter(|s| {
            !s.is_empty()
                && s.len() <= 256
                && !s.chars().any(|c| c.is_control() || c.is_whitespace())
        })
        .map(str::to_owned)
}

trait Codec: Send {
    fn restrict(&mut self) -> Result<(), Reason>;
    fn probe(&self) -> &Probe;
    fn new(root: &str, resume: Option<&str>) -> Self
    where
        Self: Sized;
    fn args(&self) -> Vec<String>;
    fn confirmed(&self) -> bool {
        true
    }
    fn init(&mut self) -> Result<Vec<Value>, Reason>;
    fn input(&mut self, input: Input<'_>) -> Result<Vec<Value>, Reason>;
    fn receive(&mut self, frame: Value) -> Result<Vec<Output>, Reason>;
}

pub(super) struct Session {
    codec: Box<dyn Codec>,
    restricted: bool,
    pub thread: Option<String>,
    catalog: Vec<(String, Entry)>,
    pub(super) revision: String,
}

impl Session {
    pub fn new(provider: Provider, root: &str, resume: Option<&str>) -> Self {
        let codec: Box<dyn Codec> = match provider {
            Provider::ClaudeCode => Box::new(claude::Claude::new(root, resume)),
            Provider::Codex => Box::new(codex::Codex::new(root, resume)),
            Provider::Muse => Box::new(muse::Muse::new(root, resume)),
        };
        Self {
            codec,
            restricted: false,
            thread: None,
            catalog: vec![],
            revision: token(),
        }
    }
    pub fn bound(provider: Provider, root: &str, resume: Option<&str>, identity: &str) -> Self {
        let mut session = Self::new(provider, root, resume);
        if provider == Provider::Codex {
            session.codec = Box::new(codex::Codex::new(root, resume).with_identity(identity));
        }
        if provider == Provider::ClaudeCode {
            let mut codec = claude::Claude::new(root, resume);
            codec.expected = Some(identity.into());
            session.codec = Box::new(codec);
        }
        session
    }
    // Discard partial negotiation until the session and account checks succeed.
    pub fn probe(&self) -> Probe {
        if self.thread.is_some() {
            self.codec.probe().clone()
        } else {
            Probe::default()
        }
    }
    pub fn confirmed_thread(&self) -> Option<&str> {
        self.thread.as_deref().filter(|_| self.codec.confirmed())
    }
    // Startup restrictions never change an existing thread or enable a profile.
    // Qualification of the precise executable and target is a separate host gate.
    pub fn restrict(&mut self) -> Result<(), Reason> {
        if self.thread.is_some() || self.restricted {
            return Err(Reason::Stale);
        }
        self.codec.restrict()?;
        self.restricted = true;
        self.catalog.clear();
        Ok(())
    }
    pub fn args(&self) -> Vec<String> {
        self.codec.args()
    }
    pub async fn initialize(
        &mut self,
        child: &mut Process,
        resume: Option<&str>,
    ) -> Result<(), Reason> {
        for f in self.codec.init()? {
            write(child, f).await?
        }
        while self.thread.is_none() {
            let bytes = child.read().await.map_err(|_| Reason::Protocol)?;
            let (writes, events) = self.receive(&bytes)?;
            if !events.is_empty() {
                return Err(Reason::Protocol);
            }
            for f in writes {
                write(child, f).await?
            }
        }
        if resume.is_some() && self.thread.as_deref() != resume {
            return Err(Reason::UnsafeResume);
        }
        Ok(())
    }
    fn replace(&mut self, entries: Vec<Entry>) -> Result<(), Reason> {
        self.revision = token();
        self.catalog.clear();
        if self.restricted {
            return Ok(());
        }
        if entries.len() > 4096 {
            return Err(Reason::Protocol);
        }
        let mut bytes = 0;
        for e in entries {
            bytes +=
                e.name.len() + e.key.len() + e.hint.len() + e.source.len() + e.description.len();
            if bytes > 4 * 1024 * 1024 {
                return Err(Reason::Protocol);
            }
            if !matches!(e.trigger.as_str(), "/" | "$")
                || e.name.is_empty()
                || e.name.len() > 256
                || e.name.chars().any(char::is_control)
                || e.key.is_empty()
            {
                continue;
            }
            self.catalog.push((token(), e));
        }
        Ok(())
    }
    pub fn catalog(&self, provider: Provider, project: &str) -> Reply {
        let entries = self
            .catalog
            .iter()
            .map(|(id, e)| CommandInfo {
                id: id.clone(),
                label: e.name.clone(),
                trigger: e.trigger.clone(),
                source: e.source.clone(),
                description: e.description.clone(),
                hint: e.hint.clone(),
                enabled: e.enabled,
            })
            .collect();
        Reply::Catalog {
            provider,
            project: project.into(),
            revision: self.revision.clone(),
            entries,
        }
    }
    pub fn encode(&mut self, body: &Value) -> Result<Vec<Value>, Reason> {
        if self.restricted {
            match body["type"].as_str() {
                Some("cancel") => {}
                Some("send")
                    if self.thread.is_some()
                        && body.get("entry").is_none()
                        && !body["text"]
                            .as_str()
                            .unwrap_or_default()
                            .trim_start()
                            .starts_with(['/', '$', '!']) => {}
                _ => return Err(Reason::Unqualified),
            }
        }
        let input = match body["type"].as_str() {
            Some("send") => {
                let text = body["text"].as_str().ok_or(Reason::Invalid)?;
                let attachments: Vec<Attachment> = match body.get("attachments") {
                    Some(value) => {
                        serde_json::from_value(value.clone()).map_err(|_| Reason::Invalid)?
                    }
                    None => Vec::new(),
                };
                if !attachments.is_empty() && !body["entry"].is_null() {
                    return Err(Reason::Invalid);
                }
                let selection = if let Some(id) = body["entry"].as_str() {
                    if body["revision"] != self.revision {
                        return Err(Reason::Stale);
                    }
                    Some(
                        &self
                            .catalog
                            .iter()
                            .find(|(key, e)| key == id && e.enabled)
                            .ok_or(Reason::Stale)?
                            .1,
                    )
                } else {
                    None
                };
                Input::Send {
                    text,
                    selection,
                    attachments,
                }
            }
            Some("cancel") => Input::Cancel,
            Some("permission") => Input::Permission {
                action_id: body["actionId"].as_str().ok_or(Reason::Invalid)?,
                allow: body["allow"].as_bool().ok_or(Reason::Invalid)?,
            },
            Some("reload") => Input::Reload,
            _ => return Err(Reason::Invalid),
        };
        let frames = self.codec.input(input)?;
        if body["type"] == "reload" {
            self.replace(vec![])?
        }
        Ok(frames)
    }
    pub fn receive(&mut self, bytes: &[u8]) -> Result<Batch, Reason> {
        let frame = serde_json::from_slice(bytes).map_err(|_| Reason::Protocol)?;
        let mut writes = vec![];
        let mut events = vec![];
        for o in self.codec.receive(frame)? {
            let (kind, mut text, id, tool, observation) = match o {
                Output::Write(f) => {
                    writes.push(f);
                    continue;
                }
                Output::Ready(id) => {
                    if self.thread.is_some()
                        || id.is_empty()
                        || id.len() > 256
                        || id.chars().any(|c| c.is_control() || c.is_whitespace())
                    {
                        return Err(Reason::Protocol);
                    }
                    self.thread = Some(id);
                    continue;
                }
                Output::Catalog(entries) => {
                    self.replace(entries)?;
                    continue;
                }
                Output::Event(kind, text, id, tool) => (kind, text, id, tool, None),
                Output::Observed(kind, text, tool, observation) => {
                    (kind, text, None, tool, Some(observation))
                }
            };
            if text.len() > 16384 {
                let mut boundary = 16340;
                while !text.is_char_boundary(boundary) {
                    boundary -= 1
                }
                text.truncate(boundary);
                text.push_str("… [truncated]");
            }
            events.push((kind, text, id, tool, observation));
        }
        Ok((writes, events))
    }
}
type Received = (
    Kind,
    String,
    Option<String>,
    Option<String>,
    Option<Observation>,
);
type Batch = (Vec<Value>, Vec<Received>);
async fn write(child: &mut Process, f: Value) -> Result<(), Reason> {
    child
        .send(f.to_string().as_bytes())
        .await
        .map_err(|_| Reason::Protocol)
}

#[cfg(test)]
mod smoke;

#[cfg(test)]
mod tests {
    use super::*;
    fn skill(enabled: bool) -> Entry {
        Entry {
            name: "trial".into(),
            key: "private/path".into(),
            hint: String::new(),
            description: "<plain>".into(),
            source: "project".into(),
            enabled,
            trigger: "$".into(),
        }
    }
    #[test]
    fn opaque_selection_cannot_cross_project_or_revision() {
        let mut a = Session::new(Provider::Codex, "/a", None);
        let mut b = Session::new(Provider::Codex, "/b", None);
        a.replace(vec![skill(true)]).unwrap();
        b.replace(vec![skill(true)]).unwrap();
        let catalog = serde_json::to_value(a.catalog(Provider::Codex, "projectA")).unwrap();
        assert!(!catalog.to_string().contains("private/path"));
        let mut invoke = json!({"type":"send","text":"","revision":catalog["revision"],"entry":catalog["entries"][0]["id"]});
        assert_eq!(b.encode(&invoke).err(), Some(Reason::Stale));
        a.replace(vec![skill(false)]).unwrap();
        assert_eq!(a.encode(&invoke).err(), Some(Reason::Stale));
        invoke["revision"] = json!(a.revision);
        invoke["entry"] = json!(a.catalog[0].0);
        assert_eq!(a.encode(&invoke).err(), Some(Reason::Stale));
    }
    #[test]
    fn project_auth_must_match_the_disclosed_account() {
        let mut s = Session::bound(
            Provider::ClaudeCode,
            "/a",
            None,
            r#"["test@example.invalid","team"]"#,
        );
        let frame = json!({"type":"control_response","response":{"subtype":"success","request_id":"init","response":{"account":{"email":"other@example.invalid","apiProvider":"firstParty","subscriptionType":"Claude Team"},"stored_login_organization_uuid":"team"}}});
        assert_eq!(
            s.receive(frame.to_string().as_bytes()).err(),
            Some(Reason::AccountChanged)
        );
        assert!(s.thread.is_none());
    }
    #[test]
    fn acp_peer_without_discovery_can_still_stream() {
        let mut s = Session::new(Provider::Muse, "/demo", None);
        for frame in [
            json!({"id":1,"jsonrpc":"2.0","result":{"protocolVersion":1,"agentCapabilities":{}}}),
            json!({"jsonrpc":"2.0","id":2,"result":{"sessionId":"s"}}),
        ] {
            s.receive(&serde_json::to_vec(&frame).unwrap()).unwrap();
        }
        assert!(s.catalog.is_empty());
        s.encode(&json!({"type":"send","text":"hello"})).unwrap();
        let (_,events)=s.receive(br#"{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hello"}}}}"#).unwrap();
        assert_eq!(events, vec![(Kind::Text, "hello".into(), None, None, None)]);
    }
}

#[cfg(test)]
mod attachments;

#[cfg(test)]
mod restrictions;
