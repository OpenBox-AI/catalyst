//! The Costs header: period, filters and search, with the filters drawer and
//! the custom range dialog. Typed text applies once typing pauses.
use super::*;
use crate::shell;
use chrono::{Days, Local, NaiveDate};
use rune::Tx;
use rune_kit::{DateField, DateValue, Select, SelectAppearance, TextInput};
use std::time::Duration;

const SEARCH_DELAY: f64 = 0.25;
const MODEL_DELAY: f64 = 0.4;

const AGENTS: &[(&str, &str)] = &[
    ("", "All agents"),
    ("claude-code", "Claude Code"),
    ("codex", "Codex"),
    ("muse", "Muse Code"),
];
const TYPES: &[(&str, &str)] = &[
    ("", "All types"),
    ("feature", "Feature"),
    ("bugfix", "Bug fix"),
    ("docs", "Docs"),
    ("style", "Style"),
    ("refactor", "Refactor"),
    ("test", "Test"),
    ("other", "Other"),
    ("unknown", "Unknown"),
];
const PAGE_SIZE: &str = "Rows per page";

pub(crate) fn open_filters(s: &mut Desktop) {
    s.costs.model = TextEdit::new(s.filters.cost_model.clone());
    s.costs.projects = doc(s, "summary")["data"]["projects"]
        .as_object()
        .into_iter()
        .flat_map(|m| m.iter())
        .filter_map(|(id, label)| Some((id.clone(), label.as_str()?.to_owned())))
        .collect();
    s.costs.projects.sort_by(|a, b| a.1.cmp(&b.1));
    s.costs.filtering = true;
}

/// Opens the custom range dialog on two days, written YYYY-MM-DD.
pub(crate) fn open_range(s: &mut Desktop, from: &str, to: &str) {
    s.costs.start = DateFieldState::new(DateValue::parse(from));
    s.costs.end = DateFieldState::new(DateValue::parse(to));
    s.costs.custom = true;
}

pub(super) fn active(f: &crate::data::Filters) -> usize {
    [
        f.provider.as_deref().unwrap_or(""),
        &f.cost_type,
        &f.cost_project,
        f.cost_model.trim(),
    ]
    .iter()
    .filter(|s| !s.is_empty())
    .count()
}

fn wait(tx: &mut Tx, seconds: f64) -> Option<f64> {
    tx.wake_after(Duration::from_secs_f64(seconds));
    Some(tx.clock() + seconds)
}
fn search_typed(s: &mut Desktop, tx: &mut Tx) {
    s.costs.search_due = wait(tx, SEARCH_DELAY);
}
/// Applies a typed search or model once its pause has passed.
pub(crate) fn poll(s: &mut Desktop, tx: &mut Tx) -> bool {
    let now = tx.clock();
    let mut changed = false;
    if s.costs.search_due.is_some_and(|due| due <= now) {
        s.costs.search_due = None;
        let query = s.search.text.trim();
        if s.filters.search != query {
            s.filters.search = query.to_owned();
            changed = true;
        }
    }
    if s.costs.model_due.is_some_and(|due| due <= now) {
        s.costs.model_due = None;
        let model = s.costs.model.text.trim();
        if s.filters.cost_model != model {
            s.filters.cost_model = model.to_owned();
            changed = true;
        }
    }
    for due in [s.costs.search_due, s.costs.model_due]
        .into_iter()
        .flatten()
    {
        tx.wake_after(Duration::from_secs_f64((due - now).max(0.)));
    }
    if changed {
        reset(s);
    }
    changed
}

/// "Dec 18 – Dec 24" while a custom range is shown.
fn custom_name(f: &crate::data::Filters) -> String {
    let day = |date: &Option<String>| date.as_deref()?.parse::<NaiveDate>().ok();
    match (day(&f.cost_start), day(&f.cost_end)) {
        (Some(a), Some(b)) if f.period == 3 => {
            format!("{} – {}", a.format("%b %-d"), b.format("%b %-d"))
        }
        _ => "Custom…".into(),
    }
}

/// The controls beside the page's title. In a small window the search gives
/// up width first, so nothing runs past the edge.
pub(crate) fn toolbar(s: &Desktop, p: Palette, k: &Kit, window: f32) -> El {
    let f = &s.filters;
    // The smallest windows have no room for the dates, which Custom… shows.
    let custom = if window < 800. {
        "Custom…".into()
    } else {
        custom_name(f)
    };
    let period = segments(
        k,
        p,
        "Period",
        "cost-period",
        &["Today", "This week", "This month", &custom],
        f.period,
        |s, i| {
            if i == 3 {
                let today = Local::now().date_naive();
                let day = |date: &Option<String>, fallback: NaiveDate| {
                    date.clone().unwrap_or_else(|| fallback.to_string())
                };
                let from = day(&s.filters.cost_start, today - Days::new(6));
                let to = day(&s.filters.cost_end, today);
                open_range(s, &from, &to);
            } else if i != s.filters.period {
                s.filters.period = i;
                reset(s)
            }
        },
    );
    let search = shell::Search {
        edit: &s.search,
        label: "Search",
        focused: s.costs.searching,
        window,
        on_edit: |s| &mut s.search,
        on_change: search_typed,
        on_focus: |s, within| s.costs.searching = within,
    }
    .build(k, p)
    .key("cost-search")
    .min_w(36.)
    .shrink();
    row()
        .items_center()
        .gap(8.)
        .min_w(0.)
        .shrink()
        .child(period)
        .child(shell::filters_button(k, p, active(f), false, open_filters).key("cost-filters"))
        .child(search)
}

fn close(s: &mut Desktop) {
    s.costs.filtering = false;
    s.costs.custom = false;
    s.costs.picker = None;
}
pub(super) fn clear(s: &mut Desktop) {
    s.filters.cost_type.clear();
    s.filters.cost_project.clear();
    s.filters.cost_model.clear();
    s.filters.provider = None;
    s.costs.model = TextEdit::new("");
    s.costs.model_due = None;
    reset(s);
}

fn picker(
    s: &Desktop,
    name: &'static str,
    choices: Vec<(String, String)>,
    value: &str,
    pick: fn(&mut Desktop, &str),
) -> Select {
    let current = choices
        .iter()
        .find(|(id, _)| id == value)
        .map_or_else(|| value.to_owned(), |(_, label)| label.clone());
    let options: Vec<_> = choices.iter().map(|(_, label)| label.clone()).collect();
    Select::new(name, &options)
        .appearance(SelectAppearance::Field)
        .label(name)
        .current(Some(&current))
        .open(s.costs.picker == Some(name))
        .on_toggle(move |s: &mut Desktop| {
            s.costs.picker = (s.costs.picker != Some(name)).then_some(name)
        })
        .on_close(|s: &mut Desktop| s.costs.picker = None)
        .on_choose(move |s: &mut Desktop, choice, _| {
            s.costs.picker = None;
            if let Some((id, _)) = choices.iter().find(|(_, label)| label == choice) {
                pick(s, id);
            }
        })
}

/// How many tasks one page holds.
pub(super) fn page_size(s: &Desktop, k: &Kit, size: usize, layers: &mut Vec<El>) -> El {
    let choices = [10, 25, 50]
        .map(|n| (n.to_string(), format!("{n} per page")))
        .to_vec();
    let select = picker(s, PAGE_SIZE, choices, &size.to_string(), |s, id| {
        let size = id.parse().unwrap_or(10);
        if s.filters.cost_size.max(10) != size {
            s.filters.cost_size = size;
            reset(s);
        }
    });
    crate::theme::form_select(select.build(k, layers), k).w(136.)
}

fn iso(date: &DateFieldState) -> String {
    date.value().map(|v| v.to_string()).unwrap_or_default()
}
fn custom_range(s: &Desktop, p: Palette, k: &Kit, locale: &str, popups: &mut Vec<El>) -> El {
    // The picker's trigger covers a border drawn on the field itself, so the
    // outline is a box around it.
    let fields = &crate::theme::form_fields(k, p);
    let outlined = |field: El| {
        col()
            .w_full()
            .padding(1.)
            .radius(k.radius.md)
            .border(1., p.input)
            .child(field.w_full())
    };
    // The days read in the order the computer's region writes them.
    let from = DateField::new(&s.costs.start)
        .key("cost-date-from")
        .label("From")
        .locale(locale)
        .width(None)
        .height(34.)
        .on_edit(|s: &mut Desktop| &mut s.costs.start)
        .build(fields, popups);
    let from = outlined(from);
    let to = DateField::new(&s.costs.end)
        .key("cost-date-to")
        .label("To")
        .locale(locale)
        .width(None)
        .height(34.)
        .on_edit(|s: &mut Desktop| &mut s.costs.end)
        .build(fields, popups);
    let to = outlined(to);
    let (start, end) = (iso(&s.costs.start), iso(&s.costs.end));
    let problem = if s.costs.start.is_invalid() || s.costs.end.is_invalid() {
        Some("Choose valid dates.")
    } else {
        range_problem(&start, &end)
    };
    let half = |name: &str, input: El| {
        shell::form_field(name, input.w_full(), p, k)
            .w(0.)
            .min_w(0.)
            .grow(1.)
    };
    let mut parts = vec![
        row()
            .w_full()
            .gap(16.)
            .child(half("From", from))
            .child(half("To", to)),
    ];
    // An unfinished date only holds Apply back. It is not an error yet.
    if let Some(words) = problem.filter(|_| !start.is_empty() && !end.is_empty()) {
        parts.push(note(words, p));
    }
    let foot = row()
        .child(
            shell::button(k, "Cancel", close)
                .h(36.)
                .px(16.)
                .key("cost-range-cancel"),
        )
        .child(
            shell::primary_button(k, "Apply", problem.is_some(), move |s| {
                s.filters.cost_start = Some(start.clone());
                s.filters.cost_end = Some(end.clone());
                s.filters.period = 3;
                close(s);
                reset(s);
            })
            .key("cost-range-apply"),
        );
    dialog("cost-range", "Custom range", parts, foot, p)
}

/// The drawer and dialog over the whole window.
pub(crate) fn overlays(s: &Desktop, dark: bool, locale: Option<&str>) -> Vec<El> {
    let mut layers = vec![];
    if s.in_setup || s.nav.current() != crate::Section::Costs {
        return layers;
    }
    let (p, k) = (Palette::new(dark), &crate::theme::kit(dark));
    let f = &s.filters;
    let mut popups = vec![];
    if s.costs.custom {
        let locale = locale.unwrap_or("en-US");
        layers.push(custom_range(s, p, k, locale, &mut popups));
    } else if s.costs.filtering {
        let owned = |values: &[(&str, &str)]| {
            values
                .iter()
                .map(|(a, b)| (a.to_string(), b.to_string()))
                .collect::<Vec<_>>()
        };
        let mut projects = s.costs.projects.clone();
        projects.insert(0, ("".into(), "All projects".into()));
        type Pick = fn(&mut Desktop, &str);
        let choices: [(&'static str, Vec<_>, &str, Pick); 3] = [
            (
                "Agent",
                owned(AGENTS),
                f.provider.as_deref().unwrap_or(""),
                |s, id| {
                    s.filters.provider = (!id.is_empty()).then(|| id.to_owned());
                    reset(s)
                },
            ),
            ("Work type", owned(TYPES), &f.cost_type, |s, id| {
                s.filters.cost_type = id.into();
                reset(s)
            }),
            ("Project", projects, &f.cost_project, |s, id| {
                s.filters.cost_project = id.into();
                reset(s)
            }),
        ];
        let mut fields = col();
        for (name, choices, current, pick) in choices {
            let select = picker(s, name, choices, current, pick)
                .fill()
                .build(k, &mut popups);
            fields = fields.child(shell::form_field(
                name,
                crate::theme::form_select(select, k),
                p,
                k,
            ));
        }
        let model = TextInput::new(&s.costs.model)
            .label("Model")
            .placeholder("For example: opus")
            .width(None)
            .height(36.)
            .on_edit(|s: &mut Desktop| &mut s.costs.model)
            .on_change(|s: &mut Desktop, tx| s.costs.model_due = wait(tx, MODEL_DELAY))
            .build(&crate::theme::form_fields(k, p))
            .border(1., p.input)
            .w_full()
            .key("cost-model");
        fields = fields.child(shell::form_field("Model", model, p, k));
        let on = active(f) > 0 || !s.costs.model.text.trim().is_empty();
        layers.push(shell::drawer(
            "Filters",
            "cost-filters-panel",
            fields,
            shell::filters_foot(k, "cost-filters", on, clear, close),
            close,
            p,
            k,
        ));
    }
    layers.extend(popups);
    layers
}
