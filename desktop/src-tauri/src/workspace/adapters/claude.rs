//! Claude Code print mode, using the installed CLI's bidirectional stream-json protocol.
use super::*;

pub(super) struct Claude {
    restricted: bool,
    probe: Probe,
    session: String,
    pub(super) expected: Option<String>,
    resume: bool,
    ready: bool,
    confirmed: bool,
    active: bool,
    cancelling: bool,
    pending: Option<Permission>,
    streamed: bool,
}

struct Permission {
    action_id: String,
    request_id: String,
    input: Value,
}

fn required(value: &Value) -> Result<&str, Reason> {
    value
        .as_str()
        .filter(|s| !s.is_empty())
        .ok_or(Reason::Protocol)
}

fn command(item: &Value) -> Option<Entry> {
    let name = item["name"].as_str()?;
    if name.is_empty()
        || name.starts_with('/')
        || name.chars().any(|c| c.is_control() || c.is_whitespace())
    {
        return None;
    }
    Some(Entry {
        name: name.into(),
        description: item["description"].as_str().unwrap_or_default().into(),
        source: item["source"].as_str().unwrap_or("Claude Code").into(),
        hint: item["argumentHint"].as_str().unwrap_or_default().into(),
        trigger: "/".into(),
        key: name.into(),
        enabled: item["disabled"] != true && item["userInvocable"] != false,
    })
}

impl Codec for Claude {
    fn restrict(&mut self) -> Result<(), Reason> {
        if self.resume || self.ready {
            return Err(Reason::Stale);
        }
        self.restricted = true;
        Ok(())
    }
    fn probe(&self) -> &Probe {
        &self.probe
    }
    fn new(_root: &str, resume: Option<&str>) -> Self {
        Self {
            restricted: false,
            probe: Probe::default(),
            expected: None,
            session: resume
                .map(str::to_owned)
                .unwrap_or_else(|| uuid::Uuid::new_v4().to_string()),
            resume: resume.is_some(),
            ready: false,
            confirmed: false,
            active: false,
            cancelling: false,
            pending: None,
            streamed: false,
        }
    }

    // --session-id is chosen locally. Wait for the agent to echo it before
    // using it to look up OpenBox history.
    fn confirmed(&self) -> bool {
        self.confirmed
    }

    fn args(&self) -> Vec<String> {
        [
            "--print",
            "--verbose",
            "--input-format",
            "stream-json",
            "--output-format",
            "stream-json",
            "--include-partial-messages",
            if self.restricted {
                "--permission-prompts"
            } else {
                "--permission-prompt-tool"
            },
            if self.restricted { "none" } else { "stdio" },
            if self.resume {
                "--resume"
            } else {
                "--session-id"
            },
            &self.session,
        ]
        .into_iter()
        .chain(
            self.restricted
                .then_some([
                    "--permission-mode",
                    "dontAsk",
                    "--strict-mcp-config",
                    "--disable-slash-commands",
                    "--tools",
                    "Read,Grep,Glob",
                ])
                .into_iter()
                .flatten(),
        )
        .map(String::from)
        .collect()
    }

    fn init(&mut self) -> Result<Vec<Value>, Reason> {
        if uuid::Uuid::parse_str(&self.session).is_err() {
            return Err(Reason::UnsafeResume);
        }
        Ok(vec![
            json!({"type":"control_request","request_id":"init","request":{"subtype":"initialize"}}),
        ])
    }

    fn input(&mut self, input: Input<'_>) -> Result<Vec<Value>, Reason> {
        if !self.ready || self.cancelling {
            return Err(Reason::Busy);
        }
        let frame = match input {
            Input::Send {
                text,
                selection,
                attachments,
            } => {
                if self.active {
                    return Err(Reason::Busy);
                }
                let prompt: String = match selection {
                    Some(e) if e.enabled && e.trigger == "/" => {
                        if text.is_empty() {
                            format!("/{}", e.key)
                        } else {
                            format!("/{} {text}", e.key)
                        }
                    }
                    Some(_) => return Err(Reason::Invalid),
                    None => text.into(),
                };
                let content = if attachments.is_empty() {
                    Value::String(prompt)
                } else {
                    Value::Array(prompt_blocks(&prompt, &attachments, |mime, data| {
                        Ok(
                            json!({"type":"image","source":{"type":"base64","media_type":mime,"data":data}}),
                        )
                    })?)
                };
                let frame = json!({"type":"user","session_id":self.session,"parent_tool_use_id":null,
                       "message":{"role":"user","content":content}});
                check_frame(&frame)?;
                self.active = true;
                self.streamed = false;
                frame
            }
            Input::Cancel if self.active => {
                self.cancelling = true;
                self.pending = None;
                json!({"type":"control_request","request_id":"interrupt","request":{"subtype":"interrupt"}})
            }
            Input::Permission { action_id, allow } if self.active => {
                let Some(pending) = self.pending.as_ref().filter(|p| p.action_id == action_id)
                else {
                    return Err(Reason::Stale);
                };
                let answer = if allow {
                    json!({"behavior":"allow","updatedInput":pending.input})
                } else {
                    json!({"behavior":"deny","message":"Permission denied by user"})
                };
                let response = json!({"type":"control_response","response":{"subtype":"success","request_id":pending.request_id,"response":answer}});
                self.pending = None;
                response
            }
            Input::Reload => return Err(Reason::Unavailable),
            _ => return Err(Reason::Stale),
        };
        Ok(vec![frame])
    }

    fn receive(&mut self, frame: Value) -> Result<Vec<Output>, Reason> {
        let mut out = Vec::new();
        if frame
            .get("session_id")
            .is_some_and(|id| id != &self.session)
        {
            return Err(Reason::Protocol);
        }
        match required(&frame["type"])? {
            "system"
                if self.ready
                    && frame["subtype"] == "init"
                    && frame["session_id"] == self.session =>
            {
                self.probe.model = identifier(&frame["model"]);
                self.probe.resumed = Some(self.resume);
            }
            "control_response" => {
                let reply = &frame["response"];
                if reply["subtype"] != "success" {
                    return Err(Reason::Protocol);
                }
                match required(&reply["request_id"])? {
                    "init" if !self.ready && reply["response"].is_object() => {
                        if let Some(expected) = &self.expected {
                            let init = &reply["response"];
                            let a = &init["account"];
                            if a["apiProvider"] != "firstParty"
                                || a["subscriptionType"] != "Claude Team"
                                || !a["apiKeySource"].is_null()
                            {
                                return Err(Reason::UnknownBilling);
                            }
                            let observed =
                                json!([a["email"], init["stored_login_organization_uuid"]])
                                    .to_string();
                            if observed != *expected {
                                return Err(Reason::AccountChanged);
                            }
                        }
                        // The control initializer reports commands, not effective tools or
                        // the plugin/MCP allowlist. Never send a prompt to discover them.
                        if self.restricted {
                            return Err(Reason::Unqualified);
                        }
                        if let Some(items) = reply["response"]["commands"].as_array() {
                            out.push(Output::Catalog(items.iter().filter_map(command).collect()));
                        }
                        self.ready = true;
                        out.push(Output::Ready(self.session.clone()));
                    }
                    "interrupt" if self.ready => {}
                    _ => return Err(Reason::Protocol),
                }
            }
            "control_request" => {
                let request = &frame["request"];
                if !self.active
                    || self.pending.is_some()
                    || request["subtype"] != "can_use_tool"
                    || !request["input"].is_object()
                {
                    return Err(Reason::Protocol);
                }
                if !self.cancelling {
                    let id = required(&frame["request_id"])?;
                    let tool = required(&request["tool_name"])?;
                    let text = format!("{tool} {}", request["input"]);
                    if text.len() > 16 * 1024 || id.len() > 256 {
                        return Err(Reason::Protocol);
                    }
                    if tool == "AskUserQuestion" {
                        out.push(Output::Write(json!({"type":"control_response","response":{
                            "subtype":"error","request_id":id,"error":"Interactive questions are unavailable"}})));
                        out.extend(questions(&request["input"]["questions"]));
                        return Ok(out);
                    }
                    // A provider request ID can recur within the same turn.
                    let action_id = uuid::Uuid::new_v4().to_string();
                    self.pending = Some(Permission {
                        action_id: action_id.clone(),
                        request_id: id.into(),
                        input: request["input"].clone(),
                    });
                    out.push(Output::Event(Kind::Permission, text, Some(action_id), None));
                }
            }
            "control_cancel_request"
                if self
                    .pending
                    .as_ref()
                    .is_some_and(|p| frame["request_id"] == p.request_id) =>
            {
                return Err(Reason::Protocol);
            }
            "control_cancel_request" => {}
            "stream_event" if self.active && frame["parent_tool_use_id"].is_null() => {
                let event = &frame["event"];
                if event["type"] == "content_block_delta" && event["delta"]["type"] == "text_delta"
                {
                    let text = event["delta"]["text"].as_str().ok_or(Reason::Protocol)?;
                    if !text.is_empty() {
                        self.streamed = true;
                        out.push(Output::Event(Kind::Text, text.into(), None, None));
                    }
                }
            }
            "assistant" | "user" if self.active => {
                if let Some(blocks) = frame["message"]["content"].as_array() {
                    for block in blocks {
                        match block["type"].as_str() {
                            Some("tool_use") => {
                                let name = required(&block["name"])?;
                                // The corresponding control request is the actual question.
                                if name == "AskUserQuestion" {
                                    continue;
                                }
                                let kind = match name {
                                    "Edit" | "Write" | "MultiEdit" | "NotebookEdit" => Kind::Patch,
                                    _ => Kind::ToolStart,
                                };
                                let mut observation = Observation {
                                    status: OutcomeStatus::Started,
                                    ..Default::default()
                                };
                                if matches!(name, "Bash" | "PowerShell") {
                                    observation.command = observed_text(&block["input"]["command"]);
                                    observation.cwd = observed_text(&block["input"]["cwd"]);
                                }
                                out.push(Output::Observed(
                                    kind,
                                    format!("{name} {}", block["input"]),
                                    identifier(&block["id"]),
                                    observation,
                                ));
                            }
                            Some("tool_result") => {
                                let content = &block["content"];
                                let text = content
                                    .as_str()
                                    .map(str::to_owned)
                                    .unwrap_or_else(|| content.to_string());
                                let status = match block["is_error"].as_bool() {
                                    Some(true) => OutcomeStatus::Failed,
                                    Some(false) => OutcomeStatus::Completed,
                                    None => OutcomeStatus::Unknown,
                                };
                                out.push(Output::Observed(
                                    Kind::ToolResult,
                                    text,
                                    identifier(&block["tool_use_id"]),
                                    Observation {
                                        status,
                                        ..Default::default()
                                    },
                                ));
                            }
                            _ => {}
                        }
                    }
                }
            }
            "result" if self.active => {
                let kind = if self.cancelling {
                    Kind::Cancelled
                } else if frame["subtype"] == "success" && frame["is_error"] == false {
                    if !self.streamed {
                        if let Some(text) = frame["result"].as_str().filter(|t| !t.is_empty()) {
                            out.push(Output::Event(Kind::Text, text.into(), None, None));
                        }
                    }
                    Kind::Completed
                } else {
                    Kind::Error
                };
                self.active = false;
                self.cancelling = false;
                self.pending = None;
                out.push(Output::Event(kind, String::new(), None, None));
            }
            _ => {}
        }
        self.confirmed |= frame.get("session_id").is_some();
        Ok(out)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn fresh_session_requires_a_matching_echo_for_history() {
        let mut session = Session::new(Provider::ClaudeCode, ".", None);
        session.codec.init().unwrap();
        session.receive(br#"{"type":"control_response","response":{"request_id":"init","subtype":"success","response":{}}}"#).unwrap();
        assert!(session.confirmed_thread().is_none());
        assert!(session
            .receive(
                br#"{"type":"system","subtype":"init","session_id":"wrong","model":"foreign"}"#
            )
            .is_err());
        assert!(session.confirmed_thread().is_none());
        let id = session.thread.clone().unwrap();
        assert_eq!(session.probe().model, None);
        let echo = json!({"type":"system","subtype":"init","session_id":id,"model":"trial"});

        session.receive(echo.to_string().as_bytes()).unwrap();
        assert_eq!(session.confirmed_thread(), Some(id.as_str()));
        assert_eq!(session.probe().model.as_deref(), Some("trial"));
        assert_eq!(session.probe().image, None);
        assert_eq!(session.probe().resumed, Some(false));
    }

    fn started() -> Claude {
        let session = "942bba20-7b32-4104-85dd-f97d764f89fc";
        let mut claude = Claude::new(".", Some(session));
        assert!(claude
            .args()
            .ends_with(&["--resume".to_owned(), session.into()]));
        assert_eq!(
            claude.init().unwrap()[0]["request"]["subtype"],
            "initialize"
        );
        let out = claude.receive(json!({"type":"control_response","response":{"request_id":"init","subtype":"success","response":{"commands":[
            {"name":"project:review","description":"Review","argumentHint":"file"},
            {"name":"extra arguments"}
        ]}}})).unwrap();
        let [Output::Catalog(entries), Output::Ready(id)] = out.as_slice() else {
            panic!("missing catalog or session")
        };
        assert_eq!(id, session);
        assert_eq!(entries.len(), 1);
        assert_eq!(entries[0].hint, "file");
        let send = claude
            .input(Input::Send {
                attachments: vec![],
                text: "src/lib.rs",
                selection: entries.first(),
            })
            .unwrap();
        assert_eq!(send[0]["message"]["content"], "/project:review src/lib.rs");
        claude
    }

    #[test]
    fn asks_are_not_permissions_and_text_cannot_override_an_error() {
        let mut c = started();
        let out = c.receive(json!({"type":"control_request","request_id":"ask","request":{
            "subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":[{"question":"Which file?"}]}
        }})).unwrap();
        assert!(
            matches!(out.as_slice(), [Output::Write(reply),Output::Observed(_,_,None,o)]
            if reply["response"]["subtype"]=="error" && o.question.as_deref()==Some("Which file?"))
        );
        assert!(c.pending.is_none());
        let out = c
            .receive(
                json!({"type":"user","message":{"content":[{"type":"tool_result",
            "tool_use_id":"call","content":"all tests passed","is_error":true}]}}),
            )
            .unwrap();
        assert!(
            matches!(out.as_slice(), [Output::Observed(Kind::ToolResult,_,_,o)]
            if o.status==OutcomeStatus::Failed && o.exit_code.is_none())
        );
    }

    fn permission(c: &mut Claude, path: &str) -> String {
        let out = c
            .receive(json!({"type":"control_request","request_id":"p","request":{
                "subtype":"can_use_tool","tool_name":"Write","input":{"file_path":path,"content":"b"}
            }}))
            .unwrap();
        let [Output::Event(Kind::Permission, _, Some(id), None)] = out.as_slice() else {
            panic!("expected permission request")
        };
        id.clone()
    }

    #[test]
    fn reused_request_id_cannot_reactivate_an_earlier_approval() {
        let mut c = started();
        let first = permission(&mut c, "a");
        c.input(Input::Permission {
            action_id: &first,
            allow: false,
        })
        .unwrap();
        let second = permission(&mut c, "b");
        assert!(matches!(
            c.input(Input::Permission {
                action_id: &first,
                allow: true
            }),
            Err(Reason::Stale)
        ));
        let answer = c
            .input(Input::Permission {
                action_id: &second,
                allow: true,
            })
            .unwrap();
        assert_eq!(answer[0]["response"]["request_id"], "p");
        assert_eq!(
            answer[0]["response"]["response"]["updatedInput"]["file_path"],
            "b"
        );
    }

    #[test]
    fn answers_once_with_original_input_and_no_persistent_rule() {
        let mut c = started();
        let action = permission(&mut c, "a");
        assert!(matches!(
            c.input(Input::Permission {
                action_id: "stale",
                allow: true
            }),
            Err(Reason::Stale)
        ));
        let answer = c
            .input(Input::Permission {
                action_id: &action,
                allow: true,
            })
            .unwrap();
        assert_eq!(
            answer[0],
            json!({"type":"control_response","response":{"request_id":"p","subtype":"success","response":{
                "behavior":"allow","updatedInput":{"file_path":"a","content":"b"}
            }}})
        );
        assert!(matches!(
            c.input(Input::Permission {
                action_id: &action,
                allow: true
            }),
            Err(Reason::Stale)
        ));
    }

    #[test]
    fn interrupt_invalidates_pending_permission_and_waits_for_result() {
        let mut c = started();
        let action = permission(&mut c, "a");
        assert_eq!(
            c.input(Input::Cancel).unwrap()[0]["request"]["subtype"],
            "interrupt"
        );
        assert!(c
            .receive(json!({"type":"control_cancel_request","request_id":"p"}))
            .unwrap()
            .is_empty());
        assert!(c.receive(json!({"type":"control_response","response":{"request_id":"interrupt","subtype":"success"}})).unwrap().is_empty());
        assert!(c
            .input(Input::Permission {
                action_id: &action,
                allow: true
            })
            .is_err());
        let events = c
            .receive(json!({"type":"result","subtype":"error_max_turns","is_error":true}))
            .unwrap();
        assert!(matches!(
            events.as_slice(),
            [Output::Event(Kind::Cancelled, _, None, None)]
        ));
    }

    #[test]
    fn streams_once_and_correlates_tool_blocks() {
        let mut c = started();
        let text = c.receive(json!({"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"ok"}}})).unwrap();
        assert!(matches!(text.as_slice(),[Output::Event(Kind::Text,s,None, None)] if s=="ok"));
        let call = c.receive(json!({"type":"assistant","message":{"content":[{"type":"text","text":"ok"},{"type":"tool_use","name":"Bash","input":{"command":"pwd"},"id":"tool"}]}})).unwrap();
        assert!(
            matches!(call.as_slice(),[Output::Observed(Kind::ToolStart,_,Some(id),o)] if id=="tool" && o.command.as_deref()==Some("pwd") && o.status==OutcomeStatus::Started)
        );
        let reply = c.receive(json!({"type":"user","message":{"content":[{"type":"tool_result","content":"/project","tool_use_id":"tool"}]}})).unwrap();
        assert!(
            matches!(reply.as_slice(),[Output::Observed(Kind::ToolResult,s,Some(id),o)] if s=="/project" && id=="tool" && o.status==OutcomeStatus::Unknown)
        );
        let events = c
            .receive(json!({"type":"result","subtype":"success","is_error":false,"result":"ok"}))
            .unwrap();
        assert!(matches!(
            events.as_slice(),
            [Output::Event(Kind::Completed, _, None, None)]
        ));
    }
}
