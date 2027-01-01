#![cfg_attr(windows, windows_subsystem = "windows")]

mod agents;
mod app_menu;
mod archive;
mod branding;
mod changes;
mod costs;
mod data;
mod disclosures;
mod feedback;
#[cfg(any(test, feature = "fixture-preview"))]
mod fixtures;
#[cfg(test)]
mod guest_window_tests;
mod help;
mod history;
mod identity;
mod instance;
mod machine;
mod marks;
pub mod navigation;
mod owner;
#[cfg(test)]
mod page_times;
mod pages;
mod preferences;
mod reader;
mod recovery;
mod rules;
mod runtime;
mod settings;
mod setup;
mod shell;
mod shown;
pub mod startup;
mod team_tip;
#[cfg(test)]
mod tests;
mod theme;
mod tray;
mod usage;
mod workspace;

use data::{Documents, Filters};
use navigation::{Navigation, Section};
use reader::Reader;
use recovery::guarded_read;
use rune::{App, AppSpec, Cx, El, Key, KeyEvent, TextEdit, Tx};
use std::sync::{
    Arc,
    atomic::{AtomicBool, Ordering},
};

#[derive(Default)]
struct Desktop {
    nav: Navigation,
    menu: app_menu::State,
    feedback: feedback::State,
    generation: u64,
    cancel: Arc<AtomicBool>,
    reader: Option<Reader>,
    background: reader::Background,
    /// What the page on screen asked for, and what its read still owes.
    shown: shown::Shown,
    asked: Vec<&'static str>,
    /// Its documents that are on screen before it is complete.
    arrived: std::collections::BTreeSet<&'static str>,
    changes: changes::Changes,
    /// What this app does and knows as the owner of a setup.
    owner: owner::State,
    usage: usage::State,
    #[cfg(any(test, feature = "fixture-preview"))]
    preview: Option<Arc<fixtures::Recording>>,
    tray: Option<rune::Tray>,
    docs: Documents,
    error: Option<String>,
    loading: bool,
    filters: Filters,
    search: TextEdit,
    workspace: workspace::State,
    machine: machine::State,
    rules: rules::State,
    costs: costs::State,
    task_editor: costs::task_edit::Editor,
    agents: agents::State,
    history: history::State,
    /// The page the open chat was opened from, where Back returns.
    origin: Option<pages::Origin>,
    archive: archive::State,
    settings: settings::State,
    windows: bool,
    team_suggestions: bool,
    /// Team suggestions the developer dismissed for good.
    dismissed_tips: Vec<String>,
    close_held: bool,
    setup: setup::State,
    in_setup: bool,
    status: serde_json::Value,
    /// The plan and agents the documents on screen were read under.
    plan: serde_json::Value,
    last_scan: Option<serde_json::Value>,
    scan: agents::security::State,
    #[cfg(test)]
    security_offset: Option<f32>,
    #[cfg(test)]
    activity_offset: Option<(&'static str, f32)>,
    #[cfg(test)]
    rules_offset: Option<(&'static str, f32)>,
    finding: Option<serde_json::Value>,
    technical_details: bool,
    discovery: Option<serde_json::Value>,
    dark: Option<bool>,
    preference_error: Option<String>,
    help: bool,
    help_state: help::State,
    badge: Option<u64>,
    closed: bool,
    scope: startup::Route,
    /// The Catalyst app owns this setup. Its owner’s controls stay off here.
    guest: bool,
    settings_tab: String,
}
impl Desktop {
    pub(crate) fn recorded(&self, args: &[&str]) -> Option<&serde_json::Value> {
        #[cfg(any(test, feature = "fixture-preview"))]
        if self.reader.is_none()
            && let Some(recording) = &self.preview
        {
            return recording.lookup(args);
        }
        let _ = args;
        None
    }
    fn set_dark(&mut self, dark: Option<bool>) {
        self.dark = dark;
        self.save_preferences()
    }
    fn window_closed(&mut self) {
        self.feedback.clear();
        self.task_editor.dismiss();
        self.workspace.cancel_picker();
        workspace::inspector::close(self);
        workspace::governance::cancel_cost(self);
        workspace::receipts::leave(self);
        self.closed = true;
        usage::closed(self);
        owner::connection::close(self);
        self.owner.tell(owner::Deed::WindowClosed);
        self.changes.leave();
        self.archive = Default::default();
        self.scan = Default::default();
        self.workspace.action = None;
        self.workspace.status_help = None;
        self.menu.about = false;
        self.help = false;
        self.settings.dismiss_dialog();
        history::finding::close(self);
        self.cancel.store(true, Ordering::Release);
        self.background.stop();
        runtime::flight::abandon();
        self.shown = Default::default();
        self.generation += 1;
        self.docs.clear();
        app_menu::sync(self);
    }
    fn request_close(&mut self) -> rune::CloseResponse {
        if self.settings.dirty() {
            self.close_held = true;
            rune::CloseResponse::Defer
        } else {
            rune::CloseResponse::Close
        }
    }
    fn toggle_rail(&mut self) {
        self.nav.toggle_rail();
        self.save_preferences()
    }
    fn save_preferences(&mut self) {
        if self.reader.is_some() {
            self.preference_error = preferences::Preferences {
                dark: self.dark,
                rail: self.nav.rail_chosen(),
                hide_suggestions: !self.team_suggestions,
                dismissed: self.dismissed_tips.clone(),
                pins: self.help_state.pins.clone(),
                toured: self.help_state.toured,
            }
            .save()
            .err();
        }
    }
    fn enter_setup(&mut self) {
        self.workspace.cancel_picker();
        self.setup = setup::State::default();
        self.in_setup = true;
        self.help = false;
        self.refresh();
    }
    fn exit_setup(&mut self) {
        if self.reader.is_some()
            && !matches!(self.scope, startup::Route::Ready | startup::Route::Restored)
        {
            return;
        }
        self.in_setup = false;
        self.setup = setup::State::default();
        self.refresh();
    }
    fn go(&mut self, section: Section) {
        if self.in_setup
            || (self.reader.is_some()
                && !matches!(self.scope, startup::Route::Ready | startup::Route::Restored))
        {
            return;
        }

        let before = self.nav.current();
        self.nav.set_dirty(self.settings.dirty());
        self.nav.go(section);
        if before == Section::Workspace
            && section == before
            && self.nav.pending().is_none()
            && (self.filters.session.is_some() || self.workspace.creating())
        {
            self.workspace.leave_section();
            self.filters.session = None;
            self.filters.timeline_cursor = None;
            self.filters.timeline_snapshot = None;
            self.docs.remove("timeline");
            self.docs.remove("session_detail");
            if self.loading {
                self.refresh()
            }
        }
        self.route_changed(before);
    }
    fn finish_leave(&mut self) {
        let before = self.nav.current();
        self.nav.resolve_leave(true);
        self.nav.set_dirty(false);
        self.route_changed(before);
    }
    fn route_changed(&mut self, before: Section) {
        self.help = help::tour::follows(self, before);

        if before != self.nav.current() {
            self.changes.leave();
            if before == Section::Rules {
                rules::leave(self);
            }
            history::finding::close(self);
            self.origin = None;
            self.filters = Filters {
                period: 1,
                ..Default::default()
            };
            self.search = TextEdit::new("");
            if before == Section::Workspace {
                workspace::conversation::remember(self);
            }
            self.workspace.leave_section();
            if self.nav.current() == Section::Workspace {
                workspace::conversation::restore(self);
            }
            self.history = history::State::default();
            self.machine.reset_view();
            self.costs = Default::default();
            self.agents = Default::default();
            archive::leave(self);
            self.settings.discard();
            self.settings_tab.clear();
            self.refresh();
        }
        match self.nav.take_command().as_deref() {
            Some("new-rule") => rules::new_rule(self),
            Some("choose-repository") => rules::choose_project(self),
            Some("tour:product") => help::begin_replay(self),
            _ => {}
        }
    }
}
impl Drop for Desktop {
    fn drop(&mut self) {
        self.cancel.store(true, Ordering::Release);
        self.background.stop();
    }
}

fn key(s: &mut Desktop, event: &KeyEvent, tx: &mut Tx) -> bool {
    if feedback::key(s, event, tx) {
        return true;
    }
    if s.help && help::key(s, event, tx) {
        return true;
    }
    if s.menu.about && event.key == Key::Escape {
        s.menu.about = false;
        return true;
    }
    match event.key {
        Key::Command('w') => {
            if s.request_close() == rune::CloseResponse::Close {
                tx.close_window()
            }
        }
        Key::Command('q') => tx.quit(),
        _ if s.reader.is_some()
            && !matches!(s.scope, startup::Route::Ready | startup::Route::Restored) =>
        {
            return false;
        }
        Key::Escape if s.in_setup && setup::dismiss(s) => return true,
        _ if s.in_setup => return false,
        Key::Command(c) => {
            let Some(id) = navigation::shortcut_command(
                &c.to_string(),
                true,
                event.mods.ctrl && cfg!(target_os = "macos"),
                event.mods.alt,
                event.mods.shift,
            ) else {
                return false;
            };
            app_menu::dispatch(s, id, tx);
        }
        Key::Escape if s.help => s.help = false,
        // The dialog of a narrow window closes itself before this is reached.
        Key::Escape if s.nav.current() == Section::Workspace && workspace::inspector::shown(s) => {
            workspace::inspector::dismiss(s, tx)
        }
        Key::Escape
            if s.nav.current() == Section::Workspace
                && s.workspace.creating()
                && !workspace::conversation::connected::shown(s) =>
        {
            workspace::back_from_draft(s, tx)
        }
        _ => return false,
    }
    true
}
fn view(s: &Desktop, cx: &mut Cx<Desktop>) -> El {
    let dark = s.dark.unwrap_or_else(|| cx.system_dark());
    let body = if owner::removal::shown(s) {
        owner::removal::page(s, dark, cx.window_size().0)
    } else if (s.reader.is_some() || s.owner.connected())
        && !matches!(
            s.scope,
            startup::Route::Ready | startup::Route::Restored | startup::Route::Setup
        )
    {
        recovery::view(s, dark, cx.window_size().0)
    } else {
        shell::view(s, cx.window_size(), dark).children(costs::overlays(s, dark, cx.locale()))
    };
    let tour = help::tour::view(s, cx, theme::Palette::new(dark), &theme::kit(dark));
    let body = body.children(tour);
    let mut body = app_menu::with_about(s, body, dark).children(owner::overlay(s, dark));
    if let Some(what) = s.owner.quitting {
        let p = theme::Palette::new(dark);
        let notice = pages::callout(p, false, "", what, rune::el());
        body = rune::col()
            .w_full()
            .h_full()
            .child(notice)
            .child(body.grow(1.).min_h(0.).shrink());
    }
    if s.feedback.enabled {
        // The form is beside the window, so a picture of one has no other.
        body = rune::el()
            .w_full()
            .h_full()
            .child(body)
            .children(feedback::overlay(s, dark));
    }
    body
}

fn poll(s: &mut Desktop, now: f64, tx: &mut Tx) -> bool {
    app_menu::sync(s);
    usage::poll(s);
    #[cfg(test)]
    if let Some((key, offset)) = s.rules_offset.take() {
        tx.scroll_to_instant(key, 0., offset);
        return true;
    }
    #[cfg(test)]
    if let Some((key, offset)) = s.activity_offset.take() {
        tx.scroll_to_instant(key, 0., offset);
        return true;
    }
    #[cfg(test)]
    if let Some(offset) = s.security_offset.take() {
        tx.scroll_to_instant("agents-scroll", 0., offset);
        return true;
    }
    if !s.closed && (agents::security::poll(s, now, tx) || agents::diagnostics::poll(s, now, tx)) {
        return true;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if crate::rules::poll(s, now, tx) {
        return true;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if history::finding::poll(s, now, tx) {
        return true;
    }
    if history::poll(s, tx) {
        return true;
    }
    if archive::poll(s, tx) || !s.closed && settings::poll(s, tx) {
        return true;
    }
    if feedback::poll(s, tx) {
        return true;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if !s.closed && s.in_setup && !s.owner.connected() && setup::poll(s, now, tx) {
        return true;
    }
    if !s.closed && (owner::poll(s, now, tx) || setup::live::poll(s, now, tx)) {
        return true;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if !s.closed && !s.in_setup && agents::account::poll(s, now, tx) {
        return true;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if !s.closed && workspace::conversation::poll(s, now, tx) {
        return true;
    }
    if workspace::conversation::connected::poll(s, now, tx) {
        return true;
    }
    if workspace::poll_project_picker(s, tx) || workspace::poll_attachments(s, tx) {
        return true;
    }
    if !s.closed
        && !s.in_setup
        && s.nav.current() == Section::Workspace
        && (workspace::poll_search(s, tx) || workspace::poll_timeline(s, now, tx))
    {
        return true;
    }
    if !s.closed && !s.in_setup && s.nav.current() == Section::Costs && costs::poll(s, tx) {
        return true;
    }
    help::tour::poll(s, now, tx);
    reader::poll(s, now, tx);
    false
}

// The desktop body requests antialiased text. Rune's default Mac mode dilates glyphs.
fn font_smoothing() -> rune::FontSmoothing {
    if cfg!(target_os = "macos") {
        rune::FontSmoothing::Off
    } else {
        rune::FontSmoothing::DirectWrite
    }
}

fn spec() -> AppSpec<Desktop> {
    let mut spec = AppSpec {
        poll: Some(poll),
        on_key: Some(key),
        min_size: Some((720., 480.)),
        ..AppSpec::new("Catalyst", (960., 680.), Desktop::default, view)
    };
    theme::configure_fonts(&mut spec);
    spec
}
fn main() -> Result<(), String> {
    #[cfg(feature = "fixture-preview")]
    if cfg!(feature = "fixture-preview") {
        return fixtures::run();
    }
    run_native()
}

fn run_native() -> Result<(), String> {
    let Some(_running) = instance::only() else {
        return Ok(());
    };
    let app = App::new(spec())
        .font_smoothing(font_smoothing())
        .args([])
        .standard_menus()
        .keep_running()
        .release_gpu_when_closed();
    let tray = tray::start(app.handle())?;
    let background = std::env::args_os().any(|a| a == "--background");
    // An app that starts itself again after an update opens its window, but
    // checks somebody paused stay paused.
    let deliberate = !instance::relaunched() && !background;
    let app = if background { app.windowless() } else { app };
    let window = app.handle();
    let post: reader::Post = Arc::new(move |change| window.update(move |s, _| change(s)));
    let index = Arc::new(reader::Index::default());
    let (reader, worker) = Reader::start(post.clone(), index.clone());
    let (again, lane) = reader::Background::start(post, index.clone());
    let (changes, writer) = changes::start(app.handle());
    let chats = workspace::live::Hosting::new(app.handle());
    let closer = chats.closer();
    let hosting = owner::Hosting::new(app.handle(), deliberate, closer.clone());
    let ending = hosting.closer();
    let opened = app.handle();
    let menus = app.handle();
    app.init(move || {
        let mut state = Desktop::default();
        let prefs = preferences::Preferences::load();
        state.dark = prefs.dark;
        state.help_state.pins = prefs.pins;
        state.help_state.toured = prefs.toured;
        state.windows = cfg!(windows);
        state.team_suggestions = !prefs.hide_suggestions;
        state.dismissed_tips = prefs.dismissed;
        if prefs.rail {
            state.nav.toggle_rail()
        }
        state.reader = Some(reader);
        state.background = again;
        state.changes = changes;
        workspace::live::prepare(&mut state, chats);
        owner::prepare(&mut state, hosting);
        if let Some(service) = feedback::delivery::Native::new(menus.clone()) {
            state.feedback.service = Some(Box::new(service));
        }
        state.tray = Some(tray);
        state.filters.period = 1;
        state.closed = background;
        app_menu::attach(&mut state, menus);
        if !background {
            state.refresh()
        }
        state
    })
    .on_quit_request(owner::quit_request)
    .on_close_request(|s, _| s.request_close())
    .on_close(|s, _| s.window_closed())
    .on_focus(|s, focused, _| {
        usage::focused(s, focused);
        if focused {
            setup::live::focused(s);
            workspace::conversation::connected::focused(s);
            s.in_front()
        }
    })
    .on_visibility(|s, visible, _| {
        if visible {
            s.in_front()
        }
    })
    .on_window(move |_| {
        opened.update(|s, _| {
            if s.closed {
                s.closed = false;
                s.owner.tell(owner::Deed::Opened);
                // A setup that went on without the window is shown as it is.
                if !s.in_setup || !s.owner.connected() {
                    s.refresh()
                }
            }
        })
    })
    .run();
    closer.close();
    ending.close();
    writer.finish();
    let _ = worker.join();
    let _ = lane.join();
    index.finish();
    Ok(())
}
