//! The two copies of the CLI, and one bounded way to ask either a question.
use crate::AppHandle;
use serde_json::Value;
use std::{
    path::{Path, PathBuf},
    process::Stdio,
    time::Duration,
};
use tokio::io::{AsyncReadExt, AsyncWriteExt};

const LIMIT: u64 = 1024 * 1024;

pub(crate) struct Paths {
    pub bundled_cli: PathBuf,
}
pub(crate) fn app_paths(app: &AppHandle) -> Result<Paths, String> {
    Ok(Paths {
        bundled_cli: app.installation().program()?,
    })
}

/// The last document a command printed, once it ended well. The child is ended
/// with the request, so a deadline above this one leaves nothing running.
pub(crate) async fn document(
    program: &Path,
    args: &[&str],
    input: Option<Value>,
) -> Result<Value, String> {
    let failed = |_| "The Catalyst command-line helper could not be read.".to_owned();
    let work = async {
        let mut child = tokio::process::Command::from(crate::no_console::command(program))
            .args(args)
            .stdin(if input.is_some() {
                Stdio::piped()
            } else {
                Stdio::null()
            })
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .kill_on_drop(true)
            .spawn()
            .map_err(failed)?;
        if let Some(mut stdin) = child.stdin.take() {
            let text = input.unwrap_or_default().to_string();
            stdin.write_all(text.as_bytes()).await.map_err(failed)?;
        }
        let mut bytes = zeroize::Zeroizing::new(Vec::new());
        let stdout = child.stdout.take().expect("stdout is piped");
        stdout
            .take(LIMIT + 1)
            .read_to_end(&mut bytes)
            .await
            .map_err(failed)?;
        let status = child.wait().await.map_err(failed)?;
        let mut last = Value::Null;
        for line in bytes.split(|b| *b == b'\n') {
            let Ok(doc) = serde_json::from_slice::<Value>(line) else {
                continue;
            };
            if doc["event"] == "error" {
                let message = doc["message"].as_str().unwrap_or("The request failed.");
                return Err(message.to_owned());
            }
            last = doc;
        }
        if bytes.len() as u64 > LIMIT || !status.success() || last.is_null() {
            return Err("The Catalyst command-line helper returned no result.".into());
        }
        Ok(last)
    };
    tokio::time::timeout(Duration::from_secs(10), work)
        .await
        .unwrap_or_else(|_| Err("The Catalyst command-line helper did not answer.".into()))
}

async fn manifest(program: &Path) -> Option<String> {
    let doc = document(program, &["version", "--json"], None).await.ok()?;
    let digest = doc["provider_runtime_manifest_sha256"].as_str()?;
    let known = digest.len() == 64
        && digest
            .bytes()
            .all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'));
    (doc["schema_version"] == 1 && known).then(|| digest.to_owned())
}

/// Hooks and this app must agree on which agents are bundled.
pub(crate) async fn require_provider_runtime_compatible(app: &AppHandle) -> Result<(), String> {
    let installation = app.installation();
    let expected = manifest(&installation.program()?)
        .await
        .ok_or("This Catalyst app has no compatible bundled runtime manifest.")?;
    if installation.stable != installation.program()?
        && manifest(&installation.stable).await.as_deref() != Some(expected.as_str())
    {
        return Err("Update the Catalyst command-line helper to use bundled agents.".into());
    }
    Ok(())
}
