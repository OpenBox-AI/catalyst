use super::*;

pub(super) struct Muse {
    restricted: bool,
    probe: Probe,
    root: String,
    session: Option<String>,
    early_catalog: Option<(String, Vec<Entry>)>,
    request: u64,
    pending: Option<Permission>,
    permission_count: u64,
    running: bool,
    cancelling: bool,
}

struct Permission {
    id: Value,
    action: String,
    allow: String,
    reject: Option<String>,
}

fn request(id: u64, method: &str, params: Value) -> Value {
    json!({"jsonrpc":"2.0","id":id,"method":method,"params":params})
}

fn permission_reply(id: &Value, option: Option<&str>) -> Value {
    let outcome = match option {
        Some(option) => json!({"outcome":"selected","optionId":option}),
        None => json!({"outcome":"cancelled"}),
    };
    json!({"jsonrpc":"2.0","id":id,"result":{"outcome":outcome}})
}

fn commands(update: &Value) -> Result<Vec<Entry>, Reason> {
    let commands = update["availableCommands"]
        .as_array()
        .ok_or(Reason::Protocol)?;
    Ok(commands
        .iter()
        .filter_map(|item| {
            let name = item["name"].as_str()?;
            if name.is_empty()
                || name.starts_with('/')
                || name.chars().any(|c| c.is_whitespace() || c.is_control())
            {
                return None;
            }
            Some(Entry {
                name: name.into(),
                key: name.into(),
                trigger: "/".into(),
                description: item["description"].as_str().unwrap_or_default().into(),
                source: "Muse Code".into(),
                hint: item["input"]["hint"].as_str().unwrap_or_default().into(),
                enabled: true,
            })
        })
        .collect())
}

fn tool_events(update: &Value) -> Vec<Output> {
    let id = identifier(&update["toolCallId"]);
    let mut events = Vec::new();
    if update["sessionUpdate"] == "tool_call" {
        let mut observation = Observation {
            status: OutcomeStatus::Started,
            ..Default::default()
        };
        if update["kind"] == "execute" {
            observation.command = observed_text(&update["rawInput"]["command"]);
            observation.cwd = observed_text(&update["rawInput"]["cwd"]);
        }
        events.push(Output::Observed(
            Kind::ToolStart,
            update["title"].as_str().unwrap_or("Tool").into(),
            id.clone(),
            observation,
        ));
    }
    if let Some(items) = update["content"].as_array() {
        for item in items {
            match item["type"].as_str() {
                Some("diff") => {
                    let path = item["path"].as_str().unwrap_or_default();
                    let old = item["oldText"].as_str().unwrap_or_default();
                    let new = item["newText"].as_str().unwrap_or_default();
                    events.push(Output::Event(
                        Kind::Patch,
                        format!("{path}\nBefore\n{old}\nAfter\n{new}"),
                        None,
                        None,
                    ));
                }
                Some("content") => {
                    if let Some(text) = item["content"]["text"].as_str() {
                        events.push(Output::Event(Kind::ToolResult, text.into(), None, None));
                    }
                }
                _ => {}
            }
        }
    }
    if let Some(status @ ("completed" | "failed")) = update["status"].as_str() {
        let observation = Observation {
            status: if status == "failed" {
                OutcomeStatus::Failed
            } else {
                OutcomeStatus::Completed
            },
            ..Default::default()
        };
        events.push(Output::Observed(
            Kind::ToolResult,
            status.into(),
            id,
            observation,
        ));
    }
    events
}

impl Muse {
    fn permission(&mut self, id: &Value, params: &Value) -> Result<Vec<Output>, Reason> {
        if !id.is_string() && !id.is_number() {
            return Err(Reason::Protocol);
        }
        let option = |kind: &str| {
            params["options"]
                .as_array()?
                .iter()
                .find(|o| o["kind"] == kind)?["optionId"]
                .as_str()
                .filter(|s| !s.is_empty())
                .map(String::from)
        };
        let reject = option("reject_once");
        let allow = option("allow_once");
        if self.restricted
            || !self.running
            || self.cancelling
            || self.pending.is_some()
            || allow.is_none()
            || allow == reject
        {
            return Ok(vec![Output::Write(permission_reply(id, None))]);
        }
        self.permission_count += 1;
        let action = format!("muse-{}", self.permission_count);
        self.pending = Some(Permission {
            id: id.clone(),
            action: action.clone(),
            allow: allow.ok_or(Reason::Protocol)?,
            reject,
        });
        let title = params["toolCall"]["title"]
            .as_str()
            .unwrap_or("Muse Code requests permission");
        Ok(vec![Output::Event(
            Kind::Permission,
            title.into(),
            Some(action),
            None,
        )])
    }

    fn notification(&mut self, frame: &Value, method: &str) -> Result<Vec<Output>, Reason> {
        if !matches!(method, "session/update" | "session/request_permission") {
            return Ok(if frame.get("id").is_some() {
                vec![Output::Write(
                    json!({"jsonrpc":"2.0","id":frame["id"],"error":{"code":-32601,"message":"Method not found"}}),
                )]
            } else {
                vec![]
            });
        }
        let params = &frame["params"];
        let session = params["sessionId"].as_str().ok_or(Reason::Protocol)?;
        if self.session.as_deref().is_some_and(|s| s != session) {
            return Err(Reason::Protocol);
        }
        if method == "session/request_permission" {
            return self.permission(&frame["id"], params);
        }
        let update = &params["update"];
        match update["sessionUpdate"].as_str() {
            Some("available_commands_update") => {
                let entries = commands(update)?;
                if self.request == 2 {
                    self.early_catalog = Some((session.into(), entries));
                    return Ok(vec![]);
                }
                Ok(vec![Output::Catalog(entries)])
            }
            // History replay during session/load does not belong to a live turn.
            _ if !self.running => Ok(vec![]),
            Some("agent_message_chunk") => Ok(update["content"]["text"]
                .as_str()
                .map(|text| Output::Event(Kind::Text, text.into(), None, None))
                .into_iter()
                .collect()),
            Some("tool_call" | "tool_call_update") => Ok(tool_events(update)),
            _ => Ok(vec![]),
        }
    }
}

impl Codec for Muse {
    fn restrict(&mut self) -> Result<(), Reason> {
        if self.session.is_some() || self.request != 1 {
            return Err(Reason::Stale);
        }
        self.restricted = true;
        Ok(())
    }
    fn probe(&self) -> &Probe {
        &self.probe
    }
    fn new(root: &str, resume: Option<&str>) -> Self {
        Self {
            restricted: false,
            probe: Probe::default(),
            root: root.into(),
            session: resume.map(String::from),
            early_catalog: None,
            request: 1,
            pending: None,
            permission_count: 0,
            running: false,
            cancelling: false,
        }
    }

    fn args(&self) -> Vec<String> {
        if self.restricted {
            return [
                "acp",
                "--provider",
                "meta",
                "--disable-write",
                "--disable-shell",
                "--sandbox-network",
                "restricted",
            ]
            .map(String::from)
            .into();
        }
        vec![
            "acp".into(),
            "--trust-workspace".into(),
            "--provider".into(),
            "meta".into(),
        ]
    }

    fn init(&mut self) -> Result<Vec<Value>, Reason> {
        Ok(vec![request(
            1,
            "initialize",
            json!({"protocolVersion":1,"clientCapabilities":{}}),
        )])
    }

    fn input(&mut self, input: Input<'_>) -> Result<Vec<Value>, Reason> {
        let session = self.session.as_deref().ok_or(Reason::Stale)?;
        match input {
            Input::Send {
                text,
                selection,
                attachments,
            } => {
                if self.running {
                    return Err(Reason::Busy);
                }
                let prompt = match selection {
                    Some(entry) if text.is_empty() => format!("/{}", entry.key),
                    Some(entry) => format!("/{} {text}", entry.key),
                    None => text.to_owned(),
                };
                let blocks = prompt_blocks(&prompt, &attachments, |mime, data| {
                    if self.probe.image != Some(true) {
                        return Err(Reason::Unavailable);
                    }
                    Ok(json!({"type":"image","mimeType":mime,"data":data}))
                })?;
                let frame = request(
                    self.request + 1,
                    "session/prompt",
                    json!({"sessionId":session,"prompt":blocks}),
                );
                check_frame(&frame)?;
                self.request += 1;
                self.running = true;
                Ok(vec![frame])
            }
            Input::Cancel => {
                self.cancelling = true;
                let mut frames = vec![
                    json!({"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":session}}),
                ];
                if let Some(p) = self.pending.take() {
                    frames.push(permission_reply(&p.id, None));
                }
                Ok(frames)
            }
            Input::Permission { action_id, allow } => {
                let p = self
                    .pending
                    .as_ref()
                    .filter(|p| p.action == action_id)
                    .ok_or(Reason::Stale)?;
                let reply = permission_reply(
                    &p.id,
                    if allow {
                        Some(&p.allow)
                    } else {
                        p.reject.as_deref()
                    },
                );
                self.pending = None;
                Ok(vec![reply])
            }
            Input::Reload => Err(Reason::Unavailable),
        }
    }

    fn receive(&mut self, frame: Value) -> Result<Vec<Output>, Reason> {
        if frame["jsonrpc"] != "2.0" {
            return Err(Reason::Protocol);
        }
        if let Some(method) = frame["method"].as_str() {
            return self.notification(&frame, method);
        }
        if frame["id"] != self.request {
            return Err(Reason::Protocol);
        }
        let result = &frame["result"];
        match self.request {
            1 => {
                if result["protocolVersion"] != 1 {
                    return Err(Reason::Protocol);
                }
                let mut params = json!({"cwd":self.root,"mcpServers":[]});
                let method = if let Some(id) = &self.session {
                    if result["agentCapabilities"]["loadSession"] != true {
                        return Err(Reason::UnsafeResume);
                    }
                    params["sessionId"] = json!(id);
                    "session/load"
                } else {
                    "session/new"
                };
                let caps = &result["agentCapabilities"];
                let prompt = &caps["promptCapabilities"];
                self.probe.image = prompt["image"].as_bool();
                self.probe.audio = prompt["audio"].as_bool();
                self.probe.embedded_context = prompt["embeddedContext"].as_bool();
                self.probe.load_session = caps["loadSession"].as_bool();
                self.request = 2;
                Ok(vec![Output::Write(request(2, method, params))])
            }
            2 => {
                if !result.is_object() {
                    return Err(Reason::Protocol);
                }
                let id = result["sessionId"]
                    .as_str()
                    .or(self.session.as_deref())
                    .filter(|s| !s.is_empty())
                    .ok_or(Reason::Protocol)?;
                if self.session.as_deref().is_some_and(|s| s != id) {
                    return Err(Reason::UnsafeResume);
                }
                if self.restricted {
                    if !result["modes"]["availableModes"]
                        .as_array()
                        .is_some_and(|modes| modes.iter().any(|m| m["id"] == "denyUnmatched"))
                    {
                        return Err(Reason::Unqualified);
                    }
                    self.session = Some(id.into());
                    self.request = 3;
                    return Ok(vec![Output::Write(request(
                        3,
                        "session/set_mode",
                        json!({"sessionId":self.session,"modeId":"denyUnmatched"}),
                    ))]);
                }
                let mut output = vec![Output::Ready(id.into())];
                if let Some((source, catalog)) = self.early_catalog.take() {
                    if source != id {
                        return Err(Reason::Protocol);
                    }
                    output.push(Output::Catalog(catalog));
                }
                self.probe.model = identifier(&result["models"]["currentModelId"]);
                self.probe.resumed = Some(self.session.is_some());
                self.session = Some(id.into());
                self.request = 3;
                Ok(output)
            }
            // denyUnmatched still allows matching rules. ACP exposes no complete
            // effective policy for MCP or delegation in this response.
            3 if self.restricted => Err(Reason::Unqualified),
            _ if self.running => {
                self.running = false;
                self.cancelling = false;
                self.pending = None;
                let kind = match result["stopReason"].as_str() {
                    Some("cancelled") => Kind::Cancelled,
                    Some("end_turn") => Kind::Completed,
                    _ => Kind::Error,
                };
                Ok(vec![Output::Event(kind, String::new(), None, None)])
            }
            _ => Err(Reason::Protocol),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn initialize(muse: &mut Muse, load: bool) -> Result<Vec<Output>, Reason> {
        assert_eq!(muse.init()?[0]["params"]["clientCapabilities"], json!({}));
        muse.receive(json!({"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":load}}}))
    }

    #[test]
    fn prompt_capabilities_are_session_bound_and_preserve_unknown() {
        for image in [json!(true), json!(false), json!("true"), Value::Null] {
            let mut session = Session::new(Provider::Muse, "/demo", None);
            let init = json!({"jsonrpc":"2.0","id":1,"result":{
                "protocolVersion":1,"agentCapabilities":{"loadSession":false,
                "promptCapabilities":{"image":image,"embeddedContext":true}}}});
            session
                .receive(&serde_json::to_vec(&init).unwrap())
                .unwrap();
            assert_eq!(session.probe().embedded_context, None);
            session.receive(br#"{"jsonrpc":"2.0","id":2,"result":{"sessionId":"a","models":{"currentModelId":"trial"}}}"#).unwrap();
            let probe = session.probe();
            assert_eq!(probe.model.as_deref(), Some("trial"));
            assert_eq!(probe.image, image.as_bool());
            assert_eq!(probe.audio, None);
            assert_eq!(probe.embedded_context, Some(true));
            assert_eq!(probe.load_session, Some(false));
            assert_eq!(probe.resumed, Some(false));
        }
    }

    #[test]
    fn tool_content_is_not_a_terminal_result() {
        let events = tool_events(
            &json!({"sessionUpdate":"tool_call_update","toolCallId":"abc",
            "content":[{"type":"content","content":{"text":"completed"}}],"status":"failed"}),
        );
        assert!(matches!(events.as_slice(), [
            Output::Event(Kind::ToolResult, _, None, None),
            Output::Observed(Kind::ToolResult, status, Some(id), o)
        ] if status=="failed" && id=="abc" && o.status==OutcomeStatus::Failed && o.exit_code.is_none()));
    }

    fn catalog(id: &str, name: &str) -> Value {
        json!({"jsonrpc":"2.0","method":"session/update","params":{"sessionId":id,"update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":name,"description":"Skill","input":{"hint":"file"}}]}}})
    }

    #[test]
    fn catalog_is_bound_to_the_confirmed_session_and_replaced() {
        let mut muse = Muse::new("/project", None);
        assert_eq!(
            muse.args(),
            ["acp", "--trust-workspace", "--provider", "meta"]
        );
        let output = initialize(&mut muse, false).unwrap();
        assert!(
            matches!(&output[..],[Output::Write(frame)] if frame["method"] == "session/new" && frame["params"]["cwd"] == "/project")
        );
        assert!(muse.receive(catalog("a", "first")).unwrap().is_empty());
        let out = muse
            .receive(json!({"jsonrpc":"2.0","id":2,"result":{"sessionId":"a"}}))
            .unwrap();
        assert!(
            matches!(&out[..],[Output::Ready(id),Output::Catalog(entries)] if id == "a" && entries[0].name == "first")
        );
        assert!(matches!(
            muse.receive(catalog("b", "foreign")),
            Err(Reason::Protocol)
        ));
        let out = muse.receive(catalog("a", "second")).unwrap();
        let [Output::Catalog(entries)] = &out[..] else {
            panic!()
        };
        assert_eq!(entries.len(), 1);
        let prompt = muse
            .input(Input::Send {
                attachments: vec![],
                text: "README",
                selection: Some(&entries[0]),
            })
            .unwrap();
        assert_eq!(prompt[0]["params"]["prompt"][0]["text"], "/second README");
    }

    #[test]
    fn load_requires_capability_and_cancel_retires_permission() {
        let mut muse = Muse::new("/project", Some("a"));
        assert!(matches!(
            initialize(&mut muse, false),
            Err(Reason::UnsafeResume)
        ));
        let out = initialize(&mut muse, true).unwrap();
        assert!(
            matches!(&out[..],[Output::Write(f)] if f["method"]=="session/load" && f["params"]["sessionId"]=="a")
        );
        muse.receive(json!({"jsonrpc":"2.0","id":2,"result":{}}))
            .unwrap();
        let prompt = muse
            .input(Input::Send {
                attachments: vec![],
                text: "hello",
                selection: None,
            })
            .unwrap();
        let permission = json!({"jsonrpc":"2.0","id":"p","method":"session/request_permission","params":{"sessionId":"a","toolCall":{"title":"Read"},"options":[{"kind":"allow_always","optionId":"persist"},{"kind":"allow_once","optionId":"once"}]}});
        let out = muse.receive(permission.clone()).unwrap();
        let [Output::Event(Kind::Permission, _, Some(action), None)] = &out[..] else {
            panic!()
        };
        let answer = muse
            .input(Input::Permission {
                action_id: action,
                allow: true,
            })
            .unwrap();
        assert_eq!(answer[0]["result"]["outcome"]["optionId"], "once");
        muse.receive(permission).unwrap();
        assert!(matches!(
            muse.input(Input::Permission {
                action_id: action,
                allow: true
            }),
            Err(Reason::Stale)
        ));
        let cancel = muse.input(Input::Cancel).unwrap();
        assert_eq!(cancel[0]["method"], "session/cancel");
        assert_eq!(cancel[1]["result"]["outcome"]["outcome"], "cancelled");
        let out = muse
            .receive(
                json!({"jsonrpc":"2.0","id":prompt[0]["id"],"result":{"stopReason":"cancelled"}}),
            )
            .unwrap();
        assert!(matches!(
            &out[..],
            [Output::Event(Kind::Cancelled, _, _, None)]
        ));
    }
}
