use super::*;

pub(super) fn tool_label(item: &Value) -> String {
    let tool = item["tool"]
        .as_str()
        .unwrap_or_else(|| field(item, "title"));
    match tool {
        "mcp__ccd_turn__update_plan" => return "Task list".into(),
        "mcp__ccd_turn__wrap_up" => return "Wrap-up note".into(),
        _ => {}
    }
    if let Some((server, action)) = tool.strip_prefix("mcp__").and_then(|s| s.split_once("__"))
        && !server.is_empty()
        && !action.is_empty()
    {
        let name = if server.starts_with("ccd_") {
            "Claude app".into()
        } else {
            server
                .strip_prefix("claude_ai_")
                .unwrap_or(server)
                .replace('_', " ")
        };
        return format!("{name} · {action}");
    }
    tool.into()
}

pub(super) fn reason(reason: &str, agent: &str) -> String {
    match reason {
        "pending_question" => "a question to you was still open".into(),
        "pending_ask" => "an approval request was still open".into(),
        "stop_hook_active" => format!("{agent} was already finishing after an earlier stop"),
        "state_error" => "Catalyst couldn’t tell whether it had been reviewed".into(),
        _ => reason.replace('_', " "),
    }
}

pub(super) fn counts(items: &[Value]) -> [usize; 3] {
    let mut result = [0; 3];
    for item in items.iter().filter(|i| i["kind"] == "tool") {
        match field(item, "status") {
            "allowed" | "ok" => result[0] += 1,
            "warning" => result[1] += 1,
            "blocked" | "halted" | "held" => result[2] += 1,
            _ => {}
        }
    }
    result
}

/// The top of the checks panel: its name and the button that closes it.
pub(super) fn head(p: Palette, wide: bool, close: fn(&mut Desktop, &mut Tx)) -> El {
    let dismiss = row()
        .size(24., 24.)
        .key("close-checks")
        .focusable(true)
        .press_on_return()
        .role("button")
        .label("Close checks")
        .focus_ring(2., 0., p.ring)
        .hover_fill(p.hover)
        .on_press_tx(close)
        .radius(6.)
        .center()
        .child(crate::branding::lucide("x", 16., p.foreground.alpha(0.7)));
    let head = row()
        .w_full()
        .items_center()
        .pl(16.)
        .pr(12.)
        .child(heading("Checks", p).grow(1.))
        .child(dismiss);
    if wide {
        head.h(56.)
    } else {
        // Its first line stands 16 points down and 8 above the tabs.
        head.h(44.).pt(8.)
    }
}
/// A part's name, with how many things it holds.
pub(super) fn section(name: &str, count: Option<usize>, p: Palette) -> El {
    let mut title = row().gap(6.).items_center().child(heading(name, p));
    if let Some(n) = count {
        title = title.child(
            text(n.to_string())
                .font(TextStyle::new(12., 500.).lh(18.))
                .color(p.muted),
        );
    }
    title
}
/// A way out of the panel: words in the brand ink, without a box.
pub(super) fn way(
    k: &Kit,
    p: Palette,
    name: &'static str,
    key: &str,
    enabled: bool,
    press: impl Fn(&mut Desktop) + 'static,
) -> El {
    let font = k.ty.ui_medium;
    let link = Button::new(name)
        .variant(ButtonVariant::Ghost)
        .control_size(ControlSize::Small)
        .disabled(!enabled)
        .label_with(move |_, _| text(name).font(font).color(p.primary))
        .on_press(press)
        .build(k)
        .px(0.)
        .hover(rune::Color::TRANSPARENT)
        .key(key.to_owned())
        .press_on_return();
    row().child(link)
}
/// The chat's goal, with a way to change it where the chat allows one.
pub(super) fn goal_card(goal: &Value, edit: Option<El>, p: Palette) -> El {
    let words = field(goal, "text");
    let line = |value: &str, size: f32, weight: f32, ink| {
        text(value.to_owned())
            .font(TextStyle::new(size, weight).lh(if size < 14. { 18. } else { 20. }))
            .color(ink)
            .wrap_anywhere()
    };
    let mut lines = col()
        .grow(1.)
        .min_w(0.)
        .shrink()
        .gap(2.)
        .child(line("Main goal", 12., 600., p.muted))
        .child(line(
            if words.is_empty() {
                "No goal recorded"
            } else {
                words
            },
            14.,
            400.,
            p.foreground,
        ));
    if !words.is_empty() {
        let from = if goal["op"] == "set" || goal["source"] == "desktop" {
            "You edited this goal"
        } else {
            "From your first message"
        };
        lines = lines.child(line(from, 12., 400., p.muted));
    }
    row()
        .w_full()
        .gap(8.)
        .items_start()
        .padding(13.)
        .radius(10.)
        .border(1., p.border)
        .fill(p.card)
        .child(lines)
        .children(edit)
}
/// How many actions Catalyst allowed, warned about and stopped.
pub(super) fn tiles(counts: [usize; 3], p: Palette) -> El {
    let mut tiles = row().gap(8.).w_full();
    for ((name, fill, ink), n) in [
        ("Allowed", p.success_surface, p.success_ink),
        ("Warned", p.warning_surface, p.warning_ink),
        ("Stopped", p.error_surface, p.error_ink),
    ]
    .into_iter()
    .zip(counts)
    {
        tiles = tiles.child(
            col()
                .w(0.)
                .min_w(0.)
                .grow(1.)
                .radius(10.)
                .px(12.)
                .py(8.)
                .fill(fill)
                .child(
                    text(n.to_string())
                        .font(TextStyle::new(18., 600.).mono().lh(28.))
                        .color(ink),
                )
                .child(
                    text(name)
                        .font(TextStyle::new(12., 500.).lh(18.))
                        .color(ink),
                ),
        );
    }
    tiles
}
pub(super) fn actions_head(p: Palette, k: &Kit) -> El {
    row()
        .w_full()
        .items_center()
        .child(heading("Checked actions", p).grow(1.))
        .child(text("Oldest first").font(k.ty.small.lh(18.)).color(p.muted))
}
/// What the chat has cost so far, or why there is no figure.
pub(super) fn cost(k: &Kit, p: Palette, words: &str, figure: bool, key: &str) -> El {
    let value = text(words.to_owned()).key(key.to_owned()).wrap();
    col()
        .w_full()
        .gap(8.)
        .child(
            row()
                .w_full()
                .items_center()
                .child(heading("Estimated cost", p).grow(1.))
                .child(crate::shell::quiet_button(k, "Open in Costs", |b| {
                    b.on_press(|s: &mut Desktop| s.go(crate::Section::Costs))
                })),
        )
        .child(if figure {
            value
                .font(TextStyle::new(24., 600.).mono().lh(32.))
                .color(p.foreground)
        } else {
            value.font(k.ty.ui).color(p.muted)
        })
}
pub(super) fn changes(k: &Kit, p: Palette, open: El) -> El {
    col().w_full().gap(8.).child(row().child(open)).child(
        text("Estimates depend on recorded usage and rates.")
            .font(k.ty.small.lh(18.))
            .color(p.muted)
            .wrap(),
    )
}
/// The latest page of the chat's checked actions, oldest first.
pub(super) fn actions(s: &Desktop, doc: &Value, p: Palette, k: &Kit) -> El {
    let mut list = col().w_full();
    let Some(record) = s.docs.get("timeline") else {
        return list;
    };
    let Some(items) = timeline_items(record, reference(doc)) else {
        return list;
    };
    let agent = timeline_view::agent(s, reference(doc));
    let size = record["page"]["size"].as_u64().unwrap_or(25) as usize;
    let latest = &items[items.len().saturating_sub(size)..];
    let tools: Vec<_> = latest.iter().filter(|i| i["kind"] == "tool").collect();
    if tools.is_empty() {
        return list.child(
            text("Checked actions appear here.")
                .font(k.ty.ui)
                .color(p.muted),
        );
    }
    for (i, item) in tools.into_iter().enumerate() {
        let action = timeline_log::Action::new(item, agent, field(doc, "project_root"));
        let (caption, tone) = match &action.status {
            Some(status) if field(item, "status") != "ok" => {
                (status.label.clone(), timeline_view::tone(p, status.tone))
            }
            _ => ("Allowed".to_owned(), p.success),
        };
        let mut name = action.label.clone();
        let mut spans = Vec::new();
        if !action.target.is_empty() {
            name.push_str("  ");
            let from = name.len();
            name.push_str(&action.target);
            spans.push(
                rune::Span::new(from, name.len())
                    .mono()
                    .size(12.)
                    .color(p.muted),
            );
        }
        let mut result = row()
            .items_center()
            .flex_wrap()
            .gap(6.)
            .child(crate::shell::badge(caption, tone, k));
        if let Some(words) = execution(item) {
            result = result.child(text(words).font(k.ty.small.lh(18.)).color(p.muted));
        }
        if i > 0 {
            list = list.child(el().w_full().h(1.).fill(p.border));
        }
        list = list.child(
            row()
                .key(format!("checked-{}", action.id()))
                .w_full()
                .gap(12.)
                .py(8.)
                .child(
                    text(crate::history::time(s, action.at(), false))
                        .font(k.ty.small.lh(18.))
                        .color(p.muted)
                        .w(48.)
                        .pt(2.)
                        .wrap(),
                )
                .child(
                    col()
                        .grow(1.)
                        .min_w(0.)
                        .shrink()
                        .gap(4.)
                        .child(
                            text(name)
                                .font(k.ty.ui_medium)
                                .color(p.foreground)
                                .spans(spans)
                                .wrap_anywhere(),
                        )
                        .child(result),
                ),
        );
    }
    list
}

/// What Catalyst decided about the latest page of the chat's actions.
pub(super) fn in_this_chat(s: &Desktop, chat: &str, p: Palette) -> El {
    let out = col()
        .w_full()
        .gap(8.)
        .child(section("Checks in this chat", None, p));
    let small = |words: String| label(words, 12., 400., p.muted).wrap();
    let read = s
        .docs
        .get("timeline")
        .and_then(|doc| Some((doc, timeline_items(doc, chat)?)));
    let Some((doc, items)) = read else {
        return out.child(small(
            if s.loading {
                "Checking timeline…"
            } else {
                "Couldn’t load this chat’s checks."
            }
            .into(),
        ));
    };
    // The panel counts the latest page even when history has been extended.
    let size = doc["page"]["size"].as_u64().unwrap_or(25) as usize;
    let latest = &items[items.len().saturating_sub(size)..];
    let out = out.child(tiles(counts(latest), p));
    if items.len() > size || !field(&doc["page"], "previous_cursor").is_empty() {
        let n = latest.iter().filter(|i| i["kind"] == "tool").count();
        return out.child(small(format!("From the latest {n} actions.")));
    }
    out
}

/// What the list says about a chat whose own record could not be read.
pub(super) fn goal(s: &Desktop, session: &Value, p: Palette) -> El {
    let goal = &session["goal"];
    let count = usize::from(!field(goal, "text").is_empty());
    let mut panel = col()
        .gap(20.)
        .w_full()
        .child(
            col()
                .w_full()
                .gap(8.)
                .child(section("Goals", Some(count), p))
                .child(goal_card(goal, None, p)),
        )
        .child(in_this_chat(s, reference(session), p));
    if let Some(n) = session["active_constraints"].as_u64() {
        let words = if n == 0 {
            "No active rules recorded."
        } else {
            "Rule text isn’t available in this record."
        };
        panel = panel.child(
            col()
                .w_full()
                .gap(8.)
                .child(section("Rules", Some(n as usize), p))
                .child(label(words, 12., 400., p.muted).wrap()),
        );
    }
    panel
}
