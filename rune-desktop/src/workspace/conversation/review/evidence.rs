//! What the agent said it did. A path or a result it mentions proves nothing
//! about a file, so only steps it joined itself are shown as belonging
//! together.
use super::super::*;
use crate::workspace::live::store::{self, Row};

fn detail<'a>(event: &'a store::Event, key: &str) -> &'a str {
    event
        .detail
        .as_ref()
        .and_then(|d| d[key].as_str())
        .unwrap_or_default()
}
fn proposal(event: &store::Event) -> bool {
    event.kind == Kind::ToolStart
        || event.kind == Kind::Patch && detail(event, "kind") == "toolProposal"
}
fn joined(start: &store::Event, end: &store::Event) -> bool {
    let tool = detail(start, "toolId");
    proposal(start)
        && end.kind == Kind::ToolResult
        && start.sequence < end.sequence
        && matches!(detail(start, "kind"), "toolProposal" | "commandStatus")
        && !tool.is_empty()
        && matches!(detail(end, "kind"), "toolOutcome" | "commandStatus")
        && end
            .detail
            .as_ref()
            .is_some_and(|d| d["proposalSequence"].as_u64() == Some(start.sequence))
        && detail(end, "toolId") == tool
}

fn title(event: &store::Event, events: &[&store::Event], agent: &str) -> String {
    match event.kind {
        _ if proposal(event) => {
            let results = events.iter().filter(|other| joined(event, other)).count();
            let end = match results {
                0 => " · Outcome unknown",
                1 => "",
                _ => " · Conflicting results",
            };
            format!("Proposed action{end}")
        }
        Kind::ToolResult => {
            let status = match detail(event, "kind") {
                "toolOutcome" | "commandStatus" => detail(event, "status"),
                _ => "unknown",
            };
            let mut starts = events.iter().filter(|other| joined(other, event));
            let start = starts.next().filter(|_| starts.next().is_none());
            let only = start
                .filter(|start| events.iter().filter(|other| joined(start, other)).count() == 1);
            let of = only.map_or(String::new(), |start| format!(" for #{}", start.sequence));
            format!("{agent} said {status}{of}")
        }
        Kind::Permission => format!("{agent} asked permission · answer unknown"),
        Kind::Patch => format!("{agent}’s change · not confirmed applied"),
        Kind::Cancelled => "Turn cancelled".into(),
        _ => "Turn failed".into(),
    }
}

/// The turns with something to show, in the order they happened.
fn turns<'a>(row: &'a Row, turn: &str) -> Vec<(&'a str, Vec<&'a store::Event>)> {
    let mut groups: Vec<(&str, Vec<&store::Event>)> = Vec::new();
    for event in &row.events {
        let shown = matches!(
            event.kind,
            Kind::ToolStart
                | Kind::ToolResult
                | Kind::Permission
                | Kind::Patch
                | Kind::Cancelled
                | Kind::Error
        );
        if !shown
            || event.run != row.run
            || event.generation != row.generation
            || !turn.is_empty() && turn != event.turn
        {
            continue;
        }
        match groups.iter_mut().find(|(id, _)| *id == event.turn) {
            Some((_, events)) => events.push(event),
            None => groups.push((&event.turn, vec![event])),
        }
    }
    groups
}

fn small(value: impl Into<String>, ink: rune::Color) -> El {
    text(value.into())
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(ink)
        .wrap_anywhere()
}
fn code(value: &str, height: f32, key: String, p: Palette) -> El {
    col()
        .key(key)
        .w_full()
        .max_h(height)
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .child(
            text(value.to_owned())
                .font(TextStyle::new(12., 400.).mono().lh(18.))
                .color(p.foreground)
                .wrap_anywhere()
                .selectable(true),
        )
}

fn item(event: &store::Event, events: &[&store::Event], agent: &str, p: Palette) -> El {
    let command = (detail(event, "kind") == "commandStatus").then(|| detail(event, "command"));
    let mut body = col()
        .role("listitem")
        .w_full()
        .gap(4.)
        .child(el().w_full().h(1.).fill(p.border))
        .pb(8.)
        .child(
            text(format!(
                "#{} · {}",
                event.sequence,
                title(event, events, agent)
            ))
            .font(TextStyle::new(12., 500.).lh(18.))
            .color(p.foreground)
            .wrap(),
        );
    if let Some(command) = command {
        let or = |value: &str, other: &str| if value.is_empty() { other } else { value }.to_owned();
        body = body
            .child(small(
                format!("Directory · {}", or(detail(event, "cwd"), "Unknown")),
                p.foreground,
            ))
            .child(code(
                &or(command, "Command unavailable"),
                96.,
                format!("evidence-command-{}", event.sequence),
                p,
            ));
        if event.kind == Kind::ToolResult {
            let exit = event.detail.as_ref().and_then(|d| d["exitCode"].as_i64());
            let odd = exit.is_some_and(|n| n != 0) && detail(event, "status") == "completed";
            let line = exit.map_or("Result unknown".to_owned(), |n| {
                format!("Exit {n}{}", if odd { " · Results disagree" } else { "" })
            });
            body = body.child(small(line, p.foreground));
        }
    }
    if !event.text.is_empty() && Some(event.text.as_str()) != command {
        body = body.child(code(
            &event.text,
            128.,
            format!("evidence-text-{}", event.sequence),
            p,
        ));
    }
    if event.kind == Kind::ToolResult && event.text.is_empty() {
        body = body.child(small("Output unavailable", p.foreground));
    }
    body
}

pub(super) fn view(row: &Row, review: &super::Review, agent: &str, p: Palette, k: &Kit) -> El {
    let turns = turns(row, &review.turn);
    let mut list = col()
        .key("review-evidence")
        .w_full()
        .max_h(240.)
        .gap(4.)
        .scroll(ScrollSpec {
            stick_bottom: false,
        });
    let alone = !review.turn.is_empty() || turns.len() == 1;
    for (id, events) in &turns {
        let open = alone ^ review.folded.contains(*id);
        let n = row.messages.iter().position(|m| m.turn == *id);
        let name = format!(
            "Turn {} · {} {}",
            n.map_or("unknown".into(), |n| (n + 1).to_string()),
            events.len(),
            if events.len() == 1 { "event" } else { "events" }
        );
        let key = (*id).to_owned();
        let head = bar(format!("evidence-{id}"), name.clone(), p, move |s| {
            super::edit(s, |r| toggle(&mut r.folded, &key))
        })
        .expanded(open)
        .w_full()
        .h(32.)
        .px(10.)
        .gap(6.)
        .child(crate::branding::lucide("chevron-down", 16., p.foreground))
        .child(label(name, 14., 500., p.foreground));
        list = list.child(head);
        if open {
            let mut items = col().role("list").w_full();
            for event in events {
                items = items.child(item(event, events, agent, p));
            }
            list = list.child(items);
        }
    }
    let title = format!("What {agent} reported");
    let mut out = col()
        .role("region")
        .label(title.clone())
        .w_full()
        .gap(8.)
        .padding(13.)
        .radius(8.)
        .border(1., p.border)
        .child(
            text(title)
                .font(TextStyle::new(14., 500.).lh(20.))
                .color(p.foreground)
                .role("heading"),
        )
        .child(small(
            "We can’t tell which files this touched. A passing command doesn’t prove the tests passed.",
            p.muted,
        ));
    if row.gap {
        out = out.child(small("Earlier activity is missing.", p.foreground));
    }
    if turns.is_empty() {
        out = out.child(small(
            "No tool or command evidence available.",
            p.foreground,
        ));
    }
    let mut foot = rune::row()
        .w_full()
        .items_center()
        .flex_wrap()
        .gap(4.)
        .child(small("Catalyst hasn’t confirmed these yet.", p.muted));
    foot = if row.session_ref.is_some() {
        foot.child(
            Button::new("See what Catalyst checked")
                .variant(ButtonVariant::Ghost)
                .control_size(ControlSize::Small)
                .label_with(move |_, _| label("See what Catalyst checked", 14., 500., p.primary))
                .on_press(|s: &mut Desktop| {
                    super::close(s);
                    receipts::open(s);
                })
                .build(k)
                .key("review-receipts")
                .press_on_return(),
        )
    } else {
        foot.child(small(
            "Available once Catalyst has recorded this chat.",
            p.muted,
        ))
    };
    out.child(list).child(foot)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn event(sequence: u64, kind: &str, detail: Value) -> store::Event {
        serde_json::from_value(
            json!({"run":"r","generation":1,"turn":"t","sequence":sequence,
            "type":kind,"text":"","detail":detail}),
        )
        .unwrap()
    }
    #[test]
    fn steps_belong_together_only_by_the_agents_own_link() {
        let start = event(1, "toolStart", json!({"kind":"toolProposal","toolId":"a"}));
        let end = |sequence, tool: &str| {
            event(
                sequence,
                "toolResult",
                json!({"kind":"toolOutcome","toolId":tool,"proposalSequence":1,"status":"completed"}),
            )
        };
        let (one, other, two) = (end(2, "a"), end(3, "b"), end(4, "a"));
        let titles = |events: &[&store::Event]| -> Vec<String> {
            events.iter().map(|e| title(e, events, "Codex")).collect()
        };
        assert_eq!(
            titles(&[&start, &one]),
            ["Proposed action", "Codex said completed for #1"]
        );
        assert_eq!(
            titles(&[&start, &other]),
            ["Proposed action · Outcome unknown", "Codex said completed"]
        );
        assert_eq!(
            titles(&[&start, &one, &two]),
            [
                "Proposed action · Conflicting results",
                "Codex said completed",
                "Codex said completed"
            ]
        );
    }
}
