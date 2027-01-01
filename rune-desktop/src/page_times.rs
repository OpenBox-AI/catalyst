//! How long each section takes to read, on a seeded profile: through the real
//! workers and the real command-line tool, into a window that is drawn.
use crate::{Desktop, Section, data, navigation, reader, runtime, startup::Route, view};
use rune::{Env, Runtime};
use std::{
    sync::{Arc, atomic::AtomicBool, mpsc},
    time::{Duration, Instant},
};

#[test]
#[ignore = "needs a seeded profile as HOME and the command-line tool beside this program"]
fn page_times() {
    println!("probe {:?}", runtime::probe(&AtomicBool::new(false)));
    for section in navigation::ALL {
        reads_alone(section);
    }
    let (s, changes) = window();
    let mut rt = Runtime::new(s, view, (1200., 900.), Env::new(false, 1.));
    let sections = navigation::ALL.into_iter().cycle();
    for (turn, section) in sections.take(navigation::ALL.len() * 2).enumerate() {
        let began = Instant::now();
        rt.update(|s, _| {
            if s.nav.current() == section {
                s.refresh()
            } else {
                s.go(section)
            }
        });
        let mut first = None;
        loop {
            let s = &rt.state;
            if first.is_none() && s.error.is_none() && data::shows(section, &s.filters, &s.docs) {
                first = Some(began.elapsed().as_millis());
            }
            if !s.loading {
                break;
            }
            let change = changes.recv_timeout(Duration::from_secs(60)).unwrap();
            rt.update(|s, _| change(s));
            rt.frame(1. / 60.);
        }
        println!(
            "TIME round {} {section:?} first {} ms, complete {} ms: {}",
            1 + turn / navigation::ALL.len(),
            first.map_or("-".into(), |ms| ms.to_string()),
            began.elapsed().as_millis(),
            rt.state
                .error
                .clone()
                .unwrap_or_else(|| format!("{} documents", rt.state.docs.len()))
        );
        if section == Section::Workspace {
            open_chat(&mut rt, &changes);
        }
    }
}

/// A window with the workers of the real app, as a guest of a set up profile.
fn window() -> (Desktop, Changes) {
    let (sender, changes) = mpsc::channel();
    let post: reader::Post = Arc::new(move |change| drop(sender.send(change)));
    let index = Arc::new(reader::Index::default());
    let (reader, _) = reader::Reader::start(post.clone(), index.clone());
    let (background, _) = reader::Background::start(post, index);
    let mut s = Desktop::default();
    s.reader = Some(reader);
    s.background = background;
    s.scope = Route::Ready;
    s.guest = true;
    s.filters.period = 1;
    (s, changes)
}

/// How long the first page of a window takes that opens on one section.
#[test]
#[ignore = "needs the same as the test above"]
fn a_first_open() {
    let name = std::env::var("RUNE_SECTION").unwrap();
    let mut all = navigation::ALL.into_iter();
    let section = all.find(|section| section.label() == name).unwrap();
    runtime::probe(&AtomicBool::new(false)).unwrap();
    let (mut s, changes) = window();
    let began = Instant::now();
    s.nav.go(section);
    s.refresh();
    let (mut first, mut older) = (None, false);
    while s.loading {
        changes.recv_timeout(Duration::from_secs(90)).unwrap()(&mut s);
        if first.is_none() && data::shows(section, &s.filters, &s.docs) {
            first = Some(began.elapsed().as_millis());
            older = crate::workspace::updating_list(&s);
        }
    }
    let complete = began.elapsed().as_millis();
    let error = s.error.clone().unwrap_or_default();
    println!(
        "FIRST {name} first {first:?} ms (older list: {older}), complete {complete} ms {error}"
    );
}

/// Which programs a minute on the Workspace starts while nothing happens.
#[test]
#[ignore = "takes a minute, and needs the same as the test above"]
fn an_idle_minute() {
    let (s, changes) = window();
    runtime::probe(&AtomicBool::new(false)).unwrap();
    let mut rt = Runtime::new(s, view, (1200., 900.), Env::new(false, 1.));
    rt.update(|s, _| s.go(Section::Workspace));
    while rt.state.loading {
        let change = changes.recv_timeout(Duration::from_secs(60)).unwrap();
        rt.update(|s, _| change(s));
    }
    runtime::started::take();
    let began = Instant::now();
    while began.elapsed() < Duration::from_secs(60) {
        if let Ok(change) = changes.recv_timeout(Duration::from_millis(50)) {
            rt.update(|s, _| change(s));
        }
        rt.update(|s, tx| {
            crate::poll(s, began.elapsed().as_secs_f64(), tx);
        });
        assert!(!rt.state.loading);
    }
    let all = runtime::started::take();
    println!("IDLE {} programs in a minute", all.len());
    let mut counts = std::collections::BTreeMap::new();
    for words in all {
        *counts.entry(words).or_insert(0) += 1;
    }
    for (words, n) in counts {
        println!("IDLE {n:4} {words}");
    }
}

/// Draws one section with everything it read, without a window on screen.
#[test]
#[ignore = "draws one section of the seeded profile"]
fn a_picture() {
    let (mut s, changes) = window();
    runtime::probe(&AtomicBool::new(false)).unwrap();
    let name = std::env::var("RUNE_SECTION").unwrap();
    let mut all = navigation::ALL.into_iter();
    let section = all.find(|section| section.label() == name).unwrap();
    s.nav.go(section);
    s.refresh();
    // Or as it is while a list from before is shown.
    let older = std::env::var_os("RUNE_OLDER").is_some();
    while (s.loading || s.background.running) && !(older && crate::workspace::updating_list(&s)) {
        changes.recv_timeout(Duration::from_secs(60)).unwrap()(&mut s);
    }
    match std::env::var("RUNE_DO").as_deref() {
        Ok("more") => (0..2).for_each(|_| crate::workspace::load_more(&mut s)),
        Ok("view") => crate::workspace::choose(&mut s, "Workspace view", "chats"),
        Ok(what @ ("chat" | "older" | "read" | "details" | "find")) => {
            // The first chat of the list, or one named by its reference.
            let first = s.docs["sessions"]["sessions"][0]["session_ref"].as_str();
            let named = std::env::var("RUNE_CHAT").ok();
            s.filters.session = named.or(first.map(str::to_owned));
            if !matches!(what, "read" | "details" | "find") {
                s.workspace.open_timeline(None);
            }
            s.refresh();
            while s.loading {
                changes.recv_timeout(Duration::from_secs(60)).unwrap()(&mut s);
            }
            if what != "chat" {
                crate::workspace::load_older(&mut s);
            }
            if what == "details" {
                while s.loading {
                    changes.recv_timeout(Duration::from_secs(60)).unwrap()(&mut s);
                }
                let items = s.docs["timeline"]["items"].as_array().unwrap();
                let tool = items.iter().rfind(|item| item["kind"] == "tool").unwrap();
                let id = tool["activity_id"].as_str().unwrap().to_owned();
                crate::workspace::inspector::open(&mut s, &id);
            }
        }
        Ok("search") => {
            s.search = rune::TextEdit::new("task 12");
            s.filters.search = "task 12".into();
            crate::workspace::reset(&mut s)
        }
        _ => {}
    }
    while s.loading {
        changes.recv_timeout(Duration::from_secs(60)).unwrap()(&mut s);
    }
    // The picture is of what was read, so nothing is read for it again. An
    // action's details count as read only while there is a reader.
    // What was found needs one as well, and is found with a window's clock.
    if let Ok(words) = std::env::var("RUNE_FIND") {
        s = found(s, &changes, &words);
    } else if !crate::workspace::inspector::shown(&s) {
        s.reader = None;
    }
    let file = std::env::var("RUNE_PNG").unwrap();
    let theme = std::env::var("RUNE_THEME").unwrap_or("light".into());
    let args = ["--theme", &theme, "--snap", &file, "--scale", "2"];
    let args = args.into_iter().chain(["--size", "1200x860", "--settle"]);
    let mut spec = rune::AppSpec::new("Catalyst", (1200., 860.), Desktop::default, view);
    crate::theme::configure_fonts(&mut spec);
    rune::App::new(spec)
        .font_smoothing(crate::font_smoothing())
        .args(args.map(str::to_owned))
        .init(move || s)
        .try_run()
        .unwrap();
}

/// The same window with these words looked for in its chat, and how long that took.
fn found(s: Desktop, changes: &Changes, words: &str) -> Desktop {
    let mut rt = Runtime::new(s, view, (1200., 860.), Env::new(false, 1.));
    let began = Instant::now();
    rt.frame(0.);
    let poll = |rt: &mut Runtime<Desktop>| {
        while let Ok(change) = changes.try_recv() {
            rt.update(|s, _| change(s));
        }
        rt.update(|s, tx| {
            crate::poll(s, began.elapsed().as_secs_f64(), tx);
        });
        rt.frame(1. / 60.);
        std::thread::sleep(Duration::from_millis(4));
    };
    poll(&mut rt);
    let words = words.to_owned();
    rt.update(move |s, tx| crate::workspace::find_words(s, &words, tx));
    let asked = Instant::now();
    let (mut first, mut seen) = (None, (0, 0));
    while asked.elapsed() < Duration::from_secs(20) {
        poll(&mut rt);
        let (n, busy) = crate::workspace::finding(&rt.state);
        let loaded = rt.state.docs["timeline"]["items"]
            .as_array()
            .map_or(0, Vec::len);
        if (n, loaded) != seen {
            seen = (n, loaded);
            println!(
                "FIND at {} ms: {n} rows of {loaded} actions",
                asked.elapsed().as_millis()
            );
        }
        if n > 0 {
            first.get_or_insert(asked.elapsed().as_millis());
        }
        if !busy && asked.elapsed() > Duration::from_millis(300) {
            break;
        }
    }
    let (n, busy) = crate::workspace::finding(&rt.state);
    println!(
        "FIND {n} rows, first {first:?} ms, all {} ms (still busy: {busy})",
        asked.elapsed().as_millis()
    );
    // The rest of long messages comes in on its own.
    let waiting = |rt: &Runtime<Desktop>| {
        let all = rt.elements();
        let texts = all.iter().filter_map(|e| e.text.as_deref());
        let longest = texts.clone().map(str::len).max().unwrap_or_default();
        (texts.filter(|t| *t == "Loading the rest…").count(), longest)
    };
    let (before, asked) = (waiting(&rt), Instant::now());
    while waiting(&rt).0 > 0 && asked.elapsed() < Duration::from_secs(20) {
        poll(&mut rt);
    }
    println!(
        "REST {before:?} then {:?} after {} ms (waiting, longest text)",
        waiting(&rt),
        asked.elapsed().as_millis()
    );
    rt.settle_all();
    std::mem::take(&mut rt.state)
}

type Changes = mpsc::Receiver<Box<dyn FnOnce(&mut Desktop) + Send>>;

fn open_chat(rt: &mut Runtime<Desktop>, changes: &Changes) {
    let chat = rt.state.docs["sessions"]["sessions"][0]["session_ref"].as_str();
    let Some(chat) = chat.map(str::to_owned) else {
        return;
    };
    let began = Instant::now();
    rt.update(|s, _| {
        s.filters.session = Some(chat);
        s.refresh()
    });
    let mut first = None;
    while rt.state.loading {
        let change = changes.recv_timeout(Duration::from_secs(60)).unwrap();
        rt.update(|s, _| change(s));
        if first.is_none() && rt.state.docs.contains_key("timeline") {
            first = Some(began.elapsed().as_millis());
        }
    }
    let complete = began.elapsed().as_millis();
    println!("TIME   an open chat first {first:?} ms, complete {complete} ms");
}

/// The same reads without this window's two looks at the profile. The
/// Catalyst app looks inside its own process, so this is what it waits for.
fn reads_alone(section: Section) {
    let f = data::Filters {
        period: 1,
        ..Default::default()
    };
    let page = data::Page {
        queries: data::queries(section, &f),
        rules: (section == Section::Rules).then(|| f.clone()),
        known: Default::default(),
        scope: Route::Ready,
    };
    let (cancel, old) = (AtomicBool::new(false), AtomicBool::new(false));
    let (began, mut first) = (Instant::now(), None);
    let mut docs = data::Documents::new();
    let result = data::load(page, &cancel, &old, &mut |mut more| {
        docs.append(&mut more);
        if first.is_none() && data::shows(section, &f, &docs) {
            first = Some(began.elapsed().as_millis());
        }
    });
    println!(
        "TIME   reads alone {section:?} first {first:?} ms, complete {} ms: {:?}",
        began.elapsed().as_millis(),
        result.map(|docs| docs.len())
    );
}

/// How long after a click something answers, across the whole window.
struct Clicks {
    rt: Runtime<Desktop>,
    changes: Changes,
}
impl Clicks {
    /// Runs `act` as one click and reads until the page is complete.
    fn click(&mut self, name: &str, act: impl FnOnce(&mut Desktop), shown: fn(&Desktop) -> bool) {
        runtime::started::take();
        let began = Instant::now();
        self.rt.update(|s, _| act(s));
        self.rt.frame(1. / 60.);
        let answered = began.elapsed().as_millis();
        let ready = |s: &Desktop| s.error.is_none() && shown(s);
        let mut first = ready(&self.rt.state).then_some(answered);
        let mut slowest = 0;
        while self.rt.state.loading || self.rt.state.background.running {
            let change = self.changes.recv_timeout(Duration::from_secs(90)).unwrap();
            let work = Instant::now();
            self.rt.update(|s, _| change(s));
            self.rt.frame(1. / 60.);
            slowest = slowest.max(work.elapsed().as_millis());
            if first.is_none() && ready(&self.rt.state) {
                first = Some(began.elapsed().as_millis());
            }
        }
        let mut started = runtime::started::take();
        started.retain(|words| !words.starts_with("rune-recovery"));
        if began.elapsed() > Duration::from_secs(2) {
            println!("      {}", started.join(" | "));
        }
        println!(
            "CLICK {name:34} answered {answered:5} ms, first {:>6} ms, complete {:6} ms, frame up to {slowest} ms, {} programs {}",
            first.map_or("-".into(), |ms| ms.to_string()),
            began.elapsed().as_millis(),
            started.len(),
            self.rt.state.error.clone().unwrap_or_default(),
        );
    }
}

/// Every page, tab, filter and page of the list, as a developer clicks
/// through them, twice.
#[test]
#[ignore = "needs a seeded profile as HOME and the command-line tools in it"]
fn every_click() {
    println!("probe {:?}", runtime::probe(&AtomicBool::new(false)));
    let (s, changes) = window();
    let rt = Runtime::new(s, view, (1200., 900.), Env::new(false, 1.));
    let mut c = Clicks { rt, changes };
    let page = |s: &Desktop| {
        data::shows(s.nav.current(), &s.filters, &s.docs)
            || s.nav.current() == Section::Costs && crate::costs::drawn(s)
    };
    let list = crate::workspace::lists_the_choice;
    let only = std::env::var("RUNE_ONLY").unwrap_or_default();
    c.rt.state.refresh();
    c.click("start", |_| {}, page);
    for round in 1..=2 {
        for section in navigation::ALL {
            if only.is_empty() || only == "pages" {
                let away = if section == Section::Overview {
                    Section::Costs
                } else {
                    Section::Overview
                };
                c.rt.update(|s, _| s.go(away));
                c.click("  (away)", |_| {}, page);
                c.click(
                    &format!("{round} page {}", section.label()),
                    |s| s.go(section),
                    page,
                );
                if section == Section::Settings {
                    for tab in [
                        "codex",
                        "muse",
                        "claude-code",
                        "safety",
                        "privacy",
                        "general",
                    ] {
                        let act = |s: &mut Desktop| crate::settings::request_tab(s, tab);
                        c.click(&format!("{round} settings {tab}"), act, page);
                    }
                }
                if section == Section::Decisions {
                    for resolved in [true, false] {
                        let act = |s: &mut Desktop| {
                            s.filters.resolved = resolved;
                            s.refresh()
                        };
                        c.click(&format!("{round} decisions resolved={resolved}"), act, page);
                    }
                }
                if section == Section::Activity {
                    for state in [Some("findings"), Some("rules"), None] {
                        let act = |s: &mut Desktop| {
                            s.filters.state = state.map(str::to_owned);
                            s.refresh()
                        };
                        c.click(&format!("{round} activity {state:?}"), act, page);
                    }
                }
            }
        }
        if !only.is_empty() && only != "workspace" {
            continue;
        }
        c.click("  workspace", |s| s.go(Section::Workspace), page);
        for view in ["all", "chats"] {
            let act = |s: &mut Desktop| crate::workspace::choose(s, "Workspace view", view);
            c.click(&format!("{round} view {view:?}"), act, list);
        }
        for state in [1, 2, 3, 0] {
            let act = |s: &mut Desktop| crate::workspace::choose_state(s, state);
            c.click(&format!("{round} state {state}"), act, list);
        }
        for agent in ["codex", ""] {
            let act = |s: &mut Desktop| crate::workspace::choose(s, "Filter by agent", agent);
            c.click(&format!("{round} agent {agent:?}"), act, list);
        }
        for more in 1..=2 {
            let act = crate::workspace::load_more;
            c.click(&format!("{round} load more {more}"), act, list);
        }
        for words in ["builder", ""] {
            let act = |s: &mut Desktop| {
                s.filters.search = words.to_owned();
                crate::workspace::reset(s)
            };
            c.click(&format!("{round} search {words:?}"), act, list);
        }
        let act = |s: &mut Desktop| crate::workspace::choose(s, "Workspace view", "all");
        c.click(&format!("{round} view all, again"), act, list);
        for more in 1..=2 {
            let act = crate::workspace::load_more;
            c.click(&format!("{round} view all, load more {more}"), act, list);
        }
        let act = |s: &mut Desktop| crate::workspace::choose(s, "Workspace view", "chats");
        c.click("  back", act, list);
    }
}

/// Processor time of the programs that ended, in seconds.
fn children() -> f64 {
    #[cfg(unix)]
    {
        let mut all = std::mem::MaybeUninit::<libc::rusage>::zeroed();
        // SAFETY: the call fills the whole structure it is given.
        let all = unsafe {
            libc::getrusage(libc::RUSAGE_CHILDREN, all.as_mut_ptr());
            all.assume_init()
        };
        let of = |t: libc::timeval| t.tv_sec as f64 + t.tv_usec as f64 / 1e6;
        of(all.ru_utime) + of(all.ru_stime)
    }
    #[cfg(not(unix))]
    0.
}

/// How long each command takes on its own.
#[test]
#[ignore = "needs the same as the test above"]
fn every_command() {
    let cancel = AtomicBool::new(false);
    runtime::probe(&cancel).unwrap();
    let mut seen = std::collections::BTreeSet::new();
    let f = |state: Option<&str>, resolved| data::Filters {
        period: 1,
        resolved,
        state: state.map(str::to_owned),
        ..Default::default()
    };
    let mut all = Vec::new();
    for section in navigation::ALL {
        all.extend(data::queries(section, &f(None, false)));
    }
    all.extend(data::queries(
        Section::Activity,
        &f(Some("findings"), false),
    ));
    all.extend(data::queries(Section::Activity, &f(Some("rules"), false)));
    all.push(data::request("usage", &["finops", "status"]));
    for view in ["all", "chats"] {
        all.push(data::request(
            "sessions",
            &["session", "list", "--workspace-view", view],
        ));
    }
    for q in all {
        if !seen.insert((q.args.join(" "), q.input.is_some())) {
            continue;
        }
        let cpu = children();
        let began = Instant::now();
        let answer = match q.input.as_deref() {
            Some(input) => runtime::read_query(&q.args, input, &cancel),
            None => runtime::read(&q.args, &cancel),
        };
        println!(
            "COMMAND {:6} ms, {:5.1} s of processor time {} {}",
            began.elapsed().as_millis(),
            children() - cpu,
            q.args.join(" "),
            answer.err().unwrap_or_default()
        );
    }
}

/// What a frame costs with hundreds of chats on the page, on made-up rows.
#[test]
#[ignore = "prints timings"]
fn frames_with_many_chats() {
    let row = |n: usize| {
        serde_json::json!({"session_ref":format!("ref-{n:03}"),"session_id":format!("chat-{n}"),
            "tool":(["claude-code","codex","muse"][n % 3]),"project_root":format!("/work/project-{}", n % 12),
            "goal":{"text":format!("Sample task {n}: tidy the report builder"),"status":"active"},
            "origin":"user","updated_at":"2026-12-27T00:00:00Z"})
    };
    let rows: Vec<_> = (0..420).map(row).collect();
    let list = serde_json::json!({"schema_version":1,"sessions":rows,
        "page":{"number":1,"pages":1,"size":420,"total":420,"as_of":"2026-12-27T00:00:00Z"}});
    let whole = serde_json::json!({"args":["session","list","--workspace-view","all","--all"],"input":null,"list":list});
    let (mut s, _changes) = window();
    s.go(Section::Workspace);
    let docs = [(data::lists::WHOLE, whole)];
    s.accept(s.generation, Ok(docs.into_iter().collect()));
    let mut rt = Runtime::new(s, view, (1200., 900.), Env::new(false, 1.));
    rt.frame(0.);
    for loaded in [10, 100, 300, 420] {
        while rt.state.filters.page.max(1) * 10 < loaded {
            rt.update(|s, _| crate::workspace::load_more(s));
        }
        rt.frame(0.);
        rt.settle_all();
        rt.frame(0.);
        let time = |rt: &mut Runtime<Desktop>, act: &dyn Fn(&mut Runtime<Desktop>, usize)| {
            let mut all: Vec<_> = (0..40)
                .map(|n| {
                    let began = Instant::now();
                    act(rt, n);
                    rt.frame(1. / 60.);
                    began.elapsed().as_micros()
                })
                .collect();
            all.sort_unstable();
            format!(
                "{:5.1} ms, worst {:5.1} ms",
                all[20] as f64 / 1000.,
                all[39] as f64 / 1000.
            )
        };
        if loaded == 420 && std::env::var_os("RUNE_LOOP").is_some() {
            let began = Instant::now();
            while began.elapsed() < Duration::from_secs(12) {
                rt.update(|_, _| {});
                rt.frame(1. / 60.);
            }
        }
        let change = time(&mut rt, &|rt, _| rt.update(|_, _| {}));
        let scroll = time(&mut rt, &|rt, n| {
            rt.wheel(120., 600., if n < 20 { 40. } else { -40. });
        });
        let menu = time(&mut rt, &|rt, _| {
            rt.update(|s, _| crate::workspace::toggle_menu(s, "Filter by agent"))
        });
        let projection = {
            let began = Instant::now();
            for _ in 0..20 {
                std::hint::black_box(crate::workspace::lists_the_choice(&rt.state));
            }
            began.elapsed().as_micros() as f64 / 20_000.
        };
        println!("FRAMES {loaded:3} chats: grouping them once {projection:.1} ms");
        let more = {
            let began = Instant::now();
            rt.update(|s, _| crate::workspace::load_more(s));
            rt.frame(1. / 60.);
            began.elapsed().as_millis()
        };
        println!(
            "FRAMES {loaded:3} chats: redraw {change}; scroll {scroll}; menu {menu}; load more {more} ms"
        );
    }
}

/// The installed program's own answers, beside those cut from its whole list.
#[test]
#[ignore = "needs the same as the test above"]
fn the_installed_cli_gives_the_same_lists() {
    let cancel = AtomicBool::new(false);
    runtime::probe(&cancel).unwrap();
    let ask = |q: &data::Query| match q.input.as_deref() {
        Some(input) => runtime::read_query(&q.args, input, &cancel)
            .unwrap()
            .remove(0),
        None => runtime::read(&q.args, &cancel).unwrap().remove(0),
    };
    let mut wholes = std::collections::HashMap::new();
    for (line, search) in [
        ("--state needs-you", None),
        ("--state on-track --page 7", None),
        ("--page 42", None),
        ("--workspace-view chats --page 3", None),
        ("--workspace-view unconfirmed --workspace-agent muse", None),
        (
            "--workspace-view all --workspace-agent codex --state on-track --page 2",
            None,
        ),
        ("--query-stdin --page 2", Some("project-03")),
        ("--query-stdin", Some("make sample-1200")),
    ] {
        let words: Vec<_> = ["session", "list"]
            .into_iter()
            .chain(line.split(' '))
            .collect();
        let mut q = data::request("sessions", &words);
        q.input = search.map(|words| serde_json::json!({"query":words}).to_string());
        q.flag("--as-of", "2026-12-27T00:00:00Z");
        let whole = data::lists::whole(&q).unwrap();
        let list = wholes
            .entry((whole.args.clone(), whole.input.clone()))
            .or_insert_with(|| ask(&whole));
        let (mut cut, mut own) = (data::lists::part(list, &q).unwrap(), ask(&q));
        // The age of the index is the only part that differs.
        for doc in [&mut cut, &mut own] {
            doc["index"].take();
        }
        assert_eq!(cut, own, "{line}");
        println!(
            "SAME {line} {search:?}: {} of {}",
            own["sessions"].as_array().unwrap().len(),
            own["page"]["total"]
        );
    }
}

/// What reading and drawing one chat costs as more of it is on screen.
#[test]
#[ignore = "needs the same as the test above"]
fn a_long_chat() {
    let cancel = AtomicBool::new(false);
    runtime::probe(&cancel).unwrap();
    let read = |words: &[&str]| {
        let args: Vec<_> = words.iter().map(|w| w.to_string()).collect();
        let began = Instant::now();
        let doc = runtime::read(&args, &cancel).unwrap().remove(0);
        (doc, began.elapsed().as_millis())
    };
    let (list, _) = read(&["session", "list", "--workspace-view", "all", "--all"]);
    let first = list["sessions"][0]["session_ref"].as_str().unwrap();
    let chat = std::env::var("RUNE_CHAT").unwrap_or(first.to_owned());
    let (doc, ms) = read(&["timeline", "--session-ref", &chat, "--from-end"]);
    println!(
        "CHAT newest page {ms} ms, {} actions of {}",
        doc["items"].as_array().unwrap().len(),
        doc["page"]["total"]
    );
    let (mut older, mut all, mut pages) = (doc.clone(), 0, 0);
    while let Some(cursor) = older["page"]["previous_cursor"].as_str().map(str::to_owned) {
        let snapshot = doc["snapshot"].as_str().unwrap().to_owned();
        let (next, ms) = read(&[
            "timeline",
            "--session-ref",
            &chat,
            "--snapshot",
            &snapshot,
            "--cursor",
            &cursor,
        ]);
        (older, all, pages) = (next, all + ms, pages + 1);
        if pages == 20 {
            break;
        }
    }
    println!("CHAT {pages} older pages {all} ms");
    if let Some(id) = doc["items"][0]["activity_id"].as_str() {
        let (_, ms) = read(&[
            "timeline",
            "--session-ref",
            &chat,
            "--snapshot",
            doc["snapshot"].as_str().unwrap(),
            "--activity-id",
            id,
        ]);
        println!("CHAT one action's details {ms} ms");
    }
    // The window's own way back to the start of the chat, page by page.
    let (mut s, changes) = window();
    s.guest = false;
    s.nav.go(Section::Workspace);
    s.filters.session = Some(chat.clone());
    s.workspace.open_timeline(None);
    let mut rt = Runtime::new(s, view, (1200., 900.), Env::new(false, 1.));
    let began = Instant::now();
    rt.update(|s, _| s.refresh());
    let mut opened = None;
    let count = |s: &Desktop| {
        let list = s.docs.get("timeline").map(|doc| &doc["items"]);
        list.and_then(|list| list.as_array()).map_or(0, Vec::len)
    };
    let (mut pages, mut last) = (0, 0);
    loop {
        while rt.state.loading {
            let change = changes.recv_timeout(Duration::from_secs(60)).unwrap();
            rt.update(|s, _| change(s));
        }
        opened.get_or_insert(began.elapsed().as_millis());
        let before = count(&rt.state);
        let stuck = pages > 0 && before == last;
        last = before;
        if !stuck {
            rt.update(|s, _| crate::workspace::load_older(s));
        }
        if !rt.state.loading {
            println!(
                "CHAT opened in {} ms; all {before} actions after {pages} more pages and {} ms, {}",
                opened.unwrap(),
                began.elapsed().as_millis(),
                rt.state.error.clone().unwrap_or_default()
            );
            break;
        }
        pages += 1;
    }
    for shown in ["log", "log, turns open", "conversation"] {
        if shown == "conversation" {
            rt.update(crate::workspace::back_from_session);
        }
        if shown == "log, turns open" {
            rt.frame(0.);
            rt.settle_all();
            let (x, y) = rt.find("expand-turns").unwrap_or_default();
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
        }
        let began = Instant::now();
        rt.frame(0.);
        rt.settle_all();
        rt.frame(0.);
        let drawn = began.elapsed().as_millis();
        let time = |rt: &mut Runtime<Desktop>, act: &dyn Fn(&mut Runtime<Desktop>, usize)| {
            let mut all: Vec<_> = (0..60)
                .map(|n| {
                    let began = Instant::now();
                    act(rt, n);
                    rt.frame(1. / 60.);
                    began.elapsed().as_micros() as f64 / 1000.
                })
                .collect();
            all.sort_by(f64::total_cmp);
            format!("{:.1} ms, worst {:.1} ms", all[30], all[59])
        };
        let redraw = time(&mut rt, &|rt, _| rt.update(|_, _| {}));
        let scroll = time(&mut rt, &|rt, n| {
            rt.wheel(700., 500., if n < 30 { -400. } else { 400. });
        });
        println!(
            "CHAT {} actions, {shown}; first drawn {drawn} ms; redraw {redraw}; scroll {scroll}; {} elements",
            count(&rt.state),
            rt.elements().len()
        );
    }
}
