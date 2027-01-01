//! Which program a chat with this agent runs, as the CLI verified it.
use crate::AppHandle;
use serde_json::{json, Value};
use std::path::PathBuf;

pub(crate) async fn inspect_runtime(
    app: &AppHandle,
    provider: &str,
) -> Result<(PathBuf, Value), String> {
    let doc = crate::install::document(
        &app.installation().program()?,
        &["setup", "runtime", "--json"],
        Some(json!({"action":"inspect","provider":provider})),
    )
    .await?;
    if doc["schema_version"] != 1 || !doc["event"].is_null() {
        return Err("The bundled agent operation returned no result.".into());
    }
    Ok((program(&doc, provider)?, doc))
}

/// It must answer for this agent, and name a pinned copy: Catalyst's own or
/// the developer's verified install.
fn program(doc: &Value, provider: &str) -> Result<PathBuf, String> {
    let pinned = matches!(
        doc["runtime_source"].as_str(),
        Some("bundled" | "external-verified")
    );
    if doc["provider"] != provider || doc["surface"] != "bundled" || !pinned {
        return Err("The coding session did not match the requested provider and surface.".into());
    }
    doc["executable"]
        .as_str()
        .map(PathBuf::from)
        .filter(|path| path.is_absolute())
        .ok_or_else(|| "The bundled agent operation returned no valid executable.".into())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_a_pinned_copy_of_the_asked_agent_is_run() {
        let good = json!({"provider":"codex","surface":"bundled","runtime_source":"external-verified","executable":"/opt/codex"});
        assert!(program(&good, "codex").is_ok());
        assert!(program(&good, "muse").is_err());
        for (key, value) in [
            ("surface", json!("cli")),
            ("runtime_source", json!("external")),
            ("executable", json!("codex")),
            ("executable", json!(null)),
        ] {
            let mut doc = good.clone();
            doc[key] = value;
            assert!(program(&doc, "codex").is_err(), "{doc}");
        }
    }
}
