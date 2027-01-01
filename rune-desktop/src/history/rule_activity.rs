//! Rule activity uses the requested page for cards and the first page for
//! their events and quality totals. Suggested commands are display data only.
use super::*;
use crate::{pages::number, theme::secondary_button};
use rune::TextStyle;

#[derive(Default)]
pub(super) struct State {
    marked: HashSet<String>,
    applied: HashSet<String>,
    mark_error: Option<String>,
    apply_error: Option<String>,
}

#[derive(Clone, Copy)]
enum Request<'a> {
    Wrong(&'a str),
    Adjustment(&'a str, &'a str),
}

impl Request<'_> {
    fn matches(self, record: &Value) -> bool {
        let args = list(&record["args"]);
        match self {
            Self::Wrong(id) => {
                !id.is_empty() && record["occurrence_id"] == id && args == ["checks", "wrong", id]
            }
            Self::Adjustment(rule, fix) => {
                if rule.is_empty() || record["rule"] != rule || args != ["config", "set"] {
                    return false;
                }
                setting(fix).is_some_and(|input| record["input"] == input)
            }
        }
    }
}

/// The setting a suggested command stands for. It is never run as written.
fn setting(fix: &str) -> Option<Value> {
    let words = fix.split_whitespace().collect::<Vec<_>>();
    let (key, value) = match words.as_slice() {
        ["openbox", "safety", "preset", name] => ("safety.preset".into(), *name),
        ["openbox", "safety", "set", check, mode] => (format!("safety.checks.{check}"), *mode),
        _ => return None,
    };
    Some(serde_json::json!({"changes":{(key):value}}))
}

fn actions(s: &Desktop) -> Option<&Value> {
    #[cfg(any(test, feature = "fixture-preview"))]
    if !s.closed
        && !s.in_setup
        && !s.loading
        && s.error.is_none()
        && s.reader.is_none()
        && s.nav.current() == Section::Activity
        && s.filters.state.as_deref() == Some("rules")
    {
        return Some(&s.preview.as_ref()?.activity_actions);
    }
    let _ = s;
    None
}
fn recording<'s>(s: &'s Desktop, request: Request<'_>) -> Option<&'s Value> {
    let collection = match request {
        Request::Wrong(_) => "wrong",
        Request::Adjustment(..) => "adjustments",
    };
    let mut matches = list(&actions(s)?[collection])
        .iter()
        .filter(|r| request.matches(r));
    let record = matches.next()?;
    matches.next().is_none().then_some(record)
}
fn reply(record: &Value) -> Result<(), String> {
    let result = &record["result"];
    if result["kind"] == "result" && result["ok"] == true {
        return Ok(());
    }
    Err(result["message"]
        .as_str()
        .unwrap_or("Catalyst couldn’t save this change. Try again.")
        .into())
}
const CHANGE: &str = "rule-feedback";
/// Whether this window can act on the request now.
fn possible(s: &Desktop, request: Request<'_>) -> bool {
    if !s.can_change() {
        return recording(s, request).is_some();
    }
    !s.changes.busy(CHANGE)
        && match request {
            Request::Wrong(id) => !id.is_empty(),
            Request::Adjustment(rule, fix) => !rule.is_empty() && setting(fix).is_some(),
        }
}
fn send(s: &mut Desktop, request: Request<'_>) {
    let (args, input, key, wrong) = match request {
        Request::Wrong(id) => (vec!["checks", "wrong", id], None, id.to_owned(), true),
        Request::Adjustment(rule, fix) => {
            (vec!["config", "set"], setting(fix), rule.to_owned(), false)
        }
    };
    s.change(CHANGE, &args, input, move |s, answer| {
        let result = match answer {
            Ok(doc) if doc["event"] == "result" && doc["ok"] == true => Ok(()),
            Ok(_) => Err("Catalyst couldn’t save this change. Try again.".to_owned()),
            Err(failure) => Err(crate::changes::in_app_words(failure.text())),
        };
        let state = &mut s.history.rule_activity;
        let (done, error) = if wrong {
            (&mut state.marked, &mut state.mark_error)
        } else {
            (&mut state.applied, &mut state.apply_error)
        };
        if result.is_ok() {
            done.insert(key);
        }
        *error = result.err();
    });
}
fn apply(s: &mut Desktop, generation: u64, request: Request<'_>) {
    if s.generation != generation {
        return;
    }
    if s.can_change() {
        if possible(s, request) {
            send(s, request)
        }
        return;
    }
    let Some(record) = recording(s, request) else {
        return;
    };
    let result = reply(record);
    let state = &mut s.history.rule_activity;
    let (done, error, key) = match request {
        Request::Wrong(id) => (&mut state.marked, &mut state.mark_error, id),
        Request::Adjustment(id, _) => (&mut state.applied, &mut state.apply_error, id),
    };
    if result.is_ok() {
        done.insert(key.to_owned());
    }
    *error = result.err();
}

pub(super) fn chip(caption: &str, tone: Option<rune_kit::StateColors>, p: Palette) -> El {
    let (fill, edge, ink) = tone.map_or((p.neutral.bg, p.neutral.border, p.neutral.fg), |tone| {
        (tone.bg, tone.border, tone.fg)
    });
    row()
        .h(24.)
        .px(9.)
        .items_center()
        .radius(12.)
        .fill(fill)
        .border(1., edge)
        .child(label(caption, 12., 500., ink))
}

fn header(s: &Desktop, rule: &Value, index: usize, p: Palette, k: &Kit) -> El {
    let id = val(rule, "rule");
    let name = activity::rule_title(rule);
    let target = id.to_owned();
    let safety = rule["kind"] == "safety";
    let title = control(name, p, move |s| {
        if safety {
            activity::safety(s)
        } else {
            crate::rules::open_rule(s, target.clone())
        }
    })
    .key(format!("rule-title-{index}"))
    .shrink()
    .min_w(0.)
    .child(
        text(name.to_owned())
            .font(TextStyle::new(16., 600.).mono().lh(24.))
            .color(p.foreground)
            .wrap_anywhere(),
    );
    let mut summary = row()
        .items_center()
        .justify_end()
        .gap(8.)
        .flex_wrap()
        .shrink()
        .min_w(0.);
    if rule["noisy"] == true {
        summary = summary.child(chip("Fires often", Some(p.warning), p));
    }
    let fix = val(rule, "fix");
    if s.history.rule_activity.applied.contains(id) {
        summary = summary.child(chip("Applied", None, p).key(format!("rule-applied-{index}")));
    } else if let Some(caption) = activity::suggestion(fix) {
        let enabled = possible(s, Request::Adjustment(id, fix));
        let generation = s.generation;
        let (id, fix) = (id.to_owned(), fix.to_owned());
        let mut button = secondary_button(k, &caption, |b| {
            b.disabled(!enabled).on_press(move |s: &mut Desktop| {
                apply(s, generation, Request::Adjustment(&id, &fix));
            })
        })
        .key(format!("rule-suggestion-{index}"));
        if !enabled {
            button = button.help("Changing checks is unavailable in this read-only build.");
        }
        summary = summary.child(button);
    }
    let reports = activity::reports(rule);
    let n = num(rule, "blocked");
    let caption = if n >= 1000 {
        reports.replacen(&n.to_string(), &number(n), 1)
    } else {
        reports
    };
    row()
        .w_full()
        .items_center()
        .gap(4.)
        .px(24.)
        .py(16.)
        .child(title)
        .child(el().grow(1.))
        .child(
            summary.child(
                text(caption)
                    .font(k.ty.ui)
                    .color(p.muted)
                    .shrink()
                    .min_w(0.)
                    .wrap(),
            ),
        )
}

fn belongs(record: &Value, id: &str) -> bool {
    record["kind"] != "marked_wrong"
        && (record["rule"] == id || val(record, "rule").is_empty() && record["check"] == id)
}

fn event(
    s: &Desktop,
    rule: &Value,
    record: &Value,
    key: String,
    marked: bool,
    p: Palette,
    k: &Kit,
) -> El {
    let kind = val(record, "kind");
    let (caption, tone) = match kind {
        "stopped" => ("Blocked".to_owned(), Some(p.danger)),
        "asked" => ("Asked".into(), Some(p.info)),
        "noted" => ("Warned".into(), Some(p.warning)),
        "restored" => ("Restored".into(), Some(p.success)),
        "promoted" => ("Moved to Block".into(), Some(p.info)),
        "demoted" => ("Moved back to Warn".into(), Some(p.warning)),
        _ => (quality::humanize(kind), None),
    };
    let title = record["text"]
        .as_str()
        .map(str::to_owned)
        .unwrap_or_else(|| {
            quality::humanize(
                record["check"]
                    .as_str()
                    .or_else(|| record["rule"].as_str())
                    .unwrap_or(val(rule, "rule")),
            )
        });
    let primary = if let Some(session) = record["session_ref"].as_str().filter(|id| !id.is_empty())
    {
        let id = session.to_owned();
        control(format!("View {title}"), p, move |s| {
            open(s, id.clone(), None)
        })
        .key(format!("rule-session-{key}"))
    } else {
        row().items_center()
    };
    let mut event = row().w_full().px(24.).h(72.).items_center().gap(8.).child(
        primary
            .h_full()
            .grow(1.)
            .min_w(0.)
            .shrink()
            .gap(12.)
            .child(
                col()
                    .grow(1.)
                    .shrink()
                    .min_w(0.)
                    .gap(2.)
                    .child(
                        text(title)
                            .font(k.ty.ui_medium)
                            .color(p.foreground)
                            .truncate(),
                    )
                    .child(
                        text(time(s, val(record, "at"), true))
                            .font(k.ty.small.lh(18.))
                            .color(p.muted)
                            .truncate(),
                    ),
            )
            .child(chip(&caption, tone, p)),
    );
    let occurrence = val(record, "occurrence_id");
    if !occurrence.is_empty() {
        if marked || s.history.rule_activity.marked.contains(occurrence) {
            event = event.child(chip("Marked wrong", None, p).key(format!("rule-marked-{key}")));
        } else if matches!(kind, "stopped" | "asked" | "noted") {
            let enabled = possible(s, Request::Wrong(occurrence));
            let occurrence = occurrence.to_owned();
            let generation = s.generation;
            let mut button = secondary_button(k, "Wrong?", |b| {
                b.disabled(!enabled).on_press(move |s: &mut Desktop| {
                    apply(s, generation, Request::Wrong(&occurrence));
                })
            })
            .label(format!("Wrong? {}", activity::rule_title(rule)))
            .key(format!("rule-wrong-{key}"));
            if !enabled {
                button = button.help("Reporting is unavailable in this read-only build.");
            }
            event = event.child(button);
        }
    }
    event
}

pub(super) fn body(mut page: El, s: &Desktop, p: Palette, k: &Kit) -> El {
    let base = doc(s, "checks");
    let data = s.docs.get("checks_page").unwrap_or(base);
    let state = &s.history.rule_activity;
    if let Some(message) = state.apply_error.as_ref().or(state.mark_error.as_ref()) {
        page = page.child(
            text(message.clone())
                .font(k.ty.ui)
                .color(p.danger.fg)
                .role("alert")
                .key("rule-activity-error")
                .w_full()
                .radius(10.)
                .px(17.)
                .py(13.)
                .fill(p.error_surface)
                .wrap_anywhere(),
        );
    }
    if list(&data["rules"]).is_empty() {
        page = page.child(
            panel(p)
                .padding(32.)
                .items_center()
                .gap(4.)
                .child(label("No rule activity", 16., 500., p.secondary_text))
                .child(
                    text("When a rule warns, asks or blocks, you’ll see which one and how often.")
                        .font(k.ty.ui)
                        .color(p.muted)
                        .wrap(),
                ),
        );
    }
    let records = list(&base["quality"]["items"]);
    let wrong = records
        .iter()
        .filter(|v| v["kind"] == "marked_wrong")
        .filter_map(|v| v["occurrence_id"].as_str())
        .collect::<HashSet<_>>();
    for (index, rule) in list(&data["rules"]).iter().enumerate() {
        let mut card = panel(p)
            .role("region")
            .label(activity::rule_title(rule))
            .shadow(1., 3., rune::Color::BLACK.alpha(0.09))
            .child(header(s, rule, index, p, k));
        let mut any = false;
        for (i, record) in records
            .iter()
            .filter(|v| belongs(v, val(rule, "rule")))
            .enumerate()
        {
            any = true;
            card = card.child(line(p)).child(event(
                s,
                rule,
                record,
                format!("{index}-{i}"),
                wrong.contains(val(record, "occurrence_id")),
                p,
                k,
            ));
        }
        if !any {
            card = card.child(line(p)).child(
                row().w_full().px(24.).py(12.).child(
                    text(activity::last_line(s, rule))
                        .font(k.ty.small.lh(18.))
                        .color(p.muted)
                        .wrap(),
                ),
            );
        }
        page = page.child(card);
    }
    if num(&data["page"], "pages") > 1 {
        page = page.child(pager(&data["page"], false, p, k));
    }
    page.child(quality::view(s, p, k, &base["quality"]))
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    #[ignore = "requires simulator activity and rule recordings"]
    fn recorded_rule_title_opens_the_matching_editor_on_the_first_click() {
        let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
        let mut state = crate::fixtures::simulator(&root).unwrap();
        state.go(Section::Activity);
        change_tab(&mut state, "rules");
        let index = list(&doc(&state, "checks")["rules"])
            .iter()
            .position(|rule| rule["rule"] == "keep-legacy-api-frozen")
            .unwrap();
        let mut rt =
            rune::Runtime::new(state, crate::view, (960., 680.), rune::Env::new(false, 1.));
        rt.frame(0.);
        let (x, y) = rt.find(&format!("rule-title-{index}")).unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(0.);
        rt.settle_all();
        rt.frame(0.);
        assert_eq!(rt.state.nav.current(), Section::Rules);
        assert!(crate::rules::modal(&rt.state));
        assert!(rt.find("rule-text").is_some());
        assert!(rt.state.reader.is_none());
    }

    fn live() -> Desktop {
        let mut s = Desktop::default();
        s.scope = crate::startup::Route::Ready;
        s.changes.script = Some(Default::default());
        s
    }
    fn press(s: &mut Desktop, request: Request<'_>) {
        let now = s.generation;
        apply(s, now, request)
    }

    #[test]
    fn a_check_marked_wrong_stays_open_until_the_answer_is_saved() {
        let mut s = live();
        press(&mut s, Request::Wrong("occ-1"));
        press(&mut s, Request::Wrong("occ-1"));
        let sent = &s.changes.script.as_ref().unwrap().sent;
        assert_eq!(sent.len(), 1);
        assert_eq!(sent[0].argv, ["checks", "wrong", "--json", "occ-1"]);
        s.answer(Err(crate::runtime::Failure::new("busy", "Try later.")));
        let state = &s.history.rule_activity;
        assert!(state.marked.is_empty());
        assert_eq!(state.mark_error.as_deref(), Some("Try later."));
        press(&mut s, Request::Wrong("occ-1"));
        s.answer(Ok(json!({"schema_version":1,"event":"result","ok":true})));
        let state = &s.history.rule_activity;
        assert!(state.marked.contains("occ-1") && state.mark_error.is_none());
    }

    #[test]
    fn a_suggestion_changes_one_setting_and_nothing_else_is_run() {
        let mut s = live();
        let fix = "openbox safety set uploads monitor";
        press(&mut s, Request::Adjustment("uploads", fix));
        let change = &s.changes.script.as_ref().unwrap().sent[0];
        assert_eq!(change.argv[..2], ["config", "set"]);
        let input: Value = serde_json::from_str(change.input.as_deref().unwrap()).unwrap();
        assert_eq!(
            input,
            json!({"changes":{"safety.checks.uploads":"monitor"}})
        );
        s.answer(Ok(json!({"schema_version":1,"event":"result","ok":true})));
        assert!(s.history.rule_activity.applied.contains("uploads"));
        for other in ["openbox uninstall", "openbox safety set a b c", ""] {
            press(&mut s, Request::Adjustment("uploads", other));
        }
        assert_eq!(s.changes.script.as_ref().unwrap().sent.len(), 1);
    }

    #[test]
    fn recorded_adjustments_require_the_exact_rule_and_changes() {
        let request = Request::Adjustment("uploads", "openbox safety set uploads monitor");
        let mut record = json!({"rule":"uploads","args":["config","set"],"input":{"changes":{"safety.checks.uploads":"monitor"}},"result":{"kind":"result","ok":true}});
        assert!(request.matches(&record));
        assert!(!Request::Adjustment("uploads", "openbox safety set uploads off").matches(&record));
        assert!(
            !Request::Adjustment("another", "openbox safety set uploads monitor").matches(&record)
        );
        assert!(
            !Request::Adjustment("uploads", "openbox safety set uploads monitor extra")
                .matches(&record)
        );
        record["input"]["changes"]["another"] = json!("off");
        assert!(!request.matches(&record));
        assert!(recording(&Desktop::default(), request).is_none());
    }

    #[test]
    fn wrong_binds_the_occurrence_and_requires_success() {
        let request = Request::Wrong("occurrence");
        let result = json!({"kind":"error","code":"failed","message":"Nothing changed."});
        let record = json!({"occurrence_id":"occurrence","args":["checks","wrong","occurrence"],"result":result});
        assert!(request.matches(&record));
        assert!(!Request::Wrong("different").matches(&record));
        assert_eq!(reply(&record), Err("Nothing changed.".into()));
        assert!(reply(&json!({"result":{"kind":"result","ok":false}})).is_err());
        assert!(reply(&json!({"result":{"kind":"document","ok":true}})).is_err());
    }

    #[test]
    fn explicit_rule_takes_priority_over_check_and_feedback_is_only_a_badge() {
        assert!(!belongs(
            &json!({"kind":"stopped","rule":"other","check":"uploads"}),
            "uploads"
        ));
        assert!(!belongs(
            &json!({"kind":"marked_wrong","rule":"uploads"}),
            "uploads"
        ));
        assert!(belongs(
            &json!({"kind":"asked","check":"uploads"}),
            "uploads"
        ));
    }
}
