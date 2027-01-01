//! What the shared source asks about setup.
use crate::AppHandle;
use serde_json::Value;

pub fn ready(app: &AppHandle) -> bool {
    (app.installation().ready)()
}
/// This app starts no setup of its own while chats are open, and `ready`
/// already says no while another program's is running.
pub fn active(_: &AppHandle) -> bool {
    false
}
pub fn cleanup_started(_: &AppHandle) -> bool {
    false
}
/// Held while the shared source uses the installation.
pub(crate) struct Operation;
pub(crate) fn ordinary_operation(app: &AppHandle) -> Result<Operation, String> {
    ready(app)
        .then_some(Operation)
        .ok_or_else(|| "Setup is applying or restoring changes".into())
}

/// Whether the protection hooks run is the one this app's CLI expects.
pub(crate) async fn inspect_managed_engine(app: &AppHandle) -> Result<Value, String> {
    let program = &app.installation().program()?;
    let result =
        crate::install::document(program, &["setup", "managed-engine", "--json"], None).await?;
    if result["schema_version"] != 1 || result["event"] != "result" || result["ok"] != true {
        return Err("Setup managed-engine did not acknowledge success".into());
    }
    Ok(result["managed_engine"].clone())
}
