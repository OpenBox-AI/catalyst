use super::*;

enum Part<'a> {
    User(usize, &'a str),
    Text(usize, String),
    Actions(Vec<(usize, &'a Event)>),
    Single(usize, &'a Event),
}

// Preserve message indices for attachments and expansion even across hidden events.
fn groups(messages: &[Message]) -> Vec<Part<'_>> {
    let mut parts = Vec::new();
    for (i, message) in messages.iter().enumerate() {
        match message {
            Message::User(prompt) => parts.push(Part::User(i, prompt)),
            Message::Event(event) => match event.kind {
                Kind::Completed | Kind::Capabilities => (),
                Kind::Text => {
                    if let Some(Part::Text(_, body)) = parts.last_mut() {
                        body.push_str(&event.text);
                    } else {
                        parts.push(Part::Text(i, event.text.clone()))
                    }
                }
                Kind::Permission | Kind::Cancelled | Kind::Error => {
                    parts.push(Part::Single(i, event))
                }
                _ => {
                    if let Some(Part::Actions(items)) = parts.last_mut() {
                        items.push((i, event));
                    } else {
                        parts.push(Part::Actions(vec![(i, event)]))
                    }
                }
            },
        }
    }
    parts
}

fn paragraph(value: &str, weight: f32, p: Palette) -> El {
    text(value.to_owned())
        .font(TextStyle::new(14., weight).lh(22.75))
        .color(p.foreground)
        .min_w(0.)
        .wrap_anywhere()
        .selectable(true)
}

/// The way to the paused actions above, beside the message box.
pub(super) fn waiting_banner(p: Palette) -> El {
    row()
        .key("rule-banner")
        .w_full()
        .items_center()
        .gap(8.)
        .px(12.)
        .py(8.)
        .radius(8.)
        .fill(p.info.bg)
        .child(crate::branding::lucide("shield", 14., p.info.fg))
        .child(
            text("Decide on the paused action above. The agent stays paused until you do.")
                .font(TextStyle::new(12., 400.).lh(18.))
                .color(p.info.fg)
                .wrap_anywhere()
                .min_w(0.)
                .shrink(),
        )
}

fn detail<'a>(event: &'a Event, key: &str) -> &'a str {
    let detail = event.detail.as_ref();
    detail.and_then(|d| d[key].as_str()).unwrap_or_default()
}

fn asks(chat: &Chat, index: usize, event: &Event) -> bool {
    match chat.run.live() {
        Some(live) => {
            let row = &live.row;
            row.pending.is_some()
                && row.pending == event.action_id
                && !row.cancelling
                && !row.disconnected
                && !row.refreshing_failed
                && row.uncertain_turn.is_none()
        }
        None => chat.run.permission() && index + 1 == chat.run.messages().len(),
    }
}

/// A question only the next message can answer.
fn question(event: &Event, p: Palette) -> El {
    col()
        .w_full()
        .padding(13.)
        .gap(4.)
        .border(1., p.border)
        .radius(8.)
        .child(paragraph("Agent question", 500., p).role("heading"))
        .child(paragraph(detail(event, "question"), 400., p))
        .child(
            text("No answer was sent. Reply in your next message.")
                .font(TextStyle::new(12., 400.).lh(18.))
                .color(p.muted)
                .wrap(),
        )
}

fn permission(chat: &Chat, index: usize, event: &Event, p: Palette, k: &Kit) -> El {
    let mut card = col()
        .w_full()
        .padding(17.)
        .gap(8.)
        .border(1., p.border)
        .radius(12.)
        .fill(p.card)
        .child(paragraph(
            &format!("{} · Proposed action", chat.name()),
            500.,
            p,
        ))
        .child(paragraph(&event.text, 400., p));
    if asks(chat, index, event) {
        let busy = chat.run.live().is_some_and(|l| l.row.busy);
        let note = format!(
            "This is {}’s own permission question. Catalyst still checks the action either way.",
            chat.name()
        );
        card = card
            .child(
                text(note)
                    .font(TextStyle::new(12., 400.).lh(18.))
                    .color(p.muted)
                    .wrap_anywhere(),
            )
            .child(
                row()
                    .gap(8.)
                    .flex_wrap()
                    .child(
                        crate::theme::dialog_button(k, "Decline", |b| {
                            b.disabled(busy)
                                .on_press_tx(|s: &mut Desktop, tx| decide(s, tx, false))
                        })
                        .key("turn-decline")
                        .press_on_return(),
                    )
                    .child(
                        Button::new("Allow once")
                            .variant(ButtonVariant::Contrast)
                            .disabled(busy)
                            .on_press_tx(|s: &mut Desktop, tx| decide(s, tx, true))
                            .build(k)
                            .key("turn-allow")
                            .press_on_return(),
                    ),
            );
    }
    card
}

fn actions(chat: &Chat, items: Vec<(usize, &Event)>, p: Palette, last_patch: Option<usize>) -> El {
    let count = items.len();
    let heading = format!("{count} action{}", if count == 1 { "" } else { "s" });
    let header = row()
        .w_full()
        .h(30.)
        .corners([7., 7., 0., 0.])
        .items_center()
        .px(12.)
        .gap(8.)
        .fill(p.sunken)
        .child(crate::branding::lucide("shield", 14., p.muted))
        .child(label(heading, 12., 600., p.muted));
    let mut list = col().w_full().padding(4.).gap(4.);
    for (i, event) in items {
        if detail(event, "kind") == "userQuestion" {
            list = list.child(question(event, p));
            continue;
        }
        let command = detail(event, "kind") == "commandStatus";
        let exit = event.detail.as_ref().and_then(|d| d["exitCode"].as_i64());
        let status = detail(event, "status");
        let patch = event.kind == Kind::Patch;
        let shown = if command {
            status == "failed" || exit.is_some_and(|n| n != 0)
        } else {
            patch
        };
        let open = shown ^ chat.expanded.contains(&i);
        let title = match event.kind {
            _ if command => format!(
                "Command · {status} · {}",
                exit.map_or("result unknown".into(), |n| format!("Exit {n}"))
            ),
            Kind::Patch if detail(event, "kind") == "toolProposal" => "Suggested edit".to_owned(),
            Kind::Patch => "Changes".to_owned(),
            Kind::ToolResult if detail(event, "kind") == "toolOutcome" && status != "unknown" => {
                format!("Step · {status}")
            }
            Kind::ToolResult => "Result".to_owned(),
            _ => format!("Started · {}", event.text),
        };
        let toggle = bar(format!("turn-action-{i}"), title.clone(), p, move |s| {
            toggle_action(s, i)
        })
        .expanded(open)
        .w_full()
        .h(36.)
        .px(12.)
        .gap(8.)
        .child(crate::branding::lucide(
            if command {
                "square-terminal"
            } else {
                "chevron-down"
            },
            16.,
            p.foreground,
        ))
        .child(
            label(title, 14., 500., p.foreground)
                .min_w(0.)
                .shrink()
                .truncate(),
        );
        let mut item = col()
            .w_full()
            .padding(1.)
            .radius(10.)
            .border(1., p.border)
            .child(toggle);
        if open {
            let mono = |value: &str| {
                text(value.to_owned())
                    .font(TextStyle::new(12., 400.).family(rune::Family::Mono).lh(18.))
                    .color(p.foreground)
                    .wrap_anywhere()
                    .selectable(true)
            };
            let mut words = mono(&event.text);
            if Some(i) == last_patch {
                words = words.key("turn-patch");
            }
            if command {
                let ran = detail(event, "command");
                let mut all = col().w_full();
                let place = detail(event, "cwd");
                if !place.is_empty() {
                    all = all.child(
                        text(place.to_owned())
                            .font(TextStyle::new(12., 400.).lh(18.))
                            .color(p.foreground)
                            .wrap_anywhere()
                            .mb(8.),
                    );
                }
                if !ran.is_empty() {
                    all = all.child(mono(ran));
                }
                if event.text != ran {
                    all = all.child(words);
                }
                words = all;
            }
            item = item.child(el().w_full().h(1.).fill(p.border)).child(
                col()
                    .w_full()
                    .padding(12.)
                    .max_h(256.)
                    .scroll(ScrollSpec {
                        stick_bottom: false,
                    })
                    .fill(p.sunken.alpha(p.sunken.a * 0.5))
                    .child(words),
            );
        }
        list = list.child(item);
    }
    col()
        .role("region")
        .label("Actions")
        .padding(1.)
        .w_full()
        .radius(8.)
        .border(1., p.border)
        .fill(p.card)
        .child(header)
        .child(list)
}

pub(super) fn view(s: &Desktop, chat: &Chat, p: Palette, k: &Kit) -> El {
    let messages = chat.run.messages();
    let mode = chat
        .run
        .live()
        .map_or("Make changes", |l| l.row.mode.name());
    let last_patch = messages
        .iter()
        .rposition(|m| matches!(m,Message::Event(e) if e.kind==Kind::Patch));
    let mut content = col()
        .w_full()
        .max_w(768.)
        .self_center()
        .px(32.)
        .py(24.)
        .gap(24.)
        .child(
            text(format!("{} · {} · {mode} mode", chat.folder(), chat.name()))
                .font(TextStyle::new(12., 400.).lh(18.))
                .color(p.muted)
                .self_center()
                .wrap_anywhere(),
        );
    if messages.is_empty() {
        content = content.child(
            col()
                .w_full()
                .items_center()
                .pt(48.)
                .gap(8.)
                .child(
                    row()
                        .items_center()
                        .gap(8.)
                        .child(crate::marks::mark(chat.run.provider(), k.dark))
                        .child(
                            text(chat.name())
                                .role("heading")
                                .font(TextStyle::new(18., 600.).family(rune::Family::Mono).lh(28.))
                                .color(p.foreground),
                        ),
                )
                .child(
                    label(
                        format!("What would you like to work on in {}?", chat.folder()),
                        14.,
                        400.,
                        p.muted,
                    )
                    .wrap_anywhere(),
                ),
        );
    }
    if chat.run.live().is_some_and(|l| l.row.gap) {
        content = content
            .child(paragraph("Some earlier agent activity is missing.", 400., p).role("alert"));
    }
    let mut parts = groups(messages).into_iter().peekable();
    while let Some(Part::User(index, prompt)) = parts.next() {
        let mut bubble = col()
            .min_w(0.)
            .shrink()
            .px(16.)
            .py(10.)
            .radius(16.)
            .fill(p.sunken)
            .child(sent_files(chat, index, p));
        if !prompt.is_empty() {
            bubble = bubble.child(paragraph(prompt, 400., p));
        }
        let user = row()
            .w_full()
            .justify_end()
            .child(el().w_frac(1. / 6.))
            .child(bubble);
        let mut reply = col().grow(1.).shrink().min_w(0.).gap(12.);
        if chat.skills.contains(&index) {
            reply = reply.child(label("Command sent", 12., 400., p.muted));
        }
        while let Some(part) = parts.next_if(|part| !matches!(part, Part::User(..))) {
            reply = reply.child(match part {
                Part::Text(at, value) => response::view(chat, &value, at, p, k),
                Part::Actions(items) => actions(chat, items, p, last_patch),
                Part::Single(i, event) => match event.kind {
                    Kind::Permission => permission(chat, i, event, p, k),
                    Kind::Cancelled => {
                        let stopped = text("Stopped")
                            .font(TextStyle::new(14., 400.).lh(22.75))
                            .color(p.muted);
                        if i + 1 == messages.len() {
                            stopped.key("turn-stopped")
                        } else {
                            stopped
                        }
                    }
                    _ => label(
                        format!(
                            "{} didn’t respond. Make sure it’s signed in, then try again.",
                            chat.name()
                        ),
                        14.,
                        400.,
                        p.foreground,
                    )
                    .role("alert")
                    .wrap_anywhere(),
                },
                Part::User(..) => unreachable!(),
            });
        }
        let response = row()
            .w_full()
            .items_start()
            .gap(12.)
            .child(
                col()
                    .pt(2.)
                    .child(crate::marks::small(chat.run.provider(), k.dark)),
            )
            .child(reply);
        content = content.child(
            col()
                .role("article")
                .key(format!("turn-message-{index}"))
                .w_full()
                .gap(16.)
                .child(user)
                .child(response),
        );
    }
    content = content.children(connected::decisions(s, chat, p, k));
    #[cfg(any(test, feature = "fixture-preview"))]
    if chat.run.question().is_some() {
        content = content.child(rule_prompt::view(chat, p, k));
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if let Some(allow) = chat.rule_notice {
        let (key, message) = if allow {
            (
                "rule-allowed",
                "Saved. See the timeline for what happened next.",
            )
        } else {
            (
                "rule-blocked",
                "Catalyst saved your decision to keep this blocked.",
            )
        };
        content = content.child(
            text(message)
                .key(key)
                .role("status")
                .font(TextStyle::new(14., 400.).lh(22.75))
                .color(p.muted)
                .wrap(),
        );
    }
    let status = if let Some(live) = chat.run.live() {
        connected::status(live, chat.name())
    } else if chat.run.permission() {
        "Waiting for your decision".to_owned()
    } else if chat.run.busy() {
        format!("{} is working…", chat.name())
    } else {
        String::new()
    };
    let status = if status.is_empty() {
        el().h(0.)
    } else {
        text(status)
            .font(TextStyle::new(12., 400.).lh(18.))
            .color(p.muted)
    };
    content.child(status.role("status"))
}

#[cfg(test)]
mod tests {
    use super::*;
    fn event(kind: Kind, text: &str) -> Message {
        Message::Event(Event {
            kind,
            text: text.into(),
            action_id: None,
            detail: None,
        })
    }

    #[test]
    fn groups_consecutive_actions_without_losing_their_original_indices() {
        let messages = [
            event(Kind::ToolStart, "Read"),
            event(Kind::Capabilities, ""),
            event(Kind::ToolResult, "Result"),
            event(Kind::Permission, "Edit?"),
            event(Kind::Patch, "Diff"),
            event(Kind::Completed, ""),
            Message::User("Next".into()),
            event(Kind::ToolStart, "Read"),
            event(Kind::Cancelled, "Stopped"),
        ];
        let parts = groups(&messages);
        assert!(matches!(&parts[..], [
            Part::Actions(first), Part::Single(3,_), Part::Actions(patch), Part::User(6,_),
            Part::Actions(next),Part::Single(8,_)
        ] if first.len()==2 && first[0].0==0 && first[1].0==2 && patch[0].0==4 && next[0].0==7));
    }

    #[test]
    fn merges_adjacent_text_chunks_only_within_the_same_reply() {
        let messages = [
            event(Kind::Text, "First "),
            event(Kind::Text, "reply."),
            event(Kind::Error, "Failed"),
            Message::User("Follow-up".into()),
            event(Kind::Text, "Second"),
        ];
        let parts = groups(&messages);
        assert!(matches!(&parts[..], [
            Part::Text(0,first), Part::Single(2,_), Part::User(3,_), Part::Text(4,second)
        ] if first=="First reply." && second=="Second"));
    }
}
