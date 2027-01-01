use super::*;
use crate::{help::tours, navigation, view};
use rune::{Env, Runtime};

/// A window over sample data, moved on as an app's own loop would.
struct Walk {
    rt: Runtime<Desktop>,
    now: f64,
    fill: fn(&mut Desktop),
    faults: Vec<String>,
}
impl Walk {
    fn new(s: Desktop, size: (f32, f32), dark: bool, fill: fn(&mut Desktop)) -> Self {
        let mut rt = Runtime::new(s, view, size, Env::new(dark, 1.));
        rt.on_key = Some(crate::key);
        let mut walk = Self {
            rt,
            now: 0.,
            fill,
            faults: Vec::new(),
        };
        walk.settle();
        walk
    }
    fn settle(&mut self) {
        for _ in 0..4 {
            self.now += 0.1;
            let (now, fill) = (self.now, self.fill);
            self.rt.update(|s, tx| {
                fill(s);
                poll(s, now, tx);
            });
            self.rt.frame(1. / 60.);
            self.rt.settle_all();
            self.rt.frame(0.);
        }
    }
    fn press(&mut self, key: &str) {
        let (x, y) = self.rt.find(key).unwrap_or_else(|| panic!("no {key}"));
        self.point(x, y);
    }
    fn point(&mut self, x: f32, y: f32) {
        self.rt.pointer_down(x, y);
        self.rt.pointer_up(x, y);
        self.settle();
        // A step may wait for its control, but not for ever.
        for _ in 0..10 {
            let tour = self.rt.state.help_state.tour.as_ref();
            if tour.is_some_and(|tour| tour.going.is_some()) {
                self.settle();
            }
        }
    }
    fn tour(&self) -> &Tour {
        self.rt.state.help_state.tour.as_ref().expect("a tour")
    }
    fn shown(&self, key: &str) -> Option<Rect> {
        self.rt.presented(key).map(|(rect, _)| rect)
    }
    /// Looks at one step, and says what is wrong with it.
    fn look(&mut self, page: &str, window: (f32, f32)) {
        let step = self.tour().step().clone();
        let mut fault = |what: String| {
            self.faults.push(format!("{page}, {}: {what}", step.title));
        };
        let card = self.rt.presented("help-tour").expect("a card").0;
        let [x, y, w, h] = card;
        if x < EDGE - 1.
            || y < EDGE - 1.
            || x + w > window.0 - EDGE + 1.
            || y + h > window.1 - EDGE + 1.
        {
            fault(format!("the card leaves the window: {card:?}"));
        }
        if step.target.is_empty() {
            return;
        }
        let Some([l, t, tw, th]) = self.rt.presented("tour-stage").map(|(rect, _)| rect) else {
            return fault(format!("nothing on screen for {:?}", step.target));
        };
        if tw < 8. || th < 8. {
            fault(format!("its control is out of sight: {:?}", [l, t, tw, th]));
        }
        let covers = x < l + tw && l < x + w && y < t + th && t < y + h;
        if covers && tw * th < window.0 * window.1 * 0.3 {
            fault(format!(
                "the card {card:?} covers its control {:?}",
                [l, t, tw, th]
            ));
        }
    }
    /// Goes through the tour of a page as a person does.
    fn page(
        &mut self,
        section: Section,
        window: (f32, f32),
        each: impl Fn(&mut Self, usize) -> bool,
    ) -> Vec<String> {
        self.rt.update(|s, _| s.go(section));
        self.settle();
        self.rt
            .update(|s, tx| crate::help::start_tour(s, false, tx));
        self.settle();
        let mut titles = Vec::new();
        while self.rt.state.help {
            let page = format!("{section:?}");
            self.look(&page, window);
            titles.push(self.tour().step().title.clone());
            assert!(titles.len() < 12, "{page} never ends: {titles:?}");
            let (at, all) = self.tour().count();
            if at != titles.len() || at > all {
                self.faults
                    .push(format!("{page}: {at} of {all} at {titles:?}"));
            }
            if !each(self, titles.len()) {
                break;
            }
            let before = titles.len();
            if self.tour().waits_for_click(&self.rt.state) {
                assert!(self.shown("tour-next").is_none());
                let [x, y, w, h] = self.shown("tour-stage").expect("a control");
                self.point(x + (w / 2.).min(120.), y + h / 2.);
                let still = self.rt.state.help && self.tour().step().title == titles[before - 1];
                if still {
                    self.faults.push(format!(
                        "{page}: clicking for {:?} did nothing",
                        titles.last()
                    ));
                    break;
                }
            } else {
                self.press("tour-next");
            }
        }
        titles
    }
}

fn recordings() -> Desktop {
    let root = std::env::var_os("RUNE_SETUP_FIXTURES").unwrap();
    crate::fixtures::open(std::path::Path::new(&root)).unwrap()
}

/// Every step of every page, over the desktop app's own sample data, in both
/// appearances.
#[test]
#[ignore = "reads the recorded pages named by RUNE_SETUP_FIXTURES"]
fn every_step_points_at_something_on_the_recorded_pages() {
    let mut faults = Vec::new();
    for size in [(1200., 860.), (960., 680.), (760., 560.)] {
        for dark in [false, true] {
            for section in navigation::ALL {
                let mut walk = Walk::new(recordings(), size, dark, |_| {});
                let titles = walk.page(section, size, |_, _| true);
                println!("{size:?} {section:?}: {titles:?}");
                faults.extend(
                    walk.faults
                        .iter()
                        .map(|f| format!("{size:?} dark {dark} {f}")),
                );
            }
        }
    }
    assert!(faults.is_empty(), "{}", faults.join("\n"));
}

/// Draws one step without a window on screen.
#[test]
#[ignore = "reads the recorded pages, RUNE_SECTION, RUNE_STEP and RUNE_PNG"]
fn a_picture_of_a_step() {
    let of = |name: &str| std::env::var(name).unwrap();
    let mut all = navigation::ALL.into_iter();
    let section = all.find(|s| s.label() == of("RUNE_SECTION")).unwrap();
    let step: usize = of("RUNE_STEP").parse().unwrap();
    let theme = of("RUNE_THEME");
    let size = (1200., 860.);
    let mut walk = Walk::new(recordings(), size, theme == "dark", |_| {});
    let titles = walk.page(section, size, |_, n| n < step);
    assert_eq!(titles.len(), step, "it has {} steps", titles.len());
    let mut s = std::mem::take(&mut walk.rt.state);
    // The window that draws it brings the control into view once more.
    s.help_state.tour.as_mut().unwrap().arranged = None;
    let file = of("RUNE_PNG");
    let args = ["--theme", &theme, "--snap", &file, "--scale", "1"];
    let args = args.into_iter().chain(["--size", "1200x860", "--settle"]);
    let mut spec = rune::AppSpec::new("Catalyst", size, Desktop::default, view);
    spec.poll = Some(crate::poll);
    crate::theme::configure_fonts(&mut spec);
    rune::App::new(spec)
        .font_smoothing(crate::font_smoothing())
        .args(args.map(str::to_owned))
        .init(move || s)
        .try_run()
        .unwrap();
}

#[test]
fn every_control_of_the_source_is_known_here() {
    let s = Desktop::default();
    for section in navigation::ALL {
        for step in tours::page(section) {
            assert!(!step.target.is_empty(), "{section:?}: {}", step.title);
            // These are named after what is on the page.
            let named = ["attention-open-session", "rules-rule", "rules-rule-judged"];
            for name in &step.target {
                assert!(
                    !keys(&s, name).is_empty()
                        || named.contains(&name.as_str())
                        || name == "getting-started",
                    "{section:?}: {name}"
                );
            }
        }
    }
}

/// Made-up documents for every page, beside the CLI's own samples.
fn sample(s: &Desktop) -> crate::data::Documents {
    use serde_json::{Value, json};
    let cli = |text: &str| serde_json::from_str::<Value>(text).unwrap();
    macro_rules! golden {
        ($name:literal) => {
            cli(include_str!(concat!(
                "../../../desktop/src/cli/__fixtures__/",
                $name,
                ".json.golden"
            )))
        };
    }
    let chat = "sref1_1111111111111111111111111111111111111111111111111111111111111111";
    let row = json!({"session_ref":chat,"session_id":"one","tool":"codex","project_root":"/work/demo","origin":"user",
        "goal":{"text":"Tidy the report","status":"active"},"active_constraints":1,"pending_question":true,
        "updated_at":"2026-12-27T00:00:00Z"});
    let list = json!({"schema_version":1,"page":{"number":1,"pages":1,"total":1,"as_of":"2026-12-27T00:00:00Z"},
        "sessions":[row]});
    let ask = json!({"id":"one","question_id":"Q-1","session_ref":chat,"provider":"codex","kind":"rule",
        "summary":"Review requested change","asked_at":"2026-12-27T00:00:00Z",
        "action":{"type":"answer","session_ref":chat,"question_id":"Q-1"}});
    let mut detail = row.clone();
    detail["schema_version"] = 1.into();
    detail["constraints"] = json!([{"id":"C1","text":"Keep the API"}]);
    detail["questions"] = json!([ask]);
    let money = json!({"priced_units":1,"unpriced_units":0,"estimated_usd_nanos":2_000_000_000_u64,"units":1});
    let task = json!({"id":"work-one","title":"Tidy the report","project":"demo","type":"feature","providers":["codex"],
        "totals":{"coding":money}});
    let finops = |kind: &str, mut data: Value| {
        data["sequence"] = 7.into();
        json!({"schema_version":1,"kind":kind,"data":data})
    };
    let mut status = golden!("status__observed");
    status["mode"] = "standalone".into();
    let finding = json!({"finding_id":"f-1","ts":"2026-12-27T00:00:00Z","tool":"Bash","outcome":"blocked","kind":"safety",
        "rule_id":"dangerous_commands/rm-rf-broad","category":"dangerous_commands","session_ref":chat});
    let mut docs = vec![
        ("status", status),
        ("sessions", list.clone()),
        ("waiting", list.clone()),
        ("on_track", list),
        (
            "peers",
            json!({"schema_version":1,"enabled":true,"repos":[]}),
        ),
        (
            "today",
            json!({"schema_version":1,"blocked":[finding],"allowed":[],"blocked_page":{"number":1,"pages":1,"total":1},
                "allowed_page":{"number":1,"pages":1,"total":0}}),
        ),
        (
            "attention",
            json!({"schema_version":1,"total_items":1,"total_groups":1,"provider_counts":{"codex":1},"page":{"number":1,"pages":1},
                "groups":[{"session_ref":chat,"provider":"codex","project":"demo","project_root":"/work/demo","goal":"Tidy","items":[ask]}]}),
        ),
        (
            "activity",
            json!({"schema_version":1,"groups":[],"page":{"number":1,"pages":1,"total":0}}),
        ),
        (
            "rules",
            json!({"schema_version":1,"mode":"local","read_for":"/work/demo","rules":[
            {"label":"keep-tests","text":"Keep the tests","authority":"repo","method":"judged","status":"active"}]}),
        ),
        ("safety", golden!("safety__show")),
        ("schema", golden!("config__schema")),
        (
            "config",
            json!({"schema_version":1,"provider":"claude-code","values":[]}),
        ),
        ("resources", golden!("resources__status")),
        ("review", golden!("resources__review")),
        ("storage", golden!("storage__status")),
        ("vault", golden!("vault__status")),
    ];
    if s.nav.current() == Section::Costs {
        docs.push((
            "summary",
            finops("summary", json!({"coding":money,"projects":[]})),
        ));
        docs.push(("items", finops("items", json!({"total":1,"items":[task]}))));
        if s.filters.cost_item.is_some() {
            docs.push((
                "receipt",
                finops(
                    "receipt",
                    json!({"item":task,"summary":{"coding":money},"totals":{"coding":money}}),
                ),
            ));
        }
    }
    if s.filters.session.is_some() {
        docs.push(("session_detail", detail));
        docs.push((
            "timeline",
            json!({"schema_version":1,"mode":"list","projection_version":2,"session_ref":chat,"snapshot":"now",
                "items":[],"groups":[],"page":{"next_cursor":"","total":0}}),
        ));
    }
    docs.into_iter().collect()
}

/// Every page has what its tour points at. This one needs no recordings.
#[test]
fn every_page_has_what_its_tour_points_at() {
    let fill = |s: &mut Desktop| {
        s.loading = false;
        s.error = None;
        let docs = sample(s);
        s.docs = docs;
        s.status = s.docs["status"].clone();
    };
    let size = (1200., 860.);
    let mut faults = Vec::new();
    for section in navigation::ALL {
        let mut s = Desktop::default();
        s.scope = crate::startup::Route::Ready;
        s.changes.script = Some(Default::default());
        let mut walk = Walk::new(s, size, false, fill);
        let titles = walk.page(section, size, |_, _| true);
        println!("{section:?}: {titles:?}");
        let source = tours::page(section);
        for step in source.iter().filter(|step| !step.optional) {
            if !titles.contains(&step.title) {
                faults.push(format!("{section:?}: {} was never shown", step.title));
            }
        }
        faults.append(&mut walk.faults);
    }
    assert!(faults.is_empty(), "{}", faults.join("\n"));
}

#[test]
fn a_tour_can_be_left_and_gives_the_keyboard_back() {
    let fill = |s: &mut Desktop| {
        s.loading = false;
        let docs = sample(s);
        s.docs = docs;
    };
    let key = |walk: &mut Walk, key| {
        let mods = Default::default();
        walk.rt.key(KeyEvent { key, mods });
        walk.settle();
    };
    let mut s = Desktop::default();
    s.scope = crate::startup::Route::Ready;
    let mut walk = Walk::new(s, (1200., 860.), false, fill);
    for leave in ["tour-skip", "tour-close", "tour-shade-bottom", ""] {
        walk.rt
            .update(|s, tx| crate::help::start_tour(s, false, tx));
        walk.settle();
        assert_eq!(walk.tour().index, 0);
        // The arrow keys move like Next and Back, and Back stops at the start.
        key(&mut walk, Key::Left);
        assert_eq!(walk.tour().index, 0);
        key(&mut walk, Key::Right);
        assert!(walk.tour().index > 0 && walk.shown("tour-back").is_some());
        key(&mut walk, Key::Left);
        assert_eq!(walk.tour().index, 0);
        match leave {
            "" => key(&mut walk, Key::Escape),
            name => walk.press(name),
        }
        assert!(!walk.rt.state.help && walk.shown("tour-stage").is_none());
        assert_eq!(walk.rt.presented_focus_key(), Some("nav-Help"), "{leave}");
    }
}

#[test]
fn the_card_is_beside_its_control_and_inside_the_window() {
    let window = (1000., 700.);
    let size = (320., 180.);
    let at = |target, side| place(Some(target), side, size, window);
    let middle = [400., 300., 100., 40.];
    assert_eq!(at(middle, Side::Left), (68., 300.));
    assert_eq!(at(middle, Side::Right), (512., 300.));
    assert_eq!(at(middle, Side::Top), (400., 108.));
    assert_eq!(at(middle, Side::Bottom), (400., 352.));
    // Where its side has no room, it takes the opposite one.
    assert_eq!(at([20., 300., 100., 40.], Side::Left), (132., 300.));
    assert_eq!(at([400., 640., 100., 40.], Side::Bottom), (400., 448.));
    // It is pushed back inside along its control.
    assert_eq!(at([900., 100., 90., 40.], Side::Bottom), (664., 152.));
    // A control as large as the page has it in its corner.
    assert_eq!(at([0., 0., 1000., 700.], Side::Left), (664., 504.));
    assert_eq!(place(None, Side::Left, size, window), (340., 260.));
}

#[test]
fn only_a_finished_tour_of_a_chat_counts_as_finished() {
    use serde_json::{Value, json};
    let fill = |s: &mut Desktop| {
        s.loading = false;
        s.error = None;
        let docs = sample(s);
        s.docs = docs;
    };
    let host = std::sync::Arc::new(crate::owner::tests::Scripted::default());
    let mut s = Desktop::default();
    s.scope = crate::startup::Route::Ready;
    s.owner = crate::owner::State::with(host.clone());
    s.go(Section::Workspace);
    let docs = sample(&s);
    let chat = docs["sessions"]["sessions"][0]["session_ref"].as_str();
    s.filters.session = Some(chat.expect("a chat").to_owned());
    let mut walk = Walk::new(s, (1200., 860.), false, fill);
    let counted = || std::mem::take(&mut *host.usage.lock().unwrap());
    let event = |name: &str, props: Value| json!({"name":name,"props":props});
    let start = |walk: &mut Walk| {
        walk.rt
            .update(|s, tx| crate::help::start_tour(s, false, tx));
        walk.settle();
        let begun = event("tutorial_begin", json!({"entry_point":"help"}));
        assert_eq!(counted(), [begun]);
    };
    start(&mut walk);
    walk.press("tour-close");
    assert!(!walk.rt.state.help && counted().is_empty());
    for run in ["first", "replay"] {
        start(&mut walk);
        for _ in 0..12 {
            if !walk.rt.state.help {
                break;
            }
            // One step waits for its tab, and one for a practice answer.
            let tour = walk.tour();
            walk.press(if tour.waits_for_click(&walk.rt.state) {
                "checks-timeline"
            } else if tour.step().practice && tour.practice.is_none() {
                "practice-block"
            } else {
                "tour-next"
            })
        }
        assert!(!walk.rt.state.help, "stays at {}", walk.tour().step().title);
        let done = json!({"entry_point":"help","run":run});
        assert_eq!(counted(), [event("tutorial_complete", done)]);
    }
}
