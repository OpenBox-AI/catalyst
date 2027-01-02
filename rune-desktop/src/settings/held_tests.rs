//! Holding settings for the save bar and saving them.
use super::*;
use crate::{runtime::Failure, startup::Route};
use held::Ask;
use serde_json::json;

fn row(key: &str, value: Value) -> Value {
    json!({"key":key,"value":value,"source":"file","read_only":false})
}
fn config(id: &str, values: &[(&str, Value)]) -> Value {
    let rows: Vec<Value> = values.iter().map(|(k, v)| row(k, v.clone())).collect();
    json!({"schema_version":1,"provider":id,"values":rows})
}
fn values() -> Vec<(&'static str, Value)> {
    vec![
        ("mode", json!("standalone")),
        ("multiplayer", json!(true)),
        ("content_capture", json!(true)),
        ("telemetry", json!(true)),
        ("local_constraints.enabled", json!(true)),
        (held::DECIDES, json!(false)),
        ("retention_days", json!(30)),
        (held::PRESET, json!("recommended")),
        ("safety.checks.secret_in_prompt", json!("monitor")),
        ("safety.checks.threat_in_prompt", json!("monitor")),
        ("inference.default.provider", json!("codex")),
        ("inference.default.model", json!("gpt-5.5")),
        ("inference.default.effort", json!("high")),
        ("inference.provider", json!("same")),
        ("inference.model", json!("gpt-5.5")),
        ("inference.effort", json!("high")),
    ]
}
fn page(tab: &str) -> Desktop {
    let mut s = Desktop::default();
    s.go(Section::Settings);
    s.scope = Route::Ready;
    s.loading = false;
    s.settings_tab = tab.into();
    s.changes.script = Some(Default::default());
    let check = |id: &str| {
        json!({"check":id,"mode":"monitor","presets":{"relaxed":{"mode":"off"},
        "recommended":{"mode":"monitor"},"lockdown":{"mode":"enforce"}}})
    };
    s.docs.insert("config", config("codex", &values()));
    s.docs.insert(
        "status",
        json!({"schema_version":1,"mode":"standalone","health":"ok","analytics":{"consent":"granted"},
            "tools":[{"provider":"codex","selected":true},{"provider":"muse","selected":true}]}),
    );
    s.docs.insert(
        "safety",
        json!({"schema_version":1,"preset":"recommended",
            "checks":[check("secret_in_prompt"), check("threat_in_prompt")]}),
    );
    s.docs.insert(
        "options",
        json!({"schema_version":1,"checker_options":[
            {"provider":"claude-code","available":true,"models":[{"model":"claude-opus-5-5","efforts":["default","low","max"]}]},
            {"provider":"codex","available":true,"models":[{"model":"gpt-5.5","efforts":["high","low"]}]},
            {"provider":"muse","available":false,"sign_in":"signed_out","models":[{"model":"muse-1","efforts":[]}]}]}),
    );
    s
}
fn sent(s: &Desktop) -> Vec<(String, Value)> {
    let script = s.changes.script.as_ref().unwrap();
    let input = |c: &crate::runtime::changes::Change| {
        c.input
            .as_deref()
            .map_or(Value::Null, |v| serde_json::from_str(v).unwrap())
    };
    script
        .sent
        .iter()
        .map(|c| (c.argv.join(" "), input(c)))
        .collect()
}
fn ok() -> Value {
    json!({"schema_version":1,"event":"result","ok":true})
}
fn reads(s: &mut Desktop, change: &[(&'static str, Value)]) {
    let mut now = values();
    for (key, value) in change {
        now.iter_mut().find(|(k, _)| k == key).unwrap().1 = value.clone();
    }
    s.seen(vec![Some(config("codex", &now))]);
}

#[test]
fn a_choice_waits_for_save_and_choosing_it_back_is_no_change() {
    let mut s = page("codex");
    held::put(&mut s, "telemetry", json!(false));
    assert!(s.settings.dirty() && sent(&s).is_empty());
    held::put(&mut s, "telemetry", json!(true));
    assert!(!s.settings.dirty());
    held::put(&mut s, "telemetry", json!(false));
    save(&mut s);
    save(&mut s);
    assert_eq!(sent(&s).len(), 1, "saved once");
    assert!(sent(&s)[0].0.starts_with("config set"));
    assert_eq!(
        sent(&s)[0].1,
        json!({"provider":"codex","changes":{"telemetry":false}})
    );
    held::put(&mut s, "telemetry", json!(true));
    assert_eq!(held::shown(&s, "telemetry"), false, "held while it saves");
    s.answer(Ok(ok()));
    reads(&mut s, &[("telemetry", json!(false))]);
    assert!(!s.settings.dirty() && !s.settings.saving());
    assert_eq!(held::shown(&s, "telemetry"), false);
    assert!(s.settings.held.unconfirmed.is_empty());
}

#[test]
fn a_refused_save_keeps_the_choice_and_does_not_leave() {
    let mut s = page("codex");
    held::put(&mut s, "telemetry", json!(false));
    s.go(Section::Activity);
    assert_eq!(s.nav.pending(), Some(Section::Activity));
    save(&mut s);
    assert!(s.settings.saving(), "nothing asks about leaving meanwhile");
    s.answer(Err(Failure::new("not_confirmed", "Nothing was changed")));
    assert_eq!(s.nav.current(), Section::Settings);
    assert_eq!(s.nav.pending(), None);
    assert!(s.settings.dirty() && !s.settings.saving());
    assert_eq!(
        s.settings.held.error.as_deref(),
        Some("Nothing was changed")
    );
}

#[test]
fn a_save_asked_for_on_the_way_out_leaves_once_it_is_done() {
    let mut s = page("codex");
    held::put(&mut s, "telemetry", json!(false));
    s.go(Section::Activity);
    save(&mut s);
    assert_eq!(s.nav.current(), Section::Settings);
    s.answer(Ok(ok()));
    reads(&mut s, &[("telemetry", json!(false))]);
    assert_eq!(s.nav.current(), Section::Activity);
    assert!(!s.settings.dirty());
}

#[test]
fn a_value_that_did_not_take_is_named_with_who_controls_it() {
    let mut s = page("codex");
    held::put(&mut s, "telemetry", json!(false));
    save(&mut s);
    s.answer(Ok(ok()));
    let mut fresh = config("codex", &values());
    for v in fresh["values"].as_array_mut().unwrap() {
        v["source"] = json!("managed");
    }
    s.seen(vec![Some(fresh)]);
    assert_eq!(
        s.settings.held.unconfirmed,
        [
            "Send activity to OpenBox reads On after saving. Your organization controls this setting."
        ]
    );
}

#[test]
fn keeping_records_for_less_time_is_asked_first() {
    let mut s = page("privacy");
    held::put(&mut s, held::RETENTION, json!(7));
    save(&mut s);
    assert!(sent(&s).is_empty());
    assert!(matches!(s.settings.held.ask, Some(Ask::Shorten(7))));
    held::stay(&mut s);
    assert!(s.settings.dirty() && sent(&s).is_empty());
    save(&mut s);
    held::write(&mut s);
    assert_eq!(sent(&s)[0].1["changes"], json!({"retention_days":7}));

    let mut s = page("privacy");
    held::put(&mut s, held::RETENTION, json!(90));
    save(&mut s);
    assert_eq!(sent(&s).len(), 1, "a longer time needs no question");
}

#[test]
fn a_new_model_is_saved_whole_and_checked_first() {
    let mut s = page("codex");
    let (choices, chosen) = held::choices(&s, held::Role::Default);
    let names: Vec<&str> = choices.iter().map(|(_, name)| &**name).collect();
    assert_eq!(names, ["Claude Opus 5.5 · Claude Code", "GPT 5.5 · Codex"]);
    assert_eq!(chosen.as_deref(), Some("codex:gpt-5.5"));
    held::choose_model(&mut s, held::Role::Default, "claude-code:claude-opus-5-5");
    assert_eq!(held::words(&s, "inference.default.effort"), "low");
    save(&mut s);
    assert!(s.settings.held.verifying());
    assert_eq!(
        sent(&s)[0].1,
        json!({"provider":"codex","verify_inference":true,"changes":{
            "inference.default.provider":"claude-code",
            "inference.default.model":"claude-opus-5-5","inference.default.effort":"low"}})
    );

    // This agent's own model is saved as the same agent.
    let mut s = page("codex");
    held::choose_model(&mut s, held::Role::Checker, "claude-code:claude-opus-5-5");
    held::choose_model(&mut s, held::Role::Checker, "codex:gpt-5.5");
    assert_eq!(held::words(&s, "inference.provider"), "same");
    held::put(&mut s, "inference.effort", json!("max"));
    assert!(held::invalid(&s));
    save(&mut s);
    assert!(sent(&s).is_empty());
}

#[test]
fn a_shared_setting_goes_to_every_selected_agent() {
    let mut s = page("");
    held::put(&mut s, "multiplayer", json!(false));
    save(&mut s);
    s.answer(Ok(ok()));
    assert_eq!(
        sent(&s)[1].1,
        json!({"provider":"muse","changes":{"multiplayer":false}})
    );
    s.answer(Err(Failure::new("busy", "busy")));
    assert_eq!(
        s.settings.held.error.as_deref(),
        Some("Agent Sync was saved for Codex but not for Muse Code. Save again to try again.")
    );
    assert!(s.settings.dirty());
}

#[test]
fn agents_that_differ_can_be_set_either_way() {
    let mut s = page("");
    assert!(held::poll(&mut s));
    assert!(!held::poll(&mut s), "read once for each page load");
    s.seen(vec![Some(config("muse", &[("multiplayer", json!(false))]))]);
    let (on, off) = held::mixed(&s, "multiplayer").unwrap();
    assert_eq!((on, off), (vec!["Codex".into()], vec!["Muse Code".into()]));
    held::put(&mut s, "multiplayer", json!(true));
    assert!(
        s.settings.dirty(),
        "the saved value still settles the difference"
    );
}

#[test]
fn a_preset_replaces_unsaved_checks_and_a_group_follows_it() {
    let mut s = page("safety");
    held::put(&mut s, "safety.checks.secret_in_prompt", json!("off"));
    assert!(held::custom(&s));
    held::put(&mut s, held::PRESET, json!("relaxed"));
    assert_eq!(s.settings.count(), 1);
    assert_eq!(
        held::check_mode(&s, "safety.checks.secret_in_prompt"),
        "off"
    );
    assert!(!held::custom(&s));
    held::set_checks(&mut s, &["threat_in_prompt", "missing"], true);
    assert_eq!(
        held::shown(&s, "safety.checks.threat_in_prompt"),
        "monitor",
        "the preset has it off, so on means Warn"
    );
    assert!(held::protective(&s));
}

#[test]
fn app_analytics_has_its_own_command_and_is_read_back() {
    let mut s = page("privacy");
    held::put(&mut s, held::ANALYTICS, json!(false));
    save(&mut s);
    assert!(sent(&s)[0].0.starts_with("analytics disable"));
    s.answer(Ok(ok()));
    let status = s.docs["status"].clone();
    s.seen(vec![Some(status)]);
    assert_eq!(
        s.settings.held.unconfirmed,
        ["Catalyst couldn’t confirm the change to Share app analytics. It’s still on."]
    );
}

#[test]
fn clearing_usage_needs_the_word_and_the_stores_revision() {
    let mut s = page("privacy");
    held::poll(&mut s);
    let usage = json!({"schema_version":1,"kind":"status","data":{"epoch":2,"revision":7}});
    s.seen(vec![Some(usage)]);
    s.settings.held.ask = Some(Ask::Clear);
    s.settings.held.typed = rune::TextEdit::new("clear");
    held::clear(&mut s);
    assert!(sent(&s).is_empty());
    s.settings.held.typed = rune::TextEdit::new("CLEAR");
    held::clear(&mut s);
    let (args, input) = &sent(&s)[0];
    assert!(args.starts_with("finops settings"));
    assert_eq!(input["clear"], true);
    assert_eq!(input["epoch"], 2);
    assert_eq!(input["expected_revision"], 7);
    s.answer(Err(Failure::new("revision_conflict", "It changed.")));
    assert!(s.settings.held.ask.is_some() && !s.settings.held.cleared);
    held::clear(&mut s);
    s.answer(Ok(json!({"schema_version":1,"kind":"settings","data":{}})));
    assert!(s.settings.held.ask.is_none() && s.settings.held.cleared);
}

#[test]
fn a_profile_that_closes_ends_the_save_without_losing_the_choice() {
    let mut s = page("codex");
    held::put(&mut s, "telemetry", json!(false));
    save(&mut s);
    s.block_profile(s.generation, Route::BackupRecovery);
    assert!(s.settings.dirty() && !s.settings.saving());
    save(&mut s);
    assert_eq!(sent(&s).len(), 1);
    assert!(s.settings.held.error.is_some());
}

#[test]
fn personal_use_blocks_clear_harms_and_only_warns_about_the_rest() {
    let mut s = page("safety");
    let checks = s.docs.get_mut("safety").unwrap();
    checks["checks"][0]["check"] = json!("clear_harm");
    let config = s.docs.get_mut("config").unwrap();
    for value in config["values"].as_array_mut().unwrap() {
        if value["key"] == "safety.checks.threat_in_prompt" {
            value["value"] = json!("enforce");
        }
    }
    let mut harm = config["values"][0].clone();
    harm["key"] = json!("safety.checks.clear_harm");
    harm["value"] = json!("enforce");
    config["values"].as_array_mut().unwrap().push(harm);
    assert_eq!(held::check_mode(&s, "safety.checks.clear_harm"), "enforce");
    assert_eq!(
        held::check_mode(&s, "safety.checks.threat_in_prompt"),
        "monitor"
    );
    assert!(!held::only_warns(&s, "safety.checks.clear_harm"));
    s.docs.get_mut("status").unwrap()["mode"] = json!("cloud");
    assert!(!held::only_warns(&s, "safety.checks.threat_in_prompt"));
}

/// Changes the preset, asks for another tab and saves from the question.
fn saved_on_the_way_to(tab: &str, read_back: &str) -> Desktop {
    let mut s = page("safety");
    held::put(&mut s, held::PRESET, json!("relaxed"));
    request_tab(&mut s, tab);
    assert_eq!(s.settings.pending.as_deref(), Some(tab));
    save(&mut s);
    s.answer(Ok(ok()));
    let before = s.generation;
    reads(&mut s, &[(held::PRESET, json!(read_back))]);
    assert_eq!(s.settings_tab, tab);
    assert_eq!(s.generation, before + 1, "the page is read again, once");
    s
}

#[test]
fn saving_on_the_way_to_another_tab_reads_the_page_again() {
    for tab in ["", "privacy", "codex", "muse"] {
        let s = saved_on_the_way_to(tab, "relaxed");
        assert!(!s.settings.dirty() && s.settings.held.unconfirmed.is_empty());
        let s = saved_on_the_way_to(tab, "recommended");
        assert_eq!(
            s.settings.held.unconfirmed,
            ["Safety preset reads recommended after saving."]
        );
    }
}

#[test]
fn a_setting_that_did_not_take_effect_holds_the_way_out() {
    let mut s = page("codex");
    held::put(&mut s, "telemetry", json!(false));
    s.go(Section::Activity);
    save(&mut s);
    s.answer(Ok(ok()));
    reads(&mut s, &[("telemetry", json!(true))]);
    assert_eq!(s.nav.current(), Section::Settings);
    assert_eq!(s.nav.pending(), None);
    assert_eq!(s.settings.held.unconfirmed.len(), 1);
    s.go(Section::Activity);
    assert_eq!(s.nav.current(), Section::Activity, "leaves the next time");

    let mut s = page("codex");
    held::put(&mut s, "telemetry", json!(false));
    s.close_held = true;
    save(&mut s);
    s.answer(Ok(ok()));
    reads(&mut s, &[("telemetry", json!(true))]);
    assert!(!s.close_held, "the window stays open");
}
