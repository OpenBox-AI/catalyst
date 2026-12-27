//! The administrator step. Root never runs the user-writable
//! `~/.local/bin/openbox`: a fixed script copies the signed CLI inside the app
//! bundle into a root-owned temp directory, verifies its signature against the
//! team ID, and runs `admin-apply` on a plan this app session was given by the
//! CLI. Every path is checked against a closed character set before it is
//! placed in the script (fail closed).

use std::collections::HashMap;
use std::io::Read;
use std::path::{Path, PathBuf};
use std::sync::Mutex;

use serde_json::Value;
use sha2::{Digest, Sha256};

/// The team that signs the app, stamped at compile time (`OPENBOX_TEAM_ID`).
const TEAM_ID: Option<&str> = option_env!("OPENBOX_TEAM_ID");

/// The largest plan `admin-apply` reads.
const MAX_PLAN: u64 = 64 << 10;

/// Every purpose `admin-apply` knows.
const PURPOSES: [&str; 6] = [
    "activate", "deactivate", "install_hooks", "remove_hooks", "update_engine", "recover_engine",
];

/// A plan as it was when the CLI named it. It lies in the developer's home,
/// where the governed agent can rewrite it while the password prompt is open,
/// so the root script carries its hash and purpose and `admin-apply` checks
/// the bytes it reads against both. The app reads them itself: the installed
/// CLI is a file the agent can replace, so its word for them proves nothing.
#[derive(Clone, Debug, PartialEq, Eq)]
struct AdminPlan {
    path: String,
    sha256: String,
    purpose: &'static str,
    /// The CLI command whose output named the plan, as `command_name` gives it.
    verb: String,
}

impl AdminPlan {
    fn read(path: &str, verb: &str) -> Option<Self> {
        let mut options = std::fs::OpenOptions::new();
        options.read(true);
        #[cfg(unix)]
        {
            use std::os::unix::fs::OpenOptionsExt;
            options.custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK);
        }
        let file = options.open(path).ok()?;
        if !file.metadata().ok()?.is_file() {
            return None;
        }
        let mut raw = Vec::new();
        file.take(MAX_PLAN + 1).read_to_end(&mut raw).ok()?;
        if raw.len() as u64 > MAX_PLAN {
            return None;
        }
        let doc: Value = serde_json::from_slice(&raw).ok()?;
        let purpose = doc.get("purpose")?.as_str()?;
        Some(Self {
            path: path.into(),
            sha256: format!("{:x}", Sha256::digest(&raw)),
            purpose: PURPOSES.into_iter().find(|known| *known == purpose)?,
            verb: verb.into(),
        })
    }

    /// Whether the page may raise this plan. Only an uninstall may take the
    /// hooks away, only it or turning the relay off may take the relay's
    /// routing away, and the app raises an engine change itself.
    fn page_may_raise(&self) -> bool {
        match self.purpose {
            "remove_hooks" => self.verb == "uninstall",
            "install_hooks" => self.verb != "uninstall",
            "activate" => true,
            "deactivate" => matches!(self.verb.as_str(), "uninstall" | "relay disable"),
            _ => false,
        }
    }
}

/// The command `argv` runs, without its flags: `relay disable`, `init`.
pub fn command_name(argv: &[String]) -> String {
    argv.iter().map(String::as_str).take_while(|arg| !arg.starts_with('-')).collect::<Vec<_>>().join(" ")
}

/// Admin plans the CLI returned in this app session; `run_admin` accepts no other.
#[derive(Default)]
pub struct AdminPlans(Mutex<HashMap<String, AdminPlan>>);

impl AdminPlans {
    /// Records every `plan` / `plan_path` value in one line that the CLI
    /// command `verb` printed.
    pub fn record_line(&self, verb: &str, line: &str) {
        let Ok(doc) = serde_json::from_str::<Value>(line) else {
            return;
        };
        let mut found = Vec::new();
        collect_plans(&doc, &mut found);
        for path in found {
            let Some(plan) = AdminPlan::read(&path, verb) else {
                continue;
            };
            let mut plans = self.0.lock().unwrap_or_else(|p| p.into_inner());
            // A later command that names the same plan is not the one that asked for it.
            if plans.get(&path).is_none_or(|known| known.sha256 != plan.sha256) {
                plans.insert(path, plan);
            }
        }
    }

    fn get(&self, path: &str) -> Option<AdminPlan> {
        self.0
            .lock()
            .unwrap_or_else(|p| p.into_inner())
            .get(path)
            .cloned()
    }
}

fn collect_plans(v: &Value, out: &mut Vec<String>) {
    match v {
        Value::Object(map) => {
            for (k, v) in map {
                match (k.as_str(), v) {
                    ("plan" | "plan_path", Value::String(s)) if Path::new(s).is_absolute() => {
                        out.push(s.clone())
                    }
                    _ => collect_plans(v, out),
                }
            }
        }
        Value::Array(list) => list.iter().for_each(|v| collect_plans(v, out)),
        _ => {}
    }
}

#[derive(Debug, PartialEq, Eq)]
pub enum AdminError {
    UnknownPlan,
    /// The plan is not for what the app was asked to do.
    WrongPurpose,
    UnsafePath(String),
    NoTeamId,
    BadTeamId,
    BadVersion,
    MissingDevPin,
    /// The bundled CLI does not satisfy the team's signature requirement.
    UnsignedCli(String),
}

impl std::fmt::Display for AdminError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            AdminError::UnknownPlan => write!(f, "this administrator plan did not come from Catalyst in this session"),
            AdminError::WrongPurpose => write!(f, "this administrator plan is not for the change you asked for, so it was not run"),
            AdminError::UnsafePath(p) => write!(f, "refusing a path with unexpected characters: {p:?}"),
            AdminError::NoTeamId => write!(f, "this build of the app has no signing team, so it cannot verify the Catalyst CLI it would run as an administrator"),
            AdminError::BadTeamId => write!(f, "the app's signing team ID is malformed"),
            AdminError::BadVersion => write!(f, "the app's version is malformed"),
            AdminError::MissingDevPin => write!(f, "the bundled Catalyst CLI has no valid development signing identity"),
            AdminError::UnsignedCli(why) => write!(f, "the Catalyst CLI inside this app is not signed by the app's team, so it will not be run as an administrator ({why})"),
        }
    }
}

impl std::error::Error for AdminError {}

/// Checks a path for the script: absolute, no `..`, only `[A-Za-z0-9/._-]`, plus
/// spaces when `spaces` (the app bundle may live in a folder with spaces).
pub fn safe_path(p: &str, spaces: bool) -> Result<&str, AdminError> {
    let ok_char = |c: char| {
        c.is_ascii_alphanumeric() || matches!(c, '/' | '.' | '_' | '-') || (spaces && c == ' ')
    };
    let path = Path::new(p);
    if p.is_empty()
        || !path.is_absolute()
        || path
            .components()
            .any(|c| c == std::path::Component::ParentDir)
        || !p.chars().all(ok_char)
    {
        return Err(AdminError::UnsafePath(p.to_string()));
    }
    Ok(p)
}

/// The code requirement the bundled CLI must meet before root runs it, or None
/// for a development build without a team (which skips the check). One
/// function, so the preflight and the root script can never disagree.
pub fn signing_requirement(
    team: Option<&str>,
    require_signature: bool,
) -> Result<Option<String>, AdminError> {
    match team {
        Some(t)
            if t.len() == 10
                && t.bytes()
                    .all(|b| b.is_ascii_uppercase() || b.is_ascii_digit()) =>
        {
            Ok(Some(format!(
                "anchor apple generic and certificate leaf[subject.OU] = \"{t}\" and identifier \"ai.openbox.cli\""
            )))
        }
        Some(_) => Err(AdminError::BadTeamId),
        None if require_signature => Err(AdminError::NoTeamId),
        None => Ok(None),
    }
}

/// Whether this app can run the administrator step at all: checked before
/// the app ever shows a password prompt, so a build that would refuse never
/// offers a Continue that fails. Root re-verifies its own copy regardless.
#[derive(serde::Serialize, Debug, PartialEq, Eq)]
pub struct AdminReadiness {
    pub ready: bool,
    /// Why not, in a sentence the UI shows as is; None when ready.
    pub reason: Option<String>,
}

impl AdminReadiness {
    fn from(result: Result<(), AdminError>) -> Self {
        match result {
            Ok(()) => AdminReadiness {
                ready: true,
                reason: None,
            },
            Err(e) => AdminReadiness {
                ready: false,
                reason: Some(e.to_string()),
            },
        }
    }
}

/// The readiness decision with the signature check injected, for tests.
fn readiness_with(
    team: Option<&str>,
    require_signature: bool,
    verify: impl Fn(&str) -> Result<(), String>,
) -> Result<(), AdminError> {
    if let Some(req) = signing_requirement(team, require_signature)? {
        verify(&req).map_err(AdminError::UnsignedCli)?;
    }
    Ok(())
}

#[cfg(target_os = "macos")]
fn verify_bundled_cli(requirement: &str) -> Result<(), String> {
    let cli = bundled_cli()?;
    let out = std::process::Command::new("/usr/bin/codesign")
        .arg("--verify")
        .arg("--strict")
        .arg(format!("-R={requirement}"))
        .arg(&cli)
        .output()
        .map_err(|e| format!("could not run codesign: {e}"))?;
    if out.status.success() {
        Ok(())
    } else {
        Err(String::from_utf8_lossy(&out.stderr).trim().to_string())
    }
}

#[cfg(not(target_os = "macos"))]
fn verify_bundled_cli(_requirement: &str) -> Result<(), String> {
    Err("administrator steps from the app are not available on this platform yet".into())
}

/// Reports whether `run_admin` can work in this build.
#[tauri::command]
pub async fn admin_readiness() -> AdminReadiness {
    if !cfg!(target_os = "macos") {
        return AdminReadiness {
            ready: false,
            reason: Some(
                "administrator steps from the app are not available on this platform yet".into(),
            ),
        };
    }
    AdminReadiness::from(readiness_with(
        TEAM_ID,
        !cfg!(debug_assertions),
        verify_bundled_cli,
    ))
}

/// The administrator-owned pin with which a development engine (one linked with
/// no signing team) may be installed: its code directory hash.
pub const DEV_ENGINE_PIN: &str = "/Library/Application Support/OpenBox/allow-dev-engine";

#[derive(Clone, Copy)]
enum EngineAdminAction<'a> {
    Setup,
    Update,
    Recover { dev_pin: Option<&'a str> },
}

fn valid_dev_pin(pin: &str) -> bool {
    pin.len() == 40 && pin.bytes().all(|b| b.is_ascii_digit() || matches!(b, b'a'..=b'f'))
}

fn development_recovery_requirement(hash: &str) -> String {
    format!(
        r#"cdhash H"{hash}" and identifier "ai.openbox.cli" and !entitlement["com.apple.security.cs.allow-dyld-environment-variables"] exists and !entitlement["com.apple.security.cs.disable-library-validation"] exists and !entitlement["com.apple.security.get-task-allow"] exists"#
    )
}

fn hardened_development_pin(details: &str) -> Result<&str, String> {
    const CS_RUNTIME: u64 = 0x10000;
    let mut hashes = details.lines().filter_map(|line| line.strip_prefix("CDHash="));
    let hash = hashes.next().filter(|pin| valid_dev_pin(pin));
    let hash = hash.filter(|_| hashes.next().is_none()).ok_or_else(|| AdminError::MissingDevPin.to_string())?;
    let mut directories = details.lines().filter(|line| line.starts_with("CodeDirectory "));
    let has_runtime = |line: &str| {
        line.split_whitespace()
            .find_map(|field| field.strip_prefix("flags=0x"))
            .and_then(|field| u64::from_str_radix(field.split('(').next()?, 16).ok())
            .is_some_and(|flags| flags & CS_RUNTIME != 0)
    };
    if !directories.next().is_some_and(has_runtime) || !directories.all(has_runtime) {
        return Err("The bundled development CLI is missing the hardened runtime.".into());
    }
    Ok(hash)
}

fn development_recovery_pin(cli: &Path) -> Result<String, String> {
    let output = std::process::Command::new("/usr/bin/codesign")
        .args(["-d", "--verbose=4"])
        .arg(cli)
        .output()
        .map_err(|err| format!("Could not read the bundled development CLI signature: {err}"))?;
    if !output.status.success() {
        return Err(AdminError::MissingDevPin.to_string());
    }
    let details = String::from_utf8_lossy(&output.stderr);
    let hash = hardened_development_pin(&details)?;
    let requirement = development_recovery_requirement(hash);
    let verify = std::process::Command::new("/usr/bin/codesign")
        .args(["--verify", "--strict", &format!("-R={requirement}")])
        .arg(cli)
        .output()
        .map_err(|err| format!("Could not check the bundled development CLI signature: {err}"))?;
    if !verify.status.success() {
        let why = String::from_utf8_lossy(&verify.stderr);
        return Err(format!("The bundled development CLI failed signature verification: {}", why.trim()));
    }
    Ok(hash.to_owned())
}

/// The fixed root script. `team` is required when `require_signature` (release
/// builds). A development build without a team pins the app's own bundled
/// CLI. For approval recovery, the script verifies the staged copy against
/// the hash captured before the prompt and leaves both pins to the recovery
/// transaction. The hash comes from the app bundle, independent of the plan. Rejoin the app user's security audit session
/// so certificate trust can show its own macOS authorization UI. `asuser`
/// preserves root credentials.
#[cfg(test)]
pub fn admin_script(
    bundled_cli: &str,
    plan: &str,
    uid: u32,
    team: Option<&str>,
    require_signature: bool,
) -> Result<String, AdminError> {
    admin_script_for_action(bundled_cli, &tests::plan(plan), uid, team, require_signature, tests::VERSION, EngineAdminAction::Setup)
}

#[cfg(test)]
fn admin_script_for(
    bundled_cli: &str,
    plan: &str,
    uid: u32,
    team: Option<&str>,
    require_signature: bool,
    update_engine: bool,
) -> Result<String, AdminError> {
    let action = if update_engine { EngineAdminAction::Update } else { EngineAdminAction::Setup };
    admin_script_for_action(bundled_cli, &tests::plan(plan), uid, team, require_signature, tests::VERSION, action)
}

fn admin_script_for_action(
    bundled_cli: &str,
    plan: &AdminPlan,
    uid: u32,
    team: Option<&str>,
    require_signature: bool,
    version: &str,
    action: EngineAdminAction<'_>,
) -> Result<String, AdminError> {
    let cli = safe_path(bundled_cli, true)?;
    let AdminPlan { path, sha256, purpose, .. } = plan;
    let path = safe_path(path, false)?;
    // An older CLI is genuinely signed too, holes and all. The CLI was built
    // with this app, so one of a lower version is not the one it carries; a
    // CLI from before these checks stops at the arguments it does not know.
    let version = semver::Version::parse(version).map_err(|_| AdminError::BadVersion)?;
    let mut pin_arg = "";
    let verify = match (signing_requirement(team, require_signature)?, action) {
        (Some(req), _) => format!("/usr/bin/codesign --verify --strict -R='{req}' \"$d/openbox\"\n"),
        (None, EngineAdminAction::Recover { dev_pin }) => {
            let hash = dev_pin.filter(|pin| valid_dev_pin(pin)).ok_or(AdminError::MissingDevPin)?;
            let requirement = development_recovery_requirement(hash);
            pin_arg = " --desktop-dev-pin \"$h\"";
            format!(
            r#"verify_pin_path() {{
              [ ! -L "$1" ] || exit 1
              case "$(/usr/bin/stat -f '%u:%Lp' "$1")" in
                0:*[2367][0-7]|0:*[2367]) exit 1;;
                0:*) ;;
                *) exit 1;;
              esac
              # An ACL can grant write access despite the mode bits.
              acl=$(/bin/ls -led "$1")
              case "$acl" in
                *'
'*) exit 1;;
              esac
            }}
            for folder in / /Library '/Library/Application Support' '/Library/Application Support/OpenBox'; do
              [ -d "$folder" ] || exit 1
              verify_pin_path "$folder"
            done
            [ -f '{DEV_ENGINE_PIN}' ] || exit 1
            verify_pin_path '{DEV_ENGINE_PIN}'
            previous=$(/usr/bin/tr 'A-F' 'a-f' < '{DEV_ENGINE_PIN}')
            case "$previous" in *[!0-9a-f]*|'') exit 1;; esac
            [ ${{#previous}} -eq 40 ] || exit 1
            h='{hash}'
            /bin/chmod 700 "$d/openbox"
            /usr/bin/codesign --verify --strict -R='{requirement}' "$d/openbox"
"#,
            )
        }
        (None, EngineAdminAction::Update) => {
            pin_arg = " --desktop-dev-pin \"$h\"";
            "h=$(/usr/bin/codesign -d --verbose=4 \"$d/openbox\" 2>&1 | /usr/bin/sed -n 's/^CDHash=//p')\n".into()
        }
        (None, EngineAdminAction::Setup) => format!(
            "h=$(/usr/bin/codesign -d --verbose=4 \"$d/openbox\" 2>&1 | /usr/bin/sed -n 's/^CDHash=//p')\n\
             case \"$h\" in *[!0-9a-f]*|'') echo 'the bundled Catalyst CLI has no code directory hash to pin' >&2; exit 1;; esac\n\
             [ ${{#h}} -eq 40 ] || {{ echo 'the bundled OpenBox CLI has no code directory hash to pin' >&2; exit 1; }}\n\
             (umask 022; /bin/mkdir -p '{dir}' && printf '%s\\n' \"$h\" > '{DEV_ENGINE_PIN}.tmp' && /bin/mv -f '{DEV_ENGINE_PIN}.tmp' '{DEV_ENGINE_PIN}')\n",
            dir = Path::new(DEV_ENGINE_PIN).parent().map(|p| p.display().to_string()).unwrap_or_default(),
        ),
    };
    let recover_arg = if matches!(action, EngineAdminAction::Recover { .. }) { " --desktop-recover" } else { "" };
    let bundle_arg = if !matches!(action, EngineAdminAction::Setup) {
        format!(" --desktop-bundle '{cli}'")
    } else {
        String::new()
    };
    // The elevated CLI runs outside Contents/MacOS. Stage its optional
    // companion beside it. The CLI verifies the protected copy before use.
    let relay = if require_signature && matches!(action, EngineAdminAction::Setup) {
        let contents = Path::new(cli)
            .parent()
            .and_then(Path::parent)
            .ok_or_else(|| AdminError::UnsafePath(cli.into()))?;
        format!(
            "lib='{}/Resources/libopenbox-relay.dylib'\n\
             if [ -f \"$lib\" ] && [ ! -L \"$lib\" ]; then\n\
               /bin/cp -P \"$lib\" \"$d/libopenbox-relay.dylib\"\n\
             fi\n",
            contents.display()
        )
    } else {
        String::new()
    };
    Ok(format!(
        "set -eu\n\
         d=\n\
         trap '[ -z \"$d\" ] || /bin/rm -rf \"$d\"' EXIT\n\
         trap 'exit 1' HUP INT TERM\n\
         d=$(/usr/bin/mktemp -d /private/tmp/openbox-admin.XXXXXX)\n\
         /bin/cp '{cli}' \"$d/openbox\"\n\
         {verify}{relay}\
         /bin/launchctl asuser {uid} \"$d/openbox\" admin-apply --plan '{path}' --plan-sha256 {sha256} --purpose {purpose} --minimum-version '{version}'{pin_arg}{bundle_arg}{recover_arg} --json\n"
    ))
}

/// An AppleScript string literal.
pub fn applescript_string(s: &str) -> String {
    format!("\"{}\"", s.replace('\\', "\\\\").replace('"', "\\\""))
}

/// `do shell script … with administrator privileges`: macOS shows its own
/// password dialog; the output keeps its newlines.
pub fn osascript_for(script: &str) -> String {
    format!(
        "do shell script {} with administrator privileges without altering line endings",
        applescript_string(script)
    )
}

/// The CLI inside the app bundle (`Contents/MacOS/openbox`), beside the app binary.
fn bundled_cli() -> Result<PathBuf, String> {
    let exe = std::env::current_exe().map_err(|e| format!("cannot locate the app: {e}"))?;
    Ok(exe
        .parent()
        .ok_or("cannot locate the app folder")?
        .join(crate::install::CLI_NAME))
}

/// The plan recorded for `path`, when it is for `purpose`.
#[cfg_attr(not(target_os = "macos"), allow(dead_code))]
fn plan_for(plans: &AdminPlans, path: &str, purpose: &str) -> Result<AdminPlan, AdminError> {
    let plan = plans.get(path).ok_or(AdminError::UnknownPlan)?;
    if plan.purpose != purpose {
        return Err(AdminError::WrongPurpose);
    }
    Ok(plan)
}

fn script_for_plan(app: &tauri::AppHandle, plan: &AdminPlan) -> Result<String, String> {
    let (update_engine, recover_engine) = (plan.purpose == "update_engine", plan.purpose == "recover_engine");
    let cli = bundled_cli()?;
    #[cfg(unix)]
    let uid = unsafe { libc::getuid() };
    #[cfg(not(unix))]
    let uid = 0;
    let dev_pin = if recover_engine && TEAM_ID.is_none() && cfg!(debug_assertions) {
        Some(development_recovery_pin(&cli)?)
    } else {
        None
    };
    let action = if recover_engine {
        EngineAdminAction::Recover { dev_pin: dev_pin.as_deref() }
    } else if update_engine {
        EngineAdminAction::Update
    } else {
        EngineAdminAction::Setup
    };
    let script = admin_script_for_action(
        &cli.to_string_lossy(),
        plan,
        uid,
        TEAM_ID,
        !cfg!(debug_assertions),
        &app.package_info().version.to_string(),
        action,
    )
    .map_err(|e| e.to_string())?;
    Ok(osascript_for(&script))
}

/// Runs the same signed administrator path for a tray or startup operation.
#[cfg(target_os = "macos")]
pub(crate) async fn apply_protection_plan(
    app: &tauri::AppHandle,
    plan: &str,
    purpose: &str,
) -> Result<(), String> {
    use tauri::Manager;
    let plan = plan_for(&app.state::<AdminPlans>(), plan, purpose).map_err(|e| e.to_string())?;
    let script = script_for_plan(app, &plan)?;
    let outcome = request_osascript(&script).await?;
    if !outcome.status.success() {
        return Err(
            "Administrator approval didn’t finish. Try again.".into(),
        );
    }
    Ok(())
}

#[cfg(not(target_os = "macos"))]
pub(crate) async fn apply_protection_plan(_: &tauri::AppHandle, _: &str, _: &str) -> Result<(), String> {
    Err("This platform has no Catalyst relay administrator step.".into())
}

/// Why a hooks plan's administrator step did not succeed, and whether it may
/// still have changed the administrator-owned files.
#[derive(Debug, PartialEq, Eq)]
pub(crate) struct AdminStepError {
    pub message: String,
    pub permission_denied: bool,
    /// False only when the step certainly changed nothing: the developer
    /// declined the prompt, or it never opened.
    pub may_have_applied: bool,
}

impl AdminStepError {
    fn unchanged(message: impl Into<String>) -> Self {
        Self {
            message: message.into(),
            permission_denied: false,
            may_have_applied: false,
        }
    }
}

impl AdminStepError {
    /// What kind of failure this is, for a page to word it: the developer
    /// cancelled the prompt; this account is not an administrator; the engine
    /// failed its signature check (the build, not the Mac); or anything else.
    pub(crate) fn kind(&self) -> &'static str {
        failure_kind(self.permission_denied, &self.message)
    }
}

/// The kind of an administrator step's failure, from what osascript and
/// `admin-apply` said. -60005 and -60007 are macOS's authorization errors for
/// an account that cannot become an administrator.
pub(crate) fn failure_kind(permission_denied: bool, message: &str) -> &'static str {
    if permission_denied || message.contains("(-128)") {
        return "cancelled";
    }
    if message.contains("(-60005)") || message.contains("(-60007)") {
        return "not_admin";
    }
    const SIGNATURE: [&str; 5] = [
        "hardened runtime",
        "refusing the engine",
        "does not satisfy",
        "code object is not signed",
        "invalid signature",
    ];
    if SIGNATURE.iter().any(|s| message.contains(s)) {
        return "engine_signature";
    }
    "apply_failed"
}

/// Runs a hooks plan `init` left through the same signed administrator path.
/// A cancelled prompt and a failed step say which, in words setup shows as
/// they are. When `cancel` finishes first, the prompt is killed; the developer
/// may have approved it already, so the step may have applied.
#[cfg(target_os = "macos")]
pub(crate) async fn apply_hooks_plan(
    app: &tauri::AppHandle,
    plan: &str,
    purpose: &str,
    cancel: impl std::future::Future<Output = ()>,
) -> Result<(), AdminStepError> {
    use tauri::Manager;
    let script = plan_for(&app.state::<AdminPlans>(), plan, purpose)
        .map_err(|e| e.to_string())
        .and_then(|plan| script_for_plan(app, &plan))
        .map_err(AdminStepError::unchanged)?;
    let out = request_osascript_until(&script, cancel)
        .await
        .map_err(AdminStepError::unchanged)?
        .ok_or_else(|| AdminStepError {
            message: "Setup was cancelled while the administrator prompt was open.".into(),
            permission_denied: false,
            may_have_applied: true,
        })?;
    hooks_outcome(
        out.status.success(),
        &String::from_utf8_lossy(&out.stdout),
        &String::from_utf8_lossy(&out.stderr),
    )
}

#[cfg(not(target_os = "macos"))]
pub(crate) async fn apply_hooks_plan(
    _: &tauri::AppHandle,
    _: &str,
    _: &str,
    _: impl std::future::Future<Output = ()>,
) -> Result<(), AdminStepError> {
    Err(AdminStepError::unchanged("Catalyst can’t finish setup here on its own. Technical details: run `openbox init` in a terminal to finish it."))
}

#[cfg(target_os = "macos")]
pub(crate) async fn apply_engine_update(app: &tauri::AppHandle, plan: &str, recover_engine: bool) -> Result<(), AdminStepError> {
    // The native setup coordinator gets this path directly from the bundled
    // CLI. Do not register it for the webview's generic administrator route.
    let purpose = if recover_engine { "recover_engine" } else { "update_engine" };
    let script = AdminPlan::read(plan, "setup")
        .ok_or(AdminError::UnknownPlan)
        .and_then(|plan| if plan.purpose == purpose { Ok(plan) } else { Err(AdminError::WrongPurpose) })
        .map_err(|e| e.to_string())
        .and_then(|plan| script_for_plan(app, &plan))
        .map_err(AdminStepError::unchanged)?;
    let out = request_osascript(&script)
        .await
        .map_err(AdminStepError::unchanged)?;
    hooks_outcome(
        out.status.success(),
        &String::from_utf8_lossy(&out.stdout),
        &String::from_utf8_lossy(&out.stderr),
    )
}

/// The administrator step's outcome: osascript's exit, `admin-apply`'s JSON
/// lines on stdout, and osascript's own error on stderr (-128 is the
/// developer cancelling the prompt).
#[cfg_attr(not(target_os = "macos"), allow(dead_code))]
fn hooks_outcome(success: bool, stdout: &str, stderr: &str) -> Result<(), AdminStepError> {
    if success {
        return Ok(());
    }
    if stderr.contains("(-128)") {
        // Only this prompt changed nothing: an earlier agent's step may have
        // applied, and setup's rollback names what remains.
        return Err(AdminStepError {
            message: "You closed the administrator prompt, so nothing changed.".into(),
            permission_denied: true,
            may_have_applied: false,
        });
    }
    let reported = stdout
        .lines()
        .rev()
        .filter_map(|l| serde_json::from_str::<Value>(l).ok())
        .find(|doc| doc.get("event").and_then(Value::as_str) == Some("error"))
        .and_then(|doc| {
            doc.get("message")
                .and_then(Value::as_str)
                .map(str::to_owned)
        });
    let why = reported.unwrap_or_else(|| stderr.trim().to_string());
    Err(AdminStepError {
        message: format!("Setup couldn’t finish turning on Catalyst’s checks: {why}"),
        permission_denied: false,
        may_have_applied: true,
    })
}

/// Runs the administrator step for `args[0]` (a plan path from this session)
/// and streams `admin-apply`'s output; the UI then runs `admin-finalize`.
#[tauri::command]
pub async fn run_admin(
    app: tauri::AppHandle,
    plans: tauri::State<'_, AdminPlans>,
    args: Vec<String>,
    on_event: tauri::ipc::Channel<crate::cli::RunnerMessage>,
) -> Result<(), String> {
    let _workflow = crate::setup::ordinary_operation(&app)?;
    if !crate::setup::ready(&app) && !crate::setup::cleanup_started(&app) {
        return Err("Finish setup before administrator changes".into());
    }
    let [plan] = args.as_slice() else {
        return Err("run_admin takes one plan path".into());
    };
    let plan = plans.get(plan).ok_or_else(|| AdminError::UnknownPlan.to_string())?;
    if !plan.page_may_raise() {
        return Err(AdminError::WrongPurpose.to_string());
    }
    let script = script_for_plan(&app, &plan)?;
    run_osascript(&script, &on_event).await
}

#[cfg(target_os = "macos")]
async fn request_osascript(source: &str) -> Result<std::process::Output, String> {
    request_osascript_until(source, std::future::pending())
        .await
        .map(|out| out.expect("a pending future never cancels"))
}

/// Runs osascript, keeping the child so `cancel` can stop it: when `cancel`
/// finishes first the child is dropped, which kills it and closes its
/// password dialog, and the result is None.
#[cfg(target_os = "macos")]
async fn request_osascript_until(
    source: &str,
    cancel: impl std::future::Future<Output = ()>,
) -> Result<Option<std::process::Output>, String> {
    let child = tokio::process::Command::new("/usr/bin/osascript")
        .args(["-e", source])
        .stdout(std::process::Stdio::piped())
        .stderr(std::process::Stdio::piped())
        .kill_on_drop(true)
        .spawn()
        .map_err(|e| format!("could not ask macOS for administrator approval: {e}"))?;
    match run_until(child.wait_with_output(), cancel).await {
        Some(out) => out
            .map(Some)
            .map_err(|e| format!("could not ask macOS for administrator approval: {e}")),
        None => Ok(None),
    }
}

/// Runs `work` until `cancel` finishes, then drops it and returns None. Work
/// that has already finished wins a tie, so an approved prompt that exited
/// is never reported as cancelled.
#[cfg_attr(not(target_os = "macos"), allow(dead_code))]
async fn run_until<T>(
    work: impl std::future::Future<Output = T>,
    cancel: impl std::future::Future<Output = ()>,
) -> Option<T> {
    tokio::select! {
        biased;
        out = work => Some(out),
        () = cancel => None,
    }
}

#[cfg(target_os = "macos")]
async fn run_osascript(
    source: &str,
    on_event: &tauri::ipc::Channel<crate::cli::RunnerMessage>,
) -> Result<(), String> {
    use crate::cli::RunnerMessage;
    let out = request_osascript(source).await?;
    for line in String::from_utf8_lossy(&out.stdout)
        .lines()
        .filter(|l| !l.trim().is_empty())
    {
        let _ = on_event.send(RunnerMessage::Line {
            line: line.to_string(),
        });
    }
    on_event
        .send(RunnerMessage::Exit {
            code: out.status.code().unwrap_or(-1),
            stderr: String::from_utf8_lossy(&out.stderr).into_owned(),
            mutating: true,
        })
        .map_err(|e| e.to_string())
}

#[cfg(not(target_os = "macos"))]
async fn run_osascript(
    _source: &str,
    _on_event: &tauri::ipc::Channel<crate::cli::RunnerMessage>,
) -> Result<(), String> {
    Err("administrator steps from the app are not available on this platform yet".into())
}

#[cfg(test)]
mod tests {
    use super::*;

    const CLI: &str = "/Applications/Catalyst.app/Contents/MacOS/openbox";
    const PLAN: &str = "/Users/dev/.openbox/admin/plan-1.json";
    const SHA: &str = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855";
    pub(super) const VERSION: &str = "1.2.3";

    pub(super) fn plan(path: &str) -> AdminPlan {
        AdminPlan { path: path.into(), sha256: SHA.into(), purpose: "install_hooks", verb: "init".into() }
    }

    #[test]
    fn failure_kind_words_each_known_failure() {
        let reported = "Setup couldn’t finish turning on Catalyst’s checks: 0:979: execution error: \
            error: install_engine: refusing the engine: /Library/Application Support/OpenBox/bin/.openbox.13f183f3448c5d6d.tmp \
            is not signed with the hardened runtime (codesign -o runtime) (1)";
        assert_eq!(failure_kind(false, reported), "engine_signature");
        assert_eq!(failure_kind(true, "anything"), "cancelled");
        assert_eq!(failure_kind(false, "0:44: execution error: User canceled. (-128)"), "cancelled");
        assert_eq!(failure_kind(false, "execution error: not authorized (-60007)"), "not_admin");
        assert_eq!(failure_kind(false, "error: the plan is stale"), "apply_failed");
    }

    #[test]
    fn hooks_outcome_names_a_cancel_and_a_failure() {
        assert_eq!(hooks_outcome(true, "", ""), Ok(()));
        let cancelled =
            hooks_outcome(false, "", "0:44: execution error: User canceled. (-128)").unwrap_err();
        assert!(cancelled.message.contains("closed the administrator prompt"), "{cancelled:?}");
        assert!(!cancelled.may_have_applied);
        // An earlier agent's step may have applied: only this one is unchanged.
        assert!(
            !cancelled.message.contains("No administrator changes"),
            "{cancelled:?}"
        );
        let failed = hooks_outcome(
            false,
            "{\"schema_version\":1,\"event\":\"step\",\"name\":\"install_engine\"}\n{\"schema_version\":1,\"event\":\"error\",\"message\":\"the engine copy failed\"}\n",
            "execution error: exit status 1 (1)",
        )
        .unwrap_err();
        assert!(
            failed.message.ends_with("the engine copy failed"),
            "{failed:?}"
        );
        assert!(
            failed.may_have_applied,
            "a failed step may have changed something: {failed:?}"
        );
        let bare = hooks_outcome(false, "", "  some osascript error  ").unwrap_err();
        assert!(bare.message.ends_with("some osascript error"), "{bare:?}");
    }

    #[tokio::test]
    async fn cancel_stops_the_prompt_but_never_a_finished_one() {
        // Cancel while the prompt is open: the work is dropped.
        let open = run_until(std::future::pending::<()>(), async {}).await;
        assert_eq!(open, None);
        // The prompt exited as Cancel arrived: its result is kept.
        let finished = run_until(async { "approved" }, async {}).await;
        assert_eq!(finished, Some("approved"));
    }

    /// Dropping the wait kills the child, as Cancel does to osascript.
    #[cfg(unix)]
    #[tokio::test]
    async fn dropping_the_wait_kills_the_child() {
        let child = tokio::process::Command::new("/bin/sleep")
            .arg("30")
            .kill_on_drop(true)
            .spawn()
            .unwrap();
        let pid = child.id().unwrap() as i32;
        assert_eq!(
            run_until(child.wait_with_output(), async {})
                .await
                .map(|_| ()),
            None
        );
        let gone = (0..100).any(|_| {
            std::thread::sleep(std::time::Duration::from_millis(20));
            // Reaped or a zombie: either way it no longer runs.
            let mut status = 0;
            unsafe {
                libc::waitpid(pid, &mut status, libc::WNOHANG) != 0 || libc::kill(pid, 0) != 0
            }
        });
        assert!(gone, "the child outlived its dropped wait");
    }

    fn write_plan(dir: &Path, name: &str, purpose: &str) -> String {
        let path = dir.join(name);
        std::fs::write(&path, format!(r#"{{"purpose":"{purpose}"}}"#)).unwrap();
        path.to_str().unwrap().to_owned()
    }

    #[test]
    fn unknown_plan_paths_are_rejected() {
        let dir = tempfile::tempdir().unwrap();
        let (step, fix) = (write_plan(dir.path(), "p1.json", "activate"), write_plan(dir.path(), "p2.json", "deactivate"));
        let odd = write_plan(dir.path(), "p3.json", "run_anything");
        let plans = AdminPlans::default();
        assert!(plans.get(&step).is_none());
        let event = serde_json::json!({"schema_version":1,"event":"step","status":"needs_admin","plan":step});
        plans.record_line("init", &event.to_string());
        let doc = serde_json::json!({"schema_version":1,"findings":[{"id":"x","fix":{"needs_admin":true,"plan_path":fix}}]});
        plans.record_line("doctor", &doc.to_string());
        plans.record_line("init", &serde_json::json!({"plan":odd}).to_string());
        plans.record_line("init", r#"{"plan":"relative/plan.json"}"#);
        plans.record_line("init", r#"{"plan":"/nonexistent/plan.json"}"#);
        plans.record_line("init", "not json");
        assert_eq!(plans.get(&step).unwrap().purpose, "activate");
        assert_eq!(plans.get(&fix).unwrap().purpose, "deactivate");
        for path in [odd.as_str(), "relative/plan.json", "/nonexistent/plan.json", "/tmp/evil.json"] {
            assert!(plans.get(path).is_none(), "{path}");
        }
    }

    /// The hash is the one taken when the CLI named the plan, so a file
    /// rewritten before or during the password prompt no longer matches it.
    #[test]
    fn a_plan_rewritten_later_keeps_the_hash_it_was_named_with() {
        let dir = tempfile::tempdir().unwrap();
        let path = write_plan(dir.path(), "plan.json", "install_hooks");
        let approved = format!("{:x}", Sha256::digest(std::fs::read(&path).unwrap()));
        let plans = AdminPlans::default();
        plans.record_line("init", &serde_json::json!({"plan":path}).to_string());
        write_plan(dir.path(), "plan.json", "remove_hooks");
        let plan = plan_for(&plans, &path, "install_hooks").unwrap();
        assert_eq!((plan.sha256.as_str(), plan.purpose), (approved.as_str(), "install_hooks"));
        let script = admin_script_for_action(CLI, &AdminPlan { path: PLAN.into(), ..plan }, 501, Some("ABCDE12345"), true, VERSION, EngineAdminAction::Setup).unwrap();
        assert!(script.contains(&format!("--plan '{PLAN}' --plan-sha256 {approved} --purpose install_hooks --minimum-version '1.2.3' --json")), "{script}");
    }

    #[test]
    fn a_plan_runs_only_for_what_was_asked() {
        let dir = tempfile::tempdir().unwrap();
        let removal = write_plan(dir.path(), "removal.json", "remove_hooks");
        let named = serde_json::json!({"plan":removal}).to_string();
        // A replaced CLI answers an install with a removal.
        let plans = AdminPlans::default();
        plans.record_line("init", &named);
        assert!(!plans.get(&removal).unwrap().page_may_raise());
        assert_eq!(plan_for(&plans, &removal, "install_hooks"), Err(AdminError::WrongPurpose));
        assert_eq!(plan_for(&plans, "/tmp/other.json", "install_hooks"), Err(AdminError::UnknownPlan));
        // An uninstall may remove, and stays the command that asked.
        let plans = AdminPlans::default();
        plans.record_line("uninstall", &named);
        plans.record_line("admin-finalize", &named);
        assert!(plans.get(&removal).unwrap().page_may_raise());
        for (purpose, verb, allowed) in [
            ("install_hooks", "init", true),
            ("install_hooks", "uninstall", false),
            ("activate", "relay enable", true),
            ("deactivate", "uninstall", true),
            ("deactivate", "relay disable", true),
            ("deactivate", "relay enable", false),
            ("deactivate", "init", false),
            ("deactivate", "doctor", false),
            ("deactivate", crate::protection::MENU_ID, false),
            ("update_engine", "init", false),
            ("recover_engine", "init", false),
        ] {
            assert_eq!(AdminPlan { purpose, verb: verb.into(), ..plan(PLAN) }.page_may_raise(), allowed, "{verb} {purpose}");
        }
        for (args, name) in [
            (&["relay", "disable"][..], "relay disable"),
            (&["relay", "enable"], "relay enable"),
            (&["init", "--provider", "codex"], "init"),
            (&["uninstall", "--purge-home"], "uninstall"),
        ] {
            assert_eq!(command_name(&crate::argv::validate(&args.iter().map(|a| a.to_string()).collect::<Vec<_>>()).unwrap().argv), name);
        }
    }

    #[cfg(unix)]
    #[test]
    fn a_plan_that_is_a_link_is_not_recorded() {
        let dir = tempfile::tempdir().unwrap();
        let real = write_plan(dir.path(), "real.json", "activate");
        let link = dir.path().join("link.json");
        std::os::unix::fs::symlink(real, &link).unwrap();
        assert!(AdminPlan::read(link.to_str().unwrap(), "init").is_none());
        assert!(AdminPlan::read(dir.path().to_str().unwrap(), "init").is_none());
    }

    #[test]
    fn every_release_script_names_the_cli_and_its_oldest_version() {
        for action in [EngineAdminAction::Setup, EngineAdminAction::Update, EngineAdminAction::Recover { dev_pin: None }] {
            let script = admin_script_for_action(CLI, &plan(PLAN), 501, Some("ABCDE12345"), true, VERSION, action).unwrap();
            assert!(script.contains(r#"subject.OU] = "ABCDE12345" and identifier "ai.openbox.cli"' "$d/openbox""#), "{script}");
            assert!(script.contains("--minimum-version '1.2.3'"), "{script}");
        }
        assert_eq!(
            admin_script_for_action(CLI, &plan(PLAN), 501, None, false, "1'; id; '", EngineAdminAction::Setup),
            Err(AdminError::BadVersion)
        );
    }

    #[test]
    fn quoting_rejects_unexpected_characters() {
        for bad in [
            "/Users/dev/plan'; rm -rf ~; '.json",
            "/Users/dev/$(id).json",
            "/Users/dev/a\"b.json",
            "/Users/dev/a\\b.json",
            "/Users/dev/../root/plan.json",
            "relative/plan.json",
            "/Users/dev/new\nline.json",
            "",
        ] {
            assert!(safe_path(bad, false).is_err(), "{bad:?} accepted");
            assert!(
                admin_script(CLI, bad, 501, Some("ABCDE12345"), true).is_err(),
                "{bad:?} reached the script"
            );
        }
        assert!(safe_path("/Users/dev/my plans/p.json", false).is_err());
        assert!(safe_path("/Volumes/My Apps/Catalyst.app/Contents/MacOS/openbox", true).is_ok());
        assert!(admin_script(
            "/Applications/Open'Box.app/Contents/MacOS/openbox",
            PLAN,
            501,
            Some("ABCDE12345"),
            true
        )
        .is_err());
    }

    #[test]
    fn release_script_verifies_the_signature_first() {
        let s = admin_script(CLI, PLAN, 501, Some("ABCDE12345"), true).unwrap();
        let codesign = s.find("/usr/bin/codesign --verify --strict -R='anchor apple generic and certificate leaf[subject.OU] = \"ABCDE12345\" and identifier \"ai.openbox.cli\"'").expect("codesign line");
        let apply = s
            .find("admin-apply --plan '/Users/dev/.openbox/admin/plan-1.json' --plan-sha256 ")
            .expect("apply line");
        let stage = s.find("/bin/cp -P \"$lib\" \"$d/libopenbox-relay.dylib\"").unwrap();
        assert!(s.contains("lib='/Applications/Catalyst.app/Contents/Resources/libopenbox-relay.dylib'"));
        assert!(codesign < stage && stage < apply);
        assert!(s.starts_with("set -eu\n"));
        assert!(s.contains("/bin/launchctl asuser 501 \"$d/openbox\" admin-apply"));
        assert!(
            s.contains("/bin/cp '/Applications/Catalyst.app/Contents/MacOS/openbox' \"$d/openbox\"")
        );
        assert!(!s.contains(".local/bin"));
    }

    #[test]
    fn release_without_a_team_fails_closed() {
        assert_eq!(
            admin_script(CLI, PLAN, 501, None, true),
            Err(AdminError::NoTeamId)
        );
        assert_eq!(
            admin_script(CLI, PLAN, 501, Some("abc"), true),
            Err(AdminError::BadTeamId)
        );
        let dev = admin_script(CLI, PLAN, 501, None, false).unwrap();
        assert!(!dev.contains("codesign --verify"));
    }

    #[test]
    fn update_passes_the_staged_identity_without_changing_the_current_pin() {
        let script = admin_script_for(CLI, PLAN, 501, None, false, true).unwrap();
        assert!(script.contains("--desktop-dev-pin \"$h\""));
        assert!(script.contains(&format!("--desktop-bundle '{CLI}'")));
        assert!(!script.contains(DEV_ENGINE_PIN));
        let release = admin_script_for(CLI, PLAN, 501, Some("ABCDE12345"), true, true).unwrap();
        assert!(release.contains("codesign --verify --strict"));
        assert!(!release.contains("--desktop-dev-pin"));
    }

    #[test]
    fn protection_recovery_verifies_the_staged_identity_before_elevation() {
        let hash = "826737359c674e1b150aff29c2a42514407d918b";
        let signed = admin_script_for_action(
            CLI, &plan(PLAN), 501, Some("ABCDE12345"), true, VERSION, EngineAdminAction::Recover { dev_pin: None },
        ).unwrap();
        let exact = admin_script_for_action(
            CLI, &plan(PLAN), 501, None, false, VERSION, EngineAdminAction::Recover { dev_pin: Some(hash) },
        ).unwrap();
        for script in [&signed, &exact] {
            assert!(script.contains("--desktop-recover"));
            assert!(
                script.find("codesign --verify --strict").unwrap()
                    < script.find("admin-apply").unwrap()
            );
        }
        assert!(!signed.contains("--desktop-dev-pin"));
        assert!(exact.contains("--desktop-dev-pin \"$h\""));
        assert!(exact.contains(&format!("h='{hash}'")));
        assert!(exact.contains(&format!("previous=$(/usr/bin/tr 'A-F' 'a-f' < '{DEV_ENGINE_PIN}')")));
        assert!(!exact.contains("codesign -d"));
        assert!(exact.contains("verify_pin_path"));
        assert!(!exact.contains("/bin/mv"));
        for dev_pin in [None, Some("untrusted 'text'")] {
            assert_eq!(
                admin_script_for_action(
                    CLI, &plan(PLAN), 501, None, false, VERSION, EngineAdminAction::Recover { dev_pin },
                ),
                Err(AdminError::MissingDevPin)
            );
        }
    }

    #[test]
    fn development_recovery_requires_one_hash_and_hardened_runtime() {
        let hash = "826737359c674e1b150aff29c2a42514407d918b";
        let runtime = "CodeDirectory v=20500 size=100 flags=0x10002(adhoc,runtime)";
        let valid = format!("{runtime}\nCDHash={hash}\n");
        assert_eq!(hardened_development_pin(&valid), Ok(hash));
        assert!(hardened_development_pin(&format!("CDHash={hash}\n")).is_err());
        assert!(hardened_development_pin(&format!("{valid}CDHash={hash}\n")).is_err());
        assert!(hardened_development_pin(&valid.replace("0x10002", "0x2")).is_err());
        assert!(hardened_development_pin(&format!("{valid}CodeDirectory flags=0x2(adhoc)")).is_err());
    }

    #[test]
    fn dev_script_pins_the_bundled_cli_before_it_applies() {
        let s = admin_script(CLI, PLAN, 501, None, false).unwrap();
        let hash = s
            .find("/usr/bin/codesign -d --verbose=4 \"$d/openbox\"")
            .expect("hash read from the copy of the bundled CLI");
        let pin = s
            .find("/bin/mv -f '/Library/Application Support/OpenBox/allow-dev-engine.tmp' '/Library/Application Support/OpenBox/allow-dev-engine'")
            .expect("pin line");
        let apply = s.find("admin-apply --plan").expect("apply line");
        assert!(hash < pin && pin < apply);
        assert!(s.contains("umask 022"));
        assert!(s.contains("[ ${#h} -eq 40 ]"), "{s}");
        assert!(
            s.find(PLAN).unwrap() > apply,
            "the pin never reads the plan"
        );
        // A release build verifies its team and never pins.
        let release = admin_script(CLI, PLAN, 501, Some("ABCDE12345"), true).unwrap();
        assert!(!release.contains("allow-dev-engine"));
    }

    /// The script really runs: with codesign and the pin folder swapped for
    /// test doubles, it writes exactly the 40-digit hash, then applies.
    #[cfg(unix)]
    #[test]
    fn dev_pin_lines_run_in_sh() {
        let s = admin_script(CLI, PLAN, 501, None, false).unwrap();
        let start = s.find("h=$(").unwrap();
        let end = s.find("/bin/launchctl").unwrap();
        let dir = std::env::temp_dir().join(format!("openbox-pin-test-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(dir.join("bin")).unwrap();
        let fake = dir.join("bin/codesign");
        std::fs::write(
            &fake,
            "#!/bin/sh\necho 'Identifier=ai.openbox.cli' >&2\necho 'CDHash=826737359c674e1b150aff29c2a42514407d918b' >&2\n",
        )
        .unwrap();
        use std::os::unix::fs::PermissionsExt;
        std::fs::set_permissions(&fake, std::fs::Permissions::from_mode(0o755)).unwrap();
        let pin = dir.join("OpenBox/allow-dev-engine");
        let body = s[start..end]
            .replace("/usr/bin/codesign", &fake.display().to_string())
            .replace(DEV_ENGINE_PIN, &pin.display().to_string())
            .replace(
                "/Library/Application Support/OpenBox",
                &dir.join("OpenBox").display().to_string(),
            );
        let out = std::process::Command::new("/bin/sh")
            .args(["-c", &format!("set -eu\nd=/nonexistent\n{body}")])
            .output()
            .unwrap();
        assert!(
            out.status.success(),
            "{}",
            String::from_utf8_lossy(&out.stderr)
        );
        assert_eq!(
            std::fs::read_to_string(&pin).unwrap(),
            "826737359c674e1b150aff29c2a42514407d918b\n"
        );
        std::fs::write(&fake, "#!/bin/sh\necho 'CDHash=' >&2\n").unwrap();
        let out = std::process::Command::new("/bin/sh")
            .args(["-c", &format!("set -eu\nd=/nonexistent\n{body}")])
            .output()
            .unwrap();
        assert!(!out.status.success(), "an empty hash must stop the script");
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[test]
    fn readiness_matches_what_the_root_script_would_do() {
        let pass = |_: &str| Ok(());
        let fail = |_: &str| Err("code object is not signed at all".to_string());
        // Development build without a team: ready, no signature check.
        assert_eq!(readiness_with(None, false, fail), Ok(()));
        // Release build without a team: known up front instead of after Continue.
        assert_eq!(readiness_with(None, true, pass), Err(AdminError::NoTeamId));
        assert_eq!(
            readiness_with(Some("abc"), true, pass),
            Err(AdminError::BadTeamId)
        );
        // Release build with a team: ready only if the bundled CLI meets the requirement.
        assert_eq!(readiness_with(Some("ABCDE12345"), true, pass), Ok(()));
        assert!(matches!(
            readiness_with(Some("ABCDE12345"), true, fail),
            Err(AdminError::UnsignedCli(_))
        ));
        // The preflight checks exactly the requirement the root script embeds.
        let seen = std::cell::RefCell::new(String::new());
        readiness_with(Some("ABCDE12345"), true, |r: &str| {
            *seen.borrow_mut() = r.to_string();
            Ok(())
        })
        .unwrap();
        let script = admin_script(CLI, PLAN, 501, Some("ABCDE12345"), true).unwrap();
        assert!(script.contains(&format!("-R='{}'", seen.borrow())));
    }

    #[test]
    fn readiness_reports_a_reason_only_when_not_ready() {
        assert_eq!(
            AdminReadiness::from(Ok(())),
            AdminReadiness {
                ready: true,
                reason: None
            }
        );
        let r = AdminReadiness::from(Err(AdminError::NoTeamId));
        assert!(!r.ready);
        assert!(r.reason.unwrap().contains("no signing team"));
    }

    #[test]
    fn applescript_quoting_escapes_quotes_and_backslashes() {
        assert_eq!(applescript_string(r#"a "b" \c"#), r#""a \"b\" \\c""#);
        let src = osascript_for(&admin_script(CLI, PLAN, 501, Some("ABCDE12345"), true).unwrap());
        assert!(src.starts_with("do shell script \"set -eu"));
        assert!(src.ends_with("with administrator privileges without altering line endings"));
        assert!(src.contains(r#"subject.OU] = \"ABCDE12345\""#));
    }
}
