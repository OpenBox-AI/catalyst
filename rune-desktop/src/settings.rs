//! Settings edits use a local draft, saved from the bar at the bottom. CLI
//! fields retain their source and lock.
use crate::{
    Desktop, Section,
    pages::provider,
    shell::{dialog_layer, label},
    theme::Palette,
};
use rune::{El, ScrollSpec, TextStyle, col, el, row, text};
use rune_kit::{Button, ButtonVariant, ControlSize, Kit, Select, SelectAppearance, Switch, root};
use serde_json::Value;

mod details;
pub(crate) mod evidence;
mod held;
#[cfg(test)]
mod held_tests;
mod team;
#[cfg(test)]
mod tests;

#[derive(Default)]
pub struct State {
    // None means unchanged. Some(None) is an explicit switch back to System.
    appearance: Option<Option<bool>>,
    suggestions: Option<bool>,
    /// Whether to post notifications, until it is saved.
    notify: Option<bool>,
    /// Whether to watch browser chats, until it is saved.
    relay: Option<bool>,
    pending: Option<String>,
    picker: bool,
    advanced: bool,
    checks: bool,
    info: Option<Info>,
    team: team::Draft,
    held: held::Held,
}
#[derive(Clone, Copy)]
enum Info {
    Team,
    Sent,
    Analytics,
}

impl State {
    pub(super) fn dismiss_dialog(&mut self) {
        self.info = None;
        self.team = team::Draft::default();
    }
    pub fn dirty(&self) -> bool {
        self.count() > 0
    }
    pub fn discard(&mut self) {
        let held = std::mem::take(&mut self.held).emptied();
        *self = Self {
            held,
            ..Default::default()
        }
    }
    /// Whether a save is under way, so nothing asks about leaving again.
    pub(crate) fn saving(&self) -> bool {
        self.held.saving()
    }
    /// The agent was set up again, so what was saved applies.
    pub(crate) fn applied(&mut self) {
        self.held.applied()
    }
    pub(crate) fn interrupted(&mut self) {
        self.held.interrupted()
    }
    fn count(&self) -> usize {
        usize::from(self.appearance.is_some())
            + usize::from(self.suggestions.is_some())
            + usize::from(self.notify.is_some())
            + usize::from(self.relay.is_some())
            + self.held.values.len()
    }
}

fn activate(s: &mut Desktop, id: &str) {
    crate::archive::leave(s);
    s.settings.discard();
    if id == "upgrade" {
        s.settings_tab.clear();
        s.settings.info = Some(Info::Team);
        return;
    }
    s.settings_tab = id.into();
    if !matches!(id, "" | "privacy" | "safety" | "relay") && doc(s, "config")["provider"] != id {
        s.filters.provider = Some(id.into());
        s.refresh();
    }
}

pub fn open_plan(s: &mut Desktop) {
    s.go(Section::Settings);
    if s.nav.current() != Section::Settings || s.in_setup {
        return;
    }
    if s.settings.dirty() {
        s.settings.pending = Some("upgrade".into());
        s.settings.picker = false;
    } else {
        activate(s, "upgrade");
    }
}

pub fn request_tab(s: &mut Desktop, id: &str) {
    let id = match id {
        "general" | "account" | "upgrade" | "uninstall" => "",
        "checks" => "safety",
        other => other,
    };
    if id == s.settings_tab {
        return;
    }
    if s.settings.dirty() {
        s.settings.pending = Some(id.into());
        s.settings.picker = false;
    } else {
        activate(s, id)
    }
}

pub fn save(s: &mut Desktop) {
    if s.settings.held.busy() {
        return;
    }
    if let Some(on) = s.settings.notify {
        save_notifications(s, on)
    } else if let Some(on) = s.settings.relay {
        crate::owner::relay::ask(s, on)
    } else if !s.settings.held.values.is_empty() {
        held::start(s)
    } else if keep_preferences(s) {
        moved_on(s, false)
    }
}
pub(crate) fn relay_shown(s: &Desktop) -> bool {
    let saved = crate::owner::relay::on(s);
    s.settings.relay.unwrap_or(saved)
}
pub(crate) fn toggle_relay(s: &mut Desktop) {
    let next = !relay_shown(s);
    s.settings.relay = (crate::owner::relay::on(s) != next).then_some(next)
}
/// The change was made. Whatever else was held is saved now.
pub(crate) fn relay_saved(s: &mut Desktop) {
    s.settings.relay = None;
    save(s)
}

/// Writes the choice and reads it back. The rest is saved after that.
fn save_notifications(s: &mut Desktop, on: bool) {
    s.settings.held.fail(None);
    let args = serde_json::json!({"enabled":on});
    s.own(
        "notify",
        "set_notifications_enabled",
        args,
        move |s, reply| {
            if reply.is_err() {
                return s.settings.held.fail(Some(UNSAVED_NOTIFY));
            }
            let args = serde_json::json!({});
            s.own("notify", "notifications_enabled", args, move |s, reply| {
                if let Ok(now) = reply {
                    s.owner.notifications = now.as_bool()
                }
                if s.owner.notifications != Some(on) {
                    return s.settings.held.fail(Some(UNSAVED_NOTIFY));
                }
                s.settings.notify = None;
                save(s)
            })
        },
    )
}
const UNSAVED_NOTIFY: &str = "Couldn’t save notification settings. Try again.";

/// Saves what this window keeps itself. A failure leaves it in the draft.
fn keep_preferences(s: &mut Desktop) -> bool {
    if s.settings.appearance.is_none() && s.settings.suggestions.is_none() {
        return true;
    }
    let old = (s.dark, s.team_suggestions);
    if let Some(tips) = s.settings.suggestions {
        s.team_suggestions = tips
    }
    if let Some(appearance) = s.settings.appearance {
        s.set_dark(appearance)
    } else {
        s.save_preferences()
    }
    if s.preference_error.is_some() {
        (s.dark, s.team_suggestions) = old;
        return false;
    }
    s.settings.appearance = None;
    s.settings.suggestions = None;
    true
}
/// Everything is saved. Goes where the developer was headed, or stays and
/// shows what the CLI now holds.
fn moved_on(s: &mut Desktop, reread: bool) {
    // A setting that didn't take effect is said here before anything closes.
    if !s.settings.held.unconfirmed.is_empty() && (s.nav.pending().is_some() || s.close_held) {
        held::stay(s);
        return s.reload();
    }
    let pending = s
        .settings
        .pending
        .take()
        .filter(|_| s.nav.pending().is_none() && !s.close_held);
    if let Some(tab) = pending {
        let off = std::mem::take(&mut s.settings.held.unconfirmed);
        let before = s.generation;
        activate(s, &tab);
        s.settings.held.unconfirmed = off;
        // An agent's own tab reads the page already.
        if reread && s.generation == before {
            s.reload()
        }
    } else if s.nav.pending().is_some() || !reread {
        if !reread {
            s.settings.discard();
        }
        s.finish_leave()
    } else {
        s.reload()
    }
}
/// Reads what the shown tab needs, and closes a window that waited for a save.
pub(crate) fn poll(s: &mut Desktop, tx: &mut rune::Tx) -> bool {
    if s.close_held && !s.settings.dirty() && !s.settings.saving() {
        s.close_held = false;
        tx.close_window();
        return true;
    }
    held::poll(s)
}

fn doc<'a>(s: &'a Desktop, key: &str) -> &'a Value {
    s.docs.get(key).unwrap_or(&Value::Null)
}
fn list(v: &Value) -> &[Value] {
    v.as_array().map(Vec::as_slice).unwrap_or_default()
}
fn entry<'a>(s: &'a Desktop, key: &str) -> &'a Value {
    list(&doc(s, "config")["values"])
        .iter()
        .find(|v| v["key"] == key)
        .unwrap_or(&Value::Null)
}
fn value<'a>(s: &'a Desktop, key: &str) -> &'a Value {
    &entry(s, key)["value"]
}
fn device(s: &Desktop) -> &'static str {
    if s.windows { "PC" } else { "Mac" }
}
fn personal(s: &Desktop) -> bool {
    let status = doc(s, "status");
    status["mode"] == "standalone"
        && !list(&status["tools"])
            .iter()
            .any(|t| t["selected"] == true && t["mode"] == "cloud")
}
fn mode(raw: &str, personal: bool, locked: bool) -> &'static str {
    match raw {
        "off" => "Off",
        "monitor" => "Warn",
        "enforce" if personal && !locked => "Warn",
        "enforce" => "Block",
        _ => "Unknown",
    }
}
fn preset(s: &Desktop) -> &str {
    doc(s, "safety")["preset"]
        .as_str()
        .or_else(|| value(s, "safety.preset").as_str())
        .unwrap_or_default()
}
fn sentence(s: &Desktop) -> &'static str {
    sentence_for(s, preset(s))
}
fn sentence_for(s: &Desktop, preset: &str) -> &'static str {
    match preset {
        "relaxed" => "Fewer interruptions. Some checks are off, and the rest warn.",
        "recommended" if personal(s) => {
            "Catalyst blocks clear harms, and warns about other risky actions and about private data leaving your device."
        }
        "recommended" => {
            "Catalyst warns about risky actions and about private data leaving your device."
        }
        "lockdown" if personal(s) => {
            "Catalyst blocks clear harms. Every other check warns, because blocking needs an organization."
        }
        "lockdown" => "Catalyst blocks what its checks find.",
        _ => "The active safety preset is unavailable.",
    }
}
fn lock(s: &Desktop, key: &str) -> Option<&'static str> {
    lock_of(entry(s, key))
}
/// Who keeps a setting from being changed here.
pub(crate) fn lock_of(v: &Value) -> Option<&'static str> {
    if v["read_only"] != true {
        return None;
    }
    Some(match v["source"].as_str() {
        Some("managed") => "Locked by your organization",
        Some("env")
            if v["reason"]
                .as_str()
                .is_some_and(|r| r.contains("Claude Code settings")) =>
        {
            "Set by Claude Code’s settings"
        }
        Some("env") => "Set by your shell profile",
        _ => "Read-only setting",
    })
}
fn section(p: Palette, title: &str) -> El {
    col()
        .role("region")
        .label(title)
        .w_full()
        .max_w(1024.)
        .child(
            text(title.to_owned())
                .font(TextStyle::new(16., 600.).mono().lh(24.))
                .color(p.foreground)
                .role("heading")
                .h(24.),
        )
        .child(el().h(6.))
}
fn paragraph(p: Palette, description: &str) -> El {
    text(description.to_owned())
        .font(TextStyle::new(14., 400.).lh(20.))
        .color(p.muted)
        .wrap()
}
fn line(p: Palette) -> El {
    el().h(1.).w_full().fill(p.border)
}
fn item(p: Palette, title: &str, description: &str, control: El) -> El {
    item_with(p, title, description, None, control)
}
/// A row with something more to say under its sentence.
fn item_with(p: Palette, title: &str, description: &str, more: Option<El>, control: El) -> El {
    let mut words = col().grow(1.).shrink().min_w(0.);
    if !title.is_empty() {
        words = words.child(
            text(title.to_owned())
                .font(TextStyle::new(14., 600.).lh(20.))
                .color(p.foreground)
                .wrap(),
        );
    }
    if !description.is_empty() {
        words = words.child(paragraph(p, description))
    }
    col().w_full().child(line(p)).child(
        row()
            .w_full()
            .gap(16.)
            .py(12.)
            .items_center()
            .child(words.children(more))
            .child(control),
    )
}
fn action(k: &Kit, title: &str, f: impl Fn(&mut Desktop) + 'static) -> El {
    crate::theme::secondary_button(k, title, |button| button.on_press(f))
}
fn primary(k: &Kit, name: &'static str, press: fn(&mut Desktop)) -> El {
    // Contrast has a glossy gradient by default. Keep the native button's
    // hover, focus and press states over the desktop's solid primary surface.
    Button::new(name)
        .variant(ButtonVariant::Contrast)
        .on_press(press)
        .build(k)
        .gradient(rune::Color::TRANSPARENT, rune::Color::TRANSPARENT)
}
fn unavailable(s: &Desktop, k: &Kit, title: &str) -> El {
    crate::theme::secondary_button(k, title, |button| button.disabled(true))
        .help(s.why_off("This action is unavailable in this Rune build."))
}
pub(crate) fn switch(title: &str, on: bool) -> Switch {
    Switch::new(on)
        .control_size(ControlSize::Regular)
        .flat()
        .label(title)
        .hide_label()
}
fn readonly(k: &Kit, title: &str, on: bool) -> El {
    switch(title, on)
        .disabled(true)
        .build(k)
        .help("This setting is read-only in this Rune build.")
}
fn setting(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    key: &'static str,
    title: &str,
    description: &str,
) -> Option<El> {
    value(s, key).as_bool()?;
    let on = held::shown(s, key) == true;
    let mut out = item(p, title, description, toggle(s, k, key, title, on, on));
    if let Some(note) = lock(s, key) {
        out = out.child(label(note, 12., 400., p.muted))
    }
    Some(out)
}
/// Nothing is chosen while a save runs, or on values from before.
fn busy(s: &Desktop) -> bool {
    let unsure = ["config", "safety", "status"]
        .iter()
        .any(|n| s.shown.unread(n));
    s.settings.held.busy() || unsure
}
/// A switch held for the save bar. `shown` is where it stands on screen.
fn toggle(s: &Desktop, k: &Kit, key: &'static str, title: &str, on: bool, shown: bool) -> El {
    if !s.can_change() {
        return readonly(k, title, shown);
    }
    switch(title, shown)
        .disabled(busy(s) || entry(s, key)["read_only"] == true)
        .on_toggle(move |s: &mut Desktop| {
            if key == held::DECIDES && !on {
                s.settings.held.ask = Some(held::Ask::Delegate)
            } else {
                held::put(s, key, (!on).into())
            }
        })
        .build(k)
        .key(format!("setting-{key}"))
}
/// A setting each agent has of its own, shown once for all of them.
fn shared(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    key: &'static str,
    title: &str,
    description: &str,
    note: Option<El>,
) -> Option<El> {
    if value(s, key).is_null() {
        return None;
    }
    let mut about = description.to_owned();
    if held::selected(s).len() > 1 {
        about.push_str(" Applies to every agent.");
    }
    let mixed = held::mixed(s, key).filter(|_| !held::changed(s, key));
    let on = mixed.is_none() && held::is_on(&held::shown(s, key));
    let more = mixed.map(|(on, off)| {
        text(format!(
            "Mixed: on for {}, off for {}. Saving sets it for every agent.",
            on.join(", "),
            off.join(", ")
        ))
        .font(TextStyle::new(14., 400.).lh(20.))
        .color(p.foreground)
        .mt(4.)
        .wrap()
    });
    let words = col().children(more).children(note);
    let mut out = item_with(
        p,
        title,
        &about,
        Some(words),
        toggle(s, k, key, title, on, on),
    );
    if let Some(note) = lock(s, key) {
        out = out.child(label(note, 12., 400., p.muted))
    }
    Some(out)
}
fn general(s: &Desktop, p: Palette, k: &Kit, mut page: El, layers: &mut Vec<El>) -> El {
    let mut who = section(p, "Who decides").child(item(
        p,
        "Built-in checks",
        sentence(s),
        action(k, "Change in Rules", |s| s.go(Section::Rules)).key("change-rules"),
    ));
    let key = held::DECIDES;
    let about = if held::shown(s, key) == true {
        "If Catalyst stops an action, the agent can let itself try once more. It can still leave a decision to you."
    } else {
        "You decide whether a paused action can be tried again."
    };
    if let Some(toggle) = setting(s, p, k, key, "Let my agent decide", about) {
        who = who.child(toggle)
    }
    if let Some(toggle) = shared(
        s,
        p,
        k,
        "multiplayer",
        "Agent Sync",
        &format!(
            "Let chats in the same project see what each other is editing on this {}.",
            device(s)
        ),
        None,
    ) {
        who = who.child(toggle)
    }
    let owns = s.owner.connected();
    let backup = |title: &'static str, export: bool| {
        if !owns {
            return unavailable(s, k, title);
        }
        action(k, title, move |s| crate::owner::backup::begin(s, export)).key(if export {
            "backup-export"
        } else {
            "backup-restore"
        })
    };
    let backups = row()
        .gap(8.)
        .child(backup("Export backup", true))
        .child(backup("Restore backup", false));
    let mut catalyst = section(p, "Catalyst");
    if owns {
        let (title, about, more, buttons) = crate::owner::protect::row_of(s, p, k);
        catalyst = catalyst.child(item_with(p, &title, &about, more, buttons));
    }
    page = page.child(who).child(catalyst.child(item(
        p,
        "Backup and restore",
        &format!(
            "Export history, rules and settings with a passphrase, or restore them on this {}.",
            device(s)
        ),
        backups,
    )));
    page = page.children(crate::owner::helper::restored(s, p, k));
    let personal = personal(s);
    let (plan, about, manage) = if personal {
        (
            "Personal",
            "Use Security Check and personal rules for free.",
            "Upgrade to the Team plan",
        )
    } else {
        ("Team", "Your organization’s rules apply.", "Manage")
    };
    let mut plans = section(p, "Your plan").child(item(
        p,
        plan,
        about,
        action(k, manage, |s| s.settings.info = Some(Info::Team)).key("manage-plan"),
    ));
    if personal {
        let title = "Show team suggestions";
        let on = s.settings.suggestions.unwrap_or(s.team_suggestions);
        let toggle = switch(title, on)
            .on_toggle(move |s: &mut Desktop| {
                s.settings.suggestions = (s.team_suggestions == on).then_some(!on)
            })
            .build(k)
            .key("team-suggestions");
        plans = plans.child(item(
            p,
            title,
            "Show tips about team features as you work.",
            toggle,
        ));
    }
    let appearance = match s.settings.appearance.unwrap_or(s.dark) {
        None => "System",
        Some(false) => "Light",
        Some(true) => "Dark",
    };
    let width = crate::theme::fit_select(appearance, k);
    let picker = Select::new("appearance", &["System", "Light", "Dark"])
        .current(Some(appearance))
        .label("Appearance")
        .appearance(SelectAppearance::Field)
        .width(width)
        .open(s.settings.picker)
        .on_toggle(|s: &mut Desktop| s.settings.picker = !s.settings.picker)
        .on_close(|s: &mut Desktop| s.settings.picker = false)
        .on_choose(|s: &mut Desktop, choice, _| {
            let dark = match choice {
                "System" => None,
                "Light" => Some(false),
                "Dark" => Some(true),
                _ => return,
            };
            s.settings.appearance = (s.dark != dark).then_some(dark);
            s.settings.picker = false;
        })
        .build(&crate::theme::form_fields(k, p), layers);
    let picker = crate::theme::form_select(picker, k).pr(5.).w(width);
    let notify = if personal {
        "Tell me when an agent stops being checked"
    } else {
        "Notify me when an agent needs a decision"
    };
    let system = if s.windows { "Windows" } else { "macOS" };
    page.child(plans)
        .child(
            section(p, "Appearance and notifications")
                .child(item(p, "Appearance", "", picker))
                .child(notifications(s, p, k, notify, system)),
        )
        .child(section(p, "Remove Catalyst").child(item(
            p,
            "Uninstall Catalyst",
            "Remove the app, its checks and local history.",
            if owns {
                let error = s.owner.error("uninstaller").is_some();
                let title = if error { "Resume removal" } else { "Uninstall" };
                crate::theme::secondary_button(k, title, |b| {
                    b.disabled(crate::owner::removal::blocked(s))
                        .on_press(crate::owner::removal::begin)
                })
                .key("uninstall")
            } else {
                unavailable(s, k, "Uninstall")
            },
        )))
}

/// Whether this app posts notifications. A guest never does: the Catalyst app
/// already says the same thing.
fn notifications(s: &Desktop, p: Palette, k: &Kit, title: &str, system: &str) -> El {
    let about = format!("{system} still decides whether Catalyst’s notifications appear.");
    if !s.owner.connected() {
        let off = switch(title, false)
            .disabled(true)
            .build(k)
            .help(s.why_off("This action is unavailable in this Rune build."));
        return item(p, title, &about, off);
    }
    let saved = s.owner.notifications;
    let on = s.settings.notify.or(saved).unwrap_or(false);
    let toggle = switch(title, on)
        .disabled(saved.is_none() || s.owner.busy("notify"))
        .on_toggle(move |s: &mut Desktop| {
            s.settings.notify = (s.owner.notifications == Some(on)).then_some(!on)
        })
        .build(k)
        .key("setting-notifications");
    let mut more = col().gap(8.).items_start().mt(8.).child(
        action(k, "Open notification settings…", |s| {
            let args = serde_json::json!({});
            s.own("notify-open", "open_notification_settings", args, |_, _| {})
        })
        .key("notification-settings"),
    );
    if let Some(why) = s.owner.error("notify-read") {
        let words = format!("Catalyst couldn’t read this setting: {why}");
        more = more.child(crate::shell::error_note(words, p, k));
    }
    if let Some(why) = s.owner.error("notify-open") {
        let words = format!("{system} Settings couldn’t be opened: {why}");
        let words = words.replace("macOS Settings", "System Settings");
        more = more.child(crate::shell::error_note(words, p, k));
    }
    item_with(p, title, &about, Some(more), toggle)
}

pub fn view(s: &Desktop, p: Palette, k: &Kit, width: f32) -> El {
    let gutter = crate::shell::page_gutter(s, width);
    let mut layers = Vec::new();
    let page = col()
        .key("settings-page")
        .grow(1.)
        .shrink()
        .min_h(0.)
        .w_full()
        .px(gutter)
        .pt(24.)
        .gap(28.)
        .scroll(ScrollSpec {
            stick_bottom: false,
        });
    let page = if s.settings.held.unconfirmed.is_empty() {
        page
    } else {
        let lines = s.settings.held.unconfirmed.join("\n");
        page.child(
            crate::pages::callout(p, false, "A saved setting didn’t take effect", &lines, el())
                .max_w(1024.)
                .key("settings-unconfirmed"),
        )
    };
    let page = match s.settings_tab.as_str() {
        "" | "general" | "account" | "upgrade" | "uninstall" => general(s, p, k, page, &mut layers),
        "safety" | "checks" => details::safety(s, p, k, page, &mut layers),
        "privacy" => details::privacy(s, p, k, page, &mut layers),
        "relay" => page.child(crate::owner::relay::page(s, p, k)),
        id => details::agent(s, p, k, page, id, &mut layers),
    };
    let page = page.child(crate::shell::page_end(28.));
    let mut panel = col().w_full().h_full().child(page);
    if s.settings.dirty() {
        let held = &s.settings.held;
        let count = match s.settings.count() {
            _ if held.verifying() => "Checking the model…".to_owned(),
            1 => "1 unsaved change".to_owned(),
            n => format!("{n} unsaved changes"),
        };
        let mut words = col()
            .grow(1.)
            .shrink()
            .min_w(0.)
            .child(label(count, 14., 600., p.foreground).h(20.));
        if held::protective(s) {
            words = words.child(
                label(
                    if s.windows {
                        "Windows asks you to confirm on a separate screen. An agent can’t answer it."
                    } else {
                        "macOS asks for Touch ID or your password. An agent can’t answer it."
                    },
                    12.,
                    400.,
                    p.muted,
                )
                .wrap(),
            )
        }
        let (busy, verifying) = (held.busy(), held.verifying());
        let mut footer = col()
            .w_full()
            .fill(p.tint_brand)
            .role("region")
            .label("Unsaved changes")
            .px(gutter)
            .py(12.);
        if let Some(error) = &held.error {
            footer = footer
                .gap(8.)
                .child(crate::shell::error_note(error.clone(), p, k).w_full())
        }
        if s.preference_error.is_some() || held.error.is_some() {
            footer=footer.child(paragraph(p,"These changes weren’t saved. Choose Save to try again, or Discard to drop them.").role("alert"))
        }
        panel = panel.child(el().h(2.).w_full().fill(p.primary)).child(
            footer.child(
                row()
                    .items_center()
                    .gap(12.)
                    .w_full()
                    .child(el().size(8., 8.).radius(4.).fill(p.primary).a11y_hidden())
                    .child(words)
                    .child(
                        crate::theme::dialog_button(k, "Discard", |b| {
                            b.disabled(busy)
                                .on_press(|s: &mut Desktop| s.settings.discard())
                        })
                        .key("discard-settings"),
                    )
                    .child(
                        Button::new(if verifying { "Checking…" } else { "Save" })
                            .variant(ButtonVariant::Contrast)
                            .disabled(busy || held::invalid(s))
                            .on_press(save)
                            .build(k)
                            .key("save-settings"),
                    ),
            ),
        );
    } else if let Some(id) = &s.settings.held.again {
        // Setting an agent up again has its own coordinator.
        panel = panel.child(line(p)).child(
            row()
                .w_full()
                .role("region")
                .label("Set up again")
                .items_center()
                .gap(12.)
                .px(gutter)
                .py(12.)
                .child(
                    label(
                        format!("{} needs a quick re-setup to apply this.", provider(id)),
                        14.,
                        400.,
                        p.foreground,
                    )
                    .grow(1.),
                )
                .child(if s.owner.connected() {
                    let agent = id.clone();
                    Button::new("Apply now")
                        .variant(ButtonVariant::Contrast)
                        .disabled(crate::owner::protect::protecting(s))
                        .on_press(move |s: &mut Desktop| {
                            crate::owner::protect::set_up_again(s, &agent)
                        })
                        .build(k)
                        .key("apply-now")
                } else {
                    unavailable(s, k, "Apply now")
                }),
        );
    }
    root(panel, layers)
}

/// Asked before unsaved changes would be left behind.
pub(crate) fn leave_dialog(
    key: &str,
    s: &Desktop,
    p: Palette,
    k: &Kit,
    discard: fn(&mut Desktop, &mut rune::Tx),
    cancel: fn(&mut Desktop),
    save: fn(&mut Desktop, &mut rune::Tx),
) -> El {
    let (changes, them) = match s.settings.count() {
        1 => ("1 unsaved change".to_owned(), "it"),
        n => (format!("{n} unsaved changes"), "them"),
    };
    crate::shell::modal(
        key,
        "Save your changes?",
        480.,
        cancel,
        text(format!(
            "{changes} here. Save or discard {them} to continue."
        ))
        .font(k.ty.ui)
        .color(p.secondary_text)
        .px(25.)
        .wrap(),
        row()
            .w_full()
            .px(25.)
            .pt(20.)
            .pb(25.)
            .gap(8.)
            .child(
                crate::theme::dialog_button(k, "Discard", |b| b.on_press_tx(discard))
                    .press_on_return(),
            )
            .child(el().grow(1.))
            .child(
                crate::theme::dialog_button(k, "Cancel", |b| b.on_press(cancel)).press_on_return(),
            )
            .child(
                Button::new("Save")
                    .variant(ButtonVariant::Contrast)
                    .on_press_tx(save)
                    .build(k)
                    .press_on_return(),
            ),
        p,
    )
}

pub(super) fn with_dialog(s: &Desktop, window: El, p: Palette, k: &Kit) -> El {
    let mut layers = Vec::new();
    if let Some(info) = s.settings.info {
        details::dialog(s, p, k, info, &mut layers);
    }
    if let Some(ask) = s.settings.held.ask {
        layers.push(details::question_dialog(s, p, k, ask));
    }
    // Leaving a tab asks over the whole window, as leaving Settings does.
    if s.nav.current() == Section::Settings
        && s.settings.dirty()
        && s.settings.pending.is_some()
        && !s.settings.saving()
        && s.nav.pending().is_none()
        && !s.close_held
    {
        layers.push(leave_dialog(
            "settings-leave",
            s,
            p,
            k,
            |s, _| {
                if let Some(tab) = s.settings.pending.take() {
                    activate(s, &tab)
                }
            },
            |s| s.settings.pending = None,
            |s, _| save(s),
        ));
    }
    if layers.is_empty() {
        return window;
    }
    root(window, layers)
}

// The reference caps a dialog at eleven twelfths of the actual window.
