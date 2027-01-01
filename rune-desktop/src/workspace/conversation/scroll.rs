use super::*;

#[derive(Default)]
pub(super) struct Reading {
    top: Option<f32>,
    viewport: [f32; 4],
}
impl Reading {
    /// Goes back to the newest message.
    pub(super) fn follow(&mut self) {
        self.top = None;
    }
}
fn observe(s: &mut Desktop, rect: [f32; 4], tx: &mut Tx) {
    let Some(chat) = current_mut(s) else {
        return;
    };
    let reading = &mut chat.scroll;
    let [_, y, _, height] = reading.viewport;
    if height <= 0. {
        return;
    }
    // The browser stores a top offset only while reading more than 36 points back.
    let away = rect[1] + rect[3] - (y + height) > 36.;
    if away == reading.top.is_some() {
        tx.live_only();
    }
    reading.top = away.then_some((y - rect[1]).max(0.));
}
fn latest(s: &mut Desktop, tx: &mut Tx) {
    if let Some(chat) = current_mut(s) {
        chat.scroll.top = None;
        tx.scroll_to_bottom_instant("turn-log");
    }
}
pub(super) fn viewport(s: &Desktop, chat: &Chat, p: Palette, k: &Kit) -> El {
    let top = chat.scroll.top;
    let log = col()
        .key("turn-log")
        .role("log")
        .label("Conversation")
        .focusable(true)
        .w_full()
        .h_full()
        .min_h(0.)
        .on_mount(move |_: &mut Desktop, tx| {
            tx.focus_when_shown("new-chat-message", true);
            if let Some(y) = top {
                tx.scroll_to_instant("turn-log", 0., y)
            } else {
                tx.scroll_to_bottom_instant("turn-log")
            }
        })
        .on_layout_tx(|s: &mut Desktop, r, tx| {
            if let Some(chat) = current_mut(s) {
                chat.scroll.viewport = r;
            }
            tx.live_only();
        })
        // A pinned viewport would return to the tail when the window settles.
        .scroll(ScrollSpec {
            stick_bottom: top.is_none(),
        })
        .no_scroll_anchor()
        .child(body::view(s, chat, p, k).on_layout_tx(observe));
    let mut pane = col()
        .key(format!(
            "turn-pane-{}",
            s.workspace.conversations.active.unwrap()
        ))
        .w_full()
        .grow(1.)
        .shrink()
        .min_h(0.)
        .instant_changes()
        .child(log);
    if top.is_some() {
        pane = pane.child(
            row()
                .pin(Some(0.), None, Some(0.), Some(8.))
                .justify_center()
                .child(
                    Button::new("Latest")
                        .variant(ButtonVariant::Outline)
                        .on_press_tx(latest)
                        .build(k)
                        .key("turn-latest")
                        .h(32.)
                        .px(11.)
                        .fill(p.card)
                        .border(1., if k.dark { p.input } else { p.border })
                        .radius(8.)
                        .shadow(1., 3., rune::Color::BLACK.alpha(0.1))
                        .child(crate::branding::lucide("chevron-down", 16., p.foreground))
                        .press_on_return(),
                ),
        );
    }
    pane
}
