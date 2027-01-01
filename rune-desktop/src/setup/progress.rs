//! What a running setup shows, and the page it ends on.
use super::*;
use rune::{TextStyle, Tx};

pub(super) fn line(t: impl Into<String>, size: f32, weight: f32, c: rune::Color) -> El {
    rune::text(t.into())
        .font(TextStyle::new(size, weight).lh(if size == 12. { 18. } else { 20. }))
        .color(c)
        .wrap()
}
pub(super) fn secondary(k: &Kit, text: &str, configure: impl FnOnce(Button) -> Button) -> El {
    crate::theme::secondary_button(k, text, configure)
        .h(40.)
        .px(24.)
}

/// Where a running setup stands.
#[derive(Default)]
pub(super) struct Now {
    pub title: String,
    /// The agents are being connected; the local checks are ready.
    pub connecting: bool,
    /// From 0 to 1. None while that cannot be told.
    pub done: Option<f32>,
    /// At the right of the title. Empty says that it is in progress.
    pub trailing: Option<String>,
    /// Under the bar, instead of the usual note.
    pub note: Option<String>,
    pub speed: Option<String>,
    /// The system's password prompt is up.
    pub password: bool,
    /// Everything is being put back.
    pub undoing: bool,
}

impl Now {
    /// With what setup waits for between its stages and the promise.
    pub(super) fn view(&self, mut content: El, wait: Option<El>, p: Palette, k: &Kit) -> El {
        let note = self.note.as_deref().unwrap_or(if self.password {
            if cfg!(windows) {
                "Approve the Windows administrator prompt. If this account isn’t an administrator, an administrator enters their name and password there."
            } else {
                "Enter an administrator’s name and password in the macOS prompt."
            }
        } else {
            "We’ll check your settings before we finish."
        });
        let mut bar = row()
            .w_full()
            .h(8.)
            .radius(4.)
            .fill(p.sunken)
            .role("progressbar")
            .label(self.title.clone());
        bar = match self.done {
            Some(done) => {
                let done = done.clamp(0., 1.);
                bar.range_value(done.into(), 0., 1.)
                    .child(el().w(0.).grow(done).h(8.).radius(4.).fill(p.primary))
                    .child(el().w(0.).grow(1. - done))
            }
            None => bar.child(el().w_frac(1. / 3.).h(8.).radius(4.).fill(p.primary)),
        };
        let mut under = row()
            .w_full()
            .gap(12.)
            .items_center()
            .child(line(note, 14., 400., p.muted).grow(1.).shrink().min_w(0.));
        if let Some(speed) = &self.speed {
            let font = TextStyle::new(14., 600.).mono().lh(20.);
            under = under.child(rune::text(speed.clone()).font(font).color(p.foreground));
        }
        let trailing = self.trailing.as_deref().unwrap_or("In progress");
        content = content.child(
            col()
                .w_full()
                .px(19.)
                .py(17.)
                .radius(12.)
                .border(1., p.border)
                .gap(10.)
                .child(
                    row()
                        .w_full()
                        .child(line(self.title.clone(), 14., 600., p.foreground))
                        .child(el().grow(1.))
                        .child(line(trailing, 14., 400., p.muted)),
                )
                .child(bar)
                .child(under),
        );
        if self.undoing {
            return content;
        }
        content
            .child(self.stages(p))
            .children(wait)
            .child(self.promise(p, k))
    }

    fn stages(&self, p: Palette) -> El {
        let at = usize::from(self.connecting);
        let mut stages = col().gap(8.).role("list").label("Setup stages");
        for (i, title) in ["Preparing local checks", "Connecting agents"]
            .into_iter()
            .enumerate()
        {
            let dot = el().size(8., 8.).radius(4.);
            let (dot, weight, ink) = match i.cmp(&at) {
                std::cmp::Ordering::Less => (dot.fill(p.success.fg), 400., p.secondary_text),
                std::cmp::Ordering::Equal => (dot.fill(p.primary), 600., p.foreground),
                std::cmp::Ordering::Greater => (dot.border(1., p.input), 400., p.muted),
            };
            stages = stages.child(
                row()
                    .gap(10.)
                    .items_center()
                    .role("listitem")
                    .child(dot)
                    .child(line(title, 14., weight, ink)),
            );
        }
        stages
    }

    fn promise(&self, p: Palette, k: &Kit) -> El {
        let words = if self.connecting {
            "Stay here while Catalyst finishes."
        } else {
            "Catalyst will tell you before it asks for your password."
        };
        row()
            .items_center()
            .gap(12.)
            .padding(17.)
            .w_full()
            .radius(12.)
            .border(1., p.border)
            .fill(p.sunken)
            .child(rune::icon(k.glyph.lock, 16.).color(p.secondary_text))
            .child(line(words, 14., 400., p.secondary_text))
    }
}

/// Leaves setup for the first chat, or for the main window.
fn finish(s: &mut Desktop, tx: &mut Tx, chat: bool) {
    if s.owner.connected() {
        return live::finish(s, tx, chat);
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    simulation::finish(s, tx, chat);
    #[cfg(not(any(test, feature = "fixture-preview")))]
    let _ = tx;
}

pub(super) fn activated(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    d: &Discovery,
    mut content: El,
    footer: El,
) -> (El, El) {
    static CHAT: rune::Icon = rune::Icon::svg(
        "message-square",
        include_str!("../../assets/message-square.svg"),
    );
    let first = name(&d.selected[0]);
    let open = Button::new(format!("Open {first}"))
        .control_size(ControlSize::Large)
        .variant(ButtonVariant::Contrast)
        .on_press_tx(|s, tx| finish(s, tx, true))
        .build(k)
        .fill(p.primary)
        .key("setup-first-chat");
    let open = if crate::owner::terminal::offered(s) {
        crate::owner::terminal::view(s, &d.selected[0], true, p, k)
    } else {
        open
    };
    let card=col().w_full().gap(16.).padding(25.).radius(16.).fill(p.card).border(1.,p.border).shadow(1.,3.,rune::Color::BLACK.alpha(0.08))
 .child(col().w_full().gap(4.).child(line("Next step",12.,600.,p.primary).h(18.))
 .child(rune::text("See your first action").font(TextStyle::new(20.,600.).mono().lh(28.)).color(p.foreground).role("heading"))
 .child(line(format!("Open {first} in the Workspace, choose your project and send this prompt. Nothing runs until you send it."),14.,400.,p.secondary_text)))
 .child(row().w_full().px(16.).py(14.).radius(12.).fill(p.sunken).gap(12.)
 .child(rune::icon(&CHAT,18.).color(p.muted).mt(2.))
 .child(col().grow(1.).min_w(0.).child(line(first,12.,400.,p.muted).h(18.)).child(line(crate::workspace::FIRST_PROMPT,14.,500.,p.foreground))))
 .child(col().w_full().gap(8.).items_start().child(open).child(live::first_action(s,first,p,k)));
    content=content.child(card).child(col().w_full().gap(4.)
 .child(rune::text("What’s running").font(TextStyle::new(12.,600.).mono().lh(16.)).color(p.muted).role("heading"))
 .child(el().w_full().h(1.).fill(p.border))
 .child(row().py(12.).w_full().gap(12.).child(rune::icon(k.glyph.check,18.).color(p.success.fg))
 .child(col().min_w(0.).grow(1.).child(line(format!("Checks are on for {}.",approval::names(&d.selected)),14.,600.,p.foreground))
 .child(line("Agents can’t change protected files. If an agent tries to send private data out, Catalyst asks you first.",12.,400.,p.muted)))));
    (
        content,
        footer.child(el().grow(1.)).child(
            secondary(k, "Go to Overview", |b| {
                b.on_press_tx(|s, tx| finish(s, tx, false))
            })
            .key("setup-overview"),
        ),
    )
}
