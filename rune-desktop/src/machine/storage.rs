use super::*;
impl Pane<'_> {
    pub(super) fn storage(
        &self,
        d: &Value,
        now: i64,
        reviews: Option<&Value>,
        layers: &mut Vec<El>,
    ) -> El {
        let mut pane = col().w_full().gap(28.);
        if !d["trash"].is_array()
            || !d["sessions"].is_array()
            || !d["live_bytes"].is_u64()
            || !d["config"]["cleanup"].is_boolean()
        {
            return self.note("Storage is unavailable. Try again.");
        }
        let cfg = &d["config"];
        if d["supported"] != true {
            pane = pane.child(self.note("Storage cleanup isn’t available here"))
        }
        if compatible(d) {
            let warnings = list(&d["warnings"]);
            if !warnings.is_empty() {
                let mut lines = vec![];
                if warnings.iter().any(|s| *s == "session") {
                    lines.push("A chat is using a lot of disk space.")
                }
                if warnings.iter().any(|s| *s == "critical") {
                    lines.push("Total usage reached the critical limit.")
                } else if warnings.iter().any(|s| *s == "total") {
                    lines.push("Total usage reached its warning limit.")
                }
                if warnings.iter().any(|s| *s == "disk") {
                    lines.push("Disk space is low.")
                }
                lines.push("Warnings never stop builds or delete anything.");
                pane = pane.child(
                    self.content("Review storage", lines.join(" "))
                        .padding(16.)
                        .radius(12.)
                        .border(1., self.p.warning.border)
                        .fill(self.p.warning_surface),
                );
            }
            let title = if d["incomplete"] == true {
                "Partial storage estimate"
            } else {
                "Storage estimates"
            };
            let mut scanned = format!(
                "Scanned {}",
                format_at(&d["scanned_at"], "%-m/%-d/%Y, %-I:%M:%S %p")
            );
            if let Some(free) = d["disk_free_percent"].as_f64() {
                scanned += &format!(" · {free:.1}% free")
            }
            let estimate = format!(
                "Pending release {} · Protected {} · Failed {}",
                bytes(num(d, "pending_bytes")),
                bytes(num(d, "protected_bytes")),
                bytes(num(d, "failed_bytes"))
            );
            let paragraph = |copy: String| {
                text(copy)
                    .font(TextStyle::new(14., 400.).lh(22.75))
                    .color(self.p.secondary_text)
                    .wrap()
                    .w_full()
            };
            let mut details = col()
                .grow(1.)
                .shrink()
                .min_w(0.)
                .child(self.title(title))
                .child(paragraph(scanned))
                .child(paragraph(estimate).mt(4.));
            if num(d, "unknown_count") > 0 {
                details = details.child(
                    paragraph(format!(
                        "Owner unknown · {} items · {} · View only",
                        num(d, "unknown_count"),
                        bytes(num(d, "unknown_bytes"))
                    ))
                    .mt(4.),
                );
            }
            details=details.child(paragraph("Only files Catalyst knows are temporary can go to the trash. If a chat goes quiet for 24 hours, Catalyst asks you rather than tidying up. Trash still uses space until emptied.".into()).mt(4.));
            let refresh =
                crate::theme::tinted_button(self.k, "Refresh", Some(self.p.secondary_text), |b| {
                    b.on_press(Desktop::refresh)
                })
                .key("refresh-machine");
            pane = pane.child(
                row()
                    .key("storage-estimates")
                    .w_full()
                    .padding(17.)
                    .radius(12.)
                    .border(1., self.p.border)
                    .fill(self.p.sunken)
                    .gap(16.)
                    .child(details)
                    .child(refresh),
            );
        } else {
            pane=pane.child(self.description("Read-only storage. Use a compatible Catalyst command-line tool to review or recover files."))
        }
        if d["supported"] == true && cfg["cleanup"] == false {
            pane = pane.child(self.line(
                self.content(
                    "Cleanup is off",
                    "Files your agents leave behind stay where they are. Trash below still works.",
                ),
                self.control("Turn on", false, |s| {
                    actions::configure_storage(s, "--cleanup", "on")
                }),
            ));
        }
        if let Some(notice) = &self.state.notice {
            pane = pane.child(
                text(notice.clone())
                    .font(self.k.ty.ui)
                    .color(self.p.secondary_text)
                    .role("status"),
            );
        }
        let mut trash = list(&d["trash"]);
        trash.sort_by_key(|t| std::cmp::Reverse((timestamp(&t["trashed_at"]), num(t, "bytes"))));
        let mut items = vec![];
        for t in trash {
            let path = field(t, "original_path");
            let mut detail = format!(
                "{} · trashed {} · {} · {}",
                agent(field(t, "provider")),
                when(&t["trashed_at"], now),
                via(t),
                bytes(num(t, "bytes"))
            );
            if t["restore_only"] == true {
                detail += " · Kept so you can restore it once nothing else is in its old place."
            } else if !t["purge_at"].is_null() {
                detail += &format!(
                    " · restore before {}",
                    format_at(&t["purge_at"], "%-m/%-d/%Y")
                )
            }
            let content = self
                .content(basename(path), "")
                .child(
                    text(path.to_owned())
                        .font(self.k.ty.mono)
                        .color(self.p.muted)
                        .w_full()
                        .wrap_anywhere()
                        .mt(2.),
                )
                .child(self.note(detail).mt(2.));
            let mut actions = self.actions();
            for name in trash_actions(d, t) {
                let action = if name == "Restore…" {
                    "restore"
                } else {
                    "empty"
                };
                let id = field(t, "id").to_owned();
                let key = format!("storage-{action}-{id}");
                let control = if reviews
                    .is_some_and(|docs| list(docs).into_iter().any(|r| matching(r, t, action)))
                {
                    let ink = (action == "empty").then_some(self.p.error_ink);
                    crate::theme::tinted_button(self.k, name, ink, |button| {
                        button.on_press(move |s: &mut Desktop| {
                            s.machine.review = Some((id.clone(), action.into()));
                        })
                    })
                } else if self.writable {
                    let ink = (action == "empty").then_some(self.p.error_ink);
                    crate::theme::tinted_button(self.k, name, ink, |button| {
                        button
                            .disabled(self.busy)
                            .on_press(move |s: &mut Desktop| review_storage(s, action, &id))
                    })
                } else {
                    self.unavailable(name, false)
                };
                actions = actions.child(
                    control
                        .key(key)
                        .label(format!("{} {path}", name.trim_end_matches('…'))),
                );
            }
            let line = self.line(content, actions);
            // A tour points at the first item.
            items.push(if items.is_empty() {
                col().w_full().child(line.key("tour-restore"))
            } else {
                line
            });
        }
        if items.is_empty() {
            items.push(self.item(
                "Trash is empty. Temporary files Catalyst tidies up appear here.",
                "",
                "",
            ))
        }
        let retention = match cfg["retention_days"].as_u64() {
            Some(1) => "a day".to_owned(),
            Some(n @ 2..=7) => {
                let words = ["two", "three", "four", "five", "six", "seven"];
                format!("{} days", words[n as usize - 2])
            }
            Some(n) => format!("{n} days"),
            None => "unknown".into(),
        };
        pane = pane.child(
            self.section("Trash", format!("Kept for {retention}"), items)
                .key("storage-trash"),
        );
        let mut sessions = vec![];
        for (s, paths) in on_disk(d) {
            let activity = match field(s, "activity") {
                "recent" => "Recent activity",
                "quiet" => "No recent activity",
                _ if !s["ended_at"].is_null() => "Finished",
                _ => "Unknown",
            };
            let mut total = num(s, "scratch_bytes");
            let mut detail = format!(
                "Scratch folder · {}\n{}",
                bytes(total),
                field(s, "scratch_dir")
            );
            for op in list(&s["operations"]) {
                total = total.saturating_add(num(op, "bytes"));
                detail += &format!("\n{} · {}", field(op, "state"), bytes(num(op, "bytes")));
            }
            for path in paths {
                total = total.saturating_add(num(path, "bytes"));
                detail += &format!("\n{} · {}", field(path, "path"), bytes(num(path, "bytes")));
            }
            if !field(s, "collection_error").is_empty() {
                detail += "\nSome files could not be counted."
            }
            let mut controls = self.actions().flex_wrap();
            if compatible(d)
                && d["supported"] == true
                && d["incomplete"] == false
                && s["reviewable"] == true
            {
                let review = |action: &'static str| {
                    let name = storage_words(action).expect("a known action").0;
                    let key = field(s, "key").to_owned();
                    self.control(&format!("{name}…"), false, move |s| {
                        review_storage(s, action, &key)
                    })
                };
                if s["keep"] != true {
                    controls = controls.child(review("keep"))
                }
                if s["finished"] != true && s["ended_at"].is_null() {
                    controls = controls.child(review("finish"))
                }
                if s["keep"] != true && cfg["cleanup"] == true {
                    for (state, action) in [("closed", "release"), ("retry", "retry")] {
                        if list(&s["operations"]).iter().any(|op| op["state"] == state) {
                            controls = controls.child(review(action))
                        }
                    }
                }
            }
            sessions.push(
                col()
                    .w_full()
                    .child(self.item(
                        format!("{} session · {activity}", agent(field(s, "provider"))),
                        format!(
                            "Last active {} · {}\n{detail}",
                            date(&s["last_seen"]),
                            bytes(total)
                        ),
                        "",
                    ))
                    .child(controls),
            );
        }
        if sessions.is_empty() {
            sessions.push(self.item("No chats have temporary files left on this disk.", "", ""))
        }
        let on = cfg["cleanup"] == true;
        let usable = self.writable && d["supported"] == true && compatible(d);
        let mut cleanup = crate::settings::switch("Clean up after agents", on)
            .disabled(!usable || self.busy)
            .on_toggle(move |s: &mut Desktop| {
                actions::configure_storage(s, "--cleanup", if on { "off" } else { "on" })
            })
            .build(self.k)
            .key("storage-cleanup");
        if !self.writable {
            cleanup = cleanup.help(READ_ONLY);
        }
        let days = cfg["retention_days"].as_u64().unwrap_or(7);
        let removable = list(&d["trash"])
            .iter()
            .any(|item| item["restore_only"] != true);
        let keep = self.choice(
            "Keep trashed items for",
            choices(&[1, 3, 7, 14, 30, 90], days, days_label),
            days,
            layers,
            move |s, chosen| {
                if chosen < days && removable {
                    // Shortening it removes items sooner, for good.
                    s.machine.ask = Some(Ask {
                        title: "Keep trashed items for less time?".into(),
                        body: vec![format!(
                            "Items trashed more than {} ago are removed at the next hourly cleanup and can't be restored.",
                            days_label(chosen)
                        )],
                        confirm: "Change",
                        destructive: true,
                        args: words(&[
                            "storage",
                            "config",
                            "--retention-days",
                            &chosen.to_string(),
                        ]),
                    });
                } else {
                    actions::configure_storage(s, "--retention-days", &chosen.to_string());
                }
            },
        );
        let purge = if !d["last_purge"]["at"].is_null() {
            let removed = match num(&d["last_purge"], "removed") {
                0 => String::new(),
                n => format!(", {n} removed"),
            };
            format!(
                "Last cleared {}{removed}.",
                when(&d["last_purge"]["at"], now)
            )
        } else {
            "The trash is cleared every hour.".into()
        };
        let cleanup_items=vec![
            self.line(self.content("Clean up after agents","Moves temporary files your agents have finished with to the trash. Anything still in use, or that Catalyst isn’t sure about, stays put."),cleanup),
            self.line(self.content("Keep trashed items for",purge),keep),
        ];
        pane = pane
            .child(self.section("Still on this disk", bytes(num(d, "live_bytes")), sessions))
            .child(
                self.section("Cleanup", "", cleanup_items)
                    .key("storage-settings"),
            );
        let mut budgets = vec![];
        let size: fn(u64) -> String = |n| format!("{n} GB");
        let share: fn(u64) -> String = |n| format!("{n}%");
        for (key, flag, label, options, unit) in [
            (
                "session_gib",
                "--session-gib",
                "Per chat",
                &[1, 2, 5, 10, 25][..],
                size,
            ),
            (
                "total_gib",
                "--total-gib",
                "Total usage",
                &[5, 10, 15, 25, 50],
                size,
            ),
            (
                "critical_gib",
                "--critical-gib",
                "Critical usage",
                &[10, 25, 50, 100],
                size,
            ),
            (
                "free_percent",
                "--free-percent",
                "Disk space below",
                &[5, 10, 15, 20],
                share,
            ),
        ] {
            if let Some(n) = cfg[key].as_u64().filter(|_| compatible(d)) {
                let field = self.choice(
                    label,
                    choices(options, n, unit),
                    n,
                    layers,
                    move |s, chosen| actions::configure_storage(s, flag, &chosen.to_string()),
                );
                budgets.push(self.line(self.content(label, ""), field))
            }
        }
        if !budgets.is_empty() {
            pane = pane.child(self.section(
                "Storage warnings",
                "Warnings only. Nothing is stopped or deleted.",
                budgets,
            ))
        }
        pane
    }
}

fn days_label(days: u64) -> String {
    match days {
        1 => "1 day".into(),
        7 => "1 week".into(),
        14 => "2 weeks".into(),
        30 => "1 month".into(),
        90 => "3 months".into(),
        n => format!("{n} days"),
    }
}

/// The offered values, with the current one among them.
fn choices(offered: &[u64], current: u64, label: fn(u64) -> String) -> Vec<(u64, String)> {
    let mut all = offered.to_vec();
    all.push(current);
    all.sort_unstable();
    all.dedup();
    all.into_iter().map(|n| (n, label(n))).collect()
}

// The fixture export deliberately omits apply tokens. Match the whole visible
// item identity again when opening a dialog so stale selections cannot leak.
pub(super) fn matching(record: &Value, item: &Value, action: &str) -> bool {
    matches!(action, "restore" | "empty")
        && record["action"] == action
        && item["id"]
            .as_str()
            .is_some_and(|id| !id.is_empty() && record["key"] == id)
        && item["bytes"].is_u64()
        && record["bytes"] == item["bytes"]
        && item["original_path"].is_string()
        && record["paths"]
            .as_array()
            .is_some_and(|paths| paths.len() == 1 && paths[0] == item["original_path"])
        && record["excluded"]
            .as_array()
            .is_some_and(|paths| paths.iter().all(Value::is_string))
        && record.as_object().is_some_and(|obj| obj.len() == 5)
}

/// The preview a recording holds for the selected item. It carries no token.
fn recorded(s: &Desktop) -> Option<&Value> {
    let (id, action) = s.machine.review.as_ref()?;
    let inventory = s.docs.get("storage")?;
    let item = list(&inventory["trash"])
        .into_iter()
        .find(|t| t["id"] == id.as_str())?;
    let name = if action == "restore" {
        "Restore…"
    } else {
        "Remove permanently…"
    };
    if !trash_actions(inventory, item).contains(&name) {
        return None;
    }
    list(s.docs.get("storage_reviews")?)
        .into_iter()
        .find(|r| matching(r, item, action))
}

pub(crate) fn with_review(content: El, s: &Desktop, p: Palette, k: &Kit) -> El {
    let live = s.machine.preview.as_ref();
    let Some(record) = live.or_else(|| recorded(s)) else {
        return content;
    };
    let (id, action) = (field(record, "key"), field(record, "action"));
    let Some((caption, effect)) = storage_words(action) else {
        return content;
    };
    let live = live.is_some();
    let busy = actions::running(s);
    let mut layers = Vec::new();
    // A running change cannot be called back, so the dialog waits for it.
    let close = move |s: &mut Desktop| {
        if !busy {
            s.machine.review = None;
            s.machine.preview = None;
        }
    };
    let confirm = Button::new(caption);
    let confirm = if live {
        let button = confirm
            .variant(ButtonVariant::Contrast)
            .disabled(busy)
            .on_press(apply_storage)
            .build(k);
        if action == "empty" {
            button.fill(crate::theme::destructive_fill(k, p))
        } else {
            button
        }
    } else {
        confirm.disabled(true).help(READ_ONLY).build(k)
    };
    let mut dialog = rune_kit::Dialog::new("storage-review", format!("{caption}?"))
        .open(true)
        .fit()
        .on_close(close)
        .child(crate::shell::label(effect, 14., 400., p.secondary_text).wrap())
        .child(
            crate::shell::label(
                format!(
                    "{id} · {} estimated ({} bytes)",
                    bytes(num(record, "bytes")),
                    num(record, "bytes")
                ),
                14.,
                600.,
                p.foreground,
            )
            .wrap_anywhere(),
        );
    for path in list(&record["paths"]) {
        dialog = dialog.child(
            crate::shell::label(path.as_str().unwrap_or_default(), 14., 400., p.foreground)
                .wrap_anywhere(),
        );
    }
    dialog = dialog.child(crate::shell::label("Excluded", 14., 600., p.foreground));
    let excluded = list(&record["excluded"]);
    if excluded.is_empty() {
        dialog = dialog.child(crate::shell::label(
            "None within this selection.",
            14.,
            400.,
            p.secondary_text,
        ));
    }
    for path in excluded {
        dialog = dialog.child(
            crate::shell::label(
                path.as_str().unwrap_or_default(),
                14.,
                400.,
                p.secondary_text,
            )
            .wrap_anywhere(),
        );
    }
    dialog
        .child(
            row()
                .w_full()
                .justify_end()
                .gap(8.)
                .child(crate::shell::button(k, "Cancel", close).key("storage-review-cancel"))
                .child(confirm.key("storage-review-confirm")),
        )
        .build(k, &mut layers);
    rune_kit::root(content, layers)
}
