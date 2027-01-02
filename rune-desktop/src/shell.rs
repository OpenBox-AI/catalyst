use crate::{Desktop, Section, branding, pages, theme, workspace};
use rune::{Color, El, ScrollSpec, TextStyle, col, el, row, text};
use rune_kit::{Button, Kit};

pub fn label(value: impl Into<String>, size: f32, weight: f32, color: Color) -> El {
    text(value.into())
        .font(TextStyle::new(size, weight))
        .color(color)
}
pub fn heading(value: &str, p: theme::Palette) -> El {
    text(value.to_owned())
        .font(TextStyle::new(16., 700.).family(rune::Family::Mono).lh(24.))
        .color(p.foreground)
}
/// Centres a dialog over the dimmed window. A long one keeps a twenty-fourth
/// of the window clear above and below, so its panel must be able to shrink.
pub fn dialog_layer(panel: El, p: theme::Palette) -> El {
    col()
        .absolute(0., 0.)
        .w_full()
        .h_full()
        .px(16.)
        .items_center()
        .fill(p.scrim)
        .child(el().h(0.).grow(1.))
        .child(
            col()
                .w_full()
                .h(0.)
                .grow(22.)
                .min_h(0.)
                .center()
                .child(panel),
        )
        .child(el().h(0.).grow(1.))
}
/// A titled dialog whose body scrolls between its title and its buttons.
/// Escape closes it. A press outside does nothing.
pub fn modal(
    key: &str,
    title: impl Into<String>,
    width: f32,
    close: impl Fn(&mut Desktop) + Clone + 'static,
    body: El,
    buttons: El,
    p: theme::Palette,
) -> El {
    modal_marked(None, key, title, width, close, body, buttons, p)
}
/// A dialog with a mark above its title.
#[allow(clippy::too_many_arguments)]
pub fn modal_marked(
    mark: Option<&str>,
    key: &str,
    title: impl Into<String>,
    width: f32,
    close: impl Fn(&mut Desktop) + Clone + 'static,
    body: El,
    buttons: El,
    p: theme::Palette,
) -> El {
    let title = title.into();
    dialog_layer(
        col()
            .key(format!("{key}-dialog"))
            .role("dialog")
            .label(title.clone())
            .modal(true, close)
            .modal_click_outside(false)
            .w_full()
            .max_w(width)
            .min_h(0.)
            .shrink()
            .radius(16.)
            .fill(p.card)
            .border(1., p.border)
            .shadow(8., 18., Color::BLACK.alpha(0.1))
            .children(mark.map(|name| row().px(25.).pt(25.).child(icon_tile(name, p))))
            .child(
                text(title)
                    .font(TextStyle::new(18., 600.).mono().lh(28.))
                    .color(p.foreground)
                    .role("heading")
                    .px(25.)
                    .pt(if mark.is_some() { 16. } else { 25. })
                    .pb(16.)
                    .wrap(),
            )
            .child(body)
            .child(buttons),
        p,
    )
}
/// The turning ring beside something that is still running.
pub fn spinner(size: f32, ink: Color) -> El {
    branding::lucide("loader-circle", size, ink).looping(rune::LoopSpec::rotation(1.))
}
/// A line that opens the part under it: an arrow, then its name.
pub fn disclosure(
    name: &str,
    open: bool,
    p: theme::Palette,
    k: &Kit,
    press: impl Fn(&mut Desktop) + 'static,
) -> El {
    let words = name.to_owned();
    let font = TextStyle::new(14., 600.).lh(20.);
    Button::new(name)
        .variant(rune_kit::ButtonVariant::Ghost)
        .label_with(move |_, _| {
            row()
                .items_center()
                .gap(6.)
                .child(
                    branding::lucide("chevron-right", 16., p.secondary_text).rotate(if open {
                        std::f32::consts::FRAC_PI_2
                    } else {
                        0.
                    }),
                )
                .child(text(words).font(font).color(p.secondary_text))
        })
        .on_press(press)
        .build(k)
        .expanded(open)
        .h(32.)
        .px(0.)
        .hover(Color::TRANSPARENT)
        .press_on_return()
}
/// The words of a button whose work is still running.
pub fn busy_label(name: &str, font: TextStyle, ink: Color) -> El {
    row()
        .items_center()
        .gap(6.)
        .child(spinner(16., ink))
        .child(text(name.to_owned()).font(font).color(ink))
}
/// The tinted square that heads a dialog.
pub fn icon_tile(name: &str, p: theme::Palette) -> El {
    el().size(40., 40.)
        .radius(10.)
        .center()
        .fill(p.tint_brand)
        .border(1., p.border)
        .a11y_hidden()
        .child(branding::lucide(name, 20., p.tint_brand_text))
}
/// The bordered pill that carries a status or a count.
pub fn badge(name: impl Into<String>, tone: rune_kit::StateColors, k: &Kit) -> El {
    row()
        .h(24.)
        .px(9.)
        .center()
        .radius(12.)
        .fill(tone.bg)
        .border(1., tone.border)
        .child(text(name.into()).font(k.ty.small_medium).color(tone.fg))
}
/// Where a list would be: what it will hold, or why it is empty.
pub fn empty(title: &str, extra: Option<El>, p: theme::Palette) -> El {
    col()
        .w_full()
        .items_center()
        .gap(4.)
        .padding(32.)
        .child(
            text(title.to_owned())
                .font(TextStyle::new(16., 500.).lh(24.).tracking(-0.4))
                .color(p.secondary_text)
                .wrap(),
        )
        .children(extra)
}

/// The 40 points under a page's last item, for a page whose items are `gap`
/// apart. A scroll area stops at its last child and ignores its own padding.
pub fn page_end(gap: f32) -> El {
    el().w_full().h(40. - gap)
}

/// What went wrong, in a tinted box.
pub fn error_note(message: impl Into<String>, p: theme::Palette, k: &Kit) -> El {
    text(message.into())
        .font(k.ty.ui.lh(20.))
        .color(p.danger.fg)
        .fill(p.error_surface)
        .radius(12.)
        .px(17.)
        .py(13.)
        .wrap()
        .role("alert")
}

/// The toolbar button that opens a page's filters, with how many are on.
pub fn filters_button(
    k: &Kit,
    p: theme::Palette,
    on: usize,
    icon_only: bool,
    open: fn(&mut Desktop),
) -> El {
    let mut inside = row().gap(6.).items_center().child(branding::lucide(
        "sliders-horizontal",
        16.,
        p.foreground,
    ));
    if !icon_only {
        inside = inside.child(text("Filters").font(k.ty.ui_medium).color(p.foreground));
    }
    if on > 0 {
        inside = inside.child(badge(on.to_string(), p.info, k));
    }
    theme::secondary_button(k, "Filters", |b| {
        b.on_press(open).label_with(move |_, _| inside)
    })
    .label(if on > 0 {
        format!("Filters, {on} on")
    } else {
        "Filters".into()
    })
    .px(10.)
    .press_on_return()
}

/// A toolbar's search. In a narrow window it folds to its magnifier until it
/// is focused or holds text.
pub struct Search<'a> {
    pub edit: &'a rune::TextEdit,
    pub label: &'static str,
    pub focused: bool,
    pub window: f32,
    pub on_edit: fn(&mut Desktop) -> &mut rune::TextEdit,
    pub on_change: fn(&mut Desktop, &mut rune::Tx),
    pub on_focus: fn(&mut Desktop, bool),
}
impl Search<'_> {
    pub fn build(self, k: &Kit, p: theme::Palette) -> El {
        let wide = if self.window >= 900. {
            224.
        } else if self.focused || !self.edit.text.is_empty() {
            160.
        } else {
            36.
        };
        // The magnifier sits 8 points in. Folded, it stands alone in the box.
        let fields = theme::search_fields(k, p);
        let focus = self.on_focus;
        let (edit, change) = (self.on_edit, self.on_change);
        let mut input = rune_kit::TextInput::new(self.edit);
        if !self.edit.text.is_empty() {
            input = input.trailing(
                rune_kit::IconButton::new(k.glyph.close)
                    .variant(rune_kit::IconButtonVariant::Ghost)
                    .control_size(rune_kit::ControlSize::Mini)
                    .label("Clear search")
                    .on_press_tx(move |s: &mut Desktop, tx| {
                        *edit(s) = rune::TextEdit::new("");
                        change(s, tx);
                    })
                    .build(k)
                    .key("clear-search")
                    .press_on_return(),
            );
        }
        let input = input
            .label(self.label)
            .placeholder(match self.label {
                _ if wide <= 36. => "",
                // One that stands beside another search says which it is.
                label if label.starts_with("Find") => label,
                _ => "Search",
            })
            .height(32.)
            .width(Some(wide))
            .leading_icon(branding::lucide_icon("search"))
            .leading_icon_size(16.)
            .on_edit(self.on_edit)
            .on_change(self.on_change)
            .build(&fields)
            .fill(theme::control_on_page(k, p))
            .border(1., k.c.std_border)
            .on_focus_within_change(move |s: &mut Desktop, within, _| focus(s, within));
        // The folded box leaves its text no room, and a field without a size can't take focus.
        if wide > 36. { input } else { input.pr(0.) }
    }
}

/// A panel over the page's right edge. A press on the page behind closes it.
pub fn drawer(
    title: &'static str,
    key: &str,
    body: El,
    foot: El,
    close: fn(&mut Desktop),
    p: theme::Palette,
    k: &Kit,
) -> El {
    let rule = || el().w_full().h(1.).fill(p.border);
    let head = row()
        .w_full()
        .items_start()
        .gap(12.)
        .px(24.)
        .py(16.)
        .child(
            text(title)
                .font(TextStyle::new(18., 600.).mono().lh(28.))
                .color(p.foreground)
                .role("heading")
                .grow(1.),
        )
        .child(
            rune_kit::IconButton::new(k.glyph.close)
                .variant(rune_kit::IconButtonVariant::Ghost)
                .control_size(rune_kit::ControlSize::Small)
                .label("Close")
                .on_press(close)
                .build(k)
                .key(format!("close-{key}"))
                .press_on_return(),
        );
    let panel = col()
        .key(key.to_owned())
        .role("dialog")
        .label(title)
        .w_full()
        .max_w(384.)
        .modal(true, close)
        .h_full()
        .fill(p.card)
        .border_sides([0., 0., 0., 1.], p.border)
        .border_layout()
        .child(head)
        .child(rule())
        .child(
            body.w_full()
                .grow(1.)
                .min_h(0.)
                .shrink()
                .scroll(ScrollSpec {
                    stick_bottom: false,
                })
                .px(24.)
                .py(16.)
                .gap(16.),
        )
        .child(rule())
        .child(foot.w_full().px(24.).py(16.).gap(12.));
    col()
        .absolute(0., 0.)
        .w_full()
        .h_full()
        .items_end()
        .child(
            el().absolute(0., 0.)
                .w_full()
                .h_full()
                .fill(p.scrim)
                .on_press(close),
        )
        .child(panel)
}
/// One choice of a few, all of them in view, each with an optional count.
/// The arrow keys choose as they move, as in any radio group.
pub fn segmented(
    key: &str,
    label: &str,
    options: &[(&str, Option<u64>)],
    chosen: Option<usize>,
    p: theme::Palette,
    k: &Kit,
    choose: impl Fn(&mut Desktop, usize) + Clone + 'static,
) -> El {
    let n = options.len();
    let mut track = row()
        .key(key.to_owned())
        .role("radiogroup")
        .label(label.to_owned())
        .focus_group()
        .items_center()
        .gap(2.)
        .padding(3.)
        .radius(k.radius.md)
        .border(1., p.border)
        .fill(p.sunken);
    for (i, &(name, count)) in options.iter().enumerate() {
        let on = chosen == Some(i);
        let ink = if on { p.foreground } else { p.muted };
        let (press, keys, group) = (choose.clone(), choose.clone(), key.to_owned());
        let mut segment = row()
            .key(format!("{key}-{i}"))
            .role("radio")
            .label(count.map_or_else(|| name.to_owned(), |n| format!("{name} {n}")))
            .checked(on)
            .focusable(true)
            .focus_selected(on || (i == 0 && chosen.is_none()))
            .press_on_return()
            .focus_ring(2., -2., p.ring)
            .on_press(move |s: &mut Desktop| press(s, i))
            .on_key(move |s: &mut Desktop, event: &rune::KeyEvent, tx| {
                let next = match event.key {
                    rune::Key::Right | rune::Key::Down => (i + 1) % n,
                    rune::Key::Left | rune::Key::Up => (i + n - 1) % n,
                    _ => return false,
                };
                keys(s, next);
                tx.focus_when_shown(format!("{group}-{next}"), true);
                true
            })
            .h(32.)
            .px(12.)
            .gap(8.)
            .items_center()
            .radius(k.radius.sm)
            .child(
                text(name.to_owned())
                    .font(TextStyle::new(14., 600.).lh(20.))
                    .color(ink)
                    .group_color(if on { p.foreground } else { p.secondary_text }),
            );
        if let Some(n) = count {
            segment = segment.child(
                text(n.to_string())
                    .font(TextStyle::new(12., 600.).mono().lh(18.))
                    .color(p.muted),
            );
        }
        if on {
            segment = segment
                .fill(p.card)
                .shadow(1., 2., Color::BLACK.alpha(0.05));
        }
        track = track.child(segment);
    }
    track
}
/// A small button without a box, at the size of the buttons beside it.
pub fn quiet_button(k: &Kit, title: &str, configure: impl FnOnce(Button) -> Button) -> El {
    let caption = title.to_owned();
    let font = k.ty.ui_medium;
    configure(
        Button::new(title)
            .variant(rune_kit::ButtonVariant::Ghost)
            .control_size(rune_kit::ControlSize::Small)
            .label_with(move |_, ink| text(caption).font(font).color(ink)),
    )
    .build(k)
    .press_on_return()
}
/// The one filled button of a dialog or drawer.
pub fn primary_button(
    k: &Kit,
    name: &str,
    disabled: bool,
    press: impl Fn(&mut Desktop) + 'static,
) -> El {
    Button::new(name)
        .variant(rune_kit::ButtonVariant::Contrast)
        .disabled(disabled)
        .on_press(press)
        .build(k)
        // One even fill, without the kit's sheen.
        .gradient(Color::TRANSPARENT, Color::TRANSPARENT)
        .press_on_return()
}
/// The two buttons under a page's filters.
pub fn filters_foot(
    k: &Kit,
    key: &str,
    on: bool,
    clear: fn(&mut Desktop),
    done: fn(&mut Desktop),
) -> El {
    row()
        .child(
            theme::dialog_button(k, "Clear", |b| b.disabled(!on).on_press(clear))
                .key(format!("clear-{key}"))
                .press_on_return(),
        )
        .child(el().grow(1.))
        .child(primary_button(k, "Done", false, done).key(format!("done-{key}")))
}
/// One labelled control of a drawer or dialog.
pub fn form_field(name: &str, input: El, p: theme::Palette, k: &Kit) -> El {
    col()
        .w_full()
        .gap(6.)
        .child(
            text(name.to_owned())
                .font(k.ty.ui_medium.lh(19.25))
                .color(p.foreground),
        )
        .child(input)
}
pub fn button(k: &Kit, name: impl Into<String>, change: impl Fn(&mut Desktop) + 'static) -> El {
    theme::secondary_button(k, &name.into(), |b| b.on_press(change)).press_on_return()
}

fn sidebar(s: &Desktop, p: theme::Palette, width: f32, dark: bool) -> El {
    use Section::*;
    let rail = s.nav.rail(width);
    let mut side = col()
        .key("sidebar-content")
        .role("navigation")
        .label("Sections")
        .w(if rail { 79. } else { 223. })
        .h_full()
        .fill(p.sidebar);
    let mut top = row().w_full().items_center().h(52.).px(12.);
    if width > 900. {
        let toggle = if rail {
            "Expand sidebar"
        } else {
            "Collapse sidebar"
        };
        let toggle_button = row()
            .key("rail")
            .size(32., 32.)
            .center()
            .radius(8.)
            .role("button")
            .press_on_return()
            .label(toggle)
            .hover_fill(p.hover)
            .focusable(true)
            .on_press(|s: &mut Desktop| s.toggle_rail())
            .child(branding::icon(toggle, p.muted));
        if rail {
            top = col()
                .h(88.)
                .w_full()
                .items_center()
                .child(el().h(52.))
                .child(toggle_button);
        } else {
            top = top.child(el().grow(1.)).child(toggle_button)
        }
    }
    side = side.child(top.window_drag());
    if !rail {
        side = side.child(row().h(27.).px(16.).child(branding::wordmark(dark)))
    }
    let item = |section: Option<Section>| {
        let name = section.map(Section::label).unwrap_or("Help");
        let active = section == Some(s.nav.current().sidebar());
        let ink = if active { p.nav_text } else { p.secondary_text };
        let mut item = row()
            .key(format!("nav-{name}"))
            .role("button")
            .press_on_return()
            .label(name)
            .focusable(true)
            .w_full()
            .h(32.)
            .px(8.)
            .items_center()
            .gap(8.)
            .radius(8.)
            .hover_fill(p.hover)
            .on_press_tx(move |s: &mut Desktop, tx| match section {
                Some(section) => s.go(section),
                None => crate::help::toggle(s, tx),
            })
            .child(branding::icon(name, ink));
        if active {
            item = item.current(rune::Current::Page).fill(p.accent).shadow(
                1.,
                2.,
                Color::BLACK.alpha(0.05),
            )
        }
        if section == Some(Agents)
            && let Some((danger, description)) = pages::agent_indicator(&s.status)
        {
            item = item.description(description).child(
                el().key("agent-dot")
                    .absolute(if rail { 45. } else { 189. }, 12.)
                    .size(8., 8.)
                    .radius(4.)
                    .fill(if danger { p.danger.fg } else { p.dot_warning })
                    .a11y_hidden(),
            )
        }
        if section.is_none() {
            if s.help {
                item = item.fill(p.hover)
            }
            item = item
                .expanded(s.help)
                .on_layout(|s: &mut Desktop, rect| s.help_state.anchor = rect);
        }
        #[cfg(any(test, feature = "fixture-preview"))]
        let badge = workspace::conversation::decision_badge(s);
        #[cfg(not(any(test, feature = "fixture-preview")))]
        let badge = s.badge;
        if rail {
            if section == Some(Decisions)
                && let Some(n) = badge.filter(|n| *n > 0)
            {
                item = item.label(format!("Decisions, {n}")).child(
                    el().key("decision-dot")
                        .absolute(45., 12.)
                        .size(8., 8.)
                        .radius(4.)
                        .fill(p.primary),
                );
            }
            return item.center().help(name);
        }
        item = item.child(label(name, 14., if active { 600. } else { 400. }, ink));
        if section == Some(Decisions)
            && let Some(count) = badge.filter(|n| *n > 0)
        {
            item = item
                .pr(4.)
                .label(format!("Decisions, {count}"))
                .child(el().grow(1.))
                .child(
                    row()
                        .h(20.)
                        .px(6.)
                        .center()
                        .radius(10.)
                        .fill(p.primary)
                        .child(label(count.to_string(), 12., 500., p.primary_text)),
                );
        }
        item
    };
    let mut links = col()
        .grow(1.)
        .shrink()
        .min_h(0.)
        .w_full()
        .px(8.)
        .scroll(ScrollSpec {
            stick_bottom: false,
        });
    for (name, children) in [
        ("Home", &[Overview, Decisions][..]),
        ("Work", &[Workspace, Activity, Costs][..]),
        ("Policy", &[Rules, Agents][..]),
    ] {
        links = links.child(el().h(6.));
        if !rail {
            links = links.child(
                row().h(24.).items_center().px(8.).child(
                    text(name)
                        .font(TextStyle::new(12., 500.).lh(18.))
                        .color(p.muted),
                ),
            )
        }
        for &section in children {
            links = links.child(item(Some(section))).child(el().h(4.))
        }
        links = links.child(el().h(2.));
    }
    side = side.child(links);
    if let Some(mode) = s.status["mode"].as_str() {
        let open_plan = if mode == "standalone" {
            crate::settings::open_plan as fn(&mut Desktop)
        } else {
            |s: &mut Desktop| {
                s.go(Section::Settings);
                if s.nav.current() == Section::Settings {
                    crate::settings::request_tab(s, "general");
                }
            }
        };
        let (title, sub) = if mode == "standalone" {
            ("Upgrade to the Team plan", "Shared rules and approvals")
        } else {
            ("Team plan · Manage", "Manage your organization")
        };
        if rail {
            side = side
                .child(
                    col().w_full().px(8.).child(
                        row()
                            .key("plan-button")
                            .role("button")
                            .press_on_return()
                            .label(title)
                            .help(title)
                            .h(32.)
                            .w_full()
                            .center()
                            .radius(8.)
                            .hover_fill(p.hover)
                            .focusable(true)
                            .on_press(open_plan)
                            .child(branding::icon("Team", p.secondary_text)),
                    ),
                )
                .child(el().h(2.));
        } else {
            side = side
                .child(
                    col().px(8.).w_full().child(
                        row()
                            .key("plan-button")
                            .h(60.)
                            .w_full()
                            .items_center()
                            .role("button")
                            .press_on_return()
                            .label(title)
                            .focusable(true)
                            .border(1., p.border)
                            .radius(10.)
                            .gap(10.)
                            .px(13.)
                            .fill(p.card)
                            .hover_fill(p.hover)
                            .on_press(open_plan)
                            .child(
                                col()
                                    .grow(1.)
                                    .shrink()
                                    .min_w(0.)
                                    .child(
                                        text(title)
                                            .font(TextStyle::new(14., 600.).lh(20.))
                                            .color(p.foreground)
                                            .truncate(),
                                    )
                                    .child(
                                        text(sub)
                                            .font(TextStyle::new(12., 400.).lh(18.))
                                            .color(p.muted)
                                            .truncate(),
                                    ),
                            )
                            .child(label("›", 16., 500., p.muted)),
                    ),
                )
                .child(el().h(2.));
        }
    }
    let mut footer = col().px(8.).py(8.).gap(4.).w_full();
    if !rail && s.status["mode"].is_string() {
        footer = footer
            .child(
                row()
                    .w_full()
                    .px(4.)
                    .child(el().h(1.).w_full().fill(p.border)),
            )
            .child(el().h(2.));
    }
    if s.feedback.enabled {
        footer = footer.child(crate::feedback::sidebar(s, p, rail));
    }
    side.child(
        footer
            .child(if rail {
                row().w_full().center().child(item(None).w(32.))
            } else {
                item(None)
            })
            .child(item(Some(Settings))),
    )
}

fn sidebar_width(s: &Desktop, width: f32) -> f32 {
    if s.nav.sidebar_hidden() {
        0.
    } else if s.nav.rail(width) {
        80.
    } else {
        224.
    }
}
/// How wide a page's own column is between its gutters.
pub(super) fn page_width(s: &Desktop, width: f32) -> f32 {
    width - sidebar_width(s, width) - 2. * page_gutter(s, width)
}
pub(super) fn page_gutter(s: &Desktop, width: f32) -> f32 {
    ((width - sidebar_width(s, width) - 1280.) / 2.).max(if width <= 900. { 24. } else { 32. })
}

#[allow(clippy::too_many_arguments)]
/// A page of its own under one title, with or without the sidebar beside it.
/// The sidebar shows where the page belongs. Nothing in it can be chosen.
pub(crate) fn lone_page(
    s: &Desktop,
    title: &str,
    tab: Option<&str>,
    sidebar_shown: bool,
    back: Option<fn(&mut Desktop)>,
    content: El,
    dark: bool,
    width: f32,
) -> El {
    let p = theme::Palette::new(dark);
    let shown = sidebar_shown && !s.nav.sidebar_hidden();
    let gutter = if shown {
        page_gutter(s, width)
    } else {
        ((width - 1280.) / 2.).max(if width <= 900. { 24. } else { 32. })
    };
    let mut frame = row().key("window").w_full().h_full().fill(p.background);
    if shown {
        frame = frame.child(
            row()
                .key("sidebar")
                .h_full()
                .child(sidebar(s, p, width, dark).opacity(0.5).inert())
                .child(el().w(1.).h_full().fill(p.border)),
        );
    }
    let mut header = row()
        .h(52.)
        .w_full()
        .px(gutter)
        .items_center()
        .window_drag();
    if let Some(back) = back {
        header = header.child(
            row()
                .key("page-back")
                .role("button")
                .label("Back")
                .focusable(true)
                .press_on_return()
                .size(32., 32.)
                .hover_fill(p.hover)
                .radius(8.)
                .center()
                .child(branding::lucide("chevron-left", 18., p.muted))
                .on_press(back),
        );
    }
    header = header.child(heading(title, p).font(TextStyle::new(16., 700.).mono().lh(24.)));
    let mut main = col().grow(1.).shrink().min_w(0.).h_full().child(header);
    main = match tab {
        Some(tab) => main.child(pages::one_tab(p, tab, gutter)),
        None => main.child(el().h(1.).w_full().fill(p.border)),
    };
    frame.child(
        main.child(
            col()
                .w_full()
                .grow(1.)
                .shrink()
                .min_h(0.)
                .px(gutter)
                .pt(24.)
                .pb(40.)
                .scroll(ScrollSpec {
                    stick_bottom: false,
                })
                .child(col().w_full().max_w(1024.).gap(24.).child(content)),
        ),
    )
}

pub fn view(s: &Desktop, size: (f32, f32), dark: bool) -> El {
    let width = size.0;
    let p = theme::Palette::new(dark);
    let k = theme::kit(dark);
    if s.in_setup {
        return crate::setup::view(s, p, &k);
    }
    if crate::help::replaying(s) {
        return crate::help::view(s, p, &k);
    }
    let current = s.nav.current();
    let mut frame = row().key("window").w_full().h_full().fill(p.background);
    if !s.nav.sidebar_hidden() {
        frame = frame.child(
            row()
                .key("sidebar")
                .h_full()
                .child(sidebar(s, p, width, dark))
                .child(el().w(1.).h_full().fill(p.border)),
        );
    }
    let in_workspace = current == Section::Workspace;
    let full_session = in_workspace && workspace::full_session(s);
    let creating = in_workspace && s.workspace.creating();
    let (page_title, subtitle) = if in_workspace {
        workspace::toolbar(s)
    } else {
        (current.sidebar().label().to_owned(), String::new())
    };
    let mut title = col().grow(1.).shrink().min_w(0.).child(
        heading(&page_title, p)
            .font(TextStyle::new(16., 700.).mono().lh(24.))
            .truncate(),
    );
    if !subtitle.is_empty() {
        title = title.child(
            label(subtitle, 12., 400., p.muted)
                .font(TextStyle::new(12., 400.).lh(18.))
                .truncate(),
        )
    }
    let mut header = row()
        .h(52.)
        .w_full()
        .px(page_gutter(s, width))
        .items_center();
    if in_workspace && workspace::has_parent(s) {
        header = header.px(page_gutter(s, width) - 8.).gap(12.).child(
            row()
                .key(if full_session {
                    "timeline-back"
                } else if creating {
                    "draft-back"
                } else {
                    "workspace-back"
                })
                .role("button")
                .label("Back")
                .focusable(true)
                .press_on_return()
                .size(32., 32.)
                .hover_fill(p.hover)
                .radius(8.)
                .center()
                .child(branding::lucide("chevron-left", 18., p.muted))
                .on_press_tx(|s: &mut Desktop, tx| {
                    let details = s.origin.as_ref().is_some_and(|origin| origin.details);
                    let from_page = details || !workspace::full_session(s);
                    if from_page && crate::pages::return_to_origin(s, tx) {
                        return;
                    }
                    if workspace::full_session(s) {
                        workspace::back_from_session(s, tx)
                    } else if s.workspace.creating() || workspace::conversation::open(s) {
                        workspace::back_from_draft(s, tx)
                    } else {
                        workspace::back_to_list(s)
                    }
                }),
        );
    }
    // A narrow window gives the agent's logo's room to the chat's name.
    if full_session
        && width >= 900.
        && let Some(icon) = workspace::session_icon(s, dark)
    {
        header = header.pr(page_gutter(s, width)).child(icon);
    }
    let mut chat_layers = Vec::new();
    let mut header = header.window_drag().child(title);
    if in_workspace {
        let mut controls = workspace::session_controls(s, p, &k, width);
        controls.extend(
            workspace::governance::toolbar(s, p, &k, &mut chat_layers)
                .or_else(|| workspace::actions::trigger(s, p, &k, &mut chat_layers)),
        );
        if !controls.is_empty() {
            header = header.child(row().items_center().gap(8.).children(controls));
        }
    }
    if current == Section::Costs {
        header = header
            .gap(12.)
            .child(crate::costs::toolbar(s, p, &k, width));
    }
    if in_workspace
        && let Some(button) = workspace::conversation::toolbar::controls(s, p, &k, &mut chat_layers)
    {
        header = header.child(button);
    }
    let header = if s.nav.sidebar_hidden() {
        row()
            .key("page-header")
            .w_full()
            .items_center()
            .pl(80.)
            .child(
                row()
                    .key("show-sidebar")
                    .role("button")
                    .label("Show sidebar")
                    .size(32., 32.)
                    .center()
                    .focusable(true)
                    .press_on_return()
                    .hover_fill(p.hover)
                    .radius(8.)
                    .on_press(|s: &mut Desktop| s.nav.command("toggle-sidebar"))
                    .child(branding::icon("Expand sidebar", p.muted)),
            )
            .child(header.w(0.).grow(1.).min_w(0.))
    } else {
        header.key("page-header")
    };
    let mut main = col().grow(1.).shrink().min_w(0.).h_full();
    let custom = matches!(
        current,
        Section::Activity | Section::Decisions | Section::Rules | Section::Agents
    );
    if !custom {
        main = main.child(header);
        if in_workspace && workspace::shows_chat(s) {
            main = main.child(workspace::session_tabs(s, p, width))
        } else if current.sidebar() != Section::Settings {
            main = main.child(el().h(1.).w_full().fill(p.border))
        }
    }
    if current.sidebar() == Section::Settings {
        main = main.child(pages::tabs(s, p, width))
    }
    if !custom {
        main = main.child(crate::help::tour::room(s))
    }
    if s.scope == crate::startup::Route::Restored {
        let device = if s.windows { "PC" } else { "Mac" };
        let detail = format!(
            "Your restored history is ready. Set up your agents so Catalyst can check them on this {device}."
        );
        main = main.child(
            col().w_full().pt(12.).px(page_gutter(s, width)).child(
                pages::callout(
                    p,
                    false,
                    "Setup needs attention",
                    &detail,
                    button(&k, "Connect agents…", Desktop::enter_setup),
                )
                .key("restore-callout"),
            ),
        );
    }
    for notice in crate::owner::protect::notices(s, p, &k) {
        main = main.child(
            col()
                .w_full()
                .pt(12.)
                .px(page_gutter(s, width))
                .child(notice),
        );
    }
    if s.preference_error.is_some() {
        main = main.child(label(
            "Couldn’t save appearance preferences.",
            14.,
            500.,
            p.danger.fg,
        ))
    }
    let body = if matches!(current, Section::Costs | Section::Agents) {
        pages::view(s, p, &k, size)
    } else if current == Section::Resources
        && s.error.as_deref() == Some(crate::runtime::UNREACHABLE)
    {
        crate::machine::resources::not_running(s.windows, p)
    } else if let Some(error) = &s.error {
        let message = match error.as_str() {
            "cli_failed" if current == Section::Costs => {
                "Costs could not read its ledger. Try again."
            }
            "uncaptured" => "This action isn’t in the browser recording. Choose another view.",
            "setup_required" => "Connect coding tools in Catalyst before using this feature.",
            "cli_unavailable" => "Catalyst couldn’t find its bundled command-line tool.",
            "upgrade_required" | "incompatible_version" => {
                "Update Catalyst’s command-line tool to continue."
            }
            _ => "Catalyst couldn’t load this page.",
        };
        let error = col()
            .center()
            .gap(12.)
            .child(label(message, 14., 500., p.foreground).wrap())
            .child(button(&k, "Try again", crate::history::try_again));
        if current == Section::Decisions {
            crate::history::failed(s, p, &k, width, error)
        } else {
            error
        }
    } else if s.loading
        && current != Section::Workspace
        && !crate::data::shows(current, &s.filters, &s.docs)
    {
        col().center().child(label("Loading…", 14., 400., p.muted))
    } else if current == Section::Workspace {
        workspace::view(s, p, &k, width)
    } else {
        pages::view(s, p, &k, size)
    };
    let mut body = body;
    if in_workspace && !full_session {
        body = workspace::conversation::toolbar::wrap(s, p, &k, body, &mut chat_layers, width);
    }
    let details = in_workspace && workspace::inspector::docked(s, width);
    if details && let Some(panel) = workspace::inspector::aside(s, p, &k, width) {
        body = row()
            .w_full()
            .min_h(0.)
            .child(body.grow(1.).min_w(0.).shrink())
            .child(panel)
    } else if in_workspace
        && width >= 1200.
        && let Some(panel) = workspace::governance::panel(s, p, &k, true)
    {
        body = row()
            .w_full()
            .min_h(0.)
            .child(body.grow(1.).min_w(0.).shrink())
            .child(panel)
    }
    let mut content = frame.child(main.child(body.grow(1.).min_h(0.).shrink().w_full()));
    if s.help {
        content = content.child(crate::help::view(s, p, &k))
    }
    if let Some(panel) = crate::history::finding::watched(s, p, &k) {
        content = content.child(panel)
    }
    if let Some(finding) = &s.finding {
        content = content.child(crate::history::finding::drawer(s, finding, p, &k));
    }
    if in_workspace {
        let mut layers = chat_layers;
        if width < 1200.
            && let Some(panel) = workspace::governance::panel(s, p, &k, false)
        {
            layers.push(panel);
        }
        workspace::filters_drawer(s, p, &k, &mut layers);
        workspace::inspector::overlay(s, p, &k, width, &mut layers);
        workspace::actions::overlay(s, p, &k, &mut layers);
        workspace::conversation::connected::dialogs(s, p, &k, &mut layers);
        if let Some(dialog) = workspace::video_dialog(s, p, &k) {
            layers.push(dialog)
        }
        content = content.children(layers);
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if current == Section::Agents {
        content = crate::agents::account::overlay(s, content, p, &k);
    }
    if current == Section::Agents && s.filters.state.as_deref() == Some("review") {
        let mut layers = Vec::new();
        crate::agents::review::overlay(s, p, &k, &mut layers);
        content = content.children(layers);
    }
    if current == Section::Rules {
        let mut layers = Vec::new();
        crate::rules::overlay(s, p, &k, &mut layers);
        content = content.children(layers);
    }
    if current == Section::Settings {
        content = crate::settings::with_dialog(s, content, p, &k);
        let mut evidence_layers = Vec::new();
        crate::settings::evidence::overlay(s, p, &k, &mut evidence_layers);
        content = content.children(evidence_layers);
    }
    if current == Section::Decisions
        && let Some(dialog) = crate::history::decisions_overlay(s, p, &k)
    {
        content = content.child(dialog)
    }
    if current == Section::Storage {
        content = crate::machine::with_review(content, s, p, &k);
    }
    if matches!(
        current,
        Section::Resources | Section::Storage | Section::Vault
    ) && let Some(dialog) = crate::machine::overlay(s, p, &k)
    {
        content = content.child(dialog)
    }
    if let Some(dialog) = crate::costs::task_edit::overlay(s, p, &k) {
        content = content.child(dialog)
    }
    with_leave(s, content, &k)
}

pub(crate) fn with_leave(s: &Desktop, content: El, k: &Kit) -> El {
    if s.nav.pending().is_none() && !s.close_held || s.settings.saving() {
        return content;
    }
    let mut layers = Vec::new();
    let cancel = |s: &mut Desktop| {
        s.close_held = false;
        s.nav.resolve_leave(false)
    };
    layers.push(crate::settings::leave_dialog(
        "leave-settings",
        s,
        theme::Palette::new(k.dark),
        k,
        |s, tx| {
            s.settings.discard();
            s.finish_leave();
            if std::mem::take(&mut s.close_held) {
                tx.close_window()
            }
        },
        cancel,
        |s, tx| {
            crate::settings::save(s);
            if !s.settings.dirty() && std::mem::take(&mut s.close_held) {
                tx.close_window()
            }
        },
    ));
    rune_kit::root(content, layers)
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn sidebar_prioritizes_lifecycle_and_stopped_checks_over_hook_migration() {
        let mut status = serde_json::json!({"tools":[{"governed":true,"provider":"muse","hooks_state":"needs_migration"}],
            "health_reasons":[{"severity":"attention","summary":"Read details"}]});
        assert_eq!(
            pages::agent_indicator(&status),
            Some((false, "Muse Code needs attention".into()))
        );
        status["health_reasons"][0]["severity"] = serde_json::json!("danger");
        assert_eq!(
            pages::agent_indicator(&status),
            Some((true, "Checks stopped: Read details".into()))
        );
        status["protection_lifecycle"] = serde_json::json!("paused");
        assert_eq!(
            pages::agent_indicator(&status),
            Some((false, "Catalyst is paused. Resume it in Settings.".into()))
        );
    }
    #[test]
    fn showing_sidebar_returns_to_the_selected_rail_and_preserves_the_page_limit() {
        let mut s = Desktop::default();
        s.nav.toggle_rail();
        s.nav.command("toggle-sidebar");
        assert_eq!(page_gutter(&s, 1600.), 160.);
        let mut rt = rune::Runtime::new(s, crate::view, (1600., 680.), rune::Env::new(false, 1.));
        rt.frame(0.);
        let (x, y) = rt.find("show-sidebar").unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(0.);
        assert_eq!(rt.presented("sidebar").unwrap().0[2], 80.);
        assert_eq!(page_gutter(&rt.state, 1600.), 120.);
    }
    #[test]
    fn collapsed_count_is_centered_beside_the_bell_above_the_compact_footer() {
        let mut state = Desktop::default();
        state.badge = Some(34);
        state.status = serde_json::json!({"mode":"standalone"});
        state.toggle_rail();
        let mut rt =
            rune::Runtime::new(state, crate::view, (960., 680.), rune::Env::new(false, 1.));
        rt.frame(0.);
        assert_eq!(rt.presented("decision-dot").unwrap().0, [53., 142., 8., 8.]);
        assert_eq!(rt.presented("plan-button").unwrap().0, [8., 562., 63., 32.]);
    }
}
