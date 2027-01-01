//! The Tauri plugins the shared source asks for, answered by the window.
use crate::shell::{AppHandle, Error, FileRequest, Manager, Message, Signal, WebviewWindow};
use std::path::PathBuf;

pub mod notification {
    use super::*;
    pub struct Notification(AppHandle);
    pub struct Builder {
        app: AppHandle,
        title: String,
        body: String,
    }
    impl Notification {
        pub fn builder(&self) -> Builder {
            Builder {
                app: self.0.clone(),
                title: String::new(),
                body: String::new(),
            }
        }
        /// The system asks the developer the first time one is posted.
        pub fn request_permission(&self) -> Result<PermissionState, Error> {
            Ok(PermissionState::Granted)
        }
    }
    #[derive(Debug, PartialEq, Eq)]
    pub enum PermissionState {
        Granted,
        Denied,
    }
    impl Builder {
        pub fn title(mut self, title: impl Into<String>) -> Self {
            self.title = title.into();
            self
        }
        pub fn body(mut self, body: impl Into<String>) -> Self {
            self.body = body.into();
            self
        }
        pub fn show(self) -> Result<(), Error> {
            self.app.signal(Signal::Notify {
                title: self.title,
                body: self.body,
            });
            Ok(())
        }
    }
    pub trait NotificationExt {
        fn notification(&self) -> Notification;
    }
    impl NotificationExt for AppHandle {
        fn notification(&self) -> Notification {
            Notification(self.clone())
        }
    }
}

pub mod global_shortcut {
    use super::*;
    #[derive(PartialEq, Eq)]
    pub enum ShortcutState {
        Pressed,
        Released,
    }
    pub struct ShortcutEvent {
        pub state: ShortcutState,
    }
    pub struct GlobalShortcut(AppHandle);
    impl GlobalShortcut {
        /// The window registers it. One that is taken stays with its owner.
        pub fn on_shortcut(
            &self,
            keys: &str,
            pressed: impl Fn(&AppHandle, &str, ShortcutEvent) + Send + Sync + 'static,
        ) -> Result<(), Error> {
            let (app, name) = (self.0.clone(), keys.to_owned());
            let press = Box::new(move || {
                let state = ShortcutState::Pressed;
                pressed(&app, &name, ShortcutEvent { state })
            });
            self.0.signal(Signal::Shortcut(keys.into(), press));
            Ok(())
        }
    }
    pub trait GlobalShortcutExt {
        fn global_shortcut(&self) -> GlobalShortcut;
    }
    impl GlobalShortcutExt for AppHandle {
        fn global_shortcut(&self) -> GlobalShortcut {
            GlobalShortcut(self.clone())
        }
    }
}

pub mod opener {
    use super::*;
    pub struct Opener(AppHandle);
    impl Opener {
        pub fn open_url(&self, url: impl Into<String>, _: Option<&str>) -> Result<(), Error> {
            self.0.signal(Signal::OpenUrl(url.into()));
            Ok(())
        }
    }
    pub trait OpenerExt {
        fn opener(&self) -> Opener;
    }
    impl OpenerExt for AppHandle {
        fn opener(&self) -> Opener {
            Opener(self.clone())
        }
    }
}

pub mod dialog {
    use super::*;
    pub struct FilePath(PathBuf);
    impl FilePath {
        pub fn into_path(self) -> Result<PathBuf, Error> {
            Ok(self.0)
        }
    }
    pub enum MessageDialogKind {
        Info,
        Warning,
    }
    pub enum MessageDialogButtons {
        Ok,
        OkCancelCustom(String, String),
    }
    pub struct Dialog(AppHandle);
    impl Dialog {
        pub fn message(self, text: impl Into<String>) -> MessageDialog {
            MessageDialog {
                app: self.0,
                message: Message {
                    title: String::new(),
                    text: text.into(),
                    warning: false,
                    choice: None,
                    done: Box::new(|_| {}),
                },
            }
        }
        pub fn file(self) -> FileDialog {
            FileDialog {
                app: self.0,
                request: FileRequest {
                    title: String::new(),
                    extensions: Vec::new(),
                    save: None,
                    done: Box::new(|_| {}),
                },
            }
        }
    }
    pub struct MessageDialog {
        app: AppHandle,
        message: Message,
    }
    impl MessageDialog {
        pub fn title(mut self, title: impl Into<String>) -> Self {
            self.message.title = title.into();
            self
        }
        pub fn kind(mut self, kind: MessageDialogKind) -> Self {
            self.message.warning = matches!(kind, MessageDialogKind::Warning);
            self
        }
        pub fn buttons(mut self, buttons: MessageDialogButtons) -> Self {
            self.message.choice = match buttons {
                MessageDialogButtons::Ok => None,
                MessageDialogButtons::OkCancelCustom(yes, no) => Some((yes, no)),
            };
            self
        }
        pub fn parent(self, _: &WebviewWindow) -> Self {
            self
        }
        pub fn show(mut self, done: impl FnOnce(bool) + Send + 'static) {
            self.message.done = Box::new(done);
            self.app.signal(Signal::Message(self.message))
        }
    }
    pub struct FileDialog {
        app: AppHandle,
        request: FileRequest,
    }
    impl FileDialog {
        pub fn set_parent(self, _: &WebviewWindow) -> Self {
            self
        }
        pub fn set_title(mut self, title: impl Into<String>) -> Self {
            self.request.title = title.into();
            self
        }
        pub fn add_filter(mut self, _: impl Into<String>, extensions: &[&str]) -> Self {
            self.request.extensions = extensions.iter().map(|e| (*e).to_owned()).collect();
            self
        }
        pub fn set_file_name(mut self, name: impl Into<String>) -> Self {
            self.request.save = Some(name.into());
            self
        }
        fn ask(mut self, done: impl FnOnce(Option<FilePath>) + Send + 'static) {
            self.request.done = Box::new(|path| done(path.map(FilePath)));
            self.app.signal(Signal::File(self.request))
        }
        pub fn save_file(mut self, done: impl FnOnce(Option<FilePath>) + Send + 'static) {
            self.request.save.get_or_insert_default();
            self.ask(done)
        }
        pub fn pick_file(self, done: impl FnOnce(Option<FilePath>) + Send + 'static) {
            self.ask(done)
        }
    }
    pub trait DialogExt {
        fn dialog(&self) -> Dialog;
    }
    impl<T: Manager> DialogExt for T {
        fn dialog(&self) -> Dialog {
            Dialog(self.app_handle().clone())
        }
    }
}

/// Finding, fetching and installing a release. The shared source decides when
/// and what to offer; [`crate::Updates`] does the work. Without one, nothing
/// is ever checked.
pub mod updater {
    use super::*;
    use crate::Updates;
    use std::sync::Arc;

    use crate::shell::Result;

    #[derive(Clone)]
    pub struct Update {
        pub version: String,
        pub current_version: String,
        source: Arc<dyn Updates>,
    }
    impl Update {
        pub async fn download(
            &self,
            mut chunk: impl FnMut(usize, Option<u64>),
            finished: impl FnOnce(),
        ) -> Result<Vec<u8>> {
            let (tell, mut heard) = tokio::sync::mpsc::unbounded_channel();
            let (source, version) = (self.source.clone(), self.version.clone());
            let work = tokio::task::spawn_blocking(move || {
                source.download(&version, &|got, total| {
                    let _ = tell.send((got, total));
                })
            });
            while let Some((got, total)) = heard.recv().await {
                chunk(got, total);
            }
            let bytes = work
                .await
                .map_err(|e| Error::Other(e.to_string()))?
                .map_err(Error::Other)?;
            finished();
            Ok(bytes)
        }
        /// Checks the download once more, right before it is started.
        pub fn verify(&self, bytes: &[u8]) -> Result<()> {
            self.source.verify(bytes).map_err(Error::Other)
        }
        pub fn install(&self, bytes: impl AsRef<[u8]>) -> Result<()> {
            self.verify(bytes.as_ref())?;
            self.source.install(bytes.as_ref()).map_err(Error::Other)
        }
    }

    pub struct RemoteRelease {
        pub version: semver::Version,
    }
    pub struct Builder {
        app: AppHandle,
        feeds: Vec<reqwest::Url>,
        newer: Box<dyn Fn(semver::Version, RemoteRelease) -> bool + Send + Sync>,
    }
    impl Builder {
        pub fn endpoints(mut self, feeds: Vec<reqwest::Url>) -> Result<Self> {
            self.feeds = feeds;
            Ok(self)
        }
        pub fn version_comparator(
            mut self,
            newer: impl Fn(semver::Version, RemoteRelease) -> bool + Send + Sync + 'static,
        ) -> Self {
            self.newer = Box::new(newer);
            self
        }
        pub fn build(self) -> Result<Self> {
            Ok(self)
        }
        pub async fn check(self) -> Result<Option<Update>> {
            let source = self.app.updates().ok_or(Error::ReleaseNotFound)?;
            let from = source.clone();
            let feeds = self.feeds.iter().map(|url| url.to_string()).collect();
            let found = tokio::task::spawn_blocking(move || from.latest(feeds))
                .await
                .map_err(|e| Error::Other(e.to_string()))?
                .map_err(Error::Other)?
                .ok_or(Error::ReleaseNotFound)?;
            let version =
                semver::Version::parse(&found).map_err(|e| Error::Other(e.to_string()))?;
            let current = self.app.package_info().version.clone();
            let offered = (self.newer)(current.clone(), RemoteRelease { version });
            Ok(offered.then(|| Update {
                version: found,
                current_version: current.to_string(),
                source,
            }))
        }
    }
    pub trait UpdaterExt {
        fn updater_builder(&self) -> Builder;
    }
    impl UpdaterExt for AppHandle {
        fn updater_builder(&self) -> Builder {
            Builder {
                app: self.clone(),
                feeds: Vec::new(),
                newer: Box::new(|current, release| release.version > current),
            }
        }
    }
}
