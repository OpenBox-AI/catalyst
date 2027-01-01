//! The parts of Tauri's interface the shared source names, for a window that
//! is not a webview. What has to happen in the window becomes a [`Signal`].
use serde::Serialize;
use serde_json::Value;
use std::{
    any::{type_name, Any, TypeId},
    collections::HashMap,
    ops::Deref,
    path::PathBuf,
    sync::{Arc, Mutex, OnceLock},
};

pub type Result<T> = std::result::Result<T, Error>;
/// The shared source names one error for each plugin. Here they are the same.
#[derive(Debug)]
pub enum Error {
    ReleaseNotFound,
    Other(String),
}
impl std::fmt::Display for Error {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(match self {
            Self::ReleaseNotFound => "no release was found",
            Self::Other(e) => e,
        })
    }
}
impl From<reqwest::Error> for Error {
    fn from(e: reqwest::Error) -> Self {
        Self::Other(e.to_string())
    }
}
impl From<url::ParseError> for Error {
    fn from(e: url::ParseError) -> Self {
        Self::Other(e.to_string())
    }
}
impl std::error::Error for Error {}

/// Something only the window can do or show.
pub enum Signal {
    /// A named event, as the webview would hear it.
    Event(String, Value),
    OpenWindow,
    ShowSettings,
    /// Which agents need a restart and how many decisions wait.
    Health {
        health: String,
        restart: Vec<String>,
        waiting: Option<u64>,
    },
    Protection(Value),
    Notify {
        title: String,
        body: String,
    },
    OpenUrl(String),
    /// A menu command, by its id.
    Command(String),
    /// Watch this shortcut in the whole system, and call back when pressed.
    Shortcut(String, Box<dyn Fn() + Send + Sync>),
    Message(Message),
    File(FileRequest),
    OnMain(Box<dyn FnOnce() + Send>),
    /// The app has to end, and start again when the flag is set.
    Exit {
        relaunch: bool,
    },
}
pub struct Message {
    pub title: String,
    pub text: String,
    pub warning: bool,
    /// What Continue and Cancel are called, when there is a choice.
    pub choice: Option<(String, String)>,
    pub done: Box<dyn FnOnce(bool) + Send>,
}
pub struct FileRequest {
    pub title: String,
    pub extensions: Vec<String>,
    /// The suggested name when a file is to be saved.
    pub save: Option<String>,
    pub done: Box<dyn FnOnce(Option<PathBuf>) + Send>,
}

pub struct Plugins(pub HashMap<String, Value>);
pub struct Config {
    pub identifier: String,
    pub plugins: Plugins,
}
pub struct PackageInfo {
    pub version: semver::Version,
}

struct Inner {
    states: Mutex<HashMap<TypeId, &'static (dyn Any + Send + Sync)>>,
    config: Config,
    package: PackageInfo,
    folders: crate::Folders,
    signal: Box<dyn Fn(Signal) + Send + Sync>,
    updates: Option<Arc<dyn crate::Updates>>,
}

#[derive(Clone)]
pub struct AppHandle(Arc<Inner>);
impl AppHandle {
    pub(crate) fn new(setup: crate::Embedding) -> Self {
        Self(Arc::new(Inner {
            states: Mutex::default(),
            config: Config {
                identifier: setup.identifier,
                plugins: Plugins(setup.plugins),
            },
            package: PackageInfo {
                version: setup.version,
            },
            folders: setup.folders,
            signal: setup.signal,
            updates: setup.updates,
        }))
    }
    pub(crate) fn signal(&self, signal: Signal) {
        (self.0.signal)(signal)
    }
    pub(crate) fn updates(&self) -> Option<Arc<dyn crate::Updates>> {
        self.0.updates.clone()
    }
    pub fn config(&self) -> &Config {
        &self.0.config
    }
    pub fn package_info(&self) -> &PackageInfo {
        &self.0.package
    }
    pub fn run_on_main_thread(&self, work: impl FnOnce() + Send + 'static) -> Result<()> {
        self.signal(Signal::OnMain(Box::new(work)));
        Ok(())
    }
    pub fn exit(&self, code: i32) {
        self.signal(Signal::Exit {
            relaunch: code == crate::AUTOMATED_RELAUNCH_CODE,
        })
    }
    #[cfg(not(target_os = "macos"))]
    pub fn restart(&self) -> ! {
        self.signal(Signal::Exit { relaunch: true });
        // The window ends the process.
        loop {
            std::thread::park()
        }
    }
}

pub struct State<'a, T: 'static>(&'a T);
impl<T> Deref for State<'_, T> {
    type Target = T;
    fn deref(&self) -> &T {
        self.0
    }
}
impl<'a, T> State<'a, T> {
    pub fn inner(&self) -> &'a T {
        self.0
    }
}
impl<T> Clone for State<'_, T> {
    fn clone(&self) -> Self {
        Self(self.0)
    }
}

pub struct Paths<'a>(&'a crate::Folders);
impl Paths<'_> {
    pub fn app_data_dir(&self) -> Result<PathBuf> {
        Ok(self.0.data.clone())
    }
    pub fn app_cache_dir(&self) -> Result<PathBuf> {
        Ok(self.0.cache.clone())
    }
    pub fn home_dir(&self) -> Result<PathBuf> {
        crate::install::home_dir().ok_or_else(|| Error::Other("no home folder".into()))
    }
    pub fn resource_dir(&self) -> Result<PathBuf> {
        Ok(self.0.resources.clone())
    }
}

pub trait Manager {
    fn app_handle(&self) -> &AppHandle;
    /// Kept for as long as the process lives, as Tauri does.
    fn manage<T: Send + Sync + 'static>(&self, value: T) -> bool {
        let mut states = self.app_handle().0.states.lock().expect("app states");
        if states.contains_key(&TypeId::of::<T>()) {
            return false;
        }
        states.insert(TypeId::of::<T>(), Box::leak(Box::new(value)));
        true
    }
    fn try_state<T: Send + Sync + 'static>(&self) -> Option<State<'_, T>> {
        let states = self.app_handle().0.states.lock().expect("app states");
        let state: &'static (dyn Any + Send + Sync) = *states.get(&TypeId::of::<T>())?;
        state.downcast_ref().map(State)
    }
    fn state<T: Send + Sync + 'static>(&self) -> State<'_, T> {
        self.try_state()
            .unwrap_or_else(|| panic!("{} is not managed", type_name::<T>()))
    }
    fn path(&self) -> Paths<'_> {
        Paths(&self.app_handle().0.folders)
    }
    fn get_webview_window(&self, _: &str) -> Option<WebviewWindow> {
        Some(WebviewWindow(self.app_handle().clone()))
    }
}
impl Manager for AppHandle {
    fn app_handle(&self) -> &AppHandle {
        self
    }
}

pub trait Emitter: Manager {
    fn emit(&self, event: &str, payload: impl Serialize) -> Result<()> {
        let payload = serde_json::to_value(payload).map_err(|e| Error::Other(e.to_string()))?;
        self.app_handle()
            .signal(Signal::Event(event.into(), payload));
        Ok(())
    }
}
impl<T: Manager> Emitter for T {}

#[derive(Clone)]
pub struct WebviewWindow(AppHandle);
impl WebviewWindow {
    pub(crate) fn new(app: AppHandle) -> Self {
        Self(app)
    }
    pub fn label(&self) -> &str {
        crate::tray::MAIN_WINDOW
    }
    pub fn is_visible(&self) -> Result<bool> {
        Ok(true)
    }
    pub fn is_minimized(&self) -> Result<bool> {
        Ok(false)
    }
}
impl Manager for WebviewWindow {
    fn app_handle(&self) -> &AppHandle {
        &self.0
    }
}

/// What a running command tells the control that started it.
pub mod ipc {
    use super::{Error, Result};
    use serde::Serialize;
    use serde_json::Value;
    use std::{marker::PhantomData, sync::Arc};

    pub struct Channel<T> {
        send: Arc<dyn Fn(Value) + Send + Sync>,
        carries: PhantomData<fn(T)>,
    }
    impl<T> Clone for Channel<T> {
        fn clone(&self) -> Self {
            Self {
                send: self.send.clone(),
                carries: PhantomData,
            }
        }
    }
    impl<T: Serialize> Channel<T> {
        pub(crate) fn to(send: Arc<dyn Fn(Value) + Send + Sync>) -> Self {
            Self {
                send,
                carries: PhantomData,
            }
        }
        pub fn send(&self, message: T) -> Result<()> {
            let message = serde_json::to_value(message).map_err(|e| Error::Other(e.to_string()))?;
            (self.send)(message);
            Ok(())
        }
    }
}

pub mod async_runtime {
    use super::OnceLock;
    use std::future::Future;
    pub use tokio::task::JoinHandle;

    pub(crate) fn runtime() -> &'static tokio::runtime::Runtime {
        static RUNTIME: OnceLock<tokio::runtime::Runtime> = OnceLock::new();
        RUNTIME.get_or_init(|| {
            tokio::runtime::Builder::new_multi_thread()
                .worker_threads(3)
                .thread_name("owner")
                .enable_all()
                .build()
                .expect("a runtime for setup")
        })
    }
    pub fn spawn<F>(work: F) -> JoinHandle<F::Output>
    where
        F: Future + Send + 'static,
        F::Output: Send + 'static,
    {
        runtime().spawn(work)
    }
    pub fn spawn_blocking<T: Send + 'static>(
        work: impl FnOnce() -> T + Send + 'static,
    ) -> JoinHandle<T> {
        runtime().spawn_blocking(work)
    }
}

/// Development builds deliver notifications as another program. This app
/// never does.
pub fn is_dev() -> bool {
    false
}
