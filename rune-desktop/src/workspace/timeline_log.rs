//! Turns one recorded list into the rows the Timeline shows. The rules match
//! timeline-actions.tsx and SessionActivityList.tsx in the desktop app. This
//! module decides wording, grouping and counts. It never draws.
use super::recorded_json::Json;
use super::*;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum Tone {
    Neutral,
    Brand,
    Good,
    Warning,
    Danger,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub(super) struct Status {
    pub(super) label: String,
    pub(super) short: &'static str,
    pub(super) tone: Tone,
    pub(super) attention: bool,
    pub(super) partial: bool,
}

pub(super) fn status(item: &Value, agent: &str) -> Option<Status> {
    let make = |label: &str, short, tone, attention| {
        Some(Status {
            label: label.into(),
            short,
            tone,
            attention,
            partial: false,
        })
    };
    let base = match field(item, "status") {
        "" => None,
        "halted" => make("Catalyst stopped the turn", "Blocked", Tone::Danger, true),
        "block_not_applied" => make("Block didn’t take effect", "Unknown", Tone::Danger, true),
        "conflicting" => make("Checks disagreed", "Unknown", Tone::Warning, true),
        "blocked" => make("Catalyst stopped this", "Blocked", Tone::Danger, true),
        "held" => make("Waiting for you", "Waiting for you", Tone::Warning, true),
        "failed" => make("Failed", "Failed", Tone::Danger, true),
        "warning" => make("Warned", "Warned", Tone::Warning, true),
        "denied" => make(
            &format!("Denied by {agent}"),
            "Blocked",
            Tone::Warning,
            true,
        ),
        "snapshotted" => make("Snapshot saved", "Allowed", Tone::Brand, true),
        "not_checked" => make("Check inconclusive", "Unknown", Tone::Neutral, false),
        "reminded" => make("Reminded", "Allowed", Tone::Neutral, false),
        "ok" => make(
            "Allowed by Catalyst and succeeded",
            "Allowed",
            Tone::Good,
            false,
        ),
        "allowed" if item["hold_outcome"]["decision"]["actor"] == "developer" => make(
            "You allowed it once",
            "Retry allowed · You",
            Tone::Good,
            false,
        ),
        "allowed" => make(
            "One retry allowed by the coding agent",
            "Retry allowed · Coding agent",
            Tone::Good,
            false,
        ),
        _ => make("Unknown", "Unknown", Tone::Warning, true),
    };
    // A call that ran with some of its work unsaved never reads as protected.
    if item["snapshot_partial"] == true && !base.as_ref().is_some_and(|s| s.attention) {
        return Some(Status {
            label: "Some of this call was not saved".into(),
            short: "Partly saved",
            tone: Tone::Warning,
            attention: true,
            partial: true,
        });
    }
    base
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum Glyph {
    Terminal,
    Book,
    Clip,
    Scan,
    External,
    Check,
    List,
    Gear,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum Verb {
    Command,
    Read,
    Edit,
    Search,
    Web,
    App,
    Agent,
    Other,
}

pub(super) fn verb(tool: &str) -> Verb {
    match tool {
        "Bash" | "bash" | "shell" | "exec_command" | "local_shell" => Verb::Command,
        "Read" => Verb::Read,
        "Edit" | "Write" | "MultiEdit" | "NotebookEdit" => Verb::Edit,
        "Grep" | "Glob" | "LS" => Verb::Search,
        "WebFetch" | "WebSearch" => Verb::Web,
        "Agent" | "Task" => Verb::Agent,
        _ if tool.starts_with("mcp__ccd_") => Verb::App,
        _ => Verb::Other,
    }
}
impl Verb {
    pub(super) fn glyph(self) -> Glyph {
        match self {
            Verb::Command => Glyph::Terminal,
            Verb::Read => Glyph::Book,
            Verb::Edit => Glyph::Clip,
            Verb::Search => Glyph::Scan,
            Verb::Web => Glyph::External,
            Verb::App => Glyph::Check,
            Verb::Agent => Glyph::List,
            Verb::Other => Glyph::Gear,
        }
    }
    fn words(self) -> Option<(&'static str, &'static str)> {
        Some(match self {
            Verb::Command => ("Ran", "Tried to run"),
            Verb::Read => ("Read", "Tried to read"),
            Verb::Edit => ("Edited", "Tried to edit"),
            Verb::Search => ("Searched", "Tried to search"),
            Verb::Web => ("Looked up", "Tried to look up"),
            Verb::Agent => ("Ran a subagent", "Tried to run a subagent"),
            Verb::App => ("Updated its task list", "Tried to update its task list"),
            Verb::Other => return None,
        })
    }
    fn doing(self) -> &'static str {
        match self {
            Verb::Read => "reading",
            Verb::Edit => "editing",
            Verb::Command => "running commands",
            Verb::Search => "searching",
            Verb::Web => "looking things up",
            Verb::App => "updating its task list",
            Verb::Agent => "running subagents",
            Verb::Other => "other work",
        }
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub(super) enum Mark {
    Safety,
    Rules,
    Organization,
    Approval,
    WarnOnly,
    Agent,
    Command,
}
impl Mark {
    pub(super) fn letter(self) -> &'static str {
        match self {
            Mark::Safety => "S",
            Mark::Rules => "R",
            Mark::Organization => "O",
            Mark::Approval => "P",
            Mark::WarnOnly => "W",
            Mark::Agent => "A",
            Mark::Command => "C",
        }
    }
    pub(super) fn legend(self) -> &'static str {
        match self {
            Mark::Safety => "Catalyst safety check",
            Mark::Rules => "This chat’s rules and goal",
            Mark::Organization => "Your organization’s rules",
            Mark::Approval => "Approval",
            Mark::WarnOnly => "Catalyst (warn only)",
            Mark::Agent => "The agent itself",
            Mark::Command => "The command failed",
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub(super) struct Decider {
    pub(super) mark: Mark,
    pub(super) who: String,
}
impl Decider {
    /// The opened row says who decided in a full sentence.
    pub(super) fn sentence(&self, agent: &str) -> String {
        match self.mark {
            Mark::Safety => "Catalyst's built-in safety checks.".into(),
            Mark::Rules if self.who == YOUR_RULES => "Your rules and goal checks.".into(),
            Mark::Rules => "This chat’s rules and goal.".into(),
            Mark::Organization if self.who == ORGANIZATION => "Your organization’s rules.".into(),
            Mark::Organization => "Catalyst.".into(),
            Mark::Approval => "An approval decision.".into(),
            Mark::WarnOnly => "Catalyst, in warn-only mode.".into(),
            Mark::Agent => format!(
                "{} refused it itself. Catalyst didn’t stop it.",
                capitalised(agent)
            ),
            Mark::Command => {
                "The command ran and returned an error. Catalyst didn’t stop it.".into()
            }
        }
    }
}
const YOUR_RULES: &str = "Your rules and goal";
const ORGANIZATION: &str = "Your organization’s rules";

pub(super) fn capitalised(text: &str) -> String {
    let mut chars = text.chars();
    chars
        .next()
        .map(|c| format!("{}{}", c.to_uppercase(), chars.as_str()))
        .unwrap_or_default()
}

/// A recorded decision word in the app's terms.
fn decide(verdict: &str) -> &'static str {
    match verdict.to_lowercase().as_str() {
        "deny" | "block" => "block",
        "halt" => "halt",
        "require_approval" | "hold" => "hold",
        "notify" | "constrain" | "remind" | "warn" => "warn",
        "allow" => "allow",
        "not_checked" => "not_checked",
        _ => "unknown",
    }
}

/// Catalyst stopped, held or warned about the action, or could not decide.
/// Only these need their recorded reason.
pub(super) fn explained(check: &Value) -> bool {
    matches!(
        decide(field(check, "verdict")),
        "block" | "halt" | "hold" | "warn" | "not_checked"
    )
}

/// Where the goal check that runs after an action stands.
pub(super) fn goal_check(check: &Value) -> String {
    let rules = match check["rules_broken"].as_u64() {
        None | Some(0) => String::new(),
        Some(1) => ", and it breaks a rule for this chat".into(),
        Some(n) => format!(", and it breaks {n} rules for this chat"),
    };
    match (field(check, "state"), field(check, "goal")) {
        ("queued", _) => {
            "Goal check: waiting. The answer comes with the agent’s next action.".into()
        }
        ("answered", "unsure") => format!("Goal check: the model wasn’t sure{rules}."),
        ("answered", "ok") => format!("Goal check: answered, on goal{rules}."),
        ("answered", "breaks") => format!("Goal check: answered, off goal{rules}."),
        ("answered", _) => format!("Goal check: answered{rules}."),
        _ => "Goal check didn’t finish, so Catalyst let the agent carry on.".into(),
    }
}

pub(super) fn emitted_allow(check: &Value) -> bool {
    let (expected, written) = (&check["bytes_expected"], &check["bytes_written"]);
    let applied = field(check, "applied");
    check["emitted"] == true
        && check["refused"] != true
        && check["write_state"] == "complete"
        && (expected.is_null() || written.is_null() || expected == written)
        && decide(if applied.is_empty() {
            field(check, "verdict")
        } else {
            applied
        }) == "allow"
}

fn decider(item: &Value, agent: &str) -> Option<Decider> {
    let make = |mark, who: &str| {
        Some(Decider {
            mark,
            who: who.into(),
        })
    };
    let state = field(item, "status");
    let findings = array(&item["findings"]);
    if item["hold_outcome"].is_object() {
        return if item["hold_outcome"]["source"] == "catalyst" {
            make(Mark::Rules, YOUR_RULES)
        } else {
            make(Mark::WarnOnly, "Catalyst")
        };
    }
    match state {
        "denied" => return make(Mark::Agent, &format!("{} itself", capitalised(agent))),
        "failed" => return make(Mark::Command, "The command failed"),
        "warning" if findings.iter().any(|f| f["category"] == "security") => {
            return make(Mark::Safety, "Safety check");
        }
        _ => {}
    }
    // Catalyst records allow for an action it let go on with a rule's warning.
    // The findings name the rule.
    let checks = array(&item["governance"]);
    let check = checks
        .iter()
        .find(|g| decide(field(g, "verdict")) != "allow")
        .or_else(|| {
            (state == "warning" && !findings.is_empty())
                .then(|| checks.iter().find(|g| g["source"] == "catalyst"))
                .flatten()
        })
        .or(checks.first())?;
    match field(check, "source") {
        "safety" => make(Mark::Safety, "Safety check"),
        "local_constraints" | "per_call" => make(Mark::Rules, "This chat’s rules and goal"),
        "catalyst" => make(Mark::Rules, YOUR_RULES),
        source if source.starts_with("approval") => make(Mark::Approval, "Approval"),
        source if source.starts_with("evaluate") || source == "session-halt" => {
            make(Mark::Organization, ORGANIZATION)
        }
        _ => make(Mark::Organization, "Catalyst"),
    }
}

/// A finding's category and rule, as the row names them.
pub(super) fn trigger(finding: &Value) -> String {
    let category = match field(finding, "category") {
        "security" => "Safety check",
        "constraint" => "Session rule",
        "rule" => "Rule",
        "goal" => "Session goal",
        other => other,
    };
    match field(finding, "rule_id") {
        "" => category.into(),
        rule => format!("{category} · {rule}"),
    }
}

const TARGET_KEYS: [&str; 10] = [
    "command",
    "cmd",
    "file_path",
    "path",
    "url",
    "pattern",
    "query",
    "description",
    "prompt",
    "recap",
];

/// The first `"name": "text` in a clipped record whose name `wanted` accepts.
fn clipped(text: &str, wanted: impl Fn(&str) -> bool) -> Option<&str> {
    for (start, _) in text.match_indices('"') {
        let rest = &text[start + 1..];
        let Some(end) = rest.find(|c: char| !c.is_ascii_alphanumeric() && c != '_') else {
            continue;
        };
        if end == 0 || !wanted(&rest[..end]) {
            continue;
        }
        let Some(body) = rest[end..]
            .strip_prefix('"')
            .and_then(|r| r.trim_start().strip_prefix(':'))
            .and_then(|r| r.trim_start().strip_prefix('"'))
        else {
            continue;
        };
        let mut escaped = false;
        let mut stop = body.len();
        for (i, c) in body.char_indices() {
            if escaped {
                escaped = false;
                stop = body.len();
            } else if c == '\\' {
                escaped = true;
                stop = i;
            } else if c == '"' {
                stop = i;
                break;
            } else {
                stop = body.len();
            }
        }
        // A trailing lone backslash belongs to a character the clip removed.
        return Some(&body[..stop]);
    }
    None
}

/// The one-line target a developer recognises: the command, file, URL or query.
pub(super) fn target(raw: &str, root: &str) -> String {
    let root = root.trim_end_matches(['/', '\\']);
    let local = |value: &str| {
        if root.is_empty() {
            value.to_owned()
        } else {
            value.replace(&format!("{root}/"), "")
        }
    };
    match Json::parse(raw) {
        Some(doc @ Json::Object(_)) => {
            if let Some(value) = TARGET_KEYS.iter().find_map(|key| doc.get(key)?.text()) {
                return local(value);
            }
            if let Some(Json::Array(items)) = doc.get("items") {
                return items
                    .iter()
                    .filter_map(|item| item.get("content")?.text())
                    .filter(|text| !text.is_empty())
                    .collect::<Vec<_>>()
                    .join(" · ");
            }
            // The first three recorded values name an action with no better target.
            let Json::Object(fields) = &doc else {
                unreachable!()
            };
            let plain: Vec<_> = fields
                .iter()
                .filter_map(|(key, value)| match value {
                    Json::Leaf(value) => {
                        recorded_json::plain(value).map(|shown| format!("{key} {shown}"))
                    }
                    _ => None,
                })
                .take(3)
                .collect();
            return local(&plain.join(" · "));
        }
        Some(_) => return local(raw),
        None => {}
    }
    // A clipped input still names its target near the start.
    if let Some(value) = clipped(raw, |name| TARGET_KEYS.contains(&name)) {
        return local(&value.replace("\\n", "\n").replace("\\\"", "\""));
    }
    if raw.trim_start().starts_with(['[', '{']) {
        return clipped(raw, |name| {
            matches!(name, "content" | "name" | "title" | "text" | "message")
        })
        .or_else(|| clipped(raw, |_| true))
        .map(|value| local(&value.replace("\\n", " ").replace("\\\"", "\"")))
        .unwrap_or_default();
    }
    local(raw)
}

/// Why a command is missing. A verdict describes a separate decision.
pub(super) fn command_notice(item: &Value, input: &Value) -> Option<&'static str> {
    (item["kind"] == "tool" && verb(tool(item)) == Verb::Command && input["state"] != "captured")
        .then(|| missing_command(input))
}

fn tool(item: &Value) -> &str {
    item["tool"]
        .as_str()
        .unwrap_or_else(|| field(item, "title"))
}

pub(super) fn at(item: &Value) -> &str {
    ["at", "occurred_at"]
        .iter()
        .find_map(|key| item[*key].as_str())
        .unwrap_or_else(|| field(item, "recorded_at"))
}
fn ms(stamp: &str) -> i64 {
    DateTime::parse_from_rfc3339(stamp).map_or(i64::MIN, |t| t.timestamp_millis())
}

#[derive(Clone, Debug)]
pub(super) struct Action<'a> {
    pub(super) item: &'a Value,
    pub(super) label: String,
    pub(super) tool: &'a str,
    pub(super) target: String,
    pub(super) input: Option<&'a str>,
    pub(super) notice: Option<&'static str>,
    pub(super) status: Option<Status>,
    pub(super) decider: Option<Decider>,
}
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Doing {
    Performed,
    Called,
    Attempted,
}

impl<'a> Action<'a> {
    pub(super) fn new(item: &'a Value, agent: &str, root: &str) -> Self {
        let status = status(item, agent);
        let availability = &item["content_availability"];
        // The CLI may preview the reason or output when the input was unavailable.
        let input = (item["kind"] != "tool"
            || (availability["input"]["state"] == "captured"
                && availability["prompt"]["state"] != "captured"))
            .then(|| item["preview"].as_str())
            .flatten();
        Action {
            item,
            label: checks::tool_label(item),
            tool: tool(item),
            target: target(input.unwrap_or_default(), root),
            input: input.filter(|text| !text.is_empty()),
            notice: command_notice(item, &availability["input"]),
            decider: status
                .as_ref()
                .filter(|s| s.attention)
                .and_then(|_| decider(item, agent)),
            status,
        }
    }
    pub(super) fn id(&self) -> &'a str {
        field(self.item, "activity_id")
    }
    pub(super) fn at(&self) -> &'a str {
        at(self.item)
    }
    pub(super) fn key(&self) -> &'a str {
        field(self.item, "status")
    }
    pub(super) fn attention(&self) -> bool {
        self.status.as_ref().is_some_and(|s| s.attention)
    }
    pub(super) fn verb(&self) -> Verb {
        verb(self.tool)
    }
    pub(super) fn allowed(&self) -> bool {
        array(&self.item["governance"]).iter().any(emitted_allow)
    }
    fn doing(&self) -> Doing {
        if matches!(self.key(), "held" | "blocked" | "halted" | "denied") {
            return Doing::Attempted;
        }
        match field(self.item, "execution") {
            "succeeded" => Doing::Performed,
            "failed" | "result_received" if self.verb() == Verb::Command => Doing::Performed,
            "failed" | "result_received" | "started" => Doing::Called,
            _ => Doing::Attempted,
        }
    }
    /// What the row says the agent did, or tried to do.
    pub(super) fn words(&self) -> String {
        match (self.doing(), self.verb().words()) {
            (Doing::Called, _) => format!("Called {}", self.label),
            (Doing::Performed, Some((done, _))) => done.into(),
            (Doing::Performed, None) => self.label.clone(),
            (Doing::Attempted, Some((_, tried))) => tried.into(),
            (Doing::Attempted, None) => format!("Tried to use {}", self.label),
        }
    }
    /// The same action after "asked to".
    pub(super) fn request(&self) -> String {
        match self.verb() {
            Verb::Command => "run".into(),
            Verb::Read => "read".into(),
            Verb::Edit => "edit".into(),
            Verb::Search => "search".into(),
            Verb::Web => "look up".into(),
            Verb::Agent => "run a subagent".into(),
            Verb::App | Verb::Other => format!("use {}", self.label),
        }
    }
}

/// "38 other actions: reading, editing and running commands". A call that was
/// only requested, or only came back, is not reported as finished work.
pub(super) fn fold_line(actions: &[Action]) -> String {
    let mut kinds: Vec<&str> = Vec::new();
    for action in actions {
        let kind = match action.doing() {
            Doing::Performed => action.verb().doing(),
            _ => "calling tools",
        };
        if !kinds.contains(&kind) {
            kinds.push(kind);
        }
    }
    let list = match kinds.split_last() {
        Some((last, [])) => (*last).to_owned(),
        Some((last, rest)) => format!("{} and {last}", rest.join(", ")),
        None => String::new(),
    };
    let n = actions.len();
    format!("{} other {}: {list}", n, noun(n as u64, "action"))
}

/// "Read 6 files, ran 3 commands". A call that was only requested, or only came
/// back, is counted as a call and not as finished work.
pub(super) fn work_line(actions: &[Action]) -> String {
    let mut kinds: Vec<(Option<Verb>, u64, HashSet<&str>)> = Vec::new();
    for action in actions {
        let kind = (action.doing() == Doing::Performed).then(|| action.verb());
        let at = kinds.iter().position(|each| each.0 == kind);
        let at = at.unwrap_or_else(|| {
            kinds.push((kind, 0, HashSet::new()));
            kinds.len() - 1
        });
        // The same file read twice is one file. One without a name counts alone.
        let file = matches!(kind, Some(Verb::Read | Verb::Edit)) && !action.target.is_empty();
        if !file || kinds[at].2.insert(&action.target) {
            kinds[at].1 += 1;
        }
    }
    let parts: Vec<_> = kinds
        .iter()
        .map(|(kind, n, _)| match kind {
            Some(Verb::Read) => format!("read {}", plural(*n, "file")),
            Some(Verb::Edit) => format!("edited {}", plural(*n, "file")),
            Some(Verb::Command) => format!("ran {}", plural(*n, "command")),
            Some(Verb::Search) => format!("searched {}", plural(*n, "time")),
            Some(Verb::Web) => format!("looked things up {}", plural(*n, "time")),
            Some(Verb::Agent) => format!("ran {}", plural(*n, "subagent")),
            Some(Verb::App) => "updated its task list".into(),
            Some(Verb::Other) => format!("used {}", plural(*n, "other tool")),
            None => format!("called {}", plural(*n, "tool")),
        })
        .collect();
    capitalised(&parts.join(", "))
}

/// The files a folded run touched: "client.go, retry.go +4".
pub(super) fn fold_targets(actions: &[Action]) -> String {
    if !actions
        .iter()
        .all(|a| matches!(a.verb(), Verb::Read | Verb::Edit))
    {
        return String::new();
    }
    let mut names: Vec<&str> = Vec::new();
    for action in actions {
        let name = action.target.rsplit('/').next().unwrap_or_default();
        if !name.is_empty() && !names.contains(&name) {
            names.push(name);
        }
    }
    if names.len() > 2 {
        format!("{} +{}", names[..2].join(", "), names.len() - 2)
    } else {
        names.join(", ")
    }
}

fn noun(n: u64, one: &str) -> String {
    if n == 1 {
        one.into()
    } else {
        format!("{one}s")
    }
}
pub(super) fn plural(n: u64, one: &str) -> String {
    format!("{n} {}", noun(n, one))
}

/// The turn's prompt on one line, and whether the developer typed it.
pub(super) fn prompt(group: &Value) -> (String, bool) {
    let prompt = &group["prompt"];
    let state = field(prompt, "state");
    if state == "captured" {
        let command = field(prompt, "command");
        if !command.is_empty() {
            let args = field(prompt, "args");
            let args = args.strip_prefix('"').unwrap_or(args);
            let args = args.strip_suffix('"').unwrap_or(args);
            return (format!("/{command} {args}").trim_end().to_owned(), true);
        }
        let text = field(prompt, "text")
            .split_whitespace()
            .collect::<Vec<_>>()
            .join(" ");
        if !text.is_empty() {
            return (text, true);
        }
    }
    let text = match state {
        "withheld" => "Prompt not shown",
        "not_recorded" => "Your prompt stays in the cloud chat",
        "capture_disabled" => "Prompt capture is off",
        "none" => "Activity without a prompt",
        _ => "A background task continued the chat",
    };
    (text.into(), false)
}

/// "12 actions · 1 blocked · 2 failed".
pub(super) fn summary(group: &Value) -> String {
    let count = |key: &str| group["summary"][key].as_u64().unwrap_or_default();
    let mut parts = vec![plural(count("actions"), "action")];
    for key in ["blocked", "failed", "denied"] {
        if count(key) > 0 {
            parts.push(format!("{} {key}", count(key)));
        }
    }
    let stops = count("stops");
    if stops > 0 {
        parts.push(format!("{stops} Catalyst {}", noun(stops, "stop")));
    }
    parts.join(" · ")
}

#[derive(Clone, Debug)]
pub(super) enum Line<'a> {
    Action(Action<'a>),
    Run(Vec<Action<'a>>),
    Stop(&'a Value),
    Review(&'a Value),
}
impl Line<'_> {
    fn needs_look(&self) -> bool {
        match self {
            Line::Action(action) => action.attention(),
            Line::Run(_) => false,
            Line::Stop(_) | Line::Review(_) => true,
        }
    }
}

#[derive(Debug)]
pub(super) enum Node<'a> {
    Turn {
        key: String,
        /// Absent while the start of the turn is still on an older page.
        head: Option<&'a Value>,
        at: &'a str,
        lines: Vec<Line<'a>>,
    },
    Marker(&'a Value),
}
impl Node<'_> {
    pub(super) fn flagged(&self) -> bool {
        matches!(self, Node::Turn { lines, .. } if lines.iter().any(Line::needs_look))
    }
}

/// How the document was narrowed before it reached the list.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub(super) enum Narrow {
    #[default]
    None,
    Attention,
    Search,
    /// `reviews` says whether the chosen filters also match Catalyst's own
    /// stops and skipped reviews, which are not separate activities.
    Filtered {
        reviews: bool,
    },
    Changes,
    Decisions,
}

pub(super) struct Lens<'a> {
    pub(super) agent: &'a str,
    pub(super) root: &'a str,
    pub(super) narrow: Narrow,
    pub(super) query: String,
}

fn turn_rows<'a>(group: &'a Value, actions: Vec<Action<'a>>, lens: &Lens) -> Vec<Line<'a>> {
    let (first, last) = (
        actions.first().map(|a| ms(a.at())),
        actions.last().map(|a| ms(a.at())),
    );
    let notes = matches!(
        lens.narrow,
        Narrow::None | Narrow::Attention | Narrow::Filtered { reviews: true }
    );
    let mut rows: Vec<(i64, u8, Line)> = actions
        .into_iter()
        .filter(|a| match lens.narrow {
            Narrow::Changes => a.verb() == Verb::Edit,
            Narrow::Attention => a.attention(),
            _ => true,
        })
        .map(|a| (ms(a.at()), 0, Line::Action(a)))
        .collect();
    for entry in array(&group["entries"]).iter().filter(|_| notes) {
        let time = ms(at(entry));
        // Part of the turn is on another page. Keep only what falls in view.
        if (group["continued_before"] == true && first.is_some_and(|t| time < t))
            || (group["continued_after"] == true && last.is_some_and(|t| time > t))
        {
            continue;
        }
        rows.push(match field(entry, "kind") {
            "stop" => (time, 1, Line::Stop(entry)),
            "could_not_review" => (time, 1, Line::Review(entry)),
            _ => continue,
        });
    }
    rows.sort_by_key(|row| (row.0, row.1));
    let mut lines: Vec<Line> = Vec::new();
    for (_, _, line) in rows {
        match line {
            Line::Action(a)
                if lens.narrow == Narrow::None
                    && !a.attention()
                    && !matches!(a.key(), "allowed" | "reminded") =>
            {
                if let Some(Line::Run(run)) = lines.last_mut() {
                    run.push(a)
                } else {
                    lines.push(Line::Run(vec![a]))
                }
            }
            other => lines.push(other),
        }
    }
    lines
        .into_iter()
        .map(|line| match line {
            Line::Run(mut run) if run.len() == 1 => Line::Action(run.remove(0)),
            line => line,
        })
        .collect()
}

/// The row of one turn, of the recorded work that is not a moment between
/// turns. None when nothing of it is in view.
fn turn<'a>(index: usize, group: &'a Value, work: &[&'a Value], lens: &Lens) -> Option<Node<'a>> {
    let holds = |value: &Value| {
        value
            .as_str()
            .is_some_and(|text| text.to_lowercase().contains(&lens.query))
    };
    let mut actions: Vec<_> = work
        .iter()
        .map(|item| Action::new(item, lens.agent, lens.root))
        .collect();
    actions.sort_by_key(|a| ms(a.at()));
    let entries = array(&group["entries"]);
    let start = actions
        .iter()
        .map(Action::at)
        .chain(entries.iter().map(at))
        .min_by_key(|stamp| ms(stamp))
        .unwrap_or_default();
    let lines = turn_rows(group, actions, lens);
    let shown = !lines.is_empty()
        || matches!(lens.narrow, Narrow::None | Narrow::Filtered { .. })
        || (lens.narrow == Narrow::Search
            && (["text", "command", "args"]
                .iter()
                .any(|key| holds(&group["prompt"][key]))
                || holds(&group["goal"])
                || entries.iter().any(|e| {
                    matches!(field(e, "kind"), "message" | "reply") && holds(&e["text"])
                })));
    let head = (group["continued_before"] != true).then_some(group);
    if !shown || (head.is_none() && lines.is_empty()) {
        return None;
    }
    // An older page above never changes a turn's newest action.
    let newest = array(&group["activity_ids"])
        .last()
        .and_then(Value::as_str)
        .map_or_else(|| index.to_string(), str::to_owned);
    Some(Node::Turn {
        key: format!(
            "turn:{}:{}:{newest}",
            field(group, "thread_id"),
            field(group, "turn_id")
        ),
        head,
        at: start,
        lines,
    })
}

/// Every row in order, each with where the document holds it: a turn's group
/// or a moment's item.
fn planned<'a>(doc: &'a Value, lens: &Lens) -> Vec<(usize, Node<'a>)> {
    let items: HashMap<_, _> = array(&doc["items"])
        .iter()
        .enumerate()
        .map(|(index, item)| (field(item, "activity_id"), (index, item)))
        .collect();
    let mut nodes = Vec::new();
    let mut last_marker = String::new();
    for (index, group) in array(&doc["groups"]).iter().enumerate() {
        let (markers, work): (Vec<_>, Vec<_>) = array(&group["activity_ids"])
            .iter()
            .filter_map(|id| items.get(id.as_str()?).copied())
            .partition(|(_, item)| item["marker"].is_object());
        // Work between two equal moments separates them.
        if !work.is_empty() {
            last_marker.clear();
        }
        if group["kind"] == "turn" {
            let work: Vec<_> = work.into_iter().map(|(_, item)| item).collect();
            nodes.extend(turn(index, group, &work, lens).map(|node| (index, node)));
        }
        for (place, item) in markers {
            let marker = &item["marker"];
            let same = format!(
                "{}:{}:{}:{}",
                field(marker, "kind"),
                field(marker, "file"),
                field(marker, "title"),
                field(item, "status")
            );
            let repeated = same == last_marker;
            last_marker = same;
            let visible = match lens.narrow {
                Narrow::None | Narrow::Filtered { .. } => true,
                Narrow::Changes => false,
                _ => status(item, lens.agent).is_some_and(|s| s.attention),
            };
            if visible && !repeated {
                nodes.push((place, Node::Marker(item)));
            }
        }
    }
    nodes
}

#[cfg(test)]
pub(super) fn plan<'a>(doc: &'a Value, lens: &Lens) -> Vec<Node<'a>> {
    planned(doc, lens).into_iter().map(|(_, n)| n).collect()
}

/// One row of the log, without what it says.
pub(super) struct Row {
    pub(super) key: String,
    place: usize,
    marker: bool,
    pub(super) head: bool,
}

/// What the rows of one document are, worked out once. A chat can hold
/// thousands of actions, and only the rows on screen need theirs in full.
pub(super) struct Index {
    pub(super) agent: &'static str,
    root: String,
    pub(super) narrow: Narrow,
    query: String,
    items: HashMap<String, usize>,
    pub(super) rows: Vec<Row>,
    pub(super) marks: Vec<Mark>,
    /// The newest turn's key.
    pub(super) newest: Option<String>,
}
impl Index {
    pub(super) fn new(
        doc: &Value,
        agent: &'static str,
        root: String,
        narrow: Narrow,
        query: String,
    ) -> Self {
        let lens = Lens {
            agent,
            root: &root,
            narrow,
            query: query.clone(),
        };
        let nodes = planned(doc, &lens);
        let marks = legend(nodes.iter().map(|(_, node)| node));
        let rows: Vec<_> = nodes
            .iter()
            .map(|(place, node)| Row {
                key: match node {
                    Node::Turn { key, .. } => key.clone(),
                    Node::Marker(item) => format!("moment:{}", field(item, "activity_id")),
                },
                place: *place,
                marker: matches!(node, Node::Marker(_)),
                head: matches!(node, Node::Turn { head: Some(_), .. }),
            })
            .collect();
        let items = array(&doc["items"])
            .iter()
            .enumerate()
            .map(|(index, item)| (field(item, "activity_id").to_owned(), index))
            .collect();
        let newest = rows.iter().rev().find(|row| !row.marker);
        Self {
            agent,
            newest: newest.map(|row| row.key.clone()),
            root,
            narrow,
            query,
            items,
            rows,
            marks,
        }
    }
    /// One row in full, from the document the index was made of.
    pub(super) fn node<'a>(&self, doc: &'a Value, row: &Row) -> Option<Node<'a>> {
        let items = array(&doc["items"]);
        if row.marker {
            return items.get(row.place).map(Node::Marker);
        }
        let group = array(&doc["groups"]).get(row.place)?;
        let work: Vec<_> = array(&group["activity_ids"])
            .iter()
            .filter_map(|id| items.get(*self.items.get(id.as_str()?)?))
            .filter(|item| !item["marker"].is_object())
            .collect();
        let lens = Lens {
            agent: self.agent,
            root: &self.root,
            narrow: self.narrow,
            query: self.query.clone(),
        };
        turn(row.place, group, &work, &lens)
    }
    /// The row that holds one activity.
    pub(super) fn holding(&self, doc: &Value, activity: &str) -> Option<&Row> {
        self.rows.iter().find(|row| {
            if row.marker {
                return self.items.get(activity) == Some(&row.place);
            }
            let group = array(&doc["groups"]).get(row.place);
            let ids = group.map(|group| array(&group["activity_ids"]));
            ids.is_some_and(|ids| ids.iter().any(|id| id == activity))
        })
    }
}

/// A session moment's sentence, its recorded file and its explanation.
pub(super) fn marker_text(marker: &Value, agent: &str) -> (String, String, String) {
    let file = field(marker, "file").to_owned();
    match field(marker, "kind") {
        "resume" => {
            let title = field(marker, "title");
            let text = if title.is_empty() {
                "Session resumed".into()
            } else {
                format!("Session resumed · “{title}”")
            };
            (text, String::new(), String::new())
        }
        "clear" => (
            "Context cleared".into(),
            String::new(),
            format!(
                "{} started over without the earlier conversation.",
                capitalised(agent)
            ),
        ),
        "compact" => (
            "Earlier conversation summarized".into(),
            String::new(),
            format!("Earlier turns were summarized, so {agent} may have lost some details."),
        ),
        "settings" => ("Settings change ·".into(), file, String::new()),
        "instructions" => (
            "Loaded instructions ·".into(),
            file,
            format!("{} read this file during the chat.", capitalised(agent)),
        ),
        other => (other.replace('_', " "), file, String::new()),
    }
}

/// Everyone who decided something in view, in the order they first appear.
fn legend<'a>(nodes: impl Iterator<Item = &'a Node<'a>>) -> Vec<Mark> {
    let mut marks = Vec::new();
    for node in nodes {
        let Node::Turn { lines, .. } = node else {
            continue;
        };
        for line in lines {
            if let Line::Action(Action {
                decider: Some(d), ..
            }) = line
                && !marks.contains(&d.mark)
            {
                marks.push(d.mark);
            }
        }
    }
    marks
}

/// How many rows each segment of the filter holds.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub(super) struct Counts {
    pub(super) all: u64,
    pub(super) attention: u64,
    pub(super) blocked: u64,
    pub(super) failed: u64,
    pub(super) changes: u64,
}
pub(super) fn counts(doc: &Value, agent: &str, root: &str) -> Counts {
    let mut n = Counts::default();
    for group in array(&doc["groups"]).iter().filter(|g| g["kind"] == "turn") {
        let count = |key: &str| group["summary"][key].as_u64().unwrap_or_default();
        n.all += count("actions");
        n.blocked += count("blocked");
        n.failed += count("failed");
        n.attention += array(&group["entries"])
            .iter()
            .filter(|e| matches!(field(e, "kind"), "stop" | "could_not_review"))
            .count() as u64;
    }
    let mut files = HashSet::new();
    for item in array(&doc["items"])
        .iter()
        .filter(|item| !item["marker"].is_object())
    {
        let action = Action::new(item, agent, root);
        n.attention += u64::from(action.attention());
        if action.verb() == Verb::Edit && !action.target.is_empty() {
            files.insert(action.target);
        }
    }
    n.changes = files.len() as u64;
    n
}

/// The newest action, when it is still held for the developer's approval.
pub(super) fn held<'a>(doc: &'a Value, agent: &str, root: &str) -> Option<Action<'a>> {
    let mut newest: Option<&Value> = None;
    for item in array(&doc["items"])
        .iter()
        .filter(|item| !item["marker"].is_object())
    {
        if newest.is_none_or(|best| ms(at(item)) > ms(at(best))) {
            newest = Some(item);
        }
    }
    newest
        .filter(|item| item["status"] == "held" && !item["hold_outcome"].is_object())
        .map(|item| Action::new(item, agent, root))
}

#[cfg(test)]
#[path = "timeline_log_tests.rs"]
mod tests;
