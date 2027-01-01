//! Renaming a task and changing its status. Edits in the browser preview live
//! only in that window.
use super::*;
use std::collections::{HashMap, HashSet};
#[cfg(test)]
#[path = "task_edit_tests.rs"]
mod task_edit_tests;

#[derive(Default)]
struct Change {
    title: Option<String>,
    status: Option<&'static str>,
}
struct Rename {
    id: String,
    text: TextEdit,
    error: Option<String>,
}
#[derive(Default)]
pub(crate) struct Editor {
    changes: HashMap<String, Change>,
    rename: Option<Rename>,
    /// Why the last status change was not made.
    error: Option<String>,
    sending: bool,
    /// Suggestions answered since the open list was read.
    answered: HashSet<String>,
}
impl Editor {
    pub(crate) fn dismiss(&mut self) {
        self.rename = None;
        self.error = None;
    }
    /// The page is read again, so its suggestions are current.
    pub(crate) fn forget(&mut self) {
        self.dismiss();
        self.answered.clear();
    }
    pub(crate) fn error(&self) -> Option<&str> {
        self.error.as_deref()
    }
    pub(crate) fn editing(&self) -> bool {
        self.rename.is_some()
    }
    pub(crate) fn apply(&self, docs: &mut crate::data::Documents) {
        if self.changes.is_empty() {
            return;
        }
        for key in ["items", "session_items", "session_task_item"] {
            if let Some(rows) = docs
                .get_mut(key)
                .and_then(|v| v["data"]["items"].as_array_mut())
            {
                for row in rows {
                    self.apply_item(row)
                }
            }
        }
        for key in ["receipt", "session_task"] {
            if let Some(row) = docs.get_mut(key).and_then(|v| v["data"].get_mut("item")) {
                self.apply_item(row)
            }
        }
    }
    fn apply_item(&self, row: &mut Value) {
        if let Some(edit) = self.changes.get(field(row, "id")) {
            if let Some(name) = &edit.title {
                row["title"] = name.clone().into();
                row["provenance"] = "developer".into();
                row["title_source"] = Value::Null;
            }
            if let Some(status) = edit.status {
                row["status"] = status.into()
            }
        }
    }
}
pub(super) fn problem(name: &str) -> Option<&'static str> {
    if name.trim().is_empty() {
        Some("Enter a name.")
    } else if name.contains(['\r', '\n', '\0']) {
        Some("Use one line.")
    } else if name.trim().len() > 240 {
        Some("Use a shorter name.")
    } else {
        None
    }
}
/// The statuses a task can have, each with the menu's words for setting it.
const STATUSES: [(&str, &str); 4] = [
    ("in_progress", "Mark in progress"),
    ("completed", "Mark completed"),
    ("abandoned", "Mark abandoned"),
    ("reopened", "Reopen"),
];
pub(super) fn known_status(status: &str) -> &'static str {
    STATUSES
        .iter()
        .find(|known| known.0 == status)
        .map_or("in_progress", |known| known.0)
}
/// Where a task can go from its status. Only a finished task reopens.
pub(super) fn status_choices(
    status: &str,
) -> impl Iterator<Item = (&'static str, &'static str)> + use<> {
    let finished = matches!(status, "completed" | "abandoned");
    let now = status.to_owned();
    STATUSES
        .into_iter()
        .filter(move |(value, _)| *value != now && (*value != "reopened" || finished))
}
/// Whether a status was chosen here, which answers the task's suggestion.
pub(super) fn decided(s: &Desktop, id: &str) -> bool {
    s.task_editor.answered.contains(id)
        || s.task_editor
            .changes
            .get(id)
            .is_some_and(|change| change.status.is_some())
}
/// An id for one request, so repeating it cannot apply it twice.
pub(crate) fn operation() -> String {
    use std::hash::BuildHasher;
    let part = || std::hash::RandomState::new().hash_one(std::time::Instant::now());
    format!("{:016x}{:016x}", part(), part())
}
/// Sends one update to one task. The store's revision is read just before, so
/// only a change made in that moment conflicts.
fn update(s: &mut Desktop, id: &str, change: Change) {
    let failed = if change.title.is_some() {
        "The task could not be renamed."
    } else {
        "The status could not be changed."
    };
    let id = id.to_owned();
    s.task_editor.error = None;
    s.task_editor.sending = true;
    let query = crate::data::request("usage", &["finops", "status"]);
    s.look(vec![query], move |s, docs| {
        let Some(now) = docs.into_iter().next().flatten() else {
            settle(s, &id, change, Err(failed.into()));
            return;
        };
        let mut input = serde_json::json!({
            "operation_id": operation(),
            "epoch": now["data"]["epoch"],
            "expected_revision": now["data"]["revision"],
            "action": "update",
            "work_item_id": id,
        });
        if let Some(title) = &change.title {
            input["title"] = title.clone().into()
        }
        if let Some(status) = change.status {
            input["status"] = status.into()
        }
        let args = ["finops", "mutate", "--request-stdin"];
        s.change("task", &args, Some(input), move |s, answer| {
            let result = match answer {
                Ok(doc) if doc["kind"] == "mutate" && doc["data"]["revision"].is_u64() => Ok(()),
                Ok(_) => {
                    Err("Update Catalyst’s command-line tool to use local cost tracking.".into())
                }
                Err(e) if matches!(&*e.code, "revision_conflict" | "stale_epoch") => Err(
                    "The list changed while you were choosing, so we’ve refreshed it. Try again."
                        .into(),
                ),
                Err(e) => Err(crate::changes::in_app_words(e.text())),
            };
            settle(s, &id, change, result);
        });
    });
}
fn settle(s: &mut Desktop, id: &str, change: Change, result: Result<(), String>) {
    let editor = &mut s.task_editor;
    editor.sending = false;
    let renaming = editor.rename.as_mut().filter(|rename| rename.id == id);
    let mut problem = None;
    match result {
        Ok(()) => {
            if renaming.is_some() && change.title.is_some() {
                editor.rename = None;
            }
            if change.status.is_some() && s.nav.current() == crate::Section::Workspace {
                editor.answered.insert(id.to_owned());
            }
            // Show it now. The page is then read again.
            editor.changes.insert(id.to_owned(), change);
            editor.apply(&mut s.docs);
            editor.changes.remove(id);
        }
        Err(message) if change.title.is_some() => {
            if let Some(rename) = renaming {
                rename.error = Some(message);
                return;
            }
        }
        Err(message) => problem = Some(message),
    }
    match s.nav.current() {
        crate::Section::Costs => {
            invalidate(s);
            s.reload();
        }
        crate::Section::Workspace => crate::workspace::receipts::reread(s),
        _ => return,
    }
    // Reading the page again clears the last message, so it is set after.
    s.task_editor.error = problem;
}
pub(super) fn set_status(s: &mut Desktop, id: &str, status: &'static str) {
    s.costs.menu = None;
    if current(s, id).is_some() {
        if s.can_change() {
            if !s.task_editor.sending {
                let status = Some(status);
                update(
                    s,
                    id,
                    Change {
                        status,
                        title: None,
                    },
                );
            }
            return;
        }
        s.task_editor
            .changes
            .entry(id.to_owned())
            .or_default()
            .status = Some(status);
        s.task_editor.apply(&mut s.docs);
    }
}
/// Whether a task can be changed right now.
pub(super) fn editable(s: &Desktop) -> bool {
    allowed(s) && !s.task_editor.sending
}
fn allowed(s: &Desktop) -> bool {
    if s.can_change() {
        return true;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if s.preview.is_some() && s.scope == crate::startup::Route::Ready && s.reader.is_none() {
        return true;
    }
    let _ = s;
    false
}
fn current<'a>(s: &'a Desktop, id: &str) -> Option<&'a Value> {
    if !allowed(s) || id.is_empty() {
        return None;
    }
    let name = match s.nav.current() {
        crate::Section::Workspace => "session_items",
        crate::Section::Costs => "items",
        _ => return None,
    };
    s.docs.get(name)?["data"]["items"]
        .as_array()?
        .iter()
        .find(|v| v["id"] == id)
}
fn save(s: &mut Desktop) {
    let Some(rename) = s.task_editor.rename.as_ref() else {
        return;
    };
    if problem(&rename.text.text).is_some() || current(s, &rename.id).is_none() {
        return;
    }
    let name = rename.text.text.trim().to_owned();
    if s.can_change() {
        if !s.task_editor.sending {
            let id = rename.id.clone();
            if let Some(rename) = &mut s.task_editor.rename {
                rename.error = None
            }
            let title = Some(name);
            update(
                s,
                &id,
                Change {
                    title,
                    status: None,
                },
            );
        }
        return;
    }
    s.task_editor
        .changes
        .entry(rename.id.clone())
        .or_default()
        .title = Some(name);
    s.task_editor.dismiss();
    s.task_editor.apply(&mut s.docs);
}
/// The key of the one open menu. A task can show several: in the list, in its
/// panel, and for its status.
fn toggle(name: &str) -> impl Fn(&mut Desktop) + 'static {
    let name = name.to_owned();
    move |s| s.costs.menu = (s.costs.menu.as_ref() != Some(&name)).then(|| name.clone())
}
/// The status menu beside a task's badges.
pub(super) fn status_menu(s: &Desktop, k: &Kit, item: &Value, layers: &mut Vec<El>) -> El {
    let id = field(item, "id").to_owned();
    let name = format!("status-{id}");
    let enabled = current(s, &id).is_some() && editable(s);
    let press = toggle(&name);
    let mut menu = rune_kit::Menu::new(name.clone())
        .label("Change status")
        .open(s.costs.menu.as_ref() == Some(&name))
        .on_close(|s: &mut Desktop| s.costs.menu = None)
        .trigger(
            crate::shell::quiet_button(k, "Change status", |b| {
                b.disabled(!enabled)
                    .on_press(move |s: &mut Desktop| press(s))
            })
            .label(format!("Change status of {}", field(item, "title"))),
        );
    for (value, title) in status_choices(field(item, "status")) {
        let id = id.clone();
        menu = menu.item(
            rune_kit::MenuItem::new(title)
                .key(format!("task-{value}"))
                .on_select(move |s: &mut Desktop| set_status(s, &id, value)),
        );
    }
    menu.build(k, layers)
}
/// A task's ⋯ menu. In the task's own panel it has an outline.
pub(crate) fn menu(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    item: &Value,
    layers: &mut Vec<El>,
    open: fn(&mut Desktop, &str),
    panel: bool,
) -> El {
    let id = field(item, "id").to_owned();
    let name = format!("{}-{id}", if panel { "panel-actions" } else { "actions" });
    let press = toggle(&name);
    let target = id.clone();
    let enabled = current(s, &id).is_some() && editable(s);
    let dots = crate::branding::lucide("ellipsis", 16., if panel { p.foreground } else { p.muted });
    let trigger = if panel {
        crate::theme::secondary_button(k, "Task actions", |b| {
            b.on_press(move |s: &mut Desktop| press(s))
                .label_with(move |_, _| dots)
        })
        .size(32., 32.)
        .px(0.)
    } else {
        row()
            .size(32., 32.)
            .role("button")
            .center()
            .focusable(true)
            .focus_ring(2., 0., p.ring)
            .radius(8.)
            .hover_fill(k.c.hover)
            .on_press(move |s: &mut Desktop| press(s))
            .child(dots)
    };
    let mut menu = rune_kit::Menu::new(name.clone())
        .label("Task actions")
        .min_width(176.)
        .placement(rune_kit::Placement::BottomEnd)
        .open(s.costs.menu.as_ref() == Some(&name))
        .on_close(|s: &mut Desktop| s.costs.menu = None)
        .trigger(trigger.label("Task actions").press_on_return());
    if s.nav.current() == crate::Section::Workspace {
        menu = menu
            .item(
                rune_kit::MenuItem::new("Open details")
                    .shortcut("↩")
                    .key("receipt-open")
                    .on_select(move |s: &mut Desktop| {
                        s.costs.menu = None;
                        open(s, &target)
                    }),
            )
            .separator();
    }
    for (value, title) in status_choices(field(item, "status")) {
        let target = id.clone();
        menu = menu.item(
            rune_kit::MenuItem::new(title)
                .key(format!("task-{value}"))
                .disabled(!enabled)
                .on_select(move |s: &mut Desktop| set_status(s, &target, value)),
        );
    }
    menu.separator()
        .item(
            rune_kit::MenuItem::new("Rename…")
                .key("task-rename")
                .disabled(!enabled)
                .on_select_tx(move |s: &mut Desktop, tx| {
                    s.costs.menu = None;
                    if let Some(row) = current(s, &id) {
                        s.task_editor.rename = Some(Rename {
                            id: id.clone(),
                            text: TextEdit::new(field(row, "title").to_owned()),
                            error: None,
                        });
                        tx.focus_when_shown("rename-name", true);
                    }
                }),
        )
        .build(k, layers)
}

pub(crate) fn overlay(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let rename = s.task_editor.rename.as_ref()?;
    current(s, &rename.id)?;
    let error = problem(&rename.text.text);
    let invalid = error.is_some() && !rename.text.text.trim().is_empty();
    let mut parts = vec![
        rune_kit::TextInput::new(&rename.text)
            .label("Task name")
            .width(None)
            .height(36.)
            .invalid(invalid)
            .on_edit(|s: &mut Desktop| {
                &mut s
                    .task_editor
                    .rename
                    .as_mut()
                    .expect("mounted rename field")
                    .text
            })
            .on_submit(|s: &mut Desktop, _| save(s))
            .build(&crate::theme::form_fields(k, p))
            .border(1., if invalid { p.danger.fg } else { p.input })
            .w_full()
            .key("rename-name")
            .autofocus(),
    ];
    if let Some(message) = error.filter(|_| invalid) {
        parts.push(label(message, 12., 400., p.danger.fg).role("alert"))
    }
    if let Some(message) = &rename.error {
        parts.push(crate::shell::error_note(message.clone(), p, k).w_full())
    }
    let sending = s.task_editor.sending;
    let foot = row()
        .child(
            crate::theme::dialog_button(k, "Cancel", |b| {
                b.disabled(sending)
                    .on_press(|s: &mut Desktop| s.task_editor.dismiss())
            })
            .key("rename-cancel"),
        )
        .child(
            crate::shell::primary_button(k, "Rename", error.is_some() || sending, save)
                .key("rename-save"),
        );
    Some(dialog("rename-task", "Rename task", parts, foot, p))
}

pub(crate) fn title(item: &Value, p: Palette, k: &Kit, wrap: bool) -> El {
    let name = text(field(item, "title").to_owned())
        .font(k.ty.ui_medium)
        .color(p.foreground)
        .min_w(0.)
        .shrink();
    let name = if wrap {
        name.wrap_anywhere()
    } else {
        name.truncate()
    };
    let caption = match field(item, "status") {
        "completed" => "Done",
        "abandoned" => "Abandoned",
        "reopened" => "Reopened",
        _ => return name,
    };
    row().items_center().gap(8.).w_full().child(name).child(
        row()
            .key(format!("task-state-{}", field(item, "id")))
            .items_center()
            .h(24.)
            .px(9.)
            .radius(12.)
            .fill(p.neutral.bg)
            .border(1., p.neutral.border)
            .child(label(caption, 12., 500., p.neutral.fg)),
    )
}
