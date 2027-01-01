//! Puts back the files Catalyst saved before a local destructive command.
//!
//! It first asks what would come back and shows that. A file that changed after
//! the command is left alone unless the developer ticks the box that says so.
//! That run names the changed files that were shown: if they are no longer
//! those, nothing is written and the new list replaces the old one.
use super::*;
use crate::shell::{dialog_layer, icon_tile, spinner};
use rune_kit::Checkbox;
#[cfg(test)]
#[path = "restore_tests.rs"]
mod restore_tests;

const CHANGE: &str = "restore";
const OUTDATED: &str =
    "This version of Catalyst can’t restore these files. Update Catalyst and try again.";

pub(super) struct Open {
    id: String,
    /// Which of a call's snapshots this is, when it saved several.
    part: Option<(usize, usize)>,
    preview: Option<Value>,
    done: Option<Value>,
    overwrite: bool,
    stale: bool,
    error: Option<String>,
}

fn strings(v: &Value) -> bool {
    v.as_array().is_some_and(|a| a.iter().all(Value::is_string))
}
fn valid(doc: &Value) -> bool {
    let snapshot = &doc["snapshot"];
    let plan = |c: &Value| {
        c["path"].is_string()
            && matches!(field(c, "action"), "restore" | "delete" | "conflict")
            && (c.get("reason").is_none()
                || matches!(
                    field(c, "reason"),
                    "left_by_command" | "changed_after_command" | "unverified"
                ))
    };
    let digest = |v: &str| {
        v.len() == 64
            && v.bytes()
                .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
    };
    let result = |r: &Value| {
        ["restored", "deleted", "refused", "failed"]
            .iter()
            .all(|key| strings(&r[*key]))
            && r.get("safety_snapshot").is_none_or(Value::is_string)
            && r.get("stale_preview").is_none_or(Value::is_boolean)
    };
    doc["schema_version"] == 1
        && snapshot["id"].is_string()
        && snapshot["repo"].is_string()
        && doc["dry_run"].is_boolean()
        && doc["plan"].as_array().is_some_and(|p| p.iter().all(plan))
        && doc.get("staged_removals").is_none_or(strings)
        && doc
            .get("conflicts_digest")
            .is_none_or(|v| v.as_str().is_some_and(digest))
        && doc.get("result").is_none_or(result)
}

/// The dialog, if it is still open for this snapshot.
fn opened<'a>(s: &'a mut Desktop, id: &str) -> Option<&'a mut Open> {
    s.workspace.restore.as_mut().filter(|open| open.id == id)
}
pub(super) fn open(s: &mut Desktop, id: &str, part: Option<(usize, usize)>) {
    if !s.can_change() || s.workspace.restore.is_some() || s.changes.busy(CHANGE) {
        return;
    }
    s.workspace.restore = Some(Open {
        id: id.to_owned(),
        part,
        preview: None,
        done: None,
        overwrite: false,
        stale: false,
        error: None,
    });
    let asked = id.to_owned();
    s.change(
        CHANGE,
        &["restore", id, "--dry-run"],
        None,
        move |s, answer| {
            let Some(open) = opened(s, &asked) else {
                return;
            };
            match answer {
                Ok(doc) if valid(&doc) => open.preview = Some(doc),
                Ok(_) => open.error = Some(OUTDATED.into()),
                Err(failure) => open.error = Some(crate::changes::in_app_words(failure.text())),
            }
        },
    );
}
fn close(s: &mut Desktop) {
    if !s.changes.busy(CHANGE) {
        s.workspace.restore = None
    }
}
fn restore(s: &mut Desktop) {
    if s.changes.busy(CHANGE) {
        return;
    }
    let Some(open) = &mut s.workspace.restore else {
        return;
    };
    let Some(preview) = &open.preview else { return };
    let digest = preview["conflicts_digest"].as_str().map(str::to_owned);
    open.error = None;
    open.stale = false;
    let id = open.id.clone();
    let mut args = vec!["restore", &*id];
    if open.overwrite
        && let Some(digest) = &digest
    {
        args.extend(["--overwrite-changed", "--conflicts-digest", digest]);
    }
    let asked = id.clone();
    s.change(CHANGE, &args, None, move |s, answer| {
        let Some(open) = opened(s, &asked) else {
            return;
        };
        match answer {
            Ok(doc) if !valid(&doc) => open.error = Some(OUTDATED.into()),
            Ok(doc) if doc["result"]["stale_preview"] == true => {
                open.preview = Some(doc);
                open.overwrite = false;
                open.stale = true;
            }
            Ok(doc) => open.done = Some(doc),
            Err(failure) => open.error = Some(crate::changes::in_app_words(failure.text())),
        }
    });
}

fn plural(n: usize, one: &str) -> String {
    super::timeline_log::plural(n as u64, one)
}
fn copy(words: impl Into<String>, p: Palette) -> El {
    text(words.into())
        .font(TextStyle::new(14., 400.).lh(20.))
        .color(p.secondary_text)
        .wrap()
}
/// A list that scrolls when it is long. The paths wrap and are never cut.
fn paths(label: &str, items: &[&str], p: Palette) -> El {
    col()
        .role("list")
        .label(label)
        .key(format!("restore-{label}"))
        .w_full()
        .max_h(160.)
        .px(13.)
        .py(9.)
        .radius(10.)
        .border(1., p.border)
        .fill(p.sunken.alpha(0.4))
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .children(items.iter().map(|path| {
            text((*path).to_owned())
                .font(TextStyle::new(12., 400.).mono().lh(16.))
                .color(p.secondary_text)
                .py(2.)
                .role("listitem")
                .wrap_anywhere()
        }))
}
fn part(region: &str) -> El {
    col().w_full().gap(6.).role("region").label(region)
}
fn headed(part: El, title: String, about: &str, p: Palette) -> El {
    let part = part.child(
        text(title)
            .font(TextStyle::new(14., 600.).lh(20.))
            .color(p.foreground)
            .role("heading")
            .wrap(),
    );
    if about.is_empty() {
        return part;
    }
    part.child(
        text(about.to_owned())
            .font(TextStyle::new(12., 400.).lh(16.))
            .color(p.muted)
            .wrap(),
    )
}
fn titled_error(title: &str, message: &str, p: Palette, k: &Kit) -> El {
    col()
        .w_full()
        .role("alert")
        .radius(12.)
        .px(17.)
        .py(13.)
        .gap(2.)
        .fill(p.error_surface)
        .child(crate::pages::alert_title(title, p).color(p.danger.fg))
        .child(
            text(message.to_owned())
                .font(k.ty.ui.lh(20.))
                .color(p.danger.fg)
                .wrap_anywhere(),
        )
}
fn staged(items: &[&str], p: Palette) -> Option<El> {
    if items.is_empty() {
        return None;
    }
    let words = format!(
        "Git still has {} marked for deletion. Catalyst has put {} back, but you’ll need to undo the deletion in Git as well. (Technical details: ",
        plural(items.len(), "of these file"),
        if items.len() == 1 { "it" } else { "them" },
    );
    let command = "git restore --staged";
    let at = words.len();
    Some(
        part("Removals still staged")
            .child(copy(format!("{words}{command}.)"), p).spans(vec![
                rune::Span::new(at, at + command.len()).mono().size(12.),
            ]))
            .child(paths("Staged removals", items, p)),
    )
}
fn list(v: &Value) -> Vec<&str> {
    array(v).iter().filter_map(Value::as_str).collect()
}

/// What is true of files left alone, by what was recorded for each.
fn left_alone(refused: &[&str], plan: &[Value]) -> String {
    let n = refused.len();
    let unverified = plan
        .iter()
        .filter(|c| c["reason"] == "unverified" && refused.contains(&field(c, "path")))
        .count();
    let was = if n == 1 { "was" } else { "were" };
    let files = plural(n, "file");
    if unverified == 0 {
        format!("{files} changed since the command and {was} left alone.")
    } else if unverified == n {
        let have = if n == 1 { "has" } else { "have" };
        format!("{files} {have} changed since and {was} left alone.")
    } else {
        format!(
            "{files} {was} left alone: {} changed since the command, {unverified} differ from what it left (newer work, or its own output).",
            n - unverified
        )
    }
}
fn result(doc: &Value, p: Palette, k: &Kit) -> El {
    let r = &doc["result"];
    let restored = list(&r["restored"]);
    let deleted = list(&r["deleted"]);
    let refused = list(&r["refused"]);
    let failed = list(&r["failed"]);
    let summary = if restored.is_empty() && deleted.is_empty() {
        "No files were changed.".to_owned()
    } else {
        let removed = if deleted.is_empty() {
            String::new()
        } else {
            format!(", removed {}", plural(deleted.len(), "file"))
        };
        format!("Put back {}{removed}.", plural(restored.len(), "file"))
    };
    let mut body = col().w_full().gap(12.).role("status").child(
        copy(summary, p)
            .font(TextStyle::new(14., 600.).lh(20.))
            .color(p.foreground),
    );
    if !refused.is_empty() {
        body = body.child(
            part("Files left alone")
                .child(copy(left_alone(&refused, array(&doc["plan"])), p))
                .child(paths("Left alone", &refused, p)),
        );
    }
    if !failed.is_empty() {
        let title = format!("{} could not be written", plural(failed.len(), "file"));
        body = body.child(
            part("Files that could not be written")
                .child(titled_error(
                    &title,
                    "Check that the files are not open in another program and that you can write to them, then restore again.",
                    p,
                    k,
                ))
                .child(paths("Not written", &failed, p)),
        );
    }
    let mut removals = list(&doc["staged_removals"]);
    removals.retain(|path| restored.contains(path));
    body = body.children(staged(&removals, p));
    if let Some(head) = r["head_was"].as_str().filter(|head| !head.is_empty()) {
        let head: String = head.chars().take(12).collect();
        let words = "The branch was at ";
        body = body.child(
            copy(
                format!("{words}{head} when the files were saved. Restoring puts the files back, not the branch."),
                p,
            )
            .spans(vec![
                rune::Span::new(words.len(), words.len() + head.len())
                    .mono()
                    .size(12.),
            ]),
        );
    }
    if r["safety_snapshot"].as_str().is_some_and(|v| !v.is_empty()) {
        body = body.child(copy(
            "Catalyst saved the files you replaced, so you can undo this from the timeline.",
            p,
        ));
    }
    body
}

/// The files of a plan, by what restoring would do with each.
struct Plan<'a> {
    back: Vec<&'a str>,
    removed: Vec<&'a str>,
    changed: Vec<&'a str>,
    unverified: Vec<&'a str>,
}
fn sort(doc: &Value) -> Plan<'_> {
    let pick = |action: &str, unverified: Option<bool>| {
        array(&doc["plan"])
            .iter()
            .filter(|c| {
                c["action"] == action
                    && unverified.is_none_or(|want| (c["reason"] == "unverified") == want)
            })
            .map(|c| field(c, "path"))
            .collect()
    };
    Plan {
        back: pick("restore", None),
        removed: pick("delete", None),
        changed: pick("conflict", Some(false)),
        unverified: pick("conflict", Some(true)),
    }
}

fn preview(open: &Open, doc: &Value, busy: bool, p: Palette, k: &Kit) -> El {
    let plan = sort(doc);
    let files = doc["snapshot"]["files"].as_u64().unwrap_or_default() as usize;
    let mut body = col().w_full().gap(16.).child(copy(
        format!(
            "Catalyst saved {} before the command ran. Restoring puts the files back as they were then. It doesn’t change anything in Git.",
            plural(files, "file")
        ),
        p,
    ));
    if open.stale {
        body = body.child(
            copy(
                "The changed files are not the ones you were shown, so nothing was written. Check this list and choose again.",
                p,
            )
            .color(p.warning.fg)
            .fill(p.warning.bg)
            .radius(10.)
            .px(12.)
            .py(8.)
            .role("alert"),
        );
    }
    if !plan.back.is_empty() {
        body = body.child(
            headed(
                part("Files that would be put back"),
                format!("Would be put back ({})", plan.back.len()),
                "",
                p,
            )
            .child(paths("Put back", &plan.back, p)),
        );
    }
    if !plan.removed.is_empty() {
        body = body.child(
            headed(
                part("Files that would be removed"),
                format!("Would be removed ({})", plan.removed.len()),
                "These files didn’t exist when Catalyst saved a copy, so restoring removes them.",
                p,
            )
            .child(paths("Removed", &plan.removed, p)),
        );
    }
    if !plan.changed.is_empty() || !plan.unverified.is_empty() {
        let mut changed = part("Files changed since the command");
        for (title, about, label, items) in [
            (
                "Changed since the command",
                "These were edited after it ran. They are left alone unless you choose to replace them.",
                "Changed since",
                &plan.changed,
            ),
            (
                "Differ from what the command left",
                "Catalyst could not tell whether these are newer work or the command's own output. They are left alone unless you choose to replace them.",
                "Differ from what the command left",
                &plan.unverified,
            ),
        ] {
            if !items.is_empty() {
                changed = headed(changed, format!("{title} ({})", items.len()), about, p)
                    .child(paths(label, items, p));
            }
        }
        let name = "Also replace the files changed since";
        let check = Checkbox::new(open.overwrite)
            .icon(k.glyph.check)
            .label(name)
            .hide_label()
            .disabled(busy || doc["conflicts_digest"].is_null())
            .on_toggle(|s: &mut Desktop| {
                if let Some(open) = &mut s.workspace.restore {
                    open.overwrite = !open.overwrite
                }
            })
            .build(&crate::theme::checks(k, p))
            .w(16.)
            .key("restore-overwrite");
        body = body.child(
            changed.child(
                row().w_full().gap(8.).pt(4.).items_start().child(check).child(
                    copy(
                        "Also replace these files. Their current content is saved first, so this can be undone too.",
                        p,
                    )
                    .grow(1.)
                    .shrink()
                    .min_w(0.),
                ),
            ),
        );
    }
    body = body.children(staged(&list(&doc["staged_removals"]), p));
    if let Some(error) = &open.error {
        body = body.child(titled_error("Could not restore", error, p, k));
    }
    body
}

pub(super) fn overlay(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    let Some(open) = &s.workspace.restore else {
        return;
    };
    let busy = s.changes.busy(CHANGE);
    let title = match open.part {
        Some((i, n)) => format!("Restore saved files ({i} of {n})"),
        None => "Restore saved files".to_owned(),
    };
    let nothing = open
        .preview
        .as_ref()
        .is_some_and(|doc| array(&doc["plan"]).is_empty());
    let mut icon = "camera";
    let mut width = 480.;
    let mut buttons = row().w_full().gap(8.).pt(4.).justify_end().child(
        crate::theme::dialog_button(
            k,
            if open.done.is_some() {
                "Done"
            } else {
                "Cancel"
            },
            |b| b.disabled(busy).on_press(close),
        )
        .key("restore-close"),
    );
    let body = if let Some(doc) = &open.done {
        icon = "check";
        result(doc, p, k)
    } else if nothing {
        icon = "check";
        copy(
            "Nothing to restore. Every file already matches what Catalyst saved.",
            p,
        )
    } else if let Some(doc) = &open.preview {
        width = 640.;
        let plan = sort(doc);
        let mut count = plan.back.len() + plan.removed.len();
        if open.overwrite {
            count += plan.changed.len() + plan.unverified.len()
        }
        let name = if busy {
            "Restoring…".to_owned()
        } else {
            format!("Restore {}", plural(count, "file"))
        };
        buttons = buttons.child(
            Button::new(name.clone())
                .variant(ButtonVariant::Contrast)
                .disabled(busy || count == 0)
                .label_with(move |font, color| {
                    let mut inside = row().gap(8.).items_center();
                    if busy {
                        inside = inside.child(spinner(16., color))
                    }
                    inside.child(text(name.clone()).font(font).color(color))
                })
                .on_press(restore)
                .build(k)
                .key("restore-confirm")
                .press_on_return(),
        );
        preview(open, doc, busy, p, k)
    } else if let Some(error) = &open.error {
        titled_error("Could not check this snapshot", error, p, k)
    } else {
        copy("Checking what would come back", p).role("status")
    };
    // Escape closes it when nothing is left to decide.
    let settled = open.done.is_some() || nothing;
    layers.push(dialog_layer(
        col()
            .key("restore-dialog")
            .role("dialog")
            .label(title.clone())
            .modal(true, move |s: &mut Desktop| {
                if settled {
                    close(s)
                }
            })
            .modal_click_outside(false)
            .w_full()
            .max_w(width)
            .min_h(0.)
            .shrink()
            .padding(25.)
            .gap(16.)
            .fill(p.card)
            .border(1., p.border)
            .radius(16.)
            .shadow(12., 24., rune::Color::BLACK.alpha(0.15))
            .scroll(ScrollSpec {
                stick_bottom: false,
            })
            .child(icon_tile(icon, p))
            .child(
                text(title)
                    .font(TextStyle::new(18., 600.).mono().lh(28.))
                    .color(p.foreground)
                    .role("heading")
                    .wrap(),
            )
            .child(body)
            .child(buttons),
        p,
    ));
}
