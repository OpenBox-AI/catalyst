//! The dialogs and forms of a window that can change something. Changes are
//! collected here and never run.
use super::*;
use serde_json::{Value, json};

const CHAT: &str = "sref1_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";

fn settle(rt: &mut Runtime<Desktop>) {
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
}
fn tap(rt: &mut Runtime<Desktop>, key: &str) {
    rt.update(|_, tx| tx.scroll_into_view(key));
    settle(rt);
    let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    settle(rt);
}
fn golden(name: &str) -> Value {
    let path = format!(
        "{}/../desktop/src/cli/__fixtures__/{name}.json.golden",
        env!("CARGO_MANIFEST_DIR")
    );
    serde_json::from_slice(&std::fs::read(path).unwrap()).unwrap()
}
/// A page with the browser's own documents, in a window that may change them.
fn window(s: Desktop, section: Section, dark: bool) -> Runtime<Desktop> {
    tall(s, section, dark, 680.)
}
fn tall(mut s: Desktop, section: Section, dark: bool, height: f32) -> Runtime<Desktop> {
    s.go(section);
    s.scope = startup::Route::Ready;
    s.loading = false;
    s.changes.script = Some(Default::default());
    let mut rt = Runtime::new(s, view, (960., height), Env::new(dark, 1.));
    settle(&mut rt);
    rt.update(|s, tx| {
        crate::poll(s, 0., tx);
    });
    settle(&mut rt);
    rt
}
/// Answers every read the page is waiting for.
fn reads(rt: &mut Runtime<Desktop>, doc: Value) {
    let waiting = rt.state.changes.script.as_ref().unwrap().looked.len();
    for _ in 0..waiting {
        let doc = doc.clone();
        rt.update(|s, _| s.seen(vec![Some(doc)]));
    }
    settle(rt);
}

/// Every kind of rule review, as a waiting handover shows it.
fn ready() -> Value {
    json!({
        "transfer_review":{"status":"pending","expires_at":"2026-12-24T03:00:00Z"},
        "pending_handoff":"a".repeat(64),"readiness_complete":true,"readiness_checked_at":"2026-12-24T01:50:00Z",
        "tracked_rules":[{"ref":"R-test","rule_uid":"guide-check","mode":"reminder","outcome":"unverified","acknowledged":true}],
        "retired_violations":[{"source":"repo","ref":"R-original","checked_at":"2026-12-24T01:20:00Z"}],
        "rule_reviews":[
            {"title":"Preserve the schema and keep every existing field in the response.","source":"session","constraint_id":"C-1",
                "count":1,"refs":["R-one"],"outstanding":true,"applicability":"applies","verification":"pending",
                "applies_because":"Requested in this session.","reason":"No evidence yet.","next_step":"Compare both responses."},
            {"title":"Run tests","source":"repo","count":3,"refs":["R-one","R-two","R-three"],"outstanding":false,
                "applicability":"applies","verification":"verified","reason":"All tests passed.","next_step":""},
            {"title":"Review styles","source":"personal","count":1,"refs":["R-four"],"outstanding":true,"applicability":"uncertain",
                "verification":"pending","reason":"It is not clear which files this covers.","next_step":"Say which files it covers."},
            {"title":"Check layout","source":"session","constraint_id":"C-3","count":1,"refs":["R-five"],"outstanding":false,
                "applicability":"not_applicable","verification":"pending","reason":"No interface changes.","next_step":""}]})
}

pub(super) fn render(root: &std::path::Path, mut s: Desktop, case: &str, dark: bool) -> Desktop {
    let scene = case.split('-').next().unwrap();
    let scene = scene.strip_prefix("Changes").unwrap();
    if scene == "Custom" {
        // Only the simulator records every check.
        let mut all = crate::fixtures::simulator(root).unwrap();
        all.go(Section::Settings);
        s.docs = std::mem::take(&mut all.docs);
    }
    let docs = s.docs.clone();
    let mut rt = match scene {
        "Delegate" | "Protective" => {
            let mut rt = window(s, Section::Settings, dark);
            rt.update(|s, _| s.docs = docs);
            settle(&mut rt);
            tap(&mut rt, "setting-local_constraints.autonomous_judging");
            if scene == "Protective" {
                tap(&mut rt, "settings-ask-confirm")
            }
            rt
        }
        "Clear" => {
            let mut rt = window(s, Section::Settings, dark);
            rt.update(|s, _| s.docs = docs);
            tap(&mut rt, "settings-Privacy");
            rt.update(|s, tx| {
                crate::poll(s, 0., tx);
            });
            reads(
                &mut rt,
                json!({"schema_version":1,"kind":"status","data":{"epoch":1,"revision":1}}),
            );
            tap(&mut rt, "usage-clear");
            tap(&mut rt, "usage-clear-typed");
            rt.ime(rune::Ime::Commit("CLEAR".into()));
            settle(&mut rt);
            rt
        }
        "Custom" => {
            let mut rt = window(s, Section::Settings, dark);
            rt.update(|s, _| s.docs = docs);
            tap(&mut rt, "settings-Safety checks");
            tap(&mut rt, "checks-threat_in_tool_call");
            rt
        }
        "VaultKey" | "VaultGithub" | "VaultAws" => {
            let mut rt = window(s, Section::Vault, dark);
            rt.update(|s, _| s.docs = docs);
            settle(&mut rt);
            tap(&mut rt, "add-account");
            reads(&mut rt, golden("vault__templates"));
            match scene {
                "VaultGithub" => tap(&mut rt, "account-kind-github"),
                "VaultAws" => tap(&mut rt, "account-kind-aws"),
                _ => {}
            }
            rt
        }
        "Restore" | "Restored" => {
            let mut rt = window(s, Section::Workspace, dark);
            rt.update(|s, _| crate::workspace::open_restore(s, "3fa9c1d2b4e6"));
            rt.update(|s, _| s.answer(Ok(golden("restore__dry-run"))));
            settle(&mut rt);
            if scene == "Restored" {
                tap(&mut rt, "restore-confirm");
                rt.update(|s, _| s.answer(Ok(golden("restore__restored"))));
            }
            settle(&mut rt);
            rt
        }
        "Runaways" | "RunawaysOff" | "RunawaysNarrow" => {
            let mut rt = tall(s, Section::Resources, dark, 1500.);
            rt.update(|s, _| s.docs = docs);
            settle(&mut rt);
            if scene == "RunawaysOff" {
                tap(&mut rt, "resources-runaway-stop");
            }
            rt
        }
        "RuleIds" | "Handover" | "HandoverOpen" => {
            // The simulator's first chat, so the list, counts and checks are the browser's.
            let mut all = crate::fixtures::simulator(root).unwrap();
            all.go(Section::Workspace);
            let chat = all.docs["sessions"]["sessions"][0]["session_ref"].clone();
            let chat = chat.as_str().unwrap().to_owned();
            all.filters.session = Some(chat.clone());
            all.refresh();
            all.dark = Some(dark);
            let mut rt = Runtime::new(all, view, (960., 1700.), Env::new(dark, 1.));
            settle(&mut rt);
            if scene == "RuleIds" {
                tap(&mut rt, "chat-checks");
                return std::mem::take(&mut rt.state);
            }
            rt.update(|s, _| {
                s.workspace.tour_tab(true);
                let doc = s.docs.get_mut("session_detail").unwrap();
                for (key, value) in ready().as_object().unwrap() {
                    doc[key] = value.clone();
                }
            });
            settle(&mut rt);
            if scene == "HandoverOpen" {
                for part in [
                    "Verified",
                    "Not applicable",
                    "Earlier violations",
                    "Handover technical details",
                ] {
                    tap(&mut rt, &format!("handover-{chat}-{part}"));
                }
            }
            rt
        }
        "Blocks" => {
            let mut rt = window(s, Section::Workspace, dark);
            rt.update(|s, _| {
                s.filters.session = Some(CHAT.into());
                s.workspace.tour_tab(true);
                let chat = json!({"session_id":"one","session_ref":CHAT,"tool":"codex","project_root":"/work"});
                s.docs.insert("sessions", json!({"sessions":[chat]}));
                s.docs.insert("session_detail", json!({"schema_version":1,"session_id":"one",
                    "session_ref":CHAT,"tool":"codex","project_root":"/work","history_gap":"events_dropped",
                    "goal":{"status":"active","text":"Fix login","revision":3,"source":"desktop"},
                    "drift_approval":true,"drift":{"questions":[{"id":"D-1234567890ABCDEF",
                        "question":"Should I also update the billing page?","goal_revision":3,"at":"2026-12-24T01:50:00Z"}]},
                    "constraints":[{"uid":"u1","id":"C-1","text":"Keep the tests","source":"prompt",
                        "released":false,"denial":{"at":"2026-12-24T01:40:00Z","paths":["login_test.go"]}}],
                    "org_blocks":[{"id":"O-1","label":"Never edit generated files","result":"blocked",
                        "path":"gen/api.go","replies":["exception","wrong"],"at":"2026-12-24T01:30:00Z"}]}));
            });
            settle(&mut rt);
            if case.contains("End") {
                rt.update(|_, tx| tx.scroll_into_view("block-send"));
                settle(&mut rt);
            }
            rt
        }
        _ => panic!("unknown scene {scene}"),
    };
    settle(&mut rt);
    std::mem::take(&mut rt.state)
}
