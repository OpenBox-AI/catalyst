use super::*;
use std::path::Path;

const PRESERVATION: &[&str] = &[
    "Unavailable",
    "Timeline",
    "Detail",
    "Save",
    "Saved",
    "Privacy",
    "Read",
    "Delete",
    "Cancelled",
    "Deleted",
];
const SIM: &[&str] = &[
    "Checks",
    "SimTimeline",
    "SimDetail",
    "SimSave",
    "SimSaved",
    "SimPrivacy",
];
const FEEDBACK: &[&str] = &[
    "SafetyWrong",
    "SafetyAnswer",
    "SafetyMarked",
    "RuleWrong",
    "RuleAnswer",
    "RuleMarked",
    "Reopened",
];

fn settle(rt: &mut Runtime<Desktop>) {
    rt.frame(0.);
    rt.settle_all();
    rt.frame(0.);
}

fn click(rt: &mut Runtime<Desktop>, key: &str) {
    rt.update(|_, tx| tx.scroll_into_view(key));
    settle(rt);
    let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
    assert!(
        (0.0..960.0).contains(&x) && (0.0..680.0).contains(&y),
        "{key} outside viewport at {x},{y}"
    );
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    settle(rt);
}

fn poll_recording(rt: &mut Runtime<Desktop>, start: f64) {
    for now in [start, start + 0.5] {
        rt.update(|s, tx| {
            crate::poll(s, now, tx);
        });
        settle(rt);
    }
}

fn top(rt: &Runtime<Desktop>, key: &str) -> f32 {
    rt.presented(key)
        .unwrap_or_else(|| panic!("missing {key}"))
        .0[1]
}

fn feedback(root: &Path, target: &str, dark: bool) -> Desktop {
    let state = journey(root, true, "SimDetail", dark);
    let mut rt = Runtime::new(state, view, (960., 680.), Env::new(dark, 1.));
    settle(&mut rt);
    for &name in FEEDBACK {
        match name {
            "SafetyWrong" => {
                click(&mut rt, "evidence-wrong-0");
                assert!(rt.find("evidence-reason").is_some());
            }
            "RuleWrong" => {
                click(&mut rt, "evidence-wrong-1");
                click(&mut rt, "evidence-reason");
                rt.ime(rune::Ime::Commit("The edit was part of this task.".into()));
                settle(&mut rt);
            }
            "SafetyAnswer" | "RuleAnswer" => {
                click(&mut rt, "evidence-submit");
                poll_recording(&mut rt, if name == "SafetyAnswer" { 2. } else { 3. });
                assert!(rt.find("evidence-done").is_some());
                let elements = rt.elements();
                assert!(elements.iter().any(|e| e.text.as_deref() == Some(
                    "Marked wrong. The answer is in your local record and the next corpus export; nothing left this machine."
                )));
                assert_eq!(
                    elements
                        .iter()
                        .any(|e| e.text.as_deref() == Some("A check now only warns")),
                    name == "SafetyAnswer"
                );
                assert_eq!(
                    elements.iter().any(|e| e.text.as_deref() == Some(
                        "dangerous_commands steps back to monitor: 5 of 12 answers marked wrong in 30 days; openbox safety set dangerous_commands <mode> pins it."
                    )),
                    name == "SafetyAnswer"
                );
            }
            "SafetyMarked" | "RuleMarked" => {
                click(&mut rt, "evidence-done");
                assert!(rt.find("evidence-marked-0").is_some());
                assert!(rt.find("evidence-wrong-0").is_none());
                assert_eq!(rt.find("evidence-marked-1").is_some(), name == "RuleMarked");
                assert_eq!(
                    rt.find("evidence-wrong-1").is_some(),
                    name == "SafetyMarked"
                );
            }
            "Reopened" => {
                rt.key(KeyEvent {
                    key: Key::Escape,
                    mods: Default::default(),
                });
                settle(&mut rt);
                assert!(rt.find("activity-detail-dialog").is_none());
                // The row is still open behind the dialog.
                click(&mut rt, &format!("detail-a1_{}", "b".repeat(64)));
                poll_recording(&mut rt, 4.);
                assert!(rt.find("activity-detail-dialog").is_some());
                for i in 0..2 {
                    assert!(rt.find(&format!("evidence-marked-{i}")).is_some());
                    assert!(rt.find(&format!("evidence-wrong-{i}")).is_none());
                }
            }
            _ => unreachable!(),
        }
        assert!(rt.state.reader.is_none() && rt.state.error.is_none());
        if name == target {
            return rt.state;
        }
    }
    panic!("unknown feedback scene {target}")
}

fn journey(root: &Path, sim: bool, target: &str, dark: bool) -> Desktop {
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
    let id = if sim {
        format!("a1_{}", "b".repeat(64))
    } else {
        format!("a1_{:064x}", 0x1000036)
    };
    let mut rt = Runtime::new(state, view, (960., 680.), Env::new(dark, 1.));
    settle(&mut rt);
    let mut offset = None;
    for &name in if sim { SIM } else { PRESERVATION } {
        match name {
            "Unavailable" | "Checks" => {
                click(&mut rt, &format!("chat-false-{session}"));
                click(&mut rt, "recorded-timeline");
                assert!(
                    rt.find(if sim {
                        "open-full-timeline"
                    } else {
                        "checks-refresh"
                    })
                    .is_some()
                );
            }
            "Timeline" => {
                // This fixture exposes timeline data but has no session-show response for the Checks sheet.
                click(&mut rt, "close-checks");
                click(&mut rt, "nav-Activity");
                click(&mut rt, "check-0");
                assert_eq!(rt.state.filters.session.as_deref(), Some(session.as_str()));
            }
            "SimTimeline" => click(&mut rt, "open-full-timeline"),
            "Detail" | "SimDetail" => {
                // The row opens in place. Its full detail is one press further.
                click(&mut rt, &format!("activity-{id}"));
                poll_recording(&mut rt, 1.);
                assert!(rt.find("activity-detail-dialog").is_none());
                click(&mut rt, &format!("detail-{id}"));
                poll_recording(&mut rt, 1.);
                assert!(rt.find("activity-detail-dialog").is_some());
                assert!(rt.find("evidence-save").is_some());
            }
            "Save" | "SimSave" => {
                let body = "activity-detail-body";
                let y = top(&rt, "evidence-save");
                rt.update(|_, tx| tx.scroll_to_bottom_instant(body));
                settle(&mut rt);
                offset = Some((body, (y - top(&rt, "evidence-save")).max(0.)));
            }
            "Saved" | "SimSaved" => {
                click(&mut rt, "evidence-save");
                poll_recording(&mut rt, 2.);
                assert_eq!(rt.find("evidence-saved").is_some(), !sim);
                assert_eq!(rt.find("evidence-error").is_some(), sim);
                assert_eq!(rt.find("evidence-save").is_some(), sim);
            }
            "Privacy" | "SimPrivacy" => {
                rt.key(KeyEvent {
                    key: Key::Escape,
                    mods: Default::default(),
                });
                settle(&mut rt);
                assert!(rt.find("activity-detail-dialog").is_none());
                click(&mut rt, "nav-Settings");
                click(&mut rt, "settings-Privacy");
                poll_recording(&mut rt, 3.);
                assert_eq!(rt.find("evidence-archive").is_some(), !sim);
                offset = None;
                if !sim {
                    assert!(
                        rt.elements()
                            .iter()
                            .any(|e| e.text.as_deref().is_some_and(|t| t.contains(&id)))
                    );
                    offset = Some((
                        "settings-page",
                        (top(&rt, "evidence-archive") - top(&rt, "settings-page")).max(0.),
                    ));
                }
            }
            "Read" => {
                click(&mut rt, "evidence-read-0");
                poll_recording(&mut rt, 4.);
                assert!(rt.find("evidence-contents").is_some());
                let saved = rt
                    .elements()
                    .into_iter()
                    .filter_map(|e| e.text)
                    .find_map(|text| {
                        serde_json::from_str::<serde_json::Value>(&text)
                            .ok()
                            .filter(|record| record["records"].is_array())
                    })
                    .expect("saved copy must show the recorded content");
                assert_eq!(saved["activity"]["activity"]["activity_id"], id);
                assert_eq!(saved["records"][0]["session_ref"], session);
                assert_eq!(saved["records"][0]["stage"], "activity.observed");
            }
            "Delete" => {
                click(&mut rt, "evidence-delete-0");
                assert!(rt.find("evidence-confirm").is_some());
            }
            "Cancelled" => {
                click(&mut rt, "evidence-cancel");
                assert!(rt.find("evidence-confirm").is_none());
                assert!(rt.find("evidence-contents").is_some());
            }
            "Deleted" => {
                click(&mut rt, "evidence-delete-0");
                click(&mut rt, "evidence-confirm");
                poll_recording(&mut rt, 5.);
                assert!(rt.find("evidence-archive").is_none());
                assert!(rt.find("evidence-contents").is_none());
                offset = None;
            }
            _ => unreachable!(),
        }
        assert!(
            rt.state.reader.is_none() && rt.state.error.is_none(),
            "{target} at {name}: {:?}",
            rt.state.error
        );
        if name == target {
            rt.state.activity_offset = offset;
            return rt.state;
        }
    }
    panic!("unknown evidence scene {target}")
}

pub(crate) fn render(root: &Path, case: &str, dark: bool) -> Desktop {
    let name = case
        .split('-')
        .next()
        .unwrap()
        .strip_prefix("Evidence")
        .unwrap();
    if FEEDBACK.contains(&name) {
        feedback(root, name, dark)
    } else {
        journey(root, SIM.contains(&name), name, dark)
    }
}

#[test]
#[ignore = "requires exported browser evidence recordings"]
fn evidence_reference_journeys() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    for &name in PRESERVATION.iter().chain(SIM).chain(FEEDBACK) {
        for dark in [false, true] {
            eprintln!("Evidence{name} dark={dark}");
            let state = render(&root, &format!("Evidence{name}"), dark);
            assert!(state.preview.is_some());
        }
    }
}
