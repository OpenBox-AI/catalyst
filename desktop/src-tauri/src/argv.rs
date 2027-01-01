//! The allow-list of CLI commands the UI may run. Each verb path has one
//! schema: the flags it accepts, what their values may be, and how many
//! positional arguments follow. Anything else is refused before a process is
//! started. The validated command is rebuilt in a canonical order: verb path,
//! `--json`, flags, then positionals, because the CLI's flag parser stops at
//! the first positional.

use std::fmt;

/// A command that passed the allow-list, ready to hand to the CLI.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Command {
    pub argv: Vec<String>,
    /// Changes OpenBox state; such commands run one at a time.
    pub mutating: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ArgvError {
    Empty,
    UnknownVerb(String),
    UnknownFlag { verb: String, flag: String },
    MissingValue { flag: String },
    BadValue { flag: String, value: String },
    RepeatedFlag { flag: String },
    MissingFlag { verb: String, flag: String },
    Positionals { verb: String, detail: String },
}

impl fmt::Display for ArgvError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            ArgvError::Empty => write!(f, "no command given"),
            ArgvError::UnknownVerb(v) => write!(f, "`openbox {v}` is not a command this app runs"),
            ArgvError::UnknownFlag { verb, flag } => {
                write!(f, "`openbox {verb}` does not take {flag}")
            }
            ArgvError::MissingValue { flag } => write!(f, "{flag} needs a value"),
            ArgvError::BadValue { flag, value } => {
                write!(f, "{value:?} is not a valid value for {flag}")
            }
            ArgvError::RepeatedFlag { flag } => write!(f, "{flag} is given more than once"),
            ArgvError::MissingFlag { verb, flag } => write!(f, "`openbox {verb}` needs {flag}"),
            ArgvError::Positionals { verb, detail } => write!(f, "`openbox {verb}`: {detail}"),
        }
    }
}

impl std::error::Error for ArgvError {}

#[derive(Clone, Copy)]
enum Value {
    /// A boolean switch.
    Switch,
    Provider,
    /// A review window: days or hours, such as 7d or 48h.
    Since,
    AbsPath,
    SessionId,
    ModelId,
    SessionRef,
    /// A SHA-256 digest: 64 lowercase hex characters.
    Digest,
    GoalRevision,
    /// A page number: 1 to 100000, no sign, no leading zero.
    Page,
    /// A page snapshot time, exactly `YYYY-MM-DDTHH:MM:SSZ`.
    AsOf,
    /// A section of `today`: blocked or allowed.
    Section,
    /// A trace record source.
    TraceSource,
    SessionState,
    ActivitySince,
    Cursor,
    TimelineOpaque,
    TimelineID(&'static str),
    TimelinePage,
    /// A FinOps work item id: ASCII letters, digits, `-` and `_`, starting
    /// with a letter or digit, at most 128 bytes.
    WorkItemId,
    /// Free text the developer wrote, such as a reason: not blank, at most
    /// 2000 bytes. Rebuilt as `--flag=value`, so a CLI that reads the first
    /// bare word as its positional never takes the text for one.
    Text,
    /// A storage session key: 12 lowercase hex characters, as
    /// `openbox storage status` lists it.
    StorageKey,
    /// Days a trashed item is kept: 1 to 365, no sign, no leading zero.
    RetentionDays,
    StorageGiB,
    FreePercent,
    CommandPrefix,
    /// One part of what a rule is about. The CLI reads it in full.
    RuleAbout,
    OneOf(&'static [&'static str]),
}

#[derive(Clone, Copy)]
struct Flag {
    name: &'static str,
    value: Value,
}

const fn flag(name: &'static str, value: Value) -> Flag {
    Flag { name, value }
}

const PROVIDER: Flag = flag("--provider", Value::Provider);
const SESSION: Flag = flag("--session", Value::SessionId);
const SESSION_REF: Flag = flag("--session-ref", Value::SessionRef);
const PAGE: Flag = flag("--page", Value::Page);
const AS_OF: Flag = flag("--as-of", Value::AsOf);
/// Answer from the read index as it is, without ingesting first.
const NO_INGEST: Flag = flag("--no-ingest", Value::Switch);

/// Checks a verb's positionals and flag combination; returns the problem.
type Check = fn(&[String], &[(Flag, Option<String>)]) -> Result<(), String>;

struct Spec {
    path: &'static [&'static str],
    flags: &'static [Flag],
    required: &'static [&'static str],
    check: Check,
    mutating: bool,
}

const PROVIDERS: &[&str] = &["claude-code", "codex", "muse"];
const SECTIONS: &[&str] = &["blocked", "allowed"];
const TRACE_SOURCES: &[&str] = &["hook", "model", "inference", "other"];
const SESSION_STATES: &[&str] = &["all", "needs-you", "on-track", "released"];

fn is_page(v: &str) -> bool {
    !v.is_empty()
        && v.len() <= 6
        && !v.starts_with('0')
        && v.bytes().all(|b| b.is_ascii_digit())
        && v.parse::<u32>().is_ok_and(|n| n <= 100_000)
}

/// `YYYY-MM-DDTHH:MM:SSZ`, checked character by character against the form.
fn is_as_of(v: &str) -> bool {
    const FORM: &[u8] = b"dddd-dd-ddTdd:dd:ddZ";
    v.len() == FORM.len()
        && v.bytes().zip(FORM).all(|(b, &f)| match f {
            b'd' => b.is_ascii_digit(),
            _ => b == f,
        })
}

fn none(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    if pos.is_empty() {
        Ok(())
    } else {
        Err("takes no arguments".into())
    }
}

fn session_list(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    none(pos, flags)?;
    if has(flags, "--workspace-agent") && !has(flags, "--workspace-view") {
        return Err("--workspace-agent requires --workspace-view".into());
    }
    Ok(())
}

fn rules_compile(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    none(pos, flags)?;
    if has(flags, "--all") && !has(flags, "--repo") { return Err("batch compilation needs --repo".into()); }
    Ok(())
}

fn one_text(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [t] if !t.trim().is_empty() => Ok(()),
        _ => Err("takes exactly one non-empty text".into()),
    }
}

fn preset(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [p] if ["relaxed", "recommended", "lockdown"].contains(&p.as_str()) => Ok(()),
        _ => Err("takes one preset: relaxed, recommended or lockdown".into()),
    }
}

/// An id-like token: letters, digits and `-_.:`, at most `max` bytes.
fn is_token(s: &str, max: usize) -> bool {
    !s.is_empty()
        && s.len() <= max
        && s.bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.' | b':'))
}

fn is_word(s: &str) -> bool {
    is_token(s, 100)
}

fn safety_set(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [check, mode]
            if is_word(check) && ["off", "monitor", "enforce"].contains(&mode.as_str()) =>
        {
            Ok(())
        }
        _ => Err("takes a check name and off, monitor or enforce".into()),
    }
}

/// A snapshot id: the hex prefix `openbox restore` resolves, 4 to 64 characters.
fn snapshot_id(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [id] if (4..=64).contains(&id.len()) && id.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f')) => {}
        _ => return Err("takes one snapshot id (4 to 64 lowercase hex characters)".into()),
    }
    if has(flags, "--dry-run") && has(flags, "--overwrite-changed") {
        return Err("a dry run overwrites nothing".into());
    }
    // The digest names the changed files the developer was shown; it only means something
    // to an overwrite, which the CLI then limits to exactly those.
    if has(flags, "--conflicts-digest") && !has(flags, "--overwrite-changed") {
        return Err("--conflicts-digest goes with --overwrite-changed".into());
    }
    Ok(())
}

fn safety_report(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [id, verdict, reason]
            if is_word(id)
                && ["false-alarm", "real-attack", "useful-block"].contains(&verdict.as_str())
                && !reason.trim().is_empty() =>
        {
            Ok(())
        }
        _ => {
            Err("takes a finding id, false-alarm, real-attack or useful-block, and a reason".into())
        }
    }
}

/// `openbox checks wrong`: one occurrence id, as the timeline's activity document lists it.
fn rule_id(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [id] if is_token(id, 200) => Ok(()),
        _ => Err("takes one rule id".into()),
    }
}

fn rule_mode(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    let commands: Vec<_> = flags
        .iter()
        .filter(|(f, _)| f.name == "--command")
        .collect();
    let limited = has(flags, "--changes-only") || !commands.is_empty();
    let suggested = has(flags, "--suggested");
    let when = has(flags, "--when");
    let valid = match pos {
        [id] => is_token(id, 200) && suggested && !when && !limited,
        [id, mode] if is_token(id, 200) && !suggested => match mode.as_str() {
            "reminder" => when && !limited,
            "enforcement" => {
                !when
                    && commands.len() <= 4
                    && commands
                        .iter()
                        .enumerate()
                        .all(|(i, cmd)| !commands[..i].iter().any(|prev| prev.1 == cmd.1))
            }
            _ => false,
        },
        _ => false,
    };
    if valid {
        Ok(())
    } else {
        Err("needs a rule id and a valid reminder, enforcement, or suggested setting".into())
    }
}

fn rule_scope(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    let about = flags.iter().filter(|(f, _)| f.name == "--about").count();
    match pos {
        [id] if is_token(id, 200) && (1..=16).contains(&about) => Ok(()),
        _ => Err("needs a rule id and 1 to 16 parts it is about".into()),
    }
}

fn rule_action(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [id, action] if is_token(id, 200) && is_token(action, 200) => Ok(()),
        _ => Err("takes a rule id and an action id".into()),
    }
}

fn checks_wrong(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [id] if is_token(id, 128) => Ok(()),
        _ => Err("takes one occurrence id".into()),
    }
}

fn is_constraint_id(s: &str) -> bool {
    s.strip_prefix("C-")
        .is_some_and(|n| !n.is_empty() && n.len() <= 6 && n.bytes().all(|b| b.is_ascii_digit()))
}

fn constraint_remove(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [id] if is_constraint_id(id) => Ok(()),
        _ => Err("takes one constraint id such as C-1".into()),
    }
}

fn ack(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    let usage = || "takes constraint ids, then exception or wrong, then a reason".to_string();
    let kind_at = pos
        .iter()
        .position(|p| p == "exception" || p == "wrong")
        .ok_or_else(usage)?;
    let (ids, rest) = pos.split_at(kind_at);
    if ids.is_empty() || !ids.iter().all(|id| is_constraint_id(id)) {
        return Err(usage());
    }
    let reason = rest[1..].join(" ");
    if reason.trim().is_empty() {
        return Err(usage());
    }
    Ok(())
}

fn session_answer(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    let is_question = |s: &str| {
        s.strip_prefix("Q-")
            .is_some_and(|n| !n.is_empty() && n.len() <= 6 && n.bytes().all(|b| b.is_ascii_digit()))
    };
    match pos {
        [q, answer]
            if is_question(q) && ["continue", "stop", "keep-asking"].contains(&answer.as_str()) =>
        {
            Ok(())
        }
        _ => Err("takes a question id such as Q-1, then continue, stop or keep-asking".into()),
    }
}

fn handoff_review(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [session] if is_session_ref(session) => Ok(()),
        _ => Err("requires a session reference".into()),
    }
}

fn handoff_return(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [session, binding] if is_session_ref(session) && binding == "unverified" => Ok(()),
        _ => handoff_decision(pos, flags),
    }
}

fn handoff_decision(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [session, binding] if is_session_ref(session) && valid_value(Value::Digest, binding) => {
            Ok(())
        }
        _ => Err("requires a session reference and a handoff binding".into()),
    }
}

fn drift_allow_once(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [id] if id.strip_prefix("D-").is_some_and(|value| {
            value.len() == 16
                && value
                    .bytes()
                    .all(|b| b.is_ascii_digit() || (b'A'..=b'F').contains(&b))
        }) =>
        {
            Ok(())
        }
        _ => Err("takes one current drift review id such as D-1234567890ABCDEF".into()),
    }
}

fn one_session_selector(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    none(pos, flags)?;
    if has(flags, "--session") && has(flags, "--session-ref") {
        Err("takes only one of --session or --session-ref".into())
    } else {
        Ok(())
    }
}

fn session_answer_selector(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    session_answer(pos, flags)?;
    if has(flags, "--session") && has(flags, "--session-ref") {
        Err("takes only one of --session or --session-ref".into())
    } else {
        Ok(())
    }
}

/// A trash item id as `openbox storage status` lists it:
/// `20261207T101112Z-0a1b2c3d`.
fn is_trash_id(s: &str) -> bool {
    let b = s.as_bytes();
    b.len() == 25
        && b[8] == b'T'
        && b[15] == b'Z'
        && b[16] == b'-'
        && b.iter().enumerate().all(|(i, &c)| match i {
            8 | 15 | 16 => true,
            0..=14 => c.is_ascii_digit(),
            _ => matches!(c, b'0'..=b'9' | b'a'..=b'f'),
        })
}

/// `openbox storage restore` and `empty`: one trash item, or one selector
/// flag, never both, so the app only ever acts on what it named.
fn storage_selection(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    let selectors = ["--session", "--all"].iter().filter(|f| has(flags, f)).count();
    match (pos, selectors) {
        ([id], 0) if is_trash_id(id) => Ok(()),
        ([], 1) => Ok(()),
        _ => Err("takes one trash item id, --session KEY or --all".into()),
    }
}

fn storage_preview(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    if let [action, key] = pos {
        match action.as_str() {
            "keep" | "finish" | "release" | "retry" if valid_value(Value::StorageKey, key) => return Ok(()),
            "restore" | "empty" if is_trash_id(key) => return Ok(()),
            _ => {}
        }
    }
    Err("needs one action and its session key or trash item id".into())
}

fn storage_apply(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [action, key, token] if valid_value(Value::Digest, token) => {
            storage_preview(&[action.clone(), key.clone()], flags)
        }
        _ => Err("needs a preview token".into()),
    }
}

/// `openbox storage config`: at least one change; a bare read is `status`.
fn storage_config(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    none(pos, flags)?;
    if flags.is_empty() {
        return Err("needs a storage setting".into());
    }
    Ok(())
}

fn has(flags: &[(Flag, Option<String>)], name: &str) -> bool {
    flags.iter().any(|(f, _)| f.name == name)
}

/// A vault approval id: 12 lowercase hex characters (`vaultlane.newID`).
fn is_vault_approval(s: &str) -> bool {
    s.len() == 12 && s.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
}

/// A vault grant id: `g` and 12 lowercase hex characters.
fn is_vault_grant(s: &str) -> bool {
    s.strip_prefix('g').is_some_and(is_vault_approval)
}

/// A vault account name, as `vault.CheckAccount` allows it: lowercase letters, digits, `.`,
/// `-` and `_`, starting with a letter or digit, at most 48 bytes.
fn is_vault_account(s: &str) -> bool {
    !s.is_empty()
        && s.len() <= 48
        && s.bytes().next().is_some_and(|b| b.is_ascii_lowercase() || b.is_ascii_digit())
        && s.bytes().all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || matches!(b, b'.' | b'-' | b'_'))
}

fn vault_answer(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [id] if is_vault_approval(id) => {}
        _ => return Err("takes one vault request id".into()),
    }
    if has(flags, "--approve") == has(flags, "--deny") {
        return Err("takes exactly one of --approve and --deny".into());
    }
    Ok(())
}

fn vault_account(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [name] if is_vault_account(name) => Ok(()),
        _ => Err("takes one vault account name".into()),
    }
}

fn vault_grant(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [id] if is_vault_grant(id) => Ok(()),
        _ => Err("takes one vault grant id".into()),
    }
}

fn rules_show(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    none(pos, flags)?;
    match (has(flags, "--provider"), has(flags, "--local")) {
        (true, false) | (false, true) => Ok(()),
        _ => Err("needs exactly one of --provider or --local".into()),
    }
}

fn trace(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    match (has(flags, "--list"), pos) {
        (true, []) => Ok(()),
        (false, [id]) if is_word(id) => Ok(()),
        _ => Err("needs either --list or one session or run id".into()),
    }
}

fn timeline(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    none(pos, flags)?;
    let modes = [
        "--activity-id",
        "--evidence-id",
        "--raw",
        "--raw-fresh",
        "--check-snapshot",
        "--turns-stdin",
    ];
    let mut selected = modes.iter().copied().filter(|name| has(flags, name));
    let mode = selected.next().unwrap_or("list");
    let bad = || Err("invalid timeline flag combination".into());
    if selected.next().is_some() {
        return bad();
    }
    if mode != "list"
        && [
            "--kind",
            "--verdict",
            "--result",
            "--evidence-state",
            "--source",
            "--outcome",
            "--query-stdin",
            "--attention",
        ]
        .iter()
        .any(|f| has(flags, f))
    {
        return bad();
    }
    if matches!(mode, "--activity-id" | "--evidence-id" | "--raw") && !has(flags, "--snapshot") {
        return bad();
    }
    if matches!(mode, "--raw-fresh" | "--check-snapshot") && has(flags, "--snapshot") {
        return bad();
    }
    if has(flags, "--cursor") && (!matches!(mode, "list" | "--raw") || !has(flags, "--snapshot")) {
        return bad();
    }
    if has(flags, "--from-end") && (mode != "list" || has(flags, "--cursor")) {
        return bad();
    }
    if has(flags, "--page") && mode != "--raw-fresh" {
        return bad();
    }
    if has(flags, "--bodies") && !matches!(mode, "--activity-id" | "--evidence-id" | "--raw-fresh")
    {
        return bad();
    }
    Ok(())
}

/// A resource the resource lane tracks, as its status names it (`srv:48211`,
/// `compose:billing`, `sim:<udid>`): a letter or digit, then letters, digits
/// and `-_.:/@+=`, at most 256 bytes.
fn is_resource_id(s: &str) -> bool {
    !s.is_empty()
        && s.len() <= 256
        && s.as_bytes()[0].is_ascii_alphanumeric()
        && s.bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.' | b':' | b'/' | b'@' | b'+' | b'='))
}

/// `openbox resources stop|restore|pin|unpin`: one resource.
fn resources_one(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [id] if is_resource_id(id) => Ok(()),
        _ => Err("takes one resource id".into()),
    }
}

/// `openbox resources resume`: one resource, or `--all` alone.
fn resources_resume(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    match (has(flags, "--all"), pos) {
        (true, []) => Ok(()),
        (false, [id]) if is_resource_id(id) => Ok(()),
        _ => Err("takes one resource id, or --all".into()),
    }
}

/// `openbox resources release|approve|deny`: one lease or approval id.
fn resources_id(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [id] if is_token(id, 64) => Ok(()),
        _ => Err("takes one id".into()),
    }
}

/// `openbox resources review mark`: a decision id, then right or wrong.
fn resources_mark(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [id, verdict] if is_token(id, 64) && ["right", "wrong"].contains(&verdict.as_str()) => Ok(()),
        _ => Err("takes a decision id, then right or wrong".into()),
    }
}

/// `openbox resources leak`: accept or dismiss, then a leak id.
fn resources_leak(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [answer, id] if ["accept", "dismiss"].contains(&answer.as_str()) && is_token(id, 64) => Ok(()),
        _ => Err("takes accept or dismiss, then a leak id".into()),
    }
}

/// `openbox resources config`: one setting at a time.
fn resources_config(pos: &[String], flags: &[(Flag, Option<String>)]) -> Result<(), String> {
    match (pos, flags) {
        ([], [_]) => Ok(()),
        _ => Err("takes one setting".into()),
    }
}

/// `openbox resources incident`: the id of a stopped command, then allow or block.
fn resources_incident(pos: &[String], _: &[(Flag, Option<String>)]) -> Result<(), String> {
    match pos {
        [id, answer] if is_token(id, 64) && ["allow", "block"].contains(&answer.as_str()) => Ok(()),
        _ => Err("takes an incident id, then allow or block".into()),
    }
}

const SPECS: &[Spec] = &[
    Spec {
        path: &["setup", "runtime"],
        flags: &[],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["setup", "prerequisites"],
        flags: &[],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["resources", "status"],
        flags: &[flag("--stopped", Value::Switch)],
        required: &[], check: none, mutating: false,
    },
    Spec {
        path: &["resources", "review"],
        flags: &[flag("--all", Value::Switch)],
        required: &[], check: none, mutating: false,
    },
    Spec {
        path: &["resources", "review", "mark"],
        flags: &[flag("--note", Value::Text)],
        required: &[], check: resources_mark, mutating: true,
    },
    Spec {
        path: &["resources", "stop"],
        flags: &[], required: &[], check: resources_one, mutating: true,
    },
    Spec {
        path: &["resources", "restore"],
        flags: &[], required: &[], check: resources_one, mutating: true,
    },
    Spec {
        path: &["resources", "pin"],
        flags: &[], required: &[], check: resources_one, mutating: true,
    },
    Spec {
        path: &["resources", "unpin"],
        flags: &[], required: &[], check: resources_one, mutating: true,
    },
    Spec {
        path: &["resources", "resume"],
        flags: &[flag("--all", Value::Switch)],
        required: &[], check: resources_resume, mutating: true,
    },
    Spec {
        path: &["resources", "release"],
        flags: &[], required: &[], check: resources_id, mutating: true,
    },
    Spec {
        path: &["resources", "approve"],
        flags: &[], required: &[], check: resources_id, mutating: true,
    },
    Spec {
        path: &["resources", "deny"],
        flags: &[], required: &[], check: resources_id, mutating: true,
    },
    Spec {
        path: &["resources", "collect"],
        flags: &[], required: &[], check: none, mutating: true,
    },
    Spec {
        path: &["resources", "leak"],
        flags: &[], required: &[], check: resources_leak, mutating: true,
    },
    Spec {
        path: &["resources", "config"],
        flags: &[
            flag("--dry-run", Value::OneOf(&["true", "false"])),
            flag("--runaway-stop", Value::OneOf(&["true", "false"])),
        ],
        required: &[], check: resources_config, mutating: true,
    },
    Spec {
        path: &["resources", "incident"],
        flags: &[], required: &[], check: resources_incident, mutating: true,
    },
    Spec {
        path: &["finops", "status"],
        flags: &[], required: &[], check: none, mutating: false,
    },
    Spec {
        path: &["finops", "summary"],
        flags: &[flag("--query-stdin", Value::Switch)],
        required: &["--query-stdin"], check: none, mutating: false,
    },
    Spec {
        path: &["finops", "items"],
        flags: &[flag("--query-stdin", Value::Switch)],
        required: &["--query-stdin"], check: none, mutating: false,
    },
    Spec {
        path: &["finops", "receipt"],
        flags: &[flag("--query-stdin", Value::Switch)],
        required: &["--query-stdin"], check: none, mutating: false,
    },
    Spec {
        path: &["finops", "outcome"],
        flags: &[flag("--work-item", Value::WorkItemId)],
        required: &["--work-item"], check: none, mutating: false,
    },
    Spec {
        path: &["finops", "mutate"],
        flags: &[flag("--request-stdin", Value::Switch)],
        required: &["--request-stdin"], check: none, mutating: true,
    },
    Spec {
        path: &["finops", "settings"],
        flags: &[flag("--request-stdin", Value::Switch)],
        required: &["--request-stdin"], check: none, mutating: true,
    },
    Spec {
        path: &["storage", "status"],
        flags: &[],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["storage", "restore"],
        flags: &[flag("--session", Value::StorageKey), flag("--all", Value::Switch)],
        required: &[],
        check: storage_selection,
        mutating: true,
    },
    Spec {
        path: &["storage", "empty"],
        flags: &[flag("--session", Value::StorageKey), flag("--all", Value::Switch)],
        required: &[],
        check: storage_selection,
        mutating: true,
    },
    Spec {
        path: &["storage", "preview"],
        flags: &[],
        required: &[],
        check: storage_preview,
        mutating: true,
    },
    Spec {
        path: &["storage", "apply"],
        flags: &[],
        required: &[],
        check: storage_apply,
        mutating: true,
    },
    Spec {
        path: &["storage", "config"],
        flags: &[
            flag("--retention-days", Value::RetentionDays),
            flag("--session-gib", Value::StorageGiB),
            flag("--total-gib", Value::StorageGiB),
            flag("--critical-gib", Value::StorageGiB),
            flag("--free-percent", Value::FreePercent),
            flag("--cleanup", Value::OneOf(&["on", "off"])),
        ],
        required: &[],
        check: storage_config,
        mutating: true,
    },
    Spec {
        path: &["timeline"],
        flags: &[
            SESSION_REF,
            NO_INGEST,
            flag("--snapshot", Value::TimelineOpaque),
            flag("--cursor", Value::TimelineOpaque),
            flag("--activity-id", Value::TimelineID("a1_")),
            flag("--evidence-id", Value::TimelineID("e1_")),
            flag("--check-snapshot", Value::TimelineOpaque),
            flag("--raw", Value::Switch),
            flag("--raw-fresh", Value::Switch),
            flag("--query-stdin", Value::Switch),
            flag("--turns-stdin", Value::Switch),
            flag("--bodies", Value::Switch),
            flag("--attention", Value::Switch),
            flag("--from-end", Value::Switch),
            flag("--page", Value::TimelinePage),
            flag(
                "--kind",
                Value::OneOf(&[
                    "prompt",
                    "tool",
                    "model",
                    "goal",
                    "review",
                    "lifecycle",
                    "observation",
                ]),
            ),
            flag(
                "--verdict",
                Value::OneOf(&["allow", "warn", "block", "hold", "halt", "unknown"]),
            ),
            flag(
                "--result",
                Value::OneOf(&[
                    "succeeded",
                    "failed",
                    "cancelled",
                    "unreported",
                    "not_observed",
                    "prevented",
                ]),
            ),
            flag(
                "--evidence-state",
                Value::OneOf(&["complete", "partial", "unknown"]),
            ),
            flag(
                "--source",
                Value::OneOf(&["hook", "model", "inference", "openbox"]),
            ),
            flag(
                "--outcome",
                Value::OneOf(&["asked", "corrected", "stopped"]),
            ),
        ],
        required: &["--session-ref"],
        check: timeline,
        mutating: false,
    },
    Spec {
        path: &["auth"],
        flags: &[flag("--login", Value::Switch)],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["init"],
        flags: &[PROVIDER, flag("--standalone", Value::Switch)],
        required: &["--provider"],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["uninstall"],
        flags: &[flag("--purge-home", Value::Switch)],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["relay", "enable"],
        flags: &[],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["relay", "disable"],
        flags: &[],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["analytics", "enable"],
        flags: &[],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["analytics", "disable"],
        flags: &[],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["config", "schema"],
        flags: &[],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["config", "get"],
        flags: &[PROVIDER, flag("--checker-options", Value::Switch)],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["config", "set"],
        flags: &[],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["doctor"],
        flags: &[],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["status"],
        flags: &[flag("--summary", Value::Switch), NO_INGEST],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["attention", "notifications"],
        flags: &[flag("--after", Value::Cursor), NO_INGEST],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["attention"],
        flags: &[
            flag("--state", Value::OneOf(&["waiting", "resolved"])),
            flag("--history", Value::Switch),
            flag("--history-snapshot", Value::TimelineOpaque),
            SESSION_REF,
            PROVIDER,
            PAGE,
            AS_OF,
            NO_INGEST,
        ],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["activity"],
        flags: &[flag("--since", Value::ActivitySince), PROVIDER, PAGE, AS_OF, NO_INGEST],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["scan"],
        flags: &[flag("--with-checker", Value::Switch), flag("--with-semgrep", Value::Switch)],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["today"],
        flags: &[PAGE, AS_OF, flag("--section", Value::Section), NO_INGEST],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["review"],
        flags: &[flag("--since", Value::Since), PAGE, AS_OF, NO_INGEST],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["safety", "show"],
        flags: &[],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["safety", "preset"],
        flags: &[],
        required: &[],
        check: preset,
        mutating: true,
    },
    // The Vault page. Status and the changes below are the OpenBox app's alone: the CLI refuses
    // them unless the resource lane proves the caller is the app's own bundled openbox, which is
    // why the runner starts that copy for every vault verb (install::program_for). A secret goes
    // to `account save` on stdin, never in argv.
    Spec {
        path: &["vault", "status"],
        flags: &[],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["vault", "templates"],
        flags: &[],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["vault", "answer"],
        flags: &[flag("--approve", Value::Switch), flag("--deny", Value::Switch)],
        required: &[],
        check: vault_answer,
        mutating: true,
    },
    Spec {
        path: &["vault", "account", "save"],
        flags: &[],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["vault", "account", "remove"],
        flags: &[],
        required: &[],
        check: vault_account,
        mutating: true,
    },
    Spec {
        path: &["vault", "revoke"],
        flags: &[],
        required: &[],
        check: vault_grant,
        mutating: true,
    },
    Spec {
        path: &["safety", "set"],
        flags: &[],
        required: &[],
        check: safety_set,
        mutating: true,
    },
    Spec {
        path: &["safety", "report"],
        flags: &[],
        required: &[],
        check: safety_report,
        mutating: true,
    },
    Spec {
        path: &["checks", "review"],
        flags: &[flag("--no-ingest", Value::Switch)],
        required: &[],
        check: none,
        mutating: false,
    },
    // Marks one interruption a check made as a mistake; the reason stays on this machine.
    Spec {
        path: &["checks", "wrong"],
        flags: &[flag("--reason", Value::Text)],
        required: &[],
        check: checks_wrong,
        mutating: true,
    },
    Spec {
        path: &["restore"],
        flags: &[
            flag("--dry-run", Value::Switch),
            flag("--overwrite-changed", Value::Switch),
            flag("--conflicts-digest", Value::Digest),
        ],
        required: &[],
        check: snapshot_id,
        mutating: true,
    },
    Spec {
        path: &["git-hooks", "status"],
        flags: &[flag("--repo", Value::AbsPath), PROVIDER],
        required: &["--repo"],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["git-hooks", "install"],
        flags: &[flag("--repo", Value::AbsPath), PROVIDER],
        required: &["--repo"],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["rules", "show"],
        flags: &[
            PROVIDER,
            flag("--local", Value::Switch),
            flag("--repo", Value::AbsPath),
        ],
        required: &[],
        check: rules_show,
        mutating: false,
    },
    // Text rules: the CLI compiles a rule's text to a check (stdin
    // {text, scope?, feedback?}) and writes the rule file and its lockfile,
    // in the checkout --repo names.
    Spec {
        path: &["rules", "compile"],
        flags: &[flag("--repo", Value::AbsPath), flag("--all", Value::Switch), flag("--progress", Value::Switch)],
        required: &[],
        check: rules_compile,
        mutating: false,
    },
    Spec {
        path: &["rules", "set"],
        flags: &[
            flag("--repo", Value::AbsPath),
            flag("--personal", Value::Switch),
            flag("--dry-run", Value::Switch),
        ],
        required: &[],
        check: none,
        mutating: true,
    },
    // A rule in probation is armed, and an action it would have stopped
    // confirmed real, by the developer only: the CLI refuses both in an
    // agent session and asks for a confirmation out of band.
    Spec {
        path: &["rules", "mode"],
        flags: &[
            flag("--repo", Value::AbsPath),
            flag("--personal", Value::Switch),
            flag("--suggested", Value::Switch),
            flag("--when", Value::OneOf(&["every-prompt", "first-change"])),
            flag("--changes-only", Value::Switch),
            flag("--command", Value::CommandPrefix),
            flag("--expected-text-hash", Value::Digest),
        ],
        required: &["--repo"],
        check: rule_mode,
        mutating: true,
    },
    // Shows or confirms what a rule is about. Confirming refuses an agent
    // session and asks for a confirmation out of band, as "rules mode" does.
    Spec {
        path: &["rules", "scope"],
        flags: &[
            flag("--repo", Value::AbsPath),
            flag("--personal", Value::Switch),
            flag("--about", Value::RuleAbout),
            flag("--preview", Value::Switch),
            flag("--expected-text-hash", Value::Digest),
        ],
        required: &["--repo", "--expected-text-hash"],
        check: rule_scope,
        mutating: true,
    },
    Spec {
        path: &["rules", "arm"],
        flags: &[flag("--repo", Value::AbsPath), flag("--personal", Value::Switch)],
        required: &["--repo"],
        check: rule_id,
        mutating: true,
    },
    Spec {
        path: &["rules", "confirm-real"],
        flags: &[flag("--repo", Value::AbsPath), flag("--personal", Value::Switch)],
        required: &["--repo"],
        check: rule_action,
        mutating: true,
    },
    Spec {
        path: &["lms", "migrate"],
        flags: &[],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["lms", "status"],
        flags: &[],
        required: &[],
        check: none,
        mutating: false,
    },
    // Signs a coding tool's own CLI in through that tool's sign-in. It changes
    // no OpenBox state, so it never holds up a change while it waits on the
    // browser, and quitting stops it at once. It runs under a cancel handle.
    Spec {
        path: &["lms", "login"],
        flags: &[PROVIDER, flag("--require-bundled", Value::Switch)],
        required: &["--provider"],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["lms", "verify"],
        flags: &[
            PROVIDER,
            flag("--model", Value::ModelId),
            flag("--effort", Value::OneOf(&["default", "none", "minimal", "low", "medium", "high", "xhigh", "max"])),
            flag("--require-bundled", Value::Switch),
        ],
        required: &["--provider", "--model", "--effort"],
        check: none,
        mutating: false,
    },
    // One ingest into the CLI's own read index; it changes no OpenBox state.
    Spec {
        path: &["index", "refresh"],
        flags: &[],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["version"],
        flags: &[],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["trace"],
        flags: &[
            flag("--list", Value::Switch),
            flag("--lms", Value::Switch),
            flag("--bodies", Value::Switch),
            PAGE,
            AS_OF,
            flag("--source", Value::TraceSource),
            NO_INGEST,
        ],
        required: &[],
        check: trace,
        mutating: false,
    },
    Spec {
        path: &["evidence", "list"],
        flags: &[],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["evidence", "show"],
        flags: &[],
        required: &[],
        check: none,
        mutating: false,
    },
    Spec {
        path: &["evidence", "preserve"],
        flags: &[],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["evidence", "delete"],
        flags: &[],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["session", "list"],
        flags: &[
            PAGE,
            AS_OF,
            flag("--all", Value::Switch),
            flag("--state", Value::SessionState),
            flag("--workspace-view", Value::OneOf(&["chats", "unconfirmed", "background", "all"])),
            flag("--workspace-agent", Value::Provider),
            flag("--query-stdin", Value::Switch),
            NO_INGEST,
        ],
        required: &[],
        check: session_list,
        mutating: false,
    },
    Spec {
        path: &["session", "peers"],
        flags: &[],
        required: &[],
        check: none,
        mutating: false,
    },
    // Hands one session's goal and standing restrictions to another in the same project.
    Spec {
        path: &["session", "handoff"],
        flags: &[
            flag("--from", Value::SessionId),
            flag("--to", Value::SessionId),
        ],
        required: &["--from", "--to"],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["session", "show"],
        flags: &[SESSION, SESSION_REF, NO_INGEST],
        required: &[],
        check: one_session_selector,
        mutating: false,
    },
    Spec {
        path: &["session", "protection", "set"],
        flags: &[],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["session", "protection", "remove"],
        flags: &[],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["session", "goal", "set"],
        flags: &[SESSION],
        required: &[],
        check: one_text,
        mutating: true,
    },
    Spec {
        path: &["session", "goal", "confirm"],
        flags: &[SESSION],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["session", "goal", "release"],
        flags: &[SESSION],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["session", "constraint", "add"],
        flags: &[SESSION],
        required: &[],
        check: one_text,
        mutating: true,
    },
    Spec {
        path: &["session", "constraint", "remove"],
        flags: &[SESSION],
        required: &[],
        check: constraint_remove,
        mutating: true,
    },
    Spec {
        path: &["session", "ack"],
        flags: &[SESSION],
        required: &[],
        check: ack,
        mutating: true,
    },
    Spec {
        path: &["session", "answer"],
        flags: &[SESSION, SESSION_REF, flag("--reason", Value::Text)],
        required: &[],
        check: session_answer_selector,
        mutating: true,
    },
    Spec {
        path: &["session", "review-handoff"],
        flags: &[],
        required: &[],
        check: handoff_review,
        mutating: true,
    },
    Spec {
        path: &["session", "return-handoff"],
        flags: &[],
        required: &[],
        check: handoff_return,
        mutating: true,
    },
    Spec {
        path: &["session", "authorize-handoff"],
        flags: &[],
        required: &[],
        check: handoff_decision,
        mutating: true,
    },
    Spec {
        path: &["session", "dismiss-handoff"],
        flags: &[],
        required: &[],
        check: handoff_decision,
        mutating: true,
    },
    Spec {
        path: &["session", "recheck-handoff"],
        flags: &[],
        required: &[],
        check: handoff_decision,
        mutating: true,
    },
    Spec {
        path: &["session", "drift", "allow-once"],
        flags: &[
            SESSION_REF,
            flag("--goal-revision", Value::GoalRevision),
            flag("--reason", Value::Text),
        ],
        required: &["--session-ref", "--goal-revision"],
        check: drift_allow_once,
        mutating: true,
    },
    Spec {
        path: &["session", "recover"],
        flags: &[SESSION],
        required: &[],
        check: none,
        mutating: true,
    },
    Spec {
        path: &["admin-finalize"],
        flags: &[flag("--plan", Value::AbsPath)],
        required: &["--plan"],
        check: none,
        mutating: true,
    },
];

pub(crate) fn is_session_ref(value: &str) -> bool {
    value.strip_prefix("sref1_").is_some_and(|hash| {
        hash.len() == 64 && hash.bytes().all(|byte| matches!(byte, b'0'..=b'9' | b'a'..=b'f'))
    })
}

fn valid_value(kind: Value, v: &str) -> bool {
    if v.contains('\0') {
        return false;
    }
    match kind {
        Value::TimelineOpaque => {
            !v.is_empty()
                && v.len() <= 4096
                && v.bytes()
                    .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_'))
        }
        Value::TimelineID(prefix) => v.strip_prefix(prefix).is_some_and(|s| {
            s.len() == 64
                && s.bytes()
                    .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        }),
        Value::TimelinePage => is_page(v) && v.parse::<u32>().is_ok_and(|n| n <= 25001),
        Value::WorkItemId => {
            v.len() <= 128
                && v.bytes().next().is_some_and(|b| b.is_ascii_alphanumeric())
                && v.bytes()
                    .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_'))
        }
        Value::OneOf(allowed) => allowed.contains(&v),
        Value::CommandPrefix => {
            let words: Vec<_> = v.split_whitespace().collect();
            (1..=6).contains(&words.len())
                && v.len() <= 80
                && words.join(" ") == v
                && !v.contains(|c: char| c.is_control() || "|&;<>()$`\\\"'*?[]{}".contains(c))
        }
        Value::RuleAbout => {
            let kind = v.split(' ').next().unwrap_or_default();
            v.len() <= 2000
                && ["read", "change", "delete", "network", "command"].contains(&kind)
                && v.bytes().all(|b| matches!(b, b' '..=b'~'))
        }
        Value::Text => v.len() <= 2000 && !v.trim().is_empty(),
        Value::StorageKey => v.len() == 12 && v.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f')),
        Value::StorageGiB | Value::FreePercent => {
            let max = if matches!(kind, Value::FreePercent) { 100 } else { 1_048_576 };
            !v.starts_with('0') && v.bytes().all(|b| b.is_ascii_digit())
                && v.parse::<u32>().is_ok_and(|n| (1..=max).contains(&n))
        }
        Value::RetentionDays => {
            !v.is_empty()
                && v.len() <= 3
                && !v.starts_with('0')
                && v.bytes().all(|b| b.is_ascii_digit())
                && v.parse::<u32>().is_ok_and(|n| (1..=365).contains(&n))
        }
        Value::Switch => false,
        Value::Provider => PROVIDERS.contains(&v),
        Value::Since => v.strip_suffix(['d', 'h']).is_some_and(|n| {
            !n.is_empty() && n.len() <= 4 && n.bytes().all(|b| b.is_ascii_digit())
        }),
        Value::AbsPath => std::path::Path::new(v).is_absolute() && v.len() <= 4096,
        Value::SessionId => is_token(v, 200),
        Value::ModelId => {
            (1..=200).contains(&v.len()) && v.as_bytes()[0].is_ascii_alphanumeric()
                && v.bytes().all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b':' | b'/' | b'-'))
        }
        Value::SessionRef => is_session_ref(v),
        Value::Digest => v.len() == 64 && v.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f')),
        Value::GoalRevision => {
            !v.is_empty()
                && v.len() <= 9
                && !v.starts_with('0')
                && v.bytes().all(|b| b.is_ascii_digit())
                && v.parse::<u32>().is_ok_and(|n| n > 0)
        }
        Value::Page => is_page(v),
        Value::AsOf => is_as_of(v),
        Value::Section => SECTIONS.contains(&v),
        Value::TraceSource => TRACE_SOURCES.contains(&v),
        Value::SessionState => SESSION_STATES.contains(&v),
        Value::ActivitySince => matches!(v, "today" | "7d"),
        Value::Cursor => {
            !v.is_empty()
                && v.len() <= 512
                && v.bytes()
                    .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_'))
        }
    }
}

fn find_spec(args: &[String]) -> Option<&'static Spec> {
    if !cfg!(target_os = "macos") && args.first().is_some_and(|arg| arg == "uninstall") {
        return None;
    }
    SPECS
        .iter()
        .filter(|s| s.path.len() <= args.len() && s.path.iter().zip(args).all(|(p, a)| p == a))
        .max_by_key(|s| s.path.len())
}

/// The commands the UI can cancel: each runs under a handle
/// (`prepare_cancellable_run`), never through `run_cli`.
pub fn cancellable(cmd: &Command) -> bool {
    matches!(
        cmd.argv.get(..2),
        Some([a, b]) if a == "rules" && b == "compile"
    ) || organization_sign_in(cmd)
        || holds_stdin(cmd)
}

/// `auth` (not `auth --login`): it waits on the browser, so it can be cancelled there. It ignores a
/// cancel once it reports `saving_login`, so the coordinates and the login are never left half written.
fn organization_sign_in(cmd: &Command) -> bool {
    cmd.argv.first().is_some_and(|verb| verb == "auth")
        && !cmd.argv.iter().any(|arg| arg.starts_with("--login"))
}

/// These actions may use the app's own OpenBox executable before installation.
pub fn bundled_account_action(cmd: &Command) -> bool {
    matches!(cmd.argv.get(..2), Some([a, b]) if a == "lms" && (b == "login" || b == "verify"))
        && cmd.argv.iter().any(|flag| flag == "--require-bundled")
}

/// A command whose stdin stays open while it runs: closing it is the cancel
/// the CLI sees on every OS (Windows has no process-group signal).
pub fn holds_stdin(cmd: &Command) -> bool {
    matches!(cmd.argv.get(..2), Some([a, b]) if a == "lms" && (b == "login" || b == "verify"))
}

/// Validates the UI's argument list (without `--json`) against the allow-list.
pub fn validate(args: &[String]) -> Result<Command, ArgvError> {
    validate_inner(args).map_err(|error| {
        if args.first().is_some_and(|s| s == "timeline") {
            ArgvError::Positionals {
                verb: "timeline".into(),
                detail: "invalid timeline arguments".into(),
            }
        } else {
            error
        }
    })
}

fn validate_inner(args: &[String]) -> Result<Command, ArgvError> {
    let first = args.first().ok_or(ArgvError::Empty)?;
    let spec = find_spec(args).ok_or_else(|| {
        ArgvError::UnknownVerb(args.iter().take(3).cloned().collect::<Vec<_>>().join(" "))
    })?;
    let verb = spec.path.join(" ");
    // A known parent with an unknown child ("config edit", "session publish")
    // must not be read as the parent with a positional.
    if spec.path.len() == 1
        && args.get(1).is_some_and(|arg| !arg.starts_with('-'))
        && SPECS
            .iter()
            .any(|s| s.path.len() > 1 && s.path[0] == first.as_str())
    {
        return Err(ArgvError::UnknownVerb(
            args.iter().take(3).cloned().collect::<Vec<_>>().join(" "),
        ));
    }
    let rest = &args[spec.path.len()..];
    let mut flags: Vec<(Flag, Option<String>)> = Vec::new();
    let mut pos: Vec<String> = Vec::new();
    let mut i = 0;
    while i < rest.len() {
        let arg = &rest[i];
        i += 1;
        if !arg.starts_with('-') {
            if arg.contains('\0') {
                return Err(ArgvError::Positionals {
                    verb,
                    detail: "an argument contains a NUL byte".into(),
                });
            }
            pos.push(arg.clone());
            continue;
        }
        let (name, inline) = match arg.split_once('=') {
            Some((n, v)) => (n, Some(v.to_string())),
            None => (arg.as_str(), None),
        };
        let f =
            *spec
                .flags
                .iter()
                .find(|f| f.name == name)
                .ok_or_else(|| ArgvError::UnknownFlag {
                    verb: verb.clone(),
                    flag: name.to_string(),
                })?;
        if has(&flags, f.name) && !matches!(f.value, Value::CommandPrefix | Value::RuleAbout) {
            return Err(ArgvError::RepeatedFlag {
                flag: f.name.into(),
            });
        }
        let value = match f.value {
            Value::Switch => {
                if inline.is_some() {
                    return Err(ArgvError::BadValue {
                        flag: f.name.into(),
                        value: arg.clone(),
                    });
                }
                None
            }
            kind => {
                let v = match inline {
                    Some(v) => v,
                    None => {
                        let v = rest
                            .get(i)
                            .cloned()
                            .ok_or_else(|| ArgvError::MissingValue {
                                flag: f.name.into(),
                            })?;
                        i += 1;
                        v
                    }
                };
                if !valid_value(kind, &v) {
                    return Err(ArgvError::BadValue {
                        flag: f.name.into(),
                        value: v,
                    });
                }
                Some(v)
            }
        };
        flags.push((f, value));
    }
    for req in spec.required {
        if !has(&flags, req) {
            return Err(ArgvError::MissingFlag {
                verb,
                flag: (*req).into(),
            });
        }
    }
    (spec.check)(&pos, &flags).map_err(|detail| ArgvError::Positionals {
        verb: verb.clone(),
        detail,
    })?;

    let mut argv: Vec<String> = spec.path.iter().map(|s| s.to_string()).collect();
    argv.push("--json".into());
    for (f, v) in flags {
        match v {
            Some(v) if matches!(f.value, Value::Text) => argv.push(format!("{}={v}", f.name)),
            Some(v) => {
                argv.push(f.name.into());
                argv.push(v);
            }
            None => argv.push(f.name.into()),
        }
    }
    argv.extend(pos);
    let preview = spec.path == ["rules", "scope"] && argv.iter().any(|v| v == "--preview");
    let mutating = (spec.mutating && !preview) || (spec.path == ["rules", "compile"] && argv.iter().any(|v| v == "--all"));
    Ok(Command {
        argv,
        mutating,
    })
}

/// The largest query document the CLI reads on stdin.
pub const QUERY_DOCUMENT_CAP: usize = 8 << 10;

/// The only options a timeline read of a history query document may carry:
/// the document holds its own filters and cursor.
const HISTORY_TIMELINE_ARGS: &[&str] = &["timeline", "--json", "--session-ref", "--query-stdin", "--no-ingest"];

/// Checks the stdin a validated `timeline --query-stdin` command sends: one
/// JSON object of at most [`QUERY_DOCUMENT_CAP`] bytes. A document without a
/// `"query"` key is a history query, which the CLI answers only alone: with no
/// snapshot, cursor, `--from-end` or list filter beside it.
pub fn validate_input(cmd: &Command, stdin: Option<&str>) -> Result<(), ArgvError> {
    if cmd.argv.get(0..2).is_some_and(|a| a == ["setup", "runtime"]) {
        setup_runtime_action(stdin)?;
        return Ok(());
    }
    let verb = cmd.argv.first().map(String::as_str).unwrap_or_default();
    if verb == "vault" {
        return vault_input(cmd, stdin);
    }
    if verb != "timeline" || !cmd.argv.iter().any(|a| a == "--query-stdin") {
        return Ok(());
    }
    let refuse = |detail: &str| {
        Err(ArgvError::Positionals {
            verb: verb.into(),
            detail: detail.into(),
        })
    };
    let Some(text) = stdin else {
        return refuse("needs a query document on stdin");
    };
    if text.len() > QUERY_DOCUMENT_CAP {
        return refuse("the query document is too large");
    }
    let Ok(serde_json::Value::Object(document)) = serde_json::from_str::<serde_json::Value>(text) else {
        return refuse("the query document is not one JSON object");
    };
    if !document.contains_key("query") {
        let mut args = cmd.argv.iter();
        while let Some(arg) = args.next() {
            if arg == "--session-ref" {
                args.next();
            } else if !HISTORY_TIMELINE_ARGS.contains(&arg.as_str()) {
                return refuse("a history query takes no other timeline option");
            }
        }
    }
    Ok(())
}

/// The largest account document `vault account save` takes: a GitHub App's private key is the
/// biggest secret, a few kilobytes.
pub const VAULT_ACCOUNT_CAP: usize = 64 << 10;

/// `vault account save` reads one `{"account":{...},"material":{...}}` object on stdin, its
/// secret values strings; every other vault verb reads nothing.
fn vault_input(cmd: &Command, stdin: Option<&str>) -> Result<(), ArgvError> {
    let save = cmd.argv.get(1..3).is_some_and(|a| a == ["account", "save"]);
    let refuse = |detail: &str| {
        Err(ArgvError::Positionals {
            verb: cmd.argv.iter().take(3).cloned().collect::<Vec<_>>().join(" "),
            detail: detail.into(),
        })
    };
    let Some(text) = stdin else {
        return if save { refuse("needs the account on stdin") } else { Ok(()) };
    };
    if !save {
        return refuse("takes nothing on stdin");
    }
    if text.len() > VAULT_ACCOUNT_CAP || text.contains('\0') {
        return refuse("the account document is too large");
    }
    let Ok(serde_json::Value::Object(doc)) = serde_json::from_str::<serde_json::Value>(text) else {
        return refuse("the account document is not one JSON object");
    };
    let shaped = doc.len() == 2
        && doc.get("account").is_some_and(serde_json::Value::is_object)
        && doc
            .get("material")
            .and_then(serde_json::Value::as_object)
            .is_some_and(|m| !m.is_empty() && m.values().all(serde_json::Value::is_string));
    if !shaped {
        return refuse("the account document needs an account and its secret");
    }
    Ok(())
}

#[derive(serde::Deserialize)]
#[serde(deny_unknown_fields)]
struct RuntimeInput {
    action: String,
    provider: String,
}

pub(crate) fn setup_runtime_action(stdin: Option<&str>) -> Result<String, ArgvError> {
    let invalid = || ArgvError::Positionals {
        verb: "setup runtime".into(),
        detail: "needs one agent download request on stdin".into(),
    };
    let raw = stdin.filter(|text| text.len() <= 4096).ok_or_else(invalid)?;
    let input: RuntimeInput = serde_json::from_str(raw).map_err(|_| invalid())?;
    if !matches!(input.action.as_str(), "status" | "install" | "cancel")
        || !matches!(input.provider.as_str(), "claude-code" | "codex" | "muse")
    {
        return Err(invalid());
    }
    Ok(input.action)
}

#[cfg(test)]
mod tests {
    use super::*;


    #[test]
    fn resources_verbs_take_their_ids_and_put_json_first() {
        for (args, want, mutating) in [
            (vec!["resources", "status"], vec!["resources", "status", "--json"], false),
            (vec!["resources", "status", "--stopped"], vec!["resources", "status", "--json", "--stopped"], false),
            (vec!["resources", "review", "--all"], vec!["resources", "review", "--json", "--all"], false),
            (
                vec!["resources", "review", "mark", "d8", "wrong", "--note", "I was using it"],
                vec!["resources", "review", "mark", "--json", "--note=I was using it", "d8", "wrong"],
                true,
            ),
            (vec!["resources", "stop", "srv:48211"], vec!["resources", "stop", "--json", "srv:48211"], true),
            (vec!["resources", "pin", "compose:billing"], vec!["resources", "pin", "--json", "compose:billing"], true),
            (vec!["resources", "restore", "srv:39102"], vec!["resources", "restore", "--json", "srv:39102"], true),
            (vec!["resources", "resume", "--all"], vec!["resources", "resume", "--json", "--all"], true),
            (vec!["resources", "release", "a1b2c3d4"], vec!["resources", "release", "--json", "a1b2c3d4"], true),
            (vec!["resources", "approve", "0badc0de"], vec!["resources", "approve", "--json", "0badc0de"], true),
            (vec!["resources", "leak", "dismiss", "lk42"], vec!["resources", "leak", "--json", "dismiss", "lk42"], true),
            (vec!["resources", "config", "--dry-run", "false"], vec!["resources", "config", "--json", "--dry-run", "false"], true),
            (vec!["resources", "config", "--runaway-stop=false"], vec!["resources", "config", "--json", "--runaway-stop", "false"], true),
            (vec!["resources", "incident", "ra07", "allow"], vec!["resources", "incident", "--json", "ra07", "allow"], true),
            (vec!["resources", "incident", "ra07", "block"], vec!["resources", "incident", "--json", "ra07", "block"], true),
            (vec!["resources", "collect"], vec!["resources", "collect", "--json"], true),
        ] {
            let command = v(&args).unwrap();
            assert_eq!(command.argv, want, "{args:?}");
            assert_eq!(command.mutating, mutating, "{args:?}");
        }
        for args in [
            vec!["resources", "serve"],
            vec!["resources", "acquire", "--kind", "build"],
            vec!["resources", "bypass"],
            vec!["resources", "stop"],
            vec!["resources", "stop", "-x"],
            vec!["resources", "stop", "a", "b"],
            vec!["resources", "stop", "srv 1"],
            vec!["resources", "stop", ":srv"],
            vec!["resources", "resume"],
            vec!["resources", "resume", "--all", "srv:1"],
            vec!["resources", "release", "--all"],
            vec!["resources", "review", "mark", "d8", "maybe"],
            vec!["resources", "review", "mark", "d8"],
            vec!["resources", "review", "x"],
            vec!["resources", "leak", "restart", "lk42"],
            vec!["resources", "config"],
            vec!["resources", "config", "--dry-run", "maybe"],
            vec!["resources", "config", "--dry-run", "false", "--headroom", "2"],
            vec!["resources", "config", "--runaway-stop=maybe"],
            vec!["resources", "config", "--dry-run", "false", "--runaway-stop=false"],
            vec!["resources", "config", "--runaway-stop=true", "x"],
            vec!["resources", "incident"],
            vec!["resources", "incident", "ra07"],
            vec!["resources", "incident", "ra07", "maybe"],
            vec!["resources", "incident", "ra 07", "allow"],
            vec!["resources", "incident", "ra07", "allow", "x"],
        ] {
            assert!(v(&args).is_err(), "{args:?} was accepted");
        }
    }

    #[test]
    fn local_rule_review_is_a_closed_read() {
        assert_eq!(argv(&["checks", "review"]), ["checks", "review", "--json"]);
        assert!(!v(&["checks", "review", "--no-ingest"]).unwrap().mutating);
        assert!(v(&["checks", "review", "other"]).is_err());
        assert!(v(&["checks", "review", "--reason", "no"]).is_err());
        assert!(v(&["checks", "wrong", "ABC234"]).unwrap().mutating);
    }

    #[test]
    fn rule_compilation_batch_is_serialized_but_preview_is_read_only() {
        for (args, mutating) in [
            (vec!["rules", "compile"], false),
            (vec!["rules", "compile", "--progress"], false),
            (vec!["rules", "compile", "--all", "--repo", "/tmp/rules"], true),
            (vec!["rules", "compile", "--all", "--progress", "--repo", "/tmp/rules"], true),
        ] {
            let command = v(&args).unwrap();
            assert_eq!(command.mutating, mutating);
        }
        for args in [
            vec!["rules", "compile", "--force"],
            vec!["rules", "compile", "--all"],
            vec!["rules", "compile", "--all", "true"],
            vec!["rules", "compile", "--repo", "relative"],
        ] {
            assert!(v(&args).is_err());
        }
    }

    #[test]
    fn finops_closed_public_verbs() {
        for (verb, input, mutation) in [
            ("status", None, false),
            ("summary", Some("--query-stdin"), false),
            ("items", Some("--query-stdin"), false),
            ("receipt", Some("--query-stdin"), false),
            ("mutate", Some("--request-stdin"), true),
            ("settings", Some("--request-stdin"), true),
        ] {
            let mut args = vec!["finops".to_string(), verb.to_string()];
            if let Some(flag) = input { args.push(flag.to_string()); }
            assert_eq!(validate(&args).unwrap().mutating, mutation);
            args.push("private title".to_string());
            assert!(validate(&args).is_err());
        }
        for verb in ["worker", "clear", "import", "unknown", "mutate", "summary"] {
            assert!(validate(&["finops".into(), verb.into()]).is_err());
        }
    }

    #[test]
    fn storage_verbs_take_one_named_selection() {
        let id = "20261207T101112Z-0a1b2c3d";
        assert!(!v(&["storage", "status"]).unwrap().mutating);
        for verb in ["restore", "empty"] {
            let named = v(&["storage", verb, id]).unwrap();
            assert!(named.mutating);
            assert_eq!(named.argv, ["storage", verb, "--json", id]);
            assert_eq!(argv(&["storage", verb, "--session", "4acd0c4d772d"]), ["storage", verb, "--json", "--session", "4acd0c4d772d"]);
            assert_eq!(argv(&["storage", verb, "--all"]), ["storage", verb, "--json", "--all"]);
            for bad in [
                vec!["storage", verb],
                vec!["storage", verb, id, id],
                vec!["storage", verb, id, "--all"],
                vec!["storage", verb, "--all", "--session", "4acd0c4d772d"],
                vec!["storage", verb, "--session", "4ACD0C4D772D"],
                vec!["storage", verb, "--session", "4acd0c4d77"],
                vec!["storage", verb, "20261207T101112Z-0A1B2C3D"],
                vec!["storage", verb, "20261207X101112Z-0a1b2c3d"],
                vec!["storage", verb, "../trash"],
                vec!["storage", verb, "--older-than-days", "3"],
            ] {
                assert!(v(&bad).is_err(), "{bad:?} accepted");
            }
        }
    }

    #[test]
    fn storage_actions_bind_exact_selection() {
        let key = "4acd0c4d772d";
        let token = "a".repeat(64);
        let id = "20261207T101112Z-0a1b2c3d";
        for (action, target, wrong) in [("keep", key, id), ("finish", key, id), ("retry", key, id), ("release", key, id), ("empty", id, key), ("restore", id, key)] {
            assert!(v(&["storage", "preview", action, target]).unwrap().mutating);
            assert!(v(&["storage", "apply", action, target, &token]).unwrap().mutating);
            assert!(v(&["storage", "apply", action, wrong, &token]).is_err());
            assert!(v(&["storage", "apply", action, target, "00"]).is_err());
        }
        assert!(v(&["storage", "preview", "unknown", key]).is_err());
        for (flag, upper, invalid) in [("--session-gib", "1048576", "1048577"), ("--free-percent", "100", "101")] {
            assert!(v(&["storage", "config", flag, upper]).is_ok());
            for bad in [invalid, "0", "01", "+1"] {
                assert!(v(&["storage", "config", flag, bad]).is_err());
            }
        }
    }

    #[test]
    fn storage_config_changes_only_allowed_settings() {
        let c = v(&["storage", "config", "--retention-days", "14"]).unwrap();
        assert!(c.mutating);
        assert_eq!(c.argv, ["storage", "config", "--json", "--retention-days", "14"]);
        assert_eq!(argv(&["storage", "config", "--cleanup", "off"]), ["storage", "config", "--json", "--cleanup", "off"]);
        for days in ["1", "7", "365"] {
            assert!(v(&["storage", "config", "--retention-days", days]).is_ok(), "{days}");
        }
        for bad in [
            vec!["storage", "config"],
            vec!["storage", "config", "--retention-days", "0"],
            vec!["storage", "config", "--retention-days", "366"],
            vec!["storage", "config", "--retention-days", "07"],
            vec!["storage", "config", "--retention-days", "-1"],
            vec!["storage", "config", "--cleanup", "maybe"],
            vec!["storage", "config", "--session-tmpdir", "off"],
            vec!["storage", "purge"],
            vec!["storage", "collect", "--provider", "codex", "--session", "s"],
        ] {
            assert!(v(&bad).is_err(), "{bad:?} accepted");
        }
    }

    #[test]
    fn finops_outcome_reads_one_work_item() {
        let id = "work-99170048d1df1c6ac629a26c";
        let command = v(&["finops", "outcome", "--work-item", id]).unwrap();
        assert!(!command.mutating);
        assert_eq!(command.argv, ["finops", "outcome", "--json", "--work-item", id]);
        let long = "w".repeat(129);
        for args in [
            vec!["finops", "outcome"],
            vec!["finops", "outcome", "--work-item"],
            vec!["finops", "outcome", "--work-item", ""],
            vec!["finops", "outcome", "--work-item", "-work"],
            vec!["finops", "outcome", "--work-item", "_work"],
            vec!["finops", "outcome", "--work-item", "work 1"],
            vec!["finops", "outcome", "--work-item", "work/1"],
            vec!["finops", "outcome", "--work-item", &long],
            vec!["finops", "outcome", "--work-item", id, "--work-item", id],
            vec!["finops", "outcome", "--work-item", id, "--query-stdin"],
            vec!["finops", "outcome", "--work-item", id, "private title"],
        ] {
            assert!(v(&args).is_err(), "{args:?}");
        }
    }

    #[test]
    fn timeline_closed_modes_and_bounds() {
        let scope = format!("sref1_{}", "a".repeat(64));
        let activity = format!("a1_{}", "a".repeat(64));
        let evidence = format!("e1_{}", "a".repeat(64));
        for extra in [
            vec![],
            vec!["--query-stdin", "--kind", "tool", "--source", "hook"],
            vec!["--from-end", "--outcome", "stopped"],
            vec![
                "--snapshot",
                "encoded",
                "--activity-id",
                &activity,
                "--bodies",
            ],
            vec!["--snapshot", "encoded", "--evidence-id", &evidence],
            vec!["--snapshot", "encoded", "--raw"],
            vec!["--raw-fresh", "--page", "2", "--bodies"],
            vec!["--check-snapshot", "encoded"],
            vec!["--turns-stdin"],
            vec!["--snapshot", "encoded", "--turns-stdin"],
            vec!["--attention"],
            vec!["--snapshot", "encoded", "--cursor", "other", "--attention"],
            vec!["--from-end"],
            vec!["--from-end", "--attention"],
            vec!["--snapshot", "encoded", "--from-end", "--query-stdin"],
        ] {
            let mut args = vec!["timeline", "--session-ref", &scope];
            args.extend(extra);
            let command = v(&args).unwrap();
            assert!(!command.mutating);
            assert_eq!(command.argv[1], "--json");
        }
        for extra in [
            vec!["--raw"],
            vec!["--raw-fresh", "--snapshot", "encoded"],
            vec!["--raw-fresh", "--kind", "tool"],
            vec!["--raw-fresh", "--page", "25002"],
            vec![
                "--snapshot",
                "encoded",
                "--activity-id",
                &activity,
                "--evidence-id",
                &evidence,
            ],
            vec!["--query", "private-search"],
            vec!["--kind", "success"],
            vec!["--bodies"],
            vec!["--dir", "/tmp/private"],
            vec!["--check-snapshot", "encoded", "--cursor", "other"],
            vec!["--turns-stdin", "--kind", "tool"],
            vec!["--turns-stdin", "--query-stdin"],
            vec!["--turns-stdin", "--bodies"],
            vec!["--turns-stdin", "--raw-fresh"],
            vec!["--turns-stdin", "--attention"],
            vec!["--snapshot", "encoded", "--raw", "--attention"],
            vec!["--attention=true"],
            vec!["--snapshot", "encoded", "--from-end", "--cursor", "other"],
            vec!["--snapshot", "encoded", "--raw", "--from-end"],
            vec!["--raw-fresh", "--from-end"],
            vec!["--turns-stdin", "--from-end"],
            vec![
                "--turns-stdin",
                "--snapshot",
                "encoded",
                "--cursor",
                "other",
            ],
        ] {
            let mut args = vec!["timeline", "--session-ref", &scope];
            args.extend(extra);
            assert!(v(&args).is_err());
        }
        assert!(v(&[
            "timeline",
            "--session-ref",
            &scope,
            "--snapshot",
            &"a".repeat(4097)
        ])
        .is_err());
        assert!(v(&["timeline", "--session-ref", "raw-native-id"]).is_err());
    }

    #[test]
    fn index_reads_take_no_ingest() {
        let scope = format!("sref1_{}", "a".repeat(64));
        for args in [
            vec!["attention"],
            vec!["attention", "--provider", "codex", "--page", "2"],
            vec!["attention", "--session-ref", &scope],
            vec!["attention", "--state", "resolved", "--history", "--history-snapshot", "abc_DEF-123"],
            vec!["attention", "notifications", "--after", "abc_DEF-123"],
            vec!["activity", "--since", "today"],
            vec!["today", "--section", "blocked"],
            vec!["review", "--since", "7d"],
            vec!["checks", "review"],
            vec!["status"],
            vec!["status", "--summary"],
            vec!["trace", "--list"],
            vec!["session", "list", "--state", "needs-you", "--query-stdin"],
            vec!["session", "show", "--session-ref", &scope],
            vec!["timeline", "--session-ref", &scope],
        ] {
            let mut with = args.clone();
            with.push("--no-ingest");
            let command = v(&with).unwrap_or_else(|e| panic!("{with:?} refused: {e}"));
            assert!(!command.mutating, "{with:?}");
            assert_eq!(command.argv.last().map(String::as_str), Some("--no-ingest"), "{with:?}");
            with.push("--no-ingest");
            assert!(v(&with).is_err(), "{with:?} repeats --no-ingest");
        }
        assert_eq!(
            argv(&["trace", "sess-1", "--no-ingest"]),
            ["trace", "--json", "--no-ingest", "sess-1"]
        );
        assert!(matches!(
            v(&["status", "--no-ingest=true"]),
            Err(ArgvError::BadValue { .. })
        ));
        for args in [
            &["doctor", "--no-ingest"][..],
            &["config", "get", "--no-ingest"],
            &["scan", "--no-ingest"],
            &["finops", "status", "--no-ingest"],
            &["session", "goal", "confirm", "--no-ingest"],
            &["session", "recover", "--no-ingest"],
            &["index", "refresh", "--no-ingest"],
        ] {
            assert!(
                matches!(v(args), Err(ArgvError::UnknownFlag { .. })),
                "{args:?}"
            );
        }
    }

    #[test]
    fn timeline_takes_no_ingest_in_every_mode() {
        let scope = format!("sref1_{}", "a".repeat(64));
        let activity = format!("a1_{}", "a".repeat(64));
        let evidence = format!("e1_{}", "a".repeat(64));
        for extra in [
            vec![],
            vec!["--from-end", "--attention", "--query-stdin"],
            vec!["--snapshot", "encoded", "--cursor", "other"],
            vec!["--snapshot", "encoded", "--activity-id", &activity, "--bodies"],
            vec!["--snapshot", "encoded", "--evidence-id", &evidence],
            vec!["--snapshot", "encoded", "--raw"],
            vec!["--raw-fresh", "--page", "2", "--bodies"],
            vec!["--check-snapshot", "encoded"],
            vec!["--turns-stdin"],
            vec!["--query-stdin"],
        ] {
            let mut args = vec!["timeline", "--session-ref", &scope, "--no-ingest"];
            args.extend(extra);
            let command = v(&args).unwrap_or_else(|e| panic!("{args:?} refused: {e}"));
            assert!(!command.mutating);
            assert!(command.argv.iter().any(|a| a == "--no-ingest"));
        }
        for extra in [
            vec!["--raw"],
            vec!["--raw-fresh", "--snapshot", "encoded"],
            vec!["--turns-stdin", "--from-end"],
            vec!["--check-snapshot", "encoded", "--cursor", "other"],
        ] {
            let mut args = vec!["timeline", "--session-ref", &scope, "--no-ingest"];
            args.extend(extra);
            assert!(v(&args).is_err(), "{args:?} unexpectedly accepted");
        }
    }

    #[test]
    fn search_is_not_a_desktop_command() {
        assert!(v(&["search", "--query-stdin"]).is_err());
    }

    #[test]
    fn history_documents_are_bounded_json_objects() {
        let scope = format!("sref1_{}", "a".repeat(64));
        let search = v(&["timeline", "--session-ref", &scope, "--query-stdin"]).unwrap();
        let largest = format!("{{\"text\":\"{}\"}}", "a".repeat(QUERY_DOCUMENT_CAP - 11));
        assert_eq!(largest.len(), QUERY_DOCUMENT_CAP);
        for good in ["{}", r#"{"text":"/repo/","limit":25}"#, largest.as_str()] {
            assert!(validate_input(&search, Some(good)).is_ok(), "{good:?}");
        }
        let oversized = format!("{{\"text\":\"{}\"}}", "a".repeat(QUERY_DOCUMENT_CAP - 10));
        for bad in [None, Some(""), Some("[]"), Some("null"), Some("{} {}"), Some(oversized.as_str())] {
            assert!(validate_input(&search, bad).is_err(), "{bad:?}");
        }
        // A command that reads nothing on stdin is not this check's business.
        assert!(validate_input(&v(&["status"]).unwrap(), None).is_ok());
    }

    #[test]
    fn timeline_history_document_takes_no_list_options() {
        let scope = format!("sref1_{}", "a".repeat(64));
        let history = r#"{"text":"loader","verdicts":["block"]}"#;
        let legacy = r#"{"query":"loader"}"#;
        for extra in [vec!["--query-stdin"], vec!["--query-stdin", "--no-ingest"]] {
            let mut args = vec!["timeline", "--session-ref", &scope];
            args.extend(extra);
            let command = v(&args).unwrap();
            assert!(validate_input(&command, Some(history)).is_ok(), "{args:?}");
            assert!(validate_input(&command, Some(legacy)).is_ok(), "{args:?}");
            assert!(validate_input(&command, None).is_err(), "{args:?} without a document");
        }
        for extra in [
            vec!["--from-end", "--query-stdin"],
            vec!["--snapshot", "encoded", "--query-stdin"],
            vec!["--snapshot", "encoded", "--from-end", "--query-stdin"],
            vec!["--snapshot", "encoded", "--cursor", "other", "--query-stdin"],
            vec!["--attention", "--query-stdin"],
            vec!["--query-stdin", "--kind", "tool"],
            vec!["--query-stdin", "--verdict", "block"],
            vec!["--query-stdin", "--result", "failed"],
            vec!["--query-stdin", "--evidence-state", "partial"],
            vec!["--query-stdin", "--source", "hook"],
        ] {
            let mut args = vec!["timeline", "--session-ref", &scope];
            args.extend(extra);
            let command = v(&args).unwrap_or_else(|e| panic!("{args:?} refused: {e}"));
            assert!(validate_input(&command, Some(history)).is_err(), "{args:?} took a history document");
            assert!(validate_input(&command, Some(legacy)).is_ok(), "{args:?} refused the search box's query");
        }
        let raw = v(&["timeline", "--session-ref", &scope, "--snapshot", "encoded", "--raw"]).unwrap();
        assert!(validate_input(&raw, None).is_ok());
    }

    #[test]
    fn index_refresh_is_a_closed_read_only_command() {
        let command = v(&["index", "refresh"]).unwrap();
        assert_eq!(command.argv, ["index", "refresh", "--json"]);
        assert!(!command.mutating);
        for args in [
            &["index"][..],
            &["index", "rebuild"],
            &["index", "refresh", "extra"],
            &["index", "refresh", "--force"],
            &["index", "refresh", "--json"],
        ] {
            assert!(v(args).is_err(), "{args:?} unexpectedly accepted");
        }
    }

    #[test]
    fn rule_mode_accepts_only_supported_settings() {
        let command = v(&[
            "rules",
            "mode",
            "plan",
            "reminder",
            "--repo",
            "/r",
            "--when",
            "first-change",
        ])
        .unwrap();
        assert!(command.mutating);
        assert_eq!(
            command.argv,
            [
                "rules",
                "mode",
                "--json",
                "--repo",
                "/r",
                "--when",
                "first-change",
                "plan",
                "reminder"
            ]
        );
        for args in [
            vec!["id", "--suggested"],
            vec![
                "id",
                "enforcement",
                "--changes-only",
                "--command",
                "git push",
                "--command",
                "git add",
            ],
        ] {
            assert!(v(&[&["rules", "mode", "--repo", "/r"][..], &args].concat()).is_ok());
        }
        for args in [
            vec!["id", "reminder"],
            vec!["id", "--suggested", "--changes-only"],
            vec!["id", "enforcement", "--when", "every-prompt"],
            vec!["id", "enforcement", "--command", "git | cat"],
        ] {
            assert!(v(&[&["rules", "mode", "--repo", "/r"][..], &args].concat()).is_err());
        }
    }

    #[test]
    fn rule_scope_takes_its_parts_and_only_saving_changes_state() {
        let digest = "a".repeat(64);
        let base = ["rules", "scope", "--repo", "/r", "--expected-text-hash", digest.as_str(), "plan"];
        let with = |extra: &[&str]| v(&[&base[..], extra].concat());
        let about = ["--about", "change src/**,docs/*.md", "--about", "command git push"];
        assert!(with(&about).unwrap().mutating);
        assert!(!with(&[&about[..], &["--preview"]].concat()).unwrap().mutating);
        for bad in [
            &[][..],
            &["--about", "touch src/**"],
            &["--about", ""],
            &["--about", "change a\nb"],
            &["--preview"],
            &["--about", "change", "extra"],
            &["--about", "change", "--accept", "repo:plan=1"],
        ] {
            assert!(with(bad).is_err(), "{bad:?}");
        }
        assert!(with(&["--about", "read"].repeat(17)).is_err());
        assert!(v(&["rules", "scope", "--repo", "/r", "plan", "--about", "read"]).is_err());
    }

    fn v(args: &[&str]) -> Result<Command, ArgvError> {
        validate(&args.iter().map(|s| s.to_string()).collect::<Vec<_>>())
    }

    fn argv(args: &[&str]) -> Vec<String> {
        v(args)
            .unwrap_or_else(|e| panic!("{args:?} refused: {e}"))
            .argv
    }

    /// A flag kind's stable name, and the closed set of values it allows when
    /// it has one. Exhaustive, so a new kind must decide what the UI's test
    /// harness may know about it.
    fn kind_of(value: Value) -> (&'static str, Option<&'static [&'static str]>) {
        match value {
            Value::Switch => ("switch", None),
            Value::Provider => ("provider", Some(PROVIDERS)),
            Value::Since => ("since", None),
            Value::AbsPath => ("abs_path", None),
            Value::SessionId => ("session_id", None),
            Value::ModelId => ("model_id", None),
            Value::SessionRef => ("session_ref", None),
            Value::Digest => ("digest", None),
            Value::GoalRevision => ("goal_revision", None),
            Value::Page => ("page", None),
            Value::AsOf => ("as_of", None),
            Value::Section => ("section", Some(SECTIONS)),
            Value::TraceSource => ("trace_source", Some(TRACE_SOURCES)),
            Value::SessionState => ("session_state", Some(SESSION_STATES)),
            Value::ActivitySince => ("activity_since", Some(&["today", "7d"])),
            Value::Cursor => ("cursor", None),
            Value::TimelineOpaque => ("timeline_opaque", None),
            Value::TimelineID(_) => ("timeline_id", None),
            Value::TimelinePage => ("timeline_page", None),
            Value::WorkItemId => ("work_item_id", None),
            Value::Text => ("text", None),
            Value::StorageKey => ("storage_key", None),
            Value::RetentionDays => ("retention_days", None),
            Value::StorageGiB => ("storage_gib", None),
            Value::FreePercent => ("free_percent", None),
            Value::CommandPrefix => ("command_prefix", None),
            Value::RuleAbout => ("rule_about", None),
            Value::OneOf(choices) => ("one_of", Some(choices)),
        }
    }

    const CONTRACT: &str = concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/../src/testing/cli-allow-list.json"
    );

    fn contract() -> String {
        let commands: Vec<_> = SPECS
            .iter()
            .map(|s| {
                let flags: Vec<_> = s
                    .flags
                    .iter()
                    .map(|f| {
                        let (kind, choices) = kind_of(f.value);
                        match choices {
                            Some(c) => {
                                serde_json::json!({ "name": f.name, "kind": kind, "choices": c })
                            }
                            None => serde_json::json!({ "name": f.name, "kind": kind }),
                        }
                    })
                    .collect();
                serde_json::json!({ "path": s.path, "flags": flags, "required": s.required })
            })
            .collect();
        let doc = serde_json::json!({
            "about": "Generated from desktop/src-tauri/src/argv.rs SPECS; the UI test harness refuses argv this does not allow. Regenerate: cd desktop/src-tauri && OPENBOX_UPDATE_GOLDENS=1 cargo test allow_list_contract",
            "commands": commands,
        });
        serde_json::to_string_pretty(&doc).unwrap() + "\n"
    }

    #[test]
    fn allow_list_contract_for_the_ui_harness_matches_specs() {
        let want = contract();
        if std::env::var("OPENBOX_UPDATE_GOLDENS").as_deref() == Ok("1") {
            std::fs::write(CONTRACT, &want).unwrap();
        }
        let got = std::fs::read_to_string(CONTRACT).unwrap_or_default();
        assert!(
            got == want,
            "{CONTRACT} is out of date with SPECS; regenerate it: \
             cd desktop/src-tauri && OPENBOX_UPDATE_GOLDENS=1 cargo test allow_list_contract"
        );
    }

    #[test]
    fn vault_verbs_take_only_their_ids_and_never_a_secret_in_argv() {
        let ok = |args: &[&str]| v(args).unwrap();
        assert!(!ok(&["vault", "status"]).mutating);
        assert!(!ok(&["vault", "templates"]).mutating);
        let answer = ok(&["vault", "answer", "3c4d5e6f7a8b", "--approve"]);
        assert!(answer.mutating);
        assert_eq!(answer.argv, ["vault", "answer", "--json", "--approve", "3c4d5e6f7a8b"]);
        assert!(ok(&["vault", "answer", "3c4d5e6f7a8b", "--deny"]).mutating);
        assert_eq!(ok(&["vault", "account", "save"]).argv, ["vault", "account", "save", "--json"]);
        assert!(ok(&["vault", "account", "remove", "github-openbox"]).mutating);
        assert!(ok(&["vault", "revoke", "g0a1b2c3d4e5f"]).mutating);
        for bad in [
            &["vault", "answer", "3c4d5e6f7a8b"][..],
            &["vault", "answer", "3c4d5e6f7a8b", "--approve", "--deny"],
            &["vault", "answer", "not-an-id", "--approve"],
            &["vault", "answer", "3C4D5E6F7A8B", "--approve"],
            &["vault", "account", "save", "sk-live-secret"],
            &["vault", "account", "remove", "Has Spaces"],
            &["vault", "account", "remove", "-dash-first"],
            &["vault", "revoke", "3c4d5e6f7a8b"],
            &["vault", "revoke", "--all"],
            &["vault", "run", "openai"],
            &["vault", "reveal", "openai"],
            &["vault", "list"],
            &["vault", "status", "--for", "5"],
        ] {
            assert!(v(bad).is_err(), "{bad:?} passed");
        }
    }

    #[test]
    fn vault_account_save_reads_one_account_and_its_secret() {
        let save = v(&["vault", "account", "save"]).unwrap();
        let good = r#"{"account":{"name":"openai","kind":"apikey"},"material":{"key":"sk-synthetic"}}"#;
        assert!(validate_input(&save, Some(good)).is_ok());
        for bad in [
            None,
            Some("[]"),
            Some("not json"),
            Some(r#"{"account":{"name":"openai"}}"#),
            Some(r#"{"account":{"name":"openai"},"material":{}}"#),
            Some(r#"{"account":{"name":"openai"},"material":{"key":7}}"#),
            Some(r#"{"account":{"name":"openai"},"material":{"key":"k"},"extra":1}"#),
        ] {
            assert!(validate_input(&save, bad).is_err(), "{bad:?} passed");
        }
        let huge = format!(r#"{{"account":{{}},"material":{{"key":"{}"}}}}"#, "a".repeat(VAULT_ACCOUNT_CAP));
        assert!(validate_input(&save, Some(&huge)).is_err());
        let status = v(&["vault", "status"]).unwrap();
        assert!(validate_input(&status, None).is_ok());
        assert!(validate_input(&status, Some("{}")).is_err());
    }

    #[test]
    fn unknown_verbs_are_rejected() {
        assert_eq!(v(&[]), Err(ArgvError::Empty));
        assert!(matches!(
            v(&["hook", "claude-code"]),
            Err(ArgvError::UnknownVerb(_))
        ));
        assert!(matches!(v(&["gateway"]), Err(ArgvError::UnknownVerb(_))));
        assert!(matches!(
            v(&["config", "edit"]),
            Err(ArgvError::UnknownVerb(_))
        ));
        assert!(matches!(
            v(&["safety", "mal-index", "import", "/tmp/x"]),
            Err(ArgvError::UnknownVerb(_))
        ));
    }

    #[test]
    fn admin_apply_is_never_accepted() {
        assert!(matches!(
            v(&["admin-apply", "--plan", "/tmp/p.json"]),
            Err(ArgvError::UnknownVerb(_))
        ));
    }

    #[test]
    fn workspace_list_requires_a_known_view_and_provider() {
        for view in ["chats", "unconfirmed", "background", "all"] {
            for provider in PROVIDERS {
                let cmd = v(&["session", "list", "--workspace-view", view,
                    "--workspace-agent", provider, "--no-ingest"]).unwrap();
                assert!(!cmd.mutating);
            }
        }
        assert!(v(&["session", "list", "--workspace-agent", "codex"]).is_err());
        assert!(v(&["session", "list", "--workspace-view", "unknown"]).is_err());
        assert!(v(&["session", "list", "--workspace-view", "all", "--workspace-agent", "other"]).is_err());
    }

    #[test]
    fn session_publish_is_rejected() {
        assert!(matches!(
            v(&["session", "publish"]),
            Err(ArgvError::UnknownVerb(_))
        ));
        assert!(matches!(
            v(&["session", "retract"]),
            Err(ArgvError::UnknownVerb(_))
        ));
    }

    #[test]
    fn json_lands_after_the_verb_path() {
        assert_eq!(
            argv(&[
                "safety",
                "report",
                "S-1",
                "false-alarm",
                "it was a test file"
            ]),
            [
                "safety",
                "report",
                "--json",
                "S-1",
                "false-alarm",
                "it was a test file"
            ]
        );
        assert_eq!(
            argv(&[
                "session",
                "goal",
                "set",
                "fix the login bug",
                "--session",
                "abc-1"
            ]),
            [
                "session",
                "goal",
                "set",
                "--json",
                "--session",
                "abc-1",
                "fix the login bug"
            ]
        );
        assert_eq!(argv(&["status"]), ["status", "--json"]);
        assert_eq!(argv(&["relay", "enable"]), ["relay", "enable", "--json"]);
        assert_eq!(argv(&["relay", "disable"]), ["relay", "disable", "--json"]);
        assert_eq!(
            argv(&["analytics", "enable"]),
            ["analytics", "enable", "--json"]
        );
        assert_eq!(
            argv(&["analytics", "disable"]),
            ["analytics", "disable", "--json"]
        );
        assert_eq!(
            argv(&["init", "--provider=codex", "--standalone"]),
            ["init", "--json", "--provider", "codex", "--standalone"]
        );
    }

    #[test]
    fn startup_migration_is_a_closed_mutating_command() {
        let cmd = v(&["lms", "migrate"]).unwrap();
        assert_eq!(cmd.argv, ["lms", "migrate", "--json"]);
        assert!(cmd.mutating);
        assert!(v(&["lms", "migrate", "extra"]).is_err());
        assert!(v(&["lms", "migrate", "--force"]).is_err());
        assert!(v(&["lms", "extract"]).is_err());
    }

    #[test]
    fn agent_sign_in_is_a_closed_cancellable_read() {
        for p in ["claude-code", "codex", "muse"] {
            let cmd = v(&["lms", "login", "--provider", p]).unwrap();
            assert_eq!(cmd.argv, ["lms", "login", "--json", "--provider", p]);
            assert!(!cmd.mutating);
            assert!(cancellable(&cmd) && holds_stdin(&cmd));
        }
        assert!(v(&["lms", "login"]).is_err(), "--provider is required");
        assert!(v(&["lms", "login", "--provider", "cursor"]).is_err());
        assert!(v(&["lms", "login", "--provider", "codex", "--console"]).is_err());
        assert!(v(&["lms", "login", "--provider", "codex", "extra"]).is_err());
        let compile = v(&["rules", "compile"]).unwrap();
        assert!(cancellable(&compile) && !holds_stdin(&compile));
        let status = v(&["lms", "status"]).unwrap();
        assert!(!cancellable(&status) && !holds_stdin(&status));
    }

    #[test]
    fn organization_sign_in_is_cancellable_but_takes_its_answers_on_stdin() {
        let auth = v(&["auth"]).unwrap();
        assert!(cancellable(&auth) && !holds_stdin(&auth));
        let relink = v(&["auth", "--login"]).unwrap();
        assert!(!cancellable(&relink));
    }

    #[test]
    fn session_protection_mutations_have_closed_argv() {
        for verb in ["set", "remove"] {
            let cmd = v(&["session", "protection", verb]).unwrap();
            assert!(cmd.mutating);
            assert_eq!(cmd.argv, ["session", "protection", verb, "--json"]);
            assert!(v(&["session", "protection", verb, "--session", "s"]).is_err());
            assert!(v(&["session", "protection", verb, "unexpected"]).is_err());
        }
        assert!(v(&["session", "protection", "approve"]).is_err());
    }

    #[test]
    fn evidence_verbs_use_closed_argv_and_distinguish_writes() {
        for verb in ["list", "show", "preserve", "delete"] {
            let cmd = v(&["evidence", verb]).unwrap();
            assert_eq!(cmd.argv, ["evidence", verb, "--json"]);
            assert_eq!(cmd.mutating, verb == "preserve" || verb == "delete");
            assert!(v(&["evidence", verb, "/tmp/arbitrary"]).is_err());
            assert!(v(&["evidence", verb, "--path", "/tmp/arbitrary"]).is_err());
        }
    }

    #[test]
    fn json_from_the_ui_is_refused() {
        assert!(matches!(
            v(&["status", "--json"]),
            Err(ArgvError::UnknownFlag { .. })
        ));
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn desktop_clean_uninstall_accepts_the_explicit_home_purge() {
        assert_eq!(
            argv(&["uninstall", "--purge-home"]),
            ["uninstall", "--json", "--purge-home"]
        );
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn desktop_clean_uninstall_keeps_every_other_option_closed() {
        for args in [
            &["uninstall", "--yes"][..],
            &["uninstall", "--desktop"],
            &["uninstall", "--keep-trace"],
            &["uninstall", "--standalone"],
            &["uninstall", "--provider", "codex"],
        ] {
            assert!(
                matches!(v(args), Err(ArgvError::UnknownFlag { .. })),
                "{args:?}"
            );
        }
        assert!(matches!(
            v(&["uninstall", "unexpected"]),
            Err(ArgvError::Positionals { .. })
        ));
    }

    #[cfg(not(target_os = "macos"))]
    #[test]
    fn the_webview_cannot_uninstall_the_running_application() {
        for args in [&["uninstall"][..], &["uninstall", "--purge-home"], &["uninstall", "--desktop"]] {
            assert!(matches!(v(args), Err(ArgvError::UnknownVerb(_))));
        }
    }

    #[test]
    fn scan_command_is_read_only_and_closed() {
        let command = v(&["scan"]).unwrap();
        assert_eq!(command.argv, ["scan", "--json"]);
        assert!(!command.mutating);
        assert_eq!(
            v(&["scan", "--with-checker"]).unwrap().argv,
            ["scan", "--json", "--with-checker"]
        );

        for args in [["scan", "/tmp/x"], ["scan", "status"]] {
            assert!(
                matches!(v(&args), Err(ArgvError::Positionals { .. })),
                "{args:?}"
            );
        }
        for args in [
            &["scan", "--provider", "codex"][..],
            &["scan", "--path=/tmp/x"],
            &["scan", "--checkpoint", "example"],
            &["scan", "--fix"],
            &["scan", "--rules", "/tmp/rules"],
            &["scan", "--json"],
            &["scan", "--", "/tmp/x"],
        ] {
            assert!(
                matches!(v(args), Err(ArgvError::UnknownFlag { .. })),
                "{args:?}"
            );
        }
    }

    #[test]
    fn flags_and_values_are_checked() {
        assert!(matches!(v(&["init"]), Err(ArgvError::MissingFlag { .. })));
        assert!(matches!(
            v(&["init", "--provider", "vim"]),
            Err(ArgvError::BadValue { .. })
        ));
        assert!(matches!(
            v(&["init", "--provider"]),
            Err(ArgvError::MissingValue { .. })
        ));
        assert!(matches!(
            v(&["init", "--provider", "codex", "--provider", "muse"]),
            Err(ArgvError::RepeatedFlag { .. })
        ));
        assert!(matches!(
            v(&["auth", "--login=yes"]),
            Err(ArgvError::BadValue { .. })
        ));
        assert!(matches!(
            v(&["auth", "--repin"]),
            Err(ArgvError::UnknownFlag { .. })
        ));
        assert!(v(&["uninstall", "--yes"]).is_err());
        assert!(matches!(
            v(&["review", "--since", "7w"]),
            Err(ArgvError::BadValue { .. })
        ));
        assert_eq!(
            argv(&["review", "--since", "30d"]),
            ["review", "--json", "--since", "30d"]
        );
        assert!(matches!(
            v(&["admin-finalize", "--plan", "relative/plan.json"]),
            Err(ArgvError::BadValue { .. })
        ));
        assert!(matches!(
            v(&["session", "show", "--session", "a b"]),
            Err(ArgvError::BadValue { .. })
        ));
    }

    /// A value whose last character takes more than one byte is refused,
    /// not split inside that character.
    #[test]
    fn since_ending_in_a_multibyte_char_is_refused() {
        for since in ["30é", "é", "7dé", "1日", "24h🙂"] {
            assert!(
                matches!(
                    v(&["review", "--since", since]),
                    Err(ArgvError::BadValue { .. })
                ),
                "{since:?} should be refused"
            );
        }
        for since in ["1d", "30d", "24h", "9999h"] {
            assert!(
                v(&["review", "--since", since]).is_ok(),
                "{since:?} should be accepted"
            );
        }
        for since in ["", "d", "h", "10000d", "7w", "-1d", "1D", "٣d"] {
            assert!(
                matches!(
                    v(&["review", "--since", since]),
                    Err(ArgvError::BadValue { .. }) | Err(ArgvError::MissingValue { .. })
                ),
                "{since:?} should be refused"
            );
        }
    }

    #[test]
    fn restore_takes_one_snapshot_id_two_switches_and_the_digest_of_what_was_shown() {
        assert_eq!(
            argv(&["restore", "a1b2c3d4e5f6", "--overwrite-changed"]),
            ["restore", "--json", "--overwrite-changed", "a1b2c3d4e5f6"]
        );
        assert_eq!(
            argv(&["restore", "--dry-run", "a1b2c3d4e5f6"]),
            ["restore", "--json", "--dry-run", "a1b2c3d4e5f6"]
        );
        // An id is lowercase hex of 4 to 64 characters: not a path, not a flag.
        for bad in ["", "abc", "ABCDEF12", "../../etc", "a1b2c3d4e5f6/..", &"a".repeat(65)] {
            assert!(
                matches!(v(&["restore", bad]), Err(ArgvError::Positionals { .. })),
                "{bad:?} accepted"
            );
        }
        assert!(matches!(v(&["restore"]), Err(ArgvError::Positionals { .. })));
        assert!(matches!(
            v(&["restore", "a1b2c3d4e5f6", "b1b2c3d4e5f6"]),
            Err(ArgvError::Positionals { .. })
        ));
        // A dry run overwrites nothing, and the list and --json are not the UI's to choose.
        assert!(matches!(
            v(&["restore", "--dry-run", "--overwrite-changed", "a1b2c3d4e5f6"]),
            Err(ArgvError::Positionals { .. })
        ));
        assert!(v(&["restore", "--list", "a1b2c3d4e5f6"]).is_err());
        assert!(v(&["restore", "--json", "a1b2c3d4e5f6"]).is_err());
        // An overwrite carries the digest of the changed files the developer saw: 64 lowercase hex.
        let digest = "ab".repeat(32);
        assert_eq!(
            argv(&["restore", "a1b2c3d4e5f6", "--overwrite-changed", "--conflicts-digest", &digest]),
            ["restore", "--json", "--overwrite-changed", "--conflicts-digest", &digest, "a1b2c3d4e5f6"]
        );
        for bad in ["", "abc", &"AB".repeat(32), &"a".repeat(63), &"a".repeat(65), &"g".repeat(64)] {
            assert!(
                matches!(
                    v(&["restore", "a1b2c3d4e5f6", "--overwrite-changed", "--conflicts-digest", bad]),
                    Err(ArgvError::BadValue { .. }) | Err(ArgvError::MissingValue { .. })
                ),
                "{bad:?} accepted"
            );
        }
        // Without the overwrite, or in a dry run, there is nothing for it to limit.
        assert!(matches!(
            v(&["restore", "a1b2c3d4e5f6", "--conflicts-digest", &digest]),
            Err(ArgvError::Positionals { .. })
        ));
        assert!(matches!(
            v(&["restore", "--dry-run", "--overwrite-changed", "--conflicts-digest", &digest, "a1b2c3d4e5f6"]),
            Err(ArgvError::Positionals { .. })
        ));
    }

    #[test]
    fn positionals_are_checked() {
        assert!(matches!(
            v(&["status", "extra"]),
            Err(ArgvError::Positionals { .. })
        ));
        assert!(matches!(
            v(&["safety", "preset", "paranoid"]),
            Err(ArgvError::Positionals { .. })
        ));
        assert!(matches!(
            v(&["safety", "set", "secrets", "loud"]),
            Err(ArgvError::Positionals { .. })
        ));
        assert!(matches!(
            v(&["safety", "report", "S-1", "maybe", "why"]),
            Err(ArgvError::Positionals { .. })
        ));
        assert!(matches!(
            v(&["session", "goal", "set"]),
            Err(ArgvError::Positionals { .. })
        ));
        assert!(matches!(
            v(&["session", "goal", "set", "  "]),
            Err(ArgvError::Positionals { .. })
        ));
        assert!(matches!(
            v(&["session", "constraint", "remove", "7"]),
            Err(ArgvError::Positionals { .. })
        ));
        // A text that starts with a dash would be read as a flag by the CLI.
        assert!(matches!(
            v(&["session", "goal", "set", "-rf"]),
            Err(ArgvError::UnknownFlag { .. })
        ));
    }

    #[test]
    fn ack_takes_ids_kind_and_reason() {
        assert_eq!(
            argv(&[
                "session",
                "ack",
                "C-1",
                "C-2",
                "exception",
                "approved by lead"
            ]),
            [
                "session",
                "ack",
                "--json",
                "C-1",
                "C-2",
                "exception",
                "approved by lead"
            ]
        );
        assert!(matches!(
            v(&["session", "ack", "exception", "why"]),
            Err(ArgvError::Positionals { .. })
        ));
        assert!(matches!(
            v(&["session", "ack", "C-1", "wrong"]),
            Err(ArgvError::Positionals { .. })
        ));
        assert!(matches!(
            v(&["session", "ack", "C-1", "because"]),
            Err(ArgvError::Positionals { .. })
        ));
    }

    #[test]
    fn git_hooks_require_an_explicit_repository() {
        for verb in ["status", "install"] {
            let command = v(&["git-hooks", verb, "--repo", "/Users/dev/repo with spaces"]).unwrap();
            assert_eq!(command.mutating, verb == "install");
            assert_eq!(command.argv, ["git-hooks", verb, "--json", "--repo", "/Users/dev/repo with spaces"]);
            assert!(v(&["git-hooks", verb, "--repo", "/repo", "--provider", "codex"]).is_ok());
            assert!(v(&["git-hooks", verb, "--repo", "/repo", "--provider", "unknown"]).is_err());
            assert!(v(&["git-hooks", verb]).is_err());
            assert!(v(&["git-hooks", verb, "--repo", "relative"]).is_err());
            assert!(v(&["git-hooks", verb, "--repo", "/repo", "extra"]).is_err());
            assert!(v(&["git-hooks", verb, "--repo", "/repo", "--force"]).is_err());
        }
        assert!(v(&["git-hooks", "remove", "--repo", "/repo"]).is_err());
    }

    #[test]
    fn rules_show_needs_one_source() {
        assert_eq!(
            argv(&["rules", "show", "--provider", "codex"]),
            ["rules", "show", "--json", "--provider", "codex"]
        );
        assert_eq!(
            argv(&["rules", "show", "--local", "--repo", "/Users/x/repo"]),
            [
                "rules",
                "show",
                "--json",
                "--local",
                "--repo",
                "/Users/x/repo"
            ]
        );
        assert_eq!(
            argv(&[
                "rules",
                "show",
                "--provider",
                "codex",
                "--repo",
                "/Users/x/repo"
            ]),
            [
                "rules",
                "show",
                "--json",
                "--provider",
                "codex",
                "--repo",
                "/Users/x/repo"
            ]
        );
        assert!(matches!(
            v(&["rules", "show"]),
            Err(ArgvError::Positionals { .. })
        ));
        assert!(matches!(
            v(&["rules", "show", "--local", "--provider", "codex"]),
            Err(ArgvError::Positionals { .. })
        ));
    }

    #[test]
    fn trace_takes_list_or_one_id() {
        assert_eq!(argv(&["trace", "--list"]), ["trace", "--json", "--list"]);
        assert_eq!(
            argv(&["trace", "sess-1", "--lms", "--bodies"]),
            ["trace", "--json", "--lms", "--bodies", "sess-1"]
        );
        assert!(matches!(v(&["trace"]), Err(ArgvError::Positionals { .. })));
        assert!(matches!(
            v(&["trace", "--list", "sess-1"]),
            Err(ArgvError::Positionals { .. })
        ));
        assert!(matches!(
            v(&["trace", "--against-core"]),
            Err(ArgvError::UnknownFlag { .. })
        ));
    }

    #[test]
    fn rule_editing_and_answers_are_allowed() {
        assert_eq!(argv(&["rules", "compile"]), ["rules", "compile", "--json"]);
        assert_eq!(
            argv(&["rules", "set", "--personal", "--dry-run"]),
            ["rules", "set", "--json", "--personal", "--dry-run"]
        );
        assert_eq!(
            argv(&["rules", "compile", "--repo", "/r"]),
            ["rules", "compile", "--json", "--repo", "/r"]
        );
        assert_eq!(
            argv(&["rules", "set", "--repo", "/r", "--dry-run"]),
            ["rules", "set", "--json", "--repo", "/r", "--dry-run"]
        );
        assert!(v(&["rules", "set", "--repo", "relative"]).is_err());
        assert!(matches!(
            v(&["rules", "compile", "--org", "u1"]),
            Err(ArgvError::UnknownFlag { .. })
        ));
        assert_eq!(
            argv(&["session", "answer", "--session", "s1", "Q-2", "continue"]),
            [
                "session",
                "answer",
                "--json",
                "--session",
                "s1",
                "Q-2",
                "continue"
            ]
        );
        assert!(matches!(
            v(&["session", "answer", "Q-2", "maybe"]),
            Err(ArgvError::Positionals { .. })
        ));
        assert!(matches!(
            v(&["session", "answer", "2", "stop"]),
            Err(ArgvError::Positionals { .. })
        ));
        assert!(v(&["session", "answer", "Q-1", "stop"]).unwrap().mutating);
        assert!(v(&["rules", "set"]).unwrap().mutating);
        assert_eq!(
            argv(&["rules", "arm", "no-backend", "--repo", "/r", "--personal"]),
            ["rules", "arm", "--json", "--repo", "/r", "--personal", "no-backend"]
        );
        assert!(v(&["rules", "arm", "--repo", "/r", "no-backend"]).unwrap().mutating);
        assert!(v(&["rules", "arm", "no-backend"]).is_err());
        assert!(v(&["rules", "arm", "--repo", "/r"]).is_err());
        assert!(v(&["rules", "arm", "--repo", "/r", "a", "b"]).is_err());
        assert_eq!(
            argv(&["rules", "confirm-real", "--repo", "/r", "no-backend", "inv-1"]),
            ["rules", "confirm-real", "--json", "--repo", "/r", "no-backend", "inv-1"]
        );
        assert!(v(&["rules", "confirm-real", "--repo", "/r", "no-backend", "inv-1"]).unwrap().mutating);
        assert!(v(&["rules", "confirm-real", "--repo", "/r", "no-backend"]).is_err());
        assert!(v(&["rules", "confirm-real", "--repo", "/r", "no backend", "inv-1"]).is_err());
        assert!(!v(&["rules", "compile"]).unwrap().mutating);
    }

    #[test]
    fn paging_flags_are_accepted() {
        let as_of = "2026-11-11T09:30:00Z";
        assert_eq!(
            argv(&["session", "list", "--page", "2", "--as-of", as_of]),
            ["session", "list", "--json", "--page", "2", "--as-of", as_of]
        );
        assert_eq!(
            argv(&["session", "list", "--all"]),
            ["session", "list", "--json", "--all"]
        );
        assert_eq!(
            argv(&[
                "trace",
                "sess-1",
                "--page",
                "100000",
                "--as-of",
                as_of,
                "--source",
                "inference"
            ]),
            [
                "trace",
                "--json",
                "--page",
                "100000",
                "--as-of",
                as_of,
                "--source",
                "inference",
                "sess-1"
            ]
        );
        for source in ["hook", "model", "inference", "other"] {
            assert!(v(&["trace", "s1", "--source", source]).is_ok(), "{source}");
        }
        assert_eq!(
            argv(&["review", "--since", "7d", "--page", "3", "--as-of", as_of]),
            ["review", "--json", "--since", "7d", "--page", "3", "--as-of", as_of]
        );
        for section in ["blocked", "allowed"] {
            assert_eq!(
                argv(&[
                    "today",
                    "--section",
                    section,
                    "--page",
                    "10",
                    "--as-of",
                    as_of
                ]),
                [
                    "today",
                    "--json",
                    "--section",
                    section,
                    "--page",
                    "10",
                    "--as-of",
                    as_of
                ]
            );
        }
    }

    #[test]
    fn bad_paging_values_are_refused() {
        let bad = |args: &[&str]| {
            assert!(
                matches!(v(args), Err(ArgvError::BadValue { .. })),
                "{args:?} should be refused with BadValue, got {:?}",
                v(args)
            )
        };
        for page in [
            "0",
            "-1",
            "01",
            "+1",
            "100001",
            "",
            "1.5",
            "x",
            "99999999999999999999",
        ] {
            bad(&["session", "list", "--page", page]);
        }
        for as_of in [
            "2026-11-11",
            "2026-11-11T09:30:00",
            "2026-11-11T09:30:00+07:00",
            "2026-11-11T09:30:00.5Z",
            "2026-11-11 09:30:00Z",
            "2026-1a-11T09:30:00Z",
            "2026-11-11t09:30:00Z",
            "2026-11-11T09:30:00z",
            "",
        ] {
            bad(&["today", "--as-of", as_of]);
        }
        bad(&["today", "--section", "watched"]);
        bad(&["trace", "s1", "--source", "lms"]);
        bad(&["session", "list", "--all=yes"]);
        assert!(matches!(
            v(&["today", "--all"]),
            Err(ArgvError::UnknownFlag { .. })
        ));
        assert!(matches!(
            v(&["review", "--section", "blocked"]),
            Err(ArgvError::UnknownFlag { .. })
        ));
        assert!(matches!(
            v(&["session", "list", "--source", "hook"]),
            Err(ArgvError::UnknownFlag { .. })
        ));
    }

    #[test]
    fn useful_block_reports_are_mutating_and_require_a_reason() {
        let report = v(&[
            "safety",
            "report",
            "S-1",
            "useful-block",
            "prevented a deploy",
        ])
        .unwrap();
        assert!(report.mutating);
        assert_eq!(
            report.argv,
            [
                "safety",
                "report",
                "--json",
                "S-1",
                "useful-block",
                "prevented a deploy"
            ]
        );
        assert!(matches!(
            v(&["safety", "report", "S-1", "useful-block", " "]),
            Err(ArgvError::Positionals { .. })
        ));
    }

    #[test]
    fn mutating_verbs_are_marked() {
        for args in [
            &["auth"][..],
            &["init", "--provider", "codex"],
            #[cfg(target_os = "macos")]
            &["uninstall"],
            &["config", "set"],
            &["safety", "preset", "lockdown"],
            &["safety", "set", "secrets", "enforce"],
            &["safety", "report", "S-1", "real-attack", "x"],
            &["restore", "a1b2c3d4e5f6"],
            &["restore", "a1b2c3d4e5f6", "--overwrite-changed"],
            &["admin-finalize", "--plan", "/tmp/p.json"],
            &["session", "goal", "confirm"],
            &["session", "constraint", "add", "do not touch prod"],
            &["session", "ack", "C-1", "wrong", "x"],
            &[
                "session",
                "drift",
                "allow-once",
                "--session-ref",
                "sref1_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
                "--goal-revision",
                "1",
                "D-1234567890ABCDEF",
            ],
            &["session", "recover"],
        ] {
            assert!(v(args).unwrap().mutating, "{args:?} should be mutating");
        }
        for args in [
            &["status"][..],
            &["doctor"],
            &["today"],
            &["config", "get"],
            &["session", "list"],
            &["trace", "--list"],
            &["version"],
        ] {
            assert!(!v(args).unwrap().mutating, "{args:?} should be read-only");
        }
    }

    #[test]
    fn config_get_accepts_the_checker_options_switch_the_default_model_screen_sends() {
        assert_eq!(
            argv(&["config", "get", "--checker-options"]),
            ["config", "get", "--json", "--checker-options"]
        );
        assert_eq!(
            argv(&["config", "get", "--provider", "codex", "--checker-options"]),
            [
                "config",
                "get",
                "--json",
                "--provider",
                "codex",
                "--checker-options"
            ]
        );
        assert!(!v(&["config", "get", "--checker-options"]).unwrap().mutating);
        assert!(v(&["config", "get", "--checker-options", "yes"]).is_err());
    }

    #[test]
    fn bounded_desktop_views_accept_only_their_closed_contracts() {
        assert_eq!(
            argv(&["status", "--summary"]),
            ["status", "--json", "--summary"]
        );
        assert_eq!(
            argv(&["attention", "--provider", "codex", "--page", "2"]),
            ["attention", "--json", "--provider", "codex", "--page", "2"]
        );
        for state in ["waiting", "resolved"] {
            assert_eq!(
                argv(&["attention", "--state", state, "--page", "2"]),
                ["attention", "--json", "--state", state, "--page", "2"]
            );
        }
        assert_eq!(
            argv(&["activity", "--since", "7d", "--page", "3"]),
            ["activity", "--json", "--since", "7d", "--page", "3"]
        );
        assert_eq!(
            argv(&["session", "list", "--state", "needs-you", "--query-stdin"]),
            [
                "session",
                "list",
                "--json",
                "--state",
                "needs-you",
                "--query-stdin"
            ]
        );

        for args in [
            &["activity", "--since", "30d"][..],
            &["session", "list", "--state", "blocked"],
            &["attention", "--section", "questions"],
            &["attention", "--state", "answered"],
            &["attention", "--state"],
            &["attention", "--session-ref", "raw-native-id"],
            &["attention", "notifications", "--state", "resolved"],
            &["status", "--questions"],
        ] {
            assert!(v(args).is_err(), "{args:?} unexpectedly accepted");
        }
    }

    #[test]
    fn handoff_recovery_cannot_authorize_unverified_work() {
        let session = format!("sref1_{}", "a".repeat(64));
        assert_eq!(
            argv(&["session", "review-handoff", &session]),
            ["session", "review-handoff", "--json", &session]
        );
        assert_eq!(
            argv(&["session", "return-handoff", &session, "unverified"]),
            [
                "session",
                "return-handoff",
                "--json",
                &session,
                "unverified"
            ]
        );
        let binding = "b".repeat(64);
        for verb in ["authorize-handoff", "dismiss-handoff", "recheck-handoff"] {
            assert_eq!(
                argv(&["session", verb, &session, &binding]),
                ["session", verb, "--json", &session, &binding]
            );
            assert!(v(&["session", verb, &session, "unverified"]).is_err());
            assert!(v(&["session", verb, "bad", &binding]).is_err());
            assert!(v(&["session", verb, &session, &binding, "extra"]).is_err());
        }
        assert!(v(&["session", "return-handoff", "bad", "unverified"]).is_err());
        assert!(v(&["session", "review-handoff", "bad"]).is_err());
        assert!(v(&["session", "review-handoff", &session, "extra"]).is_err());
    }

    #[test]
    fn composite_session_refs_are_exact_and_mutually_exclusive() {
        let good = format!("sref1_{}", "a".repeat(64));
        assert_eq!(
            argv(&["session", "show", "--session-ref", &good]),
            ["session", "show", "--json", "--session-ref", &good]
        );
        assert_eq!(
            argv(&[
                "session",
                "answer",
                "Q-1",
                "continue",
                "--session-ref",
                &good
            ]),
            [
                "session",
                "answer",
                "--json",
                "--session-ref",
                &good,
                "Q-1",
                "continue"
            ]
        );
        for bad_ref in [
            "sref1_bad",
            "sref2_aaaaaaaa",
            "sref1_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
        ] {
            assert!(matches!(
                v(&["session", "show", "--session-ref", bad_ref]),
                Err(ArgvError::BadValue { .. })
            ));
        }
        assert!(matches!(
            v(&["session", "show", "--session", "s1", "--session-ref", &good]),
            Err(ArgvError::Positionals { .. })
        ));
    }

    #[test]
    fn drift_allow_once_is_narrowly_bound() {
        let good = format!("sref1_{}", "a".repeat(64));
        assert_eq!(
            argv(&[
                "session",
                "drift",
                "allow-once",
                "--session-ref",
                &good,
                "--goal-revision",
                "7",
                "D-1234567890ABCDEF",
            ]),
            [
                "session",
                "drift",
                "allow-once",
                "--json",
                "--session-ref",
                &good,
                "--goal-revision",
                "7",
                "D-1234567890ABCDEF",
            ]
        );
        for args in [
            vec!["session", "drift", "allow-once", "D-1234567890ABCDEF"],
            vec![
                "session",
                "drift",
                "allow-once",
                "--session-ref",
                &good,
                "--goal-revision",
                "0",
                "D-1234567890ABCDEF",
            ],
            vec![
                "session",
                "drift",
                "allow-once",
                "--session-ref",
                &good,
                "--goal-revision",
                "7",
                "D-1",
            ],
        ] {
            assert!(v(&args).is_err(), "{args:?} unexpectedly accepted");
        }
    }

    #[test]
    fn attention_notification_cursor_is_bounded_base64url() {
        assert_eq!(
            argv(&["attention", "notifications", "--after", "abc_DEF-123"]),
            [
                "attention",
                "notifications",
                "--json",
                "--after",
                "abc_DEF-123"
            ]
        );
        for cursor in ["has spaces", "has/slash", "has+plus", "has=padding"] {
            assert!(matches!(
                v(&["attention", "notifications", "--after", cursor]),
                Err(ArgvError::BadValue { .. })
            ));
        }
    }
}
