//! OpenBox tokens resolved from the versioned desktop styles at build time.
use rune::{AppSpec, Color, TextStyle, color::srgb_decode};
use rune_kit::{
    ButtonMetrics, BySize, FieldMetrics, IconButtonMetrics, Kit, MenuMetrics, PaletteFocus,
    PaletteSeed, PopupRowMetrics, Radius, StateColors, SwitchMetrics, Type,
};

pub fn configure_fonts<S>(spec: &mut AppSpec<S>) {
    spec.fonts = &[
        include_bytes!("../fonts/inter-latin.ttf"),
        include_bytes!("../fonts/ibm-plex-mono-400.ttf"),
        include_bytes!("../fonts/ibm-plex-mono-700.ttf"),
    ];
    spec.families = ("Inter", "IBM Plex Mono");
}

#[derive(Clone, Copy, Debug)]
pub struct Palette {
    pub background: Color,
    pub foreground: Color,
    pub muted: Color,
    pub border: Color,
    pub card: Color,
    pub icon_tile: Color,
    pub icon_edge: Color,
    pub icon_mark: Color,
    pub primary: Color,
    pub primary_text: Color,
    pub sidebar: Color,
    // window.tsx overrides the active menu item with bg-card and text-foreground.
    pub accent: Color,
    pub nav_text: Color,
    pub secondary_text: Color,
    pub hover: Color,
    pub ring: Color,
    pub input: Color,
    pub sunken: Color,
    pub warning_surface: Color,
    pub error_surface: Color,
    pub scrim: Color,
    pub control_hover: Color,
    pub destructive: Color,
    pub danger: StateColors,
    pub info: StateColors,
    pub success: StateColors,
    pub warning: StateColors,
    pub neutral: StateColors,
    pub verdict_allow: StateColors,
    pub verdict_approval: StateColors,
    pub verdict_block: StateColors,
    /// The brand blue itself, the same in both themes.
    pub brand: Color,
    pub tint_brand: Color,
    pub tint_brand_text: Color,
    /// An icon on the error tint.
    pub error_icon: Color,
    /// Words on the error, success and warning tints.
    pub error_ink: Color,
    pub success_surface: Color,
    pub success_ink: Color,
    pub warning_ink: Color,
    /// Investigate, implement, test, document, review, rework, unlabelled.
    pub activity: [Color; 7],
    /// An unselected page tab.
    pub tab_text: Color,
    pub dot_warning: Color,
}

fn srgb([r, g, b, a]: [f32; 4]) -> Color {
    Color {
        r: srgb_decode(r),
        g: srgb_decode(g),
        b: srgb_decode(b),
        a,
    }
}
include!(concat!(env!("OUT_DIR"), "/palette.rs"));

impl Palette {
    pub fn new(is_dark: bool) -> Self {
        if is_dark { dark() } else { light() }
    }
}

// Input and outline controls use the reference's 30% dark input fill.
pub fn control_fill(k: &Kit) -> rune::Color {
    if k.dark {
        k.c.std_border.alpha(k.c.std_border.a * 0.30)
    } else {
        k.c.bg_base
    }
}

/// Resolve the input tint on an opaque card. Chromium rounds premultiplied
/// sRGB channels to bytes before compositing. GPU source-over alone rounds
/// differently here. Keep the transparent tint for other backing surfaces.
pub fn control_on_card(k: &Kit) -> Color {
    let tint = control_fill(k);
    if !k.dark {
        return tint;
    }
    over_opaque(tint, k.c.bg_base)
}

/// The kit for text and date fields in a form on a card. Their owner draws
/// the one outline, with `p.input`.
pub fn form_fields(k: &Kit, p: Palette) -> Kit {
    let mut fields = k.clone();
    fields.c.bg_base = control_on_card(k);
    fields.c.text_faint = p.muted;
    fields.elevation = fields.elevation.with_input(vec![small_shadow()]);
    fields
}

/// The kit for a search box in a toolbar: a magnifier, then the words.
pub fn search_fields(k: &Kit, p: Palette) -> Kit {
    let mut fields = form_fields(k, p);
    // Each box fills itself, for the page or the card it stands on.
    fields.c.bg_base = k.c.bg_base;
    fields.c.icon_muted = p.muted;
    if let Some(metrics) = fields.metrics.field.as_mut() {
        metrics.padding_x = 9.5;
    }
    fields
}

/// A field that stands on the page instead of on a card.
pub fn control_on_page(k: &Kit, p: Palette) -> Color {
    if k.dark {
        over_opaque(control_fill(k), p.background)
    } else {
        p.background
    }
}

/// Tailwind's shadow-xs, under fields and outline buttons. A field with no
/// shadow of its own takes the kit's button outline, so this is never empty.
fn small_shadow() -> rune::Shadow {
    rune::Shadow {
        y: 1.,
        blur: 2.,
        color: Color::BLACK.alpha(0.05),
        ..Default::default()
    }
}

/// A choice field in a form, drawn as the small shadcn trigger on a card.
/// The kit for a checkbox beside its own words.
pub fn checks(k: &Kit, p: Palette) -> Kit {
    let mut k = k.clone();
    k.c.border_weak = p.input;
    k.radius.sm = 4.;
    k
}

/// How wide a pop-up is that shows these words, as the browser sizes it.
pub fn fit_select(words: &str, k: &Kit) -> f32 {
    rune::text::measure(words, &[], k.ty.ui, None).0.ceil() + 50.
}
/// The words of buttons, tabs and pop-ups that are cut off on screen.
#[cfg(test)]
pub(crate) fn cut_words(rt: &rune::Runtime<crate::Desktop>) -> Vec<(String, String)> {
    let all = rt.elements();
    let control = |mut at: usize| loop {
        let e = &all[at];
        if matches!(e.role, "button" | "tab" | "combobox" | "link" | "radio") {
            return Some(e);
        }
        match e.parent {
            Some(parent) => at = parent,
            None => return None,
        }
    };
    let cut = all.iter().enumerate().filter(|(_, e)| {
        let wide = e
            .text_size
            .is_some_and(|size| !e.wrap && size[0] > e.rect[2] - e.inset[0] - e.inset[2] + 1.);
        !e.exiting && (e.text_cut || wide)
    });
    cut.filter_map(|(i, e)| {
        let name = control(i)?.label.clone().unwrap_or_default();
        Some((e.text.clone().unwrap_or_default(), name))
    })
    .collect()
}
pub fn form_select(field: rune::El, k: &Kit) -> rune::El {
    field
        .border(1., k.c.std_border)
        .fill(control_on_card(k))
        .h(32.)
        .pl(5.)
        .pr(11.)
        .w_full()
}

pub fn over_opaque(tint: Color, backing: Color) -> Color {
    use rune::color::{over, srgb_encode};
    debug_assert_eq!(backing.a, 1.);
    let quantize = |n: f32| (n * 255.).round() / 255.;
    let premul = |c: Color| {
        [
            quantize(srgb_encode(c.r) * c.a),
            quantize(srgb_encode(c.g) * c.a),
            quantize(srgb_encode(c.b) * c.a),
            quantize(c.a),
        ]
    };
    srgb(over(premul(tint), premul(backing)).map(quantize))
}

/// The fill of the button that confirms a deletion.
pub fn destructive_fill(k: &Kit, p: Palette) -> Color {
    if k.dark {
        p.destructive.alpha(0.6)
    } else {
        p.destructive
    }
}

pub fn group_fill(k: &Kit, p: Palette) -> Color {
    if k.dark { p.sunken } else { p.background }
}

/// controls.tsx maps a small secondary action to the shadcn outline button.
/// Kit's Small uses caption type, so retain the regular UI label at this height.
pub fn secondary_button(
    k: &Kit,
    title: &str,
    configure: impl FnOnce(rune_kit::Button) -> rune_kit::Button,
) -> rune::El {
    tinted_button(k, title, None, configure)
}

/// The same button at the 36 point height of a dialog's own buttons.
pub fn dialog_button(
    k: &Kit,
    title: &str,
    configure: impl FnOnce(rune_kit::Button) -> rune_kit::Button,
) -> rune::El {
    secondary_button(k, title, configure).h(36.).px(16.)
}

/// The filled red button that confirms something that cannot be undone.
pub fn destructive_button(
    k: &Kit,
    p: Palette,
    title: &str,
    configure: impl FnOnce(rune_kit::Button) -> rune_kit::Button,
) -> rune::El {
    let words = title.to_owned();
    let button = rune_kit::Button::new(title)
        .variant(rune_kit::ButtonVariant::Ghost)
        .label_with(move |font, _| rune::text(words).font(font).color(Color::WHITE));
    configure(button)
        .build(k)
        .fill(destructive_fill(k, p))
        .hover_fill(p.destructive.alpha(0.9))
        .h(36.)
        .px(16.)
}

/// A secondary button in another ink. The reference's outline button sets no
/// text colour, so inside a callout or a note it takes the colour around it.
pub fn tinted_button(
    k: &Kit,
    title: &str,
    tint: Option<Color>,
    configure: impl FnOnce(rune_kit::Button) -> rune_kit::Button,
) -> rune::El {
    let caption = title.to_owned();
    let font = k.ty.ui_medium;
    let button = rune_kit::Button::new(caption.clone())
        .control_size(rune_kit::ControlSize::Small)
        .variant(rune_kit::ButtonVariant::Ghost)
        .label_with(move |_, ink| rune::text(caption).font(font).color(tint.unwrap_or(ink)));
    outlined(configure(button).build(k), k)
}

/// The box around an outline button. The kit's own has no fill and a faint
/// edge, which all but disappears on a dark card.
pub fn outlined(button: rune::El, k: &Kit) -> rune::El {
    let edge = if k.dark {
        k.c.border_strong
    } else {
        k.c.border_base
    };
    let fill = if k.dark {
        edge.alpha(edge.a * 0.30)
    } else {
        k.c.bg_base
    };
    button
        .fill(fill)
        .border(1., edge)
        .border_layout()
        .shadow(1., 2., Color::BLACK.alpha(0.05))
}

pub fn kit(dark: bool) -> Kit {
    let p = Palette::new(dark);
    let mut k = Kit::from_palette_focus(
        PaletteSeed {
            bg: p.background,
            fg: p.foreground,
            accent: p.primary,
        },
        PaletteFocus::Custom(p.ring),
    );
    k.metrics.checkbox = Some(rune_kit::CheckboxColors {
        fill: p.primary,
        border: p.primary,
        mark: p.primary_text,
    });
    let c = &mut k.c;
    c.page = p.background;
    c.bg_base = p.card;
    c.bg_deep = p.background;
    c.layer_01 = p.card;
    c.layer_02 = p.sunken;
    // The regular switch track is bg-input, at 80% in the dark theme.
    c.layer_04 = if dark {
        p.input.alpha(p.input.a * 0.8)
    } else {
        p.input
    };
    c.surface_base = p.card;
    c.surface_weak = p.sunken;
    c.surface_raised = p.card;
    c.surface_raised_base = p.card;
    c.surface_float = p.card;
    c.surface_hover = p.control_hover;
    c.surface_raised_hover = p.control_hover;
    c.bg_contrast = p.primary;
    c.bg_icon_button_contrast = p.primary;
    c.bg_button_neutral = p.card;
    c.bg_accent = p.primary;
    c.text_contrast = p.primary_text;
    c.icon_contrast = p.primary_text;
    c.text_accent = p.primary;
    c.icon_accent = p.primary;
    c.text_base = p.foreground;
    c.text_strong = p.foreground;
    c.text_muted = p.muted;
    c.text_weak = p.secondary_text;
    c.text_faint = p.muted;
    c.icon_base = p.foreground;
    c.icon_muted = p.muted;
    c.border_base = p.border;
    c.border_muted = p.border;
    c.border_weak = p.border;
    c.border_strong = p.input;
    c.std_border = p.input;
    c.std_text = p.foreground;
    c.hover = p.hover;
    c.scrim = p.scrim;
    c.danger = p.danger;
    c.warning = p.warning;
    c.info = p.info;
    c.success = p.success;
    c.knob = if dark { p.foreground } else { p.card };
    c.knob_on = p.primary_text;
    let ui = TextStyle::new(FONT_SIZE_TEXT_SM, FONT_WEIGHT_REGULAR).lh(LINE_HEIGHT_TEXT_SM);
    let medium = TextStyle::new(FONT_SIZE_TEXT_SM, FONT_WEIGHT_MEDIUM).lh(LINE_HEIGHT_TEXT_SM);
    let small = TextStyle::new(FONT_SIZE_TEXT_XS, FONT_WEIGHT_REGULAR).lh(LINE_HEIGHT_TEXT_XS);
    let small_medium =
        TextStyle::new(FONT_SIZE_TEXT_XS, FONT_WEIGHT_MEDIUM).lh(LINE_HEIGHT_TEXT_XS);
    k.ty = Type {
        ui,
        ui_medium: medium,
        ui_compact: ui,
        small,
        small_medium,
        body: ui,
        body_medium: medium,
        text_small: ui,
        text_small_medium: medium,
        text_xsmall: small,
        text_xsmall_medium: small_medium,
        mono: small.mono(),
    };
    k.radius = Radius {
        xs: RADIUS_XS,
        sm: RADIUS_SM,
        md: RADIUS_MD,
        lg: RADIUS_LG,
        xl: RADIUS_XL,
    };
    // shadcn button.tsx maps xs, sm, default, lg onto the first four
    // Kit sizes. There is no larger variant in the desktop styles.
    let radius = k.radius.md;
    let button = |height, padding_x, icon| ButtonMetrics {
        height,
        padding_x,
        radius,
        icon,
    };
    k.metrics.button = Some(BySize {
        mini: button(24., 8., 12.),
        small: button(32., 12., 16.),
        regular: button(36., 16., 16.),
        large: button(40., 24., 16.),
        extra_large: button(40., 24., 16.),
    });
    let icon = |size, icon| IconButtonMetrics { size, radius, icon };
    k.metrics.icon_button = Some(BySize {
        mini: icon(24., 12.),
        small: icon(32., 16.),
        regular: icon(36., 16.),
        large: icon(40., 16.),
        extra_large: icon(40., 16.),
    });
    // input.tsx uses h-9, px-3 plus its 1 px border. theme.css gives every
    // control the same focus ring: 2 points wide, 2 points out.
    k.metrics.field = Some(FieldMetrics {
        height: 36.,
        large_height: 36.,
        padding_x: 13.,
        radius,
        focus_width: 2.,
        focus_offset: 2.,
    });
    // A primary button has one even fill. The kit mixes its sheen from white.
    k.c.white = p.primary;
    k.elevation.button_contrast.clear();
    // Menus and lists have a hairline edge, which the dark theme depends on.
    k.elevation.floating = vec![
        rune::Shadow {
            spread: 1.,
            color: over_opaque(p.border, p.card),
            ..Default::default()
        },
        rune::Shadow {
            y: 4.,
            blur: 8.,
            color: Color::BLACK.alpha(0.1),
            ..Default::default()
        },
    ];
    k.elevation = k.elevation.with_input(vec![
        rune::Shadow {
            spread: 1.,
            color: p.input,
            inset: true,
            ..Default::default()
        },
        small_shadow(),
    ]);
    k.glyph.check_small = crate::branding::lucide_icon("check");
    k.glyph.check = crate::branding::lucide_icon("check");
    k.glyph.close = crate::branding::lucide_icon("x");
    k.glyph.lock = crate::branding::lucide_icon("lock");
    // select.tsx keeps one faint arrow, open or closed.
    k.glyph.chevron_down = crate::branding::lucide_icon("select-arrow");
    k.glyph.chevron_up = k.glyph.chevron_down;
    // dropdown-menu.tsx and select.tsx: 32 point rows, 4 points in from the edge.
    k.metrics.popup_row = Some(PopupRowMetrics {
        height: 32.,
        radius: k.radius.sm,
    });
    k.metrics.menu = Some(MenuMetrics {
        padding: 4.,
        separator_above: 4.,
        separator_below: 4.,
        ..MenuMetrics::kit(&k)
    });
    // switch.tsx uses a 1.15 rem track at the 16 px root font size.
    let switch = |track_width, track_height, knob| SwitchMetrics {
        track_width,
        track_height,
        knob_width: knob,
        knob_height: knob,
        inset: 1.,
    };
    let compact = switch(24., 14., 12.);
    let regular = switch(32., 18.4, 16.);
    k.metrics.switch = Some(BySize {
        mini: compact,
        small: compact,
        regular,
        large: regular,
        extra_large: regular,
    });
    k
}
/// Shared multiline editor for shadcn-style forms. An explicit drag takes
/// precedence over content sizing until the owning dialog closes.
#[derive(Default)]
pub(crate) struct EditorSize {
    measured_height: f32,
    resized_height: Option<f32>,
}
impl EditorSize {
    pub(crate) fn field(
        &self,
        mut area: rune_kit::TextArea,
        key: &'static str,
        style: TextStyle,
        p: Palette,
        k: &Kit,
        size: fn(&mut crate::Desktop) -> Option<&mut Self>,
    ) -> rune::El {
        use crate::Desktop;
        use rune::{Cursor, Drag, Phase, Tx, col, el};
        let mut fields = k.clone();
        let fill = crate::theme::control_on_card(k);
        fields.c.bg_base = fill;
        fields.c.text_faint = p.muted;
        fields.metrics.text_area = Some(rune_kit::TextAreaMetrics { style, padding: 8. });
        fields.elevation = fields.elevation.with_input(vec![small_shadow()]);
        area = match self.resized_height {
            Some(height) => area.rows(1).max_height(height - 2.),
            None => area.auto_grow(2, 64),
        };
        let mut input = area
            .build(&fields)
            .fill(fill)
            .border(1., p.input)
            .key(key)
            .w_full()
            .min_h(64.)
            .px(13.)
            .py(9.)
            .on_layout(move |s: &mut Desktop, bounds| {
                if let Some(form) = size(s) {
                    form.measured_height = bounds[3];
                }
            })
            .autofocus();
        if let Some(height) = self.resized_height {
            input = input.h(height);
        }
        let mut grip = el()
            .size(12., 12.)
            .pin(None, None, Some(1.), Some(1.))
            .key(format!("{key}-grip"))
            .cursor(Cursor::ResizeRow)
            .on_drag(move |s: &mut Desktop, d: &mut Drag, tx: &mut Tx| {
                let Some(form) = size(s) else {
                    return;
                };
                match d.phase {
                    Phase::Down => d.data = form.measured_height,
                    Phase::Move => {
                        form.resized_height = Some((d.data + d.dy).max(64.));
                        tx.instant();
                    }
                    Phase::Up => {}
                }
            });
        for width in [5., 10.] {
            grip = grip.child(
                el().size(width, 1.)
                    .absolute(11. - width * 0.84, 11. - width * 0.35)
                    .rotate(-std::f32::consts::FRAC_PI_4)
                    .fill(p.muted),
            );
        }
        col().w_full().child(input).child(grip)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use rune::Family;

    #[test]
    fn overview_sidebar_and_page_match_both_browser_appearances() {
        for (dark, page, card, active, normal, muted, primary, border) in [
            (
                false,
                "#f6f8fcff",
                "#ffffffff",
                "#101825ff",
                "#283d5dff",
                "#375582ff",
                "#0070ccff",
                "#dce4f1ff",
            ),
            (
                true,
                "#080c13ff",
                "#101825ff",
                "#f6f8fcff",
                "#dce4f1ff",
                "#a7bcddff",
                "#66baffff",
                "#a7bcdd24",
            ),
        ] {
            let p = Palette::new(dark);
            assert_eq!(p.background.hex(), page);
            assert_eq!(p.accent.hex(), card);
            assert_eq!(p.nav_text.hex(), active);
            assert_eq!(p.secondary_text.hex(), normal);
            assert_eq!(p.muted.hex(), muted);
            assert_eq!(p.primary.hex(), primary);
            assert_eq!(p.destructive.hex(), "#dc2626ff");
            assert_eq!(p.border.hex(), border);
            let k = kit(dark);
            assert_eq!(k.c.bg_contrast, p.primary);
            assert_eq!(k.c.text_contrast, p.primary_text);
            assert_eq!(k.c.border_focus, p.ring);
            assert_eq!(k.ty.ui.line_height, 20.);
            // The *Metrics::kit constructors expose upstream defaults. Measure
            // the controls after Kit resolves the application's overrides.
            let mut rt = rune::Runtime::new(
                rune::TextEdit::new(""),
                |edit, cx| {
                    let k = kit(cx.system_dark());
                    rune::col()
                        .items_start()
                        .child(rune_kit::Button::new("Save").build(&k).key("save"))
                        .child(
                            secondary_button(&k, "Manage agents", |button| button).key("secondary"),
                        )
                        .child(dialog_button(&k, "Cancel", |button| button).key("dialog"))
                        .child(
                            rune_kit::IconButton::new(k.glyph.check)
                                .control_size(rune_kit::ControlSize::Small)
                                .build(&k)
                                .key("icon"),
                        )
                        .child(
                            rune_kit::TextInput::new(edit)
                                .width(Some(200.))
                                .build(&k)
                                .key("field"),
                        )
                },
                (400., 300.),
                rune::Env::new(dark, 1.),
            );
            rt.frame(0.);
            let nodes = rt.elements();
            let find = |key: &str| {
                nodes
                    .iter()
                    .find(|e| e.key.as_deref() == Some(key))
                    .unwrap()
            };
            assert_eq!(find("save").rect[3], 36.);
            assert_eq!(find("icon").rect[2], 32.);
            assert_eq!(find("field").radius, 8.);
            assert_eq!(find("secondary").rect[3], 32.);
            // px-4 and a 1 px border on each side of the words.
            let words = rune::text::measure("Cancel", &[], kit(dark).ty.ui_medium, None).0;
            let [_, _, w, h] = find("dialog").rect;
            assert!((w - words - 34.).abs() < 1., "{w} for {words}");
            assert_eq!(h, 36.);
            assert_eq!(find("secondary").radius, 8.);
            assert_eq!(
                k.c.layer_04,
                if dark {
                    p.input.alpha(p.input.a * 0.8)
                } else {
                    p.input
                }
            );
        }
    }

    #[test]
    fn shaped_glyphs_use_bundled_reference_faces() {
        let mut spec = AppSpec::new("Typography", (400., 300.), || (), |_, _| rune::el());
        configure_fonts(&mut spec);
        let mut system = rune::text::TextSystem::new(spec.fonts, spec.families);
        for (family, weight, index) in [
            (Family::Sans, 400., 0),
            (Family::Sans, 600., 0),
            (Family::Mono, 400., 1),
            (Family::Mono, 700., 2),
        ] {
            let style = TextStyle::new(14., weight).family(family);
            let layout = system.layout_rich("Catalyst $1,234.56", &[], style, 1., None);
            let mut runs = layout.lines().flat_map(|line| line.runs()).peekable();
            assert!(runs.peek().is_some());
            assert!(runs.all(|run| run.font().data.as_ref() == spec.fonts[index]));
        }
    }
}
