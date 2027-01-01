use super::*;
use serde_json::json;

type Page = rune::Runtime<Desktop>;

/// One of the three pages over a recorded status, with the clock of the recording.
fn page(section: Section, docs: &[(&'static str, &str)], writable: bool) -> Page {
    let mut s = Desktop::default();
    s.go(section);
    s.scope = crate::startup::Route::Ready;
    if writable {
        s.changes.script = Some(Default::default());
    }
    s.machine.fixture_now = timestamp(&json!("2026-12-07T10:00:00Z"));
    for (name, raw) in docs {
        s.docs.insert(name, serde_json::from_str(raw).unwrap());
    }
    s.loading = false;
    let mut rt = rune::Runtime::new(
        s,
        crate::view as fn(&Desktop, &mut rune::Cx<Desktop>) -> rune::El,
        (1200., 2400.),
        rune::Env::new(false, 1.),
    );
    settle(&mut rt);
    rt
}
fn settle(rt: &mut Page) {
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
}
/// Where each enabled button with this name is.
fn enabled(rt: &Page, name: &str) -> Vec<[f32; 4]> {
    rt.elements()
        .into_iter()
        .filter(|e| e.role == "button" && e.focusable && !e.inert && !e.exiting)
        .filter(|e| e.label.as_deref() == Some(name))
        .map(|e| e.rect)
        .collect()
}
fn shows(rt: &Page, text: &str) -> bool {
    rt.elements()
        .iter()
        .any(|e| !e.exiting && e.text.as_deref().is_some_and(|t| t.contains(text)))
}
/// Presses the only enabled button with this name.
fn press(rt: &mut Page, name: &str) {
    let found = enabled(rt, name);
    assert_eq!(found.len(), 1, "enabled buttons named {name}");
    let [x, y, w, h] = found[0];
    rt.pointer_down(x + w / 2., y + h / 2.);
    rt.pointer_up(x + w / 2., y + h / 2.);
    settle(rt);
}
fn sent(rt: &Page) -> Vec<String> {
    let script = rt.state.changes.script.as_ref().unwrap();
    script.sent.iter().map(|c| c.argv.join(" ")).collect()
}
const RESOURCES: &str =
    include_str!("../../../desktop/src/cli/__fixtures__/resources__status.json.golden");

#[test]
fn answering_a_resource_request_sends_it_once_and_waits() {
    let mut rt = page(Section::Resources, &[("resources", RESOURCES)], true);
    press(&mut rt, "Deny");
    let id = rt.state.docs["resources"]["approvals"]
        .as_object()
        .unwrap()
        .keys()
        .next()
        .unwrap()
        .clone();
    assert_eq!(sent(&rt), [format!("resources deny --json {id}")]);
    assert!(enabled(&rt, "Approve").is_empty(), "one change at a time");
    let refusal = crate::runtime::Failure::new("not_running", "OpenBox isn’t running");
    rt.update(|s, _| s.answer(Err(refusal)));
    settle(&mut rt);
    assert_eq!(enabled(&rt, "Approve").len(), 1);
    assert!(shows(&rt, "Catalyst isn’t running"));
}

#[test]
fn stopping_a_program_asks_first_and_cancelling_sends_nothing() {
    let doc: Value = serde_json::from_str(RESOURCES).unwrap();
    let mut only = doc.clone();
    let keep = doc["resources"].as_object().unwrap().iter().next().unwrap();
    only["resources"] = json!({ keep.0: keep.1 });
    let mut rt = page(
        Section::Resources,
        &[("resources", &only.to_string())],
        true,
    );
    rt.update(|s, _| s.docs.get_mut("resources").unwrap()["leaks"] = json!([]));
    settle(&mut rt);
    press(&mut rt, "Stop");
    assert!(sent(&rt).is_empty() && rt.state.machine.ask.is_some());
    press(&mut rt, "Cancel");
    assert!(sent(&rt).is_empty() && rt.state.machine.ask.is_none());
    press(&mut rt, "Stop");
    let (x, y) = rt.find("machine-confirm").unwrap();
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    settle(&mut rt);
    let id = keep.1["id"].as_str().unwrap();
    assert_eq!(sent(&rt), [format!("resources stop --json {id}")]);
    assert!(rt.state.machine.ask.is_some(), "the dialog waits");
    rt.update(|s, _| s.answer(Ok(json!({"schema_version":1,"ok":true}))));
    assert!(rt.state.machine.ask.is_none());
}

#[test]
fn turning_auto_stop_on_asks_and_turning_it_off_does_not() {
    for on in [false, true] {
        let mut doc: Value = serde_json::from_str(RESOURCES).unwrap();
        doc["config"]["dry_run"] = json!(!on);
        let mut rt = page(Section::Resources, &[("resources", &doc.to_string())], true);
        let (x, y) = rt.find("resources-auto-stop").unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        settle(&mut rt);
        assert_eq!(rt.state.machine.ask.is_some(), !on);
        if !on {
            press(&mut rt, "Turn on");
        }
        assert_eq!(
            sent(&rt),
            [format!("resources config --json --dry-run {on}")]
        );
    }
}

const STORAGE: &str =
    include_str!("../../../desktop/src/cli/__fixtures__/storage__status.json.golden");
const VAULT: &str = include_str!("../../../desktop/src/cli/__fixtures__/vault__status.json.golden");

fn press_key(rt: &mut Page, key: &str) {
    let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    settle(rt);
}
fn answer(rt: &mut Page, answer: crate::changes::Answer) {
    rt.update(|s, _| s.answer(answer));
    settle(rt);
}

#[test]
fn storage_applies_only_the_preview_that_was_shown() {
    let id = "20261207T100011Z-00000001";
    let token = "a".repeat(64);
    let preview = json!({"schema_version":1,"action":"empty","key":id,"token":token,
        "bytes":7,"paths":["/work/scratch/notes"],"excluded":[]});
    let mut rt = page(Section::Storage, &[("storage", STORAGE)], true);
    press_key(&mut rt, &format!("storage-empty-{id}"));
    assert_eq!(sent(&rt), [format!("storage preview --json empty {id}")]);
    assert!(rt.state.machine.preview.is_none(), "nothing to confirm yet");
    answer(&mut rt, Ok(preview.clone()));
    assert!(shows(&rt, "/work/scratch/notes"));
    press_key(&mut rt, "storage-review-confirm");
    assert_eq!(
        sent(&rt)[1],
        format!("storage apply --json empty {id} {token}")
    );
    answer(&mut rt, Ok(preview));
    assert!(rt.state.machine.preview.is_none());
    assert_eq!(
        rt.state.machine.notice.as_deref(),
        Some("Delete permanently completed.")
    );
}

#[test]
fn a_storage_preview_of_something_else_is_never_offered() {
    let id = "20261207T100011Z-00000001";
    for wrong in [
        json!({"action":"restore"}),
        json!({"key":"20261207T100011Z-00000002"}),
        json!({"token":"short"}),
        json!({"paths":[1]}),
    ] {
        let mut preview = json!({"schema_version":1,"action":"empty","key":id,
            "token":"a".repeat(64),"bytes":7,"paths":[],"excluded":[]});
        for (name, value) in wrong.as_object().unwrap() {
            preview[name] = value.clone();
        }
        let mut rt = page(Section::Storage, &[("storage", STORAGE)], true);
        press_key(&mut rt, &format!("storage-empty-{id}"));
        answer(&mut rt, Ok(preview));
        assert!(rt.state.machine.preview.is_none());
        assert!(shows(&rt, "Could not verify this preview."), "{wrong}");
    }
}

#[test]
fn keeping_trash_for_less_time_asks_because_it_deletes_sooner() {
    let choose = |choice: &str| {
        let mut rt = page(Section::Storage, &[("storage", STORAGE)], true);
        press_key(&mut rt, "Keep trashed items for-trigger");
        let [x, y, w, h] = rt
            .elements()
            .into_iter()
            .find(|e| !e.exiting && e.text.as_deref() == Some(choice))
            .unwrap_or_else(|| panic!("no choice {choice}"))
            .rect;
        rt.pointer_down(x + w / 2., y + h / 2.);
        rt.pointer_up(x + w / 2., y + h / 2.);
        settle(&mut rt);
        rt
    };
    let longer = choose("2 weeks");
    assert_eq!(sent(&longer), ["storage config --json --retention-days 14"]);
    let mut shorter = choose("3 days");
    assert!(sent(&shorter).is_empty());
    press_key(&mut shorter, "machine-confirm");
    assert_eq!(sent(&shorter), ["storage config --json --retention-days 3"]);
}

#[test]
fn vault_answers_name_the_request_and_removing_an_account_asks_first() {
    let mut rt = page(Section::Vault, &[("vault", VAULT)], true);
    rt.update(|s, _| {
        s.machine.fixture_now = timestamp(&json!("2026-12-07T10:21:00Z"));
    });
    settle(&mut rt);
    press(&mut rt, "Deny");
    assert!(shows(&rt, "Confirm in the macOS prompt"));
    let refused = crate::runtime::Failure::new("not_confirmed", "Nothing was changed");
    answer(&mut rt, Err(refused));
    assert!(shows(&rt, "Nothing was changed"));
    press(&mut rt, "Revoke");
    answer(&mut rt, Ok(json!({"schema_version":1})));
    press(&mut rt, "More for openai");
    press(&mut rt, "Remove…");
    assert_eq!(sent(&rt).len(), 2, "removing waits for the confirmation");
    press_key(&mut rt, "machine-confirm");
    assert_eq!(
        sent(&rt),
        [
            "vault answer --json --deny 3c4d5e6f7a8b",
            "vault revoke --json g0a1b2c3d4e5f",
            "vault account remove --json openai",
        ]
    );
}

#[test]
fn only_the_installed_app_can_answer_a_vault_request() {
    let mut doc: Value = serde_json::from_str(VAULT).unwrap();
    doc["via_app"] = json!(false);
    let mut rt = page(Section::Vault, &[("vault", &doc.to_string())], true);
    rt.update(|s, _| {
        s.machine.fixture_now = timestamp(&json!("2026-12-07T10:21:00Z"));
    });
    settle(&mut rt);
    assert!(enabled(&rt, "Deny").is_empty());
    assert_eq!(enabled(&rt, "Revoke").len(), 1, "access can still be ended");
}

#[test]
fn a_window_that_cannot_change_the_machine_offers_no_enabled_action() {
    let rt = page(Section::Resources, &[("resources", RESOURCES)], false);
    for name in ["Deny", "Approve", "Stop", "Free up", "Restore"] {
        assert!(enabled(&rt, name).is_empty(), "{name}");
    }
}

#[test]
fn time_relative_to_the_same_capture_not_the_host_clock() {
    let now = timestamp(&json!("2026-12-07T10:00:00Z")).unwrap();
    let doc: Value = serde_json::from_str(include_str!(
        "../../../desktop/src/cli/__fixtures__/resources__status.json.golden"
    ))
    .unwrap();
    let pending = list(&doc["approvals"])[0];
    assert!(live(pending, now));
    assert_eq!(relative(&pending["created"], now), "1 min ago");
    assert_eq!(relative(&doc["leaks"][0]["since"], now), "3 h ago");
    assert_eq!(relative(&doc["waiters"][0]["since"], now), "2 min ago");
    assert_eq!(relative(&pending["expires"], now), "in 1 min");
    assert_eq!(remaining(&pending["expires"], now), "1 min left");
    assert_eq!(remaining(&pending["expires"], now + 60000), "0 min left");
}

#[test]
fn account_metadata_does_not_project_secret_fields_or_url_credentials() {
    let doc: Value = serde_json::from_str(include_str!(
        "../../../desktop/src/cli/__fixtures__/vault__status.json.golden"
    ))
    .unwrap();
    assert_eq!(
        summary(&doc["accounts"][0]),
        "contents:write, pull_requests:write · example-co/example-workspace"
    );
    assert_eq!(summary(&doc["accounts"][1]), "https://api.openai.com/v1");
    assert_eq!(summary(&doc["accounts"][2]), "deploy-staging");
    let secret = json!({"kind":"password","material":{"password":"private"},"url":"https://name:private@example.org/login?token=private","username":"tester"});
    assert_eq!(summary(&secret), "tester");
    assert_eq!(
        summary(&json!({"kind":"apikey","api_url":"https://example.org/v1?token=private"})),
        "https://example.org/v1"
    );
    let ask = &doc["approvals"][0]["vault"];
    assert_eq!(
        permission(ask, &doc["accounts"][0]),
        "contents:write on example-co/example-workspace"
    );
    assert!(expiry(ask).contains("within an hour"));
    assert!(delivery(&json!({"kind":"github","reveal":true})).contains("chat history"));
}

#[test]
fn storage_actions_respect_partial_inventories_and_restore_only_items() {
    let mut doc: Value = serde_json::from_str(include_str!(
        "../../../desktop/src/cli/__fixtures__/storage__status.json.golden"
    ))
    .unwrap();
    let mut item = doc["trash"][0].clone();
    assert_eq!(
        trash_actions(&doc, &item),
        ["Restore…", "Remove permanently…"]
    );
    item["restore_only"] = json!(true);
    assert_eq!(trash_actions(&doc, &item), ["Restore…"]);
    doc["incomplete"] = json!(true);
    item["restore_only"] = json!(false);
    assert_eq!(trash_actions(&doc, &item), ["Restore…"]);
    doc["supported"] = json!(false);
    assert!(trash_actions(&doc, &item).is_empty());
}

#[test]
fn recorded_trash_review_requires_an_exact_item_and_has_no_apply_token() {
    let item = json!({"id":"a","original_path":"folder/notes","bytes":14});
    let mut record =
        json!({"action":"restore","key":"a","bytes":14,"paths":["folder/notes"],"excluded":[]});
    assert!(storage::matching(&record, &item, "restore"));
    assert!(!storage::matching(&record, &item, "empty"));
    assert!(!storage::matching(
        &record,
        &json!({"id":"a","original_path":"folder/other","bytes":14}),
        "restore"
    ));
    record["token"] = json!("unexpected");
    assert!(!storage::matching(&record, &item, "restore"));
}

#[test]
#[ignore = "requires an exported browser storage inventory"]
fn recorded_storage_review_cancels_without_mutation() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    let mut s = crate::fixtures::open(&root).unwrap();
    s.go(Section::Storage);
    let original = s.docs["storage"].clone();
    let id = original["trash"]
        .as_array()
        .unwrap()
        .iter()
        .max_by_key(|i| (timestamp(&i["trashed_at"]), num(i, "bytes")))
        .unwrap()["id"]
        .as_str()
        .unwrap();
    let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    rt.frame(0.);
    for action in ["restore", "empty"] {
        let trigger = format!("storage-{action}-{id}");
        for key in [trigger.as_str(), "storage-review-cancel"] {
            let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            rt.frame(1. / 60.);
            rt.settle_all();
            rt.frame(0.);
            assert_eq!(rt.state.machine.review.is_some(), key == trigger);
            assert_eq!(rt.state.docs["storage"], original);
            assert!(rt.state.reader.is_none());
        }
    }
}

/// Presses the topmost enabled button whose name starts with these words.
fn press_first(rt: &mut Page, words: &str) {
    let [x, y, w, h] = rt
        .elements()
        .into_iter()
        .filter(|e| e.role == "button" && e.focusable && !e.inert && !e.exiting)
        .filter(|e| e.label.as_deref().is_some_and(|l| l.starts_with(words)))
        .map(|e| (e.label.as_deref() != Some(words), e.rect))
        .min_by(|a, b| a.0.cmp(&b.0).then(a.1[1].total_cmp(&b.1[1])))
        .map(|(_, rect)| rect)
        .unwrap_or_else(|| panic!("no enabled button named {words}"));
    rt.pointer_down(x + w / 2., y + h / 2.);
    rt.pointer_up(x + w / 2., y + h / 2.);
    settle(rt);
}

#[test]
fn every_resource_button_names_its_own_item() {
    let review =
        include_str!("../../../desktop/src/cli/__fixtures__/resources__review.json.golden");
    let mut restart: Value = serde_json::from_str(RESOURCES).unwrap();
    restart["leaks"][0]["action"] = json!("restart");
    let restart = restart.to_string();
    for (status, menu, button, command) in [
        (
            RESOURCES,
            "",
            "Approve",
            "resources approve --json 0badc0de",
        ),
        (
            RESOURCES,
            "",
            "Leave it",
            "resources leak --json dismiss lk42",
        ),
        (RESOURCES, "", "Stop", "resources leak --json accept lk42"),
        (&restart, "", "Restart", "resources leak --json accept lk42"),
        (
            RESOURCES,
            "",
            "Free up",
            "resources release --json a1b2c3d4",
        ),
        (
            RESOURCES,
            "",
            "Restore",
            "resources restore --json srv:39102",
        ),
        (
            RESOURCES,
            "Actions for iPhone 17",
            "Resume",
            "resources resume --json sim:6F1C2D",
        ),
        (
            RESOURCES,
            "Actions for vite",
            "Keep",
            "resources pin --json srv:48211",
        ),
        (
            RESOURCES,
            "Actions for Docker Desktop",
            "Stop keeping",
            "resources unpin --json vm:docker",
        ),
        (
            RESOURCES,
            "",
            "Wrong",
            "resources review mark --json d8 wrong",
        ),
        (
            RESOURCES,
            "",
            "Right",
            "resources review mark --json d8 right",
        ),
    ] {
        let docs = [("resources", status), ("review", review)];
        let mut rt = page(Section::Resources, &docs, true);
        if !menu.is_empty() {
            press(&mut rt, menu);
        }
        press_first(&mut rt, button);
        assert_eq!(sent(&rt), [command], "{button}");
        let refusal = crate::runtime::Failure::new("refused", "It is already gone");
        answer(&mut rt, Err(refusal));
        assert!(shows(&rt, "It is already gone"), "{button}");
    }
}

#[test]
fn every_storage_action_is_previewed_and_then_applied() {
    let mut doc: Value = serde_json::from_str(include_str!(
        "../../../desktop/src/cli/__fixtures__/storage__status-open.json.golden"
    ))
    .unwrap();
    doc["config"]["cleanup"] = json!(true);
    doc["sessions"][0]["operations"] =
        json!([{"state":"closed","bytes":1},{"state":"retry","bytes":1}]);
    let chat = doc["sessions"][0]["key"].as_str().unwrap().to_owned();
    let open = doc.to_string();
    let item = "20261207T100011Z-00000001".to_owned();
    for (status, button, action, key) in [
        (open.as_str(), "Keep files…", "keep", &chat),
        (&open, "Mark chat finished…", "finish", &chat),
        (&open, "Move temporary files to trash…", "release", &chat),
        (&open, "Retry…", "retry", &chat),
        (
            STORAGE,
            "Restore /tmp/openbox-storage/agent-out",
            "restore",
            &item,
        ),
    ] {
        let mut rt = page(Section::Storage, &[("storage", status)], true);
        press(&mut rt, button);
        assert_eq!(
            sent(&rt),
            [format!("storage preview --json {action} {key}")]
        );
        let token = "a".repeat(64);
        let preview = json!({"schema_version":1,"action":action,"key":key,"token":token,
            "bytes":7,"paths":["/work/scratch/notes"],"excluded":[]});
        answer(&mut rt, Ok(preview));
        press_key(&mut rt, "storage-review-confirm");
        assert_eq!(
            sent(&rt)[1..],
            [format!("storage apply --json {action} {key} {token}")]
        );
    }
}

#[test]
fn cleanup_and_each_warning_limit_send_their_own_setting() {
    let mut off: Value = serde_json::from_str(STORAGE).unwrap();
    off["config"]["cleanup"] = json!(false);
    let off = off.to_string();
    for (status, value) in [(STORAGE, "off"), (off.as_str(), "on")] {
        let mut rt = page(Section::Storage, &[("storage", status)], true);
        press_key(&mut rt, "storage-cleanup");
        assert_eq!(
            sent(&rt),
            [format!("storage config --json --cleanup {value}")]
        );
    }
    let mut rt = page(Section::Storage, &[("storage", &off)], true);
    press(&mut rt, "Turn on");
    assert_eq!(sent(&rt), ["storage config --json --cleanup on"]);

    for (name, choice, flag) in [
        ("Per chat", "2 GB", "--session-gib 2"),
        ("Total usage", "15 GB", "--total-gib 15"),
        ("Critical usage", "50 GB", "--critical-gib 50"),
        ("Disk space below", "20%", "--free-percent 20"),
    ] {
        let mut rt = page(Section::Storage, &[("storage", STORAGE)], true);
        press_key(&mut rt, &format!("{name}-trigger"));
        let [x, y, w, h] = rt
            .elements()
            .into_iter()
            .find(|e| !e.exiting && e.text.as_deref() == Some(choice))
            .unwrap_or_else(|| panic!("no choice {choice}"))
            .rect;
        rt.pointer_down(x + w / 2., y + h / 2.);
        rt.pointer_up(x + w / 2., y + h / 2.);
        settle(&mut rt);
        assert_eq!(sent(&rt), [format!("storage config --json {flag}")]);
    }
}

#[test]
fn allowing_a_vault_request_names_it_and_waits_for_the_system() {
    let mut rt = page(Section::Vault, &[("vault", VAULT)], true);
    rt.update(|s, _| {
        s.machine.fixture_now = timestamp(&json!("2026-12-07T10:21:00Z"));
    });
    settle(&mut rt);
    press_first(&mut rt, "Allow");
    assert_eq!(sent(&rt), ["vault answer --json --approve 3c4d5e6f7a8b"]);
    assert!(shows(&rt, "Confirm in the macOS prompt"));
    assert!(enabled(&rt, "Deny").is_empty(), "one answer at a time");
}

/// One stopped command per state, oldest first, as the CLI lists them.
fn every_state() -> Value {
    let mut doc: Value = serde_json::from_str(RESOURCES).unwrap();
    let waiting = doc["incidents"][1].clone();
    let one = |id: &str, command: &str, state: &str, created: &str| {
        let mut incident = waiting.clone();
        incident.as_object_mut().unwrap().remove("unresolved");
        for (key, value) in [
            ("id", id),
            ("command", command),
            ("state", state),
            ("created", created),
        ] {
            incident[key] = json!(value);
        }
        incident
    };
    doc["incidents"] = json!([
        one("ra01", "npm run seed", "waiting", "2026-12-07T09:58:00Z"),
        one("ra02", "make gen", "trial", "2026-12-07T09:50:00Z"),
        doc["incidents"][2].clone(),
        one("ra05", "node load.js", "allowed", "2026-12-07T09:30:00Z"),
        one("ra06", "bash fork.sh", "blocked", "2026-12-07T09:20:00Z"),
        one("ra08", "npm run images", "resolved", "2026-12-05T10:00:00Z"),
    ]);
    doc
}
fn stopped(doc: &Value) -> Page {
    page(Section::Resources, &[("resources", &doc.to_string())], true)
}

#[test]
fn a_stopped_command_says_who_ran_it_what_it_reached_and_when() {
    let rt = page(Section::Resources, &[("resources", RESOURCES)], true);
    for words in [
        "bash shard.sh",
        "Needs you",
        "billing",
        "stopped twice, last 9 min ago",
        "Reached 163 processes, 151 of them cmd_openbox.bin.",
        "may start up to 400 processes, twice the usual number",
        "Waiting for fix",
        "stopped 50 min ago",
        "Wrote 42.0 GB, with 0.9 GB of disk space left.",
        "The agent ended its turn without fixing it.",
        "Resolved",
        "Reached 13.9 GB of memory.",
    ] {
        assert!(shows(&rt, words), "{words}");
    }
}

#[test]
fn stopped_commands_put_what_needs_an_answer_first_then_the_newest() {
    let rt = stopped(&every_state());
    let mut rows: Vec<_> = rt
        .elements()
        .into_iter()
        .filter_map(|e| Some((e.rect[1], e.text?)))
        .filter(|(_, text)| {
            [
                "npm run seed",
                "make gen",
                "bash shard.sh",
                "node load.js",
                "bash fork.sh",
                "npm run images",
            ]
            .contains(&text.as_str())
        })
        .collect();
    rows.sort_by(|a, b| a.0.total_cmp(&b.0));
    let rows: Vec<_> = rows.into_iter().map(|(_, text)| text).collect();
    assert_eq!(
        rows,
        [
            "bash shard.sh",
            "npm run seed",
            "make gen",
            "node load.js",
            "bash fork.sh",
            "npm run images"
        ]
    );
    for label in ["Trial allowed", "One run allowed", "Kept blocked"] {
        assert!(shows(&rt, label), "{label}");
    }
    assert!(shows(&rt, "stopped 2 days ago"));
}

#[test]
fn a_stopped_command_is_answered_by_its_own_buttons() {
    for (id, name, sends) in [
        ("ra07", "Keep blocked: bash shard.sh", "ra07 block"),
        ("ra07", "Allow one run: bash shard.sh", "ra07 allow"),
        ("ra06", "Allow one run: bash fork.sh", "ra06 allow"),
        ("ra01", "Allow one run: npm run seed", "ra01 allow"),
    ] {
        // One at a time, so that its row is not scrolled out of the list.
        let mut doc = every_state();
        doc["incidents"]
            .as_array_mut()
            .unwrap()
            .retain(|i| i["id"] == id);
        let mut rt = stopped(&doc);
        assert_eq!(
            enabled(&rt, &name.replace("Allow one run", "Keep blocked")).len(),
            usize::from(id == "ra07"),
            "only a command that needs an answer can be kept blocked"
        );
        press(&mut rt, name);
        assert_eq!(sent(&rt), [format!("resources incident --json {sends}")]);
        assert!(enabled(&rt, name).is_empty(), "one change at a time");
    }
    let rt = stopped(&every_state());
    for command in ["make gen", "node load.js", "npm run images"] {
        assert!(enabled(&rt, &format!("Allow one run: {command}")).is_empty());
    }
}

#[test]
fn turning_runaway_protection_off_asks_and_turning_it_on_does_not() {
    for on in [true, false] {
        let mut doc = every_state();
        doc["config"]["runaway_stop"] = json!(on);
        let mut rt = stopped(&doc);
        if !on {
            assert!(shows(
                &rt,
                "The commands below can run again until you turn it on."
            ));
            assert!(
                !shows(&rt, "llow one run"),
                "nothing is held back while off"
            );
        }
        press_key(&mut rt, "resources-runaway-stop");
        assert_eq!(rt.state.machine.ask.is_some(), on);
        if on {
            assert!(shows(&rt, "It could freeze your computer."));
            assert!(sent(&rt).is_empty());
            press(&mut rt, "Turn off");
        }
        assert_eq!(
            sent(&rt),
            [format!("resources config --json --runaway-stop {}", !on)]
        );
    }
}

#[test]
fn a_stopped_resource_service_names_where_to_fix_it() {
    let source = include_str!("../../../desktop/src/screens/Resources.tsx");
    let mut rt = page(Section::Resources, &[], true);
    rt.update(|s, _| s.error = Some(crate::runtime::UNREACHABLE.into()));
    for (windows, title) in [
        (false, "Resource management isn’t running"),
        (true, "Runaway protection isn’t running"),
    ] {
        rt.update(move |s, _| s.windows = windows);
        settle(&mut rt);
        let fix =
            "It’s set up with Catalyst. Open Protection › Diagnostics to fix it, then come back.";
        for words in [title, fix] {
            assert!(shows(&rt, words) && source.contains(words), "{words}");
        }
    }
    rt.update(|s, _| s.error = Some("cli_failed".into()));
    settle(&mut rt);
    assert!(shows(&rt, "Catalyst couldn’t load this page."));
}

#[test]
fn windows_shows_runaway_protection_and_nothing_about_memory() {
    let mut doc = every_state();
    let mut rt = stopped(&doc);
    assert!(shows(&rt, "Runaway protection") && shows(&rt, "What’s using memory"));
    rt.update(|s, _| s.windows = true);
    settle(&mut rt);
    assert!(shows(&rt, "Runaway protection") && shows(&rt, "Allow one run"));
    assert!(shows(&rt, super::resources::WINDOWS));
    let source = include_str!("../../../desktop/src/platform/windows/strings.ts");
    assert!(source.contains(super::resources::WINDOWS));
    for memory in [
        "What’s using memory",
        "Recently stopped",
        "marked wrong",
        "Auto-stop",
    ] {
        assert!(!shows(&rt, memory), "{memory}");
    }
    // An older command-line tool cannot stop such commands.
    doc["config"]
        .as_object_mut()
        .unwrap()
        .remove("runaway_stop");
    assert!(!shows(&stopped(&doc), "Runaway protection"));
    let mut none: Value = serde_json::from_str(RESOURCES).unwrap();
    none.as_object_mut().unwrap().remove("incidents");
    assert!(shows(&stopped(&none), "Nothing has been stopped."));
    let mut left: Value = serde_json::from_str(RESOURCES).unwrap();
    left["incidents"][2]["left"] = json!(true);
    assert!(shows(
        &stopped(&left),
        "Some of its processes are still running."
    ));
}

#[test]
fn a_stopped_program_says_what_it_would_start_without() {
    let mut doc: Value = serde_json::from_str(RESOURCES).unwrap();
    let last = doc["stopped"].as_array().unwrap().last().unwrap().clone();
    let program = |without: Value, blocked: &str| {
        let mut row = last.clone();
        row["resource"]["restart_without"] = without;
        row["resource"]["restart_blocked"] = blocked.into();
        json!([row])
    };
    doc["stopped"] = program(json!(["API_KEY"]), "");
    let one = " Restore starts it without API_KEY. If it needs that, start it yourself.";
    assert!(shows(&stopped(&doc), one));
    doc["stopped"] = program(json!(["A", "B", "C", "D", "E", "F", "G"]), "");
    let more = "without A, B, C, D, E and 2 more. If it needs those,";
    assert!(shows(&stopped(&doc), more));
    let restores = |rt: &rune::Runtime<Desktop>| {
        let all = rt.elements().into_iter();
        all.filter(|e| e.label.as_deref() == Some("Restore"))
            .count()
    };
    assert_eq!(restores(&stopped(&doc)), 1);
    doc["stopped"] = program(json!([]), "no_command");
    let rt = stopped(&doc);
    assert!(shows(&rt, "has no command to start it with"));
    assert_eq!(restores(&rt), 0);
}
