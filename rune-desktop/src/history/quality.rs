//! The quality totals and event rows are always from the first review page.
use super::rule_activity::chip;
use super::*;
use crate::pages::number;
use rune::TextStyle;
const FILTERS: [&str; 6] = [
    "all",
    "stopped",
    "asked",
    "marked_wrong",
    "restored",
    "changes",
];
const LABELS: [&str; 6] = [
    "All",
    "Stopped",
    "Asked",
    "Marked wrong",
    "Restored",
    "Changes",
];

pub(super) fn filtered(q: &Value, index: usize) -> impl Iterator<Item = &Value> {
    let filter = FILTERS.get(index).copied().unwrap_or("all");
    list(&q["items"]).iter().filter(move |item| {
        let kind = val(item, "kind");
        filter == "all"
            || if filter == "changes" {
                matches!(kind, "promoted" | "demoted")
            } else {
                kind == filter
            }
    })
}
pub(super) fn share(n: u64, total: u64) -> String {
    if total == 0 {
        return "0".into();
    }
    let percent = (n as u128 * 100 + total as u128 / 2) / total as u128;
    format!("{} ({percent}%)", number(n))
}
pub(crate) fn humanize(s: &str) -> String {
    let name = s
        .split(['_', '.', '-', '/'])
        .filter(|part| !part.is_empty())
        .collect::<Vec<_>>()
        .join(" ");
    let mut chars = name.trim().chars();
    let Some(head) = chars.next() else {
        return String::new();
    };
    format!("{}{}", head.to_uppercase(), chars.as_str())
}
fn caption(v: &str) -> String {
    match v {
        "stopped" => "Stopped".into(),
        "asked" => "Asked".into(),
        "marked_wrong" => "Marked wrong".into(),
        "restored" => "Restored".into(),
        "noted" => "Warned".into(),
        "promoted" => "Made stricter".into(),
        "demoted" => "Made looser".into(),
        "all" => "All actions".into(),
        "org_policy" => "Organization policy".into(),
        "observation" => "File changes".into(),
        "result-safety" => "Agent results".into(),
        other => humanize(other),
    }
}
fn columns(values: &[&str], p: Palette, header: bool) -> El {
    let mut out = row().w_full().role("row").gap(8.).px(24.).py(12.);
    for value in values {
        out = out.child(
            label(
                *value,
                12.,
                if header { 600. } else { 400. },
                if header { p.muted } else { p.foreground },
            )
            .w(0.)
            .grow(1.)
            .min_w(0.)
            .wrap_anywhere()
            .role(if header { "columnheader" } else { "cell" }),
        )
    }
    out
}
fn figures(activity: &Value, p: Palette) -> El {
    let window = &activity["window"];
    let days = num(window, "days");
    let from = val(window, "from").chars().take(10).collect::<String>();
    let mut coverage = format!(
        "Covers {days} {} since {from}.",
        if days == 1 { "day" } else { "days" }
    );
    if window["short"] == true {
        coverage += &format!(
            " Catalyst keeps {} days of history, so this shows {days} of the {} days you picked.",
            num(window, "retained_days"),
            num(window, "requested_days")
        )
    }
    let mut result = col()
        .w_full()
        .gap(8.)
        .py(16.)
        .child(label("Actions by check group", 14., 600., p.foreground).px(24.))
        .child(label(coverage, 12., 400., p.muted).px(24.).wrap());
    if let Some(gaps) = activity["gaps"].as_object().filter(|g| !g.is_empty()) {
        result =
            result.child(label("Checks that could not finish", 14., 500., p.foreground).px(24.));
        for (kind, value) in gaps {
            if let Some(n) = value.as_u64() {
                result = result.child(
                    label(
                        format!("{} · {}", caption(kind), number(n)),
                        14.,
                        400.,
                        p.secondary_text,
                    )
                    .px(24.),
                )
            }
        }
    }
    let mut table = col()
        .role("table")
        .label("Actions by check group")
        .w_full()
        .child(columns(
            &[
                "Group",
                "Actions checked",
                "Allowed quietly",
                "Warned",
                "Stopped",
            ],
            p,
            true,
        ));
    for g in list(&activity["groups"]) {
        let n = num(g, "checked");
        table = table.child(line(p)).child(columns(
            &[
                &caption(val(g, "group")),
                &number(n),
                &share(num(g, "nothing_said"), n),
                &share(num(g, "noted"), n),
                &share(num(g, "held"), n),
            ],
            p,
            false,
        ));
    }
    result = result.child(table).child(
        label(
            "Allowed quietly: the action went ahead without a warning.",
            12.,
            400.,
            p.muted,
        )
        .px(24.)
        .wrap(),
    );
    if !list(&activity["rules"]).is_empty() {
        let flag = &activity["flag"];
        let hint = format!(
            "Hints help you tune a rule; they don’t change anything. “Often undecided” means the rule couldn’t decide on {}% or more of at least {} actions. “Repeated” means it stopped the same action twice in one chat.",
            num(flag, "undecided_percent"),
            num(flag, "min_evaluated")
        );
        let mut table = col().role("table").label("Hints").w_full().child(columns(
            &["Rule", "Checked", "Undecided", "Repeated", "Hint"],
            p,
            true,
        ));
        for rule in list(&activity["rules"]) {
            let count = |key| number(num(rule, key));
            let mut undecided = count("undecided");
            if num(rule, "undecided") > 0 {
                undecided += &format!(
                    "\nthen {} passed, {} asked, {} blocked",
                    count("undecided_passed"),
                    count("undecided_asked"),
                    count("undecided_blocked")
                );
            }
            let mut labels = Vec::new();
            if rule["often_undecided"] == true {
                labels.push("Often undecided");
            }
            if num(rule, "repeated") > 0 {
                labels.push("Repeated");
            }
            table = table.child(line(p)).child(columns(
                &[
                    &format!(
                        "{}\n{}",
                        humanize(val(rule, "rule")),
                        humanize(val(rule, "check"))
                    ),
                    &count("evaluated"),
                    &undecided,
                    &count("repeated"),
                    &labels.join(" · "),
                ],
                p,
                false,
            ));
        }
        result = result
            .child(line(p))
            .child(label("Hints", 14., 500., p.foreground).px(24.))
            .child(label(hint, 12., 400., p.muted).wrap().px(24.))
            .child(table);
    }
    result
}

fn metrics(q: &Value, p: Palette, k: &Kit) -> El {
    let counters = [
        ("calls_checked", "Actions checked"),
        ("stopped", "Stopped"),
        ("asked", "Asked"),
        ("noted", "Warned"),
        ("marked_wrong", "Marked wrong"),
        ("restored", "Restored"),
    ]
    .into_iter()
    .filter(|(key, _)| *key != "noted" || num(q, key) > 0)
    .collect::<Vec<_>>();
    let mut stats = col().w_full().gap(16.);
    for group in counters.chunks(3) {
        let mut line = row().w_full().gap(24.);
        for (key, name) in group {
            line = line.child(
                col()
                    .w(0.)
                    .grow(1.)
                    .min_w(0.)
                    .gap(8.)
                    .child(text(*name).font(k.ty.ui).color(p.muted).wrap())
                    .child(
                        text(number(num(q, key)))
                            .font(TextStyle::new(24., 600.).mono().lh(32.))
                            .color(p.foreground),
                    ),
            );
        }
        for _ in group.len()..3 {
            line = line.child(el().w(0.).grow(1.));
        }
        stats = stats.child(line);
    }
    let mut changes = row().items_center().gap(8.).flex_wrap();
    if num(q, "promoted") > 0 || num(q, "demoted") > 0 {
        for (key, tone) in [("promoted", p.info), ("demoted", p.warning)] {
            let n = num(q, key);
            if n > 0 {
                let name = format!(
                    "{} check{} {}",
                    number(n),
                    if n == 1 { "" } else { "s" },
                    caption(key).to_lowercase()
                );
                changes = changes.child(chip(&name, Some(tone), p));
            }
        }
        stats = stats.child(changes);
    }
    stats
}

fn filters(s: &Desktop, p: Palette, k: &Kit) -> El {
    let mut group = row()
        .padding(3.)
        .gap(2.)
        .radius(8.)
        .border(1., p.border)
        .fill(crate::theme::group_fill(k, p))
        .flex_wrap()
        .focus_group()
        .role("radiogroup")
        .label("Show rows");
    for (index, title) in LABELS.into_iter().enumerate() {
        let selected = index == s.history.show;
        let mut button = Button::new(title)
            .variant(ButtonVariant::Ghost)
            .control_size(ControlSize::Small)
            .label_with(move |_, _| {
                text(title)
                    .font(TextStyle::new(14., 600.).lh(20.))
                    .color(if selected { p.foreground } else { p.muted })
            })
            .on_press(move |s: &mut Desktop| s.history.filter(index))
            .build(k)
            .key(format!("quality-{index}"))
            .role("radio")
            .checked(selected)
            .focus_selected(selected)
            .press_on_return()
            .on_key(move |s: &mut Desktop, event: &KeyEvent, tx| {
                let Some(next) = tab_target(event.key.clone(), index, LABELS.len()) else {
                    return false;
                };
                s.history.filter(next);
                tx.focus_when_shown(format!("quality-{next}"), true);
                true
            });
        if selected {
            button = button
                .fill(p.card)
                .shadow(1., 2., rune::Color::BLACK.alpha(0.05));
        }
        group = group.child(button);
    }
    row().w_full().child(group.shrink().min_w(0.))
}

fn table_line() -> El {
    row()
        .w_full()
        .px(24.)
        .py(12.)
        .gap(12.)
        .items_center()
        .role("row")
}
fn table_header(p: Palette, chats: bool) -> El {
    let cell = |name| {
        text(name)
            .font(TextStyle::new(12., 500.).lh(18.))
            .color(p.muted)
            .role("columnheader")
    };
    table_line()
        .fill(p.sunken)
        .child(cell("Time").w(131.).shrink())
        .child(
            cell("What happened")
                .w(if chats { 137. } else { 130. })
                .shrink(),
        )
        .child(cell("Check").grow(1.))
        .child(
            el().role("columnheader")
                .label("Chat")
                .w(if chats { 66. } else { 0. }),
        )
}
fn table_row(s: &Desktop, record: &Value, index: usize, p: Palette, k: &Kit, chats: bool) -> El {
    let kind = val(record, "kind");
    let label = caption(kind);
    let tone = match kind {
        "stopped" | "demoted" => Some(p.warning),
        "asked" | "promoted" => Some(p.info),
        "restored" => Some(p.success),
        _ => None,
    };
    let at = time(s, val(record, "at"), true);
    let mut line = table_line()
        .child(
            text(at.clone())
                .font(k.ty.small.lh(18.))
                .color(p.muted)
                .w(131.)
                .shrink()
                .wrap()
                .role("cell"),
        )
        .child(
            row()
                .w(if chats { 137. } else { 130. })
                .shrink()
                .role("cell")
                .child(chip(&label, tone, p)),
        );
    // The trailing cell and the text column each have 24 points of
    // horizontal inset; the row already contributes a 12 point gap.
    let mut desc = col().min_w(0.).grow(1.).shrink().mr(36.).role("cell");
    let check = val(record, "check");
    let rule = val(record, "rule");
    let title = if check.is_empty() { rule } else { check };
    if !title.is_empty() {
        desc = desc.child(
            text(humanize(title))
                .font(k.ty.ui_medium)
                .color(p.foreground)
                .wrap_anywhere(),
        );
    }
    if !check.is_empty() && !rule.is_empty() && rule != check {
        desc = desc.child(
            text(humanize(rule))
                .font(k.ty.small.lh(18.))
                .color(p.muted)
                .wrap_anywhere(),
        );
    }
    if let Some(message) = record["text"].as_str().filter(|v| !v.is_empty()) {
        desc = desc.child(
            text(message.to_owned())
                .font(k.ty.small.lh(18.))
                .color(if title.is_empty() {
                    p.foreground
                } else {
                    p.muted
                })
                .wrap_anywhere(),
        );
    }
    line = line.child(desc);
    let mut chat = row()
        .role("cell")
        .w(if chats { 66. } else { 0. })
        .justify_end();
    if let Some(id) = record["session_ref"]
        .as_str()
        .filter(|id| !id.is_empty())
        .map(str::to_owned)
    {
        let target = if check.is_empty() {
            at
        } else {
            humanize(check)
        };
        chat = chat.child(
            link("View chat", p, move |s| open(s, id.clone(), None))
                .label(format!("View chat: {label}, {target}"))
                .h(20.)
                .key(format!("quality-chat-{index}")),
        );
    }
    line.child(chat)
}
fn empty_row(title: &str, p: Palette) -> El {
    row().w_full().padding(32.).center().child(
        text(title.to_owned())
            .font(TextStyle::new(16., 500.).lh(24.))
            .color(p.secondary_text)
            .wrap(),
    )
}
pub(super) fn view(s: &Desktop, p: Palette, k: &Kit, q: &Value) -> El {
    let title = if s.filters.week {
        "How well checks did over the last 30 days"
    } else {
        "How well checks did this week"
    };
    let mut out = panel(p)
        .key("quality")
        .role("region")
        .label(title)
        .shadow(1., 3., rune::Color::BLACK.alpha(0.09))
        .child(
            row().px(24.).py(16.).child(
                text(title)
                    .font(TextStyle::new(16., 600.).mono().lh(24.))
                    .color(p.foreground)
                    .role("heading")
                    .wrap(),
            ),
        )
        .child(line(p));
    if !q.is_object() {
        return out.child(empty_row(
            "Nothing was checked or stopped in this window",
            p,
        ));
    }
    out = out
        .child(
            col()
                .w_full()
                .px(24.)
                .py(16.)
                .gap(16.)
                .child(metrics(q, p, k))
                .child(filters(s, p, k)),
        )
        .child(line(p));
    let mut rows = filtered(q, s.history.show).peekable();
    if rows.peek().is_none() {
        out = out.child(empty_row("Nothing here for this filter", p));
    } else {
        let shown = 10usize.saturating_add(s.history.more);
        let chats = filtered(q, s.history.show)
            .take(shown)
            .any(|record| !val(record, "session_ref").is_empty());
        let mut table = col()
            .role("table")
            .w_full()
            .label("What the counts are made of")
            .child(table_header(p, chats));
        for (index, record) in rows.by_ref().take(shown).enumerate() {
            table = table
                .child(line(p))
                .child(table_row(s, record, index, p, k, chats));
        }
        out = out.child(table);
        let left = rows.count();
        if left > 0 {
            out = out.child(line(p)).child(
                row().w_full().center().py(12.).child(
                    Button::new(format!("Show more ({left} left)"))
                        .variant(ButtonVariant::Ghost)
                        .control_size(ControlSize::Small)
                        .on_press(|s: &mut Desktop| {
                            s.history.more = s.history.more.saturating_add(10)
                        })
                        .build(k)
                        .key("quality-more"),
                ),
            );
        }
    }
    if q["activity"].is_object() {
        out = out.child(line(p)).child(figures(&q["activity"], p));
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn quality_counts_and_filtered_chat_targets_are_independent() {
        assert_eq!(share(1000, 2000), "1,000 (50%)");
        let mut state = Desktop::default();
        state.docs.insert(
            "checks",
            json!({"quality":{"calls_checked":1284,"items":[
                {"kind":"noted","check":"rules","rule":"rule-1"},
                {"kind":"asked","check":"rules","rule":"rule-2","session_ref":"chat"}
            ]}}),
        );
        let mut rt = rune::Runtime::new(
            state,
            |s, _| {
                view(
                    s,
                    Palette::new(false),
                    &crate::theme::kit(false),
                    &doc(s, "checks")["quality"],
                )
            },
            (672., 760.),
            rune::Env::new(false, 1.),
        );
        rt.frame(0.);
        assert!(rt.find("quality-chat-1").is_some());
        assert!(rt.find("quality-chat-0").is_none());
        let (x, y) = rt.find("quality-2").unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(0.);
        assert_eq!(rt.state.history.show, 2);
        assert!(rt.find("quality-chat-0").is_some());
        assert!(rt.find("quality-chat-1").is_none());
    }
}
