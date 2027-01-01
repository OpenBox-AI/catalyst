//! Session actions are always bound to the selected session and its own detail document.
use super::*;
pub(super) mod edits;
mod full_goal;
mod handoff;
pub(super) mod replies;
pub(super) mod status_help;
use crate::startup::Route;
pub(super) use full_goal::view as full_goal_view;

#[derive(Clone, Copy, PartialEq, Eq)]
pub(crate) struct Capabilities {
    pub release: bool,
    pub protect: bool,
}

pub(crate) fn detail(s: &Desktop) -> Option<&Value> {
    if s.nav.current() != crate::Section::Workspace || s.workspace.creating() || s.in_setup {
        return None;
    }
    let selected = s.filters.session.as_deref()?;
    let doc = s.docs.get("session_detail")?;
    if selected.is_empty()
        || reference(doc) != selected
        || doc["schema_version"] != 1
        || !doc["goal"].is_object()
        || !doc["constraints"].is_array()
        || field(doc, "session_id").is_empty()
    {
        return None;
    }
    if let Some(entry) = rows_for_toolbar(s).find(|r| reference(r) == selected) {
        for key in ["session_id", "tool", "project_root"] {
            if entry.get(key).is_some() && entry[key] != doc[key] {
                return None;
            }
        }
    }
    Some(doc)
}

pub(crate) fn menu(s: &Desktop) -> Option<Capabilities> {
    let doc = detail(s)?;
    if s.scope == Route::Restored
        || conversation::connected::stale(s)
        || archived(doc)
        || rows_for_toolbar(s).any(|r| reference(r) == reference(doc) && archived(r))
    {
        return None;
    }
    Some(Capabilities {
        release: doc["goal"]["status"] != "released",
        protect: remaining(doc).is_some_and(|n| n > 0),
    })
}

fn protection_path(path: &str) -> bool {
    if path.len() > 512
        || path
            .chars()
            .any(|c| c.is_control() || matches!(c, '\\' | '{' | '}' | ':'))
    {
        return false;
    }
    path.split('/').all(|segment| {
        if matches!(segment, "" | "." | "..") || (segment.contains("**") && segment != "**") {
            return false;
        }
        let mut rest = segment;
        while let Some((_, after)) = rest.split_once('[') {
            let Some((class, tail)) = after.split_once(']') else {
                return false;
            };
            let class = class.strip_prefix('^').unwrap_or(class);
            if class.is_empty()
                || class.starts_with('-')
                || class.ends_with('-')
                || class.contains("--")
            {
                return false;
            }
            rest = tail;
        }
        true
    })
}
fn remaining(doc: &Value) -> Option<usize> {
    let id = reference(doc).strip_prefix("sref1_")?;
    if id.len() != 64
        || !id
            .bytes()
            .all(|c| c.is_ascii_digit() || (b'a'..=b'f').contains(&c))
    {
        return None;
    }
    let p = &doc["protection"];
    let presets = p["presets"].as_array()?;
    let date = |v: &Value| {
        v.as_str()
            .is_some_and(|d| DateTime::parse_from_rfc3339(d).is_ok())
    };
    if p["schema_version"] != 1
        || p["revision"].as_u64()? > 9_007_199_254_740_991
        || presets.len() > 96
        || p.get("last_session_end").is_some_and(|v| !date(v))
    {
        return None;
    }
    let mut ids = HashSet::new();
    let mut count = 0;
    for item in presets {
        let key = item["id"].as_str()?;
        let paths = item["paths"].as_array()?;
        if key.is_empty()
            || key.len() > 4096
            || !ids.insert(key)
            || item["origin"] != "developer"
            || item["lifetime"] != "until_session_end"
            || !date(&item["created_at"])
            || paths.len() > 32
            || !paths
                .iter()
                .all(|v| v.as_str().is_some_and(protection_path))
        {
            return None;
        }
        match field(item, "status") {
            "active" if !paths.is_empty() && item.get("ended_at").is_none() => count += paths.len(),
            "released" | "expired" if date(&item["ended_at"]) => (),
            _ => return None,
        }
    }
    Some(32usize.saturating_sub(count))
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum Edit {
    Goal,
    NewRule,
    ExistingRule,
    Protect,
    Release,
    Handoff,
}

pub(crate) struct Dialog {
    reference: String,
    rule: Option<String>,
    kind: Edit,
    draft: TextEdit,
    size: crate::theme::EditorSize,
    show_details: bool,
    to: Option<String>,
    /// Every chat there is, read when a handover opens.
    chats: Option<Value>,
    picker: bool,
    receipt: Option<Value>,
}

fn begin(s: &mut Desktop, kind: Edit, rule: Option<&str>) {
    let Some(cap) = menu(s) else { return };
    if s.workspace.action.is_some()
        || (kind == Edit::Release && !cap.release)
        || (kind == Edit::Protect && !cap.protect)
    {
        return;
    }
    let Some(doc) = detail(s) else { return };
    let value = match kind {
        Edit::Goal if doc["goal"]["status"] != "released" => field(&doc["goal"], "text"),
        Edit::ExistingRule => {
            let Some(item) = array(&doc["constraints"]).iter().find(|item| {
                item["uid"].as_str() == rule
                    && rule.is_some()
                    && item["released"] != true
                    && locked(item).is_none()
            }) else {
                return;
            };
            field(item, "text")
        }
        _ => "",
    };
    let form = Dialog {
        reference: reference(doc).into(),
        rule: rule.map(str::to_owned),
        kind,
        draft: TextEdit::new(value),
        size: Default::default(),
        show_details: false,
        to: None,
        chats: None,
        picker: false,
        receipt: None,
    };
    if !matches!(kind, Edit::Release | Edit::Handoff) {
        s.workspace.tour_tab(true);
    }
    inspector::close(s);
    governance::cancel_cost(s);
    s.workspace.menu = None;
    s.workspace.action = Some(form);
    if kind == Edit::Handoff {
        let all = crate::data::session_list("sessions", "chats", &["--all"]);
        s.look(vec![all], |s, mut docs| {
            if let Some(form) = &mut s.workspace.action {
                form.chats = docs.pop().flatten();
            }
        });
    }
}

pub(crate) fn command(s: &mut Desktop, id: &str) {
    match id {
        "session:edit-goal" => begin(s, Edit::Goal, None),
        "session:add-rule" => begin(s, Edit::NewRule, None),
        "session:protect-files" => begin(s, Edit::Protect, None),
        "session:release" => begin(s, Edit::Release, None),
        "session:handoff" => begin(s, Edit::Handoff, None),
        _ => {}
    }
}

pub(crate) fn trigger(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) -> Option<El> {
    let cap = menu(s)?;
    let mut options = rune_kit::Menu::new("chat-actions")
        .label("Chat actions")
        .open(s.workspace.menu == Some("chat-actions"))
        .trigger(
            crate::theme::secondary_button(k, "Chat actions", |b| {
                b.on_press(|s: &mut Desktop| {
                    s.workspace.menu =
                        (s.workspace.menu != Some("chat-actions")).then_some("chat-actions")
                })
                .label_with(move |_, _| crate::branding::lucide("ellipsis", 16., p.foreground))
            })
            .key("chat-actions-button")
            .label("Chat actions")
            .size(32., 32.)
            .px(0.)
            .press_on_return(),
        )
        .on_close(|s: &mut Desktop| s.workspace.menu = None)
        .placement(rune_kit::Placement::BottomEnd)
        .min_width(190.);
    for (id, name, enabled) in [
        ("session:edit-goal", "Edit goal…", true),
        ("session:add-rule", "Add rule…", true),
        ("session:protect-files", "Protect files…", cap.protect),
        ("session:handoff", "Hand over this task…", true),
        ("session:release", "Stop checking the goal…", cap.release),
    ] {
        if id == "session:handoff" {
            options = options.separator()
        }
        options = options.item(
            rune_kit::MenuItem::new(name)
                .key(id)
                .disabled(!enabled)
                .on_select(move |s: &mut Desktop| command(s, id)),
        );
    }
    let mut popup = k.clone();
    popup.metrics.popup_row = Some(rune_kit::PopupRowMetrics {
        height: 32.,
        radius: 6.,
    });
    Some(options.build(&popup, layers))
}

pub(super) fn locked(rule: &Value) -> Option<&'static str> {
    match field(rule, "source") {
        "org" => Some("Set by your organization. You can’t remove it here."),
        "repo" => Some("From this project’s rules. Edit it on the Rules page."),
        "group" => Some("From your group; can't be removed here"),
        _ => None,
    }
}

/// The name the chat, the CLI and the decisions use for a rule.
fn rule_id(rule: &Value, p: Palette) -> El {
    text(field(rule, "id").to_owned())
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(p.muted)
}

fn action_variant(kind: Edit) -> ButtonVariant {
    if kind == Edit::Handoff {
        ButtonVariant::Ghost
    } else {
        ButtonVariant::Contrast
    }
}

pub(crate) fn overlay(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    if let Some(popup) = status_help::overlay(s, p, k) {
        layers.push(popup);
        return;
    }
    restore::overlay(s, p, k, layers);
    let Some(form) = &s.workspace.action else {
        return;
    };
    let Some(doc) = detail(s).filter(|d| reference(d) == form.reference) else {
        return;
    };
    if menu(s).is_none() {
        return;
    }
    let (title, confirm, field_label) = match form.kind {
        Edit::Goal => ("Edit goal", "Save", "Goal"),
        Edit::NewRule => ("Add rule for this chat", "Add rule", "Rule"),
        Edit::ExistingRule => ("Edit rule for this chat", "Save", "Rule"),
        Edit::Protect => (
            "Protect files",
            "Protect",
            "Files or folders, one per line (use ** for everything inside a folder)",
        ),
        Edit::Release => ("Stop checking this chat’s goal?", "Stop checking", ""),
        Edit::Handoff if form.receipt.is_some() => ("Handed over", "Done", ""),
        Edit::Handoff => ("Hand over this task", "Hand over", ""),
    };
    let mut menus = Vec::new();
    let mut body = col().w_full().gap(6.);
    if form.kind == Edit::Release {
        body = body.pt(16.);
        body = body.child(
            label(
                "Catalyst stops checking its goal and rules until you give it a new task.",
                14.,
                400.,
                p.secondary_text,
            )
            .font(k.ty.ui)
            .key("session-release")
            .wrap(),
        );
    } else if form.kind == Edit::Handoff {
        body = body.child(handoff::view(s, doc, form, p, k, &mut menus));
    } else {
        if form.kind != Edit::Goal {
            body = body.child(
                text(field_label)
                    .font(TextStyle::new(14., 500.).lh(19.25))
                    .color(p.foreground)
                    .wrap(),
            )
        }
        let paths = form.kind == Edit::Protect;
        let placeholder = match form.kind {
            Edit::Protect => ".github/workflows/**\nconfig.json",
            Edit::Goal => "",
            _ => "For example: Don’t change package.json",
        };
        let mut area = rune_kit::TextArea::new(&form.draft)
            .label(field_label)
            .placeholder(placeholder)
            .width(None)
            .wrap_anywhere()
            .on_edit(|s: &mut Desktop| {
                &mut s
                    .workspace
                    .action
                    .as_mut()
                    .expect("mounted session dialog")
                    .draft
            });
        let invalid = paths
            .then(|| {
                form.draft
                    .text
                    .lines()
                    .map(str::trim)
                    .filter(|p| !p.is_empty())
                    .find(|v| !protection_path(v))
            })
            .flatten();
        if invalid.is_some() {
            area = area.invalid(true)
        }
        let style = if paths {
            TextStyle::new(14., 400.).mono().lh(20.)
        } else {
            k.ty.ui
        };
        body = body.child(form.size.field(area, "session-draft", style, p, k, |s| {
            s.workspace.action.as_mut().map(|form| &mut form.size)
        }));
        if paths {
            let left = remaining(doc).unwrap_or_default();
            body=body.child(text(format!("The agent can’t change these until this chat ends. You can protect {left} more.")).color(p.muted).font(k.ty.ui.lh(21.)).wrap());
            if let Some(path) = invalid {
                body = body.child(
                    label(
                        format!("Use paths inside this project, like src/**: {path}"),
                        12.,
                        400.,
                        p.muted,
                    )
                    .role("alert")
                    .key("session-path-error")
                    .wrap_anywhere(),
                )
            }
        }
    }
    let cancel = |s: &mut Desktop| s.workspace.action = None;
    let secondary = |button: Button| {
        button
            .build(k)
            .h(36.)
            .px(16.)
            .fill(crate::theme::control_on_card(k))
            .border(1., if k.dark { p.input } else { p.border })
            .border_layout()
            .shadow(1., 2., rune::Color::BLACK.alpha(0.05))
    };
    let mut back = secondary(
        Button::new("Cancel")
            .variant(ButtonVariant::Ghost)
            .on_press(cancel),
    )
    .key("cancel-session-action")
    .press_on_return();
    if field_label.is_empty() {
        back = back.autofocus()
    }
    let submit = Button::new(confirm).variant(action_variant(form.kind));
    let submit = submit.disabled(!edits::enabled(s)).on_press(edits::confirm);
    let body = body.children(edits::error(s, p, k));
    let actions = row().pt(4.).w_full().gap(8.).justify_end();
    let actions = if form.receipt.is_some() {
        actions.child(
            secondary(
                Button::new("Done")
                    .variant(action_variant(form.kind))
                    .on_press(cancel),
            )
            .key("handoff-done")
            .autofocus()
            .press_on_return(),
        )
    } else {
        let submit = if form.kind == Edit::Handoff {
            secondary(submit)
        } else {
            submit.build(k)
        };
        actions
            .child(back)
            .child(submit.key("session-confirm").press_on_return())
    };
    let content = col()
        .w_full()
        .gap(16.)
        .padding(25.)
        .child(
            text(title)
                .font(TextStyle::new(18., 600.).mono().lh(28.))
                .color(p.foreground)
                .role("heading"),
        )
        .child(body)
        .child(actions);
    let dialog = col()
        .key("session-action-dialog")
        .role(if form.kind == Edit::Release {
            "alertdialog"
        } else {
            "dialog"
        })
        .label(title)
        .w_full()
        .max_w(if form.kind == Edit::Release {
            512.
        } else {
            480.
        })
        .min_h(0.)
        .shrink()
        .radius(16.)
        .border(1., p.border)
        .fill(p.card)
        .shadow(8., 18., rune::Color::BLACK.alpha(0.1))
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .child(content);
    // Escape closes only what there is nothing left to decide in.
    let dialog = if form.receipt.is_some() {
        dialog.modal(true, cancel).modal_click_outside(false)
    } else {
        dialog.modal_trap()
    };
    layers.push(crate::shell::dialog_layer(dialog, p));
    layers.extend(menus);
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn protection_accepts_only_bounded_project_relative_globs() {
        for path in [
            "src/**",
            "config.json",
            "[a-c]*/a",
            "file?.rs",
            "folder/**/data.yml",
        ] {
            assert!(protection_path(path), "{path}")
        }
        for path in [
            "",
            "..",
            "/root",
            "C:/root",
            "dir//name",
            "foo**",
            "dir/{a,b}",
            "x[abc",
            "[-x]",
            "a\nb",
            "a\\b",
            &"á".repeat(257),
        ] {
            assert!(!protection_path(path), "{path}")
        }
    }
}

#[cfg(test)]
mod transaction_tests {
    use super::*;
    use serde_json::json;
    #[test]
    fn locked_and_released_rules_never_open_for_editing() {
        let mut s = Desktop::default();
        s.nav.go(crate::Section::Workspace);
        s.scope = Route::Ready;
        s.filters.session = Some("chat".into());
        s.docs.insert("session_detail",json!({"schema_version":1,"session_id":"one","session_ref":"chat","goal":{"status":"released","text":"prior"},"constraints":[
            {"source":"repo","uid":"one","text":"Repo"},
            {"source":"org","uid":"two","text":"Org"},
            {"source":"group","uid":"three","text":"Group"},
            {"source":"prompt","uid":"four","text":"Prior","released":true},
            {"source":"prompt","uid":"five","text":"Developer"}
        ]}));
        command(&mut s, "session:release");
        assert!(s.workspace.action.is_none());
        for uid in ["one", "two", "three", "four", "stale"] {
            begin(&mut s, Edit::ExistingRule, Some(uid));
            assert!(s.workspace.action.is_none());
        }
        begin(&mut s, Edit::ExistingRule, Some("five"));
        assert_eq!(s.workspace.action.as_ref().unwrap().draft.text, "Developer");
        s.refresh();
        assert!(s.workspace.action.is_none());
    }
}
