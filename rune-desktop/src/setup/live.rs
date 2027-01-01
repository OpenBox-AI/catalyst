//! A setup this app really runs. The host installs, checks and puts back.
//! These screens only ask, and follow what it reports.
use super::*;
use progress::{Now, line, secondary};
use rune::{TextEdit, Tx};
use rune_kit::TextInput;
use serde_json::json;
use std::time::Duration;

/// How long setup waits for a first action before it says what to do next.
const LATE: f64 = 60.;
/// How often it looks for that action.
const LOOK: f64 = 3.;
const CHECK: &str = "model-check";

#[derive(Default)]
pub(super) struct Run {
    /// Cancel asked to go back to the agents.
    cancelled: bool,
    /// The bar never moves backwards when a stage is found on the way.
    furthest: f32,
    /// When the download was first seen, and how much was there.
    download: Option<(std::time::Instant, u64)>,
    speed: Option<f64>,
    /// The choice the model check answered, and whether it may be billed.
    checked: Option<(String, bool)>,
    steps: bool,
    answered: bool,
    org: Organization,
    first: First,
}
#[derive(Default)]
struct Organization {
    hosted_elsewhere: bool,
    name: TextEdit,
    dashboard: TextEdit,
    policy: TextEdit,
}
#[derive(Default)]
struct First {
    since: Option<f64>,
    /// When setup finished. What a chat did before says nothing about the
    /// checks that were just turned on.
    finished: Option<chrono::DateTime<chrono::Utc>>,
    next: f64,
    seen: Option<String>,
    late: bool,
}

pub(super) fn active(s: &Desktop) -> bool {
    s.in_setup && s.owner.connected()
}
fn phase(s: &Desktop) -> &str {
    s.owner.setup["phase"].as_str().unwrap_or("idle")
}
fn working(s: &Desktop) -> bool {
    matches!(phase(s), "running" | "awaiting_browser" | "rolling_back")
}
fn busy(s: &Desktop) -> bool {
    working(s) || s.owner.busy("setup") || s.owner.busy("setup-action")
}
/// App analytics are on unless turned off in Settings. Setup says so instead of
/// asking, and the shared setup code also keeps an earlier "off".
pub(super) fn sharing(s: &Desktop) -> bool {
    s.docs
        .get("status")
        .is_none_or(|status| status["analytics"]["consent"] != "declined")
}
/// A reconnect keeps a computer in organization mode.
pub(super) fn organization(s: &Desktop) -> bool {
    let Some(doc) = s.docs.get("setup") else {
        return false;
    };
    let mut tools = doc["tools"].as_array().into_iter().flatten();
    active(s) && doc["mode"] == "cloud" && tools.any(|t| t["governed"] == true)
}
fn secure(address: &TextEdit) -> bool {
    let text = address.text.trim();
    let host = text.strip_prefix("https://").unwrap_or_default();
    !host.is_empty() && !host.starts_with('/') && !host.contains(char::is_whitespace)
}
pub(super) fn organization_ready(s: &Desktop) -> bool {
    let org = &s.setup.live.org;
    if !organization(s) {
        true
    } else if org.hosted_elsewhere {
        secure(&org.dashboard) && secure(&org.policy)
    } else {
        !org.name.text.trim().is_empty()
    }
}

/// The model as the request names it, with the effort it is checked at.
fn model(s: &Desktop) -> Option<Value> {
    let d = discovery(s)?;
    let (provider, id) = d.current()?.id.split_once(':')?;
    let known = d.options.iter().find(|o| o["provider"] == provider)?;
    let found = known["models"]
        .as_array()?
        .iter()
        .find(|m| m["model"] == id);
    let efforts = found.and_then(|m| m["efforts"].as_array());
    let efforts = efforts.map(Vec::as_slice).unwrap_or_default();
    let effort = if efforts.iter().any(|e| e == "default") {
        "default"
    } else {
        efforts.first().and_then(Value::as_str).unwrap_or("default")
    };
    Some(json!({"provider":provider,"model":id,"effort":effort}))
}
/// Catalyst's own copy of an agent answers a short prompt before setup starts.
fn needs_check(s: &Desktop) -> bool {
    let Some(d) = discovery(s) else { return false };
    d.current().is_some_and(|m| {
        d.tools
            .iter()
            .any(|t| t["provider"] == m.provider && pinned(t))
    })
}
fn choice(s: &Desktop) -> Option<String> {
    let d = discovery(s)?;
    Some(format!("{:?}{}", d.selected, model(s)?))
}
pub(super) fn confirmed(s: &Desktop) -> bool {
    let checked = s.setup.live.checked.as_ref().map(|(choice, _)| choice);
    !needs_check(s) || (checked.is_some() && checked == choice(s).as_ref())
}
pub(super) fn checking(s: &Desktop) -> bool {
    s.owner.running(CHECK)
}
pub(super) fn stop_check(s: &mut Desktop) {
    s.stop_run(CHECK)
}
pub(super) fn forget_check(s: &mut Desktop) {
    s.stop_run(CHECK);
    s.setup.live.checked = None;
    s.owner.runs.remove(CHECK);
}

/// From Choose your agents to Allow background checks.
pub(super) fn advance(s: &mut Desktop) {
    let Some(d) = discovery(s) else { return };
    if busy(s) || !organization_ready(s) {
        return;
    }
    s.setup.picked = Some(d.selected);
    if confirmed(s) {
        s.owner.forget("setup");
        s.setup.step = Step::Approval;
        return;
    }
    check(s, |s| s.setup.step = Step::Approval);
}

fn check(s: &mut Desktop, then: fn(&mut Desktop)) {
    let (Some(chosen), Some(model)) = (choice(s), model(s)) else {
        return;
    };
    s.setup.live.checked = None;
    let word = |name: &str| model[name].as_str().unwrap_or_default().to_owned();
    let (provider, name, effort) = (word("provider"), word("model"), word("effort"));
    let args = [
        "lms",
        "verify",
        "--provider",
        &provider,
        "--model",
        &name,
        "--effort",
        &effort,
        "--require-bundled",
    ];
    let asked = (provider.clone(), name.clone());
    s.own_cli(CHECK, &args, None, move |s, answer| {
        let Ok(reply) = answer else { return };
        let account = reply["auth_mode"] == "subscription"
            || (asked.0 == "muse" && reply["auth_mode"] == "native_oauth");
        let verified = reply["verified"] == true
            && account
            && pinned(&reply)
            && reply["provider"] == asked.0.as_str()
            && reply["model"] == asked.1.as_str();
        if !verified {
            let why = reply["reason"].as_str().filter(|why| !why.is_empty());
            let why = why.unwrap_or("Check you’re signed in with your plan, then try again.");
            if let Some(run) = s.owner.runs.get_mut(CHECK) {
                run.error = Some(why.into())
            }
            return;
        }
        // The choice may have changed while the model was asked.
        if choice(s).as_ref() == Some(&chosen) && s.in_setup {
            let billed = reply["subscription_verified"] != true;
            s.setup.live.checked = Some((chosen, billed));
            then(s)
        }
    });
}

pub(super) fn can_activate(s: &Desktop) -> bool {
    active(s)
        && !busy(s)
        && !checking(s)
        && phase(s) != "recovery_required"
        && organization_ready(s)
        && discovery(s).is_some_and(|d| d.ready())
}

/// Continue on the last page before anything changes, and Try again after.
pub(super) fn activate(s: &mut Desktop) {
    if !can_activate(s) {
        return;
    }
    if !confirmed(s) {
        return check(s, activate);
    }
    let (Some(d), Some(model)) = (discovery(s), model(s)) else {
        return;
    };
    let providers = d.selected;
    let org = organization(s);
    let mode = if org { "org" } else { "standalone" };
    let form = &s.setup.live.org;
    let text = |field: &TextEdit| field.text.trim().to_owned();
    let place = if form.hosted_elsewhere {
        json!({"backend_url":text(&form.dashboard),"core_url":text(&form.policy),"organization":""})
    } else {
        json!({"backend_url":"https://api.openbox.ai","core_url":"https://core.openbox.ai",
            "organization":text(&form.name)})
    };
    let request = json!({"providers":&providers,"mode":mode,"default_model":model,
        "organization":if org { place } else { Value::Null },
        "notifications":true,"analytics":sharing(s)});
    s.setup.picked = Some(providers);
    s.setup.live = Run {
        checked: s.setup.live.checked.take(),
        org: std::mem::take(&mut s.setup.live.org),
        ..Default::default()
    };
    changed(
        s,
        json!({"phase":"running","message":"Checking prerequisites…","mode":mode}),
    );
    let args = json!({"request":request});
    s.own("setup", "finish_onboarding", args, |s, reply| match reply {
        Ok(state) => changed(s, state.clone()),
        // A lost answer is no proof that setup stopped or was put back.
        Err(_) => ask_status(s),
    });
}
fn ask_status(s: &mut Desktop) {
    let args = json!({"checkRecovery":false});
    s.own("setup-status", "setup_status", args, |s, reply| {
        let state = reply.clone().unwrap_or_else(|_| {
            json!({"phase":"recovery_required","message":
                "We couldn’t tell whether setup finished. Choose Recover setup before trying again."})
        });
        changed(s, state)
    });
}

/// Continue is what setup waits for, so its question opens on it.
pub(crate) fn first_focus(s: &Desktop) -> Option<&'static str> {
    let asks = active(s) && s.setup.step == Step::Running;
    (asks && s.owner.setup["awaiting_admin"].is_string()).then_some("setup-admin-yes")
}

/// What an earlier setup left, for a start that found one unfinished.
pub(crate) fn recover(s: &mut Desktop) {
    // Its page is a setup page. Nothing is read before it is settled.
    s.scope = crate::startup::Route::Setup;
    s.in_setup = true;
    s.setup = State {
        step: Step::Recovery,
        ..Default::default()
    };
    s.owner.setup = json!({"phase":"recovery_required",
        "message":"Choose Recover setup before you start setup."});
    let args = json!({"checkRecovery":true});
    s.own(
        "setup-status",
        "setup_status",
        args,
        |s, reply| match reply {
            Ok(state) if state["phase"] != "idle" => changed(s, state.clone()),
            Ok(_) => crate::owner::open(s),
            Err(_) => s.owner.fail(
                "setup",
                "Couldn’t check whether an earlier setup needs finishing.",
            ),
        },
    );
}

/// The host says where setup stands.
pub(crate) fn changed(s: &mut Desktop, state: Value) {
    let before = phase(s).to_owned();
    s.owner.setup = state;
    if !s.in_setup {
        return;
    }
    measure(s);
    let after = phase(s).to_owned();
    if s.owner.setup["awaiting_admin"].is_null() {
        s.setup.live.answered = false;
    }
    let left = s.owner.setup["admin_cleanup"].as_array();
    let left = left.is_some_and(|all| !all.is_empty());
    let put_back = after == "idle" || after == "rolled_back";
    if s.setup.live.cancelled && put_back {
        s.setup.live.cancelled = false;
        if !left {
            s.setup.step = Step::Agents;
            look_again(s);
            return;
        }
    }
    s.setup.step = match after.as_str() {
        "running" | "awaiting_browser" | "rolling_back" => Step::Running,
        // A reconnect goes straight back to the agents.
        "complete" if s.scope == crate::startup::Route::Ready => {
            leave(s);
            s.go(crate::Section::Agents);
            return;
        }
        "complete" => Step::Activated,
        "rolled_back" if closed_prompt(s) => Step::Rejected,
        "rolled_back" => Step::Failed,
        "recovery_required" => Step::Recovery,
        _ => return,
    };
    // Choices are made on what is there now.
    if before != after && matches!(after.as_str(), "rolled_back" | "complete") {
        look_again(s)
    }
}

/// Reads the agents again without leaving the page.
pub(super) fn look_again(s: &mut Desktop) {
    if !active(s) {
        return s.refresh();
    }
    let args = json!({"completed":false});
    s.own("discover", "setup_prerequisites", args, |s, reply| {
        if let Ok(doc) = reply
            && s.in_setup
        {
            s.error = None;
            s.docs.insert("setup", doc.clone());
        }
    });
}
pub(super) fn looking(s: &Desktop) -> bool {
    active(s) && s.owner.busy("discover")
}
pub(crate) fn downloaded(s: &mut Desktop) {
    if s.in_setup {
        look_again(s)
    } else if s.scope == crate::startup::Route::Ready && !s.loading {
        s.reload()
    }
}
/// The developer came back, maybe from signing in somewhere else.
pub(crate) fn focused(s: &mut Desktop) {
    if active(s) && s.setup.step == Step::Agents && !busy(s) && !checking(s) {
        look_again(s)
    }
}

fn measure(s: &mut Desktop) {
    let state = &s.owner.setup;
    let part = |v: &Value, name: &str| v[name].as_f64().unwrap_or_default();
    let steps = &state["progress"];
    let share = (part(steps, "done") / part(steps, "total").max(1.)) as f32;
    let live = &mut s.setup.live;
    live.furthest = live.furthest.max(share);
    let Some(received) = state["jev"]["received"].as_u64() else {
        live.download = None;
        live.speed = None;
        return;
    };
    let now = std::time::Instant::now();
    match live.download {
        Some((since, start)) if received >= start => {
            let seconds = now.duration_since(since).as_secs_f64();
            if seconds >= 0.5 && received > start {
                live.speed = Some((received - start) as f64 / seconds)
            }
        }
        _ => live.download = Some((now, received)),
    }
}

fn act(s: &mut Desktop, command: &'static str) {
    s.own("setup-action", command, json!({}), |s, reply| {
        if let Ok(state) = reply {
            changed(s, state.clone())
        }
    });
}
fn cancel(s: &mut Desktop) {
    s.setup.live.cancelled = true;
    act(s, "cancel_setup")
}
/// The answer to Allow administrator access. Only Continue lets the system
/// ask for a password.
fn answer(s: &mut Desktop, allow: bool) {
    s.setup.live.answered = true;
    let args = json!({"allow":allow});
    s.own("setup-admin", "answer_admin_access", args, |s, reply| {
        if reply.is_err() {
            s.setup.live.answered = false
        }
    });
}

// --- what a failure was -------------------------------------------------

const PREFIXES: [&str; 2] = [
    "Setup couldn’t finish turning on Catalyst’s checks: ",
    "The administrator step did not finish changing Catalyst's hooks: ",
];
/// The administrator step's own words inside a setup error.
fn admin_detail(message: &str) -> Option<&str> {
    PREFIXES.iter().find_map(|p| message.strip_prefix(p))
}
fn failure(s: &Desktop) -> Option<(approval::Kind, String, bool)> {
    let state = &s.owner.setup;
    let known = &state["admin_failure"];
    if let Some(kind) = known["kind"].as_str() {
        let detail = known["detail"].as_str().unwrap_or_default();
        let changed = known["may_have_applied"] == true;
        return Some((approval::Kind::named(kind), detail.into(), changed));
    }
    let detail = admin_detail(state["error"].as_str()?)?;
    Some((approval::Kind::of(detail), detail.into(), true))
}
fn closed_prompt(s: &Desktop) -> bool {
    failure(s).is_some_and(|(kind, _, _)| kind == approval::Kind::Cancelled)
}
/// Whether anything an administrator installed may still be there.
pub(super) fn nothing_enabled(s: &Desktop) -> bool {
    if !active(s) || s.setup.step == Step::Declined {
        return true;
    }
    let left = s.owner.setup["admin_cleanup"].as_array();
    left.is_none_or(Vec::is_empty) && !failure(s).is_some_and(|(_, _, changed)| changed)
}

/// Why setup did not finish, under its page's title.
pub(super) fn why(s: &Desktop, mut content: El, p: Palette, k: &Kit) -> El {
    let state = &s.owner.setup;
    let left = state["admin_cleanup"].as_array().into_iter().flatten();
    let left: Vec<String> = left.filter_map(|v| v.as_str().map(str::to_owned)).collect();
    let undone = phase(s) == "rolled_back";
    if undone && !left.is_empty() {
        content = content.child(left_behind(s, &left, p, k));
    } else if undone && s.setup.step == Step::Failed {
        content = content.child(line(
            "Setup didn’t finish. Changes from this attempt were restored. Review your choices and try again.",
            12.,
            400.,
            p.muted,
        ));
    }
    if (left.is_empty() || !undone)
        && s.setup.step != Step::Rejected
        && let Some(message) = state["message"].as_str().filter(|m| !m.is_empty())
    {
        content = content.child(line(message, 12., 400., p.muted));
    }
    let lost = s.owner.error("setup-action").or(s.owner.error("setup"));
    if let Some(message) = lost {
        content = content.child(bundled_row::error("Setup couldn’t finish", message, p, k));
    } else if let Some((kind, detail, changed)) = failure(s) {
        content = content.child(approval::admin_failure(s, p, k, kind, &detail, changed));
    } else if let Some(message) = state["error"].as_str().filter(|m| !m.is_empty()) {
        content = content.child(bundled_row::error("Setup couldn’t finish", message, p, k));
    }
    let steps = state["events"].as_array().map(Vec::as_slice);
    let steps = steps.unwrap_or_default();
    if steps.iter().any(|e| e["event"] == "step") {
        let open = s.setup.live.steps;
        content = content.child(
            row().child(
                crate::shell::disclosure("Show what setup did", open, p, k, |s| {
                    s.setup.live.steps = !s.setup.live.steps
                })
                .key("setup-steps"),
            ),
        );
        if open {
            content = content.child(crate::owner::steps::list(steps, p, k))
        }
    }
    content
}

fn left_behind(s: &Desktop, left: &[String], p: Palette, k: &Kit) -> El {
    let names = approval::names(left);
    let busy = s.owner.busy("setup-action");
    let remove = crate::theme::secondary_button(k, "Remove checks", |b| {
        b.disabled(busy)
            .on_press(|s: &mut Desktop| act(s, "remove_setup_admin_hooks"))
    });
    let title = format!("Catalyst’s checks for {names} are still installed");
    let words = "Setup didn’t finish. Your own settings are back as they were, but some of Catalyst’s checks are still installed. Remove them (needs an administrator), or try setup again.";
    let text = col()
        .child(crate::pages::alert_title(&title, p))
        .child(approval::paragraph(p, words));
    let lock = rune::icon(k.glyph.lock, 16.).color(p.secondary_text);
    approval::callout(p, lock, true, text).child(remove.key("setup-remove-checks"))
}

// --- the pages ----------------------------------------------------------

pub(super) fn headline(s: &Desktop, d: &Discovery) -> (String, String) {
    let names = approval::names(&d.selected);
    match phase(s) {
        "rolling_back" => (
            "Restoring your settings".into(),
            "Putting your agents’ settings back as they were. Nothing Catalyst changed is kept."
                .into(),
        ),
        "awaiting_browser" => {
            let who = if organization(s) {
                "your organization".to_owned()
            } else {
                names
            };
            (
                format!("Sign in to {who} in your browser"),
                "Come back here when you’re done.".into(),
            )
        }
        _ if connecting(s) => (
            "Turning on Catalyst".into(),
            format!("Catalyst is connecting {names}."),
        ),
        _ => (
            "Preparing local checks".into(),
            format!(
                "Catalyst downloads a small AI model that checks actions on your {DEVICE}. It runs locally."
            ),
        ),
    }
}
fn stage(s: &Desktop) -> &str {
    match s.owner.setup["progress"]["label"].as_str() {
        Some("Installing protection") => "Turning on checks",
        Some("Checking your agents are protected") => "Making sure your agents are checked",
        Some(label) if !label.is_empty() => label,
        _ => "Getting ready",
    }
}
fn connecting(s: &Desktop) -> bool {
    matches!(
        stage(s),
        "Turning on checks" | "Making sure your agents are checked" | "Saving setup"
    )
}
fn grouped(n: f64) -> String {
    let digits = format!("{n:.0}");
    let mut out = String::new();
    for (i, c) in digits.chars().enumerate() {
        if i > 0 && (digits.len() - i).is_multiple_of(3) {
            out.push(',')
        }
        out.push(c)
    }
    out
}
fn time_left(seconds: f64) -> String {
    if seconds < 60. {
        format!("About {:.0}s left", seconds.ceil().max(1.))
    } else {
        format!("About {:.0} min left", (seconds / 60.).ceil())
    }
}
fn now(s: &Desktop) -> Now {
    let mut now = Now {
        title: stage(s).into(),
        connecting: connecting(s),
        done: Some(s.setup.live.furthest),
        password: stage(s) == "Turning on checks",
        ..Default::default()
    };
    let jev = &s.owner.setup["jev"];
    let (received, total) = (jev["received"].as_f64(), jev["total"].as_f64());
    if phase(s) == "rolling_back" {
        now.title = "Putting your agents’ settings back".into();
        now.note = Some("Nothing Catalyst changed is kept.".into());
        now.trailing = Some(String::new());
        now.done = None;
        now.undoing = true;
    } else if let (Some(received), Some(total)) = (received, total) {
        now.password = false;
        if received < total {
            let speed = s.setup.live.speed.filter(|speed| *speed > 0.);
            now.title = "Downloading local checks".into();
            now.done = Some((received / total) as f32);
            now.trailing = Some(speed.map_or(String::new(), |v| time_left((total - received) / v)));
            now.speed = speed.map(|v| format!("{:.0} MB/s", (v / 1e6).round().max(1.)));
            now.note = Some(format!(
                "{} MB of {} MB",
                grouped((received / 1e6).floor()),
                grouped((total / 1e6).ceil())
            ));
        } else {
            now.title = "Checking the download…".into();
            now.done = None;
            now.note = Some(String::new());
        }
    } else if phase(s) == "awaiting_browser" {
        now.title = "Waiting for you to sign in".into();
    }
    now
}

pub(super) fn running(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    content: El,
    footer: El,
    layers: &mut Vec<El>,
) -> (El, El) {
    let browser = &s.owner.setup["browser"];
    let signing = phase(s) == "awaiting_browser";
    let url = browser["url"].as_str().filter(|_| signing);
    let wait = (signing && browser.is_object())
        .then(|| bundled_row::browser_wait(url, browser["code"].as_str(), p, k));
    let mut content = now(s).view(content, wait, p, k);
    let lost = ["setup-action", "setup-admin", "browser"];
    if let Some(message) = lost.iter().find_map(|key| s.owner.error(key)) {
        content = content.child(bundled_row::error("Setup couldn’t finish", message, p, k));
    }
    if let Some(what) = s.owner.setup["awaiting_admin"].as_str() {
        administrator(s, what, p, k, layers);
    }
    let stop = |quiet: bool| {
        let busy = s.owner.busy("setup-action");
        let button = if quiet {
            Button::new("Cancel setup")
                .variant(ButtonVariant::Ghost)
                .disabled(busy)
                .on_press(cancel)
                .build(k)
        } else {
            secondary(k, "Cancel setup", |b| b.disabled(busy).on_press(cancel))
        };
        button.key("setup-cancel")
    };
    let footer = if phase(s) == "rolling_back" {
        footer.h(32.)
    } else if let Some(url) = url {
        let url = url.to_owned();
        let open = Button::new("Open browser")
            .variant(ButtonVariant::Ghost)
            .control_size(ControlSize::Large)
            .label_with({
                let ink = p.primary_text;
                move |font, _| rune::text("Open browser").font(font).color(ink)
            })
            .on_press_tx(move |s: &mut Desktop, tx| crate::owner::open_url(s, &url, tx))
            .build(k)
            .fill(p.primary)
            .key("setup-browser");
        footer.child(stop(true)).child(el().grow(1.)).child(open)
    } else {
        footer.child(el().grow(1.)).child(stop(false))
    };
    (content, footer)
}

/// Asked before the system's own prompt, so that one never comes unannounced.
fn administrator(s: &Desktop, what: &str, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    let system = if cfg!(windows) { "Windows" } else { "macOS" };
    let first = if what == "enrollment" {
        format!(
            "To connect to your organization securely, Catalyst needs an administrator’s approval on this {DEVICE}."
        )
    } else {
        format!(
            "The local checks are ready. To finish turning on Catalyst, it needs an administrator’s approval on this {DEVICE}."
        )
    };
    let answered = s.setup.live.answered;
    let body = col()
        .w_full()
        .px(25.)
        .gap(12.)
        .child(line(
            format!("{first} {system} asks for your password when you choose Continue."),
            14.,
            400.,
            p.secondary_text,
        ))
        .child(crate::owner::explain::link(
            crate::owner::explain::Question::Administrator,
            p,
            k,
        ));
    let buttons = row()
        .w_full()
        .px(25.)
        .pt(20.)
        .pb(25.)
        .gap(8.)
        .justify_end()
        .child(
            crate::theme::dialog_button(k, "Not now", |b| {
                b.disabled(answered)
                    .on_press(|s: &mut Desktop| answer(s, false))
            })
            .key("setup-admin-no"),
        )
        .child(
            Button::new("Continue")
                .variant(ButtonVariant::Contrast)
                .disabled(answered)
                .on_press(|s: &mut Desktop| answer(s, true))
                .build(k)
                .key("setup-admin-yes"),
        );
    layers.push(crate::shell::modal_marked(
        Some("lock"),
        "setup-admin",
        "Allow administrator access",
        480.,
        // An unanswered question does not vanish.
        |_: &mut Desktop| {},
        body,
        buttons,
        p,
    ));
}

/// Its own copy answered the check for exactly this choice.
pub(super) fn answered(s: &Desktop) -> bool {
    needs_check(s) && confirmed(s)
}

pub(super) fn failed(s: &Desktop, p: Palette, k: &Kit, content: El, footer: El) -> (El, El) {
    let content = why(s, content, p, k)
        .children(check_note(s, p, k))
        .children(crate::owner::removal::way_out(s, k));
    let caption = if checking(s) {
        "Checking the model…"
    } else {
        "Try again"
    };
    let footer = footer
        .child(
            Button::new("Back to agents")
                .variant(ButtonVariant::Ghost)
                .disabled(busy(s))
                .on_press(|s: &mut Desktop| {
                    s.owner.forget("setup");
                    s.setup.step = Step::Agents
                })
                .build(k)
                .key("setup-back-agents"),
        )
        .child(el().grow(1.))
        .child(approval::primary(k, p, caption, !can_activate(s), activate).key("setup-retry"));
    (content, footer)
}

pub(super) fn recovery(s: &Desktop, p: Palette, k: &Kit, content: El, footer: El) -> (El, El) {
    let recover = approval::primary(k, p, "Recover setup", busy(s), |s| {
        act(s, "retry_setup_recovery")
    });
    let content = why(s, content, p, k).children(crate::owner::removal::way_out(s, k));
    (
        content,
        footer
            .child(
                Button::new("Back to agents")
                    .variant(ButtonVariant::Ghost)
                    .disabled(busy(s))
                    .on_press(|s: &mut Desktop| {
                        // The first page says why setup cannot start yet.
                        s.setup.step = Step::Agents;
                        look_again(s)
                    })
                    .build(k)
                    .key("setup-back-agents"),
            )
            .child(el().grow(1.))
            .child(recover.key("setup-recover")),
    )
}

/// What the model check said, when that needs saying.
pub(super) fn check_note(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let run = s.owner.run(CHECK).filter(|run| !run.busy);
    if let Some(why) = run.and_then(|run| run.error.as_deref()) {
        let title = "Couldn’t confirm your plan covers this model";
        return Some(bundled_row::error(title, why, p, k));
    }
    let billed = s
        .setup
        .live
        .checked
        .as_ref()
        .is_some_and(|(_, billed)| *billed);
    (billed && needs_check(s) && confirmed(s)).then(|| {
        line(
            "We couldn’t confirm this uses your Claude plan. It may be billed to your API account instead.",
            12.,
            400.,
            p.muted,
        )
    })
}

/// Where the organization is, for a computer that already works with one.
pub(super) fn organization_form(s: &Desktop, p: Palette, k: &Kit) -> El {
    let org = &s.setup.live.org;
    let fields = crate::theme::form_fields(k, p);
    let input = |key: &'static str,
                 title: &'static str,
                 hint: &'static str,
                 text: &TextEdit,
                 edit: fn(&mut Desktop) -> &mut TextEdit| {
        TextInput::new(text)
            .label(title)
            .placeholder(hint)
            .width(Some(256.))
            .height(32.)
            .on_edit(edit)
            .build(&fields)
            .fill(fields.c.bg_base)
            .border(1., p.input)
            .key(key)
    };
    let item = |title: &str, about: &str, control: El| {
        row()
            .w_full()
            .px(18.)
            .py(12.)
            .gap(16.)
            .items_center()
            .child(
                col()
                    .grow(1.)
                    .shrink()
                    .min_w(0.)
                    .child(line(title, 14., 500., p.foreground))
                    .children((!about.is_empty()).then(|| line(about, 12., 400., p.muted))),
            )
            .child(control)
    };
    let own = Checkbox::new(org.hosted_elsewhere)
        .icon(k.glyph.check)
        .label("Self-hosted")
        .hide_label()
        .on_toggle(|s: &mut Desktop| {
            let org = &mut s.setup.live.org;
            org.hosted_elsewhere = !org.hosted_elsewhere
        })
        .build(k)
        .key("setup-self-hosted");
    let rule = || el().h(1.).w_full().fill(p.border);
    let mut card = col()
        .w_full()
        .radius(12.)
        .clip_rounded(12.)
        .fill(p.card)
        .border(1., p.border)
        .child(item("Self-hosted", "", own))
        .child(rule());
    card = if org.hosted_elsewhere {
        card.child(item(
            "Dashboard address",
            "Your administrator has these.",
            input(
                "setup-dashboard",
                "Dashboard address",
                "https://openbox.example.com",
                &org.dashboard,
                |s| &mut s.setup.live.org.dashboard,
            ),
        ))
        .child(rule())
        .child(item(
            "Policy server address",
            "",
            input(
                "setup-policy",
                "Policy server address",
                "https://core.openbox.example.com",
                &org.policy,
                |s| &mut s.setup.live.org.policy,
            ),
        ))
    } else {
        card.child(item(
            "Organization ID",
            "",
            input(
                "setup-organization",
                "Organization ID",
                "acme",
                &org.name,
                |s| &mut s.setup.live.org.name,
            ),
        ))
    };
    col().w_full().gap(12.).child(card).child(line(
        "You’ll sign in when Catalyst turns on. These details aren’t saved yet.",
        12.,
        400.,
        p.muted,
    ))
}

// --- after setup ----------------------------------------------------------

/// Whether the first action has arrived, under the way to send it.
pub(super) fn first_action(s: &Desktop, first: &str, p: Palette, k: &Kit) -> El {
    let small = |words: String| line(words, 12., 400., p.muted);
    if !active(s) {
        return small(format!("Waiting for {first}’s first action…")).h(18.);
    }
    let state = &s.setup.live.first;
    if let Some(seen) = &state.seen {
        let words = format!(
            "We can see {}. Its first action reached Catalyst and was checked.",
            name(seen)
        );
        return small(words).role("status").key("setup-seen");
    }
    if !state.late {
        return small(format!("Waiting for {first}’s first action…")).role("status");
    }
    let open = approval::primary(k, p, "Open Workspace", false, |s| {
        leave(s);
        s.go(crate::Section::Workspace)
    });
    col()
        .gap(8.)
        .items_start()
        .child(small(format!(
            "Nothing yet. Send a message in {first}, or open the Workspace."
        )))
        .child(open.key("setup-workspace"))
}

pub(crate) fn poll(s: &mut Desktop, now: f64, tx: &mut Tx) -> bool {
    if !active(s) || s.setup.step != Step::Activated || s.setup.live.first.seen.is_some() {
        return false;
    }
    let first = &mut s.setup.live.first;
    let since = *first.since.get_or_insert(now);
    let finished = *first.finished.get_or_insert_with(chrono::Utc::now);
    let late = now - since >= LATE;
    let changed = late != first.late;
    first.late = late;
    tx.wake_after(Duration::from_secs_f64(
        (first.next - now).clamp(0.05, LOOK),
    ));
    if now < first.next {
        return changed;
    }
    first.next = now + LOOK;
    let agents = s.setup.picked.clone().unwrap_or_default();
    s.own_cli(
        "first-action",
        &["session", "list", "--all"],
        None,
        move |s, answer| {
            let Ok(doc) = answer else { return };
            let mut tools = doc["sessions"].as_array().into_iter().flatten();
            let seen = tools.find_map(|row| {
                let tool = row["tool"].as_str()?;
                let at = row["updated_at"].as_str()?;
                let at = chrono::DateTime::parse_from_rfc3339(at).ok()?;
                if at <= finished {
                    return None;
                }
                agents.iter().any(|id| id == tool).then(|| tool.to_owned())
            });
            s.setup.live.first.seen = seen;
        },
    );
    changed
}

/// Setup is complete: the main window opens on it.
fn leave(s: &mut Desktop) {
    let doc = s.docs.get("setup").cloned().unwrap_or_default();
    s.setup = State::default();
    s.enter_ready(doc);
}
pub(super) fn finish(s: &mut Desktop, tx: &mut Tx, chat: bool) {
    if s.setup.step != Step::Activated || s.closed {
        return;
    }
    let picked = s.setup.picked.clone().unwrap_or_default();
    let own_copy = discovery(s).is_some_and(|d| d.tools.iter().any(pinned));
    leave(s);
    if let Some(provider) = picked.first().filter(|_| chat) {
        crate::workspace::first_chat(s, tx, provider)
    } else if own_copy {
        s.go(crate::Section::Agents)
    }
}
