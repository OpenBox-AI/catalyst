//! Writing an encrypted backup, and restoring one after looking at it.
use super::{explain, open, protect};
use crate::{Desktop, owner::label, setup::bundled_row::error, theme::Palette};
use rune::{El, ScrollSpec, TextEdit, col, el, row};
use rune_kit::{Button, ButtonVariant, Checkbox, Kit, Select, SelectAppearance, TextInput};
use serde_json::{Value, json};

const KEY: &str = "transfer";
const DEVICE: &str = if cfg!(windows) { "PC" } else { "Mac" };

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
enum Step {
    #[default]
    Choose,
    Unlock,
    Review,
    Saved,
    Recovery,
}
#[derive(Default)]
pub(crate) struct Transfer {
    export: bool,
    step: Step,
    secret: TextEdit,
    again: TextEdit,
    preview: Value,
    understood: bool,
    /// Keep history as long as the backup did, not as this computer does.
    adopt: bool,
    picking: bool,
    /// What is running, in words.
    pending: Option<&'static str>,
    error: Option<&'static str>,
}
impl Transfer {
    pub(super) fn first(&self) -> Option<&'static str> {
        match self.step {
            Step::Unlock => Some("transfer-secret"),
            _ => Some("transfer-close"),
        }
    }
    fn lock(&mut self) {
        self.secret = TextEdit::default().secure();
        self.again = TextEdit::default().secure();
    }
}

fn words(code: &str) -> &'static str {
    match code {
        "invalid_request" => "Check the passphrase and try again.",
        "invalid_backup" => {
            "Catalyst couldn’t unlock or verify this backup. Check the passphrase and make sure you selected a supported Catalyst backup."
        }
        "protected_destination" => {
            "Choose a folder Catalyst doesn’t use itself, such as Documents."
        }
        "busy" => "Catalyst is busy. Wait a moment and try again.",
        "protection_transition" => "Finish pausing or resuming Catalyst, then try again.",
        "pending_recovery" => {
            "Catalyst needs to finish recovering an interrupted restore. Choose Retry recovery."
        }
        "preview_changed" => {
            "The backup preview expired or the destination changed. Choose the backup again and review the new preview."
        }
        "governed_session" => {
            "Catalyst was opened by a coding agent, so it won’t change anything. Quit Catalyst and open it again yourself."
        }
        "rules_loosening_unconfirmed" => {
            "The restore wasn’t confirmed, so nothing was changed. Choose Restore data to be asked again."
        }
        _ => "Catalyst couldn’t complete the transfer. Try again.",
    }
}

pub(crate) fn begin(s: &mut Desktop, export: bool) {
    if !s.owner.connected() {
        return;
    }
    let mut transfer = Transfer {
        export,
        step: if export { Step::Unlock } else { Step::Choose },
        ..Default::default()
    };
    transfer.lock();
    s.owner.transfer = Some(transfer);
    protect::look(s)
}
fn close(s: &mut Desktop) {
    let Some(transfer) = s.owner.transfer.take() else {
        return;
    };
    if transfer.pending.is_some() {
        s.owner.transfer = Some(transfer);
        return;
    }
    if transfer.step != Step::Saved {
        s.own("transfer-cancel", "cancel_backup", json!({}), |_, _| {});
    }
}

/// Runs one step. A failure says why, and goes back as far as it has to.
fn run(
    s: &mut Desktop,
    what: &'static str,
    command: &str,
    args: Value,
    done: fn(&mut Desktop, &Value),
) {
    let Some(transfer) = s.owner.transfer.as_mut().filter(|t| t.pending.is_none()) else {
        return;
    };
    transfer.pending = Some(what);
    transfer.error = None;
    let applying = command == "apply_backup";
    s.own(KEY, command, args, move |s, reply| {
        // The dialog cannot close while this ran.
        let Some(transfer) = s.owner.transfer.as_mut() else {
            return;
        };
        transfer.pending = None;
        let why = match reply {
            Ok(value) => return done(s, value),
            Err(why) => why.as_str(),
        };
        match why {
            "pending_recovery" => transfer.step = Step::Recovery,
            // The reviewed backup is kept, so it can be asked again.
            "protection_transition" | "rules_loosening_unconfirmed" => {}
            "preview_changed" => transfer.step = Step::Choose,
            "busy" => {}
            _ if applying => transfer.step = Step::Choose,
            _ => {}
        }
        transfer.error = Some(words(why));
        s.owner.forget(KEY);
    });
}
fn at(s: &mut Desktop, step: Step) {
    if let Some(transfer) = &mut s.owner.transfer {
        transfer.step = step;
    }
}

fn choose(s: &mut Desktop) {
    run(
        s,
        "Opening the file panel…",
        "choose_backup",
        json!({}),
        |s, reply| {
            if reply == "selected" {
                at(s, Step::Unlock)
            }
        },
    )
}

fn unlock(s: &mut Desktop, tx: &mut rune::Tx) {
    let appearance = match s.dark {
        None => "system",
        Some(false) => "light",
        Some(true) => "dark",
    };
    let Some(transfer) = s.owner.transfer.as_mut().filter(|t| t.pending.is_none()) else {
        return;
    };
    let (secret, again) = (transfer.secret.text.clone(), transfer.again.text.clone());
    transfer.lock();
    let export = transfer.export;
    if secret.is_empty() || export && secret != again {
        transfer.error = Some(if export {
            "Enter the same recovery passphrase in both fields."
        } else {
            "Enter the backup passphrase."
        });
        tx.focus("transfer-secret", true);
        return;
    }
    if export {
        run(
            s,
            "Saving the encrypted backup…",
            "export_backup",
            json!({"passphrase":secret,"appearance":appearance}),
            |s, reply| {
                if reply == "saved" {
                    at(s, Step::Saved)
                }
            },
        )
    } else {
        run(
            s,
            "Verifying the backup…",
            "preview_backup",
            json!({"passphrase":secret}),
            |s, reply| {
                if let Some(transfer) = &mut s.owner.transfer {
                    transfer.preview = reply.clone();
                    transfer.understood = false;
                    transfer.adopt = false;
                    transfer.step = Step::Review;
                }
            },
        )
    }
}

fn apply(s: &mut Desktop) {
    let Some(transfer) = &s.owner.transfer else {
        return;
    };
    let populated = transfer.preview["populated"] == true;
    if !can_apply(s) || populated && !transfer.understood {
        return;
    }
    let request = json!({"handle":transfer.preview["handle"],
        "keepRetention":populated && !transfer.adopt});
    run(
        s,
        "Restoring Catalyst data…",
        "apply_backup",
        json!({"request":request}),
        |s, reply| {
            match reply["appearance"].as_str() {
                Some("light") => s.set_dark(Some(false)),
                Some("dark") => s.set_dark(Some(true)),
                Some("system") => s.set_dark(None),
                _ => {}
            }
            s.owner.transfer = None;
            // Everything on screen came from the data that was replaced.
            s.docs.clear();
            s.settings.discard();
            open(s)
        },
    )
}
fn recover(s: &mut Desktop) {
    run(
        s,
        "Recovering Catalyst data…",
        "recover_backup",
        json!({}),
        |s, reply| {
            let Some(transfer) = &mut s.owner.transfer else {
                return;
            };
            if reply["recoveryRequired"] == true {
                transfer.error = Some(words("pending_recovery"));
            } else if transfer.export {
                transfer.step = Step::Unlock
            } else {
                transfer.step = Step::Choose
            }
        },
    )
}

// --- how the checks stand while data is replaced ---------------------------

fn phase(s: &Desktop) -> &str {
    s.owner.lifecycle["phase"].as_str().unwrap_or("checking")
}
fn settled(s: &Desktop) -> bool {
    let status = &s.owner.lifecycle;
    status["busy"] != true && status["pending_admin"] != true
}
/// Only a computer whose checks are on has to pause them first.
fn guarded(s: &Desktop) -> bool {
    s.scope == crate::startup::Route::Ready
}
fn can_apply(s: &Desktop) -> bool {
    !guarded(s)
        || settled(s)
            && (phase(s) == "paused"
                || phase(s) == "active" && s.owner.lifecycle["eligible"] != true)
}
fn pausing(s: &Desktop) -> bool {
    guarded(s) && matches!(phase(s), "preparing" | "pausing")
}
fn resuming(s: &Desktop) -> bool {
    guarded(s) && matches!(phase(s), "resuming" | "recovery_required")
}
fn needs_pause(s: &Desktop) -> bool {
    guarded(s) && phase(s) == "active" && s.owner.lifecycle["eligible"] == true
}

// --- the dialog ------------------------------------------------------------

pub(super) fn dialog(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) -> Option<El> {
    let transfer = s.owner.transfer.as_ref()?;
    let title = if transfer.export {
        "Export backup"
    } else {
        "Restore backup"
    };
    let say = |words: &str| label(words.to_owned(), 14., 400., p.foreground).wrap();
    let mut body = col().w_full().gap(12.);
    match transfer.step {
        Step::Choose => {
            body = body.child(say("Select an encrypted Catalyst backup. You’ll review its contents and what will change before restoring."))
        }
        Step::Unlock => {
            if transfer.export {
                body = body
                    .child(say("Save your chat history, costs, personal rules and settings in one encrypted file. You can keep working while it saves; the last few minutes may be missing."))
                    .child(say("Keep this passphrase somewhere safe. You’ll need it to restore the backup."));
            }
            body = body.child(fields(transfer, p, k))
        }
        Step::Review => body = review(s, transfer, body, p, k, layers),
        Step::Saved => {
            body = body.child(say("Backup saved. Keep it and its passphrase somewhere safe; you’ll need both to restore."))
        }
        Step::Recovery => {}
    }
    let review = transfer.step == Step::Review;
    let busy = s.owner.busy("lifecycle") || s.owner.lifecycle["busy"] == true;
    let working = if review && busy {
        let words = s.owner.lifecycle["message"].as_str();
        Some(
            words
                .filter(|w| !w.is_empty())
                .unwrap_or("Waiting for Catalyst…"),
        )
    } else if review && guarded(s) && phase(s) == "checking" && transfer.pending.is_none() {
        Some("Checking Catalyst protection…")
    } else {
        transfer.pending
    };
    if let Some(words) = working {
        body = body.child(
            row()
                .gap(8.)
                .items_center()
                .role("status")
                .child(crate::shell::spinner(16., p.foreground))
                .child(say(words)),
        );
    }
    if let Some(why) = transfer.error {
        body = body.child(error("", why, p, k));
    }
    let body = col()
        .w_full()
        .min_h(0.)
        .shrink()
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .child(col().w_full().px(25.).child(body));
    Some(crate::shell::modal(
        "transfer",
        title,
        480.,
        |_: &mut Desktop| {},
        body,
        buttons(s, transfer, busy, p, k),
        p,
    ))
}

fn buttons(s: &Desktop, transfer: &Transfer, busy: bool, p: Palette, k: &Kit) -> El {
    let off = transfer.pending.is_some();
    let done = transfer.step == Step::Saved;
    let strong = |title: &str, off: bool, danger: bool, press: fn(&mut Desktop, &mut rune::Tx)| {
        if danger {
            crate::theme::destructive_button(k, p, title, |b| b.disabled(off).on_press_tx(press))
        } else {
            Button::new(title)
                .variant(ButtonVariant::Contrast)
                .disabled(off)
                .on_press_tx(press)
                .build(k)
        }
        .key("transfer-next")
    };
    let next = match transfer.step {
        Step::Choose => Some(strong("Choose backup…", off, false, |s, _| choose(s))),
        Step::Unlock if transfer.export => Some(strong("Save backup…", off, false, unlock)),
        Step::Unlock => Some(strong("Review backup", off, false, unlock)),
        Step::Recovery => Some(strong("Retry recovery", off, false, |s, _| recover(s))),
        Step::Review if can_apply(s) => {
            let populated = transfer.preview["populated"] == true;
            let loosens = transfer.preview["rules"]["loosening"] == true;
            let title = if guarded(s) && phase(s) == "paused" {
                "Replace data"
            } else {
                "Restore data"
            };
            let off = off || populated && !transfer.understood;
            Some(strong(title, off, populated || loosens, |s, _| apply(s)))
        }
        Step::Review if needs_pause(s) || pausing(s) => {
            let title = if pausing(s) {
                "Retry pause"
            } else {
                "Pause Catalyst"
            };
            Some(strong(title, off || busy, false, |s, _| {
                protect::change(s, "pause")
            }))
        }
        Step::Review if resuming(s) || s.owner.lifecycle["pending_admin"] == true => {
            Some(strong("Retry resume", off || busy, false, |s, _| {
                protect::change(s, "resume")
            }))
        }
        Step::Review if s.owner.error("lifecycle-status").is_some() => {
            Some(strong("Check again", off, false, |s, _| {
                s.owner.forget("lifecycle-status");
                protect::look(s)
            }))
        }
        _ => None,
    };
    row()
        .w_full()
        .px(25.)
        .pt(20.)
        .pb(25.)
        .gap(8.)
        .justify_end()
        .child(
            crate::theme::dialog_button(k, if done { "Done" } else { "Cancel" }, |b| {
                b.disabled(off).on_press(close)
            })
            .key("transfer-close"),
        )
        .children(next)
}

fn fields(transfer: &Transfer, p: Palette, k: &Kit) -> El {
    let look = crate::theme::form_fields(k, p);
    let field = |key: &'static str,
                 title: &'static str,
                 text: &TextEdit,
                 edit: fn(&mut Transfer) -> &mut TextEdit| {
        let input = TextInput::new(text)
            .secure()
            .label(title)
            .width(None)
            .height(36.)
            .on_edit(move |s: &mut Desktop| {
                edit(s.owner.transfer.get_or_insert_with(Transfer::default))
            })
            .build(&look)
            .fill(look.c.bg_base)
            .w_full()
            .border(1., p.input)
            .key(key);
        col()
            .w_full()
            .gap(4.)
            .child(label(title, 14., 400., p.foreground))
            .child(input)
    };
    let first = if transfer.export {
        "Recovery passphrase"
    } else {
        "Backup passphrase"
    };
    let mut all =
        col()
            .w_full()
            .gap(12.)
            .child(field("transfer-secret", first, &transfer.secret, |t| {
                &mut t.secret
            }));
    if transfer.export {
        all = all.child(field(
            "transfer-again",
            "Confirm passphrase",
            &transfer.again,
            |t| &mut t.again,
        ));
    }
    all
}

fn bullets(title: &str, items: &[String], mark: bool, p: Palette) -> El {
    if mark {
        let rows = items.iter().map(|item| explain::bullet(item.clone(), p));
        let list = col().w_full().role("list").label(title.to_owned());
        return col()
            .w_full()
            .gap(4.)
            .child(label(title.to_owned(), 14., 400., p.foreground))
            .child(list.children(rows));
    }
    let mut all = col()
        .w_full()
        .gap(4.)
        .child(label(title.to_owned(), 14., 400., p.foreground))
        .role("list")
        .label(title.to_owned());
    for item in items {
        all = all.child(
            row().w_full().gap(8.).role("listitem").child(
                label(item.clone(), 14., 400., p.muted)
                    .grow(1.)
                    .shrink()
                    .min_w(0.)
                    .wrap_anywhere(),
            ),
        );
    }
    all
}
pub(super) fn when(stamp: &str) -> String {
    chrono::DateTime::parse_from_rfc3339(stamp).map_or_else(
        |_| stamp.to_owned(),
        |at| {
            at.with_timezone(&chrono::Local)
                .format("%-m/%-d/%Y, %-I:%M:%S %p")
                .to_string()
        },
    )
}

fn review(
    s: &Desktop,
    transfer: &Transfer,
    mut body: El,
    p: Palette,
    k: &Kit,
    layers: &mut Vec<El>,
) -> El {
    let doc = &transfer.preview;
    let number = |name: &str| doc[name].as_u64().unwrap_or_default();
    let word = |name: &str| doc[name].as_str().unwrap_or_default().to_owned();
    let say = |words: String| label(words, 14., 400., p.foreground).wrap();
    let warn = |words: &str| crate::pages::callout(p, false, "", words, el());
    body = body
        .child(say(format!(
            "{} sessions · {} backup entries",
            number("sessions"),
            number("entries")
        )))
        .child(say(format!(
            "Created {} · Catalyst {}",
            when(&word("createdAt")),
            word("sourceVersion")
        )));
    let folders = doc["repositories"].as_array().into_iter().flatten();
    let folders: Vec<String> = folders
        .filter_map(|v| v.as_str().map(str::to_owned))
        .collect();
    if !folders.is_empty() {
        body = body.child(bullets("Original project folders", &folders, false, p));
    }
    if let Some(mode) = doc["sourceMode"].as_str() {
        let mut words = if mode == "cloud" {
            "Organization setup".to_owned()
        } else {
            "Personal setup".to_owned()
        };
        if let Some(name) = doc["sourceOrganization"].as_str() {
            words = format!("{words} · {name}")
        }
        body = body.child(say(words));
    }
    let populated = doc["populated"] == true;
    if populated {
        let replaced = [
            "Chat history, usage and costs",
            "Saved records",
            "Personal rules",
            "Settings you can move",
        ];
        let title = format!("Replaced on this {DEVICE}");
        body = body.child(bullets(&title, &replaced.map(str::to_owned), true, p));
    }
    let left = [
        "Login credentials".to_owned(),
        format!("Security keys for this {DEVICE}"),
        "Activity not yet sent".into(),
        "Activity not yet stored when the backup was made".into(),
        "Your agents’ own chat history and sign-ins".into(),
    ];
    body = body.child(bullets("Not in this backup", &left, true, p));
    if doc["rules"].is_object() {
        body = rules(&doc["rules"], body, p, k);
    }
    let outside = number(if populated && !transfer.adopt {
        "sessionsOutsideDestinationRetention"
    } else {
        "sessionsOutsideSourceRetention"
    });
    if outside > 0 {
        let verb = if outside == 1 {
            "session falls"
        } else {
            "sessions fall"
        };
        body = body.child(say(format!(
            "{outside} {verb} outside the selected retention window and may expire after restore."
        )));
    }
    body = body.child(say("After restoring, set up your agents again in Protection. The backup doesn’t change your agents’ own settings. Catalyst lists them afterward so you can choose which to apply.".into()));
    if needs_pause(s) || pausing(s) {
        body = body.child(warn("Pause Catalyst before replacing data. Your agents run without checks while it’s paused."));
    }
    if guarded(s) && phase(s) == "paused" && settled(s) {
        body = body.child(warn(
            "Catalyst is paused. Resume it in Settings when you’ve finished restoring.",
        ));
    }
    if resuming(s) {
        body = body.child(warn("Finish resuming Catalyst before continuing."));
    }
    let message = s.owner.lifecycle["message"].as_str();
    if guarded(s) && s.owner.error("lifecycle-status").is_some() {
        let words = "Check Catalyst protection again before restoring.";
        body = body.child(error("Couldn’t check protection", words, p, k));
    } else if let Some(words) = message
        .filter(|w| guarded(s) && !w.is_empty() && *w != "Pause Catalyst was cancelled.")
        .filter(|_| settled(s) && transfer.pending.is_none())
    {
        body = body.child(error("Catalyst protection", words, p, k));
    }
    if populated {
        body = body
            .child(warn(&format!(
                "Restoring replaces this {DEVICE}’s current Catalyst history and settings."
            )))
            .child(retention(transfer, number, p, k, layers));
        if can_apply(s) {
            body = body.child(understood(transfer, p, k));
        }
    } else {
        body = body.child(say(format!(
            "History retention in the backup is {} days.",
            number("retentionDays")
        )));
    }
    body.child(label(
        format!("Cancel keeps this {DEVICE}’s current history and settings. Nothing changes until you restore."),
        14.,
        400.,
        p.muted,
    ).wrap())
}

fn retention(
    transfer: &Transfer,
    number: impl Fn(&str) -> u64,
    p: Palette,
    k: &Kit,
    layers: &mut Vec<El>,
) -> El {
    let title = "How long to keep history";
    let names = [
        format!("Keep {} days (current)", number("destinationRetentionDays")),
        format!("Use {} days (from backup)", number("retentionDays")),
    ];
    let names = [names[0].as_str(), names[1].as_str()];
    let adopt = names[1].to_owned();
    let width = crate::theme::fit_select(names[usize::from(transfer.adopt)], k);
    let picker = Select::new("transfer-retention", &names)
        .label(title)
        .current(Some(names[usize::from(transfer.adopt)]))
        .appearance(SelectAppearance::Field)
        .width(width)
        .disabled(transfer.pending.is_some())
        .open(transfer.picking)
        .on_toggle(|s: &mut Desktop| {
            if let Some(t) = &mut s.owner.transfer {
                t.picking = !t.picking
            }
        })
        .on_close(|s: &mut Desktop| {
            if let Some(t) = &mut s.owner.transfer {
                t.picking = false
            }
        })
        .on_choose(move |s: &mut Desktop, chosen, _| {
            if let Some(t) = &mut s.owner.transfer {
                t.adopt = chosen == adopt;
                t.picking = false
            }
        })
        .build(&crate::theme::form_fields(k, p), layers);
    col()
        .gap(4.)
        .child(label(title, 14., 400., p.foreground))
        .child(row().child(crate::theme::form_select(picker, k).pr(5.).w(width)))
}

fn understood(transfer: &Transfer, p: Palette, k: &Kit) -> El {
    let title = "I understand restoring replaces my current history and settings.";
    let tick = Checkbox::new(transfer.understood)
        .icon(k.glyph.check)
        .label(title)
        .hide_label()
        .disabled(transfer.pending.is_some())
        .on_toggle(|s: &mut Desktop| {
            if let Some(t) = &mut s.owner.transfer {
                t.understood = !t.understood
            }
        })
        .build(k)
        .key("transfer-understood");
    row()
        .gap(8.)
        .items_start()
        .child(tick.w(16.))
        .child(label(title, 14., 400., p.foreground).shrink().wrap())
}

/// What a restore does to the personal rules, and that the system asks first
/// when it weakens one.
fn rules(doc: &Value, mut body: El, p: Palette, k: &Kit) -> El {
    let kinds = [
        ("removed", "Removed", p.danger),
        ("changed", "Changed", p.warning),
        ("added", "Added", p.neutral),
    ];
    let named = |rule: &Value| {
        let title = rule["title"].as_str().filter(|title| !title.is_empty());
        title.or(rule["id"].as_str()).unwrap_or_default().to_owned()
    };
    let of = |key: &str| doc[key].as_array().map(Vec::as_slice).unwrap_or_default();
    let mut list = col()
        .w_full()
        .gap(4.)
        .role("list")
        .label("Personal rule changes")
        .child(label("Personal rules", 14., 400., p.foreground));
    for (key, title, tone) in kinds {
        for rule in of(key) {
            list = list.child(
                row()
                    .gap(8.)
                    .items_center()
                    .role("listitem")
                    .child(crate::shell::badge(title, tone, k))
                    .child(
                        label(named(rule), 14., 400., p.foreground)
                            .min_w(0.)
                            .shrink()
                            .truncate(),
                    ),
            );
        }
    }
    if kinds.iter().any(|(key, _, _)| !of(key).is_empty()) {
        body = body.child(list);
    }
    if !of("added").is_empty() || !of("changed").is_empty() {
        body = body.child(label("Restored Block rules go back into testing: Catalyst checks them but stops nothing until you activate them again on the Rules page.",14.,400.,p.foreground).wrap());
    }
    if doc["loosening"] != true {
        return body;
    }
    let weakened: Vec<String> = of("removed")
        .iter()
        .chain(of("changed"))
        .map(|rule| format!("“{}”", named(rule)))
        .collect();
    let shown = &weakened[..weakened.len().min(3)];
    let more = weakened.len() - shown.len();
    let names = match shown {
        [] => String::new(),
        _ if more > 0 => format!(", including {} and {more} more", shown.join(", ")),
        [one] => format!(", including {one}"),
        [first @ .., last] => format!(", including {} and {last}", first.join(", ")),
    };
    let system = if cfg!(windows) {
        "Windows asks you to confirm on a separate screen. An agent can’t answer it."
    } else {
        "macOS asks for Touch ID or your password. An agent can’t answer it."
    };
    let words = format!(
        "Restoring removes or weakens rules that protect your work{names}. Nothing changes until you confirm. {system}"
    );
    body.child(crate::pages::callout(p, false, "", &words, el()))
}
