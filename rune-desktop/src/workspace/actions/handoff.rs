use super::*;

pub(super) fn candidates<'a>(s: &'a Desktop, doc: &Value) -> Vec<&'a Value> {
    let project = field(doc, "project_root");
    let read = s.workspace.action.as_ref().and_then(|d| d.chats.as_ref());
    read.or_else(|| s.recorded(&["session", "list", "--all"]))
        .into_iter()
        .flat_map(|list| array(&list["sessions"]))
        .filter(|r| {
            !project.is_empty()
                && field(r, "project_root") == project
                && !archived(r)
                && !field(r, "session_id").is_empty()
                && r["session_id"] != doc["session_id"]
        })
        .collect()
}

fn caption(s: &Desktop, item: &Value) -> String {
    let line = field(&item["goal"], "text")
        .lines()
        .next()
        .unwrap_or_default()
        .trim();
    let goal = if line.is_empty() {
        "No goal yet".to_owned()
    } else if line.chars().count() > 60 {
        format!("{}…", line.chars().take(57).collect::<String>())
    } else {
        line.to_owned()
    };
    format!(
        "{goal} · {} · {}",
        crate::pages::provider(field(item, "tool")),
        crate::history::time(s, field(item, "updated_at"), true)
    )
}

fn picker(
    s: &Desktop,
    rows: &[&Value],
    form: &Dialog,
    p: Palette,
    k: &Kit,
    layers: &mut Vec<El>,
) -> El {
    if rows.is_empty() {
        let note = if s.recorded(&["session", "list", "--all"]).is_some() {
            "There’s no other chat in this project yet. Start one, then hand this task to it."
        } else {
            "Couldn’t load other chats."
        };
        return label(note, 14., 400., p.muted).wrap();
    }
    let mut menu = rune_kit::Menu::new("handoff-target")
        .label("Hand over to")
        .open(form.picker)
        .on_close(|s: &mut Desktop| {
            if let Some(a) = &mut s.workspace.action {
                a.picker = false
            }
        });
    let mut current = String::new();
    for item in std::iter::once(None).chain(rows.iter().copied().map(Some)) {
        let id = item.map(|v| field(v, "session_id").to_owned());
        let name = item
            .map(|v| caption(s, v))
            .unwrap_or_else(|| "Choose a chat".into());
        let selected = form.to == id;
        if selected {
            current = name.clone();
        }
        menu = menu.item(
            rune_kit::MenuItem::new(name)
                .key(format!(
                    "handoff-option-{}",
                    id.as_deref().unwrap_or_default()
                ))
                .checked(selected)
                .on_select(move |s: &mut Desktop| {
                    if let Some(a) = &mut s.workspace.action {
                        a.to = id.clone();
                        a.picker = false;
                    }
                }),
        );
    }
    let trigger = bar("handoff-choose".into(), "Hand over to", p, |s| {
        if let Some(a) = &mut s.workspace.action {
            a.picker = !a.picker;
        }
    })
    .role("combobox")
    .expanded(form.picker)
    .h(32.)
    .min_w(50.)
    .shrink()
    .px(12.)
    .gap(8.)
    .fill(crate::theme::control_on_card(k))
    .border(1., p.input)
    .child(
        text(current)
            .font(k.ty.ui)
            .color(p.foreground)
            .min_w(0.)
            .shrink()
            .truncate(),
    )
    .child(crate::branding::lucide("select-arrow", 16., p.muted));
    let mut popup = k.clone();
    popup.metrics.popup_row = Some(rune_kit::PopupRowMetrics {
        height: 32.,
        radius: 6.,
    });
    row()
        .w_full()
        .child(menu.trigger(trigger).build(&popup, layers))
}

fn result(receipt: &Value, rows: &[&Value], p: Palette) -> El {
    let name = rows
        .iter()
        .find(|r| r["session_id"] == receipt["to"])
        .map(|r| crate::pages::provider(field(r, "tool")))
        .unwrap_or("The other session");
    let mut out = col().key("handoff-result").w_full().gap(16.).child(
        label(
            format!("{name} will pick it up on its next prompt."),
            14.,
            400.,
            p.foreground,
        )
        .wrap(),
    );
    let note = |value: String| {
        text(value)
            .color(p.muted)
            .font(TextStyle::new(12., 400.).lh(18.))
            .wrap_anywhere()
    };
    let goal = field(receipt, "goal");
    if receipt["goal_set"] == true && !goal.is_empty() {
        out = out.child(note(format!("Its goal is now: {goal}")));
    }
    let kept = field(receipt, "kept_goal");
    if !kept.is_empty() {
        out = out.child(note(format!("It kept the goal it already had: {kept}")));
    }
    let n = array(&receipt["added"]).len();
    let noun = if n == 1 {
        "restriction"
    } else {
        "restrictions"
    };
    let mut summary = format!("{n} {noun} added");
    if let Some(count) = receipt["already"].as_u64().filter(|v| *v > 0) {
        summary.push_str(&format!(", {count} already there"));
    }
    out.child(note(format!("{summary}.")))
}

pub(super) fn view(
    s: &Desktop,
    doc: &Value,
    form: &Dialog,
    p: Palette,
    k: &Kit,
    layers: &mut Vec<El>,
) -> El {
    let rows = candidates(s, doc);
    if let Some(receipt) = &form.receipt {
        return result(receipt, &rows, p);
    }
    let goal = field(&doc["goal"], "text").trim();
    let summary = if goal.is_empty() || doc["goal"]["status"] == "released" {
        "No goal yet.".to_owned()
    } else {
        format!("The goal: {goal}. A goal the other chat already has stays.")
    };
    let rules = match array(&doc["constraints"])
        .iter()
        .filter(|r| r["released"] != true)
        .count()
    {
        0 => "No rules".to_owned(),
        1 => "1 rule".to_owned(),
        n => format!("{n} rules"),
    };
    let bullet = |value: String| {
        row()
            .w_full()
            .child(text(" •").w(20.).font(k.ty.ui).color(p.foreground))
            .child(
                text(value)
                    .font(k.ty.ui)
                    .color(p.foreground)
                    .min_w(0.)
                    .shrink()
                    .wrap_anywhere(),
            )
    };
    let heading = |name: &'static str| {
        text(name)
            .font(TextStyle::new(14., 500.).lh(20.))
            .color(p.foreground)
    };
    let mut details = col().w_full().gap(8.).child(
        bar("handoff-details".into(), "Details", p, |s| {
            if let Some(a) = &mut s.workspace.action {
                a.show_details = !a.show_details;
            }
        })
        .expanded(form.show_details)
        .h(32.)
        .gap(6.)
        .child(crate::branding::lucide(
            if form.show_details {
                "chevron-down"
            } else {
                "chevron-right"
            },
            16.,
            p.secondary_text,
        ))
        .child(label("Details", 14., 600., p.secondary_text)),
    );
    if form.show_details {
        const LEAD: &str = "For the terminal: ";
        let command = format!(
            "{LEAD}openbox session handoff --from {} --to {}",
            field(doc, "session_id"),
            form.to.as_deref().unwrap_or("<session>")
        );
        let code = rune::Span::new(LEAD.len(), command.len()).mono();
        details = details.child(
            text(command)
                .spans(vec![code])
                .font(TextStyle::new(12., 400.).lh(18.))
                .color(p.muted)
                .wrap_anywhere(),
        );
    }
    col()
        .w_full()
        .gap(12.)
        .child(picker(s, &rows, form, p, k, layers))
        .child(
            col()
                .w_full()
                .gap(4.)
                .child(heading("Carries over"))
                .child(col().w_full().child(bullet(summary)).child(bullet(rules))),
        )
        .child(
            col().w_full().gap(4.).child(heading("Stays behind")).child(
                text("The full chat, sign-ins, approvals and protected files.")
                    .font(k.ty.ui)
                    .color(p.muted)
                    .wrap(),
            ),
        )
        .child(details)
}
