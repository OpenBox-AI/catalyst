//! Commands that ran away and were stopped, and the switch that stops them.
use super::*;

/// Every state a stopped command can be in, and its badge.
fn state_label(incident: &Value) -> &'static str {
    match field(incident, "state") {
        "waiting" => "Waiting for fix",
        "trial" => "Trial allowed",
        "needs_you" => "Needs you",
        "allowed" => "One run allowed",
        "blocked" => "Kept blocked",
        "resolved" => "Resolved",
        _ => "Stopped",
    }
}

/// When a command was last stopped, as far as the record says: an answer or a
/// fix also moves `updated`.
fn stopped_at(incident: &Value) -> &Value {
    let at = if incident["state"] == "needs_you" {
        "updated"
    } else {
        "created"
    };
    &incident[at]
}

fn stopped_when(incident: &Value, now: i64) -> String {
    let when = relative(stopped_at(incident), now);
    let times = match num(incident, "times") {
        0 | 1 => return format!("stopped {when}"),
        2 => "twice".to_owned(),
        n => format!("{n} times"),
    };
    let which = if incident["state"] == "needs_you" {
        "last"
    } else {
        "first"
    };
    format!("stopped {times}, {which} {when}")
}

/// The most it used before it was stopped, in plain words.
fn peak(incident: &Value) -> String {
    let disk = |name: &str| {
        let bytes = incident[name].as_f64().unwrap_or(0.);
        gb(&(bytes / 1024. / 1024.).into())
    };
    match field(incident, "why") {
        "memory" => format!("Reached {} of memory.", gb(&incident["peak_mb"])),
        "disk" => format!(
            "Wrote {}, with {} of disk space left.",
            disk("wrote_b"),
            disk("free_b")
        ),
        _ => {
            let (most, copies) = (num(incident, "peak"), num(incident, "copies"));
            let program = field(incident, "program");
            if program.is_empty() || copies < 2 {
                return format!("Reached {most} processes.");
            }
            let copies = if copies >= most {
                "all".to_owned()
            } else {
                copies.to_string()
            };
            format!("Reached {most} processes, {copies} of them {program}.")
        }
    }
}

/// What happens next, where the state alone does not say it.
fn next(incident: &Value, config: &Value) -> String {
    let on = config["runaway_stop"] == true;
    let twice = match num(config, "run_processes") {
        0 => "up to twice the usual number of processes".to_owned(),
        n => format!("up to {} processes, twice the usual number", 2 * n),
    };
    let state = field(incident, "state");
    if state == "waiting" {
        let mut said = Vec::new();
        if incident["unresolved"] == true {
            said.push("The agent ended its turn without fixing it.".to_owned());
        }
        if on {
            said.push(format!(
                "If the cause lies outside the project, you can allow one run of {twice}."
            ));
        }
        return said.join(" ");
    }
    // Nothing is held back or limited while it is off.
    if !on {
        return String::new();
    }
    match state {
        "trial" => match num(config, "trial_processes") {
            0 => "The code changed, so it may run once.".into(),
            n => format!("The code changed, so it may run once with up to {n} processes."),
        },
        "needs_you" | "blocked" => format!(
            "If you allow one run, it may start {twice}, and Catalyst won’t stop it for using too much memory or disk."
        ),
        "allowed" => format!("It may start {twice}."),
        _ => String::new(),
    }
}

/// What needs an answer first, then the newest.
fn sorted(doc: &Value) -> Vec<&Value> {
    let mut all = list(&doc["incidents"]);
    all.sort_by_key(|i| {
        (
            i["state"] != "needs_you",
            std::cmp::Reverse(timestamp(stopped_at(i))),
        )
    });
    all
}

impl Pane<'_> {
    /// Left out where the CLI cannot stop such commands.
    pub(super) fn runaways(&self, doc: &Value, now: i64) -> Option<El> {
        let config = &doc["config"];
        let on = config["runaway_stop"].as_bool()?;
        let incidents = sorted(doc);
        let held = incidents.iter().any(|i| i["state"] != "resolved");
        let description = if on {
            "Catalyst stops an agent’s command that keeps starting copies of itself, or fills up memory or disk, and asks the agent to fix it.".to_owned()
        } else {
            let again = if held {
                " The commands below can run again until you turn it on."
            } else {
                ""
            };
            format!(
                "Off. Nothing stops an agent’s command that keeps starting copies of itself, or fills up memory or disk.{again}"
            )
        };
        let turn = words(&["resources", "config", "--runaway-stop=false"]);
        let theirs = self.guest && crate::runtime::guest::owner_only(&turn);
        let mut switch = crate::settings::switch("Runaway protection", on)
            .disabled(!self.writable || self.busy || theirs)
            .on_toggle(move |s: &mut Desktop| {
                if !on {
                    actions::send(s, &words(&["resources", "config", "--runaway-stop=true"]));
                    return;
                }
                s.machine.ask = Some(Ask {
                    title: "Turn off runaway protection?".into(),
                    body: vec![
                        "Catalyst will no longer stop a program that keeps starting copies of itself, or fills up memory or disk. It could freeze your computer.".into(),
                    ],
                    confirm: "Turn off",
                    destructive: false,
                    args: words(&["resources", "config", "--runaway-stop=false"]),
                });
            })
            .build(self.k)
            .key("resources-runaway-stop");
        if !self.writable || theirs {
            switch = switch.help(self.why());
        }
        let mut rows = vec![self.line(self.content("Stop runaway commands", description), switch)];
        if incidents.is_empty() {
            rows.push(self.description("Nothing has been stopped.").py(12.));
        } else {
            let mut stopped = col()
                .key("resources-stopped-commands")
                .w_full()
                .max_h((self.height * 0.6).min(512.))
                .scroll(rune::ScrollSpec {
                    stick_bottom: false,
                })
                .role("group")
                .label("Stopped commands")
                .focusable(true);
            for (i, incident) in incidents.into_iter().enumerate() {
                if i > 0 {
                    stopped = stopped.child(el().h(1.).w_full().fill(self.p.border));
                }
                stopped = stopped.child(self.incident(incident, config, now));
            }
            rows.push(stopped);
        }
        Some(self.group("Runaway protection", self.actions(), rows))
    }

    fn incident(&self, incident: &Value, config: &Value, now: i64) -> El {
        let id = field(incident, "id");
        let command = field(incident, "command");
        let project = field(incident, "project");
        let title = self
            .actions()
            .flex_wrap()
            .child(self.title(command).min_w(0.).shrink().wrap_anywhere())
            .child(self.badge(state_label(incident)));
        let part = |words: String| text(words).font(self.k.ty.ui).color(self.p.muted);
        let about = row()
            .w_full()
            .flex_wrap()
            .child(part(format!("{} · ", agent(field(incident, "agent")))))
            .child(
                part(basename(project).to_owned())
                    .key(format!("incident-project-{id}"))
                    .focusable(true)
                    .focus_ring(2., 0., self.p.ring)
                    .help(project.to_owned()),
            )
            .child(part(format!(" · {}", stopped_when(incident, now))));
        let left = if incident["left"] == true {
            "Some of its processes are still running.".to_owned()
        } else {
            String::new()
        };
        let story = [peak(incident), left, next(incident, config)]
            .into_iter()
            .filter(|v| !v.is_empty())
            .collect::<Vec<_>>()
            .join(" ");
        let mut content = col()
            .grow(1.)
            .min_w(0.)
            .shrink()
            .child(title)
            .child(about)
            .child(self.description(story).wrap_anywhere());
        if self.stacked {
            content = content.w_full();
        }
        let mut controls = self.actions().flex_wrap().justify_end();
        let state = field(incident, "state");
        let asks = matches!(state, "needs_you" | "blocked" | "waiting");
        if config["runaway_stop"] == true && asks {
            let answer = |name: &str, verb: &str| {
                self.act(name, false, &["resources", "incident", id, verb])
                    .label(format!("{name}: {command}"))
            };
            if state == "needs_you" {
                controls = controls.child(answer("Keep blocked", "block"));
            }
            controls = controls.child(answer("Allow one run", "allow"));
        } else {
            return row().w_full().py(12.).child(content);
        }
        if self.stacked {
            return col()
                .w_full()
                .py(12.)
                .gap(16.)
                .child(content)
                .child(controls.w_full());
        }
        self.line(content, controls)
    }
}
