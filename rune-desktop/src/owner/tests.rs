//! The owner's screens against a host that only writes down what it is asked.
//! Nothing here can start a program, write a file or raise a prompt.
use super::*;
use crate::{Desktop, Section, startup::Route, view};
use rune::{Env, Runtime};
use std::sync::Mutex;

pub(crate) struct Asked {
    pub command: String,
    pub args: Value,
    heard: Option<Heard>,
    done: Option<Done>,
}
#[derive(Default)]
pub(crate) struct Scripted {
    asked: Mutex<Vec<Asked>>,
    pub deeds: Mutex<Vec<Deed>>,
    /// The usage events, which no screen waits for.
    pub usage: Mutex<Vec<Value>>,
    finishing: Mutex<Option<&'static str>>,
    updates: bool,
}
impl Host for Scripted {
    fn call(&self, command: &str, args: Value, heard: Option<Heard>, done: Done) {
        if command == "analytics_track" {
            return self.usage.lock().unwrap().push(args);
        }
        self.asked.lock().unwrap().push(Asked {
            command: command.into(),
            args,
            heard,
            done: Some(done),
        });
    }
    fn tell(&self, deed: Deed) {
        self.deeds.lock().unwrap().push(deed)
    }
    fn updates(&self) -> bool {
        self.updates
    }
    fn finishing(&self) -> Option<&'static str> {
        *self.finishing.lock().unwrap()
    }
}

pub(crate) struct Window {
    pub rt: Runtime<Desktop>,
    pub host: Arc<Scripted>,
    now: f64,
}
impl Window {
    pub fn new(prepare: impl FnOnce(&mut Desktop)) -> Self {
        Self::sized((1000., 900.), false, prepare)
    }
    pub fn sized(size: (f32, f32), dark: bool, prepare: impl FnOnce(&mut Desktop)) -> Self {
        let host = Arc::new(Scripted {
            updates: true,
            ..Default::default()
        });
        let mut s = Desktop::default();
        s.owner = State::with(host.clone());
        s.changes.script = Some(Default::default());
        prepare(&mut s);
        let mut rt = Runtime::new(s, view, size, Env::new(dark, 1.));
        rt.frame(0.);
        let mut window = Self { rt, host, now: 0. };
        window.settle();
        window
    }
    pub fn settle(&mut self) {
        self.rt.frame(1. / 60.);
        self.rt.settle_all();
        self.rt.frame(0.);
    }
    pub fn after(&mut self, seconds: f64) {
        self.now += seconds;
        let now = self.now;
        self.rt.update(move |s, tx| {
            crate::poll(s, now, tx);
        });
        self.settle();
    }
    pub fn has(&self, words: &str) -> bool {
        let all = self.rt.elements();
        all.iter()
            .any(|e| !e.exiting && e.text.as_deref().is_some_and(|t| t.contains(words)))
    }
    pub fn shows(&self, all: &[&str]) {
        for words in all {
            assert!(self.has(words), "missing {words:?}\n{}", self.words());
        }
    }
    fn words(&self) -> String {
        let all = self.rt.elements();
        let all = all.iter().filter(|e| !e.exiting);
        all.filter_map(|e| e.text.clone())
            .collect::<Vec<_>>()
            .join("\n")
    }
    pub fn click(&mut self, key: &str) {
        let place = self.rt.find(key);
        let (x, y) = place.unwrap_or_else(|| panic!("missing {key}\n{}", self.words()));
        self.rt.pointer_down(x, y);
        self.rt.pointer_up(x, y);
        self.settle();
    }
    pub fn type_in(&mut self, key: &str, words: &str) {
        self.click(key);
        self.rt.paste(words.to_owned());
        self.settle();
    }
    pub fn asked(&self) -> Vec<String> {
        let asked = self.host.asked.lock().unwrap();
        let waiting = asked.iter().filter(|a| a.done.is_some());
        waiting.map(|a| a.command.clone()).collect()
    }
    /// Answers the oldest unanswered call of a command, and says what it was.
    pub fn answer(&mut self, command: &str, reply: Reply) -> Value {
        let found = {
            let mut asked = self.host.asked.lock().unwrap();
            let found = asked
                .iter_mut()
                .find(|a| a.command == command && a.done.is_some());
            found.map(|a| (a.args.clone(), a.done.take().unwrap()))
        };
        let (args, done) =
            found.unwrap_or_else(|| panic!("{command} was not asked: {:?}", self.asked()));
        self.rt.update(move |s, _| done(s, reply));
        self.settle();
        args
    }
    /// One line a running command prints.
    pub fn say(&mut self, command: &str, event: Value) {
        let mut event = event;
        event["schema_version"] = 1.into();
        let heard = {
            let asked = self.host.asked.lock().unwrap();
            let found = asked
                .iter()
                .find(|a| a.command == command && a.done.is_some());
            found.and_then(|a| a.heard.clone())
        };
        let heard = heard.unwrap_or_else(|| panic!("{command} does not run"));
        let line = json!({"kind":"line","line":event.to_string()});
        self.rt.update(move |s, _| heard(s, line));
        self.settle();
    }
    /// The CLI command that runs under `command` ends with this document.
    pub fn ends(&mut self, command: &str, event: Value) -> Vec<String> {
        self.say(command, event);
        let heard = {
            let asked = self.host.asked.lock().unwrap();
            let found = asked
                .iter()
                .find(|a| a.command == command && a.done.is_some());
            found.and_then(|a| a.heard.clone()).unwrap()
        };
        let exit = json!({"kind":"exit","code":0,"stderr":"","mutating":false});
        self.rt.update(move |s, _| heard(s, exit));
        let args = self.answer(command, Ok(Value::Null));
        let args = args["args"].as_array().unwrap().iter();
        args.map(|v| v.as_str().unwrap().to_owned()).collect()
    }
    pub fn hear(&mut self, name: &'static str, payload: Value) {
        self.rt
            .update(move |s, tx| signal(s, Signal::Event(name.into(), payload), tx));
        self.settle();
    }
    /// Answers what a ready window asks by itself.
    pub fn quiet(&mut self) {
        for _ in 0..8 {
            for (command, reply) in [
                (
                    "managed_engine_status",
                    json!({"state":"current","message":""}),
                ),
                (
                    "protection_lifecycle_status",
                    json!({"phase":"active","eligible":true,"busy":false,"reason":"","message":""}),
                ),
                ("notifications_enabled", json!(true)),
                ("install_status", Value::Null),
            ] {
                if self.asked().iter().any(|a| a == command) {
                    self.answer(command, Ok(reply));
                }
            }
        }
    }
}

pub(crate) fn prerequisites() -> Value {
    json!({"schema_version":1,"mode":"standalone","recovery_required":false,
        "setup_complete":false,"protection_suspended":false,
        "tools":[{"provider":"codex","installed":true,"selected":true,"governed":false,
            "sign_in":"signed_in","runtime_version":"1.2.3","runtime_source":"external"}],
        "checker_options":[{"provider":"codex","available":true,
            "models":[{"model":"gpt-6","efforts":["low","default"]}]}]})
}
fn own_copy(installed: bool, signed: bool) -> Value {
    let mut doc = prerequisites();
    doc["tools"][0]["runtime_source"] = json!("bundled");
    doc["tools"][0]["installed"] = json!(installed);
    doc["tools"][0]["sign_in"] = json!(if signed { "signed_in" } else { "signed_out" });
    if !signed {
        doc["checker_options"][0] = json!({"provider":"codex","available":false})
    }
    doc
}
fn status() -> Value {
    json!({"schema_version":1,"mode":"standalone","health":"ok","health_reasons":[],
        "cli_version":"0.3.0","lanes":[],"tools":[{"provider":"codex","installed":true,
            "selected":true,"governed":true,"hooks_state":"managed","sign_in":"signed_in"}]})
}

/// A window on the first page of setup.
pub(crate) fn choosing(doc: Value) -> Window {
    let mut w = Window::new(open);
    w.answer(
        "startup_upgrade_status",
        Ok(json!({"phase":"ready","message":""})),
    );
    w.answer(
        "backup_status",
        Ok(json!({"historyAvailable":false,"recoveryRequired":false})),
    );
    w.answer("setup_prerequisites", Ok(doc));
    assert!(w.rt.state.scope == Route::Setup && w.rt.state.in_setup);
    w
}
/// A window over a finished setup, on one page.
pub(crate) fn working(section: Section) -> Window {
    let mut w = Window::new(|s| {
        s.scope = Route::Ready;
        s.status = status();
        s.docs.insert("status", status());
        s.nav.go(section);
        s.owner.startup = json!({"phase":"ready"});
    });
    for _ in 0..4 {
        w.after(1.);
    }
    w.quiet();
    w
}

mod access;
mod after;
mod joining;
mod opening;
mod pictures;
mod setting_up;
#[cfg(target_os = "macos")]
mod whole;
