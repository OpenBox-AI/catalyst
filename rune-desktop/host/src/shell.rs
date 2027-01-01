//! The parts of Tauri's interface the shared source names.
use crate::{workspace::Host, Installation};
use std::{
    any::Any,
    path::PathBuf,
    sync::{Arc, Mutex},
};

struct Inner {
    host: Host,
    installation: Installation,
}

#[derive(Clone)]
pub struct AppHandle(Arc<Inner>);

impl AppHandle {
    pub(crate) fn new(installation: Installation) -> Self {
        Self(Arc::new(Inner {
            host: Host::default(),
            installation,
        }))
    }
    pub(crate) fn installation(&self) -> &Installation {
        &self.0.installation
    }
}

pub trait Manager {
    fn app_handle(&self) -> &AppHandle;
    /// The shared source keeps one kind of state here: its session host.
    fn state<T: Any>(&self) -> &T {
        let host: &dyn Any = &self.app_handle().0.host;
        host.downcast_ref()
            .expect("the Workspace host is the only state")
    }
}
impl Manager for AppHandle {
    fn app_handle(&self) -> &AppHandle {
        self
    }
}

#[derive(Clone)]
pub struct WebviewWindow {
    app: AppHandle,
    folder: Arc<Mutex<Option<PathBuf>>>,
}
impl WebviewWindow {
    pub(crate) fn new(app: AppHandle, folder: Option<PathBuf>) -> Self {
        Self {
            app,
            folder: Arc::new(Mutex::new(folder)),
        }
    }
    pub fn label(&self) -> &str {
        crate::tray::MAIN_WINDOW
    }
}
impl Manager for WebviewWindow {
    fn app_handle(&self) -> &AppHandle {
        &self.app
    }
}

/// The folder the developer already chose in the system's window.
pub struct FilePath(PathBuf);
impl FilePath {
    pub fn into_path(self) -> Result<PathBuf, ()> {
        Ok(self.0)
    }
}
pub struct Dialog(Option<PathBuf>);
impl Dialog {
    pub fn file(self) -> Self {
        self
    }
    pub fn set_parent(self, _: &WebviewWindow) -> Self {
        self
    }
    pub fn set_title(self, _: &str) -> Self {
        self
    }
    pub fn pick_folder(self, done: impl FnOnce(Option<FilePath>) + Send + 'static) {
        done(self.0.map(FilePath))
    }
}
pub trait DialogExt {
    fn dialog(&self) -> Dialog;
}
impl DialogExt for WebviewWindow {
    fn dialog(&self) -> Dialog {
        Dialog(self.folder.lock().ok().and_then(|mut folder| folder.take()))
    }
}
