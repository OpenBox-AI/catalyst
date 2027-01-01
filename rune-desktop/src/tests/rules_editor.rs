use super::*;
use std::path::Path;

const SCENES: &[&str] = &[
    "Initial",
    "Projects",
    "Add",
    "Personal",
    "PersonalSaved",
    "Project",
    "Editor",
    "Advanced",
    "Invalid",
    "Paths",
    "Checking",
    "Review",
    "Technical",
    "ProjectSaved",
    "Edit",
    "EditReview",
    "Edited",
    "Delete",
    "Deleted",
    "PersonalReview",
    "PersonalEdited",
    "Recheck",
    "RecheckReview",
    "Rechecked",
    "Billing",
    "Testing",
    "Confirmed",
    "Activated",
    "RecheckAll",
    "Toggle",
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
    assert!((0.0..680.0).contains(&y), "{key} outside viewport at {y}");
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    settle(rt);
}

fn fill(rt: &mut Runtime<Desktop>, key: &str, value: &str) {
    click(rt, key);
    rt.key(KeyEvent {
        key: Key::Command('a'),
        mods: Default::default(),
    });
    rt.ime(rune::Ime::Commit(value.into()));
    settle(rt);
}

fn complete(rt: &mut Runtime<Desktop>, start: f64) {
    for now in [start, start + 0.5] {
        rt.update(|s, tx| {
            crate::poll(s, now, tx);
        });
        settle(rt);
    }
}

fn saved<'a>(rt: &'a Runtime<Desktop>, label: &str) -> Option<&'a serde_json::Value> {
    rt.state.docs["rules"]["rules"]
        .as_array()
        .unwrap()
        .iter()
        .find(|r| r["label"] == label)
}

fn step(rt: &mut Runtime<Desktop>, name: &str) {
    let personal_id = "ask-before-changing-deployment-settings";
    let project_id = "never-edit-generated-files";
    let edit = "rule-edit-never-edit-generated-files";
    let revised = "Never edit generated files by hand";
    let personal = "Ask before changing deployment or release settings";
    let testing = "never-edit-generated-client";
    match name {
        "Initial" => assert!(rt.find("rules-add").is_some()),
        "Projects" => click(rt, "rule-project-trigger"),
        "Add" => {
            rt.key(KeyEvent {
                key: Key::Escape,
                mods: Default::default(),
            });
            settle(rt);
            click(rt, "rules-add");
        }
        "Personal" => fill(
            rt,
            "rule-editor-text",
            "Ask before changing deployment settings",
        ),
        "PersonalSaved" => {
            click(rt, "rule-save");
            complete(rt, 1.);
            assert_eq!(saved(rt, personal_id).unwrap()["authority"], "personal");
        }
        "Project" => {
            click(rt, "rules-add");
            fill(rt, "rule-editor-text", "Never edit generated files");
            click(rt, "rule-project-scope");
            click(rt, "rule-block");
        }
        "Editor" => click(rt, "rule-full"),
        "Advanced" => click(rt, "rule-advanced"),
        "Invalid" => click(rt, "rule-limit-action"),
        "Paths" => {
            click(rt, "rule-limit-action");
            click(rt, "rule-advanced");
            fill(rt, "rule-paths", "generated/**, dist/**");
        }
        "Checking" => click(rt, "rule-confirm"),
        "Review" => {
            complete(rt, 2.);
            assert!(saved(rt, project_id).is_none());
        }
        "Technical" => {
            click(rt, "rule-technical");
            assert!(rt.find("rule-expression").is_some());
        }
        "ProjectSaved" => {
            click(rt, "rule-confirm");
            complete(rt, 3.);
            let rule = saved(rt, project_id).unwrap();
            assert_eq!(rule["authority"], "repo");
            assert_eq!(
                rule["trigger"]["paths"],
                serde_json::json!(["generated/**", "dist/**"])
            );
        }
        "Edit" => click(rt, edit),
        "EditReview" => {
            fill(rt, "rule-text", revised);
            click(rt, "rule-confirm");
            complete(rt, 4.);
        }
        "Edited" => {
            click(rt, "rule-confirm");
            complete(rt, 5.);
            assert_eq!(saved(rt, project_id).unwrap()["instruction"], revised);
        }
        "Delete" => {
            click(rt, edit);
            click(rt, "rule-editor-delete");
            assert!(saved(rt, project_id).is_some());
        }
        "Deleted" => {
            click(rt, "rule-remove");
            assert!(saved(rt, project_id).is_none());
        }
        "PersonalReview" => {
            click(rt, &format!("rule-edit-{personal_id}"));
            fill(rt, "rule-text", personal);
            click(rt, "rule-confirm");
            complete(rt, 6.);
        }
        "PersonalEdited" => {
            click(rt, "rule-confirm");
            complete(rt, 7.);
            assert_eq!(saved(rt, personal_id).unwrap()["instruction"], personal);
        }
        "Recheck" => click(rt, "rule-recheck-start-from-desktop-branch"),
        "RecheckReview" => {
            click(rt, "rule-confirm");
            complete(rt, 8.);
        }
        "Rechecked" => {
            click(rt, "rule-confirm");
            complete(rt, 9.);
            assert_eq!(
                saved(rt, "start-from-desktop-branch").unwrap()["method"],
                "judged"
            );
        }
        "Billing" => {
            click(rt, "rule-project-trigger");
            click(rt, "option1");
            assert_eq!(
                rt.state.filters.repo.as_deref(),
                Some("/workspace/billing-api")
            );
            assert_eq!(saved(rt, personal_id).unwrap()["instruction"], personal);
            assert!(saved(rt, "start-from-desktop-branch").is_none());
        }
        "Testing" => click(rt, "rule-offer-review"),
        "Confirmed" => {
            click(rt, "rule-real-0");
            assert_eq!(
                saved(rt, testing).unwrap()["probation"]["confirmed_real"],
                1
            );
        }
        "Activated" => {
            click(rt, "rule-activate");
            assert_eq!(saved(rt, testing).unwrap()["status"], "active");
        }
        "RecheckAll" => {
            click(rt, "rule-recheck-all");
            assert!(
                rt.elements()
                    .iter()
                    .any(|e| e.text.as_deref() == Some("Update Catalyst to restore rules."))
            );
        }
        "Toggle" => {
            click(rt, "rule-switch-no-prod-credentials");
            let toggled = saved(rt, "no-prod-credentials").unwrap();
            assert_eq!(toggled["method"], "uncompiled");
            assert_eq!(toggled["status"], "active");
            assert!(rt.presented("rules-compile-error").is_some());
        }
        _ => panic!("unrecognized rules scene {name}"),
    }
}

fn start(root: &Path, dark: bool) -> Runtime<Desktop> {
    let mut state = fixtures::simulator(root).unwrap();
    state.go(Section::Rules);
    let mut rt = Runtime::new(state, view, (960., 680.), Env::new(dark, 1.));
    settle(&mut rt);
    rt
}

pub(super) fn render(root: &Path, case: &str, dark: bool) -> Desktop {
    let target = case
        .split('-')
        .next()
        .unwrap()
        .strip_prefix("RulesEditor")
        .unwrap();
    let mut rt = start(root, dark);
    for &name in SCENES {
        step(&mut rt, name);
        if target == name {
            assert!(rt.state.reader.is_none());
            assert!(rt.state.error.is_none(), "{case}: {:?}", rt.state.error);
            if matches!(
                target,
                "Review" | "Technical" | "EditReview" | "PersonalReview" | "RecheckReview"
            ) {
                // The web editor aligns the proposed check with the top of its scroll area.
                let body = "rule-editor-body";
                rt.update(|_, tx| tx.scroll_to_instant(body, 0., 0.));
                settle(&mut rt);
                let top = |key| {
                    rt.presented(key)
                        .unwrap_or_else(|| panic!("missing {key}"))
                        .0[1]
                };
                let offset = top("rule-check-card") - top(body);
                rt.state.rules_offset = Some((body, offset.max(0.)));
            }
            return rt.state;
        }
    }
    panic!("unknown rules journey {case}");
}

#[test]
#[ignore = "requires exported browser recordings"]
fn rules_editor_reference_journeys() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    for dark in [false, true] {
        let mut rt = start(&root, dark);
        for &name in SCENES {
            eprintln!("RulesEditor{name} dark={dark}");
            step(&mut rt, name);
            assert!(rt.state.reader.is_none() && rt.state.error.is_none());
        }
    }
}
