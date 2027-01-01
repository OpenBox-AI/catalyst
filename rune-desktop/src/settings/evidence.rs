//! Settings › Privacy. Archive data is shown as inert text; only an
//! explicitly confirmed, replayable copy can be removed from the preview.
use super::*;
use crate::{archive, theme::secondary_button};

fn capture(tool: &Value) -> (&'static str, &'static str) {
    match tool["capture"]["state"].as_str() {
        Some("enabled") => ("Prompts and command text, secrets removed", "Content"),
        Some("disabled") => ("Times and file names only", "Basic"),
        _ => ("", "Unknown"),
    }
}

fn badge(p: Palette, caption: &str) -> El {
    let (ink, fill, edge) = if caption == "Content" {
        (p.warning.fg, p.warning.bg, p.warning.border)
    } else {
        (p.secondary_text, p.background, p.border)
    };
    row()
        .items_center()
        .px(9.)
        .h(24.)
        .radius(12.)
        .fill(fill)
        .border(1., edge)
        .child(
            text(caption.to_owned())
                .font(TextStyle::new(12., 500.).lh(18.))
                .color(ink),
        )
}

fn disclosures(s: &Desktop, p: Palette, k: &Kit, page: El) -> El {
    if personal(s) {
        return page;
    }
    let mut tools = list(&doc(s, "status")["tools"])
        .iter()
        .filter(|t| t["selected"] == true)
        .filter_map(|t| {
            t["provider"]
                .as_str()
                .filter(|id| !id.is_empty())
                .map(|id| (id, t))
        })
        .peekable();
    if tools.peek().is_none() {
        return page;
    }
    let mut group = section(p, &format!("What leaves this {}", device(s)));
    for (id, tool) in tools {
        let (detail, caption) = capture(tool);
        let name = provider(id);
        let mut info = col().grow(1.).shrink().min_w(0.).child(
            row()
                .items_center()
                .gap(8.)
                .child(crate::marks::small(id, k.dark))
                .child(
                    text(name.to_owned())
                        .font(TextStyle::new(14., 600.).lh(20.))
                        .color(p.foreground)
                        .wrap(),
                ),
        );
        if !detail.is_empty() {
            info = info.child(paragraph(p, detail));
        }
        let target = id.to_owned();
        group = group.child(line(p)).child(
            row()
                .w_full()
                .items_center()
                .gap(16.)
                .py(12.)
                .key(format!("evidence-provider-{id}"))
                .role("button")
                .label(format!("{name} {detail} {caption}"))
                .focusable(true)
                .focus_ring(2., -2., p.ring)
                .press_on_return()
                .hover_fill(p.hover)
                .on_press(move |s: &mut Desktop| request_tab(s, &target))
                .child(info)
                .child(badge(p, caption)),
        );
    }
    page.child(group)
}

// Browser toFixed(1) rounds a positive half up, including 0.25 MiB.
fn size(bytes: u64) -> String {
    let tenths = (u128::from(bytes) * 10 + (1 << 19)) >> 20;
    format!("{}.{} MiB", tenths / 10, tenths % 10)
}
pub(crate) fn storage_note(used: u64, budget: u64) -> String {
    format!(
        "{} of {} used. Kept until you delete it. When it’s full, Catalyst can’t save more until you delete some.",
        size(used),
        size(budget)
    )
}
fn note(p: Palette, message: impl Into<String>) -> El {
    text(message)
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(p.muted)
        .wrap_anywhere()
}
fn warning(p: Palette, message: &str) -> El {
    text(message.to_owned())
        .font(TextStyle::new(14., 400.).lh(20.))
        .role("alert")
        .w_full()
        .px(17.)
        .py(13.)
        .radius(10.)
        .fill(p.error_surface)
        .color(p.danger.fg)
        .wrap_anywhere()
}
fn bytes(item: &Value, field: &str) -> u64 {
    item[field].as_u64().unwrap_or_default()
}
fn has_copies(storage: &Value) -> bool {
    !list(&storage["items"]).is_empty() || !list(&storage["unavailable"]).is_empty()
}

fn can_remove(s: &Desktop, id: &str) -> bool {
    (s.reader.is_none() || s.can_change())
        && !s.archive.busy
        && !id.is_empty()
        && archive::can_delete(s, id)
}
fn delete_button(s: &Desktop, k: &Kit, id: &str, index: usize, damaged: bool) -> El {
    let (title, prefix) = if damaged {
        ("Delete damaged copy", "evidence-delete-damaged")
    } else {
        ("Delete saved copy", "evidence-delete")
    };
    let target = id.to_owned();
    let font = k.ty.ui_medium;
    let enabled = can_remove(s, id);
    let mut button = Button::new(title)
        .variant(ButtonVariant::Ghost)
        .control_size(ControlSize::Small)
        .label_with(move |_, ink| text(title).font(font).color(ink))
        .disabled(!enabled)
        .on_press(move |s: &mut Desktop| {
            if can_remove(s, &target) && s.archive.confirming.is_none() {
                s.archive.error = None;
                s.archive.confirming = Some(target.clone());
            }
        })
        .build(k)
        .key(format!("{prefix}-{index}"));
    if !s.archive.busy && !enabled {
        button = button.help("Deleting this copy is unavailable in this preview.");
    }
    button
}
fn saved_row(s: &Desktop, p: Palette, k: &Kit, item: &Value, index: usize, damaged: bool) -> El {
    let id = item["id"].as_str().unwrap_or_default();
    let size = size(bytes(item, "bytes"));
    let title = if damaged {
        format!("{} · {size}", item["reason"].as_str().unwrap_or_default())
    } else {
        let source = match item["source_kind"].as_str() {
            Some("activity") => "Agent action",
            Some("finding") => "Finding",
            Some("test_run") => "Test run",
            _ => "Saved copy",
        };
        let at = crate::history::time(s, item["saved_at"].as_str().unwrap_or_default(), true);
        format!("{source} · {at}")
    };
    let mut words = col().grow(1.).shrink().min_w(0.).gap(2.).child(
        text(title)
            .font(k.ty.ui_medium)
            .color(p.foreground)
            .wrap_anywhere(),
    );
    let mut controls = row().gap(8.).items_center().flex_wrap().justify_end();
    if !damaged {
        let source = item["source_id"].as_str().unwrap_or_default();
        words = words.child(
            row()
                .w_full()
                .flex_wrap()
                .gap(0.)
                .child(note(p, format!("{size} · ")))
                .child(
                    text(source.to_owned())
                        .font(k.ty.mono.lh(18.))
                        .color(p.muted)
                        .min_w(0.)
                        .shrink()
                        .wrap_anywhere(),
                ),
        );
        let target = id.to_owned();
        let read = secondary_button(k, "Read saved copy", |b| {
            b.disabled(s.archive.busy).on_press(move |s: &mut Desktop| {
                if !s.archive.busy && s.archive.confirming.is_none() {
                    archive::show(s, &target);
                }
            })
        })
        .border_layout()
        .key(format!("evidence-read-{index}"));
        let caption = if item["completeness"] == "complete" {
            "Complete record"
        } else {
            "Missing parts"
        };
        controls = controls.child(badge(p, caption)).child(read);
    }
    controls = controls.child(delete_button(s, k, id, index, damaged));
    row()
        .w_full()
        .items_start()
        .px(24.)
        .py(16.)
        .gap(16.)
        .flex_wrap()
        .child(words.w(0.).min_w(145.))
        .child(controls.shrink().min_w(0.))
}

fn contents(s: &Desktop, bundle: &Value, p: Palette) -> El {
    let mut body = col()
        .w_full()
        .key("evidence-contents")
        .px(24.)
        .py(16.)
        .gap(8.)
        .child(
            text("Saved contents")
                .font(TextStyle::new(14., 600.).mono().lh(20.))
                .color(p.foreground)
                .role("heading"),
        );
    for part in list(&bundle["missing_parts"])
        .iter()
        .filter_map(Value::as_str)
    {
        body = body.child(note(p, part));
    }
    // Both themes use the same neutral-950 surface and neutral-100 ink.
    body.child(
        col()
            .w_full()
            .key("evidence-json")
            .max_h(340.)
            .scroll(ScrollSpec {
                stick_bottom: false,
            })
            .radius(6.)
            .padding(12.)
            .fill(rune::color::hex("#080c13").unwrap())
            .child(
                text(archive::display(s, bundle))
                    .font(TextStyle::new(12., 400.).mono().lh(18.))
                    .color(rune::color::hex("#edf1f8").unwrap())
                    .selectable(true)
                    .wrap_anywhere(),
            ),
    )
}

pub(super) fn view(s: &Desktop, p: Palette, k: &Kit, page: El) -> El {
    let page = disclosures(s, p, k, page);
    if !archive::available(s) {
        return page;
    }
    let data = archive::list(s);
    let storage = data.as_ref().unwrap_or(&Value::Null);
    let selected = s.archive.selected.as_ref().filter(|bundle| {
        list(&storage["items"])
            .iter()
            .any(|item| item["id"] == bundle["id"])
    });
    if !has_copies(storage) && s.archive.error.is_none() && selected.is_none() {
        return page;
    }
    let mut card = col()
        .w_full()
        .key("evidence-archive")
        .role("region")
        .label("Saved copies")
        .radius(12.)
        .border(1., p.border)
        .border_layout()
        .fill(p.card)
        .shadow(1., 3., rune::Color::BLACK.alpha(0.09))
        .child(
            row().px(24.).py(16.).child(
                text("Saved copies")
                    .font(TextStyle::new(16., 600.).mono().lh(24.))
                    .color(p.foreground)
                    .role("heading"),
            ),
        )
        .child(line(p));
    let mut status = col().w_full().gap(8.).px(24.).py(16.);
    if data.is_some() {
        status = status.child(note(
            p,
            storage_note(bytes(storage, "used_bytes"), bytes(storage, "budget_bytes")),
        ));
    }
    if let Some(message) = s.archive.error.as_deref() {
        status = status.child(warning(p, message));
        if data.is_none() {
            status = status.child(
                row().child(
                    secondary_button(k, "Try again", |b| {
                        b.disabled(s.archive.busy).on_press(archive::retry)
                    })
                    .key("evidence-retry"),
                ),
            );
        }
    }
    card = card.child(status);
    for (field, damaged) in [("items", false), ("unavailable", true)] {
        for (index, item) in list(&storage[field]).iter().enumerate() {
            card = card
                .child(line(p))
                .child(saved_row(s, p, k, item, index, damaged));
        }
    }
    if let Some(bundle) = selected {
        card = card.child(line(p)).child(contents(s, bundle, p));
    }
    page.child(card)
}

pub(crate) fn overlay(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    let Some(id) = s.archive.confirming.as_deref() else {
        return;
    };
    if s.nav.current() != Section::Settings
        || s.settings_tab != "privacy"
        || !archive::available(s)
        || s.reader.is_some() && !s.can_change()
    {
        return;
    }
    static TRASH: rune::Icon = rune::Icon::svg("trash-2", include_str!("../../assets/trash-2.svg"));
    let mut panel = col()
        .w_full()
        .max_w(512.)
        .shrink()
        .min_h(0.)
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .key("evidence-dialog")
        .role("alertdialog")
        .modal_trap()
        .label("Delete saved copy?")
        .padding(25.)
        .gap(16.)
        .radius(16.)
        .fill(p.card)
        .border(1., p.border)
        .shadow(8., 18., rune::Color::BLACK.alpha(0.1))
        .child(
            el().size(40., 40.)
                .radius(10.)
                .center()
                .fill(p.error_surface)
                .a11y_hidden()
                .child(rune::icon(&TRASH, 20.).color(p.destructive)),
        )
        .child(
            text("Delete saved copy?")
                .font(TextStyle::new(18., 600.).mono().lh(28.))
                .color(p.foreground)
                .role("heading"),
        )
        .child(
            text(
                "This copy will be deleted for good, and the original record may already be gone.",
            )
            .font(k.ty.ui)
            .color(p.secondary_text)
            .wrap(),
        );
    if let Some(error) = s.archive.error.as_deref() {
        panel = panel.child(warning(p, error));
    }
    let cancel = secondary_button(k, "Cancel", |b| {
        b.disabled(s.archive.busy).on_press(|s: &mut Desktop| {
            if !s.archive.busy {
                s.archive.confirming = None;
            }
        })
    })
    .h(36.)
    .px(16.)
    .key("evidence-cancel")
    .autofocus()
    .press_on_return();
    let target = id.to_owned();
    let confirm = Button::new("Delete")
        .variant(ButtonVariant::Ghost)
        .disabled(!can_remove(s, id))
        .label_with(move |font, _| text("Delete").font(font).color(rune::Color::WHITE))
        .on_press(move |s: &mut Desktop| {
            if s.archive.confirming.as_deref() == Some(target.as_str()) && can_remove(s, &target) {
                archive::delete(s, &target);
            }
        })
        .build(k)
        .fill(crate::theme::destructive_fill(k, p))
        .hover_fill(p.destructive.alpha(0.9))
        .key("evidence-confirm")
        .press_on_return();
    panel = panel.child(
        row()
            .w_full()
            .pt(4.)
            .gap(8.)
            .justify_end()
            .child(cancel)
            .child(confirm),
    );
    layers.push(dialog_layer(panel, p));
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn mixed_installation_discloses_only_selected_agents_and_opens_their_own_settings() {
        let mut state = Desktop::default();
        state.nav.go(Section::Settings);
        state.settings_tab = "privacy".into();
        state.docs.insert("config", json!({"provider":"codex"}));
        state.docs.insert("status",json!({
            "mode":"standalone",
            "tools":[
                {"provider":"claude-code","selected":true,"mode":"cloud","capture":{"state":"enabled"}},
                {"provider":"codex","selected":true,"capture":{"state":"disabled"}},
                {"provider":"muse","selected":false,"mode":"cloud"}
            ]}));
        let mut rt = rune::Runtime::new(
            state,
            |s, _| {
                view(
                    s,
                    Palette::new(false),
                    &crate::theme::kit(false),
                    col().w_full(),
                )
            },
            (672., 600.),
            rune::Env::new(false, 1.),
        );
        rt.frame(0.);
        assert!(rt.find("evidence-provider-claude-code").is_some());
        assert!(rt.find("evidence-provider-muse").is_none());
        let (x, y) = rt.find("evidence-provider-codex").unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(0.);
        assert_eq!(rt.state.settings_tab, "codex");
        assert_eq!(rt.state.generation, 0);
    }

    #[test]
    fn unselected_cloud_accounts_do_not_change_the_personal_section() {
        let mut state = Desktop::default();
        state.docs.insert("status",json!({"mode":"standalone","tools":[
            {"provider":"codex","selected":true},{"provider":"muse","selected":false,"mode":"cloud"}
        ]}));
        assert!(personal(&state));
        assert_eq!(capture(&Value::Null), ("", "Unknown"));
        assert_eq!(capture(&json!({"capture":{"state":"disabled"}})).1, "Basic");
        assert_eq!(
            capture(&json!({"capture":{"state":"enabled"}})).1,
            "Content"
        );
    }

    #[test]
    fn shows_only_available_records_or_an_error() {
        let mut doc = json!({"items":[],"unavailable":[]});
        assert!(!has_copies(&doc));
        doc["unavailable"] = json!([{"reason":"Unreadable"}]);
        assert!(has_copies(&doc));
        assert_eq!(size(1 << 30), "1024.0 MiB");
        assert_eq!(size(1024), "0.0 MiB");
        assert_eq!(size(1 << 18), "0.3 MiB");
    }
}
