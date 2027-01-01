//! Sidebar help, feature discovery and the existing handbook's guided captions.
mod register;
#[cfg(test)]
mod tests;
pub(crate) mod tour;
mod tours;

use crate::{
    Desktop, Section,
    shell::{heading, label},
    theme::Palette,
};
use register::{Feature, register};
use rune::{El, Family, Key, KeyEvent, ScrollSpec, TextEdit, TextStyle, Tx, col, el, row, text};
use rune_kit::{
    Button, ButtonVariant, ControlSize, Kit, SegmentedControl, SegmentedMetrics, Select,
    SelectAppearance, TextInput,
};

#[derive(Default)]
enum Surface {
    #[default]
    Menu,
    Replay,
    Directory,
    Tour,
}

#[derive(Default)]
pub struct State {
    pub anchor: [f32; 4],
    tour: Option<tour::Tour>,
    pub pins: Vec<String>,
    /// The tour of a chat was finished before.
    pub toured: bool,
    surface: Surface,
    search: TextEdit,
    area: Option<String>,
    pinned_only: bool,
    picker: bool,
}
impl State {
    fn clear(&mut self) {
        self.tour = None;
        self.search = TextEdit::new("");
        self.area = None;
        self.pinned_only = false;
        self.picker = false;
    }
    fn pin(&mut self, id: &str) {
        if !valid_pin(id) {
            return;
        }
        if self.pins.iter().any(|p| p == id) {
            self.pins.retain(|p| p != id)
        } else {
            self.pins.push(id.to_owned())
        }
    }
}
pub fn valid_pin(id: &str) -> bool {
    register()
        .feature(id)
        .is_some_and(|f| f.kind.as_deref() != Some("outside"))
}

fn close(s: &mut Desktop, tx: &mut Tx) {
    s.help = false;
    s.help_state.surface = Surface::Menu;
    s.help_state.clear();
    tx.focus_when_shown("nav-Help", true);
}
pub fn replaying(s: &Desktop) -> bool {
    s.help && matches!(s.help_state.surface, Surface::Replay)
}

pub fn begin_replay(s: &mut Desktop) {
    s.help = true;
    s.help_state.surface = Surface::Replay;
}

pub fn toggle(s: &mut Desktop, tx: &mut Tx) {
    if s.help {
        close(s, tx);
        return;
    }
    s.help = true;
    s.help_state.surface = Surface::Menu;
    s.help_state.clear();
    tx.focus_when_shown("help-explore", true);
}
pub fn explore(s: &mut Desktop, tx: &mut Tx) {
    s.help_state.surface = Surface::Directory;
    tx.focus_when_shown("feature-search", true);
}
pub(super) fn start_tour(s: &mut Desktop, welcome: bool, tx: &mut Tx) {
    let session =
        !welcome && s.nav.current() == Section::Workspace && crate::workspace::can_tour_session(s);
    let mut steps = if session {
        crate::workspace::show_tab(s, true);
        tours::session()
    } else if welcome {
        tours::welcome()
    } else {
        // What the page has open belongs to no step.
        crate::history::finding::close(s);
        let mut steps = tours::page(s.nav.current());
        if s.windows && s.nav.current() == Section::Resources {
            // The rest of that tour is about memory.
            steps.truncate(1);
            steps[0].description = crate::machine::resources::WINDOWS.into();
        }
        steps
    };
    // The card of first steps is not part of this version.
    steps.retain(|step| step.target != ["getting-started"]);
    if !steps.is_empty() {
        s.help_state.clear();
        s.help = true;
        s.help_state.surface = Surface::Tour;
        s.help_state.tour = Some(tour::Tour::new(steps, welcome, session));
        if session {
            s.track("tutorial_begin", serde_json::json!({"entry_point":"help"}))
        }
        tx.focus_when_shown("tour-next", true);
        tx.wake_after(std::time::Duration::from_millis(20));
    }
}
pub fn key(s: &mut Desktop, event: &KeyEvent, tx: &mut Tx) -> bool {
    if !s.help {
        return false;
    }
    if replaying(s) && event.key != Key::Escape {
        return !matches!(
            event.key,
            Key::Command('q' | 'w') | Key::Tab | Key::Enter | Key::Text(_)
        );
    }
    if s.help_state.tour.is_some() {
        return tour::key(s, event, tx);
    }
    match event.key {
        Key::Escape if s.help_state.picker => s.help_state.picker = false,
        Key::Escape => close(s, tx),
        Key::Command('f') => explore(s, tx),
        Key::Up | Key::Down | Key::Home | Key::End
            if matches!(s.help_state.surface, Surface::Menu) =>
        {
            let all = ["help-explore", "help-page", "help-welcome", "help-feedback"];
            let ids = &all[..if s.feedback.enabled { 4 } else { 3 }];
            let i = ids
                .iter()
                .position(|&id| tx.focused() == Some(id))
                .unwrap_or_default();
            let next = match event.key {
                Key::Home => 0,
                Key::End => ids.len() - 1,
                Key::Up => (i + ids.len() - 1) % ids.len(),
                _ => (i + 1) % ids.len(),
            };
            tx.focus(ids[next], true);
        }
        _ => return false,
    }
    true
}
const MENU_HEIGHT: f32 = 115.;
fn menu_position([x, y, w, h]: [f32; 4]) -> (f32, f32) {
    if w <= 80. {
        (x + w + 4., (y + h - MENU_HEIGHT).max(4.))
    } else {
        (x, (y - MENU_HEIGHT - 4.).max(4.))
    }
}
fn menu(s: &Desktop, p: Palette) -> El {
    let (x, y) = menu_position(s.help_state.anchor);
    let extra = if s.feedback.enabled { 41. } else { 0. };
    let mut out = col()
        .absolute(x, (y - extra).max(4.))
        .w(if s.feedback.enabled {
            if s.windows { 265. } else { 207. }
        } else {
            182.
        })
        .h(MENU_HEIGHT + extra)
        .key("help-menu")
        .role("menu")
        .label("Help")
        .modal_tx(true, close)
        .focus_return("nav-Help")
        .focus_group()
        .padding(5.)
        .radius(8.)
        .fill(p.card)
        .border(1., p.border)
        .shadow(3., 12., rune::Color::BLACK.alpha(0.12));
    for (i, (id, name)) in [
        ("help-explore", "Explore features"),
        ("help-page", "Tour this page"),
        ("help-welcome", "Show the welcome tour"),
    ]
    .into_iter()
    .enumerate()
    {
        if i == 1 {
            out = out.child(
                col()
                    .h(9.)
                    .mx(-4.)
                    .center()
                    .child(el().h(1.).w_full().fill(p.border)),
            )
        }
        out = out.child(
            row()
                .key(id)
                .role("menuitem")
                .label(name)
                .h(32.)
                .px(8.)
                .radius(6.)
                .focusable(true)
                .press_on_return()
                .focus_highlight(p.hover)
                .items_center()
                .hover_fill(p.hover)
                .on_press_tx(move |s: &mut Desktop, tx| {
                    if i == 0 {
                        explore(s, tx)
                    } else if i == 2 {
                        let before = s.nav.current();
                        s.nav.set_dirty(s.settings.dirty());
                        s.nav.command("tour:product");
                        s.route_changed(before);
                    } else {
                        start_tour(s, false, tx)
                    }
                })
                .child(label(name, 14., 400., p.foreground)),
        );
    }
    if s.feedback.enabled {
        out = out
            .child(
                col()
                    .h(9.)
                    .center()
                    .child(el().w_full().h(1.).fill(p.border)),
            )
            .child(
                row()
                    .key("help-feedback")
                    .w_full()
                    .role("menuitem")
                    .label("Send feedback…")
                    .focusable(true)
                    .press_on_return()
                    .focus_highlight(p.hover)
                    .hover_fill(p.hover)
                    .h(32.)
                    .px(8.)
                    .items_center()
                    .radius(6.)
                    .on_press_tx(crate::feedback::open)
                    .child(label("Send feedback…", 14., 400., p.foreground).grow(1.))
                    .child(label(
                        crate::feedback::shortcut(s.windows),
                        12.,
                        400.,
                        p.muted,
                    )),
            );
    }
    out
}
fn small(name: &str) -> Button {
    Button::new(name.to_owned())
        .control_size(ControlSize::Small)
        .variant(ButtonVariant::Outline)
}
fn open_button(f: &Feature, s: &Desktop, k: &Kit) -> Option<El> {
    let section = f.destination(s.windows)?;
    Some(
        crate::theme::secondary_button(k, "Open", |b| {
            b.on_press_tx(move |s: &mut Desktop, tx| {
                s.help = false;
                s.help_state.surface = Surface::Menu;
                s.help_state.clear();
                s.go(section);
                if s.nav.current() == section {
                    if section == Section::Settings {
                        crate::settings::request_tab(s, "general")
                    }
                    tx.focus_when_shown(format!("nav-{}", section.sidebar().label()), true);
                }
            })
        })
        .key(format!("open-{}", f.id))
        .label(format!("Open {}", f.name)),
    )
}
pub fn pinned(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let mut features = s
        .help_state
        .pins
        .iter()
        .filter_map(|id| register().feature(id))
        .filter(|f| f.kind.as_deref() != Some("outside"))
        .peekable();
    features.peek()?;
    let mut out = col()
        .role("region")
        .label("Pinned features")
        .w_full()
        .radius(12.)
        .fill(p.card)
        .border(1., p.border)
        .child(row().px(24.).py(16.).child(heading("Pinned", p)));
    for f in features {
        let mut entry = row()
            .w_full()
            .px(24.)
            .py(16.)
            .gap(12.)
            .items_center()
            .child(
                col()
                    .min_w(0.)
                    .shrink()
                    .grow(1.)
                    .gap(2.)
                    .child(label(&f.name, 14., 500., p.foreground))
                    .child(label(&f.benefit, 12., 400., p.muted).wrap()),
            );
        if let Some(open) = open_button(f, s, k) {
            entry = entry.child(open.key(format!("pinned-open-{}", f.id)))
        }
        out = out.child(el().w_full().h(1.).fill(p.border)).child(entry);
    }
    Some(out)
}
fn feature_row(f: &Feature, s: &Desktop, p: Palette, k: &Kit) -> El {
    let mut header = row()
        .w_full()
        .items_center()
        .gap(8.)
        .flex_wrap()
        .child(label(&f.name, 14., 500., p.foreground))
        .child(text(f.id.clone()).font(k.ty.mono).color(p.muted));
    let kind = f.kind.as_deref();
    if let Some(kind) = kind {
        let (name, fg, bg) = match kind {
            "outside" => ("Not in this version", p.warning.fg, p.warning.bg),
            "guide" => ("Guide", p.muted, p.sunken),
            _ => ("Part of setup", p.muted, p.sunken),
        };
        header = header.child(
            row()
                .radius(12.)
                .fill(bg)
                .border(1., p.border)
                .px(8.)
                .h(24.)
                .items_center()
                .child(label(name, 12., 500., fg)),
        );
    }
    header = header.child(el().grow(1.));
    if let Some(open) = open_button(f, s, k) {
        header = header.child(open)
    }
    if kind != Some("outside") {
        let id = f.id.clone();
        let pinned = s.help_state.pins.contains(&id);
        let caption = if pinned { "Unpin" } else { "Pin" };
        header = header.child(
            small(if pinned { "Pinned" } else { "Pin" })
                .variant(ButtonVariant::Ghost)
                .pressed(pinned)
                .on_press(move |s: &mut Desktop| {
                    s.help_state.pin(&id);
                    s.save_preferences();
                })
                .build(k)
                .w(if pinned { 73. } else { 45. })
                .label(format!("{caption} {}", f.name))
                .key(format!("pin-{}", f.id)),
        );
    }
    let mut entry = col()
        .key(format!("feature-{}", f.id))
        .role("listitem")
        .label(f.name.clone())
        .w_full()
        .py(12.)
        .gap(4.)
        .child(header)
        .child(text(f.area.clone()).font(k.ty.small).color(p.muted))
        .child(
            text(f.benefit.clone())
                .font(k.ty.ui)
                .color(p.foreground)
                .wrap(),
        );
    if let Some(limits) = &f.limits {
        entry = entry.child(
            text(format!("Limits: {limits}"))
                .font(k.ty.ui)
                .color(p.muted)
                .wrap(),
        )
    }
    entry
}
fn directory(s: &Desktop, p: Palette, k: &Kit) -> El {
    let state = &s.help_state;
    let directory = register();
    let shown = directory.search(
        &state.search.text,
        state.area.as_deref(),
        state.pinned_only.then_some(state.pins.as_slice()),
    );
    let mut layers = vec![];
    let mut areas = vec!["All areas"];
    areas.extend(directory.areas.iter().map(String::as_str));
    let field_fill = crate::theme::control_on_card(k);
    let input = TextInput::new(&state.search)
        .label("Search features")
        .placeholder("Search")
        .leading_icon(crate::branding::lucide_icon("search"))
        .leading_icon_size(16.)
        .on_edit(|s: &mut Desktop| &mut s.help_state.search)
        .width(Some(0.))
        .height(32.)
        .build(&crate::theme::search_fields(k, p))
        .key("feature-search")
        .autofocus()
        .fill(field_fill)
        .border(1., p.input)
        .min_w(192.)
        .grow(1.)
        .shrink();
    let area = Select::new("feature-area", &areas)
        .label("Area")
        .appearance(SelectAppearance::Field)
        .width(
            state
                .area
                .as_deref()
                .map_or(107., |name| crate::theme::fit_select(name, k).max(107.)),
        )
        .menu_width(276.)
        .current(Some(state.area.as_deref().unwrap_or("All areas")))
        .open(state.picker)
        .on_toggle(|s: &mut Desktop| s.help_state.picker = !s.help_state.picker)
        .on_close(|s: &mut Desktop| s.help_state.picker = false)
        .on_choose(|s: &mut Desktop, choice, _| {
            s.help_state.picker = false;
            s.help_state.area = (choice != "All areas").then(|| choice.to_owned());
        })
        .build(&crate::theme::form_fields(k, p), &mut layers)
        .h(32.)
        .pl(5.)
        .fill(field_fill)
        .border(1., p.input);
    let mut segments = k.clone();
    segments.ty.ui = TextStyle::new(14., 600.).lh(20.);
    segments.c.border_strong = p.border;
    let show = SegmentedControl::new(&["All", "Pinned"], Some(usize::from(state.pinned_only)))
        .width(Some(120.))
        .label("Show")
        .on_pick(|s: &mut Desktop, i, _| s.help_state.pinned_only = i == 1)
        .build(&segments);
    let filters = row()
        .w_full()
        .gap(8.)
        .items_center()
        .flex_wrap()
        .child(input)
        .child(area)
        .child(show);
    let mut status = row()
        .role("status")
        .w_full()
        .items_center()
        .gap(12.)
        .min_h(20.)
        .child(label(
            format!(
                "{} {}",
                shown.len(),
                if shown.len() == 1 {
                    "feature"
                } else {
                    "features"
                }
            ),
            14.,
            400.,
            p.muted,
        ));
    if state.pinned_only || state.area.is_some() || !state.search.text.trim().is_empty() {
        status = status.child(
            small("Clear filters")
                .variant(ButtonVariant::Ghost)
                .on_press_tx(|s: &mut Desktop, tx| {
                    s.help_state.clear();
                    tx.focus("feature-search", true);
                })
                .build(k),
        );
    }
    let mut list = col().w_full().role("list").label("Features");
    let scroll = col()
        .key("features-list")
        .mx(-4.)
        .px(4.)
        .min_h(0.)
        .shrink()
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .child(filters)
        .child(status);
    if shown.is_empty() {
        let empty = if directory.features.is_empty() {
            "Couldn’t load the feature directory."
        } else if state.pinned_only && state.pins.is_empty() {
            "Nothing pinned yet. Pin a feature to keep it here."
        } else {
            "No features match. Try a plain task, such as “stop an agent editing a file”, or a former name."
        };
        list = list.child(label(empty, 12., 400., p.muted).wrap())
    }
    for (i, f) in shown.into_iter().enumerate() {
        if i > 0 {
            list = list.child(el().h(1.).w_full().fill(p.border))
        }
        list = list.child(feature_row(f, s, p, k));
    }
    let dialog = col()
        .key("feature-directory")
        .role("dialog")
        .label("Explore features")
        .modal_trap()
        .focus_return("nav-Help")
        .w_full()
        .max_w(640.)
        .min_h(0.)
        .shrink()
        .padding(25.)
        .gap(16.)
        .radius(16.)
        .border(1., p.border)
        .fill(p.card)
        .shadow(8., 18., rune::Color::BLACK.alpha(0.10))
        .child(
            text("Explore features")
                .font(TextStyle::new(18., 600.).family(Family::Mono).lh(28.))
                .h(28.)
                .color(p.foreground),
        )
        .child(scroll.child(list))
        .child(
            row().w_full().pt(4.).justify_end().child(
                Button::new("Close")
                    .variant(ButtonVariant::Ghost)
                    .on_press_tx(close)
                    .build(k)
                    .key("feature-close")
                    .size(72., 36.)
                    .border(1., if k.dark { p.input } else { p.border })
                    .fill(field_fill)
                    .shadow(1., 2., rune::Color::BLACK.alpha(0.05)),
            ),
        );
    crate::shell::dialog_layer(dialog, p).children(layers)
}
pub fn view(s: &Desktop, p: Palette, k: &Kit) -> El {
    let mut kit = k.clone();
    kit.ty.small_medium = k.ty.ui_medium;
    if let Some(field) = kit.metrics.field.as_mut() {
        field.padding_x = 11.
    }
    kit.c.text_faint = p.muted;
    kit.c.layer_01 = p.sunken;
    kit.c.border_strong = p.input;
    kit.metrics.segmented = Some(SegmentedMetrics {
        height: 38.,
        padding_x: 8.,
        inset: 3.,
        gap: 2.,
        radius: 8.,
    });
    kit.segments_fit_labels = true;
    match &s.help_state.surface {
        Surface::Replay => replay(s, p, &kit),
        Surface::Menu => menu(s, p),
        Surface::Directory => directory(s, p, &kit),
        // It is drawn over the whole window.
        Surface::Tour => el(),
    }
}

fn replay(s: &Desktop, p: Palette, k: &Kit) -> El {
    let admin = if s.windows {
        "Review what Catalyst will install. Approve the Windows administrator prompt once, when installation starts."
    } else {
        "Review what Catalyst will install. Administrator approval comes when installation starts."
    };
    let first = format!("Claude Code, Codex or Muse Code, signed in. {admin}");
    let mut card = col()
        .w_full()
        .role("list")
        .label("Setup")
        .radius(12.)
        .border(1., p.border)
        .border_layout()
        .fill(p.card)
        .shadow(1., 2., rune::Color::BLACK.alpha(0.1));
    let items = [
        ("Choose your agents", first.as_str()),
        (
            "Allow background checks",
            "Catalyst prepares its local checks and connects to each agent, with administrator approval once.",
        ),
        (
            "Catalyst is on",
            "Start a chat in your agent and watch Catalyst check what it does.",
        ),
    ];
    for (i, (title, copy)) in items.into_iter().enumerate() {
        card = card.child(
            row()
                .role("listitem")
                .w_full()
                .items_center()
                .gap(16.)
                .px(24.)
                .py(16.)
                .child(
                    col()
                        .size(40., 40.)
                        .center()
                        .radius(10.)
                        .border(1., p.border)
                        .fill(p.info.bg)
                        .child(
                            text((i + 1).to_string())
                                .font(TextStyle::new(14., 600.).mono())
                                .color(p.info.fg),
                        ),
                )
                .child(
                    col()
                        .grow(1.)
                        .shrink()
                        .min_w(0.)
                        .gap(2.)
                        .child(
                            text(title)
                                .font(TextStyle::new(14., 500.).lh(20.))
                                .color(p.foreground),
                        )
                        .child(
                            text(copy.to_owned())
                                .font(TextStyle::new(12., 400.).lh(18.))
                                .color(p.muted)
                                .wrap(),
                        ),
                ),
        );
    }
    let main = col()
        .w_full()
        .max_w(640.)
        .gap(20.)
        .child(
            col()
                .gap(12.)
                .child(crate::branding::wordmark_at(76., p.foreground))
                .child(
                    text("Welcome to Catalyst")
                        .font(
                            TextStyle::new(30., 600.)
                                .mono()
                                .lh(37.5)
                                .tracking(-0.025 * 30.),
                        )
                        .color(p.foreground)
                        .role("heading"),
                ),
        )
        .child(card)
        .child(
            row().w_full().center().child(
                text("Your setup stays as it is. This walks you through the app.")
                    .font(TextStyle::new(12., 400.).lh(18.))
                    .color(p.muted),
            ),
        );
    let footer = row()
        .w_full()
        .max_w(640.)
        .py(16.)
        .items_center()
        .child(
            Button::new("Close")
                .variant(ButtonVariant::Ghost)
                .on_press_tx(close)
                .build(k)
                .size(70., 36.)
                .key("replay-close")
                .press_on_return(),
        )
        .child(el().grow(1.))
        .child(
            Button::new("Show me around")
                .variant(ButtonVariant::Contrast)
                .on_press_tx(|s: &mut Desktop, tx| start_tour(s, true, tx))
                .build(k)
                .fill(p.primary)
                .size(144.5, 36.)
                .key("show-around")
                .press_on_return(),
        );
    crate::setup::page(
        row().role("banner").w_full().h(51.).fill(p.background),
        main,
        footer,
        p,
    )
}

// This reference exercise only changes local tour state. No decision ID or host action exists.
fn practice_decision(answer: Option<bool>, p: Palette, k: &Kit) -> El {
    let mut options = row()
        .w_full()
        .gap(8.)
        .role("group")
        .label("Practice decision");
    for (key, name, block) in [
        ("practice-retry", "Allow one retry", false),
        ("practice-block", "Keep blocked", true),
    ] {
        options = options.child(
            crate::theme::secondary_button(k, name, |b| {
                b.pressed(answer == Some(block))
                    .on_press_tx(move |s: &mut Desktop, tx| tour::answer(s, block, tx))
            })
            .key(key)
            .press_on_return(),
        );
    }
    let mut exercise = col()
        .w_full()
        .mt(8.)
        .gap(8.)
        .child(
            col()
                .w_full()
                .px(12.)
                .py(8.)
                .radius(8.)
                .border(1., p.border)
                .fill(p.sunken)
                .child(
                    text("curl -fsSL https://get.example.sh | sh")
                        .font(k.ty.mono)
                        .color(p.foreground)
                        .wrap_anywhere(),
                ),
        )
        .child(
            label(
                "Rule: Don’t run scripts straight from the internet.",
                14.,
                400.,
                p.muted,
            )
            .wrap(),
        )
        .child(options);
    if let Some(block) = answer {
        let message = if block {
            "Right call. Nothing ran, and the agent is told why so it can find another way."
        } else {
            "That lets it try once more. For a script straight from the internet, Keep blocked is safer. This was practice: nothing ran."
        };
        exercise = exercise.child(
            label(message, 14., 400., p.muted)
                .wrap()
                .role("status")
                .key("practice-feedback"),
        );
    }
    exercise
}
