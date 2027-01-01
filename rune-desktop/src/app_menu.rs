//! Application commands shared by the native menu bar and keyboard shortcuts.
use crate::{Desktop, Section, costs, help, navigation, shell, startup::Route, theme, workspace};
use rune::{AppHandle, El, MenuItem, Tx, col, el, row};

#[derive(Default)]
pub struct State {
    handle: Option<AppHandle<Desktop>>,
    published: Option<Snapshot>,
    pub about: bool,
}

#[derive(PartialEq, Eq, Clone, Copy)]
struct Snapshot {
    active: Option<Section>,
    hidden: bool,
    open: bool,
    ready: bool,
    feedback: bool,
    updates: bool,
    chat: Option<workspace::actions::Capabilities>,
}

fn available(s: &Desktop) -> bool {
    !s.in_setup
        && !s.menu.about
        && !s.feedback.visible()
        && !crate::owner::modal(s)
        && s.finding.is_none()
        && s.archive.confirming.is_none()
        && !s.task_editor.editing()
        && !crate::rules::modal(s)
        && s.workspace.action.is_none()
        && s.workspace.status_help.is_none()
        && !s.close_held
        && s.nav.pending().is_none()
        && (s.reader.is_none() || matches!(s.scope, Route::Ready | Route::Restored))
}

impl Snapshot {
    fn read(s: &Desktop) -> Self {
        let open = !s.closed;
        let active =
            (open && !s.in_setup && s.filters.session.is_none()).then_some(s.nav.current());
        Self {
            active,
            hidden: s.nav.sidebar_hidden(),
            open,
            ready: available(s),
            feedback: s.feedback.enabled,
            updates: s.owner.updates(),
            chat: if open {
                workspace::actions::menu(s)
            } else {
                None
            },
        }
    }
}

pub fn attach(s: &mut Desktop, handle: AppHandle<Desktop>) {
    s.menu.handle = Some(handle);
}

pub fn sync(s: &mut Desktop) {
    let Some(handle) = &s.menu.handle else { return };
    let current = Snapshot::read(s);
    if s.menu.published == Some(current) {
        return;
    }
    match handle.set_menu(items(current)) {
        Ok(()) => s.menu.published = Some(current),
        Err(error) => eprintln!("Could not update the Catalyst menu: {error:?}"),
    }
}

fn items(state: Snapshot) -> Vec<MenuItem<Desktop>> {
    let action = |menu: &str, id: &'static str, title: &str, key: Option<&str>| {
        let mut item =
            MenuItem::with_action(title, move |s: &mut Desktop, tx| dispatch(s, id, tx)).id(id);
        if !menu.is_empty() || cfg!(windows) {
            item = item.menu(if menu.is_empty() { "Catalyst" } else { menu });
        }
        if let Some(key) = key {
            item = item
                .key_equivalent(key.parse().expect("valid Catalyst shortcut"))
                .keys_first()
        }
        item
    };
    let mut items = vec![];
    if cfg!(windows) {
        items.push(action("Catalyst", "about", "About Catalyst", None));
    } else {
        items.push(MenuItem::about("About Catalyst", |s, tx| dispatch(s, "about", tx)).id("about"));
    }
    if state.updates {
        items.push(action("", "check-updates", "Check for Updates…", None));
    }
    items.extend([
        action("", "settings", "Settings…", Some("mod+comma")).enabled(state.ready),
        action("File", "new-rule", "New Rule…", Some("mod+n")).enabled(state.ready),
        action(
            "File",
            "choose-repository",
            "Choose Project…",
            Some("mod+o"),
        )
        .enabled(state.ready),
        action("File", "recheck-rules", "Recheck All Rules", None)
            .enabled(state.ready && state.active == Some(Section::Rules)),
        action("Edit", "find", "Find…", Some("mod+f")).enabled(state.ready),
        action(
            "View",
            "toggle-sidebar",
            if state.hidden {
                "Show Sidebar"
            } else {
                "Hide Sidebar"
            },
            Some("ctrl+cmd+s"),
        )
        .enabled(state.ready),
        MenuItem::separator().menu("View"),
    ]);
    for (i, section) in navigation::ALL.into_iter().take(10).enumerate() {
        let name = match section {
            Section::Costs => "FinOps",
            Section::Agents => "Protection",
            _ => section.label(),
        };
        items.push(
            action(
                "View",
                section.menu_id(),
                name,
                Some(&format!("mod+{}", (i + 1) % 10)),
            )
            .checked(state.active == Some(section))
            .enabled(state.ready && !(cfg!(windows) && section == Section::Vault)),
        );
    }
    items.extend([
        MenuItem::separator().menu("View"),
        action("View", "finops-filters", "Filters…", None)
            .enabled(state.ready && state.active == Some(Section::Costs)),
        MenuItem::separator().menu("View"),
        action("View", "refresh", "Refresh", Some("mod+r")).enabled(state.ready),
    ]);
    if let Some(chat) = state.chat {
        for (id, label, enabled) in [
            ("session:edit-goal", "Edit Goal…", true),
            ("session:add-rule", "New Rule…", true),
            ("session:protect-files", "Protect Files…", chat.protect),
            ("session:release", "Stop Checking Goal…", chat.release),
        ] {
            if id == "session:release" {
                items.push(MenuItem::separator().menu("Chat"));
            }
            items.push(action("Chat", id, label, None).enabled(enabled && state.ready));
        }
    }
    items.extend([
        action("Window", "show-window", "Catalyst", None).checked(state.open),
        action("Help", "help", "Catalyst Help", None),
        action("Help", "tour:product", "Show Welcome Tour", None).enabled(state.ready),
        action("Help", "tour:page", "Tour This Page", None).enabled(state.ready && state.open),
    ]);
    if state.feedback {
        items.push(MenuItem::separator().menu("Help"));
        items.push(
            action("Help", "feedback", "Send Feedback…", Some("mod+shift+f")).enabled(state.ready),
        );
    }
    items
}

/// Brings the window to the front, or opens it.
pub fn show(s: &Desktop) {
    if let Some(handle) = &s.menu.handle {
        if s.closed {
            handle.open();
        }
        handle.focus();
    }
}

pub fn dispatch(s: &mut Desktop, id: &str, tx: &mut Tx) {
    if id == "help" {
        if tx.open_url("https://docs.openbox.ai").is_err() {
            eprintln!("Could not open Catalyst Help");
        }
        return;
    }
    show(s);
    if s.feedback.visible() {
        return;
    }
    if id == "feedback" && available(s) {
        crate::feedback::open(s, tx);
        return;
    }
    if id == "check-updates" {
        return crate::owner::update::check(s);
    }
    if id == "about" {
        s.help = false;
        s.menu.about = true;
        tx.focus_when_shown("about-close", true);
        return;
    }
    if !available(s) {
        return;
    }
    if let Some(section) = Section::from_menu(id) {
        s.go(section);
        return;
    }
    match id {
        "new-rule" | "choose-repository" | "tour:product" => {
            let before = s.nav.current();
            s.nav.set_dirty(s.settings.dirty());
            s.nav.command(id);
            s.route_changed(before);
        }
        "recheck-rules" => crate::rules::recheck(s),
        "toggle-sidebar" => s.nav.command(id),
        id if id.starts_with("session:") => workspace::actions::command(s, id),
        "tour:page" => help::start_tour(s, false, tx),
        "refresh" => {
            costs::invalidate(s);
            s.refresh()
        }
        "finops-filters" if s.nav.current() == Section::Costs => costs::open_filters(s),
        "find" => match s.nav.current() {
            Section::Workspace => workspace::focus_search(s, tx),
            Section::Costs => tx.focus("cost-search", true),
            Section::Rules => tx.focus("rules-search", true),
            _ => {}
        },
        _ => {}
    }
}

pub(super) fn version_line(version: &str) -> String {
    if version.is_empty() {
        return "Version unknown".into();
    }
    let release = || format!("Version {version}");
    let Some(suffix) = version.strip_prefix("0.0.0-dev") else {
        return release();
    };
    let (build, commit) = suffix
        .split_once('+')
        .map_or((suffix, None), |(a, b)| (a, Some(b)));
    let mut line = "Development build".to_owned();
    if !build.is_empty() {
        let Some(number) = build
            .strip_prefix(".internal.")
            .filter(|v| !v.is_empty() && v.bytes().all(|b| b.is_ascii_digit()))
        else {
            return release();
        };
        line.push_str(&format!(", build {number}"));
    }
    if let Some(hash) = commit {
        if hash.is_empty()
            || !hash
                .bytes()
                .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        {
            return release();
        }
        line.push_str(&format!(", commit {hash}"));
    }
    line
}

/// The app's icon at a size, as the system draws it.
pub(crate) fn app_icon(size: f32, p: theme::Palette) -> El {
    static MARK: rune::Icon =
        rune::Icon::svg("catalyst-mark", include_str!("../assets/catalyst-mark.svg"));
    let scale = size / 64.;
    el().size(size, size)
        .radius(15. * scale)
        .fill(p.icon_tile)
        .border(1., p.icon_edge)
        .child(
            rune::icon(&MARK, 39. * scale)
                .absolute(12.5 * scale, 12.5 * scale)
                .color(p.icon_mark)
                .a11y_hidden(),
        )
}

/// A build with debug checks is for trying out, and says so.
const TEST_BUILD: Option<&str> = if cfg!(debug_assertions) {
    Some("Rune test build. Not for release.")
} else {
    None
};
pub fn with_about(s: &Desktop, body: El, dark: bool) -> El {
    if !s.menu.about {
        return body;
    }
    let p = theme::Palette::new(dark);
    let k = theme::kit(dark);
    let version = version_line(s.status["cli_version"].as_str().unwrap_or_default());
    let card = col()
        .key("about")
        .role("dialog")
        .label("About Catalyst")
        .modal_trap()
        .padding(25.)
        .gap(8.)
        .w(480.)
        .items_center()
        .radius(16.)
        .fill(p.card)
        .border(1., p.border)
        .child(app_icon(64., p))
        .child(
            rune::text("Catalyst")
                .font(rune::TextStyle::new(18., 600.).mono().lh(28.))
                .role("heading")
                .color(p.foreground),
        )
        .child(shell::label("by OpenBox", 12., 400., p.muted))
        .child(shell::label(version, 12., 400., p.muted).wrap())
        .children(TEST_BUILD.map(|words| shell::badge(words, p.warning, &k)))
        .child(
            row().w_full().pt(12.).justify_end().child(
                shell::button(&k, "Close", |s| s.menu.about = false)
                    .key("about-close")
                    .size(72., 36.)
                    .autofocus(),
            ),
        );
    body.child(
        col()
            .absolute(0., 0.)
            .w_full()
            .h_full()
            .fill(p.scrim)
            .center()
            .child(card),
    )
}
