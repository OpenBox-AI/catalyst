//! Check the selected installation before reading a project or creating a thread.
//! Only provider-owned subscription profiles are supported by this transport.
use super::{adapters, process::Process, Profile, Provider, Reason};
use serde_json::{json, Value};
use std::path::Path;

// An app opened from the Dock gets only the system PATH. Ask the login shell, as
// a Terminal launch would, so agents find Homebrew, nvm and similar tools.
async fn login_path(shell: &Path) -> Option<String> {
    const MARK: &str = "__catalyst_path__";
    let mut cmd = crate::no_console::command(shell);
    cmd.args([
        "-ilc",
        &format!("echo {MARK}; /usr/bin/printenv PATH; echo {MARK}"),
    ]);
    let path = Process::marked_output(cmd, MARK).await.ok()?;
    (path.starts_with('/') && !path.chars().any(char::is_control)).then_some(path)
}

pub(super) async fn environment(provider: Provider) -> Vec<(String, String)> {
    use std::sync::atomic::{AtomicU8, Ordering};
    static LOGIN_PATH: tokio::sync::OnceCell<String> = tokio::sync::OnceCell::const_new();
    // A slow first start gets another try. A shell that never answers must not
    // delay every message.
    static TRIES: AtomicU8 = AtomicU8::new(0);
    let mut vars = inherited(provider);
    if cfg!(target_os = "macos") {
        let found = LOGIN_PATH
            .get_or_try_init(|| async {
                if TRIES.fetch_add(1, Ordering::Relaxed) >= 3 {
                    TRIES.store(3, Ordering::Relaxed);
                    return Err(());
                }
                let shell = std::env::var_os("SHELL").unwrap_or_else(|| "/bin/zsh".into());
                login_path(Path::new(&shell)).await.ok_or(())
            })
            .await;
        if let Ok(path) = found {
            vars.retain(|(name, _)| name != "PATH");
            vars.push(("PATH".into(), path.clone()));
        }
    }
    vars
}

fn inherited(provider: Provider) -> Vec<(String, String)> {
    let mut names = vec![
        "HOME",
        "USERPROFILE",
        "APPDATA",
        "LOCALAPPDATA",
        "SYSTEMROOT",
        "WINDIR",
        "USER",
        "LOGNAME",
        "SHELL",
        "__CF_USER_TEXT_ENCODING",
        "PATH",
        // Hooks must find the same install the app checked.
        "OPENBOX_HOME",
        "TMPDIR",
        "TEMP",
        "TMP",
        "LANG",
        "LC_ALL",
        "HTTPS_PROXY",
        "NO_PROXY",
        "https_proxy",
        "no_proxy",
        "SSL_CERT_FILE",
        "SSL_CERT_DIR",
    ];
    // Windows programs find the command interpreter, script extensions and Git
    // Bash through these. Without them an agent can't run commands or hooks.
    if cfg!(windows) {
        names.extend([
            "COMSPEC",
            "PATHEXT",
            "SYSTEMDRIVE",
            "HOMEDRIVE",
            "HOMEPATH",
            "USERNAME",
            "PROGRAMDATA",
            "PROGRAMFILES",
            "PROGRAMFILES(X86)",
            "PROGRAMW6432",
            "PROCESSOR_ARCHITECTURE",
        ]);
    }
    match provider {
        Provider::Codex => names.push("CODEX_HOME"),
        Provider::ClaudeCode => {
            names.push("CLAUDE_CONFIG_DIR");
            if cfg!(windows) {
                names.push("CLAUDE_CODE_GIT_BASH_PATH");
            }
        }
        Provider::Muse => names.extend([
            "XDG_CONFIG_HOME",
            "XDG_DATA_HOME",
            "XDG_CACHE_HOME",
            "XDG_STATE_HOME",
        ]),
    }
    let mut vars: Vec<_> = names
        .into_iter()
        .filter_map(|name| std::env::var(name).ok().map(|v| (name.into(), v)))
        .collect();
    if provider == Provider::ClaudeCode {
        vars.push(("DISABLE_AUTOUPDATER".into(), "1".into()))
    }
    // An update during a chat would change the verified program under it.
    if provider == Provider::Muse {
        vars.push(("MUSE_NO_AUTO_UPDATE".into(), "1".into()))
    }
    vars
}

// Live chats run on every platform the app ships for, in release and debug
// builds alike. The build profile must not decide this: it made every release
// refuse them (#287).
const LIVE_CHATS: bool = cfg!(any(target_os = "macos", target_os = "windows"));

fn eligible(provider: Provider, doc: &Value, live: bool) -> Result<(&str, &str), &'static str> {
    if !live {
        return Err("trial");
    }
    let source = match (provider, doc["runtime_source"].as_str()) {
        (_, Some("external-verified")) => "external-verified",
        (Provider::Codex, Some("bundled")) => "bundled",
        _ => return Err("source"),
    };
    // The version pins the selected installation across turns, not a release list.
    let version = doc["version"]
        .as_str()
        .filter(|v| !v.trim().is_empty())
        .ok_or("the installed version")?;
    Ok((version, source))
}

struct Probe {
    args: &'static [&'static str],
    required: &'static [&'static str],
    capability: &'static str,
}

fn probes(provider: Provider) -> &'static [Probe] {
    match provider {
        Provider::ClaudeCode => &[
            Probe {
                args: &["--help"],
                required: &[
                    "--print",
                    "--verbose",
                    "--input-format",
                    "--output-format",
                    "stream-json",
                    "--include-partial-messages",
                    "--permission-prompt-tool",
                    "--session-id",
                ],
                capability: "Claude Code streaming and permission prompts",
            },
            Probe {
                args: &["auth", "status", "--help"],
                required: &["auth", "status", "--json"],
                capability: "Claude Code account status in JSON",
            },
        ],
        Provider::Codex => &[Probe {
            args: &["app-server", "--help"],
            required: &["app-server"],
            capability: "Codex App Server",
        }],
        Provider::Muse => &[Probe {
            args: &["acp", "--help"],
            required: &["acp", "--trust-workspace", "--provider"],
            capability: "Muse ACP with workspace trust and provider selection",
        }],
    }
}

impl Probe {
    fn check(&self, help: &str) -> Result<(), &'static str> {
        // Claude also documents --permission-prompt-tool in another option's
        // description. Match entire tokens, including those in parentheses.
        let words = help.split(|c: char| !c.is_ascii_alphanumeric() && !matches!(c, '-' | '_'));
        if self
            .required
            .iter()
            .all(|key| words.clone().any(|word| word == *key))
        {
            Ok(())
        } else {
            Err(self.capability)
        }
    }
}

// No project, prompt or session. The adapter must still negotiate the live
// protocol and verify account identity before accepting user input.
async fn capabilities(
    provider: Provider,
    exe: &Path,
    vars: &[(String, String)],
) -> Result<(), &'static str> {
    let neutral = tempfile::tempdir().map_err(|_| "the installed CLI")?;
    for probe in probes(provider) {
        let mut cmd = crate::no_console::command(exe);
        cmd.env_clear()
            .envs(vars.iter().cloned())
            .current_dir(neutral.path())
            .args(probe.args);
        let output = Process::help_output(cmd)
            .await
            .map_err(|_| probe.capability)?;
        probe.check(std::str::from_utf8(&output).map_err(|_| probe.capability)?)?;
    }
    Ok(())
}

pub(super) async fn support(app: &tauri::AppHandle, provider: Provider) -> Value {
    let Ok((exe, doc)) = crate::provider_session::inspect_runtime(app, provider.key()).await else {
        return json!({"provider": provider.key(), "installed": false, "ok": false, "missing": (!LIVE_CHATS).then_some("trial")});
    };
    let result = match eligible(provider, &doc, LIVE_CHATS) {
        Ok(_) => capabilities(provider, &exe, &environment(provider).await).await,
        Err(reason) => Err(reason),
    };
    json!({"provider": provider.key(), "installed": true, "version": doc["version"].as_str(), "source": doc["runtime_source"].as_str(), "ok": result.is_ok(), "missing": result.err()})
}

fn label(value: &Value) -> Result<String, Reason> {
    let v = value
        .as_str()
        .filter(|x| !x.trim().is_empty() && x.len() < 512 && !x.chars().any(char::is_control))
        .ok_or(Reason::AccountChanged)?;
    Ok(v.to_owned())
}

fn claude(doc: &Value) -> Result<(String, String), Reason> {
    if doc["loggedIn"] != true
        || doc["authMethod"] != "claude.ai"
        || doc["apiProvider"] != "firstParty"
        || doc["subscriptionType"] != "team"
    {
        return Err(Reason::UnknownBilling);
    }
    let email = label(&doc["email"])?;
    let org = label(&doc["orgId"])?;
    Ok((
        format!("Claude Team · {email}"),
        json!([email, org]).to_string(),
    ))
}

async fn codex(child: &mut Process) -> Result<(String, String), Reason> {
    let mut id = 1;
    let mut request = json!({"method":"initialize","id":id,"params":{"clientInfo":{"name":"openbox","version":env!("CARGO_PKG_VERSION")}}});
    loop {
        child
            .send(request.to_string().as_bytes())
            .await
            .map_err(|_| Reason::Unavailable)?;
        let frame: Value = loop {
            let bytes = child.read().await.map_err(|_| Reason::Unavailable)?;
            let v: Value = serde_json::from_slice(&bytes).map_err(|_| Reason::Protocol)?;
            if v.get("id").is_some() {
                break v;
            }
        };
        if frame["id"] != id || !frame["result"].is_object() {
            return Err(Reason::Protocol);
        }
        if id == 2 {
            let result = &frame["result"];
            let key = adapters::account_identity(result)?;
            let email = label(&result["account"]["email"])?;
            let plan = label(&result["account"]["planType"])?;
            return Ok((format!("ChatGPT {plan} · {email}"), key));
        }
        child
            .send(br#"{"method":"initialized","params":{}}"#)
            .await
            .map_err(|_| Reason::Unavailable)?;
        id = 2;
        request = json!({"method":"account/read","id":id,"params":{"refreshToken":false}});
    }
}

pub(super) async fn account(
    provider: Provider,
    exe: &Path,
    vars: &[(String, String)],
) -> Result<(String, String), Reason> {
    let neutral = tempfile::tempdir().map_err(|_| Reason::Unavailable)?;
    let mut cmd = crate::no_console::command(exe);
    cmd.env_clear()
        .envs(vars.iter().cloned())
        .current_dir(neutral.path());
    match provider {
        Provider::Codex => cmd.arg("app-server"),
        Provider::ClaudeCode => cmd.args(["auth", "status", "--json"]),
        Provider::Muse => return Err(Reason::UnknownBilling),
    };
    let mut child = Process::spawn(cmd).await.map_err(|_| Reason::Unavailable)?;
    let result = if provider == Provider::Codex {
        codex(&mut child).await
    } else {
        child
            .status_document()
            .await
            .map_err(|_| Reason::Unavailable)
            .and_then(|doc| claude(&doc))
    };
    child.stop().await;
    result
}

fn verify_engine(status: &Value) -> Result<(), Reason> {
    // The bundled CLI checks managed hook targets and the installed digests,
    // including companions and approval continuity. Never apply an update here.
    if status["state"] == "current" {
        Ok(())
    } else {
        Err(Reason::EngineMismatch)
    }
}

pub(super) async fn inspect(
    app: &tauri::AppHandle,
    provider: Provider,
    reference: Option<&str>,
) -> Result<Profile, Reason> {
    if reference.is_some() {
        return Err(Reason::UnsafeResume);
    }
    let (executable, doc) = crate::provider_session::inspect_runtime(app, provider.key())
        .await
        .map_err(|_| Reason::Unavailable)?;
    let (agent_version, source) =
        eligible(provider, &doc, LIVE_CHATS).map_err(|_| Reason::Unqualified)?;
    if doc["auth_mode"] == "signed_out" {
        return Err(Reason::AccountChanged);
    }
    if doc["auth_mode"] != "subscription" {
        return Err(Reason::UnknownBilling);
    }
    let engine = crate::setup::inspect_managed_engine(app)
        .await
        .map_err(|_| Reason::EngineMismatch)?;
    verify_engine(&engine)?;
    let account_generation = label(&doc["account_generation"])?;
    let env = environment(provider).await;
    capabilities(provider, &executable, &env)
        .await
        .map_err(|_| Reason::Unqualified)?;
    // ACP has no account/read. Bind the subscription verified by the CLI
    // to the same profile generation rechecked before launch and each turn.
    let (account, identity) = if provider == Provider::Muse {
        if std::env::var_os("META_API_KEY").is_some() {
            return Err(Reason::UnknownBilling);
        }
        ("Muse Code subscription".into(), account_generation.clone())
    } else {
        account(provider, &executable, &env).await?
    };
    let mut items = vec!["catalog".to_owned(), "cancel".to_owned()];
    if provider == Provider::Codex {
        items.push("reload".into())
    }
    Ok(Profile {
        agent_version: agent_version.into(),
        source: source.into(),
        executable,
        account,
        identity,
        account_generation,
        api_billing: Some(false),
        sign_in: false,
        items,
        env,
        resume: None,
        #[cfg(test)]
        args: vec![],
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[tokio::test]
    #[ignore = "manual local CLI help check without a project or prompt"]
    async fn installed_agent_help() {
        let provider = match std::env::var("OPENBOX_TEST_AGENT").unwrap().as_str() {
            "claude-code" => Provider::ClaudeCode,
            "codex" => Provider::Codex,
            "muse" => Provider::Muse,
            _ => panic!("unknown agent"),
        };
        let exe = std::path::PathBuf::from(std::env::var_os("OPENBOX_TEST_AGENT_BIN").unwrap());
        assert!(exe.is_absolute());
        capabilities(provider, &exe, &environment(provider).await)
            .await
            .unwrap();
    }

    #[test]
    fn only_current_managed_engines_enable_live_runs() {
        assert_eq!(verify_engine(&json!({"state":"current"})), Ok(()));
        for state in ["available", "updating", "recovery", "blocked", "unmanaged", "unknown"] {
            assert_eq!(
                verify_engine(&json!({"state":state})),
                Err(Reason::EngineMismatch)
            );
        }
        assert_eq!(verify_engine(&Value::Null), Err(Reason::EngineMismatch));
    }

    #[test]
    fn only_verified_subscription_profiles_are_eligible() {
        let mut status = json!({"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","subscriptionType":"team","email":"test@example.invalid","orgId":"test"});
        assert!(claude(&status).is_ok());
        status["authMethod"] = json!("api_key");
        assert_eq!(claude(&status).err(), Some(Reason::UnknownBilling));
    }

    #[cfg(windows)]
    #[test]
    fn windows_agents_can_find_the_command_interpreter() {
        let vars = inherited(Provider::ClaudeCode);
        for name in ["SYSTEMROOT", "COMSPEC", "PATHEXT"] {
            assert!(vars.iter().any(|(key, _)| key == name), "{name}");
        }
    }

    #[test]
    fn agents_do_not_update_themselves_during_a_chat() {
        for (provider, name) in [
            (Provider::ClaudeCode, "DISABLE_AUTOUPDATER"),
            (Provider::Muse, "MUSE_NO_AUTO_UPDATE"),
        ] {
            assert!(inherited(provider).contains(&(name.into(), "1".into())));
        }
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn login_path_ignores_profile_output_and_failures() {
        use std::os::unix::fs::PermissionsExt;
        let dir = tempfile::tempdir().unwrap();
        let shell = |name: &str, body: &str| {
            let path = dir.path().join(name);
            std::fs::write(&path, format!("#!/bin/sh\n{body}\n")).unwrap();
            std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o700)).unwrap();
            path
        };
        let noisy = shell(
            "noisy",
            "echo welcome\nsleep 30 &\nPATH=/opt/tools/bin:$PATH; export PATH\neval \"$2\"\necho bye",
        );
        let found = login_path(&noisy).await.unwrap();
        assert!(found.starts_with("/opt/tools/bin:"), "{found}");
        assert_eq!(login_path(&shell("broken", "exit 1")).await, None);
        assert_eq!(login_path(&shell("empty", "echo hello")).await, None);
    }

    // Also run with --release: only there would a debug-only gate show.
    #[test]
    fn the_target_decides_live_chats_not_the_build_profile() {
        let doc = json!({"version":"2.1.326","runtime_source":"external-verified"});
        let expected = if ["macos", "windows"].contains(&std::env::consts::OS) {
            Ok(("2.1.326", "external-verified"))
        } else {
            Err("trial")
        };
        assert_eq!(eligible(Provider::ClaudeCode, &doc, LIVE_CHATS), expected);
    }

    #[test]
    fn version_is_an_identity_not_a_release_gate() {
        for provider in [Provider::ClaudeCode, Provider::Codex, Provider::Muse] {
            for version in ["0.1.0", "2.1.352", "0.180.0-alpha.5.1", "1.5.5", "2030.4.0"] {
                let mut doc = json!({"version":version,"runtime_source":"external-verified"});
                assert_eq!(
                    eligible(provider, &doc, true),
                    Ok((version, "external-verified"))
                );
                assert_eq!(eligible(provider, &doc, false), Err("trial"));
                doc["runtime_source"] = json!("external");
                assert_eq!(eligible(provider, &doc, true), Err("source"));
                doc["runtime_source"] = json!("bundled");
                assert_eq!(
                    eligible(provider, &doc, true).is_ok(),
                    provider == Provider::Codex
                );
            }
        }
    }

    #[test]
    fn requires_all_native_options_without_matching_prefixes() {
        let cases = [
            (Provider::ClaudeCode, 0, "-p, --print --verbose --input-format <format> --output-format (stream-json) --include-partial-messages --permission-prompts (host or --permission-prompt-tool) --session-id <uuid>"),
            (Provider::ClaudeCode, 1, "Usage: claude auth status [options]\n  --json"),
            (Provider::Codex, 0, "Usage: codex app-server [OPTIONS] [COMMAND]"),
            (Provider::Muse, 0, "Usage: muse acp [--provider <PROVIDER>]\n  --trust-workspace"),
        ];
        for (provider, index, help) in cases {
            let probe = &probes(provider)[index];
            assert_eq!(probe.check(help), Ok(()));
            for key in probe.required {
                assert_eq!(
                    probe.check(&help.replace(key, &format!("{key}-other"))),
                    Err(probe.capability)
                );
            }
        }
    }
}
