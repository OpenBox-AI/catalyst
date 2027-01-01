use super::*;

fn click(rt: &mut Runtime<Desktop>, key: &str) {
    rt.settle_all();
    rt.frame(0.);
    let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
}

fn replace(rt: &mut Runtime<Desktop>, value: &str) {
    click(rt, "session-draft");
    rt.key(KeyEvent {
        key: Key::Command('a'),
        mods: Default::default(),
    });
    rt.ime(rune::Ime::Commit(value.into()));
    rt.frame(0.);
    rt.settle_all();
    rt.frame(0.);
}

pub(super) fn render(root: &std::path::Path, case: &str, dark: bool) -> Desktop {
    let mut rt = Runtime::new(
        fixtures::simulator(root).unwrap(),
        view,
        (960., 680.),
        Env::new(dark, 1.),
    );
    rt.frame(0.);
    for key in [
        "nav-Decisions",
        "inbox-allow",
        "history-tab-1",
        "decision-attention-q-9e3779",
        "decision-open-attention-q-9e3779",
    ] {
        click(&mut rt, key);
    }
    let doc = rt.state.docs["session_detail"].clone();
    let id = doc["session_ref"].as_str().unwrap();
    let rule = |i: usize, action: &str| format!("goal-rule-{id}-{i}-{action}");
    let action = case.split('-').next().unwrap();
    let mut check = "chat-edit-goal";
    match action {
        "SessionInitial" | "SessionUnprotectBefore" => (),
        "SessionActions" | "HandoffActions" => {
            if action == "SessionActions" {
                let preset = doc["protection"]["presets"][0]["id"].as_str().unwrap();
                click(&mut rt, &format!("unprotect-{preset}"));
            }
            click(&mut rt, "chat-actions-button");
            check = "session:handoff";
        }
        "SessionRuleMenu" | "SessionRemoveBefore" | "SessionRemoveAfter" => {
            click(&mut rt, &rule(0, "menu"));
            if action == "SessionRemoveAfter" {
                click(&mut rt, &rule(0, "remove"));
            } else {
                assert!(rt.presented(&rule(0, "edit")).is_some());
            }
        }
        "RuleStatusChecked" | "RuleStatusPending" => {
            let i = usize::from(action == "RuleStatusPending");
            click(&mut rt, &rule(i, "menu"));
            click(&mut rt, &rule(i, "about"));
            check = "rule-status-dialog";
        }
        "SessionUnprotectAfter" => {
            let preset = doc["protection"]["presets"][0]["id"].as_str().unwrap();
            click(&mut rt, &format!("unprotect-{preset}"));
        }
        "SessionReleaseBefore" | "SessionReleaseAfter" => {
            let preset = doc["protection"]["presets"][0]["id"].as_str().unwrap();
            click(&mut rt, &format!("unprotect-{preset}"));
            click(&mut rt, "chat-actions-button");
            click(&mut rt, "session:release");
            if action == "SessionReleaseAfter" {
                click(&mut rt, "session-confirm");
            } else {
                check = "session-release";
            }
        }
        name if name.starts_with("Handoff") => {
            click(&mut rt, "chat-actions-button");
            click(&mut rt, "session:handoff");
            check = "handoff-target-trigger";
            if name != "HandoffBefore" {
                click(&mut rt, check);
                let option = "handoff-option-codex-openbox-07";
                if name == "HandoffChoices" {
                    check = option;
                } else {
                    click(&mut rt, option);
                    if name != "HandoffReady" {
                        click(&mut rt, "handoff-details");
                    }
                    if matches!(name, "HandoffResult" | "HandoffAfter") {
                        click(&mut rt, "session-confirm");
                        check = "handoff-result";
                        if name == "HandoffAfter" {
                            click(&mut rt, "handoff-done");
                            check = "chat-edit-goal";
                        }
                    }
                }
            }
        }
        name => {
            let value = if name.starts_with("SessionGoal") {
                click(&mut rt, "chat-edit-goal");
                "Review the approval queue"
            } else if name.starts_with("SessionAdd") {
                click(&mut rt, "chat-add-rule");
                "Keep the existing approval tests"
            } else if name.starts_with("SessionEdit") {
                click(&mut rt, &rule(0, "menu"));
                click(&mut rt, &rule(0, "edit"));
                "Leave billing unchanged"
            } else if name.starts_with("SessionProtect") {
                click(&mut rt, "chat-protect");
                "docs/**\nREADME.md"
            } else {
                panic!("unknown session edit {name}")
            };
            if !name.ends_with("Before") {
                replace(&mut rt, value);
            }
            if name.ends_with("After") {
                click(&mut rt, "session-confirm");
            } else {
                check = "session-draft";
            }
        }
    }
    assert!(rt.presented(check).is_some(), "{case}: {check}");
    if action.ends_with("After") {
        assert!(rt.presented("session-action-dialog").is_none(), "{case}");
    }
    assert_eq!(rt.state.docs["session_detail"], doc);
    assert!(rt.state.reader.is_none());
    std::mem::take(&mut rt.state)
}
