use super::*;

/// The shipping app's words for what is missing here.
pub(crate) const WINDOWS: &str =
    "On Windows, Catalyst stops runaway commands but doesn’t manage memory.";

/// What the page says while the service it reads from is not running.
pub(crate) fn not_running(windows: bool, p: Palette) -> El {
    let title = if windows {
        "Runaway protection isn’t running"
    } else {
        "Resource management isn’t running"
    };
    crate::pages::callout(
        p,
        false,
        title,
        "It’s set up with Catalyst. Open Protection › Diagnostics to fix it, then come back.",
        row(),
    )
    .fill(p.sunken)
    .border(1., p.border)
}

const NO_COMMAND: &str = "Catalyst has no command to start it with, so start it yourself.";
/// Whether a program cannot be restored after a stop.
fn blocked(program: &Value) -> bool {
    !field(program, "restart_blocked").is_empty()
}
/// What a restored program starts without. Names only: Catalyst does not keep
/// the values.
fn without(program: &Value, action: &str) -> String {
    let names = program["restart_without"].as_array();
    let names: Vec<_> = names
        .into_iter()
        .flatten()
        .filter_map(Value::as_str)
        .collect();
    if names.is_empty() {
        return String::new();
    }
    let more = match names.len() {
        n @ 6.. => format!(" and {} more", n - 5),
        _ => String::new(),
    };
    let those = if names.len() == 1 { "that" } else { "those" };
    let names = names[..names.len().min(5)].join(", ");
    format!(" {action} starts it without {names}{more}. If it needs {those}, start it yourself.")
}

impl Pane<'_> {
    pub(super) fn resources(&self, d: &Value, review: Option<&Value>, now: i64) -> El {
        let mut pane = col().w_full().gap(28.);
        if !d["mem"].is_object() {
            return self.note("Resource information is unavailable.");
        }
        if !d["hot_since"].is_null() {
            let device = if cfg!(target_os = "macos") {
                "Mac"
            } else {
                "PC"
            };
            pane = pane.child(self.note(format!(
                "Your {device} is under heavy load. New builds wait and busy agents slow down until it recovers."
            )));
        }
        if !field(d, "fail_open").is_empty() {
            pane = pane.child(self.note(format!(
                "Catalyst is letting everything through for now: {}.",
                field(d, "fail_open")
            )));
        }
        let mut needs = vec![];
        for a in list(&d["approvals"]) {
            if a["state"] == "pending" && a["vault"].is_null() && live(a, now) {
                let from = a["from"]
                    .as_str()
                    .filter(|v| !v.is_empty())
                    .unwrap_or("a terminal");
                needs.push(
                    self.line(
                        self.content(
                            field(a, "what"),
                            format!(
                                "Asked from {from} {}. If that wasn’t you, deny it.",
                                relative(&a["created"], now)
                            ),
                        ),
                        self.actions()
                            .child(self.act("Deny", false, &["resources", "deny", field(a, "id")]))
                            .child(self.act(
                                "Approve",
                                true,
                                &["resources", "approve", field(a, "id")],
                            )),
                    ),
                );
            }
        }
        for l in list(&d["leaks"])
            .into_iter()
            .filter(|l| l["dismissed"] != true)
        {
            let action = if l["action"] == "restart" {
                "Restart"
            } else {
                "Stop"
            };
            needs.push(
                self.line(
                    self.content(
                        format!("{} keeps growing", field(l, "name")),
                        format!(
                            "{} → {} since {}, about {} an hour.{}",
                            gb(&l["start_mb"]),
                            gb(&l["now_mb"]),
                            relative(&l["since"], now),
                            gb(&l["rate_mb_per_hour"]),
                            list(&d["resources"])
                                .into_iter()
                                .find(|r| action == "Restart" && r["id"] == l["resource"])
                                .map(|r| without(r, action))
                                .unwrap_or_default()
                        ),
                    ),
                    self.actions()
                        .child(self.act(
                            "Leave it",
                            false,
                            &["resources", "leak", "dismiss", field(l, "id")],
                        ))
                        .child(self.act(
                            action,
                            true,
                            &["resources", "leak", "accept", field(l, "id")],
                        )),
                ),
            );
        }
        for w in list(&d["waiters"]) {
            let purpose = w["purpose"]
                .as_str()
                .filter(|v| !v.is_empty())
                .unwrap_or_else(|| field(w, "kind"));
            needs.push(self.item(
                format!(
                    "{} is waiting for {}",
                    agent(field(w, "agent")),
                    gb(&w["need_mb"])
                ),
                format!(
                    "{purpose} · waiting since {}. It starts when the memory is there.",
                    relative(&w["since"], now)
                ),
                "",
            ));
        }
        if !needs.is_empty() {
            pane = pane.child(self.section("Needs you", "", needs));
        }
        pane = pane.children(self.runaways(d, now));
        if self.windows {
            return pane.child(self.note(WINDOWS));
        }
        let mut rows = vec![];
        for (r, owner) in holdings(d) {
            let who = owner
                .map(|s| {
                    let repo = if field(s, "repo").is_empty() {
                        basename(field(s, "cwd"))
                    } else {
                        field(s, "repo")
                    };
                    let branch = field(s, "branch");
                    let name = agent(field(s, "agent"));
                    let mut parts = vec![repo.to_owned()];
                    if !branch.is_empty() {
                        parts.push(branch.into());
                    }
                    parts.push(format!("started by {name}"));
                    if s["priority"] == 1 {
                        parts.push("urgent".into())
                    }
                    parts.join(" · ")
                })
                .unwrap_or_else(|| "Not used by any chat".into());
            if let Some(mem) = r["mem_gb"].as_f64() {
                rows.push(self.line(
                    self.content(
                        format!("{} · {mem:.1} GB reserved", field(r, "kind")),
                        format!("{} · {who}", field(r, "purpose")),
                    ),
                    self.act("Free up", false, &["resources", "release", field(r, "id")]),
                ));
            } else {
                let name = field(r, "name");
                let key = format!("resource-{}", field(r, "id"));
                let mut title = self.actions().child(self.title(name));
                let pinned = r["pinned"] == true;
                let paused = !r["paused_at"].is_null();
                if pinned {
                    title = title.child(self.badge("Kept"))
                } else if !r["next_step"].is_null() && timestamp(&r["next_at"]).is_some() {
                    let at = relative(&r["next_at"], now);
                    let at = if at == "just now" { "now" } else { &at };
                    let stops = r["next_step"] == "stop";
                    title = title.child(if r["next_dry"] == true {
                        let verb = if stops { "stop" } else { "pause" };
                        self.toned(&format!("Would {verb} {at}"), self.p.neutral)
                    } else {
                        let verb = if stops { "Stops" } else { "Pauses" };
                        let state = if paused { "Paused · " } else { "" };
                        self.toned(&format!("{state}{verb} {at}"), self.p.warning)
                    });
                } else if paused {
                    title = title.child(self.badge("Paused"))
                }
                let detail = [who.as_str(), field(r, "detail")]
                    .into_iter()
                    .filter(|v| !v.is_empty())
                    .collect::<Vec<_>>()
                    .join(" · ");
                let mut content = col()
                    .grow(1.)
                    .min_w(0.)
                    .shrink()
                    .child(title)
                    .child(self.description(detail));
                if owner.is_none() {
                    let message = if !r["owner_gone_at"].is_null() {
                        format!(
                            "Left behind by a chat that ended {}.",
                            relative(&r["owner_gone_at"], now)
                        )
                    } else if r["ask_only"] == true {
                        "Catalyst only asks about this; it never pauses or stops it.".into()
                    } else if !r["orphan_since"].is_null() {
                        format!(
                            "Running unused since {}.",
                            relative(&r["orphan_since"], now)
                        )
                    } else {
                        String::new()
                    };
                    if !message.is_empty() {
                        content = content.child(self.note(message))
                    }
                }
                let controls = self
                    .actions()
                    .child(
                        text(gb(&r["mem_mb"]))
                            .font(self.k.ty.ui.mono())
                            .color(self.p.foreground),
                    )
                    .child(self.ask(
                        "Stop",
                        Ask {
                            title: format!("Stop {name}?"),
                            body: vec![format!(
                                "It frees about {}. {}",
                                gb(&r["mem_mb"]),
                                if blocked(r)
                                    && matches!(field(r, "kind"), "server" | "leftover-process")
                                {
                                    NO_COMMAND.to_owned()
                                } else {
                                    format!(
                                        "You can restore it from Recently stopped on this page.{}",
                                        without(r, "Restore")
                                    )
                                }
                            )],
                            confirm: "Stop",
                            destructive: true,
                            args: words(&["resources", "stop", field(r, "id")]),
                        },
                    ))
                    .child(self.menu(&key, &format!("Actions for {name}")));
                let id = field(r, "id");
                let mut choices = vec![];
                if paused {
                    choices.push(self.act("Resume", false, &["resources", "resume", id]))
                }
                choices.push(if pinned {
                    self.act("Stop keeping", false, &["resources", "unpin", id])
                } else {
                    self.act("Keep", false, &["resources", "pin", id])
                });
                rows.push(self.with_menu(&key, self.line(content, controls), choices));
            }
        }
        if rows.is_empty() {
            rows.push(self.item("No agent processes are running.", "", ""))
        }
        let mut right = self.actions();
        match num(&d["mem"], "pressure_level") {
            2 => right = right.child(self.badge("Warning")),
            4 => right = right.child(self.badge("Critical")),
            _ => {}
        }
        right = right.child(
            text(format!("{} free", gb(&d["mem"]["available_mb"])))
                .key("resources-memory")
                .font(self.k.ty.ui)
                .color(self.p.muted),
        );
        pane = pane.child(
            self.group("What’s using memory", right, rows)
                .key("resources-holders"),
        );
        let stopped: Vec<_> = list(&d["stopped"])
            .into_iter()
            .rev()
            .take(5)
            .map(|r| {
                let by = if r["by"] == "openbox" {
                    " by Catalyst"
                } else {
                    ""
                };
                let program = &r["resource"];
                let id = field(program, "id");
                let mut controls = self.actions().child(self.badge("Stopped"));
                let after = if blocked(program) {
                    format!(" {NO_COMMAND}")
                } else {
                    let restore = ["resources", "restore", id];
                    controls = controls.child(self.act("Restore", false, &restore));
                    without(program, "Restore")
                };
                self.line(
                    self.content(
                        field(program, "name"),
                        format!(
                            "Stopped {}{by}: {}. Freed {}.{after}",
                            relative(&r["stopped_at"], now),
                            field(r, "why"),
                            gb(&r["freed_mb"])
                        ),
                    ),
                    controls,
                )
            })
            .collect();
        if !stopped.is_empty() {
            pane = pane.child(self.section(
                "Recently stopped",
                format!("{} freed today", gb(&d["freed_today_mb"])),
                stopped,
            ))
        }
        if let Some(review) = review {
            let mut decisions = list(&review["decisions"]);
            decisions.sort_by_key(|r| {
                (
                    !field(r, "verdict").is_empty(),
                    std::cmp::Reverse(timestamp(&r["time"])),
                )
            });
            let mut rows: Vec<_> = decisions
                .into_iter()
                .take(12)
                .map(|r| {
                    let verb = match field(r, "action") {
                        "stop" => "Stopped",
                        "pause" => "Paused",
                        _ => "Freed",
                    };
                    let verb = if r["dry_run"] == true {
                        format!("Would have {}", verb.to_lowercase())
                    } else {
                        verb.into()
                    };
                    let verdict = match field(r, "verdict") {
                        "right" => "Marked right",
                        "wrong" => "Marked wrong",
                        _ => "",
                    };
                    let name = r["name"]
                        .as_str()
                        .filter(|s| !s.is_empty())
                        .unwrap_or_else(|| field(r, "resource"));
                    let mut content = self.content(
                        format!("{verb} {name}"),
                        format!(
                            "{} · {} · {}",
                            field(r, "why"),
                            gb(&r["mem_mb"]),
                            relative(&r["time"], now)
                        ),
                    );
                    if !field(r, "note").is_empty() {
                        content =
                            content.child(self.note(format!("Your note: {}", field(r, "note"))))
                    }
                    let controls = if verdict.is_empty() {
                        let mark = |name, verdict| {
                            self.act(
                                name,
                                false,
                                &["resources", "review", "mark", field(r, "id"), verdict],
                            )
                        };
                        self.actions()
                            .child(mark("Wrong", "wrong"))
                            .child(mark("Right", "right"))
                    } else {
                        self.badge(verdict)
                    };
                    self.line(content, controls)
                })
                .collect();
            if rows.is_empty() {
                rows.push(self.description("When Catalyst pauses or stops something, or would in practice mode, it shows up here for you to mark.").py(12.))
            }
            let section = self.section(
                "Decisions",
                if review["false_rate"].as_f64().is_some_and(|rate| rate < 0.) {
                    "None marked yet".to_owned()
                } else {
                    format!(
                        "{} of {} marked wrong",
                        num(review, "wrong"),
                        num(review, "reviewed")
                    )
                },
                rows,
            );
            pane = pane.child(section.key("resources-decisions"));
        } else {
            pane = pane.child(self.section(
                "Decisions",
                "",
                vec![self.description("Catalyst couldn’t read this right now. Try again.").py(12.)],
            ));
        }
        let (description, mode) = match d["config"]["dry_run"].as_bool() {
            Some(true) => (
                "Practice mode: Catalyst shows what it would pause or stop, without doing it. Mark its choices; when they look right, turn on auto-stop.",
                "Practice mode",
            ),
            Some(false) => (
                "Catalyst pauses, then stops, programs nothing is using, to free memory for your agents.",
                "Auto-stop",
            ),
            None => ("The current setting is unavailable.", "Unknown"),
        };
        let on = d["config"]["dry_run"] == false;
        let known = d["config"]["dry_run"].is_boolean();
        let mut switch = crate::settings::switch("Auto-stop", on)
            .disabled(!self.writable || !known || self.busy)
            .on_toggle(move |s: &mut Desktop| {
                if on {
                    actions::send(s, &words(&["resources", "config", "--dry-run", "true"]));
                    return;
                }
                s.machine.ask = Some(Ask {
                    title: "Turn on auto-stop?".into(),
                    body: vec![
                        "Catalyst will pause anything unused after a short wait, and stop it if it stays unused. Anything stopped can be restored.".into(),
                        "Things you start yourself, apps and virtual machines are only ever asked about.".into(),
                    ],
                    confirm: "Turn on",
                    destructive: false,
                    args: words(&["resources", "config", "--dry-run", "false"]),
                });
            })
            .build(self.k)
            .key("resources-auto-stop");
        if !self.writable {
            switch = switch.help(READ_ONLY);
        }
        let mut settings = vec![self.line(self.content("Auto-stop", description), switch)];
        for level in list(&d["trust_levels"]) {
            settings.push(self.item(
                field(level, "title"),
                field(level, "evidence"),
                if level["on"] == true {
                    "On"
                } else {
                    "Reports only"
                },
            ));
        }
        let settings = self.group("Auto-stop", self.badge(mode), settings);
        pane.child(settings.key("resources-mode"))
    }
}
