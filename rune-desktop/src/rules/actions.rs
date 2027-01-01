//! Changes to a project's rules. A live window sends them to the CLI. An
//! offline recording answers from its own in-memory rule set instead.
use super::*;
use serde_json::json;

pub(super) const REMOVE: &str = "rule-remove";
pub(super) const CHANGE: &str = "rule-change";
pub(super) const RECHECK: &str = "rules-recheck";
const OUTDATED: &str = "Update Catalyst to restore rules.";

#[cfg(any(test, feature = "fixture-preview"))]
fn run(s: &mut Desktop, args: &[&str], input: &Value) -> Result<Value, String> {
    let repo = current(s).ok_or("Choose a project first.")?.to_owned();
    if !can_write(s)
        || !args.windows(2).any(|a| a == ["--repo", repo.as_str()])
        || args.first() != Some(&"rules")
    {
        return Err("This rule is no longer available in the selected project.".into());
    }
    let result = s.rules.store.run(args, input)?;
    if !args.contains(&"--dry-run")
        && matches!(args.get(1), Some(&"set" | &"arm" | &"confirm-real"))
    {
        let data = s.rules.store.show(&repo);
        s.docs.insert("rules", data);
        s.rules.error = None;
    }
    Ok(result)
}

/// Sends one command. `done` gets the answer, or what to tell the developer.
pub(super) fn send(
    s: &mut Desktop,
    key: &str,
    args: &[&str],
    input: Option<Value>,
    done: impl FnOnce(&mut Desktop, Result<Value, String>) + Send + 'static,
) {
    #[cfg(any(test, feature = "fixture-preview"))]
    if simulated(s) {
        let result = run(s, args, &input.unwrap_or(Value::Null));
        done(s, result);
        return;
    }
    s.change(key, args, input, move |s, answer| {
        let answer = answer.map_err(|failure| {
            let said = failure.text().to_lowercase();
            let unknown = [
                "unknown command",
                "unknown flag",
                "flag provided but not defined",
                "usage:",
            ];
            if unknown.iter().any(|sign| said.contains(sign)) {
                OUTDATED.to_owned()
            } else {
                crate::changes::in_app_words(failure.text())
            }
        });
        done(s, answer)
    });
}

/// Shows the rules as they are now. A recording has already done so.
pub(super) fn reread(s: &mut Desktop) {
    if s.can_change() && s.nav.current() == Section::Rules {
        s.reload()
    }
}

pub(super) fn file_args(root: &str, personal: bool) -> Vec<&str> {
    let mut args = vec!["rules", "set", "--repo", root];
    if personal {
        args.push("--personal")
    }
    args
}
pub(super) fn selected(s: &Desktop, root: &str, rule: &Value) -> bool {
    can_write(s)
        && !unsure(s)
        && current(s) == Some(root)
        && editable(rule, true)
        && list(&doc(s, "rules")["rules"])
            .iter()
            .filter(|r| *r == rule)
            .count()
            == 1
}
pub(super) fn delete(s: &mut Desktop) {
    let Some((repo, rule)) = s.rules.deleting.clone() else {
        return;
    };
    if !selected(s, &repo, &rule) {
        return;
    }
    s.rules.error = None;
    let args = file_args(&repo, rule["authority"] == "personal");
    let input = json!({"id":rule["label"],"remove":true});
    let project = repo.clone();
    send(
        s,
        REMOVE,
        &args,
        Some(input),
        move |s, answer| match answer {
            Ok(_) => {
                s.rules.deleting = None;
                s.rules.drafts.remove(&project);
                reread(s);
            }
            Err(e) => s.rules.error = Some(e),
        },
    );
}
pub(super) fn set_enabled(s: &mut Desktop, root: &str, rule: &Value) {
    if !selected(s, root, rule) {
        return;
    }
    let status = if rule["status"] != "disabled" {
        "disabled"
    } else if matches!(val(rule, "on_violation"), "block" | "approve") {
        "probation"
    } else {
        "active"
    };
    // The paths go with it, so a rule that applies everywhere is not narrowed
    // to a place its words name.
    let mut paths = list(&rule["trigger"]["paths"]).to_vec();
    if paths.is_empty() {
        paths.push(json!("**"))
    }
    s.rules.error = None;
    let input =
        json!({"id":rule["label"],"text":rule_text(rule),"status":status,"scope":{"paths":paths}});
    let args = file_args(root, rule["authority"] == "personal");
    send(s, CHANGE, &args, Some(input), |s, answer| match answer {
        Ok(_) => reread(s),
        Err(e) => s.rules.error = Some(e),
    });
}
pub(super) fn recheck_all(s: &mut Desktop) {
    if !can_write(s) {
        return;
    }
    let repo = current(s).unwrap().to_owned();
    s.rules.preview = None;
    s.rules.compilation_error = None;
    s.rules.compiled = None;
    let args = ["rules", "compile", "--all", "--repo", &repo];
    let project = repo.clone();
    send(s, RECHECK, &args, None, move |s, outcome| {
        let error = match outcome {
            Ok(body) if body["event"] == "result" && body["kind"] == "rule_compilation" => {
                s.rules.compiled = Some((project.clone(), body));
                None
            }
            Ok(_) => Some(OUTDATED.into()),
            Err(msg) => Some(msg),
        };
        s.rules.compilation_error = error.map(|message| (project, message));
        reread(s);
    });
}

/// Adds the note to each commit that says which chat made it.
pub(super) fn stamp_commits(s: &mut Desktop, root: &str) {
    let args = ["git-hooks", "install", "--repo", root];
    let repo = root.to_owned();
    s.change("git-hooks", &args, None, move |s, answer| {
        if answer.is_ok_and(|doc| !ready(&doc, &repo)) {
            s.changes
                .distrust("git-hooks", "Setup didn’t finish. Try again.");
        }
        reread(s);
    });
}
