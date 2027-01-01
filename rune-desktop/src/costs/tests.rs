use super::*;
use serde_json::json;

#[test]
fn currency_preserves_subcent_unknown_and_large_values() {
    assert_eq!(dollars(1), "<$0.01");
    assert_eq!(dollars(10_000_000), "$0.01");
    assert_eq!(dollars(0), "$0.00");
    assert_eq!(dollars(12_345_675_000_000), "$12,345.68");
    assert_eq!(
        work_cost(&json!({"priced_units":0,"unpriced_units":2,"estimated_usd_nanos":45})),
        "—"
    );
    assert_eq!(
        work_cost(&json!({"priced_units":2,"estimated_usd_nanos":1000000000})),
        "$1.00"
    );
}

#[test]
fn a_period_without_tasks_has_no_commits_rather_than_an_unknown_number() {
    assert_eq!(commits_shown(0, &Value::Null).as_deref(), Some("0"));
    assert_eq!(commits_shown(2, &Value::Null), None);
    assert_eq!(commits_shown(2, &json!(3)).as_deref(), Some("3"));
}

#[test]
fn grouping_merges_display_names_and_preserves_all_costs() {
    let mut summary = json!({"projects":{"a":"Shared","b":"Shared"},"groups":[
        {"key":"a","totals":{"estimated_usd_nanos":13}},
        {"key":"b","totals":{"estimated_usd_nanos":15}},
    ]});
    assert_eq!(bars(&summary, "project"), vec![("Shared".to_string(), 28)]);
    let groups = summary["groups"].as_array_mut().unwrap();
    for i in 1..=10 {
        groups.push(json!({"key":format!("p{i}"),"totals":{"estimated_usd_nanos":i}}));
    }
    let rows = bars(&summary, "project");
    assert_eq!(rows.len(), 9);
    assert_eq!(rows.last().unwrap(), &("Other".to_string(), 6));
    assert_eq!(rows.iter().map(|row| row.1).sum::<u64>(), 83);
    assert_eq!(group_name(&summary, "work_type", "unknown"), "General");
    assert_eq!(group_name(&summary, "provider", "muse"), "Muse Code");
}

#[test]
fn custom_dates_are_inclusive_and_capped_to_one_year() {
    assert!(range_problem("2024-01-01", "2024-12-31").is_none());
    assert!(range_problem("2024-01-01", "2025-01-01").is_some());
    assert!(range_problem("2026-12-24", "2026-12-24").is_none());
    assert!(range_problem("2026-12-24", "2026-12-23").is_some());
    assert!(range_problem("2026-02-29", "2026-03-01").is_some());
}

#[test]
fn receipt_separates_measured_cost_from_unattributed_work() {
    let totals = json!({"priced_units":1,"unpriced_units":1,"estimated_usd_nanos":4000000000u64,"estimated_cache_read_usd_nanos":1200000000,"split_recorded_usd_nanos":2000000000});
    assert_eq!(reread(&totals), Some((1_200_000_000, 6000)));
    assert_eq!(percent(6000), "60%");
    assert!(reread(&json!({"split_recorded_usd_nanos":0})).is_none());
    let baseline = json!({"median_usd_nanos":2000000000,"tasks":7,"work_type":"feature"});
    assert_eq!(
        ratio(&totals, &baseline).as_deref(),
        Some("2× · priced so far")
    );
    assert!(ratio(&json!({"priced_units":0}), &baseline).is_none());
    let effort = json!({"by_activity":[{"key":"rework","totals":{"estimated_usd_nanos":1000000000}},{"key":"implement","totals":{"estimated_usd_nanos":3000000000u64}}]});
    assert_eq!(
        activities(&effort),
        [
            ("Building", 3000000000, 7500),
            ("Reworking", 1000000000, 2500)
        ]
    );
}

#[test]
fn receipt_figures_read_as_the_desktop_writes_them() {
    for (tokens, expected) in [
        (
            json!({"input":2_540_000,"output":476_200,"cache_read":4_500_000,"cache_write":460_000}),
            "2.5M in · 476K out · 5M cache",
        ),
        (json!({"input":999,"output":12_000_000}), "999 in · 12M out"),
        (json!({"cache_write":0}), "0 cache"),
        (json!({}), ""),
    ] {
        assert_eq!(token_line(&tokens), expected);
    }
    assert_eq!(
        day_range("2026-12-21T05:00:00Z", "2026-12-24T05:00:00Z"),
        "Dec 21–24"
    );
    assert_eq!(
        day_range("2026-11-30T05:00:00Z", "2026-12-02T05:00:00Z"),
        "Nov 30 – Dec 2"
    );
    assert_eq!(day_range("2026-12-21T05:00:00Z", ""), "Dec 21");
    assert_eq!(
        price_day("llm-prices-20261117-ab").as_deref(),
        Some("Nov 17")
    );
    assert_eq!(price_day("bundled"), None);
    assert_eq!(plural(1, "chat"), "1 chat");
    assert_eq!(plural(1200, "commit"), "1,200 commits");
    assert_eq!(
        typical(&json!({"work_type":"refactor","median_usd_nanos":11_500_000_000u64,"tasks":9})),
        "your typical refactor: $11.50 (the median of 9 similar tasks)"
    );
}

#[test]
fn comparisons_are_coloured_by_the_ratio_shown_and_never_praise_a_partial_cost() {
    let baseline = json!({"median_usd_nanos":1_000_000_000});
    let cost = |nanos: u64, unpriced: u64| json!({"priced_units":1,"unpriced_units":unpriced,"estimated_usd_nanos":nanos});
    for (nanos, unpriced, expected) in [
        (1_040_000_000, 0, Band::Within),
        (1_040_000_000, 2, Band::Plain),
        (2_040_000_000, 0, Band::Plain),
        (2_100_000_000, 0, Band::Far),
        (3_000_000_000, 2, Band::Far),
    ] {
        assert_eq!(band(&cost(nanos, unpriced), &baseline), expected, "{nanos}");
    }
    assert_eq!(band(&cost(1, 0), &Value::Null), Band::Plain);
}

#[test]
fn one_tip_shows_only_when_one_driver_dominates() {
    let reading =
        |nanos: u64| json!({"estimated_cache_read_usd_nanos":nanos,"split_recorded_usd_nanos":100});
    let effort = |rework: u64, unlabelled: u64| json!({"rework_share_bp":rework,"unlabelled_share_bp":unlabelled,"by_activity":[]});
    assert!(
        tip(&reading(51), &Value::Null)
            .unwrap()
            .contains("new chat")
    );
    assert!(
        tip(&reading(50), &effort(2501, 5000))
            .unwrap()
            .contains("redoing")
    );
    assert_eq!(tip(&reading(50), &effort(2501, 5001)), None);
    assert_eq!(tip(&reading(50), &effort(2500, 0)), None);
}

#[test]
fn task_names_validate_the_trimmed_utf8_byte_limit_and_single_line() {
    for (name, error) in [
        ("   ", Some("Enter a name.")),
        ("test\n", Some("Use one line.")),
        ("a\0b", Some("Use one line.")),
        (" Đề xuất ", None),
    ] {
        assert_eq!(task_edit::problem(name), error);
    }
    assert_eq!(task_edit::problem(&"é".repeat(120)), None);
    assert_eq!(
        task_edit::problem(&"é".repeat(121)),
        Some("Use a shorter name.")
    );
}

#[test]
#[ignore = "requires the browser session simulator"]
fn rename_and_complete_a_task_in_one_preview_only() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut s = crate::fixtures::simulator(&root).unwrap();
    let id = s.docs["sessions"]["sessions"][0]["session_ref"]
        .as_str()
        .unwrap()
        .to_owned();
    s.filters.session = Some(id.clone());
    s.refresh();
    crate::workspace::receipts::open(&mut s);
    let original = s.docs["session_items"]["data"]["items"][0].clone();
    let key = format!("actions-{}-trigger", original["id"].as_str().unwrap());
    let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    let tap = |rt: &mut rune::Runtime<Desktop>, key: &str| {
        let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
    };
    tap(&mut rt, &key);
    tap(&mut rt, "task-rename");
    tap(&mut rt, "rename-cancel");
    assert_eq!(rt.state.docs["session_items"]["data"]["items"][0], original);
    tap(&mut rt, &key);
    tap(&mut rt, "task-rename");
    rt.key(rune::KeyEvent {
        key: rune::Key::Command('a'),
        mods: rune::Mods {
            cmd: true,
            ..Default::default()
        },
    });
    rt.frame(0.);
    rt.ime(rune::Ime::Commit("  Reviewed task  ".into()));
    rt.frame(0.);
    tap(&mut rt, "rename-save");
    tap(&mut rt, &key);
    let status = if original["status"] == "completed" {
        "reopened"
    } else {
        "completed"
    };
    tap(&mut rt, &format!("task-{status}"));
    rt.update(|s, _| crate::workspace::receipts::open(s));
    rt.frame(0.);
    let row = &rt.state.docs["session_items"]["data"]["items"][0];
    assert_eq!(row["title"], "Reviewed task");
    assert_eq!(row["status"], status);
    assert!(
        rt.presented(&format!("task-state-{}", original["id"].as_str().unwrap()))
            .is_some()
    );
    assert_eq!(row["totals"], original["totals"]);
    let mut other = crate::fixtures::simulator(&root).unwrap();
    other.filters.session = Some(id);
    other.refresh();
    crate::workspace::receipts::open(&mut other);
    assert_eq!(other.docs["session_items"]["data"]["items"][0], original);
}

#[test]
fn usage_without_a_task_is_shown_and_an_empty_filter_can_be_cleared() {
    let summary = |units: u64, priced: u64| {
        let nanos = 2_000_000_000u64;
        json!({"coding":{"units":units,"priced_units":priced},"projects":[],
            "groups":[{"key":"feature","totals":{"estimated_usd_nanos":nanos}}]})
    };
    let shown = |mut s: Desktop, summary: Value| {
        s.docs.insert("summary", summary);
        let view = |s: &Desktop, _: &mut rune::Cx<Desktop>| {
            let kit = crate::theme::kit(false);
            group_card(s, Palette::new(false), &kit, &s.docs["summary"], 0)
        };
        let mut rt = rune::Runtime::new(s, view, (900., 400.), rune::Env::new(false, 1.));
        rt.frame(0.);
        rt
    };
    let has = |rt: &rune::Runtime<Desktop>, words: &str| {
        let mut all = rt.elements().into_iter();
        all.any(|e| e.text.as_deref() == Some(words))
    };
    let mut s = Desktop::default();
    s.filters.cost_group = GROUPS[2].into();
    // No task has this usage, and it still costs something.
    assert!(has(&shown(s, summary(3, 3)), "$2.00"));
    let unpriced = shown(Desktop::default(), summary(3, 0));
    assert!(has(&unpriced, "This usage isn’t priced yet."));
    let none = shown(Desktop::default(), summary(0, 0));
    assert!(has(&none, "No usage recorded yet.") && !has(&none, "Clear filters"));
    let mut s = Desktop::default();
    s.filters.cost_type = "bugfix".into();
    let filtered = shown(s, summary(0, 0));
    assert!(has(&filtered, "No usage matches these filters.") && has(&filtered, "Clear filters"));
}
