//! Plays the Catalyst CLI and each coding agent for the process tests, over
//! the wire formats the real ones use. The name it is run under picks the
//! part, and the first word of a message picks what the agent does with it.
//! It reaches no network and reads nothing outside its own folder.
use serde_json::{json, Value};
use std::{
    io::{BufRead, Read, Write},
    path::PathBuf,
    process::{exit, Command, Stdio},
    sync::mpsc::{channel, Receiver, RecvTimeoutError},
    time::Duration,
};

const EMAIL: &str = "person@example.invalid";

fn home() -> PathBuf {
    std::env::current_exe().unwrap().parent().unwrap().into()
}
/// A file beside the program changes one answer, so a test can sign an agent
/// out or update it while its chat is open.
fn told(name: &str, usual: &str) -> String {
    std::fs::read_to_string(home().join(name)).map_or_else(|_| usual.into(), |v| v.trim().into())
}
fn log(line: &str) {
    let mut file = std::fs::File::options()
        .create(true)
        .append(true)
        .open(home().join("log"))
        .unwrap();
    writeln!(file, "{} {line}", std::process::id()).unwrap();
}
fn say(value: Value) {
    let mut out = std::io::stdout().lock();
    let _ = writeln!(out, "{value}").and_then(|()| out.flush());
}

fn main() {
    let exe = std::env::current_exe().unwrap();
    let part = exe.file_stem().unwrap().to_str().unwrap().to_owned();
    let args: Vec<String> = std::env::args().skip(1).collect();
    let words: Vec<&str> = args.iter().map(String::as_str).collect();
    match part.as_str() {
        "openbox" => openbox(&words),
        _ if words.contains(&"--help") => help(&part),
        "claude" if words[0] == "auth" => say(
            json!({"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty",
                "subscriptionType":"team","email":told("email", EMAIL),"orgId":"org-1"}),
        ),
        _ => Agent::new(&part, &words).serve(),
    }
}

fn help(part: &str) {
    println!(
        "{}",
        match part {
            "claude" => "auth status --json --print --verbose --input-format --output-format stream-json --include-partial-messages --permission-prompt-tool --session-id",
            "codex" => "app-server",
            _ => "acp --trust-workspace --provider",
        }
    );
}

fn openbox(words: &[&str]) {
    log(&format!("openbox {}", words.join(" ")));
    match words {
        ["version", ..] => say(json!({"schema_version":1,"version":"1.0.0",
            "provider_runtime_manifest_sha256":told("manifest", &"a".repeat(64))})),
        ["setup", "managed-engine", ..] => {
            say(json!({"schema_version":1,"event":"result","ok":true,
            "managed_engine":{"state":told("engine", "current")}}))
        }
        ["setup", "runtime", ..] => {
            let mut text = String::new();
            std::io::stdin().read_to_string(&mut text).unwrap();
            let ask: Value = serde_json::from_str(&text).unwrap();
            let provider = ask["provider"].as_str().unwrap();
            let program = provider.split('-').next().unwrap();
            let program = format!("{program}{}", std::env::consts::EXE_SUFFIX);
            say(
                json!({"schema_version":1,"provider":provider,"surface":"bundled",
                "runtime_source":"external-verified","version":told("version", "1.0.0"),
                "executable":home().join(program),"auth_mode":told("auth", "subscription"),
                "account_generation":told("generation", "g1")}),
            );
        }
        ["session", "show", ..] => {
            let reference = words.iter().find(|word| word.starts_with("sref1_"));
            say(
                json!({"schema_version":1,"session_ref":reference,"project_root":told("project", "")}),
            )
        }
        ["session", "workspace-interaction", ..] => say(json!({"schema_version":1})),
        _ => exit(2),
    }
}

/// One coding agent's side of a conversation.
struct Agent {
    kind: String,
    session: String,
    root: String,
    frames: Receiver<Value>,
    /// What a request for permission or a finished turn must answer.
    turn: u64,
    prompt: Value,
}

impl Agent {
    fn new(kind: &str, words: &[&str]) -> Self {
        log(&format!("{kind} started"));
        let (tx, frames) = channel();
        let name = kind.to_owned();
        std::thread::spawn(move || {
            for line in std::io::stdin().lock().lines().map_while(Result::ok) {
                log(&format!("{name} heard {line}"));
                if tx.send(serde_json::from_str(&line).unwrap()).is_err() {
                    return;
                }
            }
        });
        let id = words.iter().position(|word| *word == "--session-id");
        Self {
            kind: kind.into(),
            session: id.map_or_else(
                || format!("{kind}-{}", std::process::id()),
                |i| words[i + 1].into(),
            ),
            root: std::env::current_dir()
                .unwrap()
                .to_string_lossy()
                .into_owned(),
            frames,
            turn: 0,
            prompt: Value::Null,
        }
    }

    fn serve(mut self) {
        while let Ok(frame) = self.frames.recv() {
            if let Some(text) = self.prompt_of(&frame) {
                self.turn += 1;
                self.answer(&text);
            } else {
                self.negotiate(&frame);
            }
        }
    }

    fn negotiate(&mut self, frame: &Value) {
        let id = &frame["id"];
        match (self.kind.as_str(), frame["method"].as_str()) {
            ("claude", _) if frame["request"]["subtype"] == "initialize" => say(json!({
                "type":"control_response","response":{"subtype":"success","request_id":"init","response":{
                    "commands":[{"name":"review","description":"Review the changes","source":"project"}],
                    "account":{"email":told("email", EMAIL),"apiProvider":"firstParty","subscriptionType":"Claude Team"},
                    "stored_login_organization_uuid":"org-1"}}})),
            ("codex", Some("initialize")) => {
                say(json!({"id":id,"result":{"userAgent":"stand-in"}}))
            }
            ("codex", Some("account/read")) => {
                say(json!({"id":id,"result":{"userId":"user-1","account":{
                "type":"chatgpt","email":told("email", EMAIL),"planType":"team","workspaceName":null}}}))
            }
            ("codex", Some("thread/start")) => say(json!({"id":id,"result":{
                "thread":{"id":self.session,"cwd":self.root},"cwd":self.root,"modelProvider":"openai",
                "model":"gpt-5.5","sandbox":{"type":"readOnly","networkAccess":false},
                "approvalPolicy":"on-request","approvalsReviewer":"user"}})),
            ("codex", Some("skills/list")) => say(
                json!({"id":id,"result":{"data":[{"cwd":self.root,"errors":[],
                "skills":[{"name":"review","enabled":true,"description":"Review the changes","scope":"repo","path":"/skills/review"}]}]}}),
            ),
            ("muse", Some("initialize")) => say(
                json!({"jsonrpc":"2.0","id":id,"result":{"protocolVersion":1,
                "agentCapabilities":{"loadSession":true,"promptCapabilities":{"image":true}}}}),
            ),
            ("muse", Some("session/new")) => {
                say(
                    json!({"jsonrpc":"2.0","id":id,"result":{"sessionId":self.session,
                    "models":{"currentModelId":"muse-1"}}}),
                );
                self.update(
                    json!({"sessionUpdate":"available_commands_update","availableCommands":[
                    {"name":"review","description":"Review the changes"}]}),
                );
            }
            _ => {}
        }
    }

    /// The words of a message, if this frame is one.
    fn prompt_of(&mut self, frame: &Value) -> Option<String> {
        let words = match self.kind.as_str() {
            "claude" if frame["type"] == "user" => &frame["message"]["content"],
            "codex" if frame["method"] == "turn/start" => &frame["params"]["input"],
            "muse" if frame["method"] == "session/prompt" => &frame["params"]["prompt"],
            _ => return None,
        };
        self.prompt = frame["id"].clone();
        let text = |block: &Value| block["text"].as_str().map(str::to_owned);
        Some(match words {
            Value::String(text) => text.clone(),
            Value::Array(blocks) => {
                let files = blocks.iter().filter(|b| text(b).is_none()).count();
                let said: Vec<_> = blocks.iter().filter_map(text).collect();
                format!("{} (files: {files})", said.join("\n"))
            }
            _ => String::new(),
        })
    }

    fn turn_id(&self) -> String {
        format!("turn-{}", self.turn)
    }
    fn update(&self, update: Value) {
        say(
            json!({"jsonrpc":"2.0","method":"session/update","params":{"sessionId":self.session,"update":update}}),
        );
    }
    fn event(&self, method: &str, mut params: Value) {
        params["threadId"] = json!(self.session);
        params["turnId"] = json!(self.turn_id());
        say(json!({"method":method,"params":params}));
    }

    fn begin(&self) {
        match self.kind.as_str() {
            "claude" => say(
                json!({"type":"system","subtype":"init","session_id":self.session,"model":"sonnet"}),
            ),
            "codex" => say(json!({"id":self.prompt,"result":{"turn":{"id":self.turn_id()}}})),
            _ => {}
        }
    }
    fn text(&self, words: &str) {
        match self.kind.as_str() {
            "claude" => say(json!({"type":"stream_event","session_id":self.session,"parent_tool_use_id":null,
                "event":{"type":"content_block_delta","delta":{"type":"text_delta","text":words}}})),
            "codex" => self.event("item/agentMessage/delta", json!({"delta":words})),
            _ => self.update(json!({"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":words}})),
        }
    }
    /// Runs one command that prints "42 passed".
    fn tool(&self) {
        match self.kind.as_str() {
            "claude" => {
                say(
                    json!({"type":"assistant","session_id":self.session,"message":{"content":[
                    {"type":"tool_use","id":"tool-1","name":"Bash","input":{"command":"go test ./..."}}]}}),
                );
                say(
                    json!({"type":"user","session_id":self.session,"message":{"content":[
                    {"type":"tool_result","tool_use_id":"tool-1","content":"42 passed","is_error":false}]}}),
                );
            }
            "codex" => {
                let item = json!({"type":"commandExecution","id":"tool-1","command":"go test ./...","cwd":self.root});
                self.event("item/started", json!({"item":item}));
                let mut item = item;
                item["status"] = json!("completed");
                item["exitCode"] = json!(0);
                item["aggregatedOutput"] = json!("42 passed");
                self.event("item/completed", json!({"item":item}));
            }
            _ => {
                self.update(json!({"sessionUpdate":"tool_call","toolCallId":"tool-1","title":"go test ./...","status":"in_progress"}));
                self.update(json!({"sessionUpdate":"tool_call_update","toolCallId":"tool-1","status":"completed",
                    "content":[{"type":"content","content":{"type":"text","text":"42 passed"}}]}));
            }
        }
    }
    fn end(&self, how: &str) {
        match self.kind.as_str() {
            "claude" => say(
                json!({"type":"result","session_id":self.session,"is_error":how == "failed",
                "subtype":if how == "completed" { "success" } else { "error_during_execution" },"result":""}),
            ),
            "codex" => say(
                json!({"method":"turn/completed","params":{"threadId":self.session,
                "turn":{"id":self.turn_id(),"status":how}}}),
            ),
            _ => say(
                json!({"jsonrpc":"2.0","id":self.prompt,"result":{"stopReason":match how {
                "completed" => "end_turn", "interrupted" => "cancelled", _ => "refusal" }}}),
            ),
        }
    }
    /// Asks before a command and waits for the answer. None is a stop.
    fn permission(&self) -> Option<bool> {
        match self.kind.as_str() {
            "claude" => say(
                json!({"type":"control_request","session_id":self.session,"request_id":"ask-1",
                "request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"rm build.log"}}}),
            ),
            "codex" => say(
                json!({"id":"ask-1","method":"item/commandExecution/requestApproval","params":{
                "threadId":self.session,"turnId":self.turn_id(),"command":"rm build.log","cwd":self.root}}),
            ),
            _ => say(
                json!({"jsonrpc":"2.0","id":"ask-1","method":"session/request_permission","params":{
                "sessionId":self.session,"toolCall":{"title":"rm build.log"},"options":[
                    {"kind":"allow_once","optionId":"yes"},{"kind":"reject_once","optionId":"no"}]}}),
            ),
        }
        loop {
            let frame = self.frames.recv().ok()?;
            if stopped(&frame) {
                self.interrupted(&frame);
                return None;
            }
            let answer = [
                &frame["response"]["response"]["behavior"],
                &frame["result"]["decision"],
                &frame["result"]["outcome"]["optionId"],
            ]
            .into_iter()
            .find_map(Value::as_str);
            if let Some(answer) = answer {
                if matches!(answer, "allow" | "accept" | "yes") {
                    return Some(true);
                }
                // A stop declines the question first, then follows it.
                return match self.frames.recv_timeout(Duration::from_millis(100)) {
                    Ok(frame) if stopped(&frame) => {
                        self.interrupted(&frame);
                        None
                    }
                    _ => Some(false),
                };
            }
        }
    }
    fn interrupted(&self, frame: &Value) {
        match self.kind.as_str() {
            "claude" => say(json!({"type":"control_response","session_id":self.session,
                "response":{"subtype":"success","request_id":"interrupt"}})),
            "codex" => say(json!({"id":frame["id"],"result":{}})),
            _ => {}
        }
        self.end("interrupted");
    }

    fn answer(&self, message: &str) {
        self.begin();
        match message.split_whitespace().next().unwrap_or_default() {
            "work" => {
                self.text("I’ll run the tests. ");
                self.tool();
                self.text("All tests pass.");
                self.end("completed");
            }
            "ask" => match self.permission() {
                Some(true) => {
                    self.text("Removed it.");
                    self.end("completed");
                }
                Some(false) => {
                    self.text("Left it alone.");
                    self.end("completed");
                }
                None => {}
            },
            // Keeps talking until it is stopped.
            "slow" => {
                for n in 0.. {
                    self.text(&format!("{n} "));
                    match self.frames.recv_timeout(Duration::from_millis(20)) {
                        Ok(frame) if stopped(&frame) => return self.interrupted(&frame),
                        Err(RecvTimeoutError::Disconnected) => return,
                        _ => {}
                    }
                }
            }
            "deaf" => {
                self.text("Not listening.");
                std::thread::sleep(Duration::from_secs(120));
            }
            // Leaves a helper of its own running.
            "helper" => {
                let mut child = Command::new("sleep")
                    .arg("120")
                    .stdin(Stdio::null())
                    .spawn()
                    .unwrap();
                log(&format!("helper {}", child.id()));
                self.text("Started a helper.");
                let _ = child.wait();
            }
            "crash" => {
                self.text("About to stop.");
                exit(3);
            }
            "garbage" => {
                self.text("Before.");
                println!("this is not a message");
                std::thread::sleep(Duration::from_secs(120));
            }
            "flood" => {
                self.text("Before.");
                let mut out = std::io::stdout().lock();
                let _ = out.write_all(&vec![b'x'; 2 << 20]);
                let _ = out.flush();
                std::thread::sleep(Duration::from_secs(120));
            }
            "fail" => self.end("failed"),
            _ => {
                self.text(&format!("You said: {message}"));
                self.end("completed");
            }
        }
    }
}

fn stopped(frame: &Value) -> bool {
    frame["request"]["subtype"] == "interrupt"
        || matches!(
            frame["method"].as_str(),
            Some("turn/interrupt" | "session/cancel")
        )
}
