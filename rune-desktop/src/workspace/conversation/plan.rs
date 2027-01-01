//! A finished plan, open for changes before a new chat carries it out.
use super::*;
use crate::workspace::live::store::{self, Row};

pub(super) fn view(s: &Desktop, chat: &Chat, row: &Row, p: Palette, k: &Kit) -> Option<El> {
    let _ = s;
    if row.mode != store::Mode::Plan {
        return None;
    }
    let body = |value: String, ink| text(value).font(k.ty.ui).color(ink).wrap_anywhere();
    let last = row.messages.last().map(|m| &m.turn);
    let Some((turn, edit)) = &chat.connected.plan else {
        let running = row.executed_plan.as_ref().map(|p| &p.turn);
        return (running.is_some() && running == last)
            .then(|| body("The plan is running in a new chat.".into(), p.muted).role("status"));
    };
    let long = edit.text.len() > 65536;
    let ready = store::can_approve(row)
        && !edit.text.trim().is_empty()
        && !long
        && !edit.text.contains('\0');
    let mut place = row.folder.path.clone();
    if let Some(account) = &row.account {
        place += &format!(" · {account}");
    }
    let mut card = col()
        .key("plan-review")
        .role("region")
        .label("Review plan")
        .w_full()
        .max_h(300.)
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .gap(12.)
        .padding(17.)
        .mb(8.)
        .radius(12.)
        .border(1., p.border)
        .fill(p.card)
        .child(
            text("Review plan")
                .font(TextStyle::new(14., 600.).mono().lh(20.))
                .color(p.foreground)
                .role("heading"),
        )
        .child(body(
            format!("Approving starts a new chat with {}, which can run commands and change files. Only the plan below is sent.", chat.name()),
            p.muted,
        ))
        .child(body(place, p.foreground))
        .child(
            rune_kit::TextArea::new(edit)
                .label("Plan")
                .width(None)
                .auto_grow(6, 14)
                .max_height(288.)
                .read_only(row.busy)
                .on_edit(|s: &mut Desktop| {
                    let chat = current_mut(s).expect("mounted plan");
                    &mut chat.connected.plan.as_mut().expect("mounted plan").1
                })
                .build(k)
                .key("plan-text")
                .w_full()
                .min_h(128.),
        );
    if let Some(failure) = row.plan_failure.as_ref().filter(|f| f.turn == *turn) {
        card = card.child(body(failure.message.clone(), p.foreground).role("alert"));
    }
    if long {
        card = card.child(
            body(
                "This plan is too long. Shorten it and try again.".into(),
                p.foreground,
            )
            .role("alert"),
        );
    }
    if !row.queue.is_empty() {
        card = card.child(
            body(
                "Finish or remove queued follow-ups before approving.".into(),
                p.foreground,
            )
            .role("status"),
        );
    }
    let turn = turn.clone();
    Some(
        card.child(
            rune::row().child(
                Button::new("Approve and start")
                    .variant(ButtonVariant::Contrast)
                    .disabled(!ready)
                    .on_press(move |s: &mut Desktop| {
                        let text = current(s)
                            .and_then(|c| c.connected.plan.as_ref())
                            .map(|(_, edit)| edit.text.clone());
                        if let Some(text) = text {
                            connected::approve(s, &turn, &text);
                        }
                    })
                    .build(k)
                    .key("plan-approve")
                    .press_on_return(),
            ),
        ),
    )
}
