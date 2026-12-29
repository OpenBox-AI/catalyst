//! Codex App Server v2 over newline-delimited stdio. Provider paths and RPC
//! identifiers stay here. Only host-selected catalog entries can invoke skills.
use super::*;
use std::collections::{HashMap, HashSet};

pub(super) struct Codex {
    restricted: bool,
    probe: Probe,
    root: String,
    expected_identity: Option<String>,
    verified_account: bool,
    resume: Option<String>,
    thread: Option<String>,
    serial: u64,
    requests: HashMap<u64, &'static str>,
    catalog: Vec<Entry>,
    loading: bool,
    reload_again: bool,
    starting: bool,
    turn: Option<String>,
    cancelling: bool,
    permission: Option<(String, Value, Option<FileReview>)>,
    proposed: Option<FileReview>,
}

struct FileReview {
    item: String,
    path: std::path::PathBuf,
    preview: String,
    original: std::fs::Metadata,
}

// A second link would let an edit inside the project change a file outside it.
#[cfg(windows)]
fn single_link(path: &std::path::Path) -> bool {
    use std::os::windows::io::AsRawHandle;
    use windows_sys::Win32::Storage::FileSystem::{
        GetFileInformationByHandle, BY_HANDLE_FILE_INFORMATION,
    };
    let Ok(file) = std::fs::File::open(path) else {
        return false;
    };
    let mut info = BY_HANDLE_FILE_INFORMATION::default();
    // SAFETY: file owns a live handle and info is writable for this call.
    let read = unsafe { GetFileInformationByHandle(file.as_raw_handle(), &mut info) };
    read != 0 && info.nNumberOfLinks == 1
}

impl FileReview {
    // The folder and the file must both still be where they say, with no link in
    // between. Compare in one form: Windows prefixes only some canonical paths.
    fn in_place(&self, root: &str) -> Option<bool> {
        let root = std::path::Path::new(root);
        let relative = self.path.strip_prefix(root).ok()?;
        let canonical = self.path.canonicalize().ok()?;
        Some(
            dunce::canonicalize(root).ok()? == root
                && canonical == root.canonicalize().ok()?.join(relative),
        )
    }

    fn current(&self, root: &str) -> bool {
        if self.in_place(root) != Some(true) {
            return false;
        }
        let Ok(now) = self.path.symlink_metadata() else {
            return false;
        };
        #[cfg(unix)]
        {
            use std::os::unix::fs::MetadataExt;
            if now.nlink() != 1
                || now.dev() != self.original.dev()
                || now.ino() != self.original.ino()
                || (now.ctime(), now.ctime_nsec())
                    != (self.original.ctime(), self.original.ctime_nsec())
            {
                return false;
            }
        }
        #[cfg(windows)]
        if !single_link(&self.path) {
            return false;
        }
        now.is_file()
            && now.len() == self.original.len()
            && now
                .modified()
                .is_ok_and(|m| Some(m) == self.original.modified().ok())
            && now.created().ok() == self.original.created().ok()
    }

    fn from_item(root: &str, item: &Value) -> Option<Self> {
        let [change] = item["changes"].as_array()?.as_slice() else {
            return None;
        };
        let kind = &change["kind"];
        let diff = change["diff"].as_str()?;
        let path = change["path"].as_str()?;
        if item["status"] != "inProgress"
            || kind["type"] != "update"
            || !kind["move_path"].is_null()
            || !kind["movePath"].is_null()
            || diff.trim().is_empty()
            || path.len() + diff.len() > 12000
            || path.chars().any(char::is_control)
            || diff.contains('\0')
        {
            return None;
        }
        let path = std::path::Path::new(root).join(path);
        let relative = path.strip_prefix(root).ok()?;
        if !relative
            .components()
            .all(|part| matches!(part, std::path::Component::Normal(_)))
        {
            return None;
        }
        let relative = relative.to_str()?;
        let preview = format!("Update {relative}\n\n{diff}");
        let review = Self {
            item: field(item, "id").ok()?.to_owned(),
            original: path.symlink_metadata().ok()?,
            path,
            preview,
        };
        review.current(root).then_some(review)
    }
}

fn field<'a>(value: &'a Value, name: &str) -> Result<&'a str, Reason> {
    value[name]
        .as_str()
        .filter(|v| !v.is_empty())
        .ok_or(Reason::Protocol)
}

// Opaque comparison value for the host only. The protocol has a user ID but
// exposes only a display name for the optional workspace, not a workspace ID.
pub(in crate::workspace) fn account_identity(result: &Value) -> Result<String, Reason> {
    let account = &result["account"];
    if account["type"] != "chatgpt" {
        return Err(Reason::UnknownBilling);
    }
    let user = result["userId"]
        .as_str()
        .filter(|x| !x.trim().is_empty())
        .ok_or(Reason::AccountChanged)?;
    let plan = account["planType"]
        .as_str()
        .filter(|x| !x.trim().is_empty() && *x != "unknown")
        .ok_or(Reason::UnknownBilling)?;
    let workspace = &account["workspaceName"];
    if !workspace.is_null() && workspace.as_str().is_none_or(|x| x.trim().is_empty()) {
        return Err(Reason::AccountChanged);
    }
    Ok(json!([user, plan, workspace]).to_string())
}

impl Codex {
    pub(super) fn with_identity(mut self, identity: &str) -> Self {
        self.expected_identity = Some(identity.to_owned());
        self
    }

    fn request(&mut self, method: &'static str, params: Value) -> Value {
        self.serial += 1;
        self.requests.insert(self.serial, method);
        json!({"id":self.serial,"method":method,"params":params})
    }

    fn connect(&mut self) -> Value {
        let mut params = json!({"cwd":self.root,"sandbox":"read-only",
            "approvalPolicy":"on-request","approvalsReviewer":"user"});
        if self.restricted {
            params["approvalPolicy"] = json!("never");
        }
        if let Some(id) = &self.resume {
            params["threadId"] = json!(id);
            self.request("thread/resume", params)
        } else {
            self.request("thread/start", params)
        }
    }

    fn reload(&mut self) -> Vec<Value> {
        self.catalog.clear();
        if self.loading {
            self.reload_again = true;
            return vec![];
        }
        self.loading = true;
        vec![self.request(
            "skills/list",
            json!({"cwds":[self.root],"forceReload":true}),
        )]
    }

    fn entries(&self, result: &Value) -> Result<Vec<Entry>, Reason> {
        let [row] = result["data"]
            .as_array()
            .ok_or(Reason::Protocol)?
            .as_slice()
        else {
            return Err(Reason::Protocol);
        };
        if row["cwd"] != self.root {
            return Err(Reason::ProjectChanged);
        }
        let mut entries = vec![Entry {
            name: "compact".into(),
            trigger: "/".into(),
            description: "Compact this conversation".into(),
            key: "thread/compact/start".into(),
            source: "Codex".into(),
            enabled: true,
            hint: String::new(),
        }];
        if !row["errors"].as_array().ok_or(Reason::Protocol)?.is_empty() {
            return Ok(entries);
        }
        // Don't guess precedence when multiple enabled definitions share a name.
        let mut seen = HashSet::new();
        let mut ambiguous = HashSet::new();
        for skill in row["skills"].as_array().ok_or(Reason::Protocol)? {
            let name = field(skill, "name")?;
            let enabled = skill["enabled"].as_bool().ok_or(Reason::Protocol)?;
            if enabled && !seen.insert(name) {
                ambiguous.insert(name);
            }
            entries.push(Entry {
                name: name.into(),
                trigger: "$".into(),
                description: skill["description"].as_str().unwrap_or_default().into(),
                source: field(skill, "scope")?.into(),
                key: field(skill, "path")?.into(),
                enabled,
                hint: String::new(),
            });
        }
        for entry in entries.iter_mut().skip(1) {
            entry.enabled &= !ambiguous.contains(entry.name.as_str());
        }
        Ok(entries)
    }

    fn interrupt(&mut self) -> Value {
        self.request(
            "turn/interrupt",
            json!({"threadId":self.thread,"turnId":self.turn}),
        )
    }

    fn bind_turn(&mut self, turn: &Value) -> Result<Vec<Output>, Reason> {
        let id = field(turn, "id")?;
        if self.turn.as_deref() == Some(id) {
            return Ok(vec![]);
        }
        if !self.starting {
            return Err(Reason::Protocol);
        }
        self.starting = false;
        self.turn = Some(id.into());
        Ok(if self.cancelling {
            vec![Output::Write(self.interrupt())]
        } else {
            vec![]
        })
    }

    fn response(&mut self, frame: &Value) -> Result<Vec<Output>, Reason> {
        let id = frame["id"].as_u64().ok_or(Reason::Protocol)?;
        let method = self.requests.remove(&id).ok_or(Reason::Protocol)?;
        let result = &frame["result"];
        if method == "turn/interrupt" {
            // A late interrupt may race completion. Only turn/completed settles it.
            return Ok(vec![]);
        }
        if !result.is_object() {
            if method == "skills/list" {
                self.loading = false;
                return Ok(vec![Output::Catalog(vec![])]);
            }
            return Err(Reason::Protocol);
        }
        Ok(match method {
            "initialize" => {
                field(result, "userAgent")?;
                vec![
                    Output::Write(json!({"method":"initialized","params":{}})),
                    Output::Write(self.request("account/read", json!({"refreshToken":false}))),
                ]
            }
            "account/read" => {
                if result["account"]["type"] != "chatgpt" {
                    return Err(Reason::UnknownBilling);
                }
                if let Some(expected) = &self.expected_identity {
                    if account_identity(result)? != *expected {
                        return Err(Reason::AccountChanged);
                    }
                }
                self.verified_account = true;
                let request = if self.resume.is_some() {
                    self.request(
                        "thread/read",
                        json!({"threadId":self.resume,"includeTurns":false}),
                    )
                } else {
                    self.connect()
                };
                vec![Output::Write(request)]
            }
            "thread/read" => {
                let t = &result["thread"];
                if Some(field(t, "id")?) != self.resume.as_deref()
                    || t["cwd"] != self.root
                    || t["modelProvider"] != "openai"
                    || !matches!(t["status"]["type"].as_str(), Some("idle" | "notLoaded"))
                {
                    return Err(Reason::UnsafeResume);
                }
                vec![Output::Write(self.connect())]
            }
            "thread/start" | "thread/resume" => {
                let thread = &result["thread"];
                let id = field(thread, "id")?;
                if self.resume.as_ref().is_some_and(|saved| saved != id)
                    || thread["cwd"] != self.root
                    || result["cwd"] != self.root
                    || result["modelProvider"] != "openai"
                    || result["sandbox"]["type"] != "readOnly"
                    || result["sandbox"]["networkAccess"] == true
                    || (self.restricted && result["sandbox"]["networkAccess"] != false)
                    || result["approvalPolicy"]
                        != (if self.restricted {
                            "never"
                        } else {
                            "on-request"
                        })
                    || result["approvalsReviewer"] != "user"
                {
                    return Err(Reason::Unqualified);
                }
                self.probe.model = identifier(&result["model"]);
                self.probe.read_only = Some(true);
                self.probe.on_request = Some(!self.restricted);
                self.probe.resumed = Some(method == "thread/resume");
                self.thread = Some(id.into());
                if self.restricted {
                    return Ok(vec![Output::Write(self.request(
                        "mcpServerStatus/list",
                        json!({"threadId":id,"limit":1,"detail":"toolsAndAuthOnly"}),
                    ))]);
                }
                let mut out: Vec<_> = self.reload().into_iter().map(Output::Write).collect();
                out.push(Output::Ready(id.into()));
                out
            }
            "mcpServerStatus/list" if self.restricted => {
                if result["data"] != json!([]) || !result["nextCursor"].is_null() {
                    return Err(Reason::Unqualified);
                }
                vec![Output::Ready(self.thread.clone().ok_or(Reason::Protocol)?)]
            }
            "skills/list" => {
                self.loading = false;
                if std::mem::take(&mut self.reload_again) {
                    return Ok(self.reload().into_iter().map(Output::Write).collect());
                }
                self.catalog = self.entries(result)?;
                vec![Output::Catalog(self.catalog.clone())]
            }
            "turn/start" => self.bind_turn(&result["turn"])?,
            "thread/compact/start" => vec![],
            _ => return Err(Reason::Protocol),
        })
    }
}

impl Codec for Codex {
    fn restrict(&mut self) -> Result<(), Reason> {
        if self.resume.is_some() || self.serial != 0 {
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
            expected_identity: None,
            verified_account: false,
            resume: resume.map(str::to_owned),
            thread: None,
            serial: 0,
            requests: HashMap::new(),
            catalog: vec![],
            loading: false,
            reload_again: false,
            starting: false,
            turn: None,
            cancelling: false,
            permission: None,
            proposed: None,
        }
    }

    fn args(&self) -> Vec<String> {
        let mut args: Vec<String> = vec!["app-server".into()];
        if self.restricted {
            for feature in [
                "apps",
                "multi_agent",
                "multi_agent_v2",
                "skill_mcp_dependency_install",
                "shell_tool",
            ] {
                args.push("--disable".into());
                args.push(feature.into());
            }
            args.push("-c".into());
            args.push("web_search=\"disabled\"".into());
        }
        args
    }

    fn init(&mut self) -> Result<Vec<Value>, Reason> {
        Ok(vec![self.request("initialize", json!({"clientInfo":{"name":"openbox","title":"OpenBox","version":env!("CARGO_PKG_VERSION")}}))])
    }

    fn input(&mut self, input: Input<'_>) -> Result<Vec<Value>, Reason> {
        let thread = self.thread.as_deref().ok_or(Reason::Closed)?;
        Ok(match input {
            Input::Reload => self.reload(),
            Input::Send {
                text,
                selection,
                attachments,
            } => {
                if self.starting || self.turn.is_some() {
                    return Err(Reason::Busy);
                }
                let mut items = prompt_blocks(text, &attachments, |mime, data| {
                    Ok(json!({"type":"image","url":format!("data:{mime};base64,{data}")}))
                })?;
                if let Some(entry) = selection {
                    let entry = self
                        .catalog
                        .iter()
                        .find(|e| {
                            e.enabled
                                && e.key == entry.key
                                && e.name == entry.name
                                && e.trigger == entry.trigger
                        })
                        .ok_or(Reason::Stale)?;
                    if entry.trigger == "/" {
                        if !matches!(text.trim(), "" | "/compact") {
                            return Err(Reason::Invalid);
                        }
                        self.starting = true;
                        return Ok(vec![
                            self.request("thread/compact/start", json!({"threadId":thread}))
                        ]);
                    }
                    items.push(json!({"type":"skill","name":entry.name,"path":entry.key}));
                }
                let frame = json!({"id":self.serial + 1,"method":"turn/start",
                    "params":{"threadId":thread,"input":items}});
                check_frame(&frame)?;
                self.serial += 1;
                self.requests.insert(self.serial, "turn/start");
                self.starting = true;
                vec![frame]
            }
            Input::Cancel => {
                if self.cancelling || (!self.starting && self.turn.is_none()) {
                    return Err(Reason::Stale);
                }
                self.cancelling = true;
                let mut messages = vec![];
                if let Some((_, id, _)) = self.permission.take() {
                    messages.push(json!({"id":id,"result":{"decision":"decline"}}));
                }
                if self.turn.is_some() {
                    messages.push(self.interrupt());
                }
                messages
            }
            Input::Permission { action_id, allow } => {
                if self.permission.as_ref().map(|(key, _, _)| key.as_str()) != Some(action_id) {
                    return Err(Reason::Stale);
                }
                let (_, id, review) = self.permission.take().ok_or(Reason::Stale)?;
                let allow = allow && review.is_none_or(|review| review.current(&self.root));
                let decision = if allow { "accept" } else { "decline" };
                vec![json!({"id":id,"result":{"decision":decision}})]
            }
        })
    }

    fn receive(&mut self, frame: Value) -> Result<Vec<Output>, Reason> {
        if frame.get("method").is_none() {
            return self.response(&frame);
        }
        let method = field(&frame, "method")?;
        let p = &frame["params"];
        let active = self.turn.is_some()
            && p["threadId"].as_str() == self.thread.as_deref()
            && p["turnId"].as_str() == self.turn.as_deref();
        if self.restricted && method.starts_with("mcpServer/") {
            return Err(Reason::Unqualified);
        }
        if let Some(id) = frame.get("id") {
            if self.restricted
                && matches!(
                    method,
                    "item/fileChange/requestApproval" | "item/commandExecution/requestApproval"
                )
            {
                return Ok(vec![Output::Write(
                    json!({"id":id,"result":{"decision":"decline"}}),
                )]);
            }
            if method == "item/tool/requestUserInput" {
                let mut out = vec![Output::Write(
                    json!({"id":id,"error":{"code":-32601,"message":"Interactive questions are unavailable"}}),
                )];
                if active && !self.cancelling {
                    out.extend(questions(&p["questions"]));
                }
                return Ok(out);
            }
            if method == "item/fileChange/requestApproval" {
                let decline = || {
                    vec![Output::Write(
                        json!({"id":id,"result":{"decision":"decline"}}),
                    )]
                };
                if !active || self.cancelling || self.permission.is_some() {
                    return Ok(decline());
                }
                let Some(review) = self.proposed.take().filter(|r| {
                    p["itemId"] == r.item && p["grantRoot"].is_null() && r.current(&self.root)
                }) else {
                    return Ok(decline());
                };
                self.serial += 1;
                let key = format!("approval-{}", self.serial);
                let preview = review.preview.clone();
                self.permission = Some((key.clone(), id.clone(), Some(review)));
                return Ok(vec![Output::Event(
                    Kind::Permission,
                    preview,
                    Some(key),
                    None,
                )]);
            }
            if method != "item/commandExecution/requestApproval" {
                return Ok(vec![Output::Write(
                    json!({"id":id,"error":{"code":-32601,"message":"Unsupported request"}}),
                )]);
            }
            let command = p["command"].as_str().unwrap_or_default();
            if !active
                || self.cancelling
                || self.permission.is_some()
                || command.trim().is_empty()
                || command.len() > 12000
                || p["cwd"] != self.root
                || !p["networkApprovalContext"].is_null()
                || !matches!(p["kind"].as_str(), None | Some("command"))
            {
                return Ok(vec![Output::Write(
                    json!({"id":id,"result":{"decision":"decline"}}),
                )]);
            }
            self.serial += 1;
            let key = format!("approval-{}", self.serial);
            self.permission = Some((key.clone(), id.clone(), None));
            return Ok(vec![Output::Event(
                Kind::Permission,
                command.into(),
                Some(key),
                None,
            )]);
        }
        if !self.restricted && method == "skills/changed" && self.thread.is_some() {
            let mut out = vec![Output::Catalog(vec![])];
            out.extend(self.reload().into_iter().map(Output::Write));
            return Ok(out);
        }
        if method == "account/updated"
            && self.verified_account
            && p["reason"] != "workspaceRoutingReady"
        {
            return Err(Reason::AccountChanged);
        }
        if self.thread.is_none() || p["threadId"].as_str() != self.thread.as_deref() {
            return Ok(vec![]);
        }
        if method == "turn/started" {
            return self.bind_turn(&p["turn"]);
        }
        if method == "turn/completed"
            && self.turn.is_some()
            && p["turn"]["id"].as_str() == self.turn.as_deref()
        {
            self.turn = None;
            self.permission = None;
            self.proposed = None;
            self.cancelling = false;
            let kind = match field(&p["turn"], "status")? {
                "interrupted" => Kind::Cancelled,
                "completed" => Kind::Completed,
                "failed" => Kind::Error,
                _ => return Err(Reason::Protocol),
            };
            return Ok(vec![Output::Event(kind, String::new(), None, None)]);
        }
        if !active {
            return Ok(vec![]);
        }
        // Bind the displayed patch to the active item only. A changed patch
        // cannot inherit approval, even when the RPC identifier is reused.
        if method == "item/fileChange/patchUpdated"
            || (matches!(method, "item/started" | "item/completed")
                && p["item"]["type"] == "fileChange")
        {
            let item = if method == "item/fileChange/patchUpdated" {
                &p["itemId"]
            } else {
                &p["item"]["id"]
            };
            if matches!(&self.permission,Some((_,_,Some(review))) if item==&review.item) {
                let (key, id, _) = self.permission.take().ok_or(Reason::Stale)?;
                return Ok(vec![
                    Output::Write(json!({"id":id,"result":{"decision":"decline"}})),
                    Output::Event(
                        Kind::ToolResult,
                        "File approval withdrawn because the proposal changed or ended.".into(),
                        Some(key),
                        None,
                    ),
                ]);
            }
            if method == "item/started" && !self.cancelling && self.permission.is_none() {
                self.proposed = FileReview::from_item(&self.root, &p["item"]);
            } else if self.proposed.as_ref().is_some_and(|r| item == &r.item) {
                self.proposed = None;
            }
        }
        let (kind, text) = match method {
            "item/agentMessage/delta" => (Kind::Text, field(p, "delta")?),
            "turn/diff/updated" => (Kind::Patch, p["diff"].as_str().ok_or(Reason::Protocol)?),
            "item/commandExecution/outputDelta" => (Kind::ToolResult, field(p, "delta")?),
            "item/started" | "item/completed" => {
                let item = &p["item"];
                let name = match field(item, "type")? {
                    "commandExecution" => field(item, "command")?,
                    "fileChange" => "File change",
                    "mcpToolCall" => field(item, "tool")?,
                    _ => return Ok(vec![]),
                };
                let started = method == "item/started";
                let command = item["type"] == "commandExecution";
                let code = if command && !started {
                    exit_code(&item["exitCode"])
                } else {
                    None
                };
                let status = if started {
                    OutcomeStatus::Started
                } else {
                    match item["status"].as_str() {
                        Some("completed") if code.is_some_and(|n| n != 0) => OutcomeStatus::Unknown,
                        Some("completed") => OutcomeStatus::Completed,
                        Some("failed") => OutcomeStatus::Failed,
                        Some("declined") => OutcomeStatus::Declined,
                        Some("cancelled") => OutcomeStatus::Cancelled,
                        _ => OutcomeStatus::Unknown,
                    }
                };
                let text = if started {
                    name
                } else {
                    item["aggregatedOutput"]
                        .as_str()
                        .filter(|s| !s.is_empty())
                        .or_else(|| item["status"].as_str())
                        .unwrap_or("Unknown")
                };
                return Ok(vec![Output::Observed(
                    if started {
                        Kind::ToolStart
                    } else {
                        Kind::ToolResult
                    },
                    text.into(),
                    identifier(&item["id"]),
                    Observation {
                        status,
                        exit_code: code,
                        command: command.then(|| observed_text(&item["command"])).flatten(),
                        cwd: command.then(|| observed_text(&item["cwd"])).flatten(),
                        ..Default::default()
                    },
                )]);
            }
            _ => return Ok(vec![]),
        };
        Ok(vec![Output::Event(kind, text.into(), None, None)])
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn account_change_stops_before_thread_start() {
        let mut account = json!({"userId":"u","account":{"type":"chatgpt","planType":"plus","workspaceName":"A"}});
        let identity = account_identity(&account).unwrap();
        let mut c = Codex::new("/a", None).with_identity(&identity);
        c.init().unwrap();
        c.receive(json!({"id":1,"result":{"userAgent":"codex"}}))
            .unwrap();
        account["account"]["workspaceName"] = json!("B");
        assert!(matches!(
            c.receive(json!({"id":2,"result":account})),
            Err(Reason::AccountChanged)
        ));
        account["userId"] = Value::Null;
        assert_eq!(account_identity(&account), Err(Reason::AccountChanged));
    }

    fn connected() -> Codex {
        let mut c = Codex::new("/a", None);
        let init = c.init().unwrap();
        assert_eq!(init[0]["method"], "initialize");
        let out = c
            .receive(json!({"id":1,"result":{"userAgent":"codex"}}))
            .unwrap();
        assert!(
            matches!(&out[..],[Output::Write(a),Output::Write(b)] if a["method"]=="initialized" && b["method"]=="account/read" && b["params"]["refreshToken"]==false)
        );
        let out = c
            .receive(json!({"id":2,"result":{"account":{"type":"chatgpt"}}}))
            .unwrap();
        assert!(
            matches!(&out[..],[Output::Write(a)] if a["method"]=="thread/start" && a["params"]["sandbox"]=="read-only")
        );
        let out = c.receive(json!({"id":3,"result":{"thread":{"cwd":"/a","id":"t"},"cwd":"/a","model":"trial","modelProvider":"openai","approvalPolicy":"on-request","approvalsReviewer":"user","sandbox":{"type":"readOnly"}}})).unwrap();
        assert!(
            matches!(&out[..],[Output::Write(a),Output::Ready(id)] if a["params"]==json!({"cwds":["/a"],"forceReload":true}) && id=="t")
        );
        c
    }

    #[test]
    fn thread_settings_do_not_imply_input_support() {
        let c = connected();
        assert_eq!(c.probe().model.as_deref(), Some("trial"));
        assert_eq!(c.probe().read_only, Some(true));
        assert_eq!(c.probe().on_request, Some(true));
        assert_eq!(c.probe().resumed, Some(false));
        assert_eq!(c.probe().image, None);
    }

    #[test]
    fn resume_checks_original_root_before_cwd_override() {
        let mut c = Codex::new("/a", Some("saved"));
        c.init().unwrap();
        c.receive(json!({"id":1,"result":{"userAgent":"codex"}}))
            .unwrap();
        let out = c
            .receive(json!({"id":2,"result":{"account":{"type":"chatgpt"}}}))
            .unwrap();
        assert!(matches!(&out[..],[Output::Write(a)] if a["method"]=="thread/read"));
        assert!(matches!(c.receive(json!({"id":3,"result":{"thread":{"cwd":"/b","modelProvider":"openai","id":"saved","status":{"type":"notLoaded"}}}})),Err(Reason::UnsafeResume)));
    }

    #[test]
    fn skill_invocation_requires_current_enabled_identity() {
        let mut c = connected();
        let skill = json!({"name":"check","path":"/a/SKILL.md","enabled":true,"scope":"repo","description":"Check"});
        let disabled = json!({"name":"off","path":"/a/other","enabled":false,"scope":"user"});
        c.receive(
            json!({"id":4,"result":{"data":[{"cwd":"/a","errors":[],"skills":[skill,disabled]}]}}),
        )
        .unwrap();
        let entries = c.catalog.clone();
        let send = |i| Input::Send {
            attachments: vec![],
            text: "check this",
            selection: Some(&entries[i]),
        };
        assert!(matches!(c.input(send(2)), Err(Reason::Stale)));
        let req = c.input(send(1)).unwrap();
        assert_eq!(
            req[0]["params"]["input"],
            json!([{"type":"text","text":"check this"},{"type":"skill","name":"check","path":"/a/SKILL.md"}])
        );
        c.receive(json!({"id":5,"result":{"turn":{"id":"u"}}}))
            .unwrap();
        c.receive(json!({"method":"turn/completed","params":{"threadId":"t","turn":{"id":"u","status":"completed"}}})).unwrap();
        c.receive(json!({"method":"skills/changed","params":{}}))
            .unwrap();
        assert!(matches!(c.input(send(1)), Err(Reason::Stale)));
    }

    #[test]
    fn compact_waits_for_its_turn_and_cancel_uses_the_provider_id() {
        let mut c = connected();
        c.receive(json!({"id":4,"result":{"data":[{"cwd":"/a","errors":[],"skills":[]}]}}))
            .unwrap();
        let compact = c.catalog[0].clone();
        let req = c
            .input(Input::Send {
                attachments: vec![],
                text: "/compact",
                selection: Some(&compact),
            })
            .unwrap();
        assert_eq!(req[0]["method"], "thread/compact/start");
        c.receive(json!({"id":5,"result":{}})).unwrap();
        assert!(c.input(Input::Cancel).unwrap().is_empty());
        let out = c.receive(json!({"method":"turn/started","params":{"threadId":"t","turn":{"id":"compact-turn"}}})).unwrap();
        assert!(
            matches!(&out[..],[Output::Write(a)] if a["method"]=="turn/interrupt" && a["params"]["turnId"]=="compact-turn")
        );
        let out = c.receive(json!({"method":"turn/completed","params":{"threadId":"t","turn":{"id":"compact-turn","status":"interrupted"}}})).unwrap();
        assert!(matches!(
            &out[..],
            [Output::Event(Kind::Cancelled, _, _, None)]
        ));
    }

    #[test]
    fn command_status_and_questions_are_bound_to_the_active_turn() {
        let mut c = connected();
        c.input(Input::Send {
            attachments: vec![],
            text: "test",
            selection: None,
        })
        .unwrap();
        c.receive(json!({"id":5,"result":{"turn":{"id":"u"}}}))
            .unwrap();
        let mut q = json!({"method":"item/tool/requestUserInput","id":15,"params":{
            "threadId":"t","turnId":"foreign","questions":[{"question":"Which file?","id":"q"}]}});
        assert!(matches!(
            c.receive(q.clone()).unwrap().as_slice(),
            [Output::Write(_)]
        ));
        q["params"]["turnId"] = json!("u");
        assert!(
            matches!(c.receive(q).unwrap().as_slice(), [Output::Write(reply),Output::Observed(_,_,None,o)]
            if reply.get("result").is_none() && o.question_id.as_deref()==Some("q") && o.question.as_deref()==Some("Which file?"))
        );
        assert!(c.permission.is_none());
        for (status, code, expected) in [
            ("declined", None, OutcomeStatus::Declined),
            ("failed", Some(7), OutcomeStatus::Failed),
            ("completed", Some(0), OutcomeStatus::Completed),
            ("completed", Some(9), OutcomeStatus::Unknown),
        ] {
            let out = c.receive(json!({"method":"item/completed","params":{"threadId":"t","turnId":"u",
                "item":{"id":"i","type":"commandExecution","command":"run","cwd":"/a","status":status,
                "exitCode":code,"aggregatedOutput":"output"}}})).unwrap();
            assert!(
                matches!(out.as_slice(), [Output::Observed(Kind::ToolResult,text,Some(id),o)]
                if id=="i" && text=="output" && o.status==expected && o.exit_code==code &&
                o.command.as_deref()==Some("run") && o.cwd.as_deref()==Some("/a"))
            );
        }
    }

    #[test]
    fn stream_only_includes_matching_thread_and_turn() {
        let mut c = connected();
        c.input(Input::Send {
            attachments: vec![],
            text: "test",
            selection: None,
        })
        .unwrap();
        c.receive(json!({"id":5,"result":{"turn":{"id":"u"}}}))
            .unwrap();
        for (method, kind) in [
            ("item/agentMessage/delta", Kind::Text),
            ("item/commandExecution/outputDelta", Kind::ToolResult),
            ("turn/diff/updated", Kind::Patch),
        ] {
            let mut event = json!({"method":method,"params":{"threadId":"t","turnId":"u","delta":"x","diff":"x"}});
            let out = c.receive(event.clone()).unwrap();
            assert!(
                matches!(&out[..],[Output::Event(actual,text,None, None)] if *actual==kind && text=="x")
            );
            event["params"]["turnId"] = json!("other");
            assert!(c.receive(event.clone()).unwrap().is_empty());
            event["params"]["turnId"] = json!("u");
            event["params"]["threadId"] = json!("other");
            assert!(c.receive(event).unwrap().is_empty());
        }
    }

    #[test]
    fn approval_is_once_and_late_cancel_preserves_completion() {
        for allow in [true, false] {
            let mut c = connected();
            c.input(Input::Send {
                attachments: vec![],
                text: "test",
                selection: None,
            })
            .unwrap();
            c.receive(json!({"id":5,"result":{"turn":{"id":"u"}}}))
                .unwrap();
            let out = c.receive(json!({"method":"item/commandExecution/requestApproval","id":"rpc","params":{"threadId":"t","turnId":"u","itemId":"i","cwd":"/a","command":"pwd"}})).unwrap();
            let [Output::Event(Kind::Permission, _, Some(id), None)] = out.as_slice() else {
                panic!()
            };
            let decision = || Input::Permission {
                action_id: id,
                allow,
            };
            assert_eq!(
                c.input(decision()).unwrap()[0],
                json!({"id":"rpc","result":{"decision":if allow {"accept"} else {"decline"}}})
            );
            assert!(matches!(c.input(decision()), Err(Reason::Stale)));
            let req = c.input(Input::Cancel).unwrap();
            assert_eq!(req[0]["params"], json!({"threadId":"t","turnId":"u"}));
            c.receive(json!({"id":req[0]["id"],"error":{"code":-32600}}))
                .unwrap();
            let out = c.receive(json!({"method":"turn/completed","params":{"threadId":"t","turn":{"id":"u","status":"completed"}}})).unwrap();
            assert!(matches!(
                out.as_slice(),
                [Output::Event(Kind::Completed, _, _, None)]
            ));
        }
    }

    #[test]
    fn file_approval_requires_a_current_scoped_diff() {
        let dir = tempfile::tempdir().unwrap();
        let root = dunce::canonicalize(dir.path()).unwrap();
        let path = root.join("demo.txt");
        std::fs::write(&path, "old\n").unwrap();
        let diff = "@@ -1 +1 @@\n-old\n+new\n";
        let change = json!({"path":path,"kind":{"type":"update","move_path":null},"diff":diff});
        let request = json!({"method":"item/fileChange/requestApproval","id":17,"params":{"threadId":"t","turnId":"u","itemId":"edit"}});
        for case in [
            "allow",
            "deny",
            "outside",
            "missing",
            "move",
            "grant",
            "wrong-item",
            "wrong-turn",
            "updated",
            "cancel",
            "multi",
            "oversize",
            "finished",
            "replaced",
            "unrelated",
        ] {
            let mut c = connected();
            c.root = root.to_str().unwrap().into();
            c.turn = Some("u".into());
            let mut req = request.clone();
            let mut changes = json!([change]);
            match case {
                "outside" => changes[0]["path"] = json!(root.join("../other")),
                "move" => changes[0]["kind"]["move_path"] = json!("other"),
                "grant" => req["params"]["grantRoot"] = json!(root),
                "wrong-item" => req["params"]["itemId"] = json!("other"),
                "wrong-turn" => req["params"]["turnId"] = json!("old"),
                "multi" => changes = json!([change, change]),
                "oversize" => changes[0]["diff"] = json!("a".repeat(16000)),
                _ => {}
            }
            let mut start = json!({"method":"item/started","params":{"threadId":"t","turnId":"u","item":{"type":"fileChange","id":"edit","status":"inProgress","changes":changes}}});
            if case != "missing" {
                c.receive(start.clone()).unwrap();
            }
            let out = c.receive(req.clone()).unwrap();
            let decline = json!({"id":17,"result":{"decision":"decline"}});
            if !matches!(
                case,
                "allow" | "deny" | "updated" | "cancel" | "finished" | "replaced" | "unrelated"
            ) {
                assert!(
                    matches!(out.as_slice(),[Output::Write(x)] if x==&decline),
                    "{case}: {out:?}"
                );
                continue;
            }
            let [Output::Event(Kind::Permission, preview, Some(id), None)] = out.as_slice() else {
                panic!("{case}: {out:?}")
            };
            assert!(preview.contains("demo.txt") && preview.contains(diff));
            let answer = || Input::Permission {
                action_id: id,
                allow: case != "deny",
            };
            if matches!(case, "finished" | "updated") {
                let mut end = start.clone();
                end["method"] = json!("item/completed");
                if case == "updated" {
                    end = json!({"method":"item/fileChange/patchUpdated","params":{"threadId":"t","turnId":"u","itemId":"edit","changes":[]}});
                }
                let withdrawn = c.receive(end).unwrap();
                assert!(
                    matches!(withdrawn.as_slice(), [Output::Write(x),Output::Event(Kind::ToolResult,_,Some(k), None)] if x==&decline && k==id)
                );
                assert!(matches!(c.input(answer()), Err(Reason::Stale)));
                continue;
            }
            if case == "unrelated" {
                start["params"]["item"]["id"] = json!("other");
                c.receive(start).unwrap();
            }
            if case == "replaced" {
                std::fs::rename(&path, root.join("previous.txt")).unwrap();
                std::fs::write(&path, "different content").unwrap();
            }
            let response = if case == "cancel" {
                c.input(Input::Cancel).unwrap()
            } else {
                c.input(answer()).unwrap()
            };
            assert_eq!(
                response[0],
                if matches!(case, "allow" | "unrelated") {
                    json!({"id":17,"result":{"decision":"accept"}})
                } else {
                    decline
                },
                "{case}"
            );
            assert!(matches!(c.input(answer()), Err(Reason::Stale)));
        }
    }
}
