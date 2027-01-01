//! What is counted, against a host that only writes it down.
use super::*;
use crate::owner::{
    Deed, protect,
    tests::{Window, choosing, working},
};

fn heard(w: &Window) -> Vec<Value> {
    std::mem::take(&mut *w.host.usage.lock().unwrap())
}
fn event(name: &str, props: Value) -> Value {
    json!({"name":name,"props":props})
}
fn screen_event(id: &str) -> Value {
    event("screen_viewed", json!({"screen":id}))
}
fn go(w: &mut Window, section: Section) {
    w.rt.update(move |s, _| s.go(section));
    w.after(1.);
}

#[test]
fn a_window_counts_once_and_each_screen_when_it_is_shown() {
    let mut w = working(Section::Overview);
    let opened = event("app_opened", json!({}));
    assert_eq!(heard(&w), [opened.clone(), screen_event("overview")]);
    w.after(1.);
    assert!(heard(&w).is_empty(), "nothing new is on screen");
    let mut seen = Vec::new();
    for section in crate::navigation::ALL.into_iter().skip(1) {
        go(&mut w, section);
        let all = heard(&w);
        assert_eq!(all.len(), 1, "{section:?}: {all:?}");
        seen.push(all[0]["props"]["screen"].as_str().unwrap().to_owned());
    }
    let expected = [
        "attention",
        "sessions",
        "activity",
        "finops",
        "rules",
        "protection",
        "resources",
        "storage",
        "vault",
        "settings",
    ];
    assert_eq!(seen, expected);
    go(&mut w, Section::Workspace);
    w.rt.update(|s, _| s.filters.session = Some("one".into()));
    w.after(1.);
    assert_eq!(
        heard(&w),
        [screen_event("sessions"), screen_event("session")]
    );
    w.rt.update(|s, _| {
        s.window_closed();
        s.go(Section::Rules)
    });
    w.after(1.);
    assert!(heard(&w).is_empty(), "nobody sees a closed window");
    w.rt.update(|s, _| s.closed = false);
    w.after(1.);
    assert_eq!(heard(&w), [opened, screen_event("rules")]);
}

#[test]
fn setup_and_a_guest_count_no_screen() {
    let mut w = choosing(crate::owner::tests::prerequisites());
    w.after(1.);
    assert!(heard(&w).is_empty());
    let mut w = working(Section::Overview);
    heard(&w);
    w.rt.update(|s, _| {
        crate::owner::disconnect(s);
        s.go(Section::Rules)
    });
    w.after(1.);
    assert!(heard(&w).is_empty());
}

#[test]
fn the_time_in_front_follows_the_keyboard() {
    let mut w = working(Section::Overview);
    for on in [true, true, false, true] {
        w.rt.update(move |s, _| focused(s, on));
        w.after(1.);
    }
    w.rt.update(|s, _| s.window_closed());
    let deeds = w.host.deeds.lock().unwrap();
    let told = deeds.iter().filter(|deed| matches!(deed, Deed::Focus(_)));
    let told: Vec<_> = told.copied().collect();
    assert_eq!(told, [true, false, true, false].map(Deed::Focus));
}

#[test]
fn an_agent_counts_once_the_page_says_it_is_protected() {
    let tool = |governed: bool| json!([{"provider":"muse","installed":true,"governed":governed}]);
    for (before, after, counted) in [
        (false, true, true),
        (false, false, false),
        (true, true, false),
    ] {
        let mut w = working(Section::Agents);
        let tools = tool(before);
        w.rt.update(move |s, _| {
            s.status["tools"] = tools;
            protect::protect(s, "muse")
        });
        w.after(1.);
        heard(&w);
        w.ends("run_cli", json!({"event":"result","ok":true}));
        w.after(1.);
        assert!(heard(&w).is_empty(), "the status was not read again");
        let tools = tool(after);
        w.rt.update(move |s, _| s.status["tools"] = tools);
        w.after(1.);
        let expected = event("agent_protected", json!({"provider":"muse"}));
        let expected = if counted { vec![expected] } else { vec![] };
        assert_eq!(heard(&w), expected, "{before} {after}");
        w.after(1.);
        assert!(heard(&w).is_empty());
    }
}

#[test]
fn a_receipt_counts_when_it_has_loaded() {
    let mut w = working(Section::Costs);
    heard(&w);
    w.rt.update(|s, _| {
        s.filters.cost_item = Some("a".into());
        s.loading = true
    });
    w.after(1.);
    assert!(heard(&w).is_empty());
    for (id, counted) in [("a", 1), ("a", 0), ("b", 1)] {
        w.rt.update(move |s, _| {
            s.filters.cost_item = Some(id.into());
            s.docs.insert("receipt", json!({"kind":"receipt"}));
            s.loading = false
        });
        w.after(1.);
        let all = heard(&w);
        assert_eq!(
            all,
            vec![event("finops_receipt_opened", json!({})); counted]
        );
    }
}
