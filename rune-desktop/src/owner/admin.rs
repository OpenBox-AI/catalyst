//! The one step only an administrator can make: asked once, run through the
//! signed CLI in the app, then confirmed without privileges.
use crate::{Desktop, owner::label, setup::bundled_row::error, theme::Palette};
use rune::{El, col, row, text};
use rune_kit::{Button, ButtonVariant, Kit};
use serde_json::{Value, json};

/// The run that may raise the system's prompt.
pub(super) const KEY: &str = "administrator";
const CONFIRM: &str = "administrator-check";

type After = fn(&mut Desktop, bool);

#[derive(Default)]
pub(crate) struct Flow {
    step: Option<Step>,
    readiness: Option<Result<(), String>>,
    error: Option<String>,
    copied: bool,
    manual: bool,
    /// Go on as soon as this copy is known to be able to.
    at_once: bool,
}
pub(crate) struct Step {
    plan: String,
    commands: Vec<String>,
    /// It changes the checks, not the network settings.
    hooks: bool,
    removing: bool,
    /// Hears whether the step was finished or left.
    after: After,
}

/// The step a run stopped at, if it needs an administrator.
pub(super) fn needed(
    events: &[Value],
    reply: &Value,
    removing: bool,
    after: After,
) -> Option<Step> {
    let step = events.iter().find(|e| {
        e["event"] == "step"
            && e["status"] == "needs_admin"
            && e["plan"].as_str().is_some_and(|plan| !plan.is_empty())
    });
    let later = reply["follow_up"].as_array().into_iter().flatten();
    let later = later.into_iter().find(|f| f["kind"] == "admin");
    let plan = step.or(later)?["plan"].as_str()?.to_owned();
    let commands = events
        .iter()
        .find(|e| e["status"] == "needs_admin" && e["manual"].is_array())
        .and_then(|e| e["manual"].as_array())
        .into_iter()
        .flatten()
        .filter_map(|c| c.as_str().filter(|c| !c.is_empty()).map(str::to_owned))
        .collect();
    Some(Step {
        plan,
        commands,
        hooks: step.is_some_and(|step| step["name"] == "managed_hooks"),
        removing,
        after,
    })
}

/// The developer already chose Continue, so the system asks right away.
pub(super) fn request_now(s: &mut Desktop, step: Step) {
    request(s, step);
    s.owner.admin.at_once = true;
}
pub(super) fn request(s: &mut Desktop, step: Step) {
    s.owner.admin = Flow {
        step: Some(step),
        ..Default::default()
    };
    s.own(
        "admin-readiness",
        "admin_readiness",
        json!({}),
        |s, reply| {
            let ready = match reply {
                Ok(doc) if doc["ready"] == true => Ok(()),
                Ok(doc) => Err(doc["reason"].as_str().unwrap_or_default().to_owned()),
                Err(e) => Err(e.clone()),
            };
            s.owner.admin.readiness = Some(ready);
            if std::mem::take(&mut s.owner.admin.at_once) {
                approve(s)
            }
        },
    );
}
fn busy(s: &Desktop) -> bool {
    s.owner.running(KEY) || s.owner.running(CONFIRM)
}
fn close(s: &mut Desktop, done: bool) {
    if let Some(step) = s.owner.admin.step.take() {
        s.owner.admin = Flow::default();
        (step.after)(s, done)
    }
}

/// Continue: the system asks for a password now.
fn approve(s: &mut Desktop) {
    let Some(step) = &s.owner.admin.step else {
        return;
    };
    if busy(s) || s.owner.admin.readiness != Some(Ok(())) {
        return;
    }
    let plan = step.plan.clone();
    s.owner.admin.error = None;
    s.own_cli(KEY, &[&plan], None, |s, answer| match answer {
        Ok(_) => confirm(s),
        Err(why) => {
            let closed = why.contains("(-128)")
                || why.contains("was declined")
                || why.contains("User canceled")
                || why.contains("User cancelled");
            s.owner.admin.error = Some(if closed && cfg!(target_os = "macos") {
                "You closed the macOS password prompt, so nothing was changed. You can try again any time."
                    .into()
            } else if closed {
                "You closed the Windows administrator prompt. Nothing was changed. You can try again any time."
                    .into()
            } else {
                why
            });
        }
    });
}
/// Whether the change is really there.
fn confirm(s: &mut Desktop) {
    let Some(step) = &s.owner.admin.step else {
        return;
    };
    let plan = step.plan.clone();
    let args = ["admin-finalize", "--plan", &plan];
    s.own_cli(CONFIRM, &args, None, |s, answer| {
        if let Err(why) = answer {
            let refused = s.owner.run(CONFIRM).is_some_and(|r| r.code == "refused");
            let hooks = s.owner.admin.step.as_ref().is_some_and(|step| step.hooks);
            s.owner.admin.error = Some(if refused && hooks {
                "Catalyst’s checks aren’t locked in yet. Try again.".into()
            } else if refused && cfg!(windows) {
                "Windows hasn’t applied the change yet. Run the commands above, then check again."
                    .into()
            } else if refused {
                "macOS doesn’t show the change yet. Run the commands above, then check again."
                    .into()
            } else {
                why
            });
            return;
        }
        close(s, true)
    });
}

/// The words for what this plan changes, and for a copy that cannot do it.
fn words(step: &Step) -> (&'static str, &'static str) {
    if step.hooks && cfg!(windows) {
        (
            "Windows will ask for administrator approval so agents can’t switch Catalyst’s checks off.",
            "Catalyst couldn’t get administrator approval. Nothing was changed, and Catalyst keeps checking your agents.",
        )
    } else if cfg!(windows) {
        (
            "Windows requires administrator approval to change these settings on this PC.",
            "Catalyst couldn’t get administrator approval. Your Windows settings are unchanged.",
        )
    } else if step.hooks {
        (
            "Catalyst puts its checks where only an administrator can change them, so an agent can’t turn them off. macOS will ask for an administrator password once.",
            "This copy of Catalyst isn’t allowed to change system settings. Download it again from openbox.ai. Nothing was changed, and Catalyst keeps checking your agents.",
        )
    } else if step.removing {
        (
            "Catalyst needs your password to put your network settings back.",
            "This copy of Catalyst can’t finish removing itself. Download Catalyst again from openbox.ai, then remove it from there.",
        )
    } else {
        (
            "To see your browser chats, Catalyst needs to route web traffic through itself on this Mac. macOS will ask for your password.",
            "This copy of Catalyst isn’t allowed to change system settings. Download it again from openbox.ai. Agent checks keep working. Nothing was changed.",
        )
    }
}

pub(super) fn dialog(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let flow = &s.owner.admin;
    let step = flow.step.as_ref()?;
    let refused = flow.readiness.as_ref().and_then(|r| r.as_ref().err());
    let (explain, cannot) = words(step);
    let title = if refused.is_some() {
        "This copy of Catalyst can’t make system changes"
    } else {
        "Administrator approval needed"
    };
    // A terminal removal also removes the plan, so it cannot be checked again.
    let whole = step.removing
        && !step.hooks
        && step.commands.len() == 1
        && step.commands[0].split('#').next().map(str::trim) == Some("openbox uninstall");
    let mut body = col().w_full().px(25.).gap(12.).child(
        label(
            if refused.is_some() { cannot } else { explain },
            14.,
            400.,
            p.muted,
        )
        .wrap(),
    );
    if let Some(why) = refused.filter(|why| !why.is_empty()) {
        body = body.child(label(why.clone(), 12., 400., p.muted).wrap());
    }
    if let Some(run) = s.owner.run(KEY)
        && run.events.iter().any(|e| e["event"] == "step")
    {
        body = body.child(super::steps::list(&run.events, p, k));
    }
    if let Some(why) = &flow.error {
        body = body.child(error("Couldn’t finish the step", why, p, k));
    }
    let manual = (refused.is_some() || flow.error.is_some()) && !step.commands.is_empty();
    if manual {
        body = body.child(commands(flow, step, whole, p, k));
    }
    let busy = busy(s);
    let mut buttons = row()
        .w_full()
        .px(25.)
        .pt(20.)
        .pb(25.)
        .gap(8.)
        .justify_end()
        .child(
            crate::theme::dialog_button(
                k,
                if refused.is_some() {
                    "Close"
                } else {
                    "Not now"
                },
                |b| b.disabled(busy).on_press(|s: &mut Desktop| close(s, false)),
            )
            .key("admin-close"),
        );
    if manual && !whole {
        buttons = buttons.child(
            crate::theme::dialog_button(k, "Check again", |b| b.disabled(busy).on_press(confirm))
                .key("admin-check"),
        );
    }
    if refused.is_none() {
        buttons = buttons.child(
            Button::new("Continue")
                .variant(ButtonVariant::Contrast)
                .disabled(busy || flow.readiness.is_none())
                .on_press(approve)
                .build(k)
                .key("admin-continue"),
        );
    }
    Some(crate::shell::modal_marked(
        Some("lock"),
        "admin",
        title,
        480.,
        |_: &mut Desktop| {},
        body,
        buttons,
        p,
    ))
}

fn commands(flow: &Flow, step: &Step, whole: bool, p: Palette, k: &Kit) -> El {
    let intro = if whole {
        "To finish in Terminal instead, use the updated CLI. Quit Catalyst first, then run this command and approve the administrator prompt."
    } else if cfg!(windows) {
        "Or run these commands in a terminal, then choose Check again."
    } else {
        "Or make the change yourself in Terminal, then press Check again:"
    };
    let all = if whole {
        "openbox uninstall".to_owned()
    } else {
        step.commands.join("\n")
    };
    let title = "Technical fix (for advanced users)";
    let opener = crate::shell::disclosure(title, flow.manual, p, k, |s| {
        s.owner.admin.manual = !s.owner.admin.manual
    });
    let mut part = col()
        .w_full()
        .gap(8.)
        .child(row().child(opener.key("admin-manual")));
    if flow.manual {
        let copied = all.clone();
        let caption = if flow.copied {
            "Copied"
        } else {
            "Copy commands"
        };
        part = part
            .child(label(intro, 12., 400., p.muted).wrap())
            .child(
                text(all)
                    .font(k.ty.mono)
                    .color(p.foreground)
                    .wrap_anywhere()
                    .w_full()
                    .padding(12.)
                    .radius(6.)
                    .fill(p.sunken),
            )
            .child(
                row().child(crate::shell::quiet_button(k, caption, move |b| {
                    b.on_press_tx(move |_: &mut Desktop, tx| {
                        tx.copy_then(copied.clone(), |s: &mut Desktop, result, _| {
                            s.owner.admin.copied = result.is_ok()
                        })
                    })
                })),
            );
    }
    part
}
pub(super) fn open(s: &Desktop) -> bool {
    s.owner.admin.step.is_some()
}
