//! The steps of the shipping tours, read from their source. Nothing in it is
//! evaluated: a step is its words and what it says about its control.
use super::Section;
const SOURCE: &str = include_str!("../../../desktop/src/ui/tours.ts");

#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub(super) enum Side {
    Top,
    Right,
    Bottom,
    #[default]
    Left,
}

#[derive(Clone, Debug, Default)]
pub(super) struct Step {
    pub title: String,
    pub description: String,
    /// The names of its control, the first of them on screen counts.
    pub target: Vec<String>,
    pub side: Side,
    /// Without its control the step is passed over.
    pub optional: bool,
    /// The person goes on by using the control. The line says so.
    pub click: Option<String>,
    /// The tab the page has to show for it.
    pub view: Option<String>,
    /// It is about what a click opened, and goes with that click.
    pub sub: bool,
    /// Its control is in the page's header, so the page makes room.
    pub room: bool,
    /// A made-up decision is part of the step.
    pub practice: bool,
}

fn strings(line: &str) -> Vec<String> {
    let mut rest = line;
    let mut values = Vec::new();
    while let Some(start) = rest.find('"') {
        rest = &rest[start..];
        let mut decoder = serde_json::Deserializer::from_str(rest).into_iter::<String>();
        let Some(Ok(value)) = decoder.next() else {
            break;
        };
        values.push(value);
        rest = &rest[decoder.byte_offset()..];
    }
    values
}
/// The words after `key`, which the source writes once in a step.
fn after<'a>(step: &'a str, key: &str) -> Option<&'a str> {
    Some(step.split_once(key)?.1.trim_start())
}
/// The control a name, a list of names or one of the source's helpers gives.
fn names(value: &str) -> Vec<String> {
    let value = value.strip_prefix("tourTarget(").unwrap_or(value);
    if value.starts_with("GETTING_STARTED_TARGET") {
        return vec!["getting-started".into()];
    }
    if value.starts_with("HELP_TARGET") {
        return vec!["sidebar-help".into()];
    }
    if let Some(section) = value.strip_prefix("sidebarTarget(") {
        let name = strings(section).into_iter().next();
        return name
            .map(|name| format!("sidebar-{name}"))
            .into_iter()
            .collect();
    }
    if let Some((all, _)) = value.strip_prefix('[').and_then(|v| v.split_once(']')) {
        return strings(all);
    }
    strings(value).into_iter().take(1).collect()
}
fn step(source: &str) -> Option<Step> {
    let source = source.trim_start();
    let mut step = Step {
        optional: source.contains("optional: true"),
        room: source.contains("room: true"),
        practice: source.contains("render: practiceDecision"),
        click: after(source, "click: ").and_then(|v| strings(v).into_iter().next()),
        view: after(source, "view: ").and_then(|v| names(v).into_iter().next()),
        ..Step::default()
    };
    let words = strings(source);
    if source.starts_with("header(") {
        let mut words = words.into_iter();
        step.target = vec![format!("page-{}", words.next()?)];
        step.title = words.next()?;
        (step.room, step.side) = (true, Side::Bottom);
    } else {
        step.title = strings(after(source, "title: ")?).into_iter().next()?;
        if source.starts_with("tab(") {
            step.target = vec![words[..2].join("-")];
            (step.room, step.side) = (true, Side::Bottom);
        } else if let Some(value) = after(source, "target: ").or_else(|| after(source, "element: "))
        {
            step.target = names(value);
        }
    }
    step.description = match after(source, "description: ") {
        Some(value) => strings(value).into_iter().next()?,
        // The last words are for a computer that has the feature.
        None => strings(source).pop()?,
    };
    if let Some(side) = after(source, "side: ") {
        step.side = match strings(side).first()?.as_str() {
            "top" => Side::Top,
            "right" => Side::Right,
            "bottom" => Side::Bottom,
            _ => Side::Left,
        };
    }
    // Only a task whose effort is known has this card.
    step.optional |= step.target == ["receipt-effort"];
    Some(step)
}
pub(super) fn welcome() -> Vec<Step> {
    from_function("export function firstRunSteps")
}
pub(super) fn session() -> Vec<Step> {
    from_function("export function sessionTourSteps")
}
/// Each of these steps is an object of several lines.
fn from_function(name: &str) -> Vec<Step> {
    let body = SOURCE
        .split_once(name)
        .and_then(|(_, text)| text.split_once("\n}"))
        .map_or("", |(body, _)| body);
    body.split("\n    {\n")
        .skip(1)
        .filter_map(|text| step(text.split("\n    },").next()?))
        .collect()
}
pub(super) fn page(section: Section) -> Vec<Step> {
    let key = section.menu_id().trim_start_matches("section:");
    let Some((_, text)) = SOURCE.split_once(&format!("\n  {key}: [\n")) else {
        return vec![];
    };
    let mut result = Vec::new();
    let mut sub = false;
    for line in text.lines().take_while(|line| *line != "  ],") {
        let line = line.trim();
        if line.starts_with("...sessionSteps(") {
            let lines = SOURCE
                .split_once("const sessionSteps = ")
                .and_then(|(_, text)| text.split_once("\n]);"))
                .map_or("", |(lines, _)| lines);
            result.extend(
                lines
                    .lines()
                    .skip(1)
                    .filter_map(step)
                    .map(|step| Step { sub: true, ..step }),
            );
        } else if line.starts_with("...opened(") {
            sub = true;
        } else if line == "])," {
            sub = false;
        } else if let Some(step) = step(line) {
            result.push(Step { sub, ..step })
        }
    }
    result
}
