//! Reuse the shipping Workspace transport without loading the webview host.
//! Project access requires an explicit selection held by the native host.
use same_file::Handle;
use std::{
    fs,
    path::{Path, PathBuf},
    sync::Arc,
};
#[rustfmt::skip]
#[path = "../../../desktop/src-tauri/src/workspace/wire.rs"]
#[expect(dead_code, reason="The shared file also defines the Tauri dispatcher’s request and reply types")]
mod wire;
pub use wire::{Kind, Reason};

#[rustfmt::skip]
#[path = "../../../desktop/src-tauri/src/workspace/attachments.rs"]
mod attachments;

#[rustfmt::skip]
#[path = "../../../desktop/src-tauri/src/workspace/context.rs"]
#[expect(dead_code, reason="The shared file also answers the Tauri composer’s check of words after @")]
mod context;

/// Only construct from an explicit native selection, never a display path
/// supplied by a fixture or a conversation.
#[derive(Clone)]
pub struct Project {
    original: PathBuf,
    canonical: PathBuf,
    identity: Arc<Handle>,
}

impl Project {
    pub fn open(path: &Path) -> Result<Self, Reason> {
        if !path.is_absolute() || !path.is_dir() {
            return Err(Reason::Invalid);
        }
        let canonical = path.canonicalize().map_err(|_| Reason::ProjectChanged)?;
        #[cfg(unix)]
        let handle = {
            use std::os::unix::fs::OpenOptionsExt;
            let file = fs::File::options()
                .read(true)
                .custom_flags(libc::O_DIRECTORY)
                .open(path)
                .map_err(|_| Reason::ProjectChanged)?;
            fs::metadata(path.join(".")).map_err(|_| Reason::ProjectChanged)?;
            Handle::from_file(file)
        };
        #[cfg(windows)]
        let handle = {
            drop(fs::read_dir(path).map_err(|_| Reason::ProjectChanged)?);
            Handle::from_path(path)
        };
        let identity = handle.map_err(|_| Reason::ProjectChanged)?;
        if identity != Handle::from_path(&canonical).map_err(|_| Reason::ProjectChanged)? {
            return Err(Reason::ProjectChanged);
        }
        Ok(Self {
            original: path.to_owned(),
            canonical,
            identity: Arc::new(identity),
        })
    }

    fn check_selection(&self) -> Result<(), Reason> {
        let current = Self::open(&self.original).map_err(|_| Reason::ProjectChanged)?;
        if current.canonical != self.canonical || current.identity != self.identity {
            return Err(Reason::ProjectChanged);
        }
        Ok(())
    }

    pub fn read_context(
        &self,
        path: &str,
        start: Option<usize>,
        end: Option<usize>,
    ) -> Result<String, Reason> {
        self.check_selection()?;
        let data = context::read(&self.canonical, &self.identity, path, start, end)?;
        self.check_selection()?;
        Ok(data)
    }

    pub fn prepare_reference(
        &self,
        path: &str,
        start: Option<usize>,
        end: Option<usize>,
    ) -> Result<LocalAttachment, Reason> {
        let data = self.read_context(path, start, end)?;
        let name = match (start, end) {
            (None, None) => format!("@{path}"),
            (Some(first), None) => format!("@{path}:{first}"),
            (Some(first), Some(last)) => format!("@{path}:{first}-{last}"),
            _ => return Err(Reason::Invalid),
        };
        let item = LocalAttachment(
            wire::Attachment {
                name,
                mime: "text/plain".into(),
                data,
            },
            Some(self.identity.clone()),
        );
        self.validate_attachments(&[&item])?;
        Ok(item)
    }

    /// Recheck the complete turn on the worker immediately before submission.
    pub fn validate_attachments(&self, items: &[&LocalAttachment]) -> Result<(), Reason> {
        if items.iter().any(|item| {
            item.1
                .as_ref()
                .is_some_and(|id| !Arc::ptr_eq(id, &self.identity))
        }) {
            return Err(Reason::ProjectChanged);
        }
        let payload: Vec<_> = items.iter().map(|item| item.0.clone()).collect();
        attachments::validate(&payload, |path, start, end| {
            self.read_context(path, start, end)
        })?;
        self.check_selection()
    }
}

/// Once validated, display and serialize the same immutable bytes.
#[derive(Clone, serde::Serialize)]
#[serde(transparent)]
pub struct LocalAttachment(wire::Attachment, #[serde(skip)] Option<Arc<Handle>>);

impl LocalAttachment {
    /// Includes bounded image decoding. Call only on the selection worker.
    pub fn prepare(name: String, mime: &str, data: String) -> Option<Self> {
        let item = wire::Attachment {
            name,
            mime: mime.into(),
            data,
        };
        attachments::validate(std::slice::from_ref(&item), |_, _, _| {
            Err(Reason::Unavailable)
        })
        .ok()?;
        Some(Self(item, None))
    }
    pub fn name(&self) -> &str {
        &self.0.name
    }
    pub fn mime(&self) -> &str {
        &self.0.mime
    }
    pub fn data(&self) -> &str {
        &self.0.data
    }
    pub fn payload_size(&self) -> usize {
        self.name().len() + self.mime().len() + self.data().len()
    }
}
