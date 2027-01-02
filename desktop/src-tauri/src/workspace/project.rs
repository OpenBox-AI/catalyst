//! A folder choice identifies a working directory. It conveys no project trust.
use super::Reason;
use same_file::Handle;
use std::{collections::VecDeque, fs, path::PathBuf};
use tauri_plugin_dialog::DialogExt;

const MAX_SELECTIONS: usize = 32;

#[derive(Default)]
pub(super) struct Projects(VecDeque<Entry>);

struct Entry {
    owner: String,
    token: String,
    selection: Selection,
}

pub(super) struct Selection {
    original: PathBuf,
    canonical: PathBuf,
    // Keep the directory open so a reused inode cannot revive an old choice.
    identity: Handle,
}

pub(super) async fn pick(window: &tauri::WebviewWindow) -> Result<Option<Selection>, ()> {
    let (sender, receiver) = tokio::sync::oneshot::channel();
    window
        .dialog()
        .file()
        .set_parent(window)
        .set_title("Choose project folder")
        .pick_folder(move |folder| {
            let _ = sender.send(folder);
        });
    let Some(folder) = receiver.await.map_err(|_| ())? else {
        return Ok(None);
    };
    let path = folder.into_path().map_err(|_| ())?;
    tokio::task::spawn_blocking(move || select(path))
        .await
        .map_err(|_| ())?
        .map(Some)
}

// Resolve the reference afresh. Cached session lists may be stale or contain
// restored history. Never consume a working directory from the webview.
pub(super) async fn recorded(app: &tauri::AppHandle, reference: &str) -> Result<Selection, Reason> {
    use std::process::Stdio;
    use tokio::io::AsyncReadExt;

    let _operation = crate::setup::ordinary_operation(app).map_err(|_| Reason::Busy)?;
    if !crate::setup::ready(app) || crate::setup::active(app) || crate::setup::cleanup_started(app)
    {
        return Err(Reason::Unavailable);
    }
    let cmd =
        crate::argv::validate(&["session", "show", "--session-ref", reference].map(String::from))
            .map_err(|_| Reason::Invalid)?;
    let program = crate::install::app_paths(app)
        .map_err(|_| Reason::Unavailable)?
        .bundled_cli;
    // Unlike streaming CLI output, this lookup needs one bounded document and
    // must terminate the sidecar if the selection deadline expires.
    let mut child = tokio::process::Command::from(crate::no_console::command(program))
        .args(cmd.argv)
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .kill_on_drop(true)
        .spawn()
        .map_err(|_| Reason::Unavailable)?;
    const LIMIT: usize = 1024 * 1024;
    let mut bytes = zeroize::Zeroizing::new(Vec::new());
    child
        .stdout
        .take()
        .ok_or(Reason::Unavailable)?
        .take((LIMIT + 1) as u64)
        .read_to_end(&mut bytes)
        .await
        .map_err(|_| Reason::Unavailable)?;
    if bytes.len() > LIMIT
        || !child
            .wait()
            .await
            .map_err(|_| Reason::Unavailable)?
            .success()
    {
        return Err(Reason::ProjectChanged);
    }
    let path = recorded_root(reference, &bytes).ok_or(Reason::ProjectChanged)?;
    tokio::task::spawn_blocking(move || select(path))
        .await
        .map_err(|_| Reason::Unavailable)?
        .map_err(|_| Reason::ProjectChanged)
}

fn recorded_root(reference: &str, bytes: &[u8]) -> Option<PathBuf> {
    #[derive(serde::Deserialize)]
    struct Session {
        schema_version: u32,
        session_ref: String,
        project_root: String,
        #[serde(default)]
        archived: bool,
        backup_id: Option<String>,
        index: Option<serde::de::IgnoredAny>,
    }
    let session: Session = serde_json::from_slice(bytes).ok()?;
    if session.schema_version != 1
        || session.session_ref != reference
        || session.archived
        || session.backup_id.is_some()
        || session.index.is_some()
        || session.project_root.trim().is_empty()
    {
        return None;
    }
    let path = PathBuf::from(session.project_root);
    path.is_absolute().then_some(path)
}

pub(super) fn select(path: PathBuf) -> Result<Selection, ()> {
    if !path.is_absolute() || !path.is_dir() {
        return Err(());
    }
    // Without the \\?\ prefix Windows adds: agents, shells and recorded sessions
    // use the plain path, and a prefixed one would match none of them.
    let canonical = dunce::canonicalize(&path).map_err(|_| ())?;
    // File previews and reviews read local drives only, and the Windows command
    // interpreter can't work in a network folder.
    #[cfg(windows)]
    {
        use std::path::{Component, Prefix};
        if !matches!(canonical.components().next(), Some(Component::Prefix(p))
            if matches!(p.kind(), Prefix::Disk(_) | Prefix::VerbatimDisk(_)))
        {
            return Err(());
        }
    }
    #[cfg(unix)]
    let identity = {
        use std::os::unix::fs::OpenOptionsExt;
        let file = fs::OpenOptions::new()
            .read(true)
            .custom_flags(libc::O_DIRECTORY)
            .open(&path)
            .map_err(|_| ())?;
        // A readable directory may still deny traversal.
        fs::metadata(path.join(".")).map_err(|_| ())?;
        Handle::from_file(file).map_err(|_| ())?
    };
    #[cfg(windows)]
    let identity = {
        // Validate listing access without consuming any directory entries.
        drop(fs::read_dir(&path).map_err(|_| ())?);
        Handle::from_path(&path).map_err(|_| ())?
    };
    if identity != Handle::from_path(&canonical).map_err(|_| ())? {
        return Err(());
    }
    Ok(Selection {
        original: path,
        canonical,
        identity,
    })
}

impl Projects {
    pub(super) fn insert(
        &mut self,
        owner: &str,
        selection: Selection,
    ) -> Result<(String, String), ()> {
        let display = selection.canonical.to_str().ok_or(())?.to_owned();
        let token = uuid::Uuid::new_v4().to_string();
        if self.0.len() == MAX_SELECTIONS {
            self.0.pop_front();
        }
        self.0.push_back(Entry {
            owner: owner.to_owned(),
            token: token.clone(),
            selection,
        });
        Ok((token, display))
    }

    pub(super) fn read_context(
        &self,
        owner: &str,
        token: &str,
        path: &str,
        start: Option<usize>,
        end: Option<usize>,
    ) -> Result<String, Reason> {
        let root = self
            .resolve(owner, token)
            .map_err(|_| Reason::ProjectChanged)?;
        let selected = self
            .0
            .iter()
            .find(|e| e.owner == owner && e.token == token)
            .ok_or(Reason::ProjectChanged)?;
        let text = super::context::read(&root, &selected.selection.identity, path, start, end)?;
        self.resolve(owner, token)
            .map_err(|_| Reason::ProjectChanged)?;
        Ok(text)
    }

    /// Which of these words name a file in the project.
    pub(super) fn check_files(
        &self,
        owner: &str,
        token: &str,
        paths: &[String],
    ) -> Result<Vec<bool>, Reason> {
        let changed = |()| Reason::ProjectChanged;
        let root = self.resolve(owner, token).map_err(changed)?;
        let present = paths
            .iter()
            .map(|path| super::context::present(&root, path))
            .collect();
        self.resolve(owner, token).map_err(changed)?;
        Ok(present)
    }

    pub(super) fn resolve(&self, owner: &str, token: &str) -> Result<PathBuf, ()> {
        let old = &self
            .0
            .iter()
            .find(|e| e.owner == owner && e.token == token)
            .ok_or(())?
            .selection;
        let current = select(old.original.clone())?;
        if current.canonical != old.canonical || current.identity != old.identity {
            return Err(());
        }
        Ok(current.canonical)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_matching_live_session_documents_supply_roots() {
        let root = tempfile::tempdir().unwrap();
        let reference = format!("sref1_{}", "a".repeat(64));
        let doc = serde_json::json!({"schema_version":1,"session_ref":reference,"project_root":root.path()});
        let resolve =
            |doc: &serde_json::Value| recorded_root(&reference, &serde_json::to_vec(doc).unwrap());
        assert_eq!(resolve(&doc).as_deref(), Some(root.path()));
        for (field, value) in [
            ("schema_version", serde_json::json!(2)),
            (
                "session_ref",
                serde_json::json!(format!("sref1_{}", "b".repeat(64))),
            ),
            ("archived", serde_json::json!(true)),
            ("backup_id", serde_json::json!("backup")),
            ("index", serde_json::json!({"stale":true})),
            ("project_root", serde_json::json!("")),
            ("project_root", serde_json::json!("relative")),
        ] {
            let mut invalid = doc.clone();
            invalid[field] = value;
            assert!(resolve(&invalid).is_none(), "{field}");
        }
    }

    #[cfg(windows)]
    #[test]
    fn windows_folders_keep_their_plain_path() {
        let root = tempfile::tempdir().unwrap();
        let (_, display) = Projects::default()
            .insert("main", select(root.path().to_owned()).unwrap())
            .unwrap();
        assert!(!display.starts_with(r"\\"), "{display}");
    }

    #[test]
    fn handles_are_opaque_window_scoped_and_bounded() {
        let root = tempfile::tempdir().unwrap();
        let dir = root.path().join("Dự án 你好");
        fs::create_dir(&dir).unwrap();
        let mut projects = Projects::default();
        let (token, display) = projects
            .insert("main", select(dir.clone()).unwrap())
            .unwrap();
        assert_eq!(PathBuf::from(&display), dunce::canonicalize(&dir).unwrap());
        assert_eq!(
            projects.resolve("main", &token).unwrap(),
            PathBuf::from(&display)
        );
        assert!(projects.resolve("other", &token).is_err());
        assert!(projects.resolve("main", &display).is_err());
        for _ in 0..MAX_SELECTIONS {
            projects
                .insert("main", select(dir.clone()).unwrap())
                .unwrap();
        }
        assert!(projects.resolve("main", &token).is_err());
    }

    #[test]
    fn missing_files_and_replaced_directories_fail_closed() {
        let root = tempfile::tempdir().unwrap();
        let dir = root.path().join("project");
        assert!(select(PathBuf::from(".")).is_err());
        assert!(select(dir.clone()).is_err());
        fs::write(&dir, []).unwrap();
        assert!(select(dir.clone()).is_err());
        fs::remove_file(&dir).unwrap();
        fs::create_dir(&dir).unwrap();
        let mut projects = Projects::default();
        let (token, _) = projects
            .insert("main", select(dir.clone()).unwrap())
            .unwrap();
        fs::rename(&dir, root.path().join("moved")).unwrap();
        assert!(projects.resolve("main", &token).is_err());
        fs::create_dir(&dir).unwrap();
        assert!(projects.resolve("main", &token).is_err());
    }

    #[cfg(unix)]
    #[test]
    fn revoked_traversal_invalidates_the_handle() {
        use std::os::unix::fs::PermissionsExt;
        let root = tempfile::tempdir().unwrap();
        let dir = root.path().join("project");
        fs::create_dir(&dir).unwrap();
        let mut projects = Projects::default();
        let (token, _) = projects
            .insert("main", select(dir.clone()).unwrap())
            .unwrap();
        fs::set_permissions(&dir, fs::Permissions::from_mode(0o400)).unwrap();
        // Privileged test runners may still traverse the directory.
        if fs::metadata(dir.join(".")).is_err() {
            assert!(projects.resolve("main", &token).is_err());
        }
        fs::set_permissions(&dir, fs::Permissions::from_mode(0o700)).unwrap();
    }

    #[test]
    fn retargeted_directory_alias_is_rejected() {
        let root = tempfile::tempdir().unwrap();
        let alias = root.path().join("alias");
        let link = |name: &str| {
            fs::create_dir(root.path().join(name)).unwrap();
            #[cfg(unix)]
            std::os::unix::fs::symlink(name, &alias).unwrap();
            #[cfg(windows)]
            assert!(std::process::Command::new("cmd.exe")
                .current_dir(root.path())
                .args(["/d", "/c", "mklink", "/J", "alias", name])
                .status()
                .unwrap()
                .success());
        };
        link("first");
        let mut projects = Projects::default();
        let (token, _) = projects
            .insert("main", select(alias.clone()).unwrap())
            .unwrap();
        assert_eq!(
            projects.resolve("main", &token).unwrap(),
            dunce::canonicalize(root.path().join("first")).unwrap()
        );
        #[cfg(unix)]
        fs::remove_file(&alias).unwrap();
        #[cfg(windows)]
        fs::remove_dir(&alias).unwrap();
        link("second");
        assert!(projects.resolve("main", &token).is_err());
    }
}
