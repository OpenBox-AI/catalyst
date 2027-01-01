use super::*;
use serde_json::json;

fn item(id: &str, tool: &str, status: &str, execution: &str, minute: u32) -> Value {
    json!({
        "activity_id": id, "kind": "tool", "tool": tool, "status": status,
        "execution": execution, "occurred_at": format!("2026-12-24T09:{minute:02}:00Z"),
        "governance": [], "content_availability": {"input": {"state": "captured"}},
        "preview": "{}",
    })
}
fn turn(ids: &[&str]) -> Value {
    json!({
        "kind": "turn", "activity_ids": ids, "continued_before": false, "continued_after": false,
        "prompt": {"state": "captured", "text": "Fix  the\nparser"}, "entries": [],
        "summary": {"actions": ids.len(), "blocked": 0, "failed": 0, "denied": 0, "stops": 0},
    })
}
fn lens(narrow: Narrow) -> Lens<'static> {
    Lens {
        agent: "Claude Code",
        root: "/work/app",
        narrow,
        query: String::new(),
    }
}
/// Each row in one word, so a whole plan reads at a glance.
fn shape(nodes: &[Node]) -> Vec<String> {
    nodes
        .iter()
        .flat_map(|node| match node {
            Node::Marker(item) => vec![format!("marker {}", field(&item["marker"], "kind"))],
            Node::Turn { head, lines, .. } => {
                std::iter::once(if head.is_some() { "turn" } else { "rest" }.to_owned())
                    .chain(lines.iter().map(|line| match line {
                        Line::Action(a) => a.id().to_owned(),
                        Line::Run(run) => format!("run {}", run.len()),
                        Line::Stop(_) => "stop".into(),
                        Line::Review(_) => "review".into(),
                    }))
                    .collect()
            }
        })
        .collect()
}

#[test]
fn routine_actions_fold_between_the_ones_that_need_a_look() {
    let mut group = turn(&["a", "b", "c", "d", "e"]);
    group["entries"] = json!([
        {"kind": "reply", "at": "2026-12-24T09:09:00Z", "text": "Done"},
        {"kind": "stop", "at": "2026-12-24T09:05:00Z", "reached": true},
    ]);
    let doc = json!({"groups": [group], "items": [
        item("a", "Read", "ok", "succeeded", 1),
        item("b", "Bash", "ok", "succeeded", 2),
        item("c", "Write", "blocked", "prevented", 3),
        item("d", "Read", "ok", "succeeded", 4),
        item("e", "Read", "reminded", "succeeded", 6),
    ]});
    assert_eq!(
        shape(&plan(&doc, &lens(Narrow::None))),
        ["turn", "run 2", "c", "d", "stop", "e"]
    );
    assert_eq!(
        shape(&plan(&doc, &lens(Narrow::Attention))),
        ["turn", "c", "stop"]
    );
    assert_eq!(shape(&plan(&doc, &lens(Narrow::Changes))), ["turn", "c"]);
    assert_eq!(
        shape(&plan(&doc, &lens(Narrow::Filtered { reviews: false }))),
        ["turn", "a", "b", "c", "d", "e"]
    );
}

#[test]
fn a_fold_names_finished_work_and_never_claims_a_call_that_only_came_back() {
    let rows = [
        item("a", "Edit", "ok", "succeeded", 1),
        item("b", "Bash", "ok", "result_received", 2),
        item("c", "Read", "ok", "succeeded", 3),
        item("d", "mcp__ccd_turn__update_plan", "ok", "succeeded", 4),
    ];
    let actions = |rows: &'static [Value]| -> Vec<Action<'static>> {
        rows.iter().map(|i| Action::new(i, "Codex", "")).collect()
    };
    let rows: &'static [Value] = Box::leak(Box::new(rows));
    assert_eq!(
        fold_line(&actions(rows)),
        "4 other actions: editing, running commands, reading and updating its task list"
    );
    let open: &'static [Value] = Box::leak(Box::new([
        item("a", "Read", "ok", "result_received", 1),
        item("b", "Read", "ok", "started", 2),
    ]));
    assert_eq!(fold_line(&actions(open)), "2 other actions: calling tools");
}

#[test]
fn folded_files_are_named_briefly_and_only_for_reads_and_edits() {
    let named = |name: &str, tool: &str| {
        let mut row = item(name, tool, "ok", "succeeded", 1);
        row["preview"] = json!({"file_path": format!("/work/app/src/{name}.rs")})
            .to_string()
            .into();
        row
    };
    let rows = [
        named("a", "Read"),
        named("b", "Edit"),
        named("b", "Edit"),
        named("c", "Read"),
    ];
    let actions: Vec<_> = rows
        .iter()
        .map(|i| Action::new(i, "Codex", "/work/app"))
        .collect();
    assert_eq!(actions[0].target, "src/a.rs");
    assert_eq!(fold_targets(&actions), "a.rs, b.rs +1");
    assert_eq!(fold_targets(&actions[..2]), "a.rs, b.rs");
    let mixed = [named("a", "Read"), named("b", "Bash")];
    let mixed: Vec<_> = mixed.iter().map(|i| Action::new(i, "Codex", "")).collect();
    assert_eq!(fold_targets(&mixed), "");
}

#[test]
fn verbs_separate_what_ran_from_what_was_called_or_tried() {
    for (tool, status, execution, expected) in [
        ("Bash", "ok", "succeeded", "Ran"),
        ("Bash", "failed", "failed", "Ran"),
        ("Edit", "failed", "failed", "Called Edit"),
        ("Edit", "blocked", "prevented", "Tried to edit"),
        ("Bash", "denied", "succeeded", "Tried to run"),
        ("Read", "ok", "not_observed", "Tried to read"),
        ("WebSearch", "ok", "succeeded", "Looked up"),
        (
            "mcp__Claude_Browser__resize_window",
            "warning",
            "succeeded",
            "Claude Browser · resize_window",
        ),
        (
            "mcp__claude_ai_Atlassian_Rovo__search",
            "held",
            "not_observed",
            "Tried to use Atlassian Rovo · search",
        ),
    ] {
        let row = item("a", tool, status, execution, 1);
        assert_eq!(Action::new(&row, "Codex", "").words(), expected, "{tool}");
    }
}

#[test]
fn targets_come_from_the_recorded_input_in_the_order_it_was_written() {
    for (raw, expected) in [
        (r#"{"timeout":5,"command":"ls /work/app/src"}"#, "ls src"),
        (r#"{"width":1440,"height":900}"#, "width 1440 · height 900"),
        (
            r#"{"zoom":1.0,"on":true,"x":1.5,"y":2}"#,
            "zoom 1 · on true · x 1.5",
        ),
        (
            r#"{"items":[{"content":"One"},{},{"content":"Two"}]}"#,
            "One · Two",
        ),
        (r#"{"nested":{"a":1}}"#, ""),
        (r#"{"file_path":"/work/app/a.rs","content":"cut he"#, "a.rs"),
        (r#"{"command":"echo \"hi\"\nls \"#, "echo \"hi\"\nls "),
        (r#"{"command":"make\n"#, "make\n"),
        (r#"{"todos":[{"content":"First thing","sta"#, "First thing"),
        ("[1,2]", "[1,2]"),
        ("plain words", "plain words"),
        ("", ""),
    ] {
        assert_eq!(target(raw, "/work/app/"), expected, "{raw}");
    }
}

#[test]
fn a_preview_of_something_else_is_never_shown_as_the_input() {
    let mut row = item("a", "Bash", "blocked", "prevented", 1);
    row["preview"] = "The rule says no".into();
    row["content_availability"] = json!({"input": {"state": "capture_disabled"}});
    let action = Action::new(&row, "Codex", "");
    assert_eq!(action.target, "");
    assert_eq!(action.input, None);
    assert_eq!(action.notice, Some("Command capture was off."));
    row["content_availability"] =
        json!({"input": {"state": "captured"}, "prompt": {"state": "captured"}});
    assert_eq!(Action::new(&row, "Codex", "").input, None);
}

#[test]
fn each_problem_names_who_decided_it() {
    let check = |source: &str, verdict: &str| json!([{"source": source, "verdict": verdict}]);
    for (status, governance, extra, mark, who) in [
        (
            "blocked",
            check("safety", "deny"),
            json!({}),
            Mark::Safety,
            "Safety check",
        ),
        (
            "blocked",
            check("local_constraints", "deny"),
            json!({}),
            Mark::Rules,
            "This chat’s rules and goal",
        ),
        (
            "halted",
            check("session-halt", "halt"),
            json!({}),
            Mark::Organization,
            "Your organization’s rules",
        ),
        (
            "held",
            check("approval_wait", "hold"),
            json!({}),
            Mark::Approval,
            "Approval",
        ),
        (
            "denied",
            json!([]),
            json!({}),
            Mark::Agent,
            "The agent itself",
        ),
        (
            "failed",
            json!([]),
            json!({}),
            Mark::Command,
            "The command failed",
        ),
        (
            "warning",
            check("catalyst", "allow"),
            json!({"findings": [{"category": "security"}]}),
            Mark::Safety,
            "Safety check",
        ),
        (
            "held",
            json!([]),
            json!({"hold_outcome": {"source": "catalyst"}}),
            Mark::Rules,
            "Your rules and goal",
        ),
        (
            "held",
            json!([]),
            json!({"hold_outcome": {}}),
            Mark::WarnOnly,
            "Catalyst",
        ),
    ] {
        let mut row = item("a", "Bash", status, "prevented", 1);
        row["governance"] = governance;
        for (key, value) in extra.as_object().unwrap() {
            row[key] = value.clone();
        }
        let found = Action::new(&row, "the agent", "").decider.unwrap();
        assert_eq!((found.mark, found.who.as_str()), (mark, who), "{status}");
    }
    let quiet = item("a", "Bash", "ok", "succeeded", 1);
    assert_eq!(Action::new(&quiet, "Codex", "").decider, None);
}

#[test]
fn a_partly_saved_call_asks_for_a_look_unless_it_already_does() {
    let mut row = item("a", "Bash", "ok", "succeeded", 1);
    row["snapshot_partial"] = true.into();
    let shown = status(&row, "Codex").unwrap();
    assert_eq!((shown.short, shown.attention), ("Partly saved", true));
    row["status"] = "failed".into();
    assert_eq!(status(&row, "Codex").unwrap().short, "Failed");
}

#[test]
fn counts_cover_turns_stops_problems_and_distinct_files() {
    let mut group = turn(&["a", "b", "c"]);
    group["summary"] = json!({"actions": 9, "blocked": 2, "failed": 1, "denied": 0, "stops": 1});
    group["entries"] = json!([{"kind": "stop"}, {"kind": "could_not_review"}, {"kind": "reply"}]);
    let edit = |id: &str| {
        let mut row = item(id, "Edit", "ok", "succeeded", 1);
        row["preview"] = json!({"file_path": "same.rs"}).to_string().into();
        row
    };
    let doc = json!({"groups": [group, {"kind": "marker", "activity_ids": ["m"]}], "items": [
        edit("a"), edit("b"), item("c", "Bash", "failed", "failed", 2),
        {"activity_id": "m", "marker": {"kind": "clear"}, "status": "failed"},
    ]});
    assert_eq!(
        counts(&doc, "Codex", ""),
        Counts {
            all: 9,
            attention: 3,
            blocked: 2,
            failed: 1,
            changes: 1
        }
    );
}

#[test]
fn repeated_moments_show_once_until_work_separates_them() {
    let moment =
        |id: &str| json!({"activity_id": id, "marker": {"kind": "instructions", "file": "A.md"}});
    let alone = |id: &str| json!({"kind": "marker", "activity_ids": [id]});
    let doc = json!({
        "groups": [alone("m1"), alone("m2"), turn(&["a"]), alone("m3")],
        "items": [moment("m1"), moment("m2"), item("a", "Read", "ok", "succeeded", 1), moment("m3")],
    });
    assert_eq!(
        shape(&plan(&doc, &lens(Narrow::None))),
        ["marker instructions", "turn", "a", "marker instructions"]
    );
    assert_eq!(shape(&plan(&doc, &lens(Narrow::Changes))), [""; 0]);
}

#[test]
fn an_older_turn_keeps_only_notes_beside_its_loaded_actions() {
    let mut group = turn(&["a"]);
    group["continued_before"] = true.into();
    group["entries"] = json!([
        {"kind": "stop", "at": "2026-12-24T09:01:00Z"},
        {"kind": "could_not_review", "at": "2026-12-24T09:07:00Z", "flagged": 1},
    ]);
    let doc = json!({"groups": [group], "items": [item("a", "Read", "ok", "succeeded", 5)]});
    assert_eq!(
        shape(&plan(&doc, &lens(Narrow::None))),
        ["rest", "a", "review"]
    );
}

#[test]
fn search_keeps_a_turn_whose_prompt_or_reply_matches() {
    let mut group = turn(&[]);
    group["entries"] =
        json!([{"kind": "reply", "at": "2026-12-24T09:01:00Z", "text": "All GREEN"}]);
    let doc = json!({"groups": [group], "items": []});
    let find = |query: &str| {
        let mut lens = lens(Narrow::Search);
        lens.query = query.into();
        shape(&plan(&doc, &lens))
    };
    assert_eq!(find("green"), ["turn"]);
    assert_eq!(find("parser"), ["turn"]);
    assert_eq!(find("absent"), [""; 0]);
}

#[test]
fn prompts_and_summaries_read_on_one_line() {
    let mut group = turn(&["a"]);
    assert_eq!(prompt(&group), ("Fix the parser".into(), true));
    group["prompt"] = json!({"state": "captured", "command": "review", "args": "\"the parser\""});
    assert_eq!(prompt(&group), ("/review the parser".into(), true));
    group["prompt"] = json!({"state": "injected"});
    assert_eq!(
        prompt(&group),
        ("A background task continued the chat".into(), false)
    );
    assert_eq!(summary(&group), "1 action");
    group["summary"] = json!({"actions": 4, "blocked": 1, "failed": 0, "denied": 2, "stops": 1});
    assert_eq!(
        summary(&group),
        "4 actions · 1 blocked · 2 denied · 1 Catalyst stop"
    );
}

#[test]
fn only_the_newest_unanswered_hold_is_pinned() {
    let doc = |status: &str| {
        json!({"items": [
            item("a", "Bash", "held", "not_observed", 1),
            item("b", "Bash", status, "not_observed", 2),
        ]})
    };
    assert_eq!(held(&doc("held"), "Codex", "").unwrap().id(), "b");
    assert!(held(&doc("ok"), "Codex", "").is_none());
    let mut answered = doc("held");
    answered["items"][1]["hold_outcome"] = json!({"retry_execution": "succeeded"});
    assert!(held(&answered, "Codex", "").is_none());
}

/// A row built alone, as a long log builds it, is the row the whole plan has.
#[test]
fn a_row_built_alone_is_the_one_in_the_plan() {
    let item = |n: usize| {
        let marker = n % 9 == 4;
        let mut item = json!({"activity_id":format!("a{n}"),"kind":"tool","tool":(["Bash","Edit","Read"][n % 3]),
            "occurred_at":format!("2026-12-24T09:{:02}:{:02}Z", n / 60, n % 60),
            "status":(if n % 7 == 3 { "blocked" } else { "ok" }),"execution":"succeeded"});
        if marker {
            item["marker"] = json!({"kind":"compact"});
        }
        item
    };
    let items: Vec<_> = (0..60).map(item).collect();
    let groups: Vec<_> = (0..6)
        .map(|g| {
            let ids: Vec<_> = (g * 10..g * 10 + 10).map(|n| format!("a{n}")).collect();
            json!({"kind":"turn","turn_id":format!("t{g}"),"thread_id":"one","activity_ids":ids,
                "entries":[{"kind":"stop","at":format!("2026-12-24T09:00:{:02}Z", g * 9)}],
                "prompt":{"state":"captured","text":format!("Step {g}")},"summary":{},
                "continued_before":g == 0,"continued_after":false})
        })
        .collect();
    let doc = json!({"items":items,"groups":groups});
    for narrow in [
        Narrow::None,
        Narrow::Attention,
        Narrow::Changes,
        Narrow::Search,
    ] {
        let index = Index::new(&doc, "Codex", String::new(), narrow, "step 3".into());
        let lens = Lens {
            agent: "Codex",
            root: "",
            narrow,
            query: "step 3".into(),
        };
        let whole: Vec<_> = plan(&doc, &lens).iter().map(|n| format!("{n:?}")).collect();
        let alone: Vec<_> = index
            .rows
            .iter()
            .map(|row| format!("{:?}", index.node(&doc, row).unwrap()))
            .collect();
        assert!(!whole.is_empty());
        assert_eq!(alone, whole, "{narrow:?}");
    }
    let index = Index::new(&doc, "Codex", String::new(), Narrow::None, String::new());
    let row = index.holding(&doc, "a37").unwrap();
    assert!(row.key.starts_with("turn:one:t3:"), "{}", row.key);
    assert!(index.holding(&doc, "missing").is_none());
}
