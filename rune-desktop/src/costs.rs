//! Costs uses one snapshot for totals, the selected grouping and the task page.
use crate::{
    Desktop,
    shell::{heading, label},
    theme::Palette,
};
use rune::{El, Family, ScrollSpec, TextEdit, TextStyle, col, el, row, text};
use rune_kit::{Button, ButtonVariant, ControlSize, DateFieldState, Kit, root};
use serde_json::Value;
mod controls;
#[cfg(test)]
pub(crate) use controls::open_range;
pub(crate) use controls::{open_filters, overlays, poll, toolbar};
mod figures;
mod snapshot;
pub(crate) use snapshot::leave;
pub use snapshot::{invalidate, prepare};
pub(crate) mod task_edit;
mod tasks;
pub(crate) use tasks::receipt_body;
#[cfg(test)]
mod tests;
use figures::*;
pub(crate) use figures::{count, group_name, ratio, work_cost};

#[derive(Default)]
pub struct State {
    snapshot: Option<snapshot::Snapshot>,
    custom: bool,
    filtering: bool,
    picker: Option<&'static str>,
    projects: Vec<(String, String)>,
    start: DateFieldState,
    end: DateFieldState,
    model: TextEdit,
    menu: Option<String>,
    searching: bool,
    search_due: Option<f64>,
    model_due: Option<f64>,
    /// The figures last shown. They stay on the page while new ones load, and
    /// under the error if that fails.
    shown: crate::data::Documents,
}
const GROUPS: [&str; 4] = ["project", "provider", "work_type", "model"];

/// The period's commits once every task is on the page. No tasks made none.
fn commits_shown(tasks: usize, recorded: &Value) -> Option<String> {
    if tasks == 0 {
        return Some(count(0));
    }
    recorded.as_u64().map(count)
}
const LABELS: [&str; 4] = ["Project", "Agent", "Work type", "Model"];

fn reset(s: &mut Desktop) {
    s.filters.page = 1;
    s.filters.cost_item = None;
    s.costs.menu = None;
    s.refresh();
}
/// Whether there are figures on the page.
#[cfg(test)]
pub(crate) fn drawn(s: &Desktop) -> bool {
    !doc(s, "items").is_null()
}
/// Whether the page still shows the figures from before the running or failed
/// read.
fn waiting(s: &Desktop) -> bool {
    (s.loading || s.error.is_some()) && !s.docs.contains_key("items")
}
fn doc<'a>(s: &'a Desktop, key: &str) -> &'a Value {
    let docs = if waiting(s) { &s.costs.shown } else { &s.docs };
    docs.get(key).unwrap_or(&Value::Null)
}
/// A dialog in the middle of the window. Only its own buttons close it.
fn dialog(key: &str, title: &'static str, body: Vec<El>, foot: El, p: Palette) -> El {
    crate::shell::dialog_layer(
        col()
            .key(key.to_owned())
            .role("dialog")
            .label(title)
            .modal_trap()
            .shadow(16., 24., rune::Color::BLACK.alpha(0.10))
            .radius(16.)
            .fill(p.card)
            .border(1., p.border)
            .padding(25.)
            .gap(16.)
            .w_full()
            .max_w(480.)
            .child(
                text(title)
                    .font(TextStyle::new(18., 600.).mono().lh(28.))
                    .role("heading")
                    .color(p.foreground),
            )
            .children(body)
            .child(foot.w_full().pt(4.).justify_end().gap(8.)),
        p,
    )
}
fn panel(p: Palette) -> El {
    col().w_full().radius(12.).fill(p.card).border(1., p.border)
}
fn divider(p: Palette) -> El {
    el().w_full().h(1.).fill(p.border)
}
fn note(copy: impl Into<String>, p: Palette) -> El {
    text(copy.into())
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(p.muted)
        .wrap()
}
fn mono(copy: impl Into<String>, p: Palette) -> El {
    text(copy.into())
        .font(TextStyle::new(14., 400.).lh(20.).mono())
        .color(p.foreground)
}
fn segments(
    k: &Kit,
    p: Palette,
    title: &str,
    key: &str,
    options: &[&str],
    index: usize,
    change: impl Fn(&mut Desktop, usize) + Clone + 'static,
) -> El {
    let options: Vec<_> = options.iter().map(|name| (*name, None)).collect();
    row()
        .items_center()
        .gap(8.)
        .child(label(title, 14., 400., p.muted))
        .child(crate::shell::segmented(
            key,
            title,
            &options,
            Some(index),
            p,
            k,
            change,
        ))
}
fn tile(title: &str, value: String, p: Palette) -> El {
    col()
        .gap(4.)
        .px(17.)
        .py(15.)
        .radius(12.)
        .fill(p.card)
        .border(1., p.border)
        .child(
            text(value)
                .font(TextStyle::new(24., 600.).lh(32.).family(Family::Mono))
                .color(p.foreground)
                .truncate(),
        )
        .child(
            text(title.to_owned())
                .font(TextStyle::new(14., 400.).lh(20.))
                .color(p.muted)
                .wrap(),
        )
}
/// What stands in for the bars of a period without any priced usage. Usage
/// counts before it is linked to a task, so tasks cannot say if there is any.
fn unpriced(s: &Desktop, p: Palette, k: &Kit, coding: &Value) -> El {
    let used = coding["units"].as_u64().unwrap_or(0) > 0;
    let filtered = !used && controls::active(&s.filters) > 0;
    let words = if used {
        "This usage isn’t priced yet."
    } else if filtered {
        "No usage matches these filters."
    } else {
        "No usage recorded yet."
    };
    let clear = filtered.then(|| {
        rune_kit::Button::new("Clear filters")
            .variant(rune_kit::ButtonVariant::Ghost)
            .control_size(rune_kit::ControlSize::Small)
            .on_press_tx(|s: &mut Desktop, tx| {
                controls::clear(s);
                // This button goes away with the filters.
                tx.focus_when_shown("cost-filters", true);
            })
            .build(k)
            .key("cost-clear")
    });
    row()
        .items_center()
        .flex_wrap()
        .gap(8.)
        .px(24.)
        .py(16.)
        .child(text(words).font(k.ty.ui).color(p.muted))
        .children(clear)
}
fn group_card(s: &Desktop, p: Palette, k: &Kit, summary: &Value, tasks: u64) -> El {
    let index = GROUPS
        .iter()
        .position(|v| *v == s.filters.cost_group)
        .unwrap_or(0);
    let title = format!("Cost by {}", LABELS[index].to_lowercase());
    let picker = segments(k, p, "Group by", "cost-group", &LABELS, index, |s, i| {
        if s.filters.cost_group != GROUPS[i] {
            s.filters.cost_group = GROUPS[i].into();
            s.refresh()
        }
    });
    let mut card = panel(p)
        .border_layout()
        .shadow(1., 2., rune::Color::BLACK.alpha(0.10))
        .key("cost-groups")
        .role("region")
        .label(title.clone())
        .child(
            row()
                .w_full()
                .gap(8.)
                .px(24.)
                .py(16.)
                .flex_wrap()
                .child(
                    heading(&title, p)
                        .font(TextStyle::new(16., 700.).mono().lh(24.))
                        .grow(1.),
                )
                .child(picker),
        )
        .child(divider(p));
    let rows = bars(summary, GROUPS[index]);
    let coding = &summary["coding"];
    if coding["priced_units"].as_u64().unwrap_or(0) == 0 || rows.is_empty() {
        return card.child(unpriced(s, p, k, coding));
    }
    let total = rows.iter().map(|v| v.1 as f64).sum::<f64>().max(1.);
    let largest = rows.iter().map(|v| v.1).max().unwrap_or(0).max(1) as f64;
    let items = list(&doc(s, "items")["data"]["items"]);
    for (i, (name, value)) in rows.into_iter().enumerate() {
        if i > 0 {
            card = card.child(divider(p))
        }
        let fraction = (value as f64 / largest) as f32;
        let mut tooltip = format!(
            "{name} · {} · {:.0}% of the period",
            dollars(value),
            (value as f64 / total * 100.).round()
        );
        if tasks == items.len() as u64
            && s.filters.search.is_empty()
            && name != "Other"
            && index != 3
        {
            let n = items
                .iter()
                .filter(|item| match index {
                    0 => group_name(summary, "project", field(item, "project")) == name,
                    1 => list(&item["providers"]).iter().any(|v| {
                        v.as_str()
                            .is_some_and(|id| crate::pages::provider(id) == name)
                    }),
                    _ => group_name(summary, "work_type", field(item, "type")) == name,
                })
                .count();
            tooltip += &format!(" · {n} {}", if n == 1 { "task" } else { "tasks" });
        }
        let bar = row()
            .h(8.)
            .grow(1.)
            .fill(p.sunken)
            .radius(4.)
            .a11y_hidden()
            .child(
                el().h(8.)
                    .w(0.)
                    .min_w(2.)
                    .grow(fraction)
                    .fill(p.primary)
                    .radius(4.),
            )
            .child(el().w(0.).grow(1. - fraction));
        card = card.child(
            row()
                .w_full()
                .items_center()
                .gap(12.)
                .px(24.)
                .py(12.)
                .label(tooltip.clone())
                .help(tooltip)
                .child(label(name, 14., 600., p.foreground).w(160.).truncate())
                .child(bar)
                .child(
                    row()
                        .min_w(64.)
                        .justify_end()
                        .child(mono(dollars(value), p)),
                ),
        );
    }
    card
}

fn content(s: &Desktop, p: Palette, k: &Kit, window: f32, layers: &mut Vec<El>) -> El {
    let mut body = col()
        .key("cost-page")
        .grow(1.)
        .min_h(0.)
        .shrink()
        .w_full()
        .gap(24.)
        .px(crate::shell::page_gutter(s, window))
        .py(24.)
        .scroll(ScrollSpec {
            stick_bottom: false,
        });
    if let Some(err) = &s.error {
        let msg = match err.as_str() {
            "request_timeout" | "response_too_large" => {
                "That’s too much to load at once. Choose a shorter date range."
            }
            "upgrade_required" | "incompatible_version" => "Update Catalyst to see costs.",
            _ => "Costs could not read its ledger. Try again.",
        };
        body = body.child(
            row()
                .items_center()
                .gap(12.)
                .w_full()
                .child(crate::shell::error_note(msg, p, k).grow(1.))
                .child(
                    crate::shell::button(k, "Try again", |s| {
                        invalidate(s);
                        s.refresh()
                    })
                    .key("cost-retry"),
                ),
        );
    }
    // An open task says it beside its own controls.
    if s.error.is_none()
        && s.filters.cost_item.is_none()
        && let Some(message) = s.task_editor.error()
    {
        body = body.child(crate::shell::error_note(message.to_owned(), p, k).w_full());
    }
    let summary = &doc(s, "summary")["data"];
    let items = &doc(s, "items")["data"];
    let Some(matches) = items["total"].as_u64() else {
        return match (&s.error, s.loading) {
            (Some(_), _) => body,
            (None, true) => body.child(note("Loading costs…", p).role("status")),
            _ => body.child(note("Costs could not read its ledger. Try again.", p)),
        };
    };
    let total = doc(s, "task_total").as_u64().unwrap_or(matches);
    let whole = s.filters.search.is_empty() && list(&items["items"]).len() as u64 >= total;
    let commits = if whole {
        commits_shown(list(&items["items"]).len(), doc(s, "commits"))
    } else {
        None
    };
    let coding = &summary["coding"];
    let partial = coding["priced_units"].as_u64().unwrap_or(0) > 0
        && coding["unpriced_units"].as_u64().unwrap_or(0) > 0;
    let tiles = [
        tile(
            if partial {
                "Estimated cost · priced so far"
            } else {
                "Estimated cost"
            },
            work_cost(coding),
            p,
        ),
        tile("Commits", commits.unwrap_or_else(|| "—".into()), p),
        tile("Tasks", count(total), p),
    ];
    // A narrow window stacks the figures.
    let figures = if window < 900. {
        col()
            .w_full()
            .gap(12.)
            .children(tiles.map(|tile| tile.w_full()))
    } else {
        row()
            .w_full()
            .gap(12.)
            .children(tiles.map(|tile| tile.w(0.).grow(1.)))
    };
    body = body.child(figures.key("cost-metrics"));
    let mut notes = col().w_full().gap(4.);
    if partial {
        notes = notes.child(note("Priced so far · some usage isn’t priced yet.", p))
    }
    notes = notes.child(note(
        "If you pay for a monthly plan with your agent, this isn’t an extra bill.",
        p,
    ));
    if !whole {
        notes = notes.child(note(
            "Commit totals show when all the period’s tasks fit on one page.",
            p,
        ))
    }
    if summary["partial"] == true
        && let Ok(at) = chrono::DateTime::parse_from_rfc3339(field(summary, "earliest_available"))
    {
        notes = notes.child(note(
            format!(
                "Records start {}.",
                at.with_timezone(&chrono::Local).format("%b %-d, %-I:%M %p")
            ),
            p,
        ));
    }
    if summary["unassigned"]["units"].as_u64().unwrap_or(0) > 0 {
        let what = summary["unassigned"]["tokens"]["total"]
            .as_u64()
            .map(|n| format!("{} tokens aren’t", count(n)))
            .unwrap_or_else(|| "Some usage isn’t".into());
        notes = notes.child(note(
            format!(
                "{what} linked to a task yet. Catalyst groups prompts sent a few minutes apart."
            ),
            p,
        ));
    }
    body = body.child(notes).child(group_card(s, p, k, summary, total));
    if let Some(id) = s.filters.cost_item.as_deref() {
        body = body.child(tasks::receipt(s, p, k, id, window, layers))
    }
    if !list(&items["items"]).is_empty() {
        body = body.child(tasks::list_card(s, p, k, summary, items, layers))
    } else if !s.filters.search.is_empty() {
        body = body.child(
            panel(p)
                .key("cost-no-matches")
                .shadow(1., 2., rune::Color::BLACK.alpha(0.10))
                .child(crate::shell::empty(
                    &format!("No tasks match “{}”", s.filters.search.trim()),
                    Some(
                        text("Try another word, or clear the search.")
                            .font(k.ty.ui.lh(22.75))
                            .color(p.muted)
                            .wrap(),
                    ),
                    p,
                )),
        )
    }
    body.child(note(
        "Estimates use recorded usage and available model rates. Your provider’s bill may differ.",
        p,
    ))
}

pub fn view(s: &Desktop, p: Palette, k: &Kit, window: f32) -> El {
    let mut layers = vec![];
    let page = content(s, p, k, window, &mut layers);
    let page = page.child(crate::shell::page_end(24.));
    root(col().w_full().h_full().child(page), layers)
}
