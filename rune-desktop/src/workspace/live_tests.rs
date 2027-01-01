//! Live chats through the window itself: its controls, the shipping host, and
//! stand-in agents that are real processes in a throwaway folder. Build the
//! stand-ins first; see "Live chats" in docs/rune-desktop.md.
use super::live::store;
use super::*;
use rune::{Env, Runtime};
use serde_json::json;
use std::{
    path::PathBuf,
    time::{Duration, Instant},
};

const LONG: Duration = Duration::from_secs(20);
const RECORD: &str = "sref1_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";

struct Lab {
    folder: tempfile::TempDir,
    rt: Runtime<Desktop>,
    closer: Option<live::Closer>,
    clock: Instant,
}

impl Lab {
    fn new() -> Self {
        let folder = tempfile::tempdir().unwrap();
        let built = std::env::current_exe().unwrap();
        let stand_in = built.ancestors().nth(2).unwrap().join("examples/stand_in");
        for name in ["openbox", "claude", "codex", "muse"] {
            std::fs::copy(&stand_in, folder.path().join(name)).expect("build the stand-ins first");
        }
        std::fs::create_dir(folder.path().join("work")).unwrap();
        let mut s = Desktop::default();
        s.scope = crate::startup::Route::Ready;
        s.nav.go(crate::Section::Workspace);
        s.changes.script = Some(Default::default());
        let closer = live::attach_stand_ins(&mut s, folder.path());
        let rt = Runtime::new(s, crate::view, (1300., 1400.), Env::new(false, 1.));
        Self {
            folder,
            rt,
            closer: Some(closer),
            clock: Instant::now(),
        }
    }
    fn work(&self) -> PathBuf {
        self.folder.path().join("work").canonicalize().unwrap()
    }
    fn tell(&self, name: &str, value: &str) {
        std::fs::write(self.folder.path().join(name), value).unwrap();
    }
    fn log(&self) -> String {
        std::fs::read_to_string(self.folder.path().join("log")).unwrap_or_default()
    }
    fn heard(&self, words: &str) -> usize {
        self.log()
            .lines()
            .filter(|line| line.contains(" heard ") && line.contains(words))
            .count()
    }
    fn all_gone(&self) {
        let log = self.log();
        let agents = log.lines().filter(|l| l.ends_with(" started"));
        let pids: Vec<i32> = agents
            .map(|l| l.split(' ').next().unwrap().parse().unwrap())
            .collect();
        assert!(!pids.is_empty());
        let until = Instant::now() + Duration::from_secs(5);
        // SAFETY: signal 0 only asks whether the process exists.
        while pids.iter().any(|pid| unsafe { libc::kill(*pid, 0) } == 0) {
            assert!(Instant::now() < until, "still running: {pids:?}");
            std::thread::sleep(Duration::from_millis(20));
        }
    }

    fn step(&mut self) {
        let now = self.clock.elapsed().as_secs_f64();
        self.rt.update(|s, tx| {
            crate::poll(s, now, tx);
            // Nothing answers a page read here.
            s.loading = false;
        });
        self.rt.frame(1. / 60.);
        self.rt.settle_all();
        self.rt.frame(0.);
    }
    fn until(&mut self, what: &str, found: impl Fn(&Self) -> bool) {
        let end = Instant::now() + LONG;
        loop {
            self.step();
            if found(self) {
                return;
            }
            assert!(
                Instant::now() < end,
                "no {what}\n{}\n{}",
                self.words().join("\n"),
                self.log()
            );
            std::thread::sleep(Duration::from_millis(10));
        }
    }
    fn words(&self) -> Vec<String> {
        let all = self.rt.elements();
        all.iter()
            .filter(|e| !e.exiting)
            .filter_map(|e| e.text.as_deref().map(str::to_owned))
            .collect()
    }
    fn has(&self, words: &str) -> bool {
        self.words().iter().any(|w| w.contains(words))
    }
    fn press(&mut self, key: &str) {
        self.rt.update(|_, tx| tx.scroll_into_view(key));
        self.step();
        let (x, y) = self
            .rt
            .find(key)
            .unwrap_or_else(|| panic!("missing {key}\n{}", self.words().join("\n")));
        self.rt.pointer_down(x, y);
        self.rt.pointer_up(x, y);
        self.step();
    }
    fn write(&mut self, words: &str) {
        self.rt.update(|s, _| {
            s.workspace.draft.text = TextEdit::new(words);
            conversation::changed(s);
        });
        self.step();
    }
    fn say(&mut self, words: &str) {
        self.write(words);
        self.press("draft-send");
    }
    fn choose(&mut self, agent: &'static str) {
        let folder = self.work().to_str().unwrap().to_owned();
        self.rt.update(|s, tx| {
            new_chat(s, tx);
            let draft = &mut s.workspace.draft;
            draft.agent = Some(agent);
            draft.pick_for_test(folder);
        });
        self.step();
    }
    fn start(agent: &'static str, words: &str) -> Self {
        let mut lab = Self::new();
        lab.open(agent, words);
        lab
    }
    fn open(&mut self, agent: &'static str, words: &str) {
        self.choose(agent);
        self.write(words);
        self.until("disclosure", |l| l.has("Starting lets"));
        self.press("draft-send");
        self.until("chat", |l| l.row().is_some());
    }
    fn row(&self) -> Option<&store::Row> {
        self.rt.state.workspace.live_chats.store.rows().first()
    }
    /// The reply ended, and the window shows it.
    fn ended(&mut self, words: &'static str) {
        self.until(words, |l| {
            l.row().is_some_and(|r| r.turn.is_none() && !r.busy) && l.has(words)
        });
    }
    /// Answers the page's reads of the chat's own record.
    fn record(&mut self, questions: Value) -> bool {
        let waiting = |s: &Desktop| {
            let script = s.changes.script.as_ref().unwrap();
            script.looked.len()
        };
        if waiting(&self.rt.state) == 0 {
            return false;
        }
        let row = self.row().unwrap();
        let doc = json!({"schema_version":1,"session_ref":RECORD,"session_id":row.provider_session_id,
            "tool":row.provider,"project_root":row.folder.path,"questions":questions,
            "goal":{"text":"Fix the tests","status":"active","source":"first_message","revision":3},
            "constraints":[{"id":"C-1","text":"Don’t change package.json"}]});
        self.rt.update(|s, _| {
            s.changes.script.as_mut().unwrap().looked.clear();
            s.seen(vec![Some(doc)]);
        });
        self.step();
        true
    }
    fn recorded(&mut self, questions: Value) {
        let end = Instant::now() + LONG;
        while !self.record(questions.clone()) {
            assert!(Instant::now() < end, "the record was never read");
            self.step();
            std::thread::sleep(Duration::from_millis(10));
        }
    }
}
impl Drop for Lab {
    fn drop(&mut self) {
        if let Some(closer) = self.closer.take() {
            closer.close();
        }
    }
}

#[test]
#[ignore = "requires the stand-in agents"]
fn a_first_message_starts_the_chosen_agent_and_its_reply_streams_in() {
    for (agent, name) in &AGENTS[1..] {
        let mut lab = Lab::new();
        lab.choose(agent);
        lab.until("check", |l| l.has("Starting lets"));
        assert!(lab.has(&format!(
            "Starting lets {name} run commands and change files in work."
        )));
        // No conversation exists until something is sent.
        for opened in ["thread/start", "session/new", "claude started"] {
            assert!(!lab.log().contains(opened), "{agent}: {opened}");
        }
        lab.press("draft-send");
        assert!(lab.row().is_none(), "an empty message starts nothing");
        lab.say("work on it");
        lab.until("chat", |l| l.row().is_some());
        lab.ended("All tests pass.");
        for words in [
            "work on it",
            "I’ll run the tests.",
            "Make changes mode",
            "Catalyst checks each action before it runs.",
        ] {
            assert!(lab.has(words), "{agent}: {words}\n{:?}", lab.words());
        }
        assert!(lab.rt.state.workspace.draft.text.text.is_empty());
        // The second message goes into the same chat.
        lab.say("again please");
        lab.ended("You said: again please");
        assert_eq!(lab.row().unwrap().messages.len(), 2);
        lab.press("chat-more-trigger");
        lab.press("close-chat");
        lab.until("end", |l| l.row().is_none());
        assert!(lab.rt.find("turn-log").is_none());
        lab.all_gone();
    }
}

#[test]
#[ignore = "requires the stand-in agents"]
fn an_agents_question_is_answered_once_by_its_own_buttons() {
    for (agent, _) in &AGENTS[1..] {
        for (key, outcome) in [
            ("turn-allow", "Removed it."),
            ("turn-decline", "Left it alone."),
        ] {
            let mut lab = Lab::start(agent, "ask first");
            lab.until("question", |l| l.rt.find("turn-allow").is_some());
            assert!(lab.has("rm build.log") && lab.has("Waiting for your decision"));
            // A second message can't slip in front of the answer.
            assert!(lab.rt.find("turn-queue").is_none());
            lab.press(key);
            lab.ended(outcome);
            assert!(lab.rt.find("turn-allow").is_none(), "{agent}");
        }
    }
}

#[test]
#[ignore = "requires the stand-in agents"]
fn a_working_agent_takes_follow_ups_in_order_and_stops_when_asked() {
    for (agent, name) in &AGENTS[1..] {
        let mut lab = Lab::start(agent, "slow count");
        lab.until("stream", |l| {
            l.has(&format!("{name} is working…")) && l.has("2 ")
        });
        for words in ["echo one", "echo two"] {
            lab.write(words);
            lab.press("turn-queue");
        }
        assert!(lab.has("2 queued · Sends when"), "{:?}", lab.words());
        lab.press("turn-stop");
        lab.until("stop", |l| l.has("Stopped") && l.has("2 queued · Paused"));
        assert_eq!(lab.heard("echo one"), 0);
        lab.press("queue-resume");
        lab.ended("You said: echo two");
        let sent: Vec<_> = lab
            .row()
            .unwrap()
            .messages
            .iter()
            .map(|m| &m.text)
            .collect();
        assert_eq!(sent, ["slow count", "echo one", "echo two"], "{agent}");
        assert!(lab.has(&format!("Received by {name}")));
    }
}

#[test]
#[ignore = "requires the stand-in agents"]
fn an_agent_that_crashes_or_talks_nonsense_leaves_its_chat_readable() {
    for (agent, _) in &AGENTS[1..] {
        for (words, kept) in [("crash", "About to stop."), ("garbage", "Before.")] {
            let mut lab = Lab::start(agent, words);
            lab.until("end of the agent", |l| {
                l.row().is_some_and(|r| r.disconnected)
            });
            assert!(lab.has("Agent disconnected. Earlier messages are still visible."));
            assert!(lab.has(kept), "{agent} {words}");
            // Nothing more can be sent, and checking again does not bring it back.
            lab.write("hello?");
            lab.press("draft-send");
            assert_eq!(lab.heard("hello?"), 0);
            lab.press("chat-reconnect");
            lab.until("answer", |l| l.row().is_some_and(|r| !r.busy));
            assert!(lab.row().unwrap().disconnected, "{agent}");
            lab.press("chat-more-trigger");
            lab.press("close-chat");
            lab.until("end", |l| l.row().is_none());
            lab.all_gone();
        }
    }
}

#[test]
#[ignore = "requires the stand-in agents"]
fn a_command_and_an_attached_file_reach_the_agent_as_themselves() {
    for (agent, _) in &AGENTS[1..] {
        let mut lab = Lab::start(agent, "echo first");
        lab.ended("You said: echo first");
        lab.until("commands", |l| l.row().is_some_and(|r| r.catalog.is_some()));
        let trigger = if *agent == "codex" { "$" } else { "/" };
        // Typed by hand it names nothing the agent confirmed.
        lab.write(&format!("{trigger}review"));
        lab.press("draft-send");
        assert!(lab.has("Select a command or skill from the suggestions before sending."));
        assert_eq!(lab.row().unwrap().messages.len(), 1);
        lab.rt.update(|s, tx| {
            let edit = &mut s.workspace.draft.text;
            edit.focused = true;
            edit.set_caret(edit.text.len());
            let enter = KeyEvent {
                key: Key::Enter,
                mods: Default::default(),
            };
            assert!(conversation::key(s, &enter, tx));
        });
        lab.step();
        lab.press("draft-send");
        lab.until("command", |l| l.has("Command sent"));

        lab.until("rest", |l| {
            l.row().is_some_and(|r| r.turn.is_none() && !r.busy)
        });
        lab.rt
            .update(|s, _| s.workspace.draft.stage_text("notes.txt", "remember"));
        lab.say("echo with a file");
        lab.until("file", |l| l.heard("remember") == 1);
        lab.until("rest", |l| {
            l.row().is_some_and(|r| r.turn.is_none() && !r.busy)
        });
        assert!(lab.has("notes.txt"));
    }
}

#[test]
#[ignore = "requires the stand-in agents"]
fn the_chats_own_record_opens_beside_it_and_its_decisions_are_answered_there() {
    let mut lab = Lab::start("codex", "work on it");
    lab.ended("All tests pass.");
    lab.press("chat-checks");
    assert!(lab.has("Checking Catalyst records…") || lab.has("Catalyst hasn’t recorded this chat"));
    let ask = json!([{"id":"Q-1","question_id":"Q-1","kind":"rule","provider":"codex",
        "session_ref":RECORD,"summary":"Edit package.json","reason":"Don’t change package.json",
        "asked_at":"2026-12-26T10:00:00Z",
        "action":{"type":"answer","session_ref":RECORD,"question_id":"Q-1"}}]);
    lab.recorded(ask);
    assert_eq!(lab.row().unwrap().session_ref.as_deref(), Some(RECORD));
    // The panel now shows this chat's goal, and the chat stays on screen.
    for words in [
        "Fix the tests",
        "Codex is waiting for you",
        "Edit package.json",
        "Decide on the paused action above.",
        "All tests pass.",
    ] {
        assert!(lab.has(words), "{words}\n{:?}", lab.words());
    }
    lab.press("chat-allow-Q-1");
    let script = lab.rt.state.changes.script.as_ref().unwrap();
    let sent = script.sent.last().unwrap().argv.join(" ");
    assert!(
        sent.starts_with("session answer")
            && sent.contains(RECORD)
            && sent.ends_with("Q-1 continue"),
        "{sent}"
    );
    lab.rt
        .update(|s, _| s.answer(Ok(json!({"event":"result","ok":true}))));
    lab.recorded(json!([]));
    assert!(!lab.has("is waiting for you"));
    // Leaving and coming back keeps the chat running, not its record alone.
    lab.rt.update(back_from_draft);
    lab.step();
    assert!(lab.rt.find("turn-log").is_none());
    assert!(lab.rt.state.filters.session.is_none());
    lab.press("turn-chat-0");
    assert!(lab.rt.find("turn-log").is_some());
    lab.say("echo still here");
    lab.ended("You said: echo still here");
}

#[test]
#[ignore = "requires the stand-in agents"]
fn a_record_of_another_chat_is_never_shown_beside_this_one() {
    let mut lab = Lab::start("claude-code", "work on it");
    lab.ended("All tests pass.");
    lab.until("read", |l| {
        let script = l.rt.state.changes.script.as_ref().unwrap();
        !script.looked.is_empty()
    });
    let row = lab.row().unwrap().clone();
    let good = json!({"schema_version":1,"session_ref":RECORD,"session_id":row.provider_session_id,
        "tool":row.provider,"project_root":row.folder.path,"goal":{},"constraints":[]});
    for (key, value) in [
        ("session_id", json!("another")),
        ("tool", json!("codex")),
        ("project_root", json!("/elsewhere")),
        ("archived", json!(true)),
    ] {
        let mut doc = good.clone();
        doc[key] = value;
        lab.rt.update(|s, _| {
            s.changes.script.as_mut().unwrap().looked.clear();
            s.seen(vec![Some(doc)]);
        });
        assert!(lab.row().unwrap().session_ref.is_none(), "{key}");
        assert!(lab.rt.state.filters.session.is_none(), "{key}");
        lab.until("next read", |l| {
            let script = l.rt.state.changes.script.as_ref().unwrap();
            !script.looked.is_empty()
        });
    }
}

#[test]
#[ignore = "requires the stand-in agents"]
fn reviewing_changes_compares_files_and_says_when_a_comment_did_not_arrive() {
    let mut lab = Lab::new();
    lab.tell("work/kept.txt", "one\ntwo\n");
    lab.open("codex", "work on it");
    lab.ended("All tests pass.");
    lab.tell("work/kept.txt", "one\n2\n");
    lab.press("review-changes");
    lab.until("comparison", |l| {
        l.has("Changed file") || l.has("modified · kept.txt")
    });
    for words in [
        "What Codex reported",
        "Codex said completed for #",
        "− Before · + After",
        "Available once Catalyst has recorded this chat.",
    ] {
        assert!(lab.has(words), "{words}\n{:?}", lab.words());
    }
    assert!(lab.rt.find("review-send").is_none());
    lab.press("review-line-after-2");
    assert!(lab.has("Comment on after line 2"));
    lab.rt.update(|s, _| conversation::write_comment(s, "Why?"));
    lab.step();
    lab.press("review-send");
    lab.until("answer", |l| {
        l.has("We can’t confirm your comment reached the agent.")
    });
    assert_eq!(lab.heard("Why?"), 0);
    lab.press("review-close");
    assert!(lab.rt.find("review-dialog").is_none());
}

#[test]
#[ignore = "requires the stand-in agents"]
fn an_agent_that_cannot_run_here_says_why_and_offers_one_that_can() {
    let mut lab = Lab::new();
    std::fs::remove_file(lab.folder.path().join("codex")).unwrap();
    lab.choose("codex");
    lab.until("reason", |l| {
        l.has("Codex 1.0.0 can’t run in the Workspace yet")
            && l.has("Catalyst couldn’t verify support for Codex App Server.")
    });
    lab.write("work on it");
    lab.press("draft-send");
    assert!(lab.row().is_none());
    lab.press("explain-agent");
    assert!(lab.has("If you update or reinstall Codex, choose Check again."));
    lab.press("explain-done");
    lab.until("offer", |l| l.rt.find("use-claude-code").is_some());
    lab.press("use-claude-code");
    lab.until("other agent", |l| l.has("Starting lets Claude Code"));
    lab.press("explain-keep");
    assert!(lab.has("Catalyst keeps copies of changed files while the chat is open"));
    lab.press("explain-done");
    lab.press("draft-send");
    lab.ended("All tests pass.");
}

#[test]
#[ignore = "requires the stand-in agents"]
fn another_account_or_a_closed_profile_ends_what_was_open() {
    let mut lab = Lab::start("codex", "work on it");
    lab.ended("All tests pass.");
    lab.tell("email", "someone.else@example.invalid");
    lab.tell("generation", "g2");
    lab.rt.update(|s, _| conversation::connected::focused(s));
    lab.until("end", |l| l.row().is_none());
    assert!(lab.rt.find("turn-log").is_none());
    lab.all_gone();

    // Setup, removal or a restore began: nothing more is sent.
    let mut lab = Lab::start("codex", "echo first");
    lab.ended("You said: echo first");
    lab.rt.state.scope = crate::startup::Route::Restored;
    lab.step();
    lab.rt.update(|s, tx| {
        s.workspace.draft.text = TextEdit::new("echo second");
        conversation::send(s, tx);
    });
    std::thread::sleep(Duration::from_millis(300));
    lab.step();
    assert_eq!(lab.heard("echo second"), 0);
}

#[test]
#[ignore = "requires the stand-in agents"]
fn quitting_or_leaving_mid_way_leaves_no_agent_running() {
    for (agent, _) in &AGENTS[1..] {
        let mut lab = Lab::start(agent, "slow count");
        lab.until("stream", |l| l.has("2 "));
        lab.closer.take().unwrap().close();
        lab.all_gone();
    }
    // The page was left while the agent was still starting.
    let mut lab = Lab::new();
    lab.choose("codex");
    lab.write("work on it");
    lab.until("disclosure", |l| l.has("Starting lets"));
    lab.press("draft-send");
    lab.rt.update(|s, _| s.go(crate::Section::Decisions));
    lab.until("start", |l| l.log().contains("codex started"));
    let end = Instant::now() + Duration::from_secs(2);
    while Instant::now() < end {
        lab.step();
        std::thread::sleep(Duration::from_millis(20));
    }
    assert!(lab.row().is_none());
    assert_eq!(lab.heard("work on it"), 0);
    lab.all_gone();
}

/// The pane a chat fills, without the lists beside it.
fn pane(s: &Desktop, cx: &mut rune::Cx<Desktop>) -> El {
    let dark = s.dark.unwrap_or_else(|| cx.system_dark());
    let (p, k) = (Palette::new(dark), crate::theme::kit(dark));
    let mut layers = Vec::new();
    let projection = visible_projects(s);
    let view = new_chat::view(s, p, &k, &projection.rows, &mut layers);
    conversation::connected::dialogs(s, p, &k, &mut layers);
    rune_kit::root(
        col().w_full().h_full().fill(p.background).child(view),
        layers,
    )
}

/// Draws one sample state of a live chat, to lay beside the desktop app's.
#[test]
#[ignore = "draws one sample state"]
fn picture() {
    let file = std::env::var_os("RUNE_LIVE_SCENES").unwrap();
    let all: Value = serde_json::from_slice(&std::fs::read(file).unwrap()).unwrap();
    let scene = &all["scenes"][std::env::var("RUNE_CASE").unwrap()];
    let theme = std::env::var("RUNE_THEME").unwrap();
    let folder = tempfile::tempdir().unwrap();
    let mut s = Desktop::default();
    s.scope = crate::startup::Route::Ready;
    s.nav.go(crate::Section::Workspace);
    s.changes.script = Some(Default::default());
    let closer = live::attach_stand_ins(&mut s, folder.path());
    if scene["row"].is_object() {
        s.workspace.live_chats.store.hold(&scene["row"]);
        if scene["record"].is_object() {
            s.docs.insert("session_detail", scene["record"].clone());
        }
        conversation::hold(&mut s, &scene["review"]);
        if scene["record"].is_object() {
            s.docs.insert("session_detail", scene["record"].clone());
        }
        s.loading = false;
    } else {
        let path = all["path"].as_str().unwrap().to_owned();
        let draft = &mut s.workspace.draft;
        draft.active = true;
        draft.agent = Some("codex");
        draft.pick_for_test(path);
        let support = scene["support"].as_array().unwrap();
        live::start::hold(&mut s, support, &scene["reply"]);
    }
    let args = [
        "--theme",
        &theme,
        "--snap",
        &std::env::var("RUNE_PNG").unwrap(),
        "--scale",
        "1",
        "--size",
        &std::env::var("RUNE_SIZE").unwrap(),
        "--settle",
    ]
    .map(str::to_owned);
    let mut spec = rune::AppSpec {
        ..rune::AppSpec::new("Catalyst", (900., 1000.), Desktop::default, pane)
    };
    crate::theme::configure_fonts(&mut spec);
    rune::App::new(spec)
        .font_smoothing(crate::font_smoothing())
        .args(args)
        .init(move || s)
        .try_run()
        .unwrap();
    closer.close();
}
