//! The task list, and one task's return on its cost: what it cost, what it
//! produced, how efficient it was and how it compares.
use super::*;
use crate::shell::badge;
use rune_kit::StateColors;
const NOT_PRICED: &str = "Not priced: no rate for this model yet";

fn task_cost(v: &Value) -> String {
    let mut cost = work_cost(v);
    if cost == "—" {
        return NOT_PRICED.into();
    }
    if v["unpriced_units"].as_u64().unwrap_or(0) > 0 {
        cost += " priced so far"
    }
    cost
}
fn open(s: &mut Desktop, id: &str) {
    s.costs.menu = None;
    s.filters.cost_item = Some(id.to_owned());
    s.refresh();
}
fn close(s: &mut Desktop) {
    s.costs.menu = None;
    snapshot::close_receipt(s);
}
fn agents(item: &Value) -> String {
    let names = list(&item["providers"])
        .iter()
        .filter_map(Value::as_str)
        .map(crate::pages::provider)
        .collect::<Vec<_>>()
        .join(", ");
    if names.is_empty() {
        "—".into()
    } else {
        names
    }
}
fn task_row(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    summary: &Value,
    item: &Value,
    layers: &mut Vec<El>,
) -> El {
    let id = field(item, "id").to_string();
    let name = field(item, "title");
    let project = match field(item, "project") {
        "" => "Unknown project".into(),
        key => group_name(summary, "project", key),
    };
    let kind = group_name(summary, "work_type", field(item, "type"));
    let meta = format!("{project} · {} · {kind}", agents(item));
    let mut left = row().gap(12.).grow(1.).shrink().min_w(0.).items_center();
    if let Some(provider) = list(&item["providers"]).first().and_then(Value::as_str) {
        left = left.child(crate::marks::mark(provider, k.dark))
    }
    left = left.child(
        col()
            .gap(2.)
            .grow(1.)
            .min_w(0.)
            .shrink()
            .child(task_edit::title(item, p, k, false))
            .child(
                text(meta)
                    .font(TextStyle::new(12., 400.).lh(18.))
                    .color(p.muted)
                    .truncate(),
            ),
    );
    let row_id = id.clone();
    let details_id = id.clone();
    let info = row()
        .key(format!("open-task-{id}"))
        .items_center()
        .gap(12.)
        .grow(1.)
        .shrink()
        .min_w(0.)
        .role("button")
        .focusable(true)
        .press_on_return()
        .focus_ring(2., 0., p.ring)
        .radius(6.)
        .label(name.to_owned())
        .on_press(move |s: &mut Desktop| open(s, &row_id))
        .child(left)
        .child(mono(task_cost(&item["totals"]), p));
    let details = crate::theme::secondary_button(k, "Details", |b| {
        b.on_press(move |s: &mut Desktop| open(s, &details_id))
    })
    .key(format!("details-{id}"))
    .press_on_return()
    .label(format!("Details for {name}"));
    let menu = task_edit::menu(s, p, k, item, layers, open, false);
    row()
        .key(format!("task-{id}"))
        .w_full()
        .items_center()
        .px(24.)
        .py(16.)
        .gap(8.)
        .hover_fill(p.sunken.alpha(p.sunken.a * 0.5))
        .child(info)
        .child(details)
        .child(menu)
}

pub(super) fn list_card(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    summary: &Value,
    data: &Value,
    layers: &mut Vec<El>,
) -> El {
    let mut card = section(p, k, "Tasks").key("cost-tasks");
    for (i, item) in list(&data["items"]).iter().enumerate() {
        if i > 0 {
            card = card.child(divider(p));
        }
        let row = task_row(s, p, k, summary, item, layers);
        card = card.child(if i == 0 {
            col().w_full().key("tour-task").child(row)
        } else {
            row
        });
    }
    let total = data["total"].as_u64().unwrap_or(0);
    let size = match s.filters.cost_size {
        25 | 50 => s.filters.cost_size,
        _ => 10,
    };
    let pages = total.div_ceil(size as u64);
    if pages > 1 {
        let page = s.filters.page.max(1);
        let turn = |next: u64| {
            move |s: &mut Desktop| {
                if next < 1 || next > pages || next == page {
                    return;
                }
                s.filters.page = next;
                s.filters.cost_item = None;
                s.costs.menu = None;
                s.refresh();
            }
        };
        card = card.child(divider(p)).child(
            row()
                .w_full()
                .items_center()
                .gap(12.)
                .px(48.)
                .child(crate::history::page_buttons(page, pages, "cost", p, k, turn).grow(1.))
                .child(controls::page_size(s, k, size, layers)),
        );
    }
    card
}

/// A bordered card under a heading, like every card in the task panel.
pub(super) fn section(p: Palette, _k: &Kit, title: &str) -> El {
    panel(p)
        .border_layout()
        .shadow(1., 2., rune::Color::BLACK.alpha(0.10))
        .role("region")
        .label(title.to_owned())
        .child(
            row()
                .w_full()
                .h(56.)
                .px(24.)
                .items_center()
                .child(heading(title, p)),
        )
        .child(divider(p))
}
fn answer(p: Palette, k: &Kit, title: &str) -> El {
    section(p, k, title).w(0.).min_w(0.).grow(1.)
}
fn body() -> El {
    col().w_full().px(24.).py(16.).gap(4.)
}
fn figure(value: impl Into<String>, ink: rune::Color) -> El {
    text(value.into())
        .font(TextStyle::new(30., 600.).mono().lh(37.5))
        .color(ink)
        .wrap()
}
fn plain(value: impl Into<String>, p: Palette) -> El {
    text(value.into())
        .font(TextStyle::new(14., 400.).lh(20.))
        .color(p.foreground)
        .wrap()
}
/// Added lines in the success ink and removed ones in the error ink. The signs
/// already say which is which.
fn lines(totals: &Value, p: Palette, k: &Kit) -> El {
    let part = |key: &str, sign: &str, ink| {
        let n = totals[key].as_u64().map_or_else(|| "—".into(), count);
        text(format!("{sign}{n}")).font(k.ty.ui).color(ink)
    };
    row()
        .gap(4.)
        .child(part("lines_added", "+", p.success.fg))
        .child(part("lines_removed", "−", p.danger.fg))
}

/// One task as a panel on the Costs page.
pub(super) fn receipt(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    id: &str,
    window: f32,
    layers: &mut Vec<El>,
) -> El {
    let receipt = &doc(s, "receipt")["data"];
    let items = &doc(s, "items")["data"]["items"];
    let item = list(items).iter().find(|item| item["id"] == id);
    let mut name = col()
        .grow(1.)
        .shrink()
        .min_w(0.)
        .child(plain("Task", p).color(p.muted))
        .child(
            heading(item.map_or("Task", |item| field(item, "title")), p)
                .font(TextStyle::new(16., 700.).mono().lh(24.))
                .role("heading")
                .wrap_anywhere(),
        );
    let mut head = row().w_full().items_start().gap(12.);
    if let Some(item) = item {
        name = name.child(
            plain(
                format!(
                    "{} · {}",
                    group_name(&Value::Null, "work_type", field(item, "type")),
                    plural(item["sessions"].as_u64().unwrap_or(0), "chat")
                ),
                p,
            )
            .color(p.muted),
        );
        head = head
            .child(name)
            .child(task_edit::menu(s, p, k, item, layers, open, true));
    } else {
        head = head.child(name);
    }
    head = head.child(
        Button::new("Close")
            .variant(ButtonVariant::Ghost)
            .on_press(close)
            .build(k)
            .key("close-receipt")
            .press_on_return(),
    );
    let mut card = panel(p)
        .border_layout()
        .shadow(1., 2., rune::Color::BLACK.alpha(0.05))
        .key("cost-receipt")
        .role("region")
        .label("Task")
        .padding(24.)
        .gap(16.)
        .child(head)
        .child(receipt_body(
            s,
            p,
            k,
            id,
            receipt,
            items,
            &doc(s, "outcome")["data"],
            [2, if window >= 1156. { 4 } else { 2 }],
            layers,
        ));
    if let Some(session) = source_chat(receipt) {
        let link = |key: &str, title: &'static str, timeline: bool| {
            let session = session.to_owned();
            row()
                .key(key.to_owned())
                .role("button")
                .label(title)
                .focusable(true)
                .press_on_return()
                .focus_ring(2., 0., p.ring)
                .radius(6.)
                .h(32.)
                .items_center()
                .on_press(move |s: &mut Desktop| {
                    crate::pages::open_session(s, session.clone());
                    if timeline {
                        crate::workspace::receipts::show_timeline(s);
                    }
                })
                .child(text(title).font(k.ty.ui_medium).color(p.primary))
        };
        card = card.child(
            row()
                .gap(16.)
                .flex_wrap()
                .child(link("receipt-chat", "Open chat", false))
                .child(link("receipt-timeline", "Open timeline", true)),
        );
    }
    card
}

/// A chat on this computer that one of the task's records came from.
fn source_chat(receipt: &Value) -> Option<&str> {
    list(&receipt["units"])
        .iter()
        .filter(|unit| !field(unit, "session_id").is_empty())
        .find_map(|unit| {
            unit["session_ref"].as_str().filter(|session| {
                session.strip_prefix("sref1_").is_some_and(|id| {
                    id.len() == 64
                        && id
                            .bytes()
                            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
                })
            })
        })
}

/// Type, who named it and its status. Its suggestion, when git offers one,
/// changes nothing until the developer picks an answer.
fn badges(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    item: &Value,
    outcome: &Value,
    layers: &mut Vec<El>,
) -> El {
    let named = item["provenance"] != "provisional" && field(item, "title_source").is_empty();
    let status = match field(item, "status") {
        "in_progress" => "In progress",
        "completed" => "Completed",
        "abandoned" => "Abandoned",
        "reopened" => "Reopened",
        other => other,
    };
    let tone: StateColors = if item["status"] == "completed" {
        p.success
    } else {
        p.neutral
    };
    let mut block = col().gap(8.).items_start().child(
        row()
            .gap(8.)
            .flex_wrap()
            .items_center()
            .child(badge(
                group_name(&Value::Null, "work_type", field(item, "type")),
                p.neutral,
                k,
            ))
            .child(badge(
                if named { "Named by you" } else { "Automatic" },
                p.neutral,
                k,
            ))
            .child(badge(status, tone, k))
            .child(task_edit::status_menu(s, k, item, layers)),
    );
    if let Some((words, tone, answers)) = suggestion(item, &outcome["suggestion"], p)
        && !task_edit::decided(s, field(item, "id"))
    {
        let mut buttons = row().gap(8.).flex_wrap();
        for (i, (title, status)) in answers.into_iter().enumerate() {
            let id = field(item, "id").to_owned();
            let button = if i == 0 {
                crate::theme::secondary_button(k, title, |b| {
                    b.disabled(!task_edit::editable(s))
                        .on_press(move |s: &mut Desktop| task_edit::set_status(s, &id, status))
                })
            } else {
                Button::new(title)
                    .variant(ButtonVariant::Ghost)
                    .control_size(ControlSize::Small)
                    .disabled(!task_edit::editable(s))
                    .on_press(move |s: &mut Desktop| task_edit::set_status(s, &id, status))
                    .build(k)
            };
            buttons = buttons.child(button.key(format!("suggest-{i}")).press_on_return());
        }
        block = block.child(
            col()
                .gap(8.)
                .items_start()
                .role("group")
                .label(format!("Suggestion for {}", field(item, "title")))
                .child(
                    row()
                        .h(24.)
                        .px(9.)
                        .gap(4.)
                        .items_center()
                        .radius(12.)
                        .fill(tone.bg)
                        .border(1., tone.border)
                        .child(el().size(6., 6.).radius(3.).fill(tone.fg))
                        .child(text(words).font(k.ty.small_medium.lh(18.)).color(tone.fg)),
                )
                .child(buttons),
        );
    }
    if let Some(message) = s.task_editor.error() {
        block = block.child(crate::shell::error_note(message.to_owned(), p, k).w_full());
    }
    block
}

type Answers = Vec<(&'static str, &'static str)>;
/// What a suggestion says and the statuses it offers, the proposed one first.
/// Sending the current status again is how "Keep open" hides it.
pub(super) fn suggestion(
    item: &Value,
    found: &Value,
    p: Palette,
) -> Option<(String, StateColors, Answers)> {
    let current = task_edit::known_status(field(item, "status"));
    let keep = ("Keep open", current);
    let since = day(field(found, "since"));
    Some(match field(found, "kind") {
        "ready_to_close" => {
            let bases: Vec<_> = list(&found["bases"])
                .iter()
                .filter_map(Value::as_str)
                .collect();
            let words = if bases.is_empty() {
                "Ready to close".into()
            } else {
                format!("Ready to close · on {}", bases.join(", "))
            };
            (
                words,
                p.success,
                vec![("Mark completed", "completed"), keep],
            )
        }
        "idle_unmerged" => (
            format!(
                "Idle · {} not merged yet",
                plural(found["unmerged"].as_u64().unwrap_or(0), "commit")
            ),
            p.warning,
            vec![("Abandon", "abandoned"), keep],
        ),
        "idle" => (
            format!("Idle since {since}"),
            p.warning,
            vec![
                ("Mark completed", "completed"),
                ("Abandon", "abandoned"),
                keep,
            ],
        ),
        "active_again" => (
            format!("Active again since {since}"),
            p.info,
            vec![("Reopen", "reopened"), ("Ignore", current)],
        ),
        _ => return None,
    })
}

#[allow(clippy::too_many_arguments)]
pub(crate) fn receipt_body(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    id: &str,
    receipt: &Value,
    items: &Value,
    outcome: &Value,
    // How many answer cards, then how many legend entries, fit across.
    [across, legend]: [usize; 2],
    layers: &mut Vec<El>,
) -> El {
    let mut page = col().key("receipt").w_full().gap(16.);
    let problem = |copy: &str| {
        text(copy.to_owned())
            .font(k.ty.ui)
            .color(p.danger.fg)
            .role("alert")
            .wrap()
    };
    let Some(item) = list(items).iter().find(|v| v["id"] == id) else {
        return page.child(problem("This task is no longer available."));
    };
    if receipt["item"]["id"]
        .as_str()
        .is_some_and(|actual| actual != id)
    {
        return page.child(problem("This task changed. Refresh Costs and try again."));
    }
    let linked = outcome["linked"]
        .as_u64()
        .filter(|_| outcome["work_item_id"] == id);
    page = page.child(badges(
        s,
        p,
        k,
        item,
        if linked.is_some() {
            outcome
        } else {
            &Value::Null
        },
        layers,
    ));
    let answers = [
        cost_card(p, k, item, receipt),
        produced_card(p, k, outcome, linked),
        efficiency_card(p, k, item),
        comparison_card(p, k, item),
    ];
    let mut line = row().w_full().gap(16.).items_stretch();
    let mut grid = col().w_full().gap(16.);
    for (i, card) in answers.into_iter().enumerate() {
        line = line.child(card);
        if (i + 1) % across == 0 {
            grid = grid.child(std::mem::replace(
                &mut line,
                row().w_full().gap(16.).items_stretch(),
            ));
        }
    }
    page = page.child(grid.key("receipt-answers"));
    let whole = &item["whole_item_totals"];
    let effort = &item["effort"];
    if let Some(advice) = tip(whole, effort) {
        page = page.child(
            row()
                .role("note")
                .w_full()
                .padding(17.)
                .radius(12.)
                .border(1., p.info.border)
                .fill(p.tint_brand)
                .child(plain(advice, p).color(p.secondary_text)),
        );
    }
    let shares = activities(effort);
    if !shares.is_empty() {
        page = page.child(effort_card(p, k, effort, shares, legend).key("receipt-effort"));
    }
    if linked.is_some() && !list(&outcome["commits"]).is_empty() {
        page = page.child(commits_card(p, k, outcome));
    }
    let extra = receipt["summary"]["uncertain"]["units"]
        .as_u64()
        .unwrap_or(0);
    if whole["priced_units"].as_u64().unwrap_or(0) > 0 {
        page = page.children(crate::team_tip::card(s, crate::team_tip::SPEND, p, k));
    }
    if extra > 0 {
        page = page.child(note(
            format!(
                "{} {} not counted.",
                plural(extra, "duplicate record"),
                if extra == 1 { "is" } else { "are" }
            ),
            p,
        ));
    }
    page
}

fn cost_card(p: Palette, k: &Kit, item: &Value, receipt: &Value) -> El {
    let whole = &item["whole_item_totals"];
    let priced = whole["priced_units"].as_u64().unwrap_or(0) > 0;
    let mut card = body()
        .child(figure(
            if priced {
                work_cost(whole)
            } else {
                NOT_PRICED.into()
            },
            p.foreground,
        ))
        .child(plain(
            format!(
                "{} · {}",
                plural(item["sessions"].as_u64().unwrap_or(0), "chat"),
                day_range(field(item, "created_at"), field(item, "last_activity"))
            ),
            p,
        ));
    if !list(&item["providers"]).is_empty() {
        card = card.child(plain(format!("Agents: {}", agents(item)), p));
    }
    let from = list(&receipt["units"])
        .iter()
        .find_map(|unit| {
            unit["estimate"]["rate_version"]
                .as_str()
                .filter(|version| !version.is_empty())
        })
        .and_then(price_day)
        .map(|day| format!(" from {day}"))
        .unwrap_or_default();
    card = card
        .child(note(token_line(&whole["tokens"]), p))
        .child(note(
            format!("Estimated with public prices{from}. Not your bill."),
            p,
        ));
    if priced && whole["unpriced_units"].as_u64().unwrap_or(0) > 0 {
        card = card.child(note("Priced so far: some usage has no price yet.", p));
    }
    answer(p, k, "What it cost").child(card)
}

fn produced_card(p: Palette, k: &Kit, outcome: &Value, linked: Option<u64>) -> El {
    let card = match linked {
        None => body().child(note("Commits could not be checked.", p)),
        Some(0) => body()
            .child(figure("No linked commits", p.foreground))
            .child(note(
                "Commits appear here once the work is committed from a chat Catalyst checked.",
                p,
            )),
        Some(n) => body()
            .child(figure(plural(n, "commit"), p.foreground))
            .child(
                row()
                    .gap(4.)
                    .child(lines(&outcome["totals"], p, k))
                    .child(plain("lines", p)),
            ),
    };
    answer(p, k, "What it produced").child(card)
}

fn efficiency_card(p: Palette, k: &Kit, item: &Value) -> El {
    let whole = &item["whole_item_totals"];
    let effort = &item["effort"];
    let share = |found: Option<(u64, u64)>| {
        found.map(|(n, bp)| format!("{} · {}", dollars(n), percent(bp)))
    };
    let line = |name: &str, value: String| {
        row()
            .w_full()
            .gap(12.)
            .child(plain(name, p).color(p.muted).w(76.))
            .child(plain(value, p).min_w(0.).grow(1.).shrink())
    };
    let redone = rework(effort);
    let mut card = body().child(
        col()
            .w_full()
            .gap(8.)
            .child(line(
                "Re-reading",
                share(reread(whole)).unwrap_or_else(|| "Not recorded".into()),
            ))
            .child(line(
                "Rework",
                share(redone).unwrap_or_else(|| "No labeled work yet".into()),
            )),
    );
    if reread(whole).is_some() && whole["split_unrecorded_units"].as_u64().unwrap_or(0) > 0 {
        card = card.child(note(
            "Re-reading is based on the replies where Catalyst could measure it.",
            p,
        ));
    }
    if redone.is_some()
        && let Some(bp) = effort["unlabelled_share_bp"].as_u64().filter(|n| *n > 0)
    {
        card = card.child(note(
            format!(
                "Rework is a share of labeled cost. {} of this task’s cost has no label.",
                percent(bp)
            ),
            p,
        ));
    }
    answer(p, k, "How efficient").child(card)
}

fn comparison_card(p: Palette, k: &Kit, item: &Value) -> El {
    let whole = &item["whole_item_totals"];
    let baseline = &item["baseline"];
    let card = match ratio(whole, baseline) {
        Some(shown) => {
            let ink = match band(whole, baseline) {
                Band::Within => p.success.fg,
                Band::Far => p.warning.fg,
                Band::Plain => p.foreground,
            };
            body()
                .child(figure(shown, ink))
                .child(plain(typical(baseline), p))
        }
        None => body()
            .child(plain("Not enough history yet", p))
            .child(note("Comparisons start after a few similar tasks.", p)),
    };
    answer(p, k, "Compared with your typical").child(card)
}

const ACTIVITIES: [&str; 7] = [
    "Investigating",
    "Building",
    "Testing",
    "Documenting",
    "Reviewing",
    "Reworking",
    "Unlabeled",
];
fn effort_card(
    p: Palette,
    k: &Kit,
    effort: &Value,
    shares: Vec<(&'static str, u64, u64)>,
    across: usize,
) -> El {
    let ink = |name: &str| {
        let i = ACTIVITIES.iter().position(|n| *n == name).unwrap_or(6);
        p.activity[i]
    };
    let mut bar = row()
        .key("effort-bar")
        .w_full()
        .h(12.)
        .gap(2.)
        .fill(p.sunken)
        .clip_rounded(6.)
        .radius(6.)
        .a11y_hidden();
    let mut legend = col()
        .w_full()
        .gap(8.)
        .role("list")
        .label("Where the effort went");
    for (name, _, bp) in &shares {
        bar = bar.child(el().h(12.).w(0.).min_w(2.).grow(*bp as f32).fill(ink(name)));
    }
    for group in shares.chunks(across) {
        let mut line = row().w_full().gap(16.);
        for (name, nanos, bp) in group {
            line = line.child(
                row()
                    .role("listitem")
                    .w(0.)
                    .grow(1.)
                    .min_w(0.)
                    .gap(8.)
                    .items_center()
                    .child(el().size(12., 12.).radius(k.radius.xs).fill(ink(name)))
                    .child(
                        plain(*name, p)
                            .color(p.secondary_text)
                            .grow(1.)
                            .min_w(0.)
                            .shrink(),
                    )
                    .child(plain(dollars(*nanos), p))
                    .child(plain(percent(*bp), p).color(p.muted)),
            );
        }
        for _ in group.len()..across {
            line = line.child(el().w(0.).grow(1.));
        }
        legend = legend.child(line);
    }
    let mut content = body().gap(16.).child(bar).child(legend);
    if effort["partial"] == true {
        content = content.child(note(
            "Some usage has no price, so it is not in this bar.",
            p,
        ));
    }
    section(p, k, "Where the effort went").child(content)
}

fn commits_card(p: Palette, k: &Kit, outcome: &Value) -> El {
    let caption = |value: &str| {
        text(value.to_owned())
            .font(TextStyle::new(12., 500.).lh(18.))
            .color(p.muted)
    };
    let commits = list(&outcome["commits"]);
    // The subject takes the spare width. The rest keep one column each.
    let widest = |of: &dyn Fn(&Value) -> String, least: f32| {
        commits
            .iter()
            .map(|c| rune::text::measure(&of(c), &[], k.ty.ui, None).0)
            .fold(least, f32::max)
            .ceil()
    };
    let changed = |c: &Value, key: &str| c[key].as_u64().map_or_else(|| "—".into(), count);
    let days = widest(&|c| day(field(c, "author_time")), 28.);
    let sizes = widest(
        &|c| {
            format!(
                "+{} −{}",
                changed(c, "lines_added"),
                changed(c, "lines_removed")
            )
        },
        30.,
    ) + 2.;
    let line = || row().w_full().px(24.).py(12.).gap(48.).items_start();
    let mut card = section(p, k, "Commits")
        .child(
            row()
                .px(24.)
                .py(12.)
                .child(note("Commits credited to this task", p)),
        )
        .child(
            line()
                .fill(p.sunken)
                .child(caption("Commit").w(51.))
                .child(caption("Subject").grow(1.))
                .child(caption("Date").w(days))
                .child(row().w(sizes).justify_end().child(caption("Lines"))),
        );
    for commit in commits {
        let sha: String = field(commit, "sha").chars().take(7).collect();
        card = card.child(divider(p)).child(
            line()
                .child(
                    text(sha)
                        .font(TextStyle::new(12., 400.).mono().lh(20.))
                        .color(p.foreground)
                        .w(51.),
                )
                .child(
                    plain(field(commit, "subject"), p)
                        .wrap_anywhere()
                        .grow(1.)
                        .min_w(0.)
                        .shrink(),
                )
                .child(plain(day(field(commit, "author_time")), p).w(days))
                .child(row().w(sizes).justify_end().child(lines(commit, p, k))),
        );
    }
    let mut notes = Vec::new();
    let unchecked = list(&outcome["sessions_without_checkout"]).len() as u64;
    if unchecked > 0 {
        notes.push(format!(
            "Commits weren’t checked for {} with no recorded checkout.",
            plural(unchecked, "chat")
        ));
    }
    let unavailable = list(&outcome["unavailable_checkouts"]).len() as u64;
    if unavailable > 0 {
        notes.push(format!(
            "{} could not be read, so {} commits are missing.",
            plural(unavailable, "checkout"),
            if unavailable == 1 { "its" } else { "their" }
        ));
    }
    if outcome["bound_reached"] == true {
        notes.push(format!(
            "Only the latest {} commits in each checkout were checked.",
            count(outcome["scan_limit"].as_u64().unwrap_or(0))
        ));
    }
    let mut missing: Vec<&str> = Vec::new();
    for base in list(&outcome["checkouts"])
        .iter()
        .flat_map(|c| list(&c["missing_bases"]))
        .filter_map(Value::as_str)
    {
        if !missing.contains(&base) {
            missing.push(base);
        }
    }
    if !missing.is_empty() {
        notes.push(format!(
            "Catalyst can’t find your main branch ({}), so it can’t tell whether this work was merged. (Technical details: openbox.finopsBase.)",
            missing.join(", ")
        ));
    }
    if !notes.is_empty() {
        card = card.child(divider(p)).child(
            body()
                .gap(8.)
                .children(notes.into_iter().map(|words| note(words, p))),
        );
    }
    card
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn a_suggestion_offers_its_own_answer_first_and_can_be_left_alone() {
        let p = Palette::new(false);
        let item = json!({"id":"a","status":"in_progress"});
        let read = |found: Value| suggestion(&item, &found, p).map(|(words, _, a)| (words, a));
        assert_eq!(
            read(json!({"kind":"ready_to_close","bases":["origin/main"]})),
            Some((
                "Ready to close · on origin/main".into(),
                vec![
                    ("Mark completed", "completed"),
                    ("Keep open", "in_progress")
                ]
            ))
        );
        assert_eq!(
            read(json!({"kind":"idle_unmerged","unmerged":1}))
                .unwrap()
                .0,
            "Idle · 1 commit not merged yet"
        );
        assert_eq!(
            read(json!({"kind":"active_again","since":"2026-12-20T05:00:00Z"})),
            Some((
                "Active again since Dec 20".into(),
                vec![("Reopen", "reopened"), ("Ignore", "in_progress")]
            ))
        );
        assert!(read(json!({"kind":"later"})).is_none());
        assert!(read(Value::Null).is_none());
    }

    #[test]
    fn a_source_chat_needs_a_recorded_session_on_this_computer() {
        let good = format!("sref1_{}", "a".repeat(64));
        let units =
            |session: &str, id: &str| json!({"units":[{"session_ref":session,"session_id":id}]});
        assert_eq!(source_chat(&units(&good, "one")), Some(good.as_str()));
        assert_eq!(source_chat(&units(&good, "")), None);
        assert_eq!(source_chat(&units("sref1_nope", "one")), None);
    }
}
