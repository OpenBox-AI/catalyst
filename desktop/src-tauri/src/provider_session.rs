//! Launches an official bundled agent in the platform terminal. OpenBox's
//! sidecar validates the bundled executable and keeps the protection receipt.

use std::path::{Path, PathBuf};
use std::sync::Arc;

use serde::Serialize;
use serde_json::{json, Value};
use tauri::Manager;

const PROVIDERS: [&str; 3] = ["claude-code", "codex", "muse"];

#[derive(Serialize)]
pub struct Attempt {
    attempt: String,
    workspace: PathBuf,
}

#[derive(Serialize)]
pub struct Proof {
    verified: bool,
    session_id: Option<String>,
}

async fn protection_command(app: &tauri::AppHandle, input: Value) -> Result<Value, String> {
    setup_document(app, "protection-attempt", input).await
}

pub(crate) async fn inspect_runtime(
    app: &tauri::AppHandle,
    provider: &str,
) -> Result<(PathBuf, Value), String> {
    let doc = setup_document(
        app,
        "runtime",
        json!({"action":"inspect","provider":provider}),
    )
    .await?;
    Ok((session_program(&doc, provider)?, doc))
}

async fn setup_document(app: &tauri::AppHandle, verb: &str, input: Value) -> Result<Value, String> {
    let runner = app.state::<Arc<crate::cli::Runner>>();
    let program = crate::install::app_paths(app)?.bundled_cli;
    let cmd = crate::argv::Command {
        argv: ["setup", verb, "--json"].map(String::from).to_vec(),
        mutating: matches!(input["action"].as_str(), Some("start" | "cancel")),
    };
    let mut document = None;
    let mut problem = None;
    let exit = runner
        .run(&program, &cmd, Some(input.to_string()), |line| {
            if let Ok(doc) = serde_json::from_str::<Value>(&line) {
                if doc["event"] == "error" {
                    problem = doc["message"].as_str().map(String::from);
                } else if doc["schema_version"] == 1 && doc["event"].is_null() {
                    document = Some(doc);
                }
            }
        })
        .await
        .map_err(|e| e.to_string())?;
    if exit.code != Some(0) {
        return Err(problem.unwrap_or_else(|| "The bundled agent operation failed.".into()));
    }
    document.ok_or_else(|| "The bundled agent operation returned no result.".into())
}

fn checked_attempt(attempt: &str) -> Result<&str, String> {
    if (16..=64).contains(&attempt.len())
        && attempt.bytes().all(|b| b.is_ascii_hexdigit() || b == b'-')
    {
        return Ok(attempt);
    }
    Err("Invalid protection test attempt.".into())
}

fn path_from(document: &Value, field: &str) -> Result<PathBuf, String> {
    document[field]
        .as_str()
        .map(PathBuf::from)
        .filter(|p| p.is_absolute())
        .ok_or_else(|| format!("The bundled agent operation returned no valid {field}."))
}

/// The program a coding session opens, from the sidecar's runtime document. It
/// must answer for the requested provider on the bundled surface and name a
/// pinned runtime: OpenBox's verified copy or the developer's verified install.
fn session_program(document: &Value, provider: &str) -> Result<PathBuf, String> {
    if document["provider"] != provider {
        return Err("The coding session did not match the requested provider and surface.".into());
    }
    pinned_program(document)
}

fn pinned_program(document: &Value) -> Result<PathBuf, String> {
    let pinned = matches!(
        document["runtime_source"].as_str(),
        Some("bundled" | "external-verified")
    );
    if document["surface"] != "bundled" || !pinned {
        return Err("The coding session did not match the requested provider and surface.".into());
    }
    path_from(document, "executable")
}

/// Explicit terminal launch may select a verified installation for later use.
pub(crate) async fn verified_program(
    app: &tauri::AppHandle,
    provider: &str,
) -> Result<PathBuf, String> {
    let document = protection_command(
        app,
        json!({"action":"runtime", "provider":provider, "surface":"bundled"}),
    )
    .await?;
    session_program(&document, provider)
}

#[tauri::command]
pub async fn launch_bundled_agent(
    app: tauri::AppHandle,
    provider: String,
    workspace: Option<PathBuf>,
    external: bool,
) -> Result<Option<Attempt>, String> {
    let _workflow = crate::setup::ordinary_operation(&app)?;
    if !crate::setup::ready(&app) || crate::setup::cleanup_started(&app) {
        return Err("Finish setup before opening a coding session.".into());
    }
    if !PROVIDERS.contains(&provider.as_str()) || (external && workspace.is_some()) {
        return Err("Invalid coding session request.".into());
    }
    crate::setup::ensure_cleanup_ready(&app).await?;
    crate::install::require_provider_runtime_compatible(&app).await?;
    if let Some(workspace) = workspace {
        if !workspace.is_absolute() || !workspace.is_dir() {
            return Err("Choose an existing workspace folder.".into());
        }
        let program = verified_program(&app, &provider).await?;
        open_console(&app, program, workspace, None).await?;
        return Ok(None);
    }
    let surface = if external { "external" } else { "bundled" };
    let document = protection_command(
        &app,
        json!({"action":"start", "provider":provider, "surface":surface}),
    )
    .await?;
    let token = checked_attempt(document["attempt"].as_str().unwrap_or_default())?.to_owned();
    let result = async {
        if document["surface"] != surface || document["provider"] != provider {
            return Err("The agent test did not match the requested provider and surface.".into());
        }
        let workspace = path_from(&document, "workspace")?;
        if !external {
            let program = session_program(&document, &provider)?;
            open_console(&app, program, workspace.clone(), Some(token.clone())).await?;
        }
        Ok(Some(Attempt {
            attempt: token.clone(),
            workspace,
        }))
    }
    .await;
    if result.is_err() {
        let _ = protection_command(&app, json!({"action":"cancel","attempt":token})).await;
    }
    result
}

#[tauri::command]
pub async fn bundled_protection_status(
    app: tauri::AppHandle,
    attempt: String,
) -> Result<Proof, String> {
    let _workflow = crate::setup::ordinary_operation(&app)?;
    let attempt = checked_attempt(&attempt)?;
    let doc = protection_command(&app, json!({"action":"status", "attempt":attempt})).await?;
    let session_id = doc["session_id"]
        .as_str()
        .filter(|s| !s.is_empty())
        .map(String::from);
    Ok(Proof {
        verified: doc["verified"] == true && session_id.is_some(),
        session_id,
    })
}

#[tauri::command]
pub async fn restart_bundled_protection(
    app: tauri::AppHandle,
    attempt: String,
) -> Result<(), String> {
    let _workflow = crate::setup::ordinary_operation(&app)?;
    let attempt = checked_attempt(&attempt)?;
    crate::setup::ensure_cleanup_ready(&app).await?;
    crate::install::require_provider_runtime_compatible(&app).await?;
    let doc = protection_command(&app, json!({"action":"restart", "attempt":attempt})).await?;
    if doc["attempt"] != attempt || doc["surface"] != "bundled" {
        return Err("The active bundled test could not be reopened.".into());
    }
    let program = pinned_program(&doc)?;
    let workspace = path_from(&doc, "workspace")?;
    open_console(&app, program, workspace, Some(attempt.to_owned())).await
}

#[tauri::command]
pub async fn cancel_bundled_protection(
    app: tauri::AppHandle,
    attempt: String,
) -> Result<(), String> {
    let _workflow = crate::setup::ordinary_operation(&app)?;
    let attempt = checked_attempt(&attempt)?;
    protection_command(&app, json!({"action":"cancel", "attempt":attempt})).await?;
    Ok(())
}

async fn open_console(
    app: &tauri::AppHandle,
    program: PathBuf,
    workspace: PathBuf,
    attempt: Option<String>,
) -> Result<(), String> {
    let data = app.path().app_data_dir().map_err(|e| e.to_string())?;
    tauri::async_runtime::spawn_blocking(move || {
        launch(&data, &program, &workspace, attempt.as_deref())
    })
    .await
    .map_err(|e| e.to_string())?
}

#[cfg(windows)]
fn launch(_: &Path, program: &Path, workspace: &Path, attempt: Option<&str>) -> Result<(), String> {
    use std::os::windows::process::CommandExt;
    const CREATE_NEW_CONSOLE: u32 = 0x0000_0010;
    let mut child = std::process::Command::new(program);
    child
        .creation_flags(CREATE_NEW_CONSOLE)
        .current_dir(workspace)
        .envs([("DISABLE_AUTOUPDATER", "1"), ("MUSE_NO_AUTO_UPDATE", "1")]);
    match attempt {
        Some(attempt) => child.env("OPENBOX_PROTECTION_ATTEMPT", attempt),
        None => child.env_remove("OPENBOX_PROTECTION_ATTEMPT"),
    };
    child
        .spawn()
        .map_err(|e| format!("Could not open the coding session: {e}"))?;
    Ok(())
}

#[cfg(any(target_os = "macos", test))]
fn shell_quote(value: &str) -> String {
    format!("'{}'", value.replace('\'', "'\"'\"'"))
}

/// The Terminal script for a coding session. It sets OpenBox's profile and the
/// protection attempt, and leaves PATH as the developer's login shell has it.
#[cfg(target_os = "macos")]
fn terminal_script(
    program: &Path,
    workspace: &Path,
    attempt: Option<&str>,
) -> Result<String, String> {
    fn quote_path(path: &Path) -> Result<String, &'static str> {
        path.to_str()
            .map(shell_quote)
            .ok_or("The coding session path is not valid UTF-8.")
    }

    let program = quote_path(program)?;
    let workspace = quote_path(workspace)?;
    let profile = [
        "OPENBOX_HOME",
        "CLAUDE_CONFIG_DIR",
        "CODEX_HOME",
        "XDG_CONFIG_HOME",
    ]
    .map(|key| match std::env::var(key) {
        Ok(value) => format!("export {key}={}\n", shell_quote(&value)),
        Err(_) => format!("unset {key}\n"),
    })
    .concat();
    Ok(format!(
        "#!/bin/sh\n/usr/bin/unlink \"$0\"\ncd -- {workspace} || exit 1\n{profile}export DISABLE_AUTOUPDATER=1 MUSE_NO_AUTO_UPDATE=1\n{}exec {program}\n",
        attempt
            .map(|value| format!("export OPENBOX_PROTECTION_ATTEMPT={}\n", shell_quote(value)))
            .unwrap_or_else(|| "unset OPENBOX_PROTECTION_ATTEMPT\n".into())
    ))
}

#[cfg(target_os = "macos")]
fn launch(
    data: &Path,
    program: &Path,
    workspace: &Path,
    attempt: Option<&str>,
) -> Result<(), String> {
    use std::io::Write;
    use std::os::unix::fs::OpenOptionsExt;

    let dir = data.join("agent-launches");
    std::fs::create_dir_all(&dir).map_err(|e| e.to_string())?;
    let path = dir.join(format!("{}.command", uuid::Uuid::new_v4()));
    let script = terminal_script(program, workspace, attempt)?;
    let result = (|| -> Result<(), String> {
        let mut file = std::fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .mode(0o700)
            .open(&path)
            .map_err(|e| e.to_string())?;
        file.write_all(script.as_bytes())
            .map_err(|e| e.to_string())?;
        drop(file);
        let status = std::process::Command::new("/usr/bin/open")
            .args(["-b", "com.apple.Terminal"])
            .arg(&path)
            .status()
            .map_err(|e| e.to_string())?;
        if !status.success() {
            return Err("Terminal could not open the coding session.".into());
        }
        Ok(())
    })();
    if result.is_err() {
        let _ = std::fs::remove_file(&path);
    }
    result
}

#[cfg(not(any(target_os = "macos", windows)))]
fn launch(_: &Path, _: &Path, _: &Path, _: Option<&str>) -> Result<(), String> {
    Err("This platform cannot open bundled coding sessions.".into())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn launcher_quotes_shell_metacharacters() {
        assert_eq!(shell_quote("/tmp/a'b$HOME"), "'/tmp/a'\"'\"'b$HOME'");
    }

    #[test]
    fn a_session_opens_only_the_pinned_runtime_it_asked_for() {
        let doc = |provider: &str, surface: &str, source: &str| {
            json!({"provider": provider, "surface": surface, "runtime_source": source,
                "executable": "/Users/dev/.local/share/claude/versions/2.1.340"})
        };
        for source in ["bundled", "external-verified"] {
            assert!(session_program(&doc("claude-code", "bundled", source), "claude-code").is_ok());
        }
        for (provider, surface, source) in [
            ("codex", "bundled", "bundled"),
            ("claude-code", "external", "bundled"),
            ("claude-code", "bundled", "external"),
            ("claude-code", "bundled", ""),
        ] {
            assert!(session_program(&doc(provider, surface, source), "claude-code").is_err());
        }
        let relative = json!({"provider": "muse", "surface": "bundled",
            "runtime_source": "bundled", "executable": "muse"});
        assert!(session_program(&relative, "muse").is_err());
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn a_session_keeps_the_developers_path() {
        use std::os::unix::fs::PermissionsExt;
        let dir = tempfile::tempdir().unwrap();
        let workspace = dir.path().join("work ' $HOME");
        std::fs::create_dir(&workspace).unwrap();
        let program = dir.path().join("agent");
        std::fs::write(&program, "#!/bin/sh\nprintf '%s|%s' \"$PWD\" \"$PATH\"\n").unwrap();
        std::fs::set_permissions(&program, std::fs::Permissions::from_mode(0o700)).unwrap();
        let script = terminal_script(&program, &workspace, None).unwrap();
        assert!(!script.contains("PATH="), "{script}");
        let file = dir.path().join("session.command");
        std::fs::write(&file, script).unwrap();
        let out = std::process::Command::new("/bin/sh")
            .arg(&file)
            .env("PATH", "/developer/tools:/usr/bin:/bin")
            .output()
            .unwrap();
        assert!(
            out.status.success(),
            "{}",
            String::from_utf8_lossy(&out.stderr)
        );
        assert_eq!(
            String::from_utf8(out.stdout).unwrap(),
            format!("{}|/developer/tools:/usr/bin:/bin", workspace.display())
        );
    }

    #[test]
    fn protection_attempt_must_be_filename_safe() {
        assert!(checked_attempt("fb991c9b52a45ebedc85a10e842471cb").is_ok());
        assert!(checked_attempt("../fb991c9b52a45ebedc85a10e842471cb").is_err());
    }
}
