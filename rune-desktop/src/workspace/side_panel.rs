//! Goal & rules in the panel beside a recorded chat: its goal, what Catalyst
//! checked, and its rules. The full page holds everything else.
use super::actions::{edits, locked};
use super::*;

#[derive(Default)]
pub(super) struct State {
    /// The chat these belong to. Another chat starts closed.
    chat: String,
    managing: bool,
    all: bool,
    goal: Option<TextEdit>,
    size: crate::theme::EditorSize,
}
impl State {
    pub(super) fn goal_saved(&mut self) {
        self.goal = None;
    }
}

fn of<'a>(s: &'a Desktop, doc: &Value) -> Option<&'a State> {
    Some(&s.workspace.side).filter(|state| state.chat == reference(doc))
}
fn edit(s: &mut Desktop, change: impl FnOnce(&mut State)) {
    let Some(chat) = actions::detail(s).map(|doc| reference(doc).to_owned()) else {
        return;
    };
    if s.workspace.side.chat != chat {
        s.workspace.side = State {
            chat,
            ..Default::default()
        };
    }
    change(&mut s.workspace.side)
}

pub(super) fn rule_card(rule: &Value, action: Option<El>, p: Palette, k: &Kit) -> El {
    row()
        .w_full()
        .items_start()
        .gap(8.)
        .px(13.)
        .py(9.)
        .radius(10.)
        .border(1., p.border)
        .fill(p.card)
        .child(
            col()
                .min_w(0.)
                .grow(1.)
                .shrink()
                .gap(2.)
                .child(
                    text(field(rule, "text").to_owned())
                        .font(k.ty.ui)
                        .color(p.foreground)
                        .wrap_anywhere(),
                )
                .child(
                    text(field(rule, "id").to_owned())
                        .font(k.ty.small.lh(18.))
                        .color(p.muted),
                ),
        )
        .children(action)
}
fn link(name: &str, key: &str, p: Palette, k: &Kit, press: fn(&mut Desktop)) -> El {
    let (words, font) = (name.to_owned(), k.ty.ui_medium);
    let button = Button::new(name)
        .variant(ButtonVariant::Ghost)
        .control_size(ControlSize::Small)
        .label_with(move |_, _| text(words).font(font).color(p.primary))
        .on_press(press)
        .build(k)
        .px(0.)
        .hover(rune::Color::TRANSPARENT)
        .press_on_return();
    row().child(button.key(key.to_owned()))
}
fn note(words: impl Into<String>, p: Palette, k: &Kit) -> El {
    text(words.into())
        .font(k.ty.small.lh(18.))
        .color(p.muted)
        .wrap()
}
fn section() -> El {
    col().w_full().gap(8.)
}

fn goals(s: &Desktop, doc: &Value, p: Palette, k: &Kit) -> El {
    let goal = &doc["goal"];
    let editable = actions::menu(s).is_some();
    let count = usize::from(!field(goal, "text").is_empty());
    let out = section().child(checks::section("Goals", Some(count), p));
    let mut out = match of(s, doc).and_then(|state| Some((state, state.goal.as_ref()?))) {
        Some((state, draft)) if editable => {
            let area = rune_kit::TextArea::new(draft)
                .label("Goal")
                .width(None)
                .wrap_anywhere()
                .on_edit(|s: &mut Desktop| s.workspace.side.goal.get_or_insert_default());
            let area = state.size.field(area, "panel-goal", k.ty.ui, p, k, |s| {
                Some(&mut s.workspace.side.size)
            });
            let ready = edits::supported(s, edits::Change::Goal(&draft.text));
            let busy = s.changes.busy(edits::CHANGE);
            let save = crate::theme::secondary_button(k, "Save", |b| {
                b.disabled(!ready).on_press(|s: &mut Desktop| {
                    if let Some(draft) = s.workspace.side.goal.take() {
                        // Kept until the CLI answers, so a refusal loses nothing.
                        edits::send(s, edits::Change::Goal(&draft.text));
                        if s.changes.busy(edits::CHANGE) {
                            s.workspace.side.goal = Some(draft);
                        }
                    }
                })
            });
            let cancel = crate::shell::quiet_button(k, "Cancel", |b| {
                b.disabled(busy)
                    .on_press(|s: &mut Desktop| s.workspace.side.goal = None)
            });
            out.child(area).child(
                row()
                    .gap(8.)
                    .child(save.key("panel-save-goal"))
                    .child(cancel.key("panel-cancel-goal")),
            )
        }
        _ => {
            let pencil = editable.then(|| {
                rune_kit::IconButton::new(crate::branding::lucide_icon("pencil"))
                    .variant(rune_kit::IconButtonVariant::Ghost)
                    .control_size(ControlSize::Small)
                    .label("Edit goal")
                    .on_press(|s: &mut Desktop| {
                        let words = actions::detail(s).map(|doc| field(&doc["goal"], "text"));
                        let words = TextEdit::new(words.unwrap_or_default());
                        edit(s, |state| state.goal = Some(words))
                    })
                    .build(k)
                    .key("panel-edit-goal")
                    .help("Edit goal")
            });
            out.child(checks::goal_card(goal, pencil, p))
        }
    };
    if doc["advisory_only"] == true {
        let words = "Goal checks only warn. See what each action did in the timeline.";
        out = out.child(note(words, p, k));
    }
    if !field(doc, "history_gap").is_empty() {
        out = out.child(note("Some of this chat’s history is missing.", p, k).role("status"));
    }
    out
}

fn rules(s: &Desktop, doc: &Value, p: Palette, k: &Kit) -> El {
    const SHOWN: usize = 3;
    let state = of(s, doc);
    let editable = actions::menu(s).is_some();
    let managing = editable && state.is_some_and(|state| state.managing);
    let all = managing || state.is_some_and(|state| state.all);
    let rules: Vec<_> = array(&doc["constraints"])
        .iter()
        .filter(|rule| rule["released"] != true)
        .collect();
    let mut head = row()
        .w_full()
        .items_center()
        .child(checks::section("Rules", Some(rules.len()), p).grow(1.));
    if editable {
        let name = if managing { "Done" } else { "Manage" };
        head = head.child(
            crate::shell::quiet_button(k, name, |b| {
                b.on_press(|s: &mut Desktop| edit(s, |state| state.managing = !state.managing))
            })
            .key("panel-manage"),
        );
    }
    let mut out = section().child(head);
    if rules.is_empty() {
        out = out.child(note("No active rules recorded.", p, k));
    }
    let mut list = col().w_full().gap(6.);
    for rule in rules
        .iter()
        .take(if all { rules.len() } else { SHOWN })
        .copied()
    {
        let action = managing.then(|| {
            let uid = field(rule, "uid").to_owned();
            let change = edits::Change::Remove(&uid);
            let off = s.changes.busy(edits::CHANGE) || !edits::supported(s, change);
            let id = field(rule, "id");
            let target = uid.clone();
            let mut button = crate::shell::quiet_button(k, "Remove", |b| {
                b.disabled(off)
                    .on_press(move |s: &mut Desktop| edits::send(s, edits::Change::Remove(&target)))
            })
            .label(format!("Remove rule {id}: {}", field(rule, "text")))
            .key(format!("panel-remove-{id}"));
            if let Some(reason) = locked(rule) {
                button = button.help(reason);
            }
            button
        });
        list = list.child(rule_card(rule, action, p, k));
    }
    if !rules.is_empty() {
        out = out.child(list);
    }
    if !managing && rules.len() > SHOWN {
        let name = if all {
            "Show fewer".to_owned()
        } else {
            format!("Show all {} rules", rules.len())
        };
        out = out.child(link(&name, "panel-all-rules", p, k, |s| {
            edit(s, |state| state.all = !state.all)
        }));
    }
    if managing {
        let name = "Add or edit rules on the Rules page";
        out = out.child(link(name, "panel-rules-page", p, k, |s| {
            s.go(crate::Section::Rules)
        }));
    }
    // An open dialog says it itself.
    if s.workspace.action.is_none() {
        out = out.children(edits::error(s, p, k));
    }
    let files: usize = array(&doc["protection"]["presets"])
        .iter()
        .filter(|preset| preset["status"] == "active")
        .map(|preset| array(&preset["paths"]).len())
        .sum();
    out.child(note(
        match files {
            0 => "No protected files".to_owned(),
            1 => "1 protected file".to_owned(),
            n => format!("{n} protected files"),
        },
        p,
        k,
    ))
}

/// Other agents at work in the same project.
fn others(s: &Desktop, doc: &Value, p: Palette, k: &Kit) -> Option<El> {
    let peers = s.docs.get("peers").filter(|d| d["enabled"] == true)?;
    let mine = |peer: &&Value| peer["session_id"] == doc["session_id"];
    let repo = array(&peers["repos"])
        .iter()
        .find(|repo| array(&repo["sessions"]).iter().any(|peer| mine(&peer)))?;
    let project = field(repo, "repo")
        .split(['/', '\\'])
        .rfind(|part| !part.is_empty() && *part != ".git")
        .unwrap_or_default();
    let mut rows = array(&repo["sessions"])
        .iter()
        .filter(|peer| !mine(peer))
        .map(|peer| {
            let goal = match field(peer, "goal") {
                "" => String::new(),
                goal => format!(": {goal}"),
            };
            let agent = crate::pages::provider(field(peer, "provider"));
            col()
                .w_full()
                .px(12.)
                .py(8.)
                .radius(10.)
                .fill(p.sunken)
                .child(
                    text(format!("{agent} is also working in {project}{goal}."))
                        .font(k.ty.ui)
                        .color(p.foreground)
                        .wrap_anywhere(),
                )
        })
        .peekable();
    rows.peek()?;
    Some(
        section()
            .role("region")
            .label("Agent Sync")
            .child(checks::section("Agent Sync", None, p))
            .children(rows),
    )
}

/// The parts of the Goal & rules tab, 20 points apart.
pub(super) fn goal(s: &Desktop, doc: &Value, p: Palette, k: &Kit) -> Vec<El> {
    let mut out = vec![
        goals(s, doc, p, k),
        checks::in_this_chat(s, reference(doc), p),
        rules(s, doc, p, k),
    ];
    out.extend(others(s, doc, p, k));
    out
}

#[cfg(test)]
#[path = "side_panel_tests.rs"]
mod tests;
