use super::*;
use std::path::Path;

fn scene(case: &str) -> (bool, &str) {
    let name = case
        .split('-')
        .next()
        .unwrap()
        .strip_prefix("Security")
        .unwrap();
    name.strip_prefix("Fixture")
        .map_or((false, name), |rest| (true, rest))
}

fn settle(rt: &mut Runtime<Desktop>) {
    rt.frame(0.);
    rt.settle_all();
    rt.frame(0.);
}

fn click(rt: &mut Runtime<Desktop>, key: &str) {
    rt.update(|_, tx| tx.scroll_into_view(key));
    settle(rt);
    let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
    assert!((0.0..680.0).contains(&y), "{key} outside viewport at {y}");
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    settle(rt);
}

fn run(rt: &mut Runtime<Desktop>, key: &str, start: f64) {
    click(rt, key);
    for now in [start, start + 0.5] {
        rt.update(|s, tx| {
            crate::poll(s, now, tx);
        });
        settle(rt);
    }
    assert!(rt.state.last_scan.is_some(), "{key} left no report");
}

fn review(rt: &mut Runtime<Desktop>, fixture: bool, name: &str) {
    click(rt, "agent-review");
    assert!(rt.find("review-refresh").is_some());
    let id = rt.state.docs["rule_review"]["items"][0]["decision_id"]
        .as_str()
        .unwrap();
    let mark = format!("review-mark-{id}");
    assert!(rt.find(&mark).is_some());
    if name == "RuleReview" {
        return;
    }
    click(rt, &mark);
    click(rt, "review-reason");
    rt.ime(rune::Ime::Commit(
        "The project allows this operation.".into(),
    ));
    settle(rt);
    if name == "Feedback" {
        return;
    }
    click(rt, "review-submit");
    let close = if fixture {
        "review-cancel"
    } else {
        "review-done"
    };
    assert!(rt.find(close).is_some());
    if name == "FeedbackResult" {
        return;
    }
    click(rt, close);
    click(rt, "review-refresh");
    assert_eq!(rt.find(&mark).is_some(), fixture);
    if name == "FeedbackRefresh" {
        return;
    }
    click(rt, "agents-back");
    click(rt, "agent-review");
    assert!(rt.find(&mark).is_some());
}

fn report(rt: &mut Runtime<Desktop>, name: &str) {
    click(rt, "deeper");
    assert!(rt.find("scan-report").is_some());
    match name {
        "Report" | "Deeper" => return,
        "ReportDetails" => return click(rt, "scan-technical"),
        "Deep" | "StaleReport" | "Model" | "Recovered" => (),
        _ => panic!("unknown security capture {name}"),
    }
    let original = rt.state.last_scan.clone();
    run(rt, "scan-deep", 2.);
    assert_eq!(rt.state.last_scan, original);
    if matches!(name, "Deep" | "StaleReport") {
        return;
    }
    run(rt, "scan-start", 3.);
    run(rt, "scan-model", 4.);
    assert_eq!(rt.state.last_scan, original);
    if name == "Recovered" {
        run(rt, "scan-start", 5.);
    }
}

fn prepare(rt: &mut Runtime<Desktop>, fixture: bool, name: &str) {
    match name {
        "Agents" => return,
        "Running" => return click(rt, "scan-start"),
        _ => run(rt, "scan-start", 1.),
    }
    assert!(rt.find("scan-findings").is_some());
    if matches!(name, "Results" | "Finding") {
        return;
    }
    click(rt, "scan-evidence-0-0");
    if name == "Evidence" {
        return;
    }
    click(rt, "scan-finding-technical-0");
    click(rt, "scan-review-0");
    if name == "Reviewed" {
        return;
    }
    click(rt, "agent-doctor");
    match name {
        "Diagnostics" => return,
        "DiagnosticsExpanded" => return click(rt, "diagnostics-passed"),
        _ => click(rt, "diagnostics-refresh"),
    }
    click(rt, "agents-back");
    review(rt, fixture, name);
    if matches!(
        name,
        "RuleReview" | "Feedback" | "FeedbackResult" | "FeedbackRefresh" | "RuleRevisit"
    ) {
        return;
    }
    click(rt, "agents-back");
    if name != "Revisit" {
        report(rt, name);
    }
}

pub(super) fn render(root: &Path, case: &str, dark: bool) -> Desktop {
    let (fixture, name) = scene(case);
    let mut state = if fixture {
        fixtures::open(root)
    } else {
        fixtures::simulator(root)
    }
    .unwrap();
    state.go(Section::Agents);
    let mut rt = Runtime::new(state, view, (960., 680.), Env::new(dark, 1.));
    settle(&mut rt);
    prepare(&mut rt, fixture, name);
    assert!(rt.state.reader.is_none());
    assert!(rt.state.error.is_none(), "{case}: {:?}", rt.state.error);
    rt.state.security_offset = offset(&mut rt, case);
    rt.state
}

// Match the browser's scrollIntoView({ block: 'start' }) on the fresh snapshot runtime.
fn offset(rt: &mut Runtime<Desktop>, case: &str) -> Option<f32> {
    let key = match scene(case).1 {
        "Results" | "Deep" | "Model" | "Recovered" => "security-check",
        "Finding" | "Revisit" => "scan-findings",
        "Evidence" => "scan-table-0",
        "Reviewed" => "scan-guidance-0",
        "Report" | "StaleReport" => "deeper",
        "ReportDetails" => "scan-technical",
        "Deeper" => "scan-deep",
        _ => return None,
    };
    rt.update(|_, tx| tx.scroll_to_instant("agents-scroll", 0., 0.));
    settle(rt);
    let top = |key| {
        rt.presented(key)
            .unwrap_or_else(|| panic!("missing {key}"))
            .0[1]
    };
    let offset = (top(key) - top("agents-scroll")).max(0.);
    rt.update(|_, tx| tx.scroll_to_instant("agents-scroll", 0., offset));
    settle(rt);
    let y = rt.presented(key).unwrap().0[1];
    assert!((0.0..680.0).contains(&y), "{case}: {key} at {y}");
    Some(offset)
}

#[test]
#[ignore = "requires exported browser recordings"]
fn security_reference_journeys() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let references = std::env::var_os("RUNE_SECURITY_CHECK_DIR").map(std::path::PathBuf::from);
    let common = [
        "Agents",
        "Results",
        "Finding",
        "Evidence",
        "Reviewed",
        "Diagnostics",
        "RuleReview",
        "Feedback",
        "FeedbackResult",
        "FeedbackRefresh",
        "RuleRevisit",
        "Revisit",
        "Report",
        "ReportDetails",
        "Deeper",
        "Deep",
        "StaleReport",
        "Model",
        "Recovered",
    ];
    for (prefix, extra) in [
        ("Security", "Running"),
        ("SecurityFixture", "DiagnosticsExpanded"),
    ] {
        for scene in common.into_iter().chain([extra]) {
            for theme in ["light", "dark"] {
                let case = format!("{prefix}{scene}-{theme}");
                if let Some(dir) = &references {
                    assert!(dir.join(format!("{case}.png")).is_file(), "{case}");
                }
                eprintln!("{case}");
                let state = render(&root, &case, theme == "dark");
                assert!(state.preview.is_some());
            }
        }
    }
}

#[test]
#[ignore = "requires exported security review decisions"]
fn feedback_draft_grows_resizes_and_resets_after_cancel() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let state = render(&root, "SecurityFeedback-light", false);
    let mut rt = Runtime::new(state, view, (960., 680.), Env::new(false, 1.));
    settle(&mut rt);
    let height = |rt: &Runtime<Desktop>| rt.presented("review-reason").unwrap().0[3];
    assert_eq!(height(&rt), 64.);
    click(&mut rt, "review-reason");
    rt.ime(rune::Ime::Commit("\none\ntwo\nthree".into()));
    settle(&mut rt);
    let grown = height(&rt);
    assert!(grown >= 96., "multiline draft height {grown}");
    let (x, y) = rt.find("review-reason-grip").unwrap();
    rt.pointer_down(x, y);
    rt.pointer_move(x, y + 48.);
    rt.pointer_up(x, y + 48.);
    settle(&mut rt);
    assert!(height(&rt) >= grown + 46.);
    click(&mut rt, "review-cancel");
    let id = rt.state.docs["rule_review"]["items"][0]["decision_id"]
        .as_str()
        .unwrap()
        .to_string();
    click(&mut rt, &format!("review-mark-{id}"));
    assert_eq!(height(&rt), 64.);
}
