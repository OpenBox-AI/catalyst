//! Costs in the states the browser journeys capture, from the same recordings.
use super::*;
use std::path::Path;

const SCENES: &[&str] = &[
    "Week",
    "Today",
    "Month",
    "ByAgent",
    "ByType",
    "ByModel",
    "CustomRange",
    "Tasks",
    "Filters",
    "Filtered",
    "SearchEmpty",
    "TaskMenu",
    "Rename",
    "Receipt",
    "ReceiptEnd",
    "Empty",
    "Error",
    "Narrow",
];
const PAGE: &str = "cost-page";

fn settle(rt: &mut Runtime<Desktop>) {
    rt.frame(0.);
    rt.settle_all();
    rt.frame(0.);
}
fn tap(rt: &mut Runtime<Desktop>, key: &str) {
    rt.update(|_, tx| tx.scroll_into_view(key));
    settle(rt);
    let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    settle(rt);
}
fn rect(rt: &Runtime<Desktop>, key: &str) -> [f32; 4] {
    rt.presented(key)
        .unwrap_or_else(|| panic!("missing {key}"))
        .0
}
/// Waits out a typing pause.
fn pause(rt: &mut Runtime<Desktop>, seconds: f32) {
    let mut left = seconds;
    while left > 0. {
        rt.frame(0.05);
        left -= 0.05;
        rt.update(|s, tx| {
            crate::poll(s, 0., tx);
        });
    }
    settle(rt);
}
fn first(s: &Desktop) -> String {
    s.docs["items"]["data"]["items"][0]["id"]
        .as_str()
        .unwrap()
        .to_owned()
}
fn open(
    root: &Path,
    dark: bool,
    size: (f32, f32),
    change: impl FnOnce(&mut Desktop),
) -> Runtime<Desktop> {
    let mut s = crate::fixtures::simulator(root).unwrap();
    s.go(Section::Costs);
    s.filters.period = 1;
    change(&mut s);
    s.refresh();
    assert!(s.reader.is_none() && s.error.is_none(), "{:?}", s.error);
    let mut rt = Runtime::new(s, view, size, Env::new(dark, 1.));
    settle(&mut rt);
    rt
}

pub(super) fn render(root: &Path, case: &str, dark: bool) -> Desktop {
    let name = case
        .split('-')
        .next()
        .unwrap()
        .strip_prefix("Costs")
        .unwrap();
    let wide = (960., 680.);
    let week = |_: &mut Desktop| {};
    let mut offset = None;
    let mut rt = match name {
        "Empty" | "Error" => {
            let mut s = crate::fixtures::open(root).unwrap();
            s.go(Section::Costs);
            s.filters.period = 1;
            s.refresh();
            if name == "Error" {
                let bytes = std::fs::read(root.join("cost-error.json")).unwrap();
                let doc: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
                s.docs.clear();
                crate::costs::leave(&mut s);
                s.error = Some(doc["failure"]["code"].as_str().unwrap().to_owned());
            }
            return s;
        }
        "Week" => open(root, dark, wide, week),
        "Narrow" => open(root, dark, (760., 600.), week),
        "Today" => open(root, dark, wide, |s| s.filters.period = 0),
        "Month" => open(root, dark, wide, |s| s.filters.period = 2),
        "ByAgent" => open(root, dark, wide, |s| {
            s.filters.cost_group = "provider".into()
        }),
        "ByType" => open(root, dark, wide, |s| {
            s.filters.cost_group = "work_type".into()
        }),
        "ByModel" => open(root, dark, wide, |s| s.filters.cost_group = "model".into()),
        "Filtered" => open(root, dark, wide, |s| {
            s.filters.provider = Some("codex".into())
        }),
        "CustomRange" => {
            let mut rt = open(root, dark, wide, |s| s.filters.cost_group = "model".into());
            rt.update(|s, _| crate::costs::open_range(s, "2026-12-18", "2026-12-24"));
            settle(&mut rt);
            assert!(rt.presented("cost-range").is_some());
            rt
        }
        "Tasks" | "Filters" => {
            let mut rt = open(root, dark, wide, week);
            offset = Some(rect(&rt, "cost-tasks")[1] - rect(&rt, PAGE)[1]);
            if name == "Filters" {
                tap(&mut rt, "cost-filters");
                assert!(rt.presented("cost-filters-panel").is_some());
            }
            rt
        }
        "SearchEmpty" => {
            let mut rt = open(root, dark, wide, |s| {
                s.filters.provider = Some("muse".into())
            });
            tap(&mut rt, "cost-search");
            rt.ime(rune::Ime::Commit("zzz".into()));
            settle(&mut rt);
            assert_eq!(rt.state.filters.search, "", "a search waits for a pause");
            pause(&mut rt, 0.4);
            assert_eq!(rt.state.filters.search, "zzz");
            assert!(rt.presented("cost-no-matches").is_some());
            rt
        }
        "TaskMenu" | "Rename" => {
            let mut rt = open(root, dark, wide, week);
            let id = first(&rt.state);
            tap(&mut rt, &format!("actions-{id}-trigger"));
            if name == "Rename" {
                tap(&mut rt, "task-rename");
                assert!(rt.presented("rename-task").is_some());
            }
            rt
        }
        "Receipt" | "ReceiptEnd" => {
            let mut rt = open(root, dark, wide, week);
            let id = first(&rt.state);
            tap(&mut rt, &format!("details-{id}"));
            rt.update(|_, tx| tx.scroll_to_instant(PAGE, 0., 0.));
            settle(&mut rt);
            let page = rect(&rt, PAGE);
            let panel = rect(&rt, "cost-receipt");
            offset = Some(if name == "Receipt" {
                panel[1] - page[1]
            } else {
                panel[1] + panel[3] - page[1] - page[3]
            });
            rt
        }
        _ => panic!("unknown Costs scene {name}"),
    };
    assert!(rt.state.reader.is_none() && rt.state.error.is_none());
    rt.state.activity_offset = offset.map(|y| (PAGE, y.max(0.)));
    std::mem::take(&mut rt.state)
}

#[test]
#[ignore = "requires exported browser cost recordings"]
fn cost_reference_journeys() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    for name in SCENES {
        for dark in [false, true] {
            eprintln!("Costs{name} dark={dark}");
            let state = render(&root, &format!("Costs{name}"), dark);
            assert!(state.preview.is_some());
        }
    }
}

#[test]
#[ignore = "requires exported browser cost recordings"]
fn a_task_panel_changes_its_status_and_name_and_closes() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut rt = open(&root, false, (960., 680.), |_| {});
    let id = first(&rt.state);
    tap(&mut rt, &format!("open-task-{id}"));
    assert!(rt.presented("cost-receipt").is_some());
    tap(&mut rt, &format!("status-{id}-trigger"));
    tap(&mut rt, "task-completed");
    assert_eq!(
        rt.state.docs["items"]["data"]["items"][0]["status"],
        "completed"
    );
    assert_eq!(
        rt.state.docs["receipt"]["data"]["item"]["status"],
        "completed"
    );
    // The panel and the row each have a menu. Opening one leaves the other shut.
    tap(&mut rt, &format!("panel-actions-{id}-trigger"));
    tap(&mut rt, "task-reopened");
    assert_eq!(
        rt.state.docs["items"]["data"]["items"][0]["status"],
        "reopened"
    );
    tap(&mut rt, &format!("panel-actions-{id}-trigger"));
    tap(&mut rt, "task-rename");
    assert!(rt.presented("rename-task").is_some());
    rt.key(rune::KeyEvent {
        key: rune::Key::Escape,
        mods: Default::default(),
    });
    settle(&mut rt);
    assert!(
        rt.presented("rename-task").is_some(),
        "only its buttons close it"
    );
    tap(&mut rt, "rename-cancel");
    assert!(rt.presented("rename-task").is_none());
    tap(&mut rt, "close-receipt");
    assert!(rt.presented("cost-receipt").is_none());
}

#[test]
#[ignore = "requires exported browser cost recordings"]
fn clearing_the_search_brings_every_task_back() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let state = render(&root, "CostsSearchEmpty", false);
    let mut rt = Runtime::new(state, view, (960., 680.), Env::new(false, 1.));
    settle(&mut rt);
    tap(&mut rt, "clear-search");
    assert!(rt.state.search.text.is_empty());
    pause(&mut rt, 0.4);
    assert_eq!(rt.state.filters.search, "");
    assert!(rt.presented("cost-no-matches").is_none());
    assert!(rt.presented("clear-search").is_none());
}

#[test]
#[ignore = "requires exported browser cost recordings"]
fn a_task_opens_its_chat_or_that_chats_timeline() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    for (key, timeline) in [("receipt-chat", false), ("receipt-timeline", true)] {
        let mut rt = open(&root, false, (960., 680.), |_| {});
        let id = first(&rt.state);
        tap(&mut rt, &format!("details-{id}"));
        tap(&mut rt, key);
        assert_eq!(rt.state.nav.current(), Section::Workspace);
        assert!(rt.state.filters.session.is_some());
        assert_eq!(rt.find("timeline-view").is_some(), timeline, "{key}");
    }
}
