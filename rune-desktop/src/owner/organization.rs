//! Joining an organization, and going back to Personal. Nothing changes for
//! an agent before Confirm, and a sign-in that ends early changes nothing.
use super::{admin, explain, steps};
use crate::{
    Desktop,
    owner::label,
    pages::provider,
    setup::bundled_row::{browser_wait, error},
    theme::Palette,
};
use rune::{El, ScrollSpec, col, el, row, text};
use rune_kit::{Button, ButtonVariant, Checkbox, Kit};
use serde_json::{Value, json};

const SIGN: &str = "organization";
const LINK: &str = "organization-link";
const DEVICE: &str = if cfg!(windows) { "PC" } else { "Mac" };
const HOSTED: (&str, &str) = ("https://api.openbox.ai", "https://core.openbox.ai");

#[derive(Clone, Default)]
struct Place {
    name: String,
    backend: String,
    core: String,
    hosted: bool,
}
#[derive(Default, PartialEq, Eq, Clone, Copy)]
enum Stage {
    #[default]
    Closed,
    /// The form in Settings asks where the organization is.
    Form,
    Review,
    Connected,
    /// Going back to Personal, and whether that was confirmed.
    Switch,
    Switching,
}
#[derive(Default)]
pub(crate) struct Joining {
    stage: Stage,
    asked: Place,
    reached: Place,
    picked: Option<Vec<String>>,
    /// The agents still to set up, and all that were chosen.
    rest: Vec<String>,
    chosen: Vec<String>,
    active: Option<String>,
    checking: bool,
    problem: Option<String>,
    /// Each chosen agent's settings, as they are now.
    sharing: std::collections::HashMap<String, Value>,
}

fn secure(address: &str) -> bool {
    let host = address.strip_prefix("https://").unwrap_or_default();
    !host.is_empty() && !host.contains(char::is_whitespace)
}
fn list(s: &Desktop) -> impl Iterator<Item = &Value> {
    s.status["tools"].as_array().into_iter().flatten()
}
fn id(tool: &Value) -> &str {
    tool["provider"].as_str().unwrap_or_default()
}
fn governed(s: &Desktop) -> Vec<String> {
    let all = list(s).filter(|t| t["governed"] == true);
    all.map(|t| id(t).to_owned()).collect()
}
fn names(all: &[String]) -> String {
    let all: Vec<&str> = all.iter().map(|id| provider(id)).collect();
    match all.as_slice() {
        [] => String::new(),
        [one] => (*one).to_owned(),
        [first @ .., last] => format!("{} and {last}", first.join(", ")),
    }
}

/// Continue on the form. The browser holds the sign-in until it is approved.
pub(crate) fn sign_in(s: &mut Desktop, name: &str, own: Option<(&str, &str)>) {
    let (backend, core) = own.unwrap_or(HOSTED);
    if !secure(backend) || !secure(core) {
        s.owner.joining.problem = Some("Both addresses must start with https://.".into());
        return;
    }
    let asked = Place {
        name: if own.is_some() { "" } else { name }.into(),
        backend: backend.into(),
        core: core.into(),
        hosted: own.is_none(),
    };
    let input = json!({"backend_url":backend,"core_url":core,"organization":asked.name});
    s.owner.joining = Joining {
        stage: Stage::Form,
        asked,
        ..Default::default()
    };
    s.own_cli(SIGN, &["auth"], Some(input), |s, answer| {
        if answer.is_err() {
            return;
        }
        let run = s.owner.run(SIGN);
        let saved = run.and_then(|r| r.events.iter().rfind(|e| e["event"] == "saved_login"));
        let joining = &s.owner.joining;
        let word = |name: &str, fallback: &str| {
            let said = saved.and_then(|e| e[name].as_str()).map(str::trim);
            said.filter(|v| !v.is_empty()).unwrap_or(fallback).to_owned()
        };
        let asked = &joining.asked;
        let reached = Place {
            name: word("organization", &asked.name),
            backend: word("backend_url", &asked.backend),
            core: word("core_url", &asked.core),
            hosted: asked.hosted,
        };
        let same = reached.name.trim().to_lowercase() == asked.name.trim().to_lowercase();
        let joining = &mut s.owner.joining;
        if reached.hosted && !same {
            joining.problem = Some(format!(
                "You signed in to {}, not {}. Nothing was linked; check the organization name and try again.",
                reached.name, joining.asked.name
            ));
            return;
        }
        joining.reached = reached;
        joining.stage = Stage::Review;
    });
}
pub(crate) fn signing(s: &Desktop) -> bool {
    s.owner.running(SIGN)
}
fn saving(s: &Desktop) -> bool {
    let run = s.owner.run(SIGN).filter(|run| run.busy);
    run.is_some_and(|run| run.events.iter().any(|e| e["event"] == "saving_login"))
}
/// What went wrong with the sign-in, for the form.
pub(crate) fn problem(s: &Desktop) -> Option<String> {
    let joining = &s.owner.joining;
    let run = s.owner.run(SIGN).and_then(|run| run.error.clone());
    joining.problem.clone().or(run)
}
pub(crate) fn close(s: &mut Desktop) {
    if !saving(s) {
        s.stop_run(SIGN)
    }
    s.owner.runs.remove(LINK);
    s.owner.runs.retain(|key, _| !key.starts_with("sharing-"));
    s.owner.joining = Joining::default();
    s.settings.dismiss_dialog()
}
pub(super) fn open(s: &Desktop) -> bool {
    waiting(s).is_some() || !matches!(s.owner.joining.stage, Stage::Closed | Stage::Form)
}
fn waiting(s: &Desktop) -> Option<(Option<String>, Option<String>)> {
    let run = s.owner.run(SIGN).filter(|run| run.busy && !run.cancelled)?;
    let step = run
        .events
        .iter()
        .rfind(|e| e["event"] == "device_code" || e["event"] == "open_url")?;
    let device = step["event"] == "device_code";
    let url = &step[if device { "verification_uri" } else { "url" }];
    let word = |v: &Value| v.as_str().map(str::to_owned);
    Some((word(url), word(&step["user_code"]).filter(|_| device)))
}

// --- the agents ---------------------------------------------------------------

fn ready(tool: &Value) -> bool {
    tool["governed"] == true && tool["needs_registration"] != true
}
fn picked(s: &Desktop) -> Vec<String> {
    let chosen = &s.owner.joining.picked;
    let on = |t: &&Value| {
        t["installed"] == true
            && (ready(t)
                || match chosen {
                    Some(ids) => ids.iter().any(|v| v == id(t)),
                    None => t["selected"] == true,
                })
    };
    list(s).filter(on).map(|t| id(t).to_owned()).collect()
}
fn busy(s: &Desktop) -> bool {
    s.owner.running(LINK) || s.owner.joining.checking || admin::open(s)
}
fn confirm(s: &mut Desktop) {
    if busy(s) {
        return;
    }
    let chosen = picked(s);
    let ready: Vec<String> = list(s)
        .filter(|t| ready(t))
        .map(|t| id(t).to_owned())
        .collect();
    let joining = &mut s.owner.joining;
    joining.problem = None;
    joining.rest = chosen
        .iter()
        .filter(|id| !ready.contains(id))
        .cloned()
        .collect();
    joining.chosen = chosen;
    next(s)
}
/// Sets up one agent after the other. One that needs an administrator holds
/// the ones after it.
fn next(s: &mut Desktop) {
    let personal = s.owner.joining.stage == Stage::Switching;
    if s.owner.joining.rest.is_empty() {
        s.owner.joining.active = None;
        if personal {
            close(s);
            return s.reload();
        }
        s.own_cli(LINK, &["auth", "--login"], None, |s, answer| {
            if answer.is_ok() {
                verify(s)
            }
        });
        return;
    }
    let agent = s.owner.joining.rest.remove(0);
    s.owner.joining.active = Some(agent.clone());
    let mut args = vec!["init", "--provider", &agent];
    if personal {
        args.push("--standalone")
    }
    s.own_cli(LINK, &args, None, |s, answer| {
        let Ok(reply) = answer else {
            s.owner.joining.rest.clear();
            return;
        };
        let events = s.owner.run(LINK).map(|run| run.events.clone());
        match admin::needed(&events.unwrap_or_default(), &reply, false, |s, done| {
            if done {
                next(s)
            } else {
                s.owner.joining.active = None;
                s.owner.joining.rest.clear()
            }
        }) {
            Some(step) => admin::request(s, step),
            None => next(s),
        }
    });
}
/// Only a fresh status that shows every agent there counts as connected.
fn verify(s: &mut Desktop) {
    s.owner.joining.checking = true;
    s.own_cli(LINK, &["status", "--summary"], None, |s, answer| {
        s.owner.joining.checking = false;
        let Ok(status) = answer else {
            s.owner.joining.problem = Some("Linking finished, but Catalyst couldn’t confirm your agents’ status. Your organization’s rules may not apply yet.".into());
            return;
        };
        let tools = status["tools"].as_array().cloned().unwrap_or_default();
        let linked = |agent: &String| {
            tools.iter().any(|t| {
                let mode = if t["mode"].is_string() { &t["mode"] } else { &status["mode"] };
                t["provider"] == agent.as_str() && ready(t) && mode == "cloud"
            })
        };
        let joining = &mut s.owner.joining;
        let left: Vec<&str> = joining
            .chosen
            .iter()
            .filter(|agent| !linked(agent))
            .map(|agent| provider(agent))
            .collect();
        if left.is_empty() {
            joining.stage = Stage::Connected;
            s.status = status;
            return s.reload();
        }
        let one = left.len() == 1;
        joining.problem = Some(format!(
            "Linking finished, but {} still {} Personal mode. Your organization’s rules don’t apply to {} yet.",
            left.join(", "),
            if one { "uses" } else { "use" },
            if one { "it" } else { "them" }
        ));
    });
}

/// Disconnect: asked first, since the organization's rules stop applying.
pub(crate) fn disconnect(s: &mut Desktop) {
    s.settings.dismiss_dialog();
    s.owner.joining = Joining {
        stage: Stage::Switch,
        ..Default::default()
    };
}
/// Who keeps this computer with its organization, if not the developer.
pub(crate) fn mode_lock(value: &Value) -> Option<String> {
    match value["source"].as_str() {
        Some("managed") => {
            Some("Your organization doesn’t allow switching to the Personal plan.".into())
        }
        Some("env") => {
            let reason = value["reason"].as_str().unwrap_or_default();
            let place = if reason.contains("Claude Code settings") {
                "Claude Code's settings"
            } else {
                "your shell profile"
            };
            Some(format!("This is set by {place}, so you can’t switch here."))
        }
        _ => None,
    }
}

// --- the dialogs ----------------------------------------------------------------

fn ends(buttons: Vec<El>) -> El {
    row()
        .w_full()
        .px(25.)
        .pt(20.)
        .pb(25.)
        .gap(8.)
        .justify_end()
        .children(buttons)
}
fn quiet(k: &Kit, title: &str, off: bool, press: fn(&mut Desktop)) -> El {
    crate::theme::dialog_button(k, title, |b| b.disabled(off).on_press(press))
        .key("organization-back")
}
fn strong(k: &Kit, title: &str, off: bool, press: fn(&mut Desktop)) -> El {
    Button::new(title)
        .variant(ButtonVariant::Contrast)
        .disabled(off)
        .on_press(press)
        .build(k)
        .key("organization-next")
}

pub(super) fn dialog(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    if admin::open(s) {
        return None;
    }
    let keep = |_: &mut Desktop| {};
    if let Some((url, code)) = waiting(s) {
        let title = "Finish signing in";
        let body = browser_wait(url.as_deref(), code.as_deref(), p, k);
        let page = url.clone().unwrap_or_default();
        let open = Button::new("Open browser")
            .variant(ButtonVariant::Contrast)
            .disabled(url.is_none() || saving(s))
            .on_press_tx(move |s: &mut Desktop, tx| super::open_url(s, &page, tx))
            .build(k)
            .key("organization-next");
        let buttons = ends(vec![quiet(k, "Cancel", saving(s), close), open]);
        let body = col().w_full().px(25.).child(body);
        return Some(crate::shell::modal(
            "organization",
            title,
            480.,
            keep,
            body,
            buttons,
            p,
        ));
    }
    let joining = &s.owner.joining;
    let (title, width, body, buttons) = match joining.stage {
        Stage::Closed | Stage::Form => return None,
        Stage::Review => (
            "Review organization",
            640.,
            review(s, p, k),
            vec![
                quiet(k, "Back", busy(s), |s| s.owner.joining.stage = Stage::Form),
                strong(k, "Confirm", busy(s) || picked(s).is_empty(), confirm),
            ],
        ),
        Stage::Connected => {
            let name = &joining.reached.name;
            let title = if name.is_empty() {
                "Connected to your organization.".to_owned()
            } else {
                format!("Connected to {name}.")
            };
            let words = "Your organization’s rules now apply.";
            (
                "Your Team plan",
                480.,
                crate::pages::callout(p, false, &title, words, el()),
                vec![strong(k, "Done", false, close)],
            )
        }
        Stage::Switch | Stage::Switching => {
            let confirmed = joining.stage == Stage::Switching;
            let mut buttons = vec![quiet(k, "Cancel", busy(s), close)];
            buttons.push(
                crate::theme::destructive_button(k, p, "Switch", |b| {
                    b.disabled(busy(s)).on_press(|s: &mut Desktop| {
                        s.owner.joining.stage = Stage::Switching;
                        s.owner.joining.rest = governed(s);
                        next(s)
                    })
                })
                .key("organization-next"),
            );
            (
                "Switch to the Personal plan?",
                512.,
                switch(s, confirmed, p, k),
                buttons,
            )
        }
    };
    let body = col()
        .w_full()
        .min_h(0.)
        .shrink()
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .child(col().w_full().px(25.).child(body));
    Some(crate::shell::modal(
        "organization",
        title,
        width,
        keep,
        body,
        ends(buttons),
        p,
    ))
}

fn part(title: &str, about: &str, p: Palette) -> El {
    col()
        .w_full()
        .gap(4.)
        .child(label(title.to_owned(), 14., 600., p.foreground).role("heading"))
        .children((!about.is_empty()).then(|| label(about.to_owned(), 14., 400., p.muted).wrap()))
}
fn progress(s: &Desktop, mut body: El, p: Palette, k: &Kit) -> El {
    if let Some(run) = s.owner.run(LINK) {
        if run.events.iter().any(|e| e["event"] == "step") {
            body = body.child(steps::list(&run.events, p, k));
        }
        if let Some(why) = &run.error {
            body = body.child(error("", why, p, k));
        }
    }
    body
}

/// A bordered card under its own heading.
fn card(title: &str, p: Palette) -> El {
    col()
        .w_full()
        .role("region")
        .label(title.to_owned())
        .radius(12.)
        .fill(p.card)
        .border(1., p.border)
        .border_layout()
        .shadow(1., 3., rune::Color::BLACK.alpha(0.10))
        .child(row().w_full().px(24.).py(16.).child(heading(title, 16., p)))
        .child(rule(p))
}
fn heading(title: &str, size: f32, p: Palette) -> El {
    let font = rune::TextStyle::new(size, 600.)
        .mono()
        .lh(if size > 14. { 24. } else { 20. });
    text(title.to_owned())
        .font(font)
        .color(p.foreground)
        .role("heading")
}
fn rule(p: Palette) -> El {
    el().h(1.).w_full().fill(p.border)
}
/// A title over one small sentence, and what stands at its right.
fn setting(title: &str, about: &str, right: Option<El>, p: Palette) -> El {
    let words = col()
        .grow(1.)
        .shrink()
        .min_w(0.)
        .gap(2.)
        .child(label(title.to_owned(), 14., 500., p.foreground).wrap())
        .child(
            label(about.to_owned(), 12., 400., p.muted)
                .max_w(560.)
                .wrap(),
        );
    row()
        .w_full()
        .px(24.)
        .py(16.)
        .gap(16.)
        .items_center()
        .child(words)
        .children(right)
}
/// Names beside their values, in an inset box.
fn values(items: &[(&str, String)], mono: bool, p: Palette) -> El {
    let mut all = col()
        .w_full()
        .gap(8.)
        .padding(13.)
        .radius(6.)
        .fill(p.sunken)
        .border(1., p.border);
    for (name, value) in items {
        let value = if mono {
            text(value.clone())
                .font(rune::TextStyle::new(14., 400.).mono().lh(20.))
                .wrap_anywhere()
        } else {
            label(value.clone(), 14., 400., p.foreground).wrap()
        };
        all = all.child(
            row()
                .w_full()
                .items_start()
                .gap(12.)
                .child(label((*name).to_owned(), 14., 400., p.muted).w(128.).wrap())
                .child(value.color(p.foreground).grow(1.).shrink().min_w(0.)),
        );
    }
    all
}

/// The sharing settings each chosen agent has now. They are read again when
/// the choice changes.
pub(super) fn look(s: &mut Desktop) {
    if s.owner.joining.stage != Stage::Review {
        return;
    }
    for agent in picked(s) {
        let key = format!("sharing-{agent}");
        if s.owner.joining.sharing.contains_key(&agent) || s.owner.run(&key).is_some() {
            continue;
        }
        let args = ["config", "get", "--provider", &agent];
        let id = agent.clone();
        s.own_cli(&key, &args, None, move |s, answer| {
            if let Ok(doc) = answer {
                s.owner.joining.sharing.insert(id, doc);
            }
        });
    }
}
fn sharing(s: &Desktop, agent: &str, p: Palette, k: &Kit) -> El {
    let part = col()
        .w_full()
        .gap(8.)
        .child(heading(provider(agent), 14., p));
    let Some(doc) = s.owner.joining.sharing.get(agent) else {
        let run = s.owner.run(&format!("sharing-{agent}"));
        return part.child(match run.and_then(|run| run.error.as_deref()) {
            Some(why) => error("", why, p, k),
            None => label("Reading settings…", 12., 400., p.muted),
        });
    };
    let found = |key: &str| {
        let mut all = doc["values"].as_array().into_iter().flatten();
        all.find(|v| v["key"] == key)
    };
    let mut items = Vec::new();
    for (key, title) in [
        ("content_capture", "Send prompts and command text"),
        ("telemetry", "Send activity to OpenBox"),
        ("finops", "Send token usage"),
    ] {
        let Some(value) = found(key) else { continue };
        let on = value["value"] == true || value["value"] == "true";
        let mut words = if on { "On" } else { "Off" }.to_owned();
        if value["read_only"] == true {
            let who = value["reason"].as_str().or(value["source"].as_str());
            words = format!("{words} · Locked by {}", who.unwrap_or_default());
        }
        items.push((title, words));
    }
    if items.is_empty() {
        return part;
    }
    part.child(values(&items, false, p))
}

fn review(s: &Desktop, p: Palette, k: &Kit) -> El {
    let joining = &s.owner.joining;
    let place = &joining.reached;
    let name = if place.name.is_empty() {
        "Self-hosted organization"
    } else {
        &place.name
    };
    let small = |words: &str| label(words.to_owned(), 12., 400., p.muted).wrap();
    let addresses = [
        ("Dashboard address", place.backend.clone()),
        ("Data address", place.core.clone()),
    ];
    let about = "Pending until your agents are linked and your organization’s rules are confirmed. Nothing changes for your agents before you confirm.";
    let pending = crate::shell::badge("Pending", p.warning, k);
    let organization = card("Organization", p)
        .child(setting(name, about, Some(pending), p))
        .child(rule(p))
        .child(
            col()
                .w_full()
                .px(24.)
                .pb(16.)
                .child(values(&addresses, true, p)),
        );
    let chosen = picked(s);
    let mut agents = col()
        .w_full()
        .radius(12.)
        .fill(p.card)
        .border(1., p.border)
        .border_layout()
        .shadow(1., 3., rune::Color::BLACK.alpha(0.10));
    for (i, tool) in list(s).enumerate() {
        let agent = id(tool).to_owned();
        let installed = tool["installed"] == true;
        let title = provider(&agent).to_owned();
        let on = chosen.contains(&agent);
        let working = joining.active.as_ref() == Some(&agent) && s.owner.running(LINK);
        let ids = chosen.clone();
        let tick = Checkbox::new(on)
            .icon(k.glyph.check)
            .label(format!("Protect {title}"))
            .hide_label()
            .disabled(busy(s) || ready(tool) || !installed)
            .on_toggle(move |s: &mut Desktop| {
                let mut ids = ids.clone();
                if on {
                    ids.retain(|v| *v != agent)
                } else {
                    ids.push(agent.clone())
                }
                s.owner.joining.picked = Some(ids)
            })
            .build(k)
            .key(format!("link-{}", id(tool)));
        let about = if !installed {
            "Not installed"
        } else if working {
            "Setting up…"
        } else {
            ""
        };
        let words = col()
            .grow(1.)
            .shrink()
            .min_w(0.)
            .gap(2.)
            .child(label(title, 14., 500., p.foreground))
            .children((!about.is_empty()).then(|| small(about)));
        if i > 0 {
            agents = agents.child(rule(p));
        }
        agents = agents.child(
            row()
                .w_full()
                .px(24.)
                .py(16.)
                .gap(16.)
                .items_center()
                .opacity(if installed { 1. } else { 0.6 })
                .child(crate::marks::mark(id(tool), k.dark))
                .child(words)
                .child(tick.w(16.)),
        );
    }
    let mut always = col().w_full().px(24.).py(16.).gap(4.).role("list");
    for words in [
        "For every agent action: what kind it was, which file, and when — even with prompts and commands turned off.",
        "For each action your organization’s rules check: the agent, the action, the file and any connected tool.",
        "The email and organization ID of your Claude account, once per chat.",
    ] {
        always = always.child(explain::bullet(words, p));
    }
    let linked = "Once your agents are linked, Catalyst gets your organization’s rules and who approves paused actions. You’ll see them on the Rules page.";
    let mut body = col()
        .w_full()
        .gap(16.)
        .child(organization)
        .child(
            col()
                .w_full()
                .gap(8.)
                .child(heading("Agents to link", 16., p))
                .child(small("Each ticked agent joins your organization. Its personal rules stop applying and your organization’s rules apply instead."))
                .child(progress(s, col().w_full().gap(16.).child(agents), p, k)),
        )
        .child(
            card("Required rules and reviewer", p)
                .child(setting("Not available until linked", linked, None, p)),
        )
        .child(card("Your organization always receives", p).child(always));
    if !chosen.is_empty() {
        let mut part = col()
            .w_full()
            .gap(8.)
            .child(heading("Optional sharing", 16., p))
            .child(small(
                "Your current settings. Once linked, your organization may lock some of them.",
            ));
        for agent in &chosen {
            part = part.child(sharing(s, agent, p, k));
        }
        body = body.child(part);
    }
    if joining.checking {
        body = body.child(small("Confirming your organization’s rules apply…"));
    }
    body.children(joining.problem.as_ref().map(|why| error("", why, p, k)))
}

fn switch(s: &Desktop, confirmed: bool, p: Palette, k: &Kit) -> El {
    let all = governed(s);
    let is = if all.len() == 1 { "is" } else { "are" };
    let mut body = col().w_full().gap(12.).child(
        label(
            format!("{} {is} set up again in Personal mode.", names(&all)),
            14.,
            400.,
            p.secondary_text,
        )
        .wrap(),
    );
    for (title, lines) in [
        ("What stops", &["Your activity, rule checks and approval requests stop going to your organization.".to_owned(),"Your organization’s policy no longer decides these agents’ actions.".into()][..]),
        ("What applies in Personal mode", &["Local safety checks. Only clear harms, such as running a downloaded script unread, are blocked. Any other check set to Block warns instead.".to_owned(),format!("Project and personal rules, chat goals, history, usage and costs. Records stay on this {DEVICE}."),"The AI model you chose (for example Claude) still receives the parts of your requests Catalyst needs to check them.".into()]),
        ("What your organization keeps", &["Events it already received and the decisions recorded there. Switching doesn’t delete them.".to_owned(),format!("Each agent’s registration stays on this {DEVICE}, so signing in again later reuses it.")]),
    ] {
        body = body.child(part(title, "", p));
        for words in lines {
            body = body.child(explain::bullet(words.clone(), p));
        }
    }
    if confirmed {
        progress(s, body, p, k)
    } else {
        body
    }
}
