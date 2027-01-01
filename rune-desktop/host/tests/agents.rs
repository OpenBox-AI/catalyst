//! Whole conversations with stand-in agents: real processes, the real wire
//! formats and the shipping host, in a throwaway folder. Live chats are a
//! trial the shipping source allows only in debug builds on Apple silicon.
#![cfg(all(debug_assertions, target_os = "macos", target_arch = "aarch64"))]
use rune_workspace_host::{Installation, Workspace};
use serde_json::{json, Value};
use std::{
    path::PathBuf,
    sync::{
        atomic::{AtomicBool, Ordering},
        mpsc::channel,
        Arc,
    },
    time::{Duration, Instant},
};

const AGENTS: [&str; 3] = ["claude-code", "codex", "muse"];
const LONG: Duration = Duration::from_secs(20);

struct Lab {
    folder: tempfile::TempDir,
    ready: Arc<AtomicBool>,
    /// A CLI may be started.
    granted: Arc<AtomicBool>,
    host: Option<Workspace>,
}
#[derive(Clone)]
struct Chat {
    run: String,
    generation: u64,
}

impl Lab {
    fn new() -> Self {
        let folder = tempfile::tempdir().unwrap();
        let stand_in = std::env::current_exe().unwrap();
        let stand_in = stand_in
            .ancestors()
            .nth(2)
            .unwrap()
            .join("examples/stand_in");
        for name in ["openbox", "claude", "codex", "muse"] {
            std::fs::copy(&stand_in, folder.path().join(name)).unwrap();
        }
        std::fs::create_dir(folder.path().join("work")).unwrap();
        let ready = Arc::new(AtomicBool::new(true));
        let gate = ready.clone();
        let allowed = Arc::new(AtomicBool::new(true));
        let granted = allowed.clone();
        let cli = folder.path().join("openbox");
        let host = Workspace::new(Installation {
            stable: cli.clone(),
            cli: Arc::new(move || granted.load(Ordering::Acquire).then(|| cli.clone())),
            ready: Arc::new(move || gate.load(Ordering::Acquire)),
        })
        .unwrap();
        Self {
            folder,
            ready,
            granted: allowed,
            host: Some(host),
        }
    }
    fn work(&self) -> PathBuf {
        self.folder.path().join("work")
    }
    /// Changes one of the stand-ins' answers.
    fn tell(&self, name: &str, value: &str) {
        std::fs::write(self.folder.path().join(name), value).unwrap();
    }
    fn log(&self) -> Vec<String> {
        let text = std::fs::read_to_string(self.folder.path().join("log")).unwrap_or_default();
        text.lines().map(str::to_owned).collect()
    }
    /// Every process a stand-in agent logged as started, and its helpers.
    fn processes(&self) -> Vec<i32> {
        self.log()
            .iter()
            .filter_map(|line| {
                let mut words = line.split(' ');
                let pid = words.next()?;
                match (words.next()?, words.next()?) {
                    ("helper", child) => child.parse().ok(),
                    (_, "started") => pid.parse().ok(),
                    _ => None,
                }
            })
            .collect()
    }
    fn all_gone(&self) {
        let pids = self.processes();
        assert!(!pids.is_empty());
        let until = Instant::now() + Duration::from_secs(5);
        // SAFETY: signal 0 only asks whether the process exists.
        while pids.iter().any(|pid| unsafe { libc::kill(*pid, 0) } == 0) {
            assert!(Instant::now() < until, "still running: {pids:?}");
            std::thread::sleep(Duration::from_millis(20));
        }
    }

    fn ask(&self, request: Value, folder: Option<PathBuf>) -> Value {
        let (tx, rx) = channel();
        let host = self.host.as_ref().unwrap();
        host.call(request, folder, move |reply| tx.send(reply).unwrap());
        rx.recv_timeout(LONG).expect("the host answers")
    }
    fn call(&self, mut request: Value) -> Value {
        request["version"] = json!(1);
        if request["id"].is_null() {
            request["id"] = json!(id());
        }
        self.ask(request, None)
    }
    fn project(&self) -> String {
        let pick = json!({"version":1,"id":id(),"action":"pickProject"});
        let reply = self.ask(pick, Some(self.work()));
        assert_eq!(reply["kind"], "project", "{reply}");
        reply["project"].as_str().unwrap().into()
    }
    fn inspect(&self, agent: &str, session: Option<&str>) -> Value {
        let project = self.project();
        self.call(
            json!({"action":"inspect","provider":agent,"project":project,"sessionRef":session}),
        )
    }
    fn start(&self, agent: &str) -> Chat {
        let shown = self.inspect(agent, None);
        assert_eq!(shown["kind"], "disclosure", "{agent}: {shown}");
        let reply = self.call(
            json!({"action":"start","ticket":shown["ticket"],"trust":true,"consent":true,"mode":"execute"}),
        );
        assert_eq!(reply["kind"], "started", "{agent}: {reply}");
        Chat {
            run: reply["run"].as_str().unwrap().into(),
            generation: reply["generation"].as_u64().unwrap(),
        }
    }
    fn on(&self, chat: &Chat, mut request: Value) -> Value {
        request["run"] = json!(chat.run);
        request["generation"] = json!(chat.generation);
        self.call(request)
    }
    fn send(&self, chat: &Chat, text: &str) -> String {
        let reply = self.on(chat, json!({"action":"send","text":text}));
        assert_eq!(reply["kind"], "accepted", "{reply}");
        reply["turn"].as_str().unwrap().into()
    }
    fn poll(&self, chat: &Chat) -> Value {
        self.on(chat, json!({"action":"poll","after":0}))
    }
    /// Waits for a state of the chat, the way the window polls for it.
    fn until(&self, chat: &Chat, what: &str, found: impl Fn(&Value) -> bool) -> Value {
        let end = Instant::now() + LONG;
        loop {
            let snapshot = self.poll(chat);
            if found(&snapshot) {
                return snapshot;
            }
            assert!(Instant::now() < end, "no {what}: {snapshot}");
            std::thread::sleep(Duration::from_millis(15));
        }
    }
    fn heard(&self, words: &str) -> usize {
        self.log()
            .iter()
            .filter(|line| line.contains(" heard ") && line.contains(words))
            .count()
    }
}
impl Drop for Lab {
    fn drop(&mut self) {
        if let Some(host) = self.host.take() {
            host.close();
        }
    }
}

fn id() -> String {
    uuid::Uuid::new_v4().to_string()
}
fn events<'a>(snapshot: &'a Value, turn: &str) -> Vec<(&'a str, &'a str)> {
    snapshot["events"]
        .as_array()
        .unwrap()
        .iter()
        .filter(|event| event["turn"] == turn)
        .map(|event| {
            (
                event["type"].as_str().unwrap(),
                event["text"].as_str().unwrap(),
            )
        })
        .collect()
}
fn ended(kind: &'static str) -> impl Fn(&Value) -> bool {
    move |s| {
        s["turn"].is_null()
            && s["events"]
                .as_array()
                .and_then(|e| e.last())
                .is_some_and(|e| e["type"] == kind)
    }
}
fn has_text(words: &'static str) -> impl Fn(&Value) -> bool {
    move |s| s["events"].to_string().contains(words)
}

#[test]
fn a_reply_streams_with_its_actions_and_the_chat_is_recorded_once() {
    for agent in AGENTS {
        let lab = Lab::new();
        let chat = lab.start(agent);
        let turn = lab.send(&chat, "work on it");
        let snapshot = lab.until(&chat, "end", ended("completed"));
        let seen = events(&snapshot, &turn);
        let kinds: Vec<_> = seen.iter().map(|(kind, _)| *kind).collect();
        assert_eq!(kinds[0], "text", "{agent}");
        assert!(kinds.contains(&"toolStart") && kinds.contains(&"toolResult"));
        let text = |s: &str| seen.iter().any(|(_, words)| words.contains(s));
        for words in ["I’ll run the tests.", "42 passed", "All tests pass."] {
            assert!(text(words), "{agent}: {words} in {seen:?}");
        }
        assert_eq!(snapshot["gap"], false);
        // The CLI links the agent's own thread to this project, once.
        lab.send(&chat, "work again");
        lab.until(&chat, "second end", |s| {
            let done = |e: &&Value| e["type"] == "completed";
            s["events"].as_array().unwrap().iter().filter(done).count() == 2
        });
        let thread = snapshot["providerSessionId"].as_str().unwrap().to_owned();
        let end = Instant::now() + LONG;
        let recorded = || {
            lab.log()
                .into_iter()
                .filter(|line| line.contains("workspace-interaction"))
                .collect::<Vec<_>>()
        };
        while recorded().is_empty() && Instant::now() < end {
            std::thread::sleep(Duration::from_millis(20));
        }
        let recorded = recorded();
        assert_eq!(recorded.len(), 1, "{recorded:?}");
        assert!(recorded[0].contains(&thread) && recorded[0].contains("--interaction launch"));
    }
}

#[test]
fn an_action_waits_for_the_answer_and_gets_exactly_that_one() {
    for agent in AGENTS {
        for (allow, outcome) in [(true, "Removed it."), (false, "Left it alone.")] {
            let lab = Lab::new();
            let chat = lab.start(agent);
            let turn = lab.send(&chat, "ask first");
            let waiting = lab.until(&chat, "question", |s| s["pendingActionId"].is_string());
            assert!(has_text("rm build.log")(&waiting), "{agent}");
            let action = waiting["pendingActionId"].clone();
            let answer = |id: &Value| {
                lab.on(
                    &chat,
                    json!({"action":"permission","turn":turn,"actionId":id,"allow":allow}),
                )
            };
            assert_eq!(answer(&json!("another"))["reason"], "stale", "{agent}");
            assert_eq!(answer(&action)["kind"], "accepted", "{agent}");
            let end = lab.until(&chat, "end", ended("completed"));
            assert!(has_text(outcome)(&end), "{agent}: {end}");
            // An answer cannot be used again.
            assert_eq!(answer(&action)["reason"], "stale", "{agent}");
        }
    }
}

#[test]
fn stopping_a_reply_ends_that_turn_and_keeps_the_chat() {
    for agent in AGENTS {
        let lab = Lab::new();
        let chat = lab.start(agent);
        let turn = lab.send(&chat, "slow please");
        lab.until(&chat, "words", has_text("3 "));
        let busy = lab.on(&chat, json!({"action":"send","text":"echo me"}));
        assert_eq!(busy["reason"], "busy", "{agent}");
        let stop = lab.on(&chat, json!({"action":"cancel","turn":turn}));
        assert_eq!(stop["kind"], "accepted", "{agent}");
        lab.until(&chat, "stop", ended("cancelled"));
        lab.send(&chat, "echo after");
        let next = lab.until(&chat, "next reply", ended("completed"));
        assert!(has_text("You said: echo after")(&next), "{agent}");
        // Stopping also withdraws a question that was waiting.
        let turn = lab.send(&chat, "ask again");
        lab.until(&chat, "question", |s| s["pendingActionId"].is_string());
        lab.on(&chat, json!({"action":"cancel","turn":turn}));
        let end = lab.until(&chat, "second stop", ended("cancelled"));
        assert!(end["pendingActionId"].is_null(), "{agent}");
    }
}

#[test]
fn a_crash_or_unreadable_output_ends_the_chat_and_its_process() {
    for agent in AGENTS {
        for (message, before) in [
            ("crash now", "About to stop."),
            ("garbage please", "Before."),
            ("flood please", "Before."),
        ] {
            let lab = Lab::new();
            let chat = lab.start(agent);
            let turn = lab.send(&chat, message);
            let end = lab.until(&chat, "disconnect", |s| s["disconnected"] == true);
            let seen = events(&end, &turn);
            assert!(
                seen.iter().any(|(_, t)| t.contains(before)),
                "{agent} {message}: {seen:?}"
            );
            assert_eq!(seen.last().unwrap().0, "error", "{agent} {message}");
            lab.all_gone();
            let again = lab.on(&chat, json!({"action":"send","text":"echo"}));
            assert_eq!(again["kind"], "unsupported", "{agent} {message}");
            assert_eq!(lab.heard("echo"), 0, "nothing is sent to a dead agent");
        }
    }
}

#[test]
fn an_agent_that_ignores_stop_is_ended_with_everything_it_started() {
    for agent in AGENTS {
        for message in ["deaf please", "helper please"] {
            let lab = Lab::new();
            let chat = lab.start(agent);
            let turn = lab.send(&chat, message);
            lab.until(&chat, "words", |s| {
                !s["events"].as_array().unwrap().is_empty()
            });
            lab.on(&chat, json!({"action":"cancel","turn":turn}));
            lab.until(&chat, "disconnect", |s| s["disconnected"] == true);
            lab.all_gone();
        }
    }
}

#[test]
fn closing_a_chat_or_quitting_in_the_middle_leaves_nothing_running() {
    for agent in AGENTS {
        let mut lab = Lab::new();
        let closed = lab.start(agent);
        lab.send(&closed, "slow please");
        assert_eq!(lab.on(&closed, json!({"action":"close"}))["kind"], "closed");
        lab.all_gone();
        assert_eq!(lab.poll(&closed)["reason"], "stale");
        for message in ["slow please", "helper please", "deaf please"] {
            let chat = lab.start(agent);
            lab.send(&chat, message);
            lab.until(&chat, "words", |s| {
                !s["events"].as_array().unwrap().is_empty()
            });
        }
        let started = Instant::now();
        lab.host.take().unwrap().close();
        assert!(started.elapsed() < Duration::from_secs(12), "{agent}");
        lab.all_gone();
    }
}

#[test]
fn repeating_a_request_never_sends_a_message_twice() {
    for agent in AGENTS {
        let lab = Lab::new();
        let chat = lab.start(agent);
        let request = json!({"action":"send","text":"echo once","id":id()});
        let first = lab.on(&chat, request.clone());
        lab.until(&chat, "end", ended("completed"));
        assert_eq!(lab.on(&chat, request.clone()), first, "{agent}");
        let mut other = request;
        other["text"] = json!("echo other");
        assert_eq!(lab.on(&chat, other)["reason"], "invalid", "{agent}");
        assert_eq!((lab.heard("echo once"), lab.heard("echo other")), (1, 0));
    }
}

#[test]
fn a_changed_account_agent_or_project_stops_the_next_message() {
    for agent in AGENTS {
        for (file, value, reason) in [
            ("generation", "g2", "accountChanged"),
            ("auth", "signed_out", "accountChanged"),
            ("auth", "api_key", "unknownBilling"),
            ("engine", "available", "engineMismatch"),
            ("version", "2.0.0", "stale"),
            ("manifest", "", "unavailable"),
        ] {
            let lab = Lab::new();
            let chat = lab.start(agent);
            lab.tell(file, value);
            let reply = lab.on(&chat, json!({"action":"send","text":"echo late"}));
            assert_eq!(reply["reason"], reason, "{agent} {file}={value}");
            assert_eq!(lab.heard("echo late"), 0);
        }
        let lab = Lab::new();
        let chat = lab.start(agent);
        std::fs::rename(lab.work(), lab.folder.path().join("moved")).unwrap();
        std::fs::create_dir(lab.work()).unwrap();
        let reply = lab.on(&chat, json!({"action":"send","text":"echo late"}));
        assert_eq!(reply["reason"], "projectChanged", "{agent}");
        assert_eq!(lab.heard("echo late"), 0);
    }
}

#[test]
fn a_chat_starts_only_after_consent_and_only_when_catalyst_is_ready() {
    for agent in AGENTS {
        let lab = Lab::new();
        let shown = lab.inspect(agent, None);
        assert_eq!(shown["resume"], false);
        assert_eq!(shown["modes"], json!(["execute"]), "{agent}");
        assert_eq!(shown["apiBilling"], false);
        let start = |ticket: &Value, trust: bool| {
            lab.call(json!({"action":"start","ticket":ticket,"trust":trust,"consent":true}))
        };
        assert_eq!(start(&shown["ticket"], false)["reason"], "consentRequired");
        assert_eq!(
            start(&shown["ticket"], true)["reason"],
            "stale",
            "a ticket is used once"
        );
        lab.ready.store(false, Ordering::Release);
        assert_eq!(lab.inspect(agent, None)["reason"], "unavailable");
        // Nothing but the account question ever ran in the project's name.
        assert_eq!(lab.heard("thread/start") + lab.heard("session/new"), 0);
    }
}

#[test]
fn a_recorded_chat_can_be_read_but_never_taken_over() {
    let session = format!("sref1_{}", "a".repeat(64));
    for agent in AGENTS {
        let lab = Lab::new();
        let reply = lab.inspect(agent, Some(&session));
        assert_eq!(reply["reason"], "unsafeResume", "{agent}");
        assert_eq!(lab.processes().len(), 0, "no agent was started for it");
        // Its folder can still be used for a new chat.
        lab.tell("project", lab.work().to_str().unwrap());
        let chosen = lab.call(json!({"action":"selectProject","sessionRef":session}));
        assert_eq!(chosen["kind"], "project", "{chosen}");
    }
}

#[test]
fn commands_and_files_reach_the_agent_as_it_expects_them() {
    for agent in AGENTS {
        let lab = Lab::new();
        let chat = lab.start(agent);
        lab.until(&chat, "commands", |_| {
            let reply = lab.on(&chat, json!({"action":"catalog"}));
            reply["entries"].as_array().is_some_and(|e| !e.is_empty())
        });
        let catalog = lab.on(&chat, json!({"action":"catalog"}));
        let entries = catalog["entries"].as_array().unwrap();
        let review = entries.iter().find(|e| e["label"] == "review").unwrap();
        let reply = lab.on(
            &chat,
            json!({"action":"invoke","revision":catalog["revision"],"entry":review["id"],"text":"the last change"}),
        );
        assert_eq!(reply["kind"], "accepted", "{agent}: {reply}");
        lab.until(&chat, "end", ended("completed"));
        assert_eq!(lab.heard("the last change"), 1);
        let file = json!([{"name":"notes.txt","mime":"text/plain","data":"remember the tests"}]);
        let reply = lab.on(
            &chat,
            json!({"action":"send","text":"echo this","attachments":file}),
        );
        assert_eq!(reply["kind"], "accepted", "{agent}: {reply}");
        lab.until(&chat, "second end", ended("completed"));
        assert_eq!(lab.heard("remember the tests"), 1, "{agent}");
        std::fs::write(lab.work().join("readme.md"), "one\ntwo\nthree\n").unwrap();
        let read = |path: &str| {
            lab.on(
                &chat,
                json!({"action":"readContext","path":path,"start":2,"end":2}),
            )
        };
        assert_eq!(read("readme.md")["text"], "two\n", "{agent}");
        assert_eq!(read("../log")["kind"], "unsupported", "{agent}");
    }
}

#[test]
fn two_windows_on_one_project_keep_their_own_agents() {
    for agent in AGENTS {
        let (one, two) = (Lab::new(), Lab::new());
        let first = one.start(agent);
        // The second app works in the first one's folder.
        let pick = json!({"version":1,"id":id(),"action":"pickProject"});
        let project = two.ask(pick, Some(one.work()))["project"].clone();
        let shown = two.call(json!({"action":"inspect","provider":agent,"project":project}));
        let started = two
            .call(json!({"action":"start","ticket":shown["ticket"],"trust":true,"consent":true}));
        let second = Chat {
            run: started["run"].as_str().unwrap().into(),
            generation: started["generation"].as_u64().unwrap(),
        };
        one.send(&first, "slow please");
        one.until(&first, "words", has_text("2 "));
        two.send(&second, "echo mine");
        let reply = two.until(&second, "end", ended("completed"));
        assert_ne!(
            reply["providerSessionId"],
            one.poll(&first)["providerSessionId"]
        );
        // Neither can reach into the other, and closing one spares the other.
        assert_eq!(two.poll(&first)["reason"], "stale", "{agent}");
        two.on(&second, json!({"action":"close"}));
        two.all_gone();
        one.until(&first, "more words", has_text("40 "));
    }
}

/// The envelope's version and the reviewed snapshot share one name, so the
/// shipping host drops the snapshot and refuses the comment. This fails when
/// that is fixed there, and the review can then be sent from here too.
#[test]
fn a_comment_on_a_reviewed_line_cannot_reach_the_agent_yet() {
    let lab = Lab::new();
    let chat = lab.start("codex");
    lab.send(&chat, "echo first");
    lab.until(&chat, "end", ended("completed"));
    std::fs::write(lab.work().join("new.txt"), "one\n").unwrap();
    let review = lab.on(&chat, json!({"action":"review"}));
    assert_eq!(review["kind"], "review", "{review}");
    assert_eq!(review["changes"][0]["path"], "new.txt", "{review}");
    let comment = |version: Value| {
        lab.ask(
            json!({"version":version,"id":id(),"action":"requestRevision","run":chat.run,
                "generation":chat.generation,"path":"new.txt","line":1,"side":"after","text":"Why?"}),
            None,
        )
    };
    assert_eq!(comment(json!(1))["reason"], "invalid");
    assert_eq!(comment(review["version"].clone())["reason"], "invalid");
    assert_eq!(lab.heard("Why?"), 0);
}

/// The app lost its standing while a chat was open: `ready` was asked just
/// before, so only the program itself can still refuse.
#[test]
fn no_chat_starts_a_command_line_tool_once_none_may_run() {
    for agent in AGENTS {
        let lab = Lab::new();
        let chat = lab.start(agent);
        lab.send(&chat, "echo first");
        lab.until(&chat, "end", ended("completed"));
        // The thread is linked to the project once, on its own time.
        std::thread::sleep(Duration::from_millis(300));
        let asked = || {
            let log = lab.log();
            log.iter().filter(|l| l.contains(" openbox ")).count()
        };
        let before = asked();
        lab.granted.store(false, Ordering::Release);
        assert!(lab.ready.load(Ordering::Acquire));
        let shown = lab.inspect(agent, None);
        assert_ne!(shown["kind"], "disclosure", "{agent}: {shown}");
        let refused = lab.on(&chat, json!({"action":"send","text":"echo second"}));
        assert_ne!(refused["kind"], "accepted", "{agent}: {refused}");
        assert_eq!(asked(), before, "{agent}");
        assert_eq!(lab.heard("echo second"), 0, "{agent}");
    }
}
