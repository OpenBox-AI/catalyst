//! Setting this computer up and looking after it, when this app is the owner.
//!
//! The work itself is the Catalyst app's own source in `rune-owner`. This
//! module carries requests to it and keeps what it reports for the screens.
//! A guest never gets a host, and the host refuses one again by itself.
use crate::{
    Desktop,
    changes::in_app_words,
    runtime::guest,
    startup::{Backup, Route},
};
use rune::Tx;
use rune_owner::Signal;
use serde_json::{Value, json};
use std::{
    collections::{BTreeMap, HashMap, HashSet},
    sync::Arc,
};

pub(crate) mod admin;
pub(crate) mod backup;
pub(crate) mod connection;
pub(crate) mod explain;
pub(crate) mod helper;
mod native;
pub(crate) mod opening;
pub(crate) mod organization;
pub(crate) mod protect;
pub(crate) mod relay;
pub(crate) mod removal;
pub(crate) mod steps;
pub(crate) mod terminal;
#[cfg(test)]
pub(crate) mod tests;
pub(crate) mod update;
pub(crate) use native::{Hosting, embedding};

pub(crate) type Reply = Result<Value, String>;
pub(crate) type Done = Box<dyn FnOnce(&mut Desktop, Reply) + Send>;
/// Hears each message a running command sends.
pub(crate) type Heard = Arc<dyn Fn(&mut Desktop, Value) + Send + Sync>;

/// What is asked without waiting for an answer.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum Deed {
    Start,
    Opened,
    CheckForUpdates,
    ProtectionMenu,
    WindowClosed,
    /// Whether the window has the keyboard, for the time spent in the app.
    Focus(bool),
    /// The setup is not this app's any more. No program is started again.
    Leave,
}

pub(crate) trait Host: Send + Sync {
    fn call(&self, command: &str, args: Value, heard: Option<Heard>, done: Done);
    fn tell(&self, deed: Deed);
    /// Whether this build can look for updates at all.
    fn updates(&self) -> bool;
    /// What quitting has to wait for, in words.
    fn finishing(&self) -> Option<&'static str>;
}

/// Waits for a change of the setup to end before the page is read again.
#[derive(Default)]
struct Held {
    tries: u32,
    due: Option<f64>,
}
/// How often the setup is looked at again when nothing here is changing it.
const TRIES: u32 = 10;

/// One command that is running or has just ended.
#[derive(Default)]
pub(crate) struct Run {
    pub busy: bool,
    pub events: Vec<Value>,
    pub error: Option<String>,
    pub code: String,
    /// Names the process, for the commands that can be stopped.
    handle: Option<String>,
    cancelled: bool,
    /// Tells a run from an earlier one under the same key.
    serial: u64,
}

impl Run {
    /// It ended because the developer stopped it.
    pub fn stopped(&self) -> bool {
        self.cancelled && !self.busy
    }
}

#[derive(Default)]
pub(crate) struct State {
    hosting: Option<Hosting>,
    host: Option<Arc<dyn Host>>,
    serial: u64,
    busy: HashSet<String>,
    errors: HashMap<String, String>,
    pub runs: HashMap<String, Run>,
    /// How far the checks a start makes have come.
    pub startup: Value,
    pub engine: Value,
    /// The installed helper, and whether the host has said how it stands.
    pub helper: Value,
    helper_known: bool,
    /// Replacing a newer helper was pressed once.
    helper_asked: bool,
    /// The commands that still have to move an agent to this helper.
    moving: Vec<Vec<String>>,
    /// The agents whose restored settings were applied.
    pub applied: Vec<String>,
    pub backup: Value,
    pub setup: Value,
    /// What setup said when removal last asked about it.
    setup_record: Value,
    pub lifecycle: Value,
    pub update: Value,
    pub downloads: BTreeMap<String, Value>,
    pub notifications: Option<bool>,
    /// When the start's checks began to show, for the words about waiting.
    waiting: Option<f64>,
    waited: f64,
    /// The host said how the background update ended since the last question.
    engine_heard: bool,
    /// A page could not be read while the setup was changing.
    held: Option<Held>,
    engine_dismissed: bool,
    engine_asked: bool,
    /// Repair Catalyst? is open.
    repairing: bool,
    pub transfer: Option<backup::Transfer>,
    pub test: Option<connection::Test>,
    pub joining: organization::Joining,
    pub relay: relay::Relay,
    /// The answer that is open over the window.
    pub question: Option<explain::Question>,
    copied: bool,
    /// The last agent that was opened in Terminal.
    opening: terminal::Opening,
    /// The dialog whose button was given the keyboard's focus.
    focused: Option<&'static str>,
    /// Quitting waits for this.
    pub quitting: Option<&'static str>,
    pub removal: removal::Removal,
    pub admin: admin::Flow,
    /// Check for Updates… was chosen and nothing has answered yet.
    update_asked: bool,
}

impl State {
    pub fn connected(&self) -> bool {
        self.host.is_some()
    }
    pub fn busy(&self, key: &str) -> bool {
        self.busy.contains(key)
    }
    pub fn error(&self, key: &str) -> Option<&str> {
        self.errors.get(key).map(String::as_str)
    }
    pub fn forget(&mut self, key: &str) {
        self.errors.remove(key);
    }
    pub fn fail(&mut self, key: &str, message: impl Into<String>) {
        self.errors.insert(key.into(), message.into());
    }
    pub fn updates(&self) -> bool {
        self.host.as_ref().is_some_and(|host| host.updates())
    }
    pub fn finishing(&self) -> Option<&'static str> {
        self.host.as_ref()?.finishing()
    }
    pub fn tell(&self, deed: Deed) {
        if let Some(host) = &self.host {
            host.tell(deed)
        }
    }
    /// Asks for one command whose answer changes nothing here.
    pub fn send(&self, command: &str, args: Value) {
        if let Some(host) = &self.host {
            host.call(command, args, None, Box::new(|_, _| {}))
        }
    }
    pub fn run(&self, key: &str) -> Option<&Run> {
        self.runs.get(key)
    }
    pub fn running(&self, key: &str) -> bool {
        self.run(key).is_some_and(|run| run.busy)
    }
    #[cfg(test)]
    pub fn with(host: Arc<dyn Host>) -> Self {
        Self {
            host: Some(host),
            ..Default::default()
        }
    }
}

/// Words of an owner's page, spaced as the desktop app's lines are.
pub(crate) fn label(
    words: impl Into<String>,
    size: f32,
    weight: f32,
    ink: rune::Color,
) -> rune::El {
    let height = if size < 14. { 18. } else { 20. };
    let font = rune::TextStyle::new(size, weight).lh(height);
    rune::text(words.into()).font(font).color(ink)
}

/// How the app is brought up once it is known whose setup this is.
pub(crate) fn prepare(s: &mut Desktop, hosting: Hosting) {
    s.owner.hosting = Some(hosting)
}

/// Makes the host the first time this app is found to be the owner.
pub(crate) fn connect(s: &mut Desktop) -> bool {
    if s.owner.host.is_some() {
        return true;
    }
    if !guest::owns() {
        return false;
    }
    let Some(host) = s.owner.hosting.take().and_then(Hosting::start) else {
        return false;
    };
    host.tell(Deed::Start);
    s.owner.host = Some(host);
    true
}

/// The setup turned out to be someone else's. The host ends its own checks,
/// and nothing more is asked until the app is opened again.
pub(crate) fn disconnect(s: &mut Desktop) {
    s.owner.tell(Deed::Leave);
    let hosting = s.owner.hosting.take();
    s.owner = State {
        hosting,
        ..Default::default()
    };
}

impl Desktop {
    /// Asks the host for one command. `key` is busy until it answers, and
    /// keeps the error until the next attempt.
    pub(crate) fn own(
        &mut self,
        key: impl Into<String>,
        command: &str,
        args: Value,
        done: impl FnOnce(&mut Desktop, &Reply) + Send + 'static,
    ) {
        let key = key.into();
        let Some(host) = self.owner.host.clone() else {
            return;
        };
        if !self.owner.busy.insert(key.clone()) {
            return;
        }
        self.owner.errors.remove(&key);
        host.call(
            command,
            args,
            None,
            Box::new(move |s, reply| {
                s.owner.busy.remove(&key);
                if let Err(message) = &reply {
                    s.owner.errors.insert(key, message.clone());
                }
                done(s, &reply)
            }),
        );
    }

    /// Runs one CLI command through the host, which holds it against setup,
    /// removal and restore. Its lines are kept under `key`.
    pub(crate) fn own_cli(
        &mut self,
        key: &str,
        args: &[&str],
        input: Option<Value>,
        done: impl FnOnce(&mut Desktop, Result<Value, String>) + Send + 'static,
    ) {
        let Some(host) = self.owner.host.clone() else {
            return;
        };
        if self.owner.running(key) {
            return;
        }
        self.owner.serial += 1;
        let serial = self.owner.serial;
        let run = Run {
            busy: true,
            serial,
            ..Default::default()
        };
        self.owner.runs.insert(key.to_owned(), run);
        let args: Vec<String> = args.iter().map(|arg| (*arg).to_owned()).collect();
        if key == admin::KEY {
            let request = json!({"args":args});
            start_run(&*host, "run_admin", request, key.to_owned(), serial, done);
            return;
        }
        let cancellable = matches!(args.first().map(String::as_str), Some("lms" | "auth"))
            && !args.iter().any(|arg| arg.starts_with("--login"));
        let request = json!({"args":args,"stdin":input.map(|v| v.to_string())});
        if !cancellable {
            start_run(&*host, "run_cli", request, key.to_owned(), serial, done);
            return;
        }
        let key = key.to_owned();
        let next = host.clone();
        host.call(
            "prepare_cancellable_run",
            json!({}),
            None,
            Box::new(move |s, reply| {
                let Some(run) = s.owner.runs.get_mut(&key).filter(|r| r.serial == serial) else {
                    return;
                };
                let handle = match reply {
                    Ok(Value::String(handle)) if !run.cancelled => handle,
                    Ok(_) => return ended(s, &key, serial, Err("cancelled".into()), done),
                    Err(e) => return ended(s, &key, serial, Err(e), done),
                };
                run.handle = Some(handle.clone());
                let mut request = request;
                request["handle"] = handle.into();
                start_run(&*next, "run_cancellable", request, key, serial, done);
            }),
        );
    }

    /// Stops a sign-in or a model check. Its answer, if one still comes, is
    /// not shown.
    pub(crate) fn stop_run(&mut self, key: &str) {
        let Some(run) = self.owner.runs.get_mut(key).filter(|run| run.busy) else {
            return;
        };
        run.cancelled = true;
        let (Some(handle), Some(host)) = (run.handle.clone(), &self.owner.host) else {
            return;
        };
        let request = json!({"handle":handle});
        host.call("cancel_cancellable_run", request, None, Box::new(|_, _| {}));
    }

    /// Hands a sign-in the code its page showed. It is never kept.
    pub(crate) fn submit_code(
        &mut self,
        key: &str,
        code: &str,
        done: impl FnOnce(&mut Desktop, &Reply) + Send + 'static,
    ) {
        let handle = self.owner.run(key).filter(|run| run.busy);
        let Some(handle) = handle.and_then(|run| run.handle.clone()) else {
            return;
        };
        let request = json!({"handle":handle,"code":code});
        self.own(
            format!("{key}-code"),
            "submit_claude_login_code",
            request,
            done,
        );
    }
}

fn start_run(
    host: &dyn Host,
    command: &str,
    request: Value,
    key: String,
    serial: u64,
    done: impl FnOnce(&mut Desktop, Result<Value, String>) + Send + 'static,
) {
    let name = key.clone();
    let heard: Heard = Arc::new(move |s, message| {
        let Some(run) = s.owner.runs.get_mut(&name).filter(|r| r.serial == serial) else {
            return;
        };
        if message["kind"] == "exit" {
            run.events
                .push(json!({"event":"exit","code":message["code"],"stderr":message["stderr"]}));
            return;
        }
        let line = message["line"].as_str().unwrap_or_default();
        let known = serde_json::from_str::<Value>(line).ok();
        match known.filter(|doc| doc["schema_version"] == 1) {
            Some(doc) => run.events.push(doc),
            None if line.trim().is_empty() => {}
            None => run.events.push(json!({"event":"unreadable"})),
        }
    });
    let finish: Done =
        Box::new(move |s, reply| ended(s, &key, serial, reply.map(|_| Value::Null), done));
    host.call(command, request, Some(heard), finish);
}

const BROKEN: &str =
    "Something went wrong inside Catalyst. Try again, or send feedback if it keeps happening.";

/// What a finished command amounts to: its result or its one document.
fn outcome(events: &[Value]) -> Result<Value, (String, String)> {
    let last = |name: &str| events.iter().rfind(|event| event["event"] == name);
    let text = |v: &Value| v.as_str().unwrap_or_default().to_owned();
    if last("unreadable").is_some() {
        return Err(("protocol".into(), BROKEN.into()));
    }
    if let Some(error) = last("error") {
        return Err((text(&error["code"]), text(&error["message"])));
    }
    if let Some(result) = last("result") {
        return if result["ok"] == true {
            Ok(result.clone())
        } else {
            let message = text(&result["message"]);
            Err(("refused".into(), message))
        };
    }
    let exit = last("exit").cloned().unwrap_or_default();
    let tail = text(&exit["stderr"]).trim().to_owned();
    if exit["code"] != 0 {
        return Err(("cli_failed".into(), tail));
    }
    let doc = events.iter().find(|event| event["event"].is_null());
    let message = if tail.is_empty() { BROKEN.into() } else { tail };
    doc.cloned().ok_or(("no_output".into(), message))
}

fn ended(
    s: &mut Desktop,
    key: &str,
    serial: u64,
    reply: Result<Value, String>,
    done: impl FnOnce(&mut Desktop, Result<Value, String>),
) {
    let Some(run) = s.owner.runs.get_mut(key).filter(|r| r.serial == serial) else {
        return;
    };
    run.busy = false;
    run.handle = None;
    if run.cancelled {
        run.error = None;
        done(s, Err("cancelled".into()));
        return;
    }
    let answer = match reply {
        Err(message) => Err(("host".to_owned(), message)),
        Ok(_) => outcome(&run.events),
    };
    let answer = answer.map_err(|(code, message)| {
        run.code = code;
        let message = in_app_words(&message);
        run.error = Some(message.clone());
        message
    });
    done(s, answer)
}

/// Whether the checks a start makes have ended well.
fn started(s: &Desktop) -> bool {
    s.owner.startup["phase"] == "ready"
}

/// Opens a computer this app looks after: the start's own checks, then the
/// backup's state, then what setup found. Each step waits for the one before.
pub(crate) fn open(s: &mut Desktop) {
    s.scope = Route::Unknown;
    s.guest = false;
    s.in_setup = false;
    s.loading = true;
    if !started(s) {
        s.own(
            "startup",
            "startup_upgrade_status",
            json!({}),
            |s, reply| {
                // An event that came first already said more.
                if let Ok(status) = reply
                    && s.owner.startup.is_null()
                {
                    startup_changed(s, status.clone())
                }
            },
        );
        return;
    }
    s.owner.engine_heard = false;
    s.own("engine", "managed_engine_status", json!({}), |s, reply| {
        // An event that came first is newer.
        if let Ok(status) = reply
            && !s.owner.engine_heard
        {
            s.owner.engine = status.clone()
        }
    });
    s.own("backup", "backup_status", json!({}), |s, reply| {
        s.owner.backup = reply.clone().unwrap_or_default();
        discover(s, reply.is_err())
    });
}

fn discover(s: &mut Desktop, failed: bool) {
    if s.owner.backup["recoveryRequired"] == true {
        s.loading = false;
        s.block_profile(s.generation, Route::BackupRecovery);
        return;
    }
    let restored = s.owner.backup["historyAvailable"] == true;
    let request = json!({"completed":false});
    s.own(
        "discover",
        "setup_prerequisites",
        request,
        move |s, reply| {
            let Ok(doc) = reply else {
                s.loading = false;
                return;
            };
            let backup = match (failed, restored) {
                (true, _) => Backup::Failed,
                (_, true) => Backup::Restored,
                _ => Backup::Clear,
            };
            s.loading = false;
            s.enter_owned(backup, doc.clone())
        },
    );
}

fn startup_changed(s: &mut Desktop, status: Value) {
    let was = started(s);
    s.owner.startup = status;
    if !was && started(s) && s.scope == Route::Unknown {
        open(s)
    }
}

/// Tries the start's checks again after they were blocked.
pub(crate) fn retry_startup(s: &mut Desktop) {
    s.owner.waiting = None;
    s.owner.waited = 0.;
    s.owner.startup = json!({"phase":"checking","message":"Checking your Catalyst setup…"});
    s.own("startup", "retry_startup_upgrade", json!({}), |s, reply| {
        let status = match reply {
            Ok(status) => status.clone(),
            Err(e) => json!({"phase":"blocked","message":e}),
        };
        if !started(s) {
            startup_changed(s, status)
        }
    });
}

/// Whether a change of the setup is under way that this window knows of.
fn changing(s: &Desktop) -> bool {
    s.owner.runs.values().any(|run| run.busy)
        || s.owner.busy("engine-change")
        || s.owner.lifecycle["busy"] == true
        || s.owner.engine["state"] == "updating"
}

/// A command that changes the setup locks it, and a page cannot be read
/// until it ends. Keeps the page and reads it again soon. False once that
/// went on for too long, or when this app does not own the setup.
pub(crate) fn hold(s: &mut Desktop) -> bool {
    if !s.owner.connected() || s.scope != Route::Ready {
        return false;
    }
    let mut held = s.owner.held.take().unwrap_or_default();
    if changing(s) {
        held.tries = 0
    } else if held.tries >= TRIES {
        return false;
    }
    held.tries += 1;
    held.due = None;
    s.owner.held = Some(held);
    true
}
/// A page was read, so nothing is in its way.
pub(crate) fn release(s: &mut Desktop) {
    s.owner.held = None
}
fn read_held(s: &mut Desktop, now: f64, tx: &mut Tx) -> bool {
    let Some(held) = &mut s.owner.held else {
        return false;
    };
    match held.due {
        None => {
            held.due = Some(now + 1.);
            tx.wake_after(std::time::Duration::from_secs(1));
            false
        }
        Some(due) if now < due => {
            tx.wake_after(std::time::Duration::from_secs_f64((due - now).max(0.05)));
            false
        }
        Some(due) if due.is_finite() => {
            // The answer to this read says whether to wait again.
            held.due = Some(f64::NEG_INFINITY);
            s.reload();
            true
        }
        Some(_) => false,
    }
}

/// Something the host said or needs from the window.
pub(crate) fn signal(s: &mut Desktop, signal: Signal, tx: &mut Tx) {
    match signal {
        Signal::Event(name, payload) => event(s, &name, payload),
        Signal::OnMain(work) => work(),
        Signal::OpenUrl(url) => {
            if !native::open_settings(&url) {
                open_url(s, &url, tx)
            }
        }
        // Feedback has a service of its own for these.
        Signal::Command(_) | Signal::Shortcut(..) => {}
        Signal::Protection(status) => {
            s.owner.lifecycle = status;
            crate::tray::refresh(s)
        }
        // The window reads the same status document itself.
        Signal::Health { .. } => {}
        Signal::OpenWindow => crate::app_menu::show(s),
        Signal::ShowSettings => {
            crate::app_menu::show(s);
            if !s.in_setup {
                s.go(crate::Section::Settings)
            }
        }
        Signal::Notify { title, body } => native::notify(&title, &body),
        Signal::Message(message) => native::ask(message),
        Signal::File(request) => native::pick(request, tx),
        Signal::Exit { relaunch: true } => {
            crate::instance::relaunching();
            tx.relaunch()
        }
        Signal::Exit { relaunch: false } => tx.quit(),
    }
}

fn event(s: &mut Desktop, name: &str, payload: Value) {
    match name {
        "openbox://startup-upgrade" => startup_changed(s, payload),
        "openbox://setup" => crate::setup::live::changed(s, payload),
        "openbox://managed-engine" => {
            s.owner.engine_heard = true;
            s.owner.engine = payload
        }
        "openbox://protection-lifecycle" => {
            let settled = payload["busy"] == false;
            s.owner.lifecycle = payload;
            crate::tray::refresh(s);
            if settled && s.scope == Route::Ready && !s.loading {
                s.reload()
            }
        }
        "openbox://install" => {
            s.owner.helper_known = true;
            s.owner.helper = payload
        }
        "openbox://update" => {
            s.owner.update_asked = false;
            s.owner.forget("update");
            s.owner.update = payload
        }
        "openbox://agent-download" => {
            let Some(provider) = payload["provider"].as_str().map(str::to_owned) else {
                return;
            };
            let ready = payload["phase"] == "ready";
            s.owner.downloads.insert(provider, payload);
            if ready {
                crate::setup::live::downloaded(s)
            }
        }
        _ => {}
    }
}

/// Only secure and email links leave the app.
pub(crate) fn open_url(s: &mut Desktop, url: &str, tx: &mut Tx) {
    let safe = url.starts_with("https://") || url.starts_with("mailto:");
    if !safe || tx.open_url(url).is_err() {
        let why = if safe {
            "Couldn’t open your browser."
        } else {
            "Catalyst only opens secure (https) and email links."
        };
        s.owner.fail("browser", why)
    }
}

/// What has to be asked again while the window is open.
pub(crate) fn poll(s: &mut Desktop, now: f64, tx: &mut Tx) -> bool {
    if s.owner.connected() && s.scope == Route::Ready {
        protect::look(s);
        helper::look(s);
        organization::look(s)
    }
    if s.owner.quitting.is_some() {
        if s.owner.finishing().is_none() {
            tx.quit();
            return true;
        }
        tx.wake_after(std::time::Duration::from_millis(200));
    }
    let opened = first_focus(s);
    if s.owner.focused != opened {
        s.owner.focused = opened;
        if let Some(key) = opened {
            tx.focus_when_shown(key, true)
        }
    }
    read_held(s, now, tx) || opening::poll(s, now, tx) || connection::poll(s, now, tx)
}

/// The control the front dialog opens on: its safe answer, or the one that
/// simply goes on. It shows its ring, since Return would press it.
fn first_focus(s: &Desktop) -> Option<&'static str> {
    if s.owner.question.is_some() {
        Some("explain-done")
    } else if update::open(s) {
        Some(update::first(s))
    } else if admin::open(s) {
        Some("admin-close")
    } else if relay::open(s) {
        Some("relay-cancel")
    } else if organization::open(s) {
        Some("organization-back")
    } else if s.owner.test.is_some() {
        Some("connection-close")
    } else if let Some(transfer) = &s.owner.transfer {
        transfer.first()
    } else if removal::open(s) {
        Some("removal-cancel")
    } else if s.owner.repairing {
        Some("engine-cancel")
    } else {
        crate::setup::live::first_focus(s)
    }
}

/// Quit was chosen. A step that must not be cut off ends first, and both the
/// window and the menu bar say what that is.
pub(crate) fn quit_request(s: &mut Desktop, tx: &mut Tx) -> rune::QuitResponse {
    let Some(what) = s.owner.finishing() else {
        return rune::QuitResponse::Quit;
    };
    s.owner.quitting = Some(what);
    crate::tray::refresh(s);
    tx.wake_after(std::time::Duration::from_millis(200));
    rune::QuitResponse::Defer
}

/// Whether one of the owner's dialogs is open over the window.
pub(crate) fn modal(s: &Desktop) -> bool {
    s.owner.transfer.is_some()
        || s.owner.test.is_some()
        || s.owner.repairing
        || removal::open(s)
        || admin::open(s)
        || organization::open(s)
        || relay::open(s)
        || s.owner.question.is_some()
        || update::open(s)
}

/// The owner's dialogs, over whatever the window shows.
pub(crate) fn overlay(s: &Desktop, dark: bool) -> Vec<rune::El> {
    if !s.owner.connected() {
        return Vec::new();
    }
    let p = crate::theme::Palette::new(dark);
    let k = crate::theme::kit(dark);
    let mut menus = Vec::new();
    let mut all: Vec<rune::El> = [
        protect::repair_dialog(s, p, &k),
        removal::dialog(s, p, &k),
        backup::dialog(s, p, &k, &mut menus),
        connection::dialog(s, p, &k),
        organization::dialog(s, p, &k),
        relay::dialog(s, p, &k),
        admin::dialog(s, p, &k),
        update::dialog(s, p, &k),
        explain::dialog(s, p, &k),
    ]
    .into_iter()
    .flatten()
    .collect();
    all.append(&mut menus);
    all
}
