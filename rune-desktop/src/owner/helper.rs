//! The installed command-line helper: a newer copy that is there already, one
//! that has to be updated, and agents that still use another copy.
use super::{admin, protect};
use crate::{Desktop, owner::label, setup::bundled_row::error, theme::Palette};
use rune::{El, col, row};
use rune_kit::Kit;
use serde_json::{Value, json};

const KEY: &str = "helper";
const MOVE: &str = "helper-move";

pub(super) fn look(s: &mut Desktop) {
    if s.owner.helper_known || s.owner.error("helper-read").is_some() {
        return;
    }
    s.own("helper-read", "install_status", json!({}), |s, reply| {
        if let Ok(view) = reply
            && !std::mem::replace(&mut s.owner.helper_known, true)
        {
            s.owner.helper = view.clone()
        }
    });
}

/// The commands that move every checked agent to the installed copy.
fn moves(status: &Value, stable: &str) -> Vec<Vec<String>> {
    let path = status["hook_cli_path"].as_str().unwrap_or_default();
    let current = status["hook_cli_current"].as_bool();
    if path.is_empty() || current.unwrap_or(path == stable) {
        return Vec::new();
    }
    let tools = status["tools"].as_array().into_iter().flatten();
    tools
        .filter(|t| t["governed"] == true)
        .filter_map(|t| {
            let mode = if t["mode"].is_string() {
                &t["mode"]
            } else {
                &status["mode"]
            };
            let mut args = vec!["init", "--provider", t["provider"].as_str()?];
            if mode == "standalone" {
                args.push("--standalone")
            }
            Some(args.into_iter().map(str::to_owned).collect())
        })
        .collect()
}
fn replace(s: &mut Desktop, command: &'static str) {
    s.own(KEY, command, json!({}), |s, reply| {
        if let Ok(view) = reply {
            s.owner.helper = view.clone();
            s.owner.helper_asked = false;
            s.reload()
        }
    });
}
fn move_agents(s: &mut Desktop) {
    let stable = s.owner.helper["report"]["cli_path"].as_str();
    let stable = stable.unwrap_or_default().to_owned();
    s.own_cli(MOVE, &["status", "--summary"], None, move |s, answer| {
        match answer {
            Ok(status) if status["tools"].is_array() => {
                s.owner.moving = moves(&status, &stable);
                next(s)
            }
            Ok(_) => {
                if let Some(run) = s.owner.runs.get_mut(MOVE) {
                    run.error = Some("Catalyst couldn’t confirm which version is checking your agents. Choose Repair in Agents.".into())
                }
            }
            Err(_) => {}
        }
    });
}
/// One agent after the other. One that needs an administrator holds the rest.
fn next(s: &mut Desktop) {
    if s.owner.moving.is_empty() {
        return s.reload();
    }
    let args = s.owner.moving.remove(0);
    let args: Vec<&str> = args.iter().map(String::as_str).collect();
    s.own_cli(MOVE, &args, None, |s, answer| {
        let Ok(reply) = answer else {
            s.owner.moving.clear();
            return s.reload();
        };
        let events = s.owner.run(MOVE).map(|run| run.events.clone());
        let step = admin::needed(&events.unwrap_or_default(), &reply, false, |s, done| {
            if !done {
                s.owner.moving.clear()
            }
            next(s)
        });
        match step {
            Some(step) => admin::request(s, step),
            None => next(s),
        }
    });
}

pub(super) fn notice(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let view = &s.owner.helper;
    let report = &view["report"];
    let word = |v: &Value| v.as_str().unwrap_or_default().to_owned();
    let newer = report["decision"]["action"] == "installed_newer";
    let update = view["provider_runtime_update"].as_str();
    let busy = s.owner.busy(KEY)
        || s.owner.running(MOVE)
        || !s.owner.moving.is_empty()
        || protect::protecting(s);
    let mut all = col().w_full().gap(8.);
    let mut any = false;
    let mut line = |all: El, words: String, button: Option<El>| {
        any = true;
        all.child(
            row()
                .w_full()
                .gap(12.)
                .items_center()
                .child(
                    label(words, 14., 400., p.secondary_text)
                        .grow(1.)
                        .shrink()
                        .min_w(0.)
                        .wrap(),
                )
                .children(button),
        )
    };
    let button = |title: &str, press: fn(&mut Desktop)| {
        crate::theme::secondary_button(k, title, |b| b.disabled(busy).on_press(press))
            .key("helper-action")
    };
    if update == Some("required") {
        let words = "Part of Catalyst needs updating to use the built-in agents.";
        let press = button("Update", |s| replace(s, "update_provider_cli"));
        all = line(all, words.into(), Some(press));
    }
    if update == Some("newer_installed") {
        let words = "This app is older than the rest of Catalyst. Update the app.";
        all = line(all, words.into(), None);
    }
    if newer && update.is_none() {
        let words = format!(
            "A newer version of Catalyst is installed ({}).",
            word(&report["installed_version"])
        );
        // Going back to an older helper takes a second press.
        let press = if s.owner.helper_asked {
            let title = format!("Replace with {}", word(&report["bundled_version"]));
            button(&title, |s| replace(s, "use_bundled_cli"))
        } else {
            button("Use this version", |s| s.owner.helper_asked = true)
        };
        all = line(all, words, Some(press));
    }
    let stable = word(&report["cli_path"]);
    if report.is_object() && !newer && !moves(&s.status, &stable).is_empty() {
        let words = "Your agents are being checked by another copy of Catalyst.";
        let press = button("Use this copy instead", move_agents);
        all = line(all, words.into(), Some(press));
    }
    let mut failed: Vec<String> = view["reinit_errors"]
        .as_array()
        .into_iter()
        .flatten()
        .map(word)
        .collect();
    failed.extend(view["error"].as_str().map(str::to_owned));
    failed.extend(s.owner.error(KEY).map(str::to_owned));
    failed.extend(s.owner.run(MOVE).and_then(|run| run.error.clone()));
    let any = any || !failed.is_empty();
    for why in failed {
        all = all.child(error("", &crate::changes::in_app_words(&why), p, k));
    }
    any.then(|| {
        all.padding(17.)
            .radius(12.)
            .fill(p.warning_surface)
            .border(1., p.warning.border)
            .key("helper-notice")
    })
}

// --- what a restore kept for each agent -------------------------------------

/// The agents' own settings from a restored backup. None is applied by itself.
pub(crate) fn restored(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let backup = &s.owner.backup;
    let choices = backup["setupChoices"].as_array().map(Vec::as_slice);
    let choices = choices.unwrap_or_default();
    let unreadable = backup["setupChoicesUnavailable"] == true;
    if !s.owner.connected()
        || backup["historyAvailable"] != true
        || backup["recoveryRequired"] == true
        || choices.is_empty() && !unreadable
    {
        return None;
    }
    let device = if cfg!(windows) { "PC" } else { "Mac" };
    let names = [
        (
            "content_capture",
            "Send prompts and command text".to_owned(),
        ),
        ("finops", "Model cost tracking".into()),
        ("local_constraints.enabled", "Local rule checks".into()),
        (
            "local_constraints.action",
            format!("What rules do on this {device}"),
        ),
    ];
    let mut all = col()
        .w_full()
        .max_w(1024.)
        .gap(12.)
        .child(crate::shell::heading("Restored agent settings", p));
    if unreadable {
        all = all.child(error("", "Catalyst couldn’t read the saved tool preferences. You can choose the settings for each tool after reconnecting it.", p, k));
    }
    for choice in choices {
        let id = choice["provider"].as_str().unwrap_or_default().to_owned();
        let name = crate::pages::provider(&id);
        let changes = &choice["changes"];
        let mut part =
            col()
                .w_full()
                .gap(6.)
                .child(label(name.to_owned(), 14., 600., p.foreground));
        for (key, title) in &names {
            let shown = match &changes[*key] {
                Value::Null => continue,
                Value::Bool(true) => "On",
                Value::Bool(false) => "Off",
                v if v == "block" => "Block",
                _ => "Warn",
            };
            part = part.child(
                row()
                    .w_full()
                    .child(label(title.clone(), 14., 400., p.foreground).grow(1.))
                    .child(label(shown, 14., 400., p.muted)),
            );
        }
        if changes["content_capture"] == true {
            part = part.child(label("With this on, your prompts and commands are kept in each chat’s timeline. If you’re connected to an organization, they’re also sent to OpenBox, with secrets removed first.",14.,400.,p.muted).wrap());
        }
        let mut tools = s.status["tools"].as_array().into_iter().flatten();
        let ready = tools.any(|t| {
            t["provider"] == id.as_str()
                && t["installed"] == true
                && t["governed"] == true
                && t["needs_registration"] != true
        });
        let key = format!("restored-{id}");
        if s.owner.applied.contains(&id) {
            let words = format!("{name} preferences applied.");
            all = all.child(part.child(label(words, 14., 400., p.foreground).role("status")));
            continue;
        }
        let (busy, control) = (s.changes.busy(&key), key.clone());
        let input = json!({"provider":id,"changes":changes});
        let title = format!("Apply {name} preferences");
        let apply = crate::theme::secondary_button(k, &title, |b| {
            b.disabled(!ready || busy || !s.can_change())
                .on_press(move |s: &mut Desktop| {
                    let id = id.clone();
                    let args = ["config", "set"];
                    s.change(control.clone(), &args, Some(input.clone()), |s, answer| {
                        if answer.is_ok() {
                            s.owner.applied.push(id);
                            s.reload()
                        }
                    })
                })
        });
        let mut line = row().gap(8.).items_center().child(apply.key(key.clone()));
        if !ready {
            let words = "Reconnect this tool before applying its preferences.";
            line = line.child(label(words, 14., 400., p.muted).shrink().wrap());
        }
        part = part.child(line);
        if let Some(why) = s.changes.error(&key) {
            part = part.child(error("", why.text(), p, k));
        }
        all = all.child(part);
    }
    Some(all)
}
