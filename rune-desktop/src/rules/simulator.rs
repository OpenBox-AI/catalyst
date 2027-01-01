//! In-memory counterpart of desktop/src/web/sim/sample-rules.ts. Command
//! arguments only select simulator operations. Nothing here runs a process,
//! evaluates a generated expression or opens the paths in a rule.
use super::{list, val};
use serde_json::{Value, json};
use std::collections::HashMap;

#[derive(Clone, Default)]
pub(crate) struct Store {
    repos: HashMap<String, Repository>,
    personal: Vec<Rule>,
}
#[derive(Clone)]
struct Repository {
    document: Value,
    rules: Vec<Rule>,
}
#[derive(Clone, PartialEq)]
struct Rule {
    row: Value,
    // Uncompiled rows hide the underlying classification until rechecked.
    class: String,
}

fn slug(text: &str) -> String {
    let mut id = text
        .to_lowercase()
        .split(|c: char| !c.is_ascii_alphanumeric())
        .filter(|s| !s.is_empty())
        .collect::<Vec<_>>()
        .join("-");
    id.truncate(48);
    if id.is_empty() { "rule".into() } else { id }
}

fn paths(scope: &Value) -> Result<Vec<&str>, String> {
    if scope["paths"].is_null() {
        return Ok(Vec::new());
    }
    scope["paths"]
        .as_array()
        .ok_or("Invalid rule paths")?
        .iter()
        .map(|v| v.as_str().ok_or_else(|| "Invalid rule path".into()))
        .collect()
}

fn compile(text: &str, paths: &[&str]) -> Value {
    let lower = text.to_ascii_lowercase();
    let exact = !paths.is_empty()
        && (["never", "don't", "do not"]
            .iter()
            .any(|s| lower.contains(s))
            || lower
                .split(|c: char| !c.is_ascii_alphanumeric() && c != '_')
                .any(|word| word == "no"));
    let target = paths
        .first()
        .copied()
        .unwrap_or("src/app.ts")
        .replacen("**", "index.ts", 1)
        .replacen('*', "file", 1);
    let mut result = json!({
        "model":"claude-code / claude-sonnet-5-5",
        "method":if exact {"exact"}else{"judged"},
        "explanation":if exact {format!("Blocks writes to {}.",paths.join(", "))}else{"Your configured model reads each matching action and asks you when it breaks the rule.".into()},
        "examples":[
            {"action":format!("Edit {target}"),"expect":"block","got":"block","agrees":true},
            {"action":"Edit README.md","expect":"allow","got":"allow","agrees":true}
        ]
    });
    if exact {
        let expression = paths
            .iter()
            .map(|p| format!("changed(\"{p}\")"))
            .collect::<Vec<_>>()
            .join(" || ");
        result["check"] = json!({"engine":"cel","expr":expression});
    }
    result
}

fn probation(evaluated: u64, actions: &Value) -> Value {
    let stopped = list(actions).len();
    let confirmed = list(actions)
        .iter()
        .filter(|a| a["confirmed_real"] == true)
        .count();
    let offer = evaluated >= 20 && confirmed == stopped;
    let detail = if confirmed == 0 {
        String::new()
    } else {
        format!(" ({confirmed} confirmed real)")
    };
    json!({
        "measured":true,"evaluated":evaluated,"would_have_stopped":stopped,"confirmed_real":confirmed,"not_checked":0,
        "since":"2026-11-30T09:00:00Z","retained_days":7,"offer":offer,"reminder":!offer,"actions":actions,
        "text":format!("in probation; evaluated {evaluated} times, would have stopped {stopped}{detail}")
    })
}

impl Rule {
    fn checked(&mut self, check: &Value, explicit: Option<&str>) -> Result<(), String> {
        let row = &mut self.row;
        let method = check["method"].as_str().unwrap_or("uncompiled");
        let kind = match method {
            "exact" => "cel",
            "judged" => "model",
            "uncompiled" => "",
            _ => return Err("Invalid rule method".into()),
        };
        let mut written = explicit.unwrap_or_else(|| val(row, "on_violation_written"));
        if method == "judged" && matches!(written, "block" | "approve") {
            if explicit.is_some() {
                let verb = if written == "block" {
                    "block"
                } else {
                    "require approval"
                };
                return Err(format!(
                    "an AI-judged rule cannot {verb}; use warn or acknowledge"
                ));
            }
            written = "acknowledge";
        }
        let effective = match written {
            "" if method == "exact" => "block",
            "" => "acknowledge",
            "warn" | "acknowledge" | "block" | "approve" => written,
            _ => return Err("Invalid rule action".into()),
        };
        let (written, effective) = (json!(written), json!(effective));
        row["on_violation_written"] = written;
        row["on_violation"] = effective;
        row["rule_uid"] = json!(if method == "uncompiled" {
            String::new()
        } else {
            format!("ru_{}", val(row, "label"))
        });
        row["method"] = json!(method);
        row["check_kind"] = json!(kind);
        row["class"] = json!(if method == "uncompiled" {
            "not classified yet"
        } else {
            self.class.as_str()
        });
        row["explanation"] = json!(val(check, "explanation"));
        row["check"] = match val(&check["check"], "expr") {
            "" => Value::Null,
            expr => json!({"engine":"cel","expr":expr}),
        };
        Ok(())
    }
    fn candidate(&self) -> Result<Value, String> {
        let r = &self.row;
        let id = val(r, "label");
        let text = val(r, "instruction");
        let check = compile(text, &paths(&r["trigger"])?);
        let mut result = check.clone();
        result["event"] = json!("result");
        result["ok"] = json!(true);
        result["candidate"] = json!({
            "id":id,"expected_revision":format!("rev-{id}"),
            "rule":{"text":text,"paths":r["trigger"]["paths"],"status":"active","owner":r["owner"],"on_violation":r["on_violation_written"],"reference":""},
            "current":{"method":r["method"],"explanation":r["explanation"]},"compiled":check
        });
        Ok(result)
    }
}

impl Store {
    pub(crate) fn seed(&mut self, doc: &Value) -> Result<(), String> {
        let root = val(doc, "repo");
        if root.is_empty()
            || doc["mode"] != "standalone"
            || doc["schema_version"] != 1
            || self.has(root)
        {
            return Err("Invalid or duplicate local rule recording".into());
        }
        let mut personal = Vec::new();
        let mut rules = Vec::new();
        for r in doc["rules"].as_array().ok_or("Missing local rules")? {
            let target = match val(r, "authority") {
                "personal" => &mut personal,
                "repo" if r["scope_ref"] == root => &mut rules,
                _ => return Err("Unexpected rule authority or repository".into()),
            };
            if val(r, "label").is_empty()
                || !r["instruction"].is_string()
                || target.iter().any(|v: &Rule| v.row["label"] == r["label"])
            {
                return Err("Invalid or duplicate local rule".into());
            }
            let class = if r["method"] == "uncompiled" {
                "action"
            } else {
                val(r, "class")
            };
            target.push(Rule {
                row: r.clone(),
                class: class.into(),
            });
        }
        if !self.repos.is_empty() && self.personal != personal {
            return Err("Inconsistent personal rule recordings".into());
        }
        self.personal = personal;
        let mut document = doc.clone();
        document["rules"] = Value::Null;
        self.repos
            .insert(root.into(), Repository { document, rules });
        Ok(())
    }

    pub(crate) fn has(&self, repo: &str) -> bool {
        self.repos.contains_key(repo)
    }
    pub(crate) fn show(&self, repo: &str) -> Value {
        let Some(source) = self.repos.get(repo) else {
            return Value::Null;
        };
        let mut document = source.document.clone();
        document["rules"] = Value::Array(
            source
                .rules
                .iter()
                .chain(&self.personal)
                .map(|r| r.row.clone())
                .collect(),
        );
        document
    }

    pub(crate) fn run(&mut self, args: &[&str], input: &Value) -> Result<Value, String> {
        if args == ["lms", "status"] {
            return Ok(
                json!({"schema_version":1,"available":true,"compilation":{"provider":"claude-code","model":"claude-sonnet-5-5","effort":"default"}}),
            );
        }
        let ["rules", verb, flags @ ..] = args else {
            return Err("Unsupported simulator command".into());
        };
        let root = match flags.iter().position(|v| *v == "--repo") {
            Some(i) => *flags.get(i + 1).ok_or("Missing repository")?,
            None => "/workspace/openbox",
        };
        if !self.has(root) {
            return Err("No rules recorded for this project.".into());
        }
        if *verb == "show" && flags.contains(&"--local") {
            return Ok(self.show(root));
        }
        let personal = if *verb == "compile" {
            input["rule"]["personal"] == true
        } else {
            flags.contains(&"--personal")
        };
        let target = if personal {
            &mut self.personal
        } else {
            &mut self.repos.get_mut(root).unwrap().rules
        };
        let mut result = match *verb {
            "mode" | "scope" => {
                return Err("Open the desktop app to confirm a lasting rule choice.".into());
            }
            "compile" if flags.contains(&"--progress") => {
                let id = val(&input["rule"], "id");
                let saved = target
                    .iter()
                    .find(|r| r.row["label"] == id)
                    .ok_or_else(|| format!("no rule {id}"))?;
                saved.candidate()?
            }
            "compile" => compile(val(input, "text"), &paths(&input["scope"])?),
            "arm" | "confirm-real" => {
                let mut positional = flags.iter().enumerate().filter_map(|(i, &a)| {
                    (!a.starts_with('-') && (i == 0 || flags[i - 1] != "--repo")).then_some(a)
                });
                let id = positional.next().unwrap_or_default();
                let row = &mut target
                    .iter_mut()
                    .find(|r| r.row["label"] == id && r.row["probation"].is_object())
                    .ok_or_else(|| format!("rule {id} is not in probation"))?
                    .row;
                if *verb == "arm" {
                    row.as_object_mut().unwrap().remove("probation");
                    row["status"] = json!("active");
                    json!({"id":id,"status":"active","text":format!("OpenBox: rule {id} is armed.")})
                } else {
                    let action = positional.next().unwrap_or_default();
                    let data = &mut row["probation"];
                    let item = data["actions"]
                        .as_array_mut()
                        .and_then(|v| v.iter_mut().find(|a| a["id"] == action))
                        .ok_or_else(|| {
                            format!("no action {action} that rule {id} would have stopped")
                        })?;
                    item["confirmed_real"] = json!(true);
                    *data = probation(
                        data["evaluated"].as_u64().unwrap_or_default(),
                        &data["actions"],
                    );
                    json!({"id":id,"action":action,"text":"OpenBox: confirmed."})
                }
            }
            "set" => set(target, root, personal, flags.contains(&"--dry-run"), input)?,
            _ => return Err("Unsupported simulator command".into()),
        };
        result["schema_version"] = json!(1);
        Ok(result)
    }
}

fn set(
    target: &mut Vec<Rule>,
    root: &str,
    personal: bool,
    dry: bool,
    input: &Value,
) -> Result<Value, String> {
    let text = val(input, "text");
    let id = input["id"]
        .as_str()
        .map(str::to_owned)
        .unwrap_or_else(|| slug(text));
    let at = target.iter().position(|r| r.row["label"] == id);
    let mut output = json!({"id":id});
    let file = format!("{root}/.openbox/constraints.yaml");
    if !personal {
        output["file"] = json!(file);
        output["lock_file"] = json!(file.replacen(".yaml", ".lock.yaml", 1));
    }
    if input["remove"] == true {
        if !dry && let Some(index) = at {
            target.remove(index);
        }
        output["removed"] = json!(true);
        return Ok(output);
    }
    let before = at
        .filter(|_| input["id"].is_string())
        .map(|index| &target[index]);
    let mut next;
    if input["recompile"].is_object() {
        next = before.ok_or_else(|| format!("no rule {id}"))?.clone();
        let mut check = input["recompile"]["compiled"].clone();
        if !check.is_object() {
            return Err("Missing rechecked rule".into());
        }
        for key in ["method", "explanation"] {
            if check[key].is_null() {
                check[key] = next.row[key].clone();
            }
        }
        next.checked(&check, None)?;
    } else {
        let scope = &input["scope"];
        let patterns = paths(scope)?;
        let authority = if personal { "personal" } else { "repo" };
        let trigger = if scope["paths"].is_array() {
            json!({"paths":patterns})
        } else {
            Value::Null
        };
        let mut row = json!({
            "rule_revision_uid":format!("rr_{id}"),"status_revision_uid":format!("rs_{id}"),
            "scope_type":authority,"scope_ref":if personal {"you"}else{root},"label":id,
            "status":"active","instruction":text,"trigger":trigger,"on_timeout":"allow","reason_policy":"",
            "owner":if personal {"you"}else{"repository"},"reference":"","source_file":if personal {"Personal rules"}else{&file},
            "authority":authority,"corrected_by":null
        });
        // The browser's set operation rebuilds the rule. A status field alone
        // does not change its activation state, and it never creates probation.
        let mut class = "not classified yet".to_owned();
        if let Some(old) = before {
            let unchanged = old.row["instruction"] == text;
            if unchanged {
                class = old.class.clone();
            }
            row["on_violation_written"] = old.row["on_violation_written"].clone();
            if old.row["probation"].is_object() {
                row["status"] = json!("probation");
                row["probation"] = if unchanged {
                    old.row["probation"].clone()
                } else {
                    probation(0, &json!([]))
                };
            }
        }
        next = Rule { row, class };
        next.checked(&input["compiled"], input["on_violation"].as_str())?;
        let mut preview = format!("- id: {id}\n  text: {text}");
        if scope["paths"].is_array() {
            preview.push_str(&format!("\n  paths: [{}]", patterns.join(", ")));
        }
        let action = val(&next.row, "on_violation_written");
        if !action.is_empty() {
            preview.push_str(&format!("\n  on_violation: {action}"));
        }
        output["rule_file"] = json!(preview);
    }
    output["method"] = next.row["method"].clone();
    output["explanation"] = next.row["explanation"].clone();
    if !dry {
        if let Some(index) = at {
            target[index] = next;
        } else {
            target.push(next);
        }
    }
    Ok(output)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn store() -> Store {
        let mut store = Store::default();
        for repo in ["/a", "/b"] {
            store.seed(&json!({"schema_version":1,"mode":"standalone","repo":repo,"files":[],"rules":[]})).unwrap();
        }
        store
    }

    #[test]
    fn arbitrary_drafts_use_the_checked_paths_without_writing_during_preview() {
        let mut store = store();
        let text = "No editing café exports!";
        let mut input = json!({"text":text,"scope":{"paths":["artifacts/**","docs/*.txt"]},"on_violation":"block"});
        let check = store
            .run(&["rules", "compile", "--repo", "/a"], &input)
            .unwrap();
        assert_eq!(check["method"], "exact");
        assert_eq!(check["examples"][0]["action"], "Edit artifacts/index.ts");
        assert_eq!(
            check["check"]["expr"],
            r#"changed("artifacts/**") || changed("docs/*.txt")"#
        );
        input["compiled"] = check;
        let args = ["rules", "set", "--repo", "/a", "--personal", "--dry-run"];
        let dry = store.run(&args, &input).unwrap();
        assert_eq!(dry["id"], "no-editing-caf-exports");
        assert!(dry.get("file").is_none());
        assert_eq!(store.show("/a")["rules"], json!([]));
        assert_eq!(store.run(&args[..5], &input).unwrap(), dry);
        assert_eq!(store.show("/b")["rules"][0]["instruction"], text);
        assert_eq!(store.show("/a")["rules"], store.show("/b")["rules"]);
        let remove = json!({"id":dry["id"],"remove":true});
        store.run(&args, &remove).unwrap();
        assert_eq!(store.show("/b")["rules"][0]["instruction"], text);
        store.run(&args[..5], &remove).unwrap();
        assert_eq!(store.show("/b")["rules"], json!([]));
    }

    #[test]
    fn rejected_judged_action_leaves_the_old_rule_intact() {
        let mut store = store();
        let args = ["rules", "set", "--repo", "/a"];
        let mut draft = json!({"id":"entry","text":"Always check prices","on_violation":"block","compiled":{"method":"exact"}});
        store.run(&args, &draft).unwrap();
        let old = store.show("/a");
        draft["compiled"]["method"] = json!("judged");
        for action in ["block", "approve"] {
            draft["on_violation"] = json!(action);
            assert!(store.run(&args, &draft).is_err());
            assert_eq!(store.show("/a"), old);
        }
        draft.as_object_mut().unwrap().remove("on_violation");
        store.run(&args, &draft).unwrap();
        assert_eq!(
            store.show("/a")["rules"][0]["on_violation_written"],
            "acknowledge"
        );
        assert_eq!(store.show("/b")["rules"], json!([]));
    }

    #[test]
    fn status_only_edits_and_bulk_rechecks_follow_the_browser_simulator() {
        let mut store = store();
        let input = json!({"id":"entry","text":"Review edits","status":"disabled","scope":{"paths":["**"]}});
        store
            .run(&["rules", "set", "--repo", "/a"], &input)
            .unwrap();
        let shown = store.show("/a");
        assert_eq!(shown["rules"][0]["status"], "active");
        assert_eq!(shown["rules"][0]["method"], "uncompiled");
        let result = store
            .run(&["rules", "compile", "--all", "--repo", "/a"], &Value::Null)
            .unwrap();
        assert_eq!(result["method"], "judged");
        assert!(!result["event"].is_string());
        assert_eq!(store.show("/a"), shown);
        assert!(
            store
                .run(&["rules", "set", "--repo", "/other"], &input)
                .is_err()
        );
        assert!(
            store
                .run(&["rules", "mode", "entry", "--repo", "/a"], &Value::Null)
                .is_err()
        );
    }

    #[test]
    fn confirming_an_intervention_does_not_arm_or_change_another_window() {
        let mut store = Store::default();
        let counts = probation(
            23,
            &json!([{"id":"action","at":"2026-12-05T10:12:00Z","tool":"Edit"}]),
        );
        let rule = json!({
            "label":"entry","authority":"repo","scope_ref":"/a","instruction":"Never edit generated files",
            "status":"probation","method":"exact","class":"action","probation":counts
        });
        store
            .seed(&json!({"schema_version":1,"mode":"standalone","repo":"/a","rules":[rule]}))
            .unwrap();
        let other = store.clone();
        let args = ["rules", "confirm-real", "--repo", "/a", "entry", "action"];
        store.run(&args, &Value::Null).unwrap();
        let confirmed = store.show("/a");
        let updated = &confirmed["rules"][0];
        assert_eq!(updated["status"], "probation");
        assert_eq!(updated["probation"]["confirmed_real"], 1);
        assert_eq!(updated["probation"]["offer"], true);
        assert_eq!(
            other.show("/a")["rules"][0]["probation"]["confirmed_real"],
            0
        );
        let mut edited = store.clone();
        edited
            .run(
                &["rules", "set", "--repo", "/a"],
                &json!({"id":"entry","text":"New words"}),
            )
            .unwrap();
        let shown = edited.show("/a");
        assert_eq!(shown["rules"][0]["status"], "probation");
        assert_eq!(shown["rules"][0]["probation"], probation(0, &json!([])));
        store
            .run(&["rules", "arm", "--repo", "/a", "entry"], &Value::Null)
            .unwrap();
        let armed = store.show("/a");
        assert_eq!(armed["rules"][0]["status"], "active");
        assert!(armed["rules"][0].get("probation").is_none());
        assert!(store.run(&args, &Value::Null).is_err());
    }

    #[test]
    fn classified_checks_follow_the_browser_word_and_file_rules() {
        for (text, exact) in [
            ("no_patches", false),
            ("no!", true),
            ("Don’t touch", false),
            ("DON'T edit", true),
            ("Nevermind", true),
            ("Do not edit", true),
            ("Notify me", false),
        ] {
            let paths = vec!["src/**/file*.rs"];
            let check = compile(text, &paths);
            assert_eq!(check["method"] == "exact", exact, "{text}");
            assert_eq!(
                check["examples"][0]["action"],
                "Edit src/index.ts/filefile.rs"
            );
            assert_eq!(compile(text, &[])["method"], "judged");
        }
        assert_eq!(slug("☘️"), "rule");
        assert_eq!(slug(&"a".repeat(60)).len(), 48);
    }

    #[test]
    #[ignore = "requires the browser rule traces exported by parity/export-fixtures.mjs"]
    fn recorded_rule_traces() {
        let path = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap())
            .join("session-simulator.json");
        let tape: Value = serde_json::from_slice(&std::fs::read(path).unwrap()).unwrap();
        let mut initial = Store::default();
        for entry in list(&tape["entries"]) {
            let args = list(&entry["args"]);
            if args.len() == 5
                && args[0] == "rules"
                && args[1] == "show"
                && args[2] == "--local"
                && args[3] == "--repo"
            {
                initial.seed(&entry["body"]).unwrap();
                assert_eq!(initial.show(args[4].as_str().unwrap()), entry["body"]);
            }
        }
        assert_eq!(initial.repos.len(), 4);
        let mut seen = std::collections::HashSet::new();
        for trace in list(&tape["ruleTraces"]) {
            let mut store = initial.clone();
            let repo = val(trace, "repo");
            for step in list(&trace["steps"]) {
                let args = list(&step["args"])
                    .iter()
                    .map(|v| v.as_str().unwrap())
                    .collect::<Vec<_>>();
                let command =
                    rune_argv::validate(&args.iter().map(|a| a.to_string()).collect::<Vec<_>>())
                        .unwrap();
                let stdin = step
                    .get("input")
                    .filter(|v| !v.is_null())
                    .map(Value::to_string);
                rune_argv::validate_input(&command, stdin.as_deref()).unwrap();
                // The shipping allowlist treats rules set as mutating even for dry runs.
                assert_eq!(
                    command.mutating,
                    match args[1] {
                        "compile" => args.contains(&"--all"),
                        "set" | "arm" | "confirm-real" => true,
                        verb => panic!("Unexpected operation {verb}"),
                    }
                );
                assert_eq!(&command.argv[..3], ["rules", args[1], "--json"]);
                seen.insert(args[1]);
                if args.contains(&"--personal") {
                    seen.insert("personal");
                }
                if args.contains(&"--dry-run") {
                    seen.insert("dry");
                }
                let out = store.run(&args, &step["input"]);
                if step["result"]["kind"] == "error" {
                    assert_eq!(out.unwrap_err(), step["result"]["message"], "{args:?}");
                } else {
                    assert_eq!(
                        out.unwrap(),
                        step["result"]["body"],
                        "{args:?} {:?}",
                        step["input"]
                    );
                }
                assert_eq!(store.show(repo), step["after"], "{repo}: {args:?}");
            }
        }
        for op in ["set", "compile", "personal", "dry", "confirm-real", "arm"] {
            assert!(seen.contains(op), "no {op} operation in captured traces");
        }
    }
}
