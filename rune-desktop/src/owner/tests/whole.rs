//! From the first page to removal through the real host. The app's program is
//! this test, its CLI is the owner crate's stand-in, and both live in a home
//! that is thrown away. No step here needs an administrator.
use super::super::*;
use crate::{Section, runtime::guest, view};
use rune::{Env, Runtime};
use std::{
    fs,
    os::unix::fs::PermissionsExt,
    path::PathBuf,
    sync::mpsc::{Receiver, channel},
    time::{Duration, Instant},
};

struct App {
    rt: Runtime<Desktop>,
    work: Receiver<native::Work>,
    began: Instant,
}
impl App {
    fn open() -> (Self, native::Closer) {
        let (send, work) = channel();
        let send = std::sync::Mutex::new(send);
        let deliver = move |work| drop(send.lock().unwrap().send(work));
        let hosting = Hosting::with(Arc::new(deliver), true);
        let closer = hosting.closer();
        let mut s = Desktop::default();
        prepare(&mut s, hosting);
        assert!(connect(&mut s), "this app may set this computer up");
        open(&mut s);
        let rt = Runtime::new(s, view, (1000., 1800.), Env::new(false, 1.));
        let began = Instant::now();
        (Self { rt, work, began }, closer)
    }
    fn step(&mut self) {
        while let Ok(work) = self.work.try_recv() {
            self.rt.update(move |s, tx| work(s, tx));
        }
        let now = self.began.elapsed().as_secs_f64();
        self.rt.update(move |s, tx| {
            crate::poll(s, now, tx);
        });
        self.rt.frame(1. / 60.);
        self.rt.settle_all();
        self.rt.frame(0.);
    }
    fn words(&self) -> String {
        let all = self.rt.elements();
        let all = all.iter().filter(|e| !e.exiting);
        all.filter_map(|e| e.text.clone())
            .collect::<Vec<_>>()
            .join("\n")
    }
    fn until(&mut self, words: &str) {
        let end = Instant::now() + Duration::from_secs(30);
        loop {
            self.step();
            if self.words().contains(words) {
                return;
            }
            assert!(Instant::now() < end, "no {words:?}:\n{}", self.words());
            std::thread::sleep(Duration::from_millis(20));
        }
    }
    fn click(&mut self, key: &str) {
        self.step();
        let place = self.rt.find(key);
        let (x, y) = place.unwrap_or_else(|| panic!("missing {key}:\n{}", self.words()));
        self.rt.pointer_down(x, y);
        self.rt.pointer_up(x, y);
        self.step();
    }
}

fn home() -> PathBuf {
    let home = PathBuf::from(std::env::var_os("HOME").unwrap());
    assert!(home.join("only-for-tests").is_file(), "never a real home");
    home
}

#[test]
#[ignore = "started by the test below with its own home"]
fn owner_process() {
    let installed = home().join(".local/bin/openbox");
    let receipt = home().join("state/setup-complete.json");
    let (mut app, closer) = App::open();
    app.until("Choose your agents");
    assert!(!installed.exists(), "looking installs nothing");
    // The stand-in has every agent signed in. One of them is left out.
    app.click("agent-codex");
    app.click("setup-next");
    app.until("Allow background checks?");
    assert!(!installed.exists() && !home().join("state/owner.json").exists());
    app.click("setup-continue");
    app.until("Catalyst is activated");
    assert!(installed.is_file() && receipt.is_file());
    assert!(guest::owns(), "the installed helper is this app's own");
    app.click("setup-overview");
    app.rt.update(|s, _| {
        assert!(s.scope == Route::Ready && !s.guest);
        s.go(Section::Settings);
        // No reader runs here, so the page gets what it cannot do without.
        s.docs.insert("status", super::status());
        s.docs.insert("config", serde_json::json!({"values":[]}));
        s.docs.insert("safety", serde_json::json!({}));
        s.loading = false;
    });
    app.until("Pause Catalyst");
    // The services are looked at once before they can be paused.
    let end = Instant::now() + Duration::from_secs(20);
    while app.rt.state.owner.lifecycle["phase"] != "active" {
        assert!(Instant::now() < end, "{}", app.rt.state.owner.lifecycle);
        app.step();
        std::thread::sleep(Duration::from_millis(20));
    }
    app.click("protection-change");
    app.until("Catalyst is paused");
    app.click("protection-change");
    app.until("Pause checks so your agents run without them.");

    app.click("uninstall");
    app.click("removal-continue");
    app.until("Catalyst has been removed");
    assert!(!receipt.exists());
    closer.close();
}

#[test]
fn setup_pause_and_removal_work_through_the_real_host() {
    let folder = tempfile::tempdir().unwrap();
    let home = folder.path().canonicalize().unwrap();
    let program = std::env::current_exe().unwrap();
    let cli = program.ancestors().nth(2).unwrap().join("examples/cli");
    if !cli.is_file() {
        // Its own package builds it: `cargo build -p rune-owner --examples`.
        assert!(
            std::env::var_os("CI").is_none(),
            "the stand-in CLI is not built"
        );
        eprintln!("skipped: the stand-in CLI is not built");
        return;
    }
    fs::write(home.join("only-for-tests"), "").unwrap();
    fs::create_dir_all(home.join("Contents/MacOS")).unwrap();
    let app = home.join("Contents/MacOS/window");
    fs::copy(&program, &app).unwrap();
    fs::copy(&cli, home.join("Contents/MacOS/openbox")).unwrap();
    fs::create_dir(home.join("Contents/Resources")).unwrap();
    let helper = home.join("Contents/Resources/openbox-confirm");
    fs::write(&helper, "#!/bin/sh\nexit 1\n").unwrap();
    fs::set_permissions(&helper, fs::Permissions::from_mode(0o755)).unwrap();
    let mut run = std::process::Command::new(app);
    run.args(["--ignored", "--exact", "--nocapture"]);
    run.arg("owner::tests::whole::owner_process").env_clear();
    run.envs([
        ("HOME", home.clone()),
        ("TMPDIR", home.clone()),
        ("RUNE_TEST_STATE", home.join("state")),
        ("PATH", PathBuf::from("/usr/bin:/bin")),
    ]);
    let output = run.output().unwrap();
    let said = String::from_utf8_lossy(&output.stdout);
    let wrong = String::from_utf8_lossy(&output.stderr);
    let log = fs::read_to_string(home.join("log")).unwrap_or_default();
    assert!(output.status.success(), "{said}\n{wrong}\n{log}");
    assert!(said.contains("1 passed"), "{said}");
    assert!(!log.contains("--provider codex --standalone"), "{log}");
    for step in [
        "step init --provider claude-code --standalone",
        "protection-lifecycle pause",
        "protection-lifecycle resume",
        " uninstall --json --purge-home",
    ] {
        assert!(log.contains(step), "no {step}:\n{log}");
    }
}
