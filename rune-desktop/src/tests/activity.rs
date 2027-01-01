use super::*;
use std::path::Path;

const SIM: &[&str] = &[
    "Initial",
    "Week",
    "Claude",
    "Codex",
    "Muse",
    "Findings",
    "Finding",
    "Technical",
    "FalseAlarm",
    "RealProblem",
    "Useful",
    "Ready",
    "Submitted",
    "Allowed",
    "Seen",
    "Details",
    "Rules",
    "WrongError",
    "Month",
    "Quality",
    "Changes",
    "Overview",
    "OverviewFinding",
];
const FIXTURE: &[&str] = &[
    "Goals",
    "GoalsNext",
    "GoalsLast",
    "Findings",
    "RuleBlock",
    "FindingsNext",
    "Reported",
    "Rules",
    "RulesNext",
];

fn settle(rt: &mut Runtime<Desktop>) {
    rt.frame(0.);
    rt.settle_all();
    rt.frame(0.);
}

fn press(rt: &mut Runtime<Desktop>, x: f32, y: f32) {
    assert!(
        (0.0..960.0).contains(&x) && (0.0..680.0).contains(&y),
        "offscreen control at {x},{y}"
    );
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    settle(rt);
}

fn click(rt: &mut Runtime<Desktop>, key: &str) {
    rt.update(|_, tx| tx.scroll_into_view(key));
    settle(rt);
    let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
    press(rt, x, y);
}

// Both segmented controls use segment0, segment1, etc. Locate the labelled radio instead.
fn select(rt: &mut Runtime<Desktop>, name: &str) {
    let [x, y, w, h] = rt
        .elements()
        .into_iter()
        .find(|e| !e.exiting && e.role == "radio" && e.label.as_deref() == Some(name))
        .unwrap_or_else(|| panic!("missing radio {name}"))
        .rect;
    press(rt, x + w / 2., y + h / 2.);
}

fn finding(rt: &mut Runtime<Desktop>, section: &str, index: usize) {
    let entry = &rt.state.docs["today"][section][index];
    let id = entry["finding_id"].as_str().unwrap().to_owned();
    let stamp = entry["ts"].as_str().unwrap();
    let key = format!("finding-view-{id}-{stamp}");
    click(rt, &key);
    assert_eq!(rt.state.finding.as_ref().unwrap()["finding_id"], id);
}

fn simulated(rt: &mut Runtime<Desktop>, name: &str) {
    match name {
        "Initial" => assert!(rt.find("check-0").is_some()),
        "Week" => {
            select(rt, "Last 7 days");
            assert!(rt.state.filters.week);
        }
        "Claude" | "Codex" | "Muse" => {
            let (label, provider, count) = match name {
                "Claude" => ("Claude Code", "claude-code", 3),
                "Codex" => ("Codex", "codex", 3),
                _ => ("Muse Code", "muse", 0),
            };
            select(rt, label);
            assert_eq!(rt.state.filters.provider.as_deref(), Some(provider));
            assert_eq!(
                rt.state.docs["activity"]["groups"]
                    .as_array()
                    .unwrap()
                    .len(),
                count
            );
        }
        "Findings" => click(rt, "history-tab-1"),
        "Finding" => finding(rt, "blocked", 0),
        "Technical" => {
            click(rt, "trigger");
            assert!(rt.state.technical_details);
        }
        "FalseAlarm" => {
            click(rt, "trigger");
            assert!(!rt.state.technical_details);
            click(rt, "report-false-alarm");
        }
        "RealProblem" => click(rt, "report-real-attack"),
        "Useful" => click(rt, "report-useful-block"),
        "Ready" => {
            click(rt, "finding-reason");
            rt.ime(rune::Ime::Commit(
                "This kept the settings file private.".into(),
            ));
            settle(rt);
        }
        "Submitted" => {
            click(rt, "finding-save");
            for now in [1., 1.5] {
                rt.update(|s, tx| {
                    crate::poll(s, now, tx);
                });
                settle(rt);
            }
            assert!(rt.state.finding.is_none());
            assert_eq!(rt.state.filters.state.as_deref(), Some("findings"));
        }
        "Allowed" => {
            finding(rt, "blocked", 0);
            click(rt, "report-false-alarm");
            click(rt, "finding-reason");
            rt.ime(rune::Ime::Commit("Review this decision".into()));
            settle(rt);
            click(rt, "finding-cancel");
            assert!(rt.find("finding-reason").is_none());
            click(rt, "close-finding");
            finding(rt, "allowed", 0);
            assert!(rt.find("report-useful-block").is_none());
        }
        "Seen" => {
            click(rt, "close-finding");
            click(rt, "watched-0");
        }
        "Details" => {
            click(rt, "close-watched");
            click(rt, "finding-list-details");
        }
        "Rules" => {
            click(rt, "history-tab-0");
            assert!(rt.state.filters.week);
            assert_eq!(rt.state.filters.provider.as_deref(), Some("muse"));
            click(rt, "history-tab-2");
        }
        "WrongError" => {
            click(rt, "rule-wrong-5-0");
            assert!(rt.find("rule-activity-error").is_some());
        }
        "Month" => {
            select(rt, "Last 30 days");
            assert!(rt.state.filters.week);
        }
        "Quality" => assert!(rt.find("quality").is_some()),
        "Changes" => click(rt, "quality-5"),
        "Overview" => click(rt, "nav-Overview"),
        "OverviewFinding" => {
            click(rt, "latest-action");
            assert_eq!(rt.state.nav.current(), Section::Overview);
            assert_eq!(
                rt.state.finding.as_ref().unwrap()["title"],
                "Sensitive file read"
            );
        }
        _ => panic!("unknown simulated scene {name}"),
    }
}

fn paged(rt: &mut Runtime<Desktop>, name: &str) {
    match name {
        "Goals" => assert!(rt.find("main-page-3").is_some()),
        "GoalsNext" | "FindingsNext" | "RulesNext" => {
            if name == "FindingsNext" {
                click(rt, "close-finding");
            }
            click(rt, "main-page-2");
            assert_eq!(rt.state.filters.page, 2);
        }
        "GoalsLast" => {
            click(rt, "main-page-3");
            assert_eq!(rt.state.filters.page, 3);
        }
        "Findings" => {
            click(rt, "main-page-2");
            click(rt, "main-page-1");
            click(rt, "history-tab-1");
        }
        "RuleBlock" => {
            finding(rt, "blocked", 2);
            assert!(rt.find("report-false-alarm").is_none());
        }
        "Reported" => {
            finding(rt, "allowed", 0);
            assert!(rt.find("report-false-alarm").is_none());
        }
        "Rules" => {
            click(rt, "close-finding");
            click(rt, "main-page-1");
            click(rt, "history-tab-2");
        }
        _ => panic!("unknown fixture scene {name}"),
    }
}

fn position(rt: &mut Runtime<Desktop>, name: &str, fixture: bool) {
    let page = if name == "OverviewFinding" {
        "overview-page"
    } else {
        "history-panel"
    };
    rt.update(|_, tx| tx.scroll_to_instant(page, 0., 0.));
    settle(rt);
    let top = |key| {
        rt.presented(key)
            .unwrap_or_else(|| panic!("missing {key}"))
            .0[1]
    };
    let offset = if fixture {
        // The browser scrolls the tab panel directly below its tabs, past the page padding.
        24.
    } else {
        match name {
            "Seen" => top("watched-0") - top(page),
            "Details" => top("finding-list-details") - top(page),
            "WrongError" | "Month" => top("rule-activity-error") - top(page),
            "Quality" | "Changes" => top("quality") - top(page),
            "OverviewFinding" => {
                let [_, y, _, height] = rt.presented(page).unwrap().0;
                rt.find("latest-action").unwrap().1 - (y + height / 2.)
            }
            _ => return,
        }
    };
    rt.state.activity_offset = Some((page, offset.max(0.)));
}

pub(super) fn render(root: &Path, case: &str, dark: bool) -> Desktop {
    let scene = case
        .split('-')
        .next()
        .unwrap()
        .strip_prefix("Activity")
        .unwrap();
    let (fixture, target) = scene
        .strip_prefix("Fixture")
        .map_or((false, scene), |s| (true, s));
    let mut state = if fixture {
        fixtures::open(root)
    } else {
        fixtures::simulator(root)
    }
    .unwrap();
    state.go(Section::Activity);
    let mut rt = Runtime::new(state, view, (960., 680.), Env::new(dark, 1.));
    settle(&mut rt);
    for &name in if fixture { FIXTURE } else { SIM } {
        if fixture {
            paged(&mut rt, name);
        } else {
            simulated(&mut rt, name);
        }
        assert!(
            rt.state.reader.is_none() && rt.state.error.is_none(),
            "{case} at {name}: {:?}",
            rt.state.error
        );
        if name == target {
            position(&mut rt, name, fixture);
            return rt.state;
        }
    }
    panic!("unknown Activity scene {case}")
}

#[test]
#[ignore = "requires recorded Activity documents"]
fn activity_reference_journeys() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    for (prefix, names) in [("Activity", SIM), ("ActivityFixture", FIXTURE)] {
        for name in names {
            for dark in [false, true] {
                let case = format!("{prefix}{name}");
                eprintln!("{case} dark={dark}");
                let state = render(&root, &case, dark);
                assert!(state.preview.is_some());
            }
        }
    }
}
