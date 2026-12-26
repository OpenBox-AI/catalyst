//! The macOS app menu (OpenBox, File, Edit, View, Session, Window, Help).
//!
//! The menu is described as plain data by [`spec`], from the state the web app
//! reports through [`set_menu_state`] and from what this build offers (an
//! update feed, a feedback endpoint). Applying a new state updates the built
//! menu in place when only labels, checks or enabled states changed, and
//! rebuilds it when its structure changed (the Session menu appears or goes,
//! the FinOps columns change).
//!
//! Every custom item shows and focuses the main window, then emits the `menu`
//! event with its id to that window. The exceptions are handled here: the
//! Window menu's "OpenBox" and the menu bar extra's "Open OpenBox" show the
//! window, "OpenBox Help" opens the docs site, and "Quit OpenBox" goes through
//! the app's exit path so a running setup step can finish first (the system's
//! own Quit item would terminate the process without it).
//!
//! Menu event handlers in Tauri are global, so this one handler also serves
//! the menu bar extra (`tray.rs`), whose ids are a subset of these.

use std::collections::HashMap;
use std::sync::{Mutex, MutexGuard, PoisonError};

use serde::Deserialize;
use tauri::menu::{CheckMenuItem, Menu, MenuItem, PredefinedMenuItem, Submenu, HELP_SUBMENU_ID};
use tauri::{AppHandle, Emitter, Manager, WebviewWindow, Wry};

use crate::tray::MAIN_WINDOW;

/// The event every custom item emits to the main window; the payload is the item id.
pub const MENU_EVENT: &str = "menu";

const HELP_URL: &str = "https://docs.openbox.ai";

/// Bounds on the FinOps columns the web app may put in the Columns submenu.
const MAX_COLUMNS: usize = 32;
const MAX_COLUMN_NAME_CHARS: usize = 64;

/// The ids handled here rather than by the web app.
const SHOW_WINDOW_ID: &str = "show-window";
const OPEN_ID: &str = "open";
const HELP_ID: &str = "help";
const QUIT_ID: &str = "quit";

const COLUMN_PREFIX: &str = "finops-column:";

/// The place the window shows, as the web app names it.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum Section {
    #[default]
    Overview,
    Attention,
    Sessions,
    Activity,
    Finops,
    Rules,
    Protection,
    Resources,
    Storage,
    Vault,
    Settings,
}

/// The sections on Cmd-1 to Cmd-9 and Cmd-0, in order: (section, id, label, shortcut).
/// Settings is not among them; it is reached with Cmd-comma.
pub const SECTIONS: [(Section, &str, &str, &str); 10] = [
    (Section::Overview, "section:overview", "Overview", "Cmd+1"),
    (
        Section::Attention,
        "section:attention",
        "Decisions",
        "Cmd+2",
    ),
    (Section::Sessions, "section:sessions", "Workspace", "Cmd+3"),
    (Section::Activity, "section:activity", "Activity", "Cmd+4"),
    (Section::Finops, "section:finops", "FinOps", "Cmd+5"),
    (Section::Rules, "section:rules", "Rules", "Cmd+6"),
    (
        Section::Protection,
        "section:protection",
        "Protection",
        "Cmd+7",
    ),
    (Section::Resources, "section:resources", "Resources", "Cmd+8"),
    (Section::Storage, "section:storage", "Storage", "Cmd+9"),
    (Section::Vault, "section:vault", "Vault", "Cmd+0"),
];

/// One optional FinOps column, as a checkbox in View > Columns.
#[derive(Debug, Clone, PartialEq, Eq, Deserialize)]
pub struct FinopsColumn {
    pub name: String,
    pub checked: bool,
}

/// What the web app reports through `set_menu_state`.
#[derive(Debug, Clone, PartialEq, Eq, Default, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct MenuState {
    pub section: Section,
    /// A session page is open: the Session menu exists.
    pub session_open: bool,
    /// The open session is released: Stop Checking Goal… is disabled.
    pub session_released: bool,
    /// "Show Sidebar" rather than "Hide Sidebar".
    pub sidebar_hidden: bool,
    /// The Columns submenu, in order.
    pub finops_columns: Vec<FinopsColumn>,
}

impl MenuState {
    /// Rejects a state the menu cannot show: column names become menu ids and
    /// labels, so each must be non-empty, short, free of control characters
    /// and unique.
    pub fn validate(&self) -> Result<(), String> {
        if self.finops_columns.len() > MAX_COLUMNS {
            return Err(format!("at most {MAX_COLUMNS} FinOps columns"));
        }
        let mut seen = std::collections::HashSet::new();
        for c in &self.finops_columns {
            if c.name.trim().is_empty() {
                return Err("a FinOps column has no name".into());
            }
            if c.name.chars().count() > MAX_COLUMN_NAME_CHARS {
                return Err(format!(
                    "a FinOps column name is longer than {MAX_COLUMN_NAME_CHARS} characters"
                ));
            }
            if c.name.chars().any(char::is_control) {
                return Err("a FinOps column name has a control character".into());
            }
            if !seen.insert(c.name.as_str()) {
                return Err(format!("the FinOps column {:?} is listed twice", c.name));
            }
        }
        Ok(())
    }
}

/// What this build offers, decided once at start.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub struct Features {
    /// An update feed is configured (see `update::enabled`).
    pub updates: bool,
    /// Feedback has an endpoint (see `feedback::feedback_enabled`).
    pub feedback: bool,
}

/// A system item: it acts on the focused window or the app and emits nothing.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Native {
    Services,
    Hide,
    HideOthers,
    ShowAll,
    CloseWindow,
    Undo,
    Redo,
    Cut,
    Copy,
    Paste,
    SelectAll,
    FullScreen,
    Minimize,
    Zoom,
    BringAllToFront,
}

impl Native {
    pub fn label(self) -> &'static str {
        match self {
            Native::Services => "Services",
            Native::Hide => "Hide Catalyst",
            Native::HideOthers => "Hide Others",
            Native::ShowAll => "Show All",
            Native::CloseWindow => "Close Window",
            Native::Undo => "Undo",
            Native::Redo => "Redo",
            Native::Cut => "Cut",
            Native::Copy => "Copy",
            Native::Paste => "Paste",
            Native::SelectAll => "Select All",
            Native::FullScreen => "Enter Full Screen",
            Native::Minimize => "Minimize",
            Native::Zoom => "Zoom",
            Native::BringAllToFront => "Bring All to Front",
        }
    }

    /// The shortcut the system gives this item, in the same notation as the
    /// custom items, so one check covers every shortcut in the menu. The
    /// system sets these itself; only that check reads them.
    #[cfg(test)]
    pub fn shortcut(self) -> Option<&'static str> {
        match self {
            Native::Hide => Some("Cmd+H"),
            Native::HideOthers => Some("Alt+Cmd+H"),
            Native::CloseWindow => Some("Cmd+W"),
            Native::Undo => Some("Cmd+Z"),
            Native::Redo => Some("Shift+Cmd+Z"),
            Native::Cut => Some("Cmd+X"),
            Native::Copy => Some("Cmd+C"),
            Native::Paste => Some("Cmd+V"),
            Native::SelectAll => Some("Cmd+A"),
            Native::FullScreen => Some("Ctrl+Cmd+F"),
            Native::Minimize => Some("Cmd+M"),
            Native::Services | Native::ShowAll | Native::Zoom | Native::BringAllToFront => None,
        }
    }

    fn build(self, app: &AppHandle) -> tauri::Result<PredefinedMenuItem<Wry>> {
        let text = Some(self.label());
        match self {
            Native::Services => PredefinedMenuItem::services(app, text),
            Native::Hide => PredefinedMenuItem::hide(app, text),
            Native::HideOthers => PredefinedMenuItem::hide_others(app, text),
            Native::ShowAll => PredefinedMenuItem::show_all(app, text),
            Native::CloseWindow => PredefinedMenuItem::close_window(app, text),
            Native::Undo => PredefinedMenuItem::undo(app, text),
            Native::Redo => PredefinedMenuItem::redo(app, text),
            Native::Cut => PredefinedMenuItem::cut(app, text),
            Native::Copy => PredefinedMenuItem::copy(app, text),
            Native::Paste => PredefinedMenuItem::paste(app, text),
            Native::SelectAll => PredefinedMenuItem::select_all(app, text),
            Native::FullScreen => PredefinedMenuItem::fullscreen(app, text),
            Native::Minimize => PredefinedMenuItem::minimize(app, text),
            Native::Zoom => PredefinedMenuItem::maximize(app, text),
            Native::BringAllToFront => PredefinedMenuItem::bring_all_to_front(app, text),
        }
    }
}

/// One line of a menu.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Entry {
    /// A custom item; `checked` is `Some` for a checkbox item.
    Item {
        id: String,
        label: String,
        shortcut: Option<&'static str>,
        enabled: bool,
        checked: Option<bool>,
    },
    Native(Native),
    Separator,
    Submenu(SubmenuSpec),
}

/// A menu in the menu bar, or a submenu inside one.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SubmenuSpec {
    pub id: String,
    pub title: String,
    pub enabled: bool,
    pub entries: Vec<Entry>,
}

fn command(id: &str, label: &str, shortcut: Option<&'static str>) -> Entry {
    Entry::Item {
        id: id.into(),
        label: label.into(),
        shortcut,
        enabled: true,
        checked: None,
    }
}

fn command_if(id: &str, label: &str, enabled: bool) -> Entry {
    Entry::Item {
        id: id.into(),
        label: label.into(),
        shortcut: None,
        enabled,
        checked: None,
    }
}

fn checkbox(id: &str, label: &str, shortcut: Option<&'static str>, checked: bool) -> Entry {
    Entry::Item {
        id: id.into(),
        label: label.into(),
        shortcut,
        enabled: true,
        checked: Some(checked),
    }
}

fn menu(id: &str, title: &str, entries: Vec<Entry>) -> SubmenuSpec {
    SubmenuSpec {
        id: id.into(),
        title: title.into(),
        enabled: true,
        entries,
    }
}

/// The menu bar for this state. `window_open`: the main window exists, so the
/// current section is checked and the Session menu can show.
pub fn spec(state: &MenuState, features: Features, window_open: bool) -> Vec<SubmenuSpec> {
    // A section is current only while its own page shows: not on a session
    // page, and not with the window closed.
    let on = |s: Section| window_open && !state.session_open && state.section == s;

    let mut app_items = vec![
        command("about", "About Catalyst", None),
        Entry::Separator,
        command("settings", "Settings…", Some("Cmd+Comma")),
        #[cfg(windows)]
        command("uninstall", "Remove Catalyst…", None),
    ];
    if features.updates {
        app_items.push(command(
            crate::update::MENU_ID,
            crate::update::MENU_LABEL,
            None,
        ));
    }
    app_items.extend([
        Entry::Separator,
        Entry::Native(Native::Services),
        Entry::Separator,
        Entry::Native(Native::Hide),
        Entry::Native(Native::HideOthers),
        Entry::Native(Native::ShowAll),
        Entry::Separator,
        command(QUIT_ID, "Quit Catalyst", Some("Cmd+Q")),
    ]);

    let file = vec![
        command("new-rule", "New Rule…", Some("Cmd+N")),
        command("choose-repository", "Choose Project…", Some("Cmd+O")),
        command_if("recheck-rules", "Recheck All Rules", on(Section::Rules)),
        Entry::Separator,
        Entry::Native(Native::CloseWindow),
    ];

    let edit = vec![
        Entry::Native(Native::Undo),
        Entry::Native(Native::Redo),
        Entry::Separator,
        Entry::Native(Native::Cut),
        Entry::Native(Native::Copy),
        Entry::Native(Native::Paste),
        Entry::Native(Native::SelectAll),
        Entry::Separator,
        command("find", "Find…", Some("Cmd+F")),
    ];

    let sidebar = if state.sidebar_hidden {
        "Show Sidebar"
    } else {
        "Hide Sidebar"
    };
    let mut view = vec![
        command("toggle-sidebar", sidebar, Some("Ctrl+Cmd+S")),
        Entry::Separator,
    ];
    view.extend(
        SECTIONS.iter().map(|&(section, id, label, shortcut)| {
            checkbox(id, label, Some(shortcut), on(section))
        }),
    );
    let finops = on(Section::Finops);
    view.extend([
        Entry::Separator,
        command_if("finops-filters", "Filters…", finops),
    ]);
    // Columns appear only while a page publishes some; FinOps' task list has none.
    if !state.finops_columns.is_empty() {
        view.push(Entry::Submenu(SubmenuSpec {
            id: "finops-columns".into(),
            title: "Columns".into(),
            enabled: finops,
            entries: state
                .finops_columns
                .iter()
                .map(|c| {
                    checkbox(
                        &format!("{COLUMN_PREFIX}{}", c.name),
                        &c.name,
                        None,
                        c.checked,
                    )
                })
                .collect(),
        }));
    }
    view.extend([
        Entry::Separator,
        command("refresh", "Refresh", Some("Cmd+R")),
        Entry::Separator,
        Entry::Native(Native::FullScreen),
    ]);

    let window = vec![
        Entry::Native(Native::Minimize),
        Entry::Native(Native::Zoom),
        Entry::Separator,
        Entry::Native(Native::BringAllToFront),
        Entry::Separator,
        checkbox(SHOW_WINDOW_ID, "Catalyst", None, window_open),
    ];

    // The tours: Show Welcome Tour replays the onboarding from anywhere; Tour This Page
    // tours the page shown (a page with no steps of its own shows its section's
    // introduction), so it is dimmed only while there is no window to tour.
    let mut help = vec![
        command(HELP_ID, "Catalyst Help", None),
        command("tour:product", "Show Welcome Tour", None),
        command_if("tour:page", "Tour This Page", window_open),
    ];
    if features.feedback {
        help.extend([
            Entry::Separator,
            // Shown with ⇧⌘F, which works from any app too (feedback_capture).
            command("feedback", "Send Feedback…", Some("Shift+Cmd+F")),
        ]);
    }

    let mut menus = vec![
        menu("openbox", "Catalyst", app_items),
        menu("file", "File", file),
        menu("edit", "Edit", edit),
        menu("view", "View", view),
    ];
    // The app's own menu sits between View and Window while a session is open.
    if window_open && state.session_open {
        menus.push(menu(
            "session",
            "Chat",
            vec![
                command("session:edit-goal", "Edit Goal…", None),
                command("session:add-rule", "New Rule…", None),
                command("session:protect-files", "Protect Files…", None),
                Entry::Separator,
                command_if("session:release", "Stop Checking Goal…", !state.session_released),
            ],
        ));
    }
    menus.push(menu("window", "Window", window));
    menus.push(menu(HELP_SUBMENU_ID, "Help", help));
    menus
}

/// What a click on `id` does.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Action {
    /// Show and focus the main window, then emit `menu` with the id.
    Emit,
    /// Emit `updates`, and start the update check the web app's sheet follows.
    Updates,
    /// Show and focus the main window; nothing is emitted.
    ShowWindow,
    /// Open the docs site in the browser.
    Help,
    /// Pause or resume protection through the native coordinator.
    ProtectionLifecycle,
    #[cfg(windows)]
    Uninstall,
    /// Quit through the app's exit path.
    Quit,
    /// Not an item this app acts on.
    Ignore,
}

/// The web app's commands, besides the sections and the FinOps columns.
const EMIT_IDS: [&str; 16] = [
    "about",
    "settings",
    "new-rule",
    "choose-repository",
    "recheck-rules",
    "find",
    "toggle-sidebar",
    "finops-filters",
    "refresh",
    "session:edit-goal",
    "session:add-rule",
    "session:protect-files",
    "session:release",
    "feedback",
    "tour:product",
    "tour:page",
];

pub fn action_for(id: &str) -> Action {
    let section = SECTIONS.iter().any(|&(_, s, ..)| s == id);
    let column = id
        .strip_prefix(COLUMN_PREFIX)
        .is_some_and(|name| !name.is_empty());
    match id {
        _ if section || column || EMIT_IDS.contains(&id) => Action::Emit,
        crate::update::MENU_ID => Action::Updates,
        SHOW_WINDOW_ID | OPEN_ID => Action::ShowWindow,
        HELP_ID => Action::Help,
        crate::protection::MENU_ID => Action::ProtectionLifecycle,
        #[cfg(windows)]
        "uninstall" => Action::Uninstall,
        QUIT_ID => Action::Quit,
        _ => Action::Ignore,
    }
}

/// The structure of a menu bar: ids and kinds, without labels or states. Two
/// specs with the same shape differ only in what an in-place update can set.
fn shape(menus: &[SubmenuSpec]) -> Vec<String> {
    fn walk(spec: &SubmenuSpec, out: &mut Vec<String>) {
        out.push(format!("menu {}", spec.id));
        for e in &spec.entries {
            match e {
                Entry::Item {
                    id, checked: None, ..
                } => out.push(format!("item {id}")),
                Entry::Item {
                    id,
                    checked: Some(_),
                    ..
                } => out.push(format!("check {id}")),
                Entry::Native(n) => out.push(format!("native {n:?}")),
                Entry::Separator => out.push("-".into()),
                Entry::Submenu(child) => walk(child, out),
            }
        }
        out.push("end".into());
    }
    let mut out = Vec::new();
    for m in menus {
        walk(m, &mut out);
    }
    out
}

/// The handle of a built item, for in-place updates.
enum Handle {
    Item(MenuItem<Wry>),
    Check(CheckMenuItem<Wry>),
    Submenu(Submenu<Wry>),
}

struct Built {
    shape: Vec<String>,
    handles: HashMap<String, Handle>,
}

struct Inner {
    state: MenuState,
    features: Features,
    window_open: bool,
    /// The page has reported its state since the window was created, so it is
    /// listening for `menu`.
    web_ready: bool,
    /// An id clicked before the page was listening; sent once it reports.
    pending: Option<String>,
    built: Option<Built>,
}

impl Inner {
    /// The window is gone, and with it the page whose state the menu shows: a
    /// window created again starts from the default (Overview, no Session menu)
    /// until its page reports. An id held for that page stays held.
    fn window_closed(&mut self) {
        self.window_open = false;
        self.web_ready = false;
        self.state = MenuState::default();
    }
}

/// The app menu's state, managed by the app.
pub struct AppMenu {
    inner: Mutex<Inner>,
}

fn lock<T>(m: &Mutex<T>) -> MutexGuard<'_, T> {
    m.lock().unwrap_or_else(PoisonError::into_inner)
}

/// Registers the app menu's state and the one menu event handler. Call once
/// from setup, before the menu bar extra is created.
pub fn install(app: &AppHandle, features: Features) {
    app.manage(AppMenu {
        inner: Mutex::new(Inner {
            state: MenuState::default(),
            features,
            window_open: false,
            web_ready: false,
            pending: None,
            built: None,
        }),
    });
    app.on_menu_event(|app, event| on_menu_event(app, event.id().as_ref()));
    schedule_sync(app);
}

/// The web app reports what the menu should show.
#[tauri::command]
pub fn set_menu_state(
    app: AppHandle,
    window: WebviewWindow,
    state: MenuState,
) -> Result<(), String> {
    if window.label() != MAIN_WINDOW {
        return Err("only the main window sets the menu state".into());
    }
    state.validate()?;
    let menu = app
        .try_state::<AppMenu>()
        .ok_or("the app menu is not set up")?;
    let pending = {
        let mut inner = lock(&menu.inner);
        inner.state = state;
        inner.web_ready = true;
        inner.pending.take()
    };
    schedule_sync(&app);
    if let Some(id) = pending {
        emit(&app, &id);
    }
    Ok(())
}

/// The main window was shown; `created` when it was just built, so its page
/// is not listening yet.
pub fn window_shown(app: &AppHandle, created: bool) {
    if let Some(menu) = app.try_state::<AppMenu>() {
        let mut inner = lock(&menu.inner);
        inner.window_open = true;
        if created {
            inner.web_ready = false;
        }
    }
    schedule_sync(app);
}

/// The main window was closed.
pub fn window_closed(app: &AppHandle) {
    if let Some(menu) = app.try_state::<AppMenu>() {
        lock(&menu.inner).window_closed();
    }
    schedule_sync(app);
}

fn on_menu_event(app: &AppHandle, id: &str) {
    match action_for(id) {
        Action::Emit => deliver(app, id),
        Action::Updates => {
            deliver(app, id);
            crate::update::check_now(app);
        }
        Action::ShowWindow => {
            crate::protection::foreground(app);
            crate::tray::open_main_window(app);
        }
        Action::Help => {
            use tauri_plugin_opener::OpenerExt;
            if let Err(e) = app.opener().open_url(HELP_URL, None::<&str>) {
                eprintln!("openbox-desktop: could not open {HELP_URL}: {e}");
            }
        }
        Action::ProtectionLifecycle => crate::protection::menu_action(app),
        #[cfg(windows)]
        Action::Uninstall => {
            let app = app.clone();
            tauri::async_runtime::spawn(async move {
                if let Err(error) = crate::uninstaller::launch_uninstaller(app.clone()).await {
                    use tauri_plugin_dialog::DialogExt;
                    app.dialog().message(error).title("Remove Catalyst").show(|_| {});
                }
            });
        }
        Action::Quit => app.exit(0),
        Action::Ignore => {}
    }
    // A checkbox item flips itself when clicked; put every item back to the
    // reported state, which the web app then moves if the click changed it.
    schedule_sync(app);
}

/// Shows the main window and sends it the command `id`, as a menu choice does.
pub fn deliver_command(app: &AppHandle, id: &str) {
    deliver(app, id);
}

/// Shows the main window and sends it `id`, or keeps `id` until the page
/// reports its state when it is not listening yet.
pub(crate) fn show_settings(app: &AppHandle) {
    deliver(app, "settings");
}

fn deliver(app: &AppHandle, id: &str) {
    let ready = app.try_state::<AppMenu>().is_none_or(|menu| {
        let mut inner = lock(&menu.inner);
        let ready = inner.web_ready && app.get_webview_window(MAIN_WINDOW).is_some();
        if !ready {
            inner.pending = Some(id.to_owned());
        }
        ready
    });
    crate::tray::open_main_window(app);
    if ready {
        emit(app, id);
    }
}

fn emit(app: &AppHandle, id: &str) {
    if let Err(e) = app.emit_to(MAIN_WINDOW, MENU_EVENT, id) {
        eprintln!("openbox-desktop: could not send the menu command {id}: {e}");
    }
}

/// Applies the current state to the menu on the main thread, where menu calls
/// run inline; doing it there keeps the state lock from being held while
/// another thread waits on the main thread.
fn schedule_sync(app: &AppHandle) {
    let handle = app.clone();
    if let Err(e) = app.run_on_main_thread(move || sync(&handle)) {
        eprintln!("openbox-desktop: could not update the menu: {e}");
    }
}

fn sync(app: &AppHandle) {
    // Only macOS has an app menu; elsewhere a menu would be a bar on the window.
    if !cfg!(target_os = "macos") {
        return;
    }
    let Some(menu) = app.try_state::<AppMenu>() else {
        return;
    };
    let mut inner = lock(&menu.inner);
    let menus = spec(&inner.state, inner.features, inner.window_open);
    if let Err(e) = reconcile(app, &mut inner.built, &menus) {
        eprintln!("openbox-desktop: could not update the menu: {e}");
    }
}

fn reconcile(
    app: &AppHandle,
    built: &mut Option<Built>,
    menus: &[SubmenuSpec],
) -> tauri::Result<()> {
    let shape = shape(menus);
    if let Some(b) = built.as_ref().filter(|b| b.shape == shape) {
        return menus.iter().try_for_each(|m| update_submenu(&b.handles, m));
    }
    let mut handles = HashMap::new();
    let bar = Menu::new(app)?;
    for m in menus {
        bar.append(&build_submenu(app, m, &mut handles)?)?;
    }
    app.set_menu(bar)?;
    *built = Some(Built { shape, handles });
    Ok(())
}

fn build_submenu(
    app: &AppHandle,
    spec: &SubmenuSpec,
    handles: &mut HashMap<String, Handle>,
) -> tauri::Result<Submenu<Wry>> {
    let sub = Submenu::with_id(app, spec.id.as_str(), &spec.title, spec.enabled)?;
    for entry in &spec.entries {
        match entry {
            Entry::Item {
                id,
                label,
                shortcut,
                enabled,
                checked: None,
            } => {
                let item = MenuItem::with_id(app, id.as_str(), label, *enabled, *shortcut)?;
                sub.append(&item)?;
                handles.insert(id.clone(), Handle::Item(item));
            }
            Entry::Item {
                id,
                label,
                shortcut,
                enabled,
                checked: Some(checked),
            } => {
                let item =
                    CheckMenuItem::with_id(app, id.as_str(), label, *enabled, *checked, *shortcut)?;
                sub.append(&item)?;
                handles.insert(id.clone(), Handle::Check(item));
            }
            Entry::Native(n) => sub.append(&n.build(app)?)?,
            Entry::Separator => sub.append(&PredefinedMenuItem::separator(app)?)?,
            Entry::Submenu(child) => sub.append(&build_submenu(app, child, handles)?)?,
        }
    }
    handles.insert(spec.id.clone(), Handle::Submenu(sub.clone()));
    Ok(sub)
}

fn update_submenu(handles: &HashMap<String, Handle>, spec: &SubmenuSpec) -> tauri::Result<()> {
    if let Some(Handle::Submenu(sub)) = handles.get(&spec.id) {
        sub.set_text(&spec.title)?;
        sub.set_enabled(spec.enabled)?;
    }
    for entry in &spec.entries {
        match entry {
            Entry::Item {
                id,
                label,
                enabled,
                checked,
                ..
            } => match (handles.get(id), checked) {
                (Some(Handle::Item(item)), _) => {
                    item.set_text(label)?;
                    item.set_enabled(*enabled)?;
                }
                (Some(Handle::Check(item)), Some(checked)) => {
                    item.set_text(label)?;
                    item.set_enabled(*enabled)?;
                    item.set_checked(*checked)?;
                }
                _ => {}
            },
            Entry::Submenu(child) => update_submenu(handles, child)?,
            Entry::Native(_) | Entry::Separator => {}
        }
    }
    Ok(())
}

/// Quits the app from the page, as the Quit menu item does: the window's last
/// step after Catalyst has been removed.
#[tauri::command]
pub fn quit_app(app: tauri::AppHandle) {
    app.exit(0);
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::HashSet;

    fn all_features() -> [Features; 4] {
        [
            Features {
                updates: false,
                feedback: false,
            },
            Features {
                updates: true,
                feedback: false,
            },
            Features {
                updates: false,
                feedback: true,
            },
            Features {
                updates: true,
                feedback: true,
            },
        ]
    }

    fn columns(names: &[(&str, bool)]) -> Vec<FinopsColumn> {
        names
            .iter()
            .map(|(name, checked)| FinopsColumn {
                name: (*name).into(),
                checked: *checked,
            })
            .collect()
    }

    fn rich_state() -> MenuState {
        MenuState {
            section: Section::Finops,
            session_open: true,
            session_released: false,
            sidebar_hidden: false,
            finops_columns: columns(&[
                ("Commits", true),
                ("vs. Typical", true),
                ("Tokens", false),
                ("Re-reading", false),
                ("Rework", false),
            ]),
        }
    }

    /// Every state worth checking: each section, with and without a session,
    /// each feature combination, the window open or closed.
    fn every_spec() -> Vec<Vec<SubmenuSpec>> {
        let sections = [
            Section::Overview,
            Section::Attention,
            Section::Sessions,
            Section::Activity,
            Section::Finops,
            Section::Rules,
            Section::Protection,
            Section::Resources,
            Section::Storage,
            Section::Vault,
            Section::Settings,
        ];
        let mut out = Vec::new();
        for section in sections {
            for session_open in [false, true] {
                for features in all_features() {
                    for window_open in [false, true] {
                        let state = MenuState {
                            section,
                            session_open,
                            ..rich_state()
                        };
                        out.push(spec(&state, features, window_open));
                    }
                }
            }
        }
        out
    }

    fn walk<'a>(entries: &'a [Entry], out: &mut Vec<&'a Entry>) {
        for e in entries {
            out.push(e);
            if let Entry::Submenu(s) = e {
                walk(&s.entries, out);
            }
        }
    }

    fn entries(menus: &[SubmenuSpec]) -> Vec<&Entry> {
        let mut out = Vec::new();
        for m in menus {
            walk(&m.entries, &mut out);
        }
        out
    }

    fn submenu<'a>(menus: &'a [SubmenuSpec], title: &str) -> &'a SubmenuSpec {
        menus
            .iter()
            .find(|m| m.title == title)
            .unwrap_or_else(|| panic!("no {title} menu"))
    }

    fn item<'a>(menus: &'a [SubmenuSpec], id: &str) -> Option<&'a Entry> {
        entries(menus)
            .into_iter()
            .find(|e| matches!(e, Entry::Item { id: i, .. } if i == id))
    }

    fn enabled(menus: &[SubmenuSpec], id: &str) -> bool {
        match item(menus, id) {
            Some(Entry::Item { enabled, .. }) => *enabled,
            _ => panic!("no item {id}"),
        }
    }

    fn checked(menus: &[SubmenuSpec], id: &str) -> Option<bool> {
        match item(menus, id) {
            Some(Entry::Item { checked, .. }) => *checked,
            _ => panic!("no item {id}"),
        }
    }

    fn label(menus: &[SubmenuSpec], id: &str) -> String {
        match item(menus, id) {
            Some(Entry::Item { label, .. }) => label.clone(),
            _ => panic!("no item {id}"),
        }
    }

    fn titles(menus: &[SubmenuSpec]) -> Vec<&str> {
        menus.iter().map(|m| m.title.as_str()).collect()
    }

    fn open(state: &MenuState) -> Vec<SubmenuSpec> {
        spec(state, Features::default(), true)
    }

    #[test]
    fn every_custom_id_is_unique() {
        for menus in every_spec() {
            let mut seen = HashSet::new();
            for m in &menus {
                assert!(seen.insert(m.id.clone()), "menu id {} repeats", m.id);
            }
            for e in entries(&menus) {
                let id = match e {
                    Entry::Item { id, .. } => id,
                    Entry::Submenu(s) => &s.id,
                    _ => continue,
                };
                assert!(seen.insert(id.clone()), "id {id} repeats");
            }
        }
    }

    #[test]
    fn every_shortcut_is_unique() {
        for menus in every_spec() {
            let mut seen = HashSet::new();
            for e in entries(&menus) {
                let shortcut = match e {
                    Entry::Item { shortcut, .. } => *shortcut,
                    Entry::Native(n) => n.shortcut(),
                    _ => None,
                };
                if let Some(s) = shortcut {
                    assert!(seen.insert(s), "shortcut {s} repeats");
                }
            }
        }
    }

    #[test]
    fn the_sections_are_cmd_1_to_cmd_9_then_cmd_0_in_order() {
        let menus = open(&MenuState::default());
        let view = submenu(&menus, "View");
        let sections: Vec<(&str, &str, Option<&str>)> = view
            .entries
            .iter()
            .filter_map(|e| match e {
                Entry::Item {
                    id,
                    label,
                    shortcut,
                    ..
                } if id.starts_with("section:") => Some((id.as_str(), label.as_str(), *shortcut)),
                _ => None,
            })
            .collect();
        assert_eq!(
            sections,
            [
                ("section:overview", "Overview", Some("Cmd+1")),
                ("section:attention", "Decisions", Some("Cmd+2")),
                ("section:sessions", "Workspace", Some("Cmd+3")),
                ("section:activity", "Activity", Some("Cmd+4")),
                ("section:finops", "FinOps", Some("Cmd+5")),
                ("section:rules", "Rules", Some("Cmd+6")),
                ("section:protection", "Protection", Some("Cmd+7")),
                ("section:resources", "Resources", Some("Cmd+8")),
                ("section:storage", "Storage", Some("Cmd+9")),
                ("section:vault", "Vault", Some("Cmd+0")),
            ]
        );
    }

    #[test]
    fn the_current_section_is_the_one_checked() {
        for (section, id, ..) in SECTIONS {
            let menus = open(&MenuState {
                section,
                ..MenuState::default()
            });
            for (_, other, ..) in SECTIONS {
                assert_eq!(checked(&menus, other), Some(other == id), "{other} on {id}");
            }
        }
        // Settings and a session page are not sections on the View menu.
        let settings = open(&MenuState {
            section: Section::Settings,
            ..MenuState::default()
        });
        let session = open(&MenuState {
            section: Section::Sessions,
            session_open: true,
            ..MenuState::default()
        });
        let closed = spec(&MenuState::default(), Features::default(), false);
        for menus in [settings, session, closed] {
            for (_, id, ..) in SECTIONS {
                assert_eq!(checked(&menus, id), Some(false), "{id}");
            }
        }
    }

    #[test]
    fn the_menus_are_in_order_and_session_shows_only_while_a_session_is_open() {
        let mut state = MenuState::default();
        assert_eq!(
            titles(&open(&state)),
            ["Catalyst", "File", "Edit", "View", "Window", "Help"]
        );
        state.session_open = true;
        assert_eq!(
            titles(&open(&state)),
            ["Catalyst", "File", "Edit", "View", "Chat", "Window", "Help"]
        );
        assert!(
            !titles(&spec(&state, Features::default(), false)).contains(&"Chat"),
            "no Session menu without the window"
        );
    }

    #[test]
    fn the_session_menu_disables_release_once_released() {
        let mut state = MenuState {
            section: Section::Sessions,
            session_open: true,
            ..MenuState::default()
        };
        let menus = open(&state);
        let session = submenu(&menus, "Chat");
        let ids: Vec<&str> = session
            .entries
            .iter()
            .filter_map(|e| match e {
                Entry::Item { id, .. } => Some(id.as_str()),
                _ => None,
            })
            .collect();
        assert_eq!(
            ids,
            [
                "session:edit-goal",
                "session:add-rule",
                "session:protect-files",
                "session:release"
            ]
        );
        assert_eq!(label(&menus, "session:release"), "Stop Checking Goal…");
        assert!(enabled(&menus, "session:release"));
        state.session_released = true;
        let released = open(&state);
        assert!(!enabled(&released, "session:release"));
    }

    #[test]
    fn check_for_updates_and_send_feedback_follow_their_flags() {
        for features in all_features() {
            let menus = spec(&MenuState::default(), features, true);
            assert_eq!(item(&menus, "updates").is_some(), features.updates);
            assert_eq!(item(&menus, "feedback").is_some(), features.feedback);
            // A menu never ends on a separator left by an absent item.
            for m in &menus {
                assert!(
                    !matches!(m.entries.last(), Some(Entry::Separator)),
                    "{} ends on a separator",
                    m.title
                );
            }
        }
        let menus = spec(
            &MenuState::default(),
            Features {
                updates: true,
                feedback: true,
            },
            true,
        );
        assert_eq!(label(&menus, "updates"), "Check for Updates…");
        assert_eq!(label(&menus, "feedback"), "Send Feedback…");
        assert_eq!(submenu(&menus, "Help").id, HELP_SUBMENU_ID);
    }

    #[test]
    fn tour_this_page_is_enabled_while_the_window_is_open() {
        let menus = open(&MenuState::default());
        assert_eq!(label(&menus, "tour:product"), "Show Welcome Tour");
        assert_eq!(label(&menus, "tour:page"), "Tour This Page");
        // Show Welcome Tour works from anywhere; Tour This Page on every page and session.
        assert!(enabled(&menus, "tour:product"));
        assert!(enabled(&menus, "tour:page"));
        let in_session = MenuState {
            session_open: true,
            ..rich_state()
        };
        assert!(enabled(&open(&in_session), "tour:page"));
        // With the window closed there is no page to tour; Show Welcome Tour still opens it.
        let closed = spec(&MenuState::default(), Features::default(), false);
        assert!(!enabled(&closed, "tour:page"));
        assert!(enabled(&closed, "tour:product"));
        for id in ["tour:product", "tour:page"] {
            assert!(matches!(
                item(&menus, id),
                Some(Entry::Item { shortcut: None, .. })
            ));
        }
    }

    #[test]
    fn recheck_follows_rules_and_filters_and_columns_follow_finops() {
        let on = |section| {
            open(&MenuState {
                section,
                ..rich_state()
            })
        };
        let state_off = |section| {
            open(&MenuState {
                section,
                session_open: false,
                ..rich_state()
            })
        };
        let rules = state_off(Section::Rules);
        assert!(enabled(&rules, "recheck-rules"));
        assert!(!enabled(&rules, "finops-filters"));
        let finops = state_off(Section::Finops);
        assert!(!enabled(&finops, "recheck-rules"));
        assert!(enabled(&finops, "finops-filters"));
        let view = submenu(&finops, "View");
        let columns = view
            .entries
            .iter()
            .find_map(|e| match e {
                Entry::Submenu(s) if s.title == "Columns" => Some(s),
                _ => None,
            })
            .expect("a Columns submenu");
        assert!(columns.enabled);
        let shown: Vec<(&str, Option<bool>)> = columns
            .entries
            .iter()
            .filter_map(|e| match e {
                Entry::Item { id, checked, .. } => Some((id.as_str(), *checked)),
                _ => None,
            })
            .collect();
        assert_eq!(
            shown,
            [
                ("finops-column:Commits", Some(true)),
                ("finops-column:vs. Typical", Some(true)),
                ("finops-column:Tokens", Some(false)),
                ("finops-column:Re-reading", Some(false)),
                ("finops-column:Rework", Some(false)),
            ]
        );
        assert_eq!(label(&finops, "finops-column:vs. Typical"), "vs. Typical");
        // On a session page, even one reached from FinOps, neither is on.
        let session = on(Section::Finops);
        assert!(!enabled(&session, "finops-filters"));
        assert!(!enabled(&state_off(Section::Overview), "finops-filters"));
        let overview = state_off(Section::Overview);
        let columns_off = submenu(&overview, "View")
            .entries
            .iter()
            .any(|e| matches!(e, Entry::Submenu(s) if s.title == "Columns" && !s.enabled));
        assert!(columns_off, "Columns is disabled off FinOps");
    }

    #[test]
    fn the_sidebar_item_names_what_it_will_do() {
        let mut state = MenuState::default();
        assert_eq!(label(&open(&state), "toggle-sidebar"), "Hide Sidebar");
        state.sidebar_hidden = true;
        assert_eq!(label(&open(&state), "toggle-sidebar"), "Show Sidebar");
    }

    #[test]
    fn the_window_item_is_checked_while_the_window_is_open() {
        let state = MenuState::default();
        assert_eq!(
            checked(&spec(&state, Features::default(), true), SHOW_WINDOW_ID),
            Some(true)
        );
        assert_eq!(
            checked(&spec(&state, Features::default(), false), SHOW_WINDOW_ID),
            Some(false)
        );
    }

    #[test]
    fn closing_the_window_forgets_what_its_page_reported_but_keeps_a_held_id() {
        let mut inner = Inner {
            state: rich_state(),
            features: Features::default(),
            window_open: true,
            web_ready: true,
            pending: Some("settings".into()),
            built: None,
        };
        inner.window_closed();
        assert_eq!(inner.state, MenuState::default());
        assert!(!inner.window_open);
        assert!(!inner.web_ready);
        assert_eq!(inner.pending.as_deref(), Some("settings"));
        // A window created again shows Overview checked and no Session menu until its page reports.
        let menus = spec(&inner.state, inner.features, true);
        assert_eq!(checked(&menus, "section:overview"), Some(true));
        assert_eq!(checked(&menus, "section:finops"), Some(false));
        assert!(!titles(&menus).contains(&"Chat"));
    }

    #[test]
    fn the_menus_carry_their_contract_items_in_order() {
        let menus = spec(
            &rich_state(),
            Features {
                updates: true,
                feedback: true,
            },
            true,
        );
        let lines = |title: &str| -> Vec<String> {
            submenu(&menus, title)
                .entries
                .iter()
                .map(|e| match e {
                    Entry::Item {
                        label, shortcut, ..
                    } => match shortcut {
                        Some(s) => format!("{label} {s}"),
                        None => label.clone(),
                    },
                    Entry::Native(n) => n.label().to_string(),
                    Entry::Separator => "-".into(),
                    Entry::Submenu(s) => format!("{} >", s.title),
                })
                .collect()
        };
        assert_eq!(
            lines("Catalyst"),
            [
                "About Catalyst",
                "-",
                "Settings… Cmd+Comma",
                #[cfg(windows)]
                "Remove Catalyst…",
                "Check for Updates…",
                "-",
                "Services",
                "-",
                "Hide Catalyst",
                "Hide Others",
                "Show All",
                "-",
                "Quit Catalyst Cmd+Q",
            ]
        );
        assert_eq!(
            lines("File"),
            [
                "New Rule… Cmd+N",
                "Choose Project… Cmd+O",
                "Recheck All Rules",
                "-",
                "Close Window",
            ]
        );
        assert_eq!(
            lines("Edit"),
            [
                "Undo",
                "Redo",
                "-",
                "Cut",
                "Copy",
                "Paste",
                "Select All",
                "-",
                "Find… Cmd+F",
            ]
        );
        assert_eq!(
            lines("View"),
            [
                "Hide Sidebar Ctrl+Cmd+S",
                "-",
                "Overview Cmd+1",
                "Decisions Cmd+2",
                "Workspace Cmd+3",
                "Activity Cmd+4",
                "FinOps Cmd+5",
                "Rules Cmd+6",
                "Protection Cmd+7",
                "Resources Cmd+8",
                "Storage Cmd+9",
                "Vault Cmd+0",
                "-",
                "Filters…",
                "Columns >",
                "-",
                "Refresh Cmd+R",
                "-",
                "Enter Full Screen",
            ]
        );
        assert_eq!(
            lines("Chat"),
            ["Edit Goal…", "New Rule…", "Protect Files…", "-", "Stop Checking Goal…"]
        );
        assert_eq!(
            lines("Window"),
            [
                "Minimize",
                "Zoom",
                "-",
                "Bring All to Front",
                "-",
                "Catalyst"
            ]
        );
        assert_eq!(
            lines("Help"),
            [
                "Catalyst Help",
                "Show Welcome Tour",
                "Tour This Page",
                "-",
                "Send Feedback… Shift+Cmd+F"
            ]
        );
    }

    #[test]
    fn each_id_has_its_action() {
        for id in [
            "about",
            "settings",
            "new-rule",
            "choose-repository",
            "recheck-rules",
            "find",
            "toggle-sidebar",
            "section:overview",
            "section:protection",
            "finops-filters",
            "finops-column:Tokens",
            "refresh",
            "session:edit-goal",
            "session:add-rule",
            "session:protect-files",
            "session:release",
            "feedback",
            "tour:product",
            "tour:page",
        ] {
            assert_eq!(action_for(id), Action::Emit, "{id}");
        }
        assert_eq!(action_for("updates"), Action::Updates);
        assert_eq!(action_for("show-window"), Action::ShowWindow);
        assert_eq!(action_for("open"), Action::ShowWindow);
        assert_eq!(action_for("help"), Action::Help);
        assert_eq!(
            action_for(crate::protection::MENU_ID),
            Action::ProtectionLifecycle
        );
        assert_eq!(action_for("quit"), Action::Quit);
        for id in [
            "",
            "status",
            "section:",
            "section:nowhere",
            "finops-column:",
            "session",
        ] {
            assert_eq!(action_for(id), Action::Ignore, "{id:?}");
        }
    }

    #[test]
    fn every_custom_item_in_the_menu_has_an_action() {
        for menus in every_spec() {
            for e in entries(&menus) {
                if let Entry::Item { id, .. } = e {
                    assert_ne!(action_for(id), Action::Ignore, "{id}");
                }
            }
        }
    }

    #[test]
    fn only_a_structural_change_changes_the_shape() {
        let base = MenuState {
            session_open: false,
            ..rich_state()
        };
        let shape_of = |s: &MenuState| shape(&open(s));
        let relabelled = MenuState {
            section: Section::Rules,
            sidebar_hidden: true,
            session_released: true,
            finops_columns: columns(&[
                ("Commits", false),
                ("vs. Typical", false),
                ("Tokens", true),
                ("Re-reading", true),
                ("Rework", true),
            ]),
            ..base.clone()
        };
        assert_eq!(shape_of(&base), shape_of(&relabelled));
        let with_session = MenuState {
            session_open: true,
            ..base.clone()
        };
        assert_ne!(shape_of(&base), shape_of(&with_session));
        let fewer_columns = MenuState {
            finops_columns: columns(&[("Commits", true)]),
            ..base.clone()
        };
        assert_ne!(shape_of(&base), shape_of(&fewer_columns));
    }

    #[test]
    fn the_web_state_parses_from_its_contract_shape() {
        let state: MenuState = serde_json::from_value(serde_json::json!({
            "section": "finops",
            "sessionOpen": true,
            "sessionReleased": false,
            "sidebarHidden": true,
            "finopsColumns": [{"name": "Tokens", "checked": true}]
        }))
        .expect("parses");
        assert_eq!(state.section, Section::Finops);
        assert!(state.session_open && state.sidebar_hidden && !state.session_released);
        assert_eq!(state.finops_columns, columns(&[("Tokens", true)]));
        assert_eq!(state.validate(), Ok(()));
        let unknown = serde_json::from_value::<MenuState>(serde_json::json!({
            "section": "elsewhere",
            "sessionOpen": false,
            "sessionReleased": false,
            "sidebarHidden": false,
            "finopsColumns": []
        }));
        assert!(unknown.is_err(), "an unknown section is refused");
        let missing = serde_json::from_value::<MenuState>(serde_json::json!({"section": "rules"}));
        assert!(missing.is_err(), "every field is required");
    }

    #[test]
    fn column_names_that_cannot_be_menu_items_are_refused() {
        let with = |cols: Vec<FinopsColumn>| MenuState {
            finops_columns: cols,
            ..MenuState::default()
        };
        assert!(with(columns(&[(" ", true)])).validate().is_err());
        assert!(with(columns(&[("A\nB", true)])).validate().is_err());
        assert!(with(columns(&[("Tokens", true), ("Tokens", false)]))
            .validate()
            .is_err());
        let long = "x".repeat(MAX_COLUMN_NAME_CHARS + 1);
        assert!(with(columns(&[(long.as_str(), true)])).validate().is_err());
        let many: Vec<FinopsColumn> = (0..=MAX_COLUMNS)
            .map(|i| FinopsColumn {
                name: format!("c{i}"),
                checked: false,
            })
            .collect();
        assert!(with(many).validate().is_err());
        assert_eq!(with(columns(&[("Rework", false)])).validate(), Ok(()));
    }
}
