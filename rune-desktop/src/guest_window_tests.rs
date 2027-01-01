//! What a guest of the Catalyst app's setup sees and may press.
use crate::{
    Desktop, navigation::Section, recovery, runtime::guest::Standing, startup::Route, view,
};
use rune::{Env, Runtime};
use serde_json::{Value, json};

const OWNER: &str = "Use the Catalyst app for this.";

fn window(section: Section, docs: &[(&'static str, Value)], guest: bool) -> Runtime<Desktop> {
    let mut s = Desktop::default();
    s.scope = Route::Ready;
    s.guest = guest;
    s.nav.go(section);
    s.changes.script = Some(Default::default());
    for (name, doc) in docs {
        s.docs.insert(name, doc.clone());
    }
    let mut rt = Runtime::new(s, view, (1000., 1400.), Env::new(false, 1.));
    settle(&mut rt);
    rt
}
fn settle(rt: &mut Runtime<Desktop>) {
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
}
fn has(rt: &Runtime<Desktop>, words: &str) -> bool {
    let all = rt.elements();
    all.iter()
        .any(|e| !e.exiting && e.text.as_deref().is_some_and(|t| t.contains(words)))
}
fn press(rt: &mut Runtime<Desktop>, words: &str) -> bool {
    let all = rt.elements();
    let place = all
        .iter()
        .find(|e| !e.exiting && e.text.as_deref() == Some(words))
        .map(|e| (e.rect[0] + e.rect[2] / 2., e.rect[1] + e.rect[3] / 2.));
    let Some((x, y)) = place else { return false };
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    settle(rt);
    true
}
fn sent(rt: &Runtime<Desktop>) -> usize {
    rt.state.changes.script.as_ref().unwrap().sent.len()
}
fn vault() -> Value {
    json!({"schema_version":1,"via_app":true,"grants":[],
        "accounts":[{"name":"github","kind":"apikey","usage":{}}],
        "approvals":[{"id":"3c4d5e6f7a8b","state":"pending","expires":"2099-01-01T00:00:00Z",
            "created":"2026-12-26T00:00:00Z","from":"codex",
            "vault":{"account":"github","kind":"apikey","purpose":"Push","minutes":15}}]})
}

#[test]
fn a_guest_reads_the_vault_but_answers_and_changes_nothing_there() {
    let mut rt = window(Section::Vault, &[("vault", vault())], true);
    assert!(has(&rt, OWNER) && has(&rt, "github"));
    for name in ["Deny", "Allow for 15 minutes…", "Add a key"] {
        assert!(press(&mut rt, name), "missing {name}");
        assert_eq!(sent(&rt), 0, "{name}");
        assert!(rt.state.machine_form_closed(), "{name}");
    }
    // Its owner can.
    let mut rt = window(Section::Vault, &[("vault", vault())], false);
    assert!(!has(&rt, OWNER));
    assert!(press(&mut rt, "Deny"));
    assert_eq!(sent(&rt), 1);
}

#[test]
fn a_command_of_the_owner_is_refused_before_it_is_submitted() {
    let mut rt = window(Section::Overview, &[], true);
    rt.update(|s, _| {
        for args in [
            &["resources", "approve", "R-1"][..],
            &["vault", "answer", "3c4d5e6f7a8b", "--approve"],
        ] {
            s.change("owner", args, None, |_, answer| {
                assert_eq!(answer.unwrap_err().text(), OWNER);
            });
        }
        assert_eq!(s.changes.error("owner").unwrap().text(), OWNER);
        s.change("own", &["analytics", "disable"], None, |_, _| {});
    });
    assert_eq!(sent(&rt), 1);
}

#[test]
fn what_the_catalyst_app_has_to_settle_is_said_and_nothing_else_opens() {
    for (standing, title) in [
        (Standing::Upgrading, "Catalyst is updating"),
        (Standing::Unfinished, "Finish setup in the Catalyst app"),
        (Standing::Outdated, "Update the Catalyst app first"),
        (Standing::Newer, "This test app is out of date"),
        (
            Standing::Apart,
            "This isn’t the profile the Catalyst app set up",
        ),
    ] {
        let mut s = Desktop::default();
        s.guest = true;
        s.block_profile(0, Route::Elsewhere(standing));
        assert!(!s.guest && !s.can_change());
        let rt = Runtime::new(
            s,
            |s, cx| recovery::view(s, cx.system_dark(), cx.window_size().0),
            (960., 680.),
            Env::new(false, 1.),
        );
        let mut rt = rt;
        settle(&mut rt);
        assert!(has(&rt, title), "{standing:?}");
        assert!(rt.find("retry-discovery").is_some());
    }
}

#[test]
fn the_appearance_pop_up_shows_its_whole_choice() {
    for dark in [None, Some(false), Some(true)] {
        for system in [false, true] {
            let mut s = Desktop::default();
            s.scope = Route::Ready;
            s.nav.go(Section::Settings);
            s.dark = dark;
            for name in ["status", "config", "safety"] {
                s.docs
                    .insert(name, json!({"schema_version":1,"mode":"standalone"}));
            }
            let mut rt = Runtime::new(s, view, (960., 1400.), Env::new(system, 1.));
            settle(&mut rt);
            let words = match dark {
                None => "System",
                Some(false) => "Light",
                Some(true) => "Dark",
            };
            assert!(has(&rt, words));
            let cut = crate::theme::cut_words(&rt);
            assert!(cut.iter().all(|(shown, _)| shown != words), "{cut:?}");
        }
    }
}
