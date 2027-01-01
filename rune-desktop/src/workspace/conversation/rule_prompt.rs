use super::*;
use std::sync::Arc;

#[derive(Default)]
pub(super) struct State {
    expanded: Option<Arc<()>>,
    copied: bool,
}

impl State {
    fn open(&self, key: &Arc<()>) -> bool {
        self.expanded
            .as_ref()
            .is_some_and(|id| Arc::ptr_eq(id, key))
    }

    fn toggle(&mut self, key: &Arc<()>) {
        self.expanded = (!self.open(key)).then(|| key.clone());
        self.copied = false;
    }
}

fn note(value: impl Into<String>, color: rune::Color) -> El {
    text(value.into())
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(color)
        .wrap_anywhere()
}

fn heading(item: &Value, p: Palette) -> El {
    let clock = DateTime::parse_from_rfc3339(field(item, "asked_at"))
        .map(|t| {
            t.with_timezone(&chrono::Local)
                .format("%I:%M %p")
                .to_string()
        })
        .unwrap_or_default();
    let badge = row()
        .h(24.)
        .px(9.)
        .gap(4.)
        .items_center()
        .radius(12.)
        .fill(p.warning.bg)
        .border(1., p.warning.border)
        .child(el().size(6., 6.).radius(3.).fill(p.warning.fg))
        .child(label("Waiting for you", 12., 500., p.warning.fg));
    row()
        .w_full()
        .flex_wrap()
        .gap(4.)
        .justify_between()
        .items_center()
        .child(
            text(field(item, "summary").to_owned())
                .font(TextStyle::new(14., 600.).family(rune::Family::Mono).lh(20.))
                .color(p.foreground)
                .wrap_anywhere()
                .min_w(0.)
                .shrink(),
        )
        .child(
            row()
                .items_center()
                .gap(8.)
                .child(badge)
                .child(note(clock, p.muted)),
        )
}

fn details(chat: &Chat, key: &Arc<()>, reference: &str, p: Palette, k: &Kit) -> El {
    let id = key.clone();
    let open = chat.rule_prompt.open(key);
    let toggle = bar("rule-details".into(), "Details", p, move |s| {
        if let Some(chat) = current_mut(s)
            && chat
                .run
                .decision_key()
                .is_some_and(|q| Arc::ptr_eq(&q, &id))
        {
            chat.rule_prompt.toggle(&id);
        }
    })
    .expanded(open)
    .h(32.)
    .child(label("Details", 14., 500., p.primary));
    if !open {
        return toggle;
    }
    let mut facts = col().w_full().gap(6.).pt(4.).key("rule-facts");
    for (name, value) in [("Check", "Rule"), ("Did it run?", "Waiting for you")] {
        facts = facts.child(col().child(label(name, 12., 500., p.muted)).child(label(
            value,
            14.,
            400.,
            p.foreground,
        )));
    }
    if !reference.is_empty() {
        let id = key.clone();
        let value = reference.to_owned();
        let copy = Button::new(if chat.rule_prompt.copied {
            "Copied"
        } else {
            "Copy"
        })
        .variant(ButtonVariant::Ghost)
        .control_size(ControlSize::Small)
        .on_press_tx(move |s: &mut Desktop, tx| {
            if !current(s).is_some_and(|chat| {
                chat.rule_prompt.open(&id)
                    && chat
                        .run
                        .decision_key()
                        .is_some_and(|q| Arc::ptr_eq(&q, &id))
            }) {
                return;
            }
            let id = id.clone();
            tx.copy_then(value.clone(), move |s: &mut Desktop, result, _| {
                if let Some(chat) = current_mut(s)
                    && chat.rule_prompt.open(&id)
                {
                    chat.rule_prompt.copied = result.is_ok();
                }
            });
        })
        .build(k)
        .key("rule-copy")
        .press_on_return();
        facts = facts.child(
            row()
                .w_full()
                .items_center()
                .gap(8.)
                .child(
                    note(
                        format!("Reference {reference} (matches the code in your agent’s chat)"),
                        p.muted,
                    )
                    .shrink()
                    .min_w(0.),
                )
                .child(copy),
        );
    }
    col().w_full().items_start().child(toggle).child(facts)
}

pub(super) fn view(chat: &Chat, p: Palette, k: &Kit) -> El {
    let (Some(item), Some(key)) = (chat.run.question(), chat.run.decision_key()) else {
        return el();
    };
    let agent = chat.name();
    let title = format!("{agent} is waiting for you");
    let header = row()
        .w_full()
        .pt(12.)
        .px(16.)
        .corners([11., 11., 0., 0.])
        .fill(p.info.bg)
        .child(
            text(title)
                .font(TextStyle::new(12., 600.).lh(18.))
                .color(p.info.fg),
        )
        .child(note(" · Rule", p.muted));
    const CHANGE: &str = "The change";
    let target = format!("{CHANGE} {}", field(item, "target"));
    let style = vec![
        rune::Span::new(0, CHANGE.len()).weight(500.),
        rune::Span::new(CHANGE.len() + 1, target.len())
            .mono()
            .color(p.foreground),
    ];
    let allow_key = key.clone();
    let allow = crate::theme::secondary_button(k, "Allow one retry", |b| {
        b.on_press_tx(move |s: &mut Desktop, tx| answer_rule(s, tx, &allow_key, true))
    })
    .key("rule-allow")
    .press_on_return();
    let block_key = key.clone();
    let font = k.ty.ui_medium;
    let block = Button::new("Keep blocked")
        .variant(ButtonVariant::Contrast)
        .control_size(ControlSize::Small)
        .label_with(move |_, ink| text("Keep blocked").font(font).color(ink))
        .on_press_tx(move |s: &mut Desktop, tx| answer_rule(s, tx, &block_key, false))
        .build(k)
        .key("rule-block")
        .press_on_return();
    let controls = row()
        .w_full()
        .items_center()
        .flex_wrap()
        .gap(8.)
        .justify_between()
        .child(details(chat, &key, field(item, "question_id"), p, k))
        .child(
            row()
                .grow(1.)
                .flex_wrap()
                .justify_end()
                .gap(8.)
                .child(allow)
                .child(block),
        );
    let explanation = format!(
        "It’s stopped for now. {agent} can carry on with other work. Keep blocked tells \
         {agent} not to do this; Allow one retry lets this one attempt through and changes no rule."
    );
    let body = col()
        .role("group")
        .label(field(item, "summary").to_owned())
        .w_full()
        .gap(8.)
        .px(24.)
        .py(12.)
        .child(heading(item, p))
        .child(
            text(format!("Your rule says: {}", field(item, "reason")))
                .font(TextStyle::new(14., 400.).lh(20.))
                .color(p.foreground)
                .wrap_anywhere(),
        )
        .child(
            rune::rich(target, style)
                .font(TextStyle::new(12., 400.).lh(18.))
                .color(p.muted)
                .wrap_anywhere(),
        )
        .child(note(explanation, p.muted))
        .child(controls);
    col()
        .key("rule-question")
        .role("region")
        .label("Decision needed")
        .w_full()
        .padding(1.)
        .border(1., p.ring)
        .radius(12.)
        .fill(p.card)
        .child(header)
        .child(el().w_full().h(1.).fill(p.border))
        .child(body)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    #[ignore = "requires an isolated Workspace governance recording"]
    fn compact_rule_card_discloses_the_reference_without_answering() {
        let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
        let mut state = crate::fixtures::simulator(&root).unwrap();
        new_chat::begin(&mut state);
        state.workspace.draft.text = TextEdit::new("Review the protected README");
        let viewport = (960., 680.);
        let mut spec = rune::AppSpec::new("Workspace", viewport, || (), |_, _| el());
        crate::theme::configure_fonts(&mut spec);
        let mut rt = rune::Runtime::with_text(
            state,
            crate::view,
            viewport,
            rune::Env::new(false, 1.),
            rune::text::TextSystem::new(spec.fonts, spec.families),
        );
        rt.frame(0.);
        rt.update(send);
        rt.frame(0.);
        rt.update(|s, tx| {
            crate::poll(s, 1., tx);
        });
        rt.frame(0.);
        rt.settle_all();
        rt.frame(0.);
        let elements = rt.elements();
        let rect = |key: &str| {
            elements
                .iter()
                .find(|e| e.key.as_deref() == Some(key))
                .unwrap()
                .rect
        };
        assert_eq!(rect("rule-question")[2..], [408., 281.]);
        assert!(rect("rule-allow")[0] < rect("rule-block")[0]);
        assert_eq!(rect("rule-allow")[1], rect("rule-block")[1]);
        assert!(rt.find("rule-copy").is_none());
        let (x, y) = rt.find("rule-details").unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
        assert!(rt.find("rule-copy").is_some());
        assert!(current(&rt.state).unwrap().run.question().is_some());
    }

    #[test]
    fn waiting_banner_wraps_above_the_compact_composer() {
        for (width, height) in [(408., 52.), (704., 34.)] {
            let mut spec = rune::AppSpec::new("Banner", (width, 100.), || (), |_, _| el());
            crate::theme::configure_fonts(&mut spec);
            let mut rt = rune::Runtime::with_text(
                (),
                |_, cx| {
                    col()
                        .w_full()
                        .child(body::waiting_banner(Palette::new(cx.system_dark())))
                },
                (width, 100.),
                rune::Env::new(false, 1.),
                rune::text::TextSystem::new(spec.fonts, spec.families),
            );
            rt.frame(0.);
            let elements = rt.elements();
            let rect = elements
                .iter()
                .find(|e| e.key.as_deref() == Some("rule-banner"))
                .unwrap()
                .rect;
            assert_eq!(rect[2..], [width, height]);
        }
    }

    #[test]
    fn repeated_questions_do_not_inherit_details_or_clipboard_feedback() {
        let first = Arc::new(());
        let next = Arc::new(());
        let mut state = State::default();
        assert!(!state.open(&first));
        state.toggle(&first);
        assert!(state.open(&first));
        state.copied = true;
        assert!(!state.open(&next));
        state.toggle(&next);
        assert!(state.open(&next));
        assert!(!state.copied);
        state.toggle(&next);
        assert!(!state.open(&next));
    }
}
