//! The Timeline states captured from the browser, reached through the native
//! handlers. Each name matches a capture of parity/timeline.test.mjs.
use super::*;
use std::path::Path;

const RECORDED: &[&str] = &[
    "Newest",
    "Attention",
    "Blocked",
    "Failed",
    "Changes",
    "TechnicalEmpty",
    "Filters",
    "FilterEmpty",
    "Search",
    "Collapsed",
];
const OPENED: &[&str] = &["Run", "Story"];
const SIMULATED: &[&str] = &["SimNewest", "SimTop", "SimStory", "SimTechnicalStale"];
const NARROW: &str = "NarrowNewest";

type Page = Runtime<Desktop>;

fn settle(rt: &mut Page) {
    for _ in 0..3 {
        rt.frame(0.);
        rt.settle_all();
    }
    rt.frame(0.);
}
/// Lets scrolling run. Landing every track at once would send the log back to
/// its end, as reopening the window does.
fn glide(rt: &mut Page) {
    for _ in 0..45 {
        rt.frame(1. / 60.);
    }
}
fn press(rt: &mut Page, key: &str) {
    settle(rt);
    reveal(rt, key);
    settle(rt);
}
fn reveal(rt: &mut Page, key: &str) {
    rt.update(|_, tx| tx.scroll_into_view(key));
    glide(rt);
    let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    glide(rt);
}
fn shows(rt: &Page, text: &str) -> bool {
    rt.elements()
        .iter()
        .any(|e| !e.exiting && e.text.as_deref().is_some_and(|t| t.contains(text)))
}
/// The key of the element whose accessible name holds every part.
fn named(rt: &Page, parts: &[&str]) -> String {
    rt.elements()
        .into_iter()
        .filter(|e| !e.exiting)
        .find(|e| {
            e.label
                .as_deref()
                .is_some_and(|name| parts.iter().all(|part| name.contains(part)))
        })
        .and_then(|e| e.key)
        .unwrap_or_else(|| panic!("no element named {parts:?}"))
}

fn top(rt: &Page, key: &str) -> f32 {
    rt.presented(key)
        .unwrap_or_else(|| panic!("missing {key}"))
        .0[1]
}

/// How far the log is scrolled. It starts below 24 points of padding.
fn scrolled(rt: &Page, scroller: &str) -> f32 {
    (top(rt, scroller) + 24. - top(rt, "timeline-content")).max(0.)
}
/// The snapshot window starts afresh, so it has to be told where to scroll.
fn at(mut rt: Page, scroller: &'static str, offset: f32) -> Desktop {
    let mut state = std::mem::take(&mut rt.state);
    state.activity_offset = Some((scroller, offset));
    state
}
fn keep(mut rt: Page, scroller: &'static str) -> Desktop {
    settle(&mut rt);
    let offset = scrolled(&rt, scroller);
    at(rt, scroller, offset)
}

fn open(root: &Path, sim: bool, size: (f32, f32), dark: bool) -> Page {
    let mut state = if sim {
        fixtures::simulator(root)
    } else {
        fixtures::preservation(root)
    }
    .unwrap();
    state.go(Section::Workspace);
    let session = state.docs["sessions"]["sessions"][0]["session_ref"]
        .as_str()
        .unwrap()
        .to_owned();
    let mut rt = Runtime::new(state, view, size, Env::new(dark, 1.));
    if sim {
        press(&mut rt, &format!("chat-false-{session}"));
        press(&mut rt, "recorded-timeline");
        press(&mut rt, "open-full-timeline");
    } else {
        press(&mut rt, "nav-Activity");
        press(&mut rt, "check-0");
    }
    settle(&mut rt);
    assert_eq!(rt.state.filters.session.as_deref(), Some(session.as_str()));
    assert!(rt.presented("timeline-show").is_some());
    rt
}
fn scroller(rt: &Page) -> &'static str {
    let id = rt.state.filters.session.as_deref().unwrap();
    // Two datasets, each with one chat under test.
    Box::leak(format!("timeline-{id}").into_boxed_str())
}
fn type_search(rt: &mut Page, text: &str) {
    press(rt, "timeline-search");
    rt.ime(rune::Ime::Commit(text.into()));
    settle(rt);
    // Typing applies after a quarter of a second without another key.
    rt.frame(0.3);
    rt.update(|s, tx| {
        crate::poll(s, 10., tx);
    });
    settle(rt);
}

fn recorded(root: &Path, target: &str, dark: bool) -> Desktop {
    let mut rt = open(root, false, (960., 680.), dark);
    for &name in RECORDED {
        match name {
            "Newest" => {
                assert!(shows(&rt, "Catalyst stopped the turn"));
                assert!(shows(&rt, "Earlier conversation summarized"));
                assert!(shows(&rt, "other actions: "));
            }
            "Attention" | "Blocked" | "Failed" | "Changes" => {
                let i = ["Attention", "Blocked", "Failed", "Changes"]
                    .iter()
                    .position(|n| *n == name)
                    .unwrap()
                    + 1;
                press(&mut rt, &format!("timeline-show-{i}"));
                assert!(!shows(&rt, "other actions: "), "{name} must not fold");
                // The counts still describe the whole log.
                assert!(shows(&rt, "59"));
            }
            "TechnicalEmpty" => {
                press(&mut rt, "checks-log");
                assert!(shows(&rt, "Nothing recorded here."));
                assert!(rt.presented("timeline-search").is_none());
            }
            "Filters" => {
                press(&mut rt, "checks-timeline");
                press(&mut rt, "timeline-filters");
                assert!(rt.presented("timeline-filters-panel").is_some());
            }
            "FilterEmpty" => {
                press(&mut rt, "Kind-trigger");
                let [x, y, w, h] = rt
                    .elements()
                    .into_iter()
                    .find(|e| !e.exiting && e.text.as_deref() == Some("Goal"))
                    .expect("the Kind list must offer Goal")
                    .rect;
                rt.pointer_down(x + w / 2., y + h / 2.);
                rt.pointer_up(x + w / 2., y + h / 2.);
                settle(&mut rt);
                assert!(shows(&rt, "Goal"));
                press(&mut rt, "done-timeline-filters");
                assert!(shows(&rt, "No activities match these filters."));
            }
            "Search" => {
                press(&mut rt, "clear-timeline-search");
                assert!(shows(&rt, "Catalyst stopped the turn"));
                type_search(&mut rt, "read");
                assert!(!shows(&rt, "No activities match this search."));
            }
            "Collapsed" => {
                rt.update(|s, _| s.workspace.reset_timeline());
                rt.update(|s, _| s.refresh());
                settle(&mut rt);
                reveal(&mut rt, "collapse-turns");
                assert!(!shows(&rt, "other actions: "));
                let key = scroller(&rt);
                return at(rt, key, 0.);
            }
            _ => unreachable!(),
        }
        assert!(rt.state.reader.is_none() && rt.state.error.is_none());
        if name == target {
            let key = scroller(&rt);
            return if rt.presented("timeline-content").is_some() {
                keep(rt, key)
            } else {
                rt.state
            };
        }
    }
    panic!("unknown scene {target}")
}

fn opened(root: &Path, target: &str, dark: bool) -> Desktop {
    let mut rt = open(root, false, (960., 680.), dark);
    let key = scroller(&rt);
    let run = named(
        &rt,
        &["11:22 PM 6 other actions: other work, running commands, editing"],
    );
    press(&mut rt, &run);
    assert!(shows(&rt, "Updated its task list"));
    rt.update(|_, tx| tx.scroll_to_bottom_instant(key));
    settle(&mut rt);
    if target == "Story" {
        let row = named(&rt, &["11:22 PM Failed", "browser_batch"]);
        press(&mut rt, &row);
        assert!(shows(&rt, "The command ran and returned an error."));
        return centred(rt, key, &row.replace("activity-", "story-"));
    }
    keep(rt, key)
}
/// Matches scrollIntoView({ block: 'center' }).
fn centred(mut rt: Page, scroller: &'static str, key: &str) -> Desktop {
    settle(&mut rt);
    let [_, view, _, height] = rt.presented(scroller).unwrap().0;
    let [_, y, _, h] = rt
        .elements()
        .into_iter()
        .find(|e| e.key.as_deref() == Some(key))
        .unwrap_or_else(|| panic!("missing {key}"))
        .rect;
    let offset = y + h / 2. - (view + height / 2.) + scrolled(&rt, scroller);
    at(rt, scroller, offset.max(0.))
}

fn simulated(root: &Path, target: &str, dark: bool) -> Desktop {
    let mut rt = open(root, true, (960., 680.), dark);
    let key = scroller(&rt);
    match target {
        "SimNewest" => assert!(shows(&rt, "Catalyst couldn’t review 1 flagged change")),
        "SimTop" => {
            assert!(shows(&rt, "Start of session"));
            assert!(shows(&rt, "Who decided:"));
            return at(rt, key, 0.);
        }
        "SimStory" => {
            let row = named(&rt, &["Blocked", "Safety check", ".env"]);
            press(&mut rt, &row);
            let story = row.replace("activity-", "story-");
            assert!(shows(&rt, "Catalyst's built-in safety checks."));
            assert!(rt.find(&format!("{story}-wrong-0")).is_some() || shows(&rt, "This is wrong"));
            return centred(rt, key, &story);
        }
        "SimTechnicalStale" => {
            press(&mut rt, "checks-log");
            assert!(shows(&rt, "This may be out of date."));
            return std::mem::take(&mut rt.state);
        }
        _ => panic!("unknown scene {target}"),
    }
    keep(rt, key)
}

pub(crate) fn render(root: &Path, case: &str, dark: bool) -> Desktop {
    let name = case
        .split('-')
        .next()
        .unwrap()
        .strip_prefix("Timeline")
        .unwrap();
    if name == NARROW {
        let rt = open(root, true, (760., 600.), dark);
        let key = scroller(&rt);
        keep(rt, key)
    } else if SIMULATED.contains(&name) {
        simulated(root, name, dark)
    } else if OPENED.contains(&name) {
        opened(root, name, dark)
    } else {
        recorded(root, name, dark)
    }
}

#[test]
#[ignore = "requires exported browser timeline recordings"]
fn timeline_reference_journeys() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    // The last recorded scene passes through every one before it.
    for name in RECORDED
        .last()
        .into_iter()
        .chain(OPENED.last())
        .chain(SIMULATED)
        .chain(&[NARROW])
    {
        eprintln!("Timeline{name}");
        let state = render(&root, &format!("Timeline{name}"), false);
        assert!(state.preview.is_some());
    }
}

#[test]
#[ignore = "requires exported browser timeline recordings"]
fn a_row_answers_and_opens_its_full_detail_in_place() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut rt = open(&root, true, (960., 680.), false);
    let row = named(&rt, &["Blocked", "Safety check", ".env"]);
    press(&mut rt, &row);
    let story = row.replace("activity-", "story-");
    let wrong = format!("{story}-wrong-0");
    reveal(&mut rt, &wrong);
    press(&mut rt, "evidence-submit");
    press(&mut rt, "evidence-done");
    assert!(rt.find(&format!("{story}-marked-0")).is_some());
    // Closing and opening the row again keeps the answer.
    reveal(&mut rt, &row);
    reveal(&mut rt, &row);
    assert!(rt.find(&format!("{story}-marked-0")).is_some());
    reveal(&mut rt, &row.replace("activity-", "detail-"));
    assert!(rt.presented("activity-detail-dialog").is_some());
    assert!(rt.find("evidence-marked-0").is_some());
    rt.key(KeyEvent {
        key: Key::Escape,
        mods: Default::default(),
    });
    settle(&mut rt);
    assert!(rt.find("activity-detail-dialog").is_none());
    reveal(&mut rt, &row.replace("activity-", "safety-"));
    assert_eq!(rt.state.nav.current(), Section::Settings);
    assert_eq!(rt.state.settings_tab, "safety");
}

#[test]
#[ignore = "requires exported browser timeline recordings"]
fn the_log_opens_at_its_newest_turn_and_a_reader_keeps_their_place() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut rt = open(&root, false, (960., 680.), false);
    let key = scroller(&rt);
    let end = scrolled(&rt, key);
    assert!(end > 200., "expected a scrollable log, got {end}");
    rt.wheel(600., 400., 150.);
    glide(&mut rt);
    let read = scrolled(&rt, key);
    assert!((read - (end - 150.)).abs() < 1., "{end} {read}");
    // Opening a row leaves the row itself where it was.
    let row = named(&rt, &["11:21 PM Warned"]);
    let before = top(&rt, &row);
    let (x, y) = rt.find(&row).unwrap();
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    glide(&mut rt);
    assert!(rt.find(&row.replace("activity-", "story-")).is_some());
    assert!((top(&rt, &row) - before).abs() < 1.);
}

#[test]
#[ignore = "requires exported browser timeline recordings"]
fn arrow_keys_choose_the_next_segment_and_wrap() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut rt = open(&root, false, (960., 680.), false);
    rt.update(|_, tx| tx.focus("timeline-show-0", true));
    settle(&mut rt);
    for (key, expected) in [
        (Key::Left, "timeline-show-4"),
        (Key::Right, "timeline-show-0"),
        (Key::Right, "timeline-show-1"),
    ] {
        rt.key(KeyEvent {
            key,
            mods: Default::default(),
        });
        settle(&mut rt);
        assert_eq!(rt.presented_focus_key(), Some(expected));
    }
    assert!(!shows(&rt, "other actions: "));
}
