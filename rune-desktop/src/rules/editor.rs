use super::*;
use rune::{Key, TextStyle};
use rune_kit::{Switch, TextArea};

fn field(title: &str, control: El, p: Palette, k: &Kit) -> El {
    col()
        .w_full()
        .gap(6.)
        .role("group")
        .label(title)
        .child(
            text(title.to_owned())
                .font(k.ty.ui_medium)
                .color(p.foreground),
        )
        .child(control)
}
fn hint(value: impl Into<String>, p: Palette, k: &Kit) -> El {
    text(value.into())
        .font(k.ty.ui.lh(21.))
        .color(p.muted)
        .wrap()
}
fn note(value: impl Into<String>, p: Palette, k: &Kit) -> El {
    text(value.into())
        .font(k.ty.small.lh(18.))
        .color(p.muted)
        .wrap()
}
fn segmented(d: &Draft, scope: bool, p: Palette, k: &Kit) -> El {
    let mut options = if scope {
        vec![
            (0, "All projects", "rule-personal"),
            (1, "This project", "rule-project-scope"),
        ]
    } else if d.full {
        vec![
            (2, "Block", "rule-block"),
            (1, "Ask", "rule-ask"),
            (0, "Warn", "rule-warn"),
        ]
    } else {
        vec![
            (0, "Warn", "rule-warn"),
            (1, "Ask", "rule-ask"),
            (2, "Block", "rule-block"),
        ]
    };
    if !scope
        && d.original
            .as_ref()
            .is_some_and(|r| r["on_violation_written"] == "approve")
    {
        options.push((3, "Approval required", "rule-approve"))
    }
    let title = if scope {
        "Applies to"
    } else if d.full {
        "What happens"
    } else {
        "When it matches"
    };
    let mut group = row()
        .gap(2.)
        .padding(3.)
        .h(38.)
        .items_center()
        .radius(8.)
        .fill(p.sunken)
        .border(1., p.border)
        .focus_group()
        .role("radiogroup")
        .label(title);
    for (idx, caption, key) in options {
        if !scope && d.judged() && !d.selector.transfer() && idx >= 2 && d.mode != idx {
            continue;
        }
        let selected = if scope {
            idx == usize::from(!d.personal)
        } else {
            idx == d.mode
        };
        let disabled = d.busy()
            || d.recheck
            || (scope && d.original.is_some())
            || (!scope && d.selector.transfer() && idx != 1);
        let mut choice = row()
            .role("radio")
            .label(caption)
            .key(key)
            .focus_selected(selected)
            .checked(selected)
            .disabled(disabled)
            .focusable(!disabled)
            .press_on_return()
            .focus_ring(2., -2., p.ring)
            .h(32.)
            .px(12.)
            .radius(6.)
            .center()
            .child(
                text(caption)
                    .font(TextStyle::new(14., 600.).lh(20.))
                    .color(if selected { p.foreground } else { p.muted })
                    .opacity(if disabled { 0.5 } else { 1. }),
            );
        if selected {
            choice = choice
                .fill(p.card)
                .shadow(1., 2., rune::Color::BLACK.alpha(0.05))
        }
        if !disabled {
            choice = choice.on_press(move |s: &mut Desktop| {
                if let Some(d) = draft::active_mut(s)
                    && !d.busy()
                    && !d.recheck
                {
                    if scope {
                        d.personal = idx == 0
                    } else {
                        d.mode = idx
                    }
                    d.invalidate();
                }
            })
        }
        group = group.child(choice);
    }
    col()
        .gap(6.)
        .child(text(title).font(k.ty.ui_medium).color(p.foreground))
        .child(row().child(group))
}
fn secondary(k: &Kit, caption: &str, action: fn(&mut Desktop), key: &'static str) -> El {
    dialog_button(k, caption, |b| b.on_press(action))
        .key(key)
        .press_on_return()
}
fn primary(s: &Desktop, d: &Draft, p: Palette, k: &Kit) -> El {
    let title = if d.busy() {
        if d.full && d.review.is_none() {
            "Checking…"
        } else {
            "Saving…"
        }
    } else if !d.full {
        "Save rule"
    } else if d.review.is_some() {
        "Confirm"
    } else {
        d.title()
    };
    let busy = d.busy();
    let mut action = Button::new(title)
        .variant(ButtonVariant::Ghost)
        .disabled(!can_write(s) || d.busy() || !d.valid())
        .label_with(move |font, _| {
            let words = text(title).font(font).color(p.primary_text);
            if !busy {
                return words;
            }
            row()
                .items_center()
                .gap(8.)
                .child(crate::shell::spinner(16., p.primary_text))
                .child(words)
        })
        .on_press(draft::submit)
        .build(k)
        .fill(p.primary)
        .h(36.)
        .px(16.)
        .press_on_return()
        .key(if d.full { "rule-confirm" } else { "rule-save" });
    if !can_write(s) {
        action = action.help("Saving requires an editable simulator project.")
    }
    action
}
pub(super) fn inline(s: &Desktop, d: &Draft, p: Palette, k: &Kit) -> El {
    let input = TextInput::new(&d.text)
        .width(None)
        .label("Rule")
        .placeholder("Ask me before changing the database structure.")
        .height(36.)
        .read_only(d.busy())
        .on_edit(|s: &mut Desktop| &mut draft::active_mut(s).expect("mounted rule form").text)
        .on_key(|s: &mut Desktop, event, _| {
            if event.key == Key::Enter {
                draft::submit(s);
                true
            } else {
                false
            }
        })
        .build(&crate::theme::form_fields(k, p))
        .key("rule-editor-text")
        .w_full()
        .border(1., p.input)
        .fill(crate::theme::control_on_card(k))
        .autofocus();
    let reminder = if d.mode == 2 {
        "Block rules start in testing: Catalyst records what they would stop until you activate them."
    } else {
        "Warn and Ask rules apply from the moment you save them."
    };
    let mut fields=col().w_full().role("form").label("Add rule").px(24.).py(16.).gap(12.)
        .child(input)
        .child(col().gap(8.).items_start().child(segmented(d,true,p,k)).child(segmented(d,false,p,k)))
        .child(text(format!("Warn: the agent is told and carries on. Ask: the action waits for you. Block: the action is stopped. {reminder}")).font(k.ty.small.lh(18.)).color(p.muted).wrap());
    if let Some(err) = &d.error {
        fields = fields.child(label(err, 14., 500., p.danger.fg).role("alert").wrap())
    }
    let more = link("Open in full editor…", p, |s| {
        if let Some(d) = draft::active_mut(s)
            && !d.busy()
        {
            d.full = true;
            d.invalidate()
        }
    })
    .key("rule-full");
    fields = fields.child(
        row()
            .w_full()
            .items_center()
            .gap(12.)
            .flex_wrap()
            .child(primary(s, d, p, k))
            .child(secondary(k, "Cancel", draft::cancel, "rule-cancel"))
            .child(el().grow(1.))
            .child(more),
    );
    card("Add rule", p, None).child(line(p)).child(fields)
}

fn policy(rule: &Value, p: Palette, k: &Kit) -> El {
    let mut body = row()
        .items_center()
        .gap(12.)
        .child(text("Now").font(k.ty.ui_medium).color(p.foreground))
        .child(toned(val(rule, "status"), p.neutral));
    let mode = if rule["on_violation"] == "approve" {
        "Approval required"
    } else if response(rule) == "Reminder" {
        "Ask"
    } else {
        response(rule)
    };
    if !mode.is_empty() {
        body = body.child(badge(mode, p))
    }
    let mut result = col().gap(8.).child(body);
    if let Some(f) = rule["failure_behavior"].as_str().filter(|v| !v.is_empty()) {
        result = result.child(note(format!("When unavailable: {f}"), p, k))
    }
    if let Some(words) = rule["note"].as_str().filter(|v| !v.is_empty()) {
        result = result.child(note(words, p, k))
    }
    result
}

fn full(s: &Desktop, d: &Draft, p: Palette, k: &Kit, layers: &mut Vec<El>) -> El {
    let mut menus = Vec::new();
    let topic = "What should your agents never do?";
    let area = TextArea::new(&d.text)
        .label(topic)
        .placeholder("For example: Never commit .env files")
        .width(None)
        .wrap_anywhere()
        .read_only(d.recheck)
        .on_edit(|s: &mut Desktop| &mut draft::active_mut(s).expect("mounted rule").text)
        .on_change(|s: &mut Desktop, _| {
            if let Some(d) = draft::active_mut(s) {
                d.invalidate();
                d.corrections.clear()
            }
        });
    let input = d.size.field(area, "rule-text", k.ty.ui, p, k, |s| {
        draft::active_mut(s).map(|d| &mut d.size)
    });
    let files = "Only for these files (optional)";
    let fields = crate::theme::form_fields(k, p);
    let paths = TextInput::new(&d.paths)
        .label(files)
        .text_style(k.ty.ui.mono())
        .width(None)
        .height(36.)
        .placeholder("desktop/**/*.tsx")
        .read_only(d.recheck)
        .on_edit(|s: &mut Desktop| &mut draft::active_mut(s).expect("mounted rule").paths)
        .on_change(|s: &mut Desktop, _| {
            if let Some(d) = draft::active_mut(s) {
                d.invalidate();
                d.corrections.clear()
            }
        })
        .build(&fields)
        .w_full()
        .key("rule-paths")
        .border(1., p.input)
        .fill(crate::theme::control_on_card(k));
    let scopes = ["All projects", "This project"];
    let scope = Select::new("editor-scope", &scopes)
        .label("Applies to")
        .appearance(SelectAppearance::Field)
        .current(Some(scopes[usize::from(!d.personal)]))
        .open(d.scope_open)
        .fill()
        .menu_width(590.)
        .disabled(d.original.is_some() || (d.busy() && d.review.is_some()))
        .on_toggle(|s: &mut Desktop| {
            if let Some(d) = draft::active_mut(s) {
                d.scope_open = !d.scope_open
            }
        })
        .on_close(|s: &mut Desktop| {
            if let Some(d) = draft::active_mut(s) {
                d.scope_open = false
            }
        })
        .on_choose(|s: &mut Desktop, label, _| {
            if let Some(d) = draft::active_mut(s)
                && d.original.is_none()
            {
                d.personal = label == "All projects";
                d.scope_open = false;
                d.invalidate()
            }
        })
        .build(k, &mut menus);
    let scope = crate::theme::form_select(scope, k);
    let mut form=col().w_full().gap(16.)
        .child(field(topic,input,p,k).child(hint("Catalyst’s model turns your rule into a check. The preview uses what’s already been recorded.",p,k)))
        .child(field(files,paths,p,k).child(hint("File or folder names, separated by commas. Use * to match any name.",p,k)))
        .child(selector::view(s,d,p,k)).child(field("Applies to",scope,p,k));
    if let Some(saved) = &d.original {
        form = form.child(policy(saved, p, k))
    }
    let mut message = if d.selector.transfer() {
        "Only a person can approve a paused payment. An agent can’t approve it.".to_owned()
    } else {
        ["Show a warning and let the action continue.","Pause the action until you decide. If you let your agent decide, it can answer instead.","Stop the action. No retry can be approved.","Paused until someone approves it."][d.mode].to_owned()
    };
    if d.softened {
        message = format!("This rule needs judgement, so Block changed to Ask. {message}")
    }
    if d.judged() && !d.selector.transfer() {
        message.push_str(
            " This rule needs judgement and we could get it wrong, so it can’t block on its own.",
        )
    }
    form = form.child(segmented(d, false, p, k).child(hint(message, p, k)));
    if d.mode == 2 && d.original.is_none() && !d.selector.transfer() {
        form=form.child(col().gap(4.).child(row().items_center().gap(8.)
            .child(Switch::new(d.enforce).flat().control_size(ControlSize::Small).label("Activate now").hide_label().disabled(d.busy())
                .on_toggle(|s:&mut Desktop|if let Some(d)=draft::active_mut(s){d.enforce = !d.enforce;d.invalidate()})
                .build(k).key("rule-enforce"))
            .child(text("Activate now").font(k.ty.ui).color(p.foreground)))
            .child(note(if d.enforce{"Matching actions are stopped as soon as you save."}else{"Nothing is stopped yet. Catalyst records what the rule would have stopped until you choose Activate rule."},p,k)));
    }
    form = form.children(setting::view(s, d, p, k));
    if let Some(err) = &d.error {
        form = form.child(label(err, 14., 500., p.danger.fg).role("alert").wrap())
    }
    if d.review.is_some() {
        form = form.child(check::view(s, d, p, k))
    }
    let mut buttons = row()
        .px(25.)
        .pt(20.)
        .pb(25.)
        .gap(8.)
        .w_full()
        .items_center()
        .justify_end();
    if d.original.is_some() && !d.recheck {
        buttons = buttons
            .child(
                tinted_button(k, "Delete…", Some(p.error_ink), |b| {
                    b.disabled(!can_write(s)).on_press(|s: &mut Desktop| {
                        if !can_write(s) {
                            return;
                        }
                        if let Some(d) = draft::active_mut(s)
                            && let Some(rule) = d.original.clone()
                        {
                            s.rules.deleting = Some((d.repo.clone(), rule));
                            draft::cancel(s)
                        }
                    })
                })
                .h(36.)
                .px(16.)
                .key("rule-editor-delete")
                .press_on_return(),
            )
            .child(el().grow(1.))
    }
    buttons = buttons
        .child(secondary(k, "Cancel", draft::cancel, "rule-editor-cancel"))
        .child(primary(s, d, p, k));
    let title = d.title();
    let dialog = col()
        .key("rule-editor")
        .role("dialog")
        .label(title)
        .modal(true, draft::cancel)
        .w_full()
        .max_w(640.)
        .min_h(0.)
        .shrink()
        .radius(16.)
        .fill(p.card)
        .border(1., p.border)
        .shadow(8., 18., rune::Color::BLACK.alpha(0.1))
        .child(
            text(title)
                .font(TextStyle::new(18., 600.).mono().lh(28.))
                .color(p.foreground)
                .role("heading")
                .px(25.)
                .pt(25.)
                .pb(16.),
        )
        .child(
            col()
                .key("rule-editor-body")
                .w_full()
                .min_h(0.)
                .shrink()
                .px(25.)
                .scroll(ScrollSpec {
                    stick_bottom: false,
                })
                .child(form),
        )
        .child(buttons);
    layers.extend(menus);
    crate::shell::dialog_layer(dialog, p)
}

pub(super) fn overlay(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    if let Some((_, rule)) = &s.rules.deleting {
        let close = |s: &mut Desktop| {
            s.rules.deleting = None;
            s.rules.error = None;
        };
        static TRASH: rune::Icon =
            rune::Icon::svg("trash-2", include_str!("../../assets/trash-2.svg"));
        let mut body = col()
            .w_full()
            .max_w(512.)
            .min_h(0.)
            .shrink()
            .scroll(ScrollSpec {
                stick_bottom: false,
            })
            .shadow(8., 18., rune::Color::BLACK.alpha(0.1))
            .padding(25.)
            .gap(16.)
            .radius(16.)
            .fill(p.card)
            .border(1., p.border)
            .role("alertdialog")
            .modal_trap()
            .label("Delete this rule?")
            .child(
                el().size(40., 40.)
                    .fill(p.error_surface)
                    .radius(10.)
                    .center()
                    .child(rune::icon(&TRASH, 20.).color(p.destructive)),
            )
            .child(
                text("Delete this rule?")
                    .font(TextStyle::new(18., 600.).mono().lh(28.))
                    .color(p.foreground)
                    .role("heading"),
            )
            .child(
                text(rule_text(rule).to_owned())
                    .font(k.ty.ui)
                    .color(p.foreground)
                    .wrap_anywhere(),
            )
            .child(
                text("Catalyst will stop checking it.")
                    .font(k.ty.ui)
                    .color(p.secondary_text)
                    .wrap(),
            );
        if let Some(msg) = &s.rules.error {
            body = body.child(label(msg, 14., 500., p.danger.fg).role("alert").wrap())
        }
        let controls = row()
            .pt(4.)
            .justify_end()
            .gap(8.)
            .w_full()
            .child(secondary(k, "Keep rule", close, "rule-keep").autofocus());
        let controls = controls.child(
            Button::new("Delete rule")
                .variant(ButtonVariant::Ghost)
                .disabled(!can_write(s) || s.changes.busy(actions::REMOVE))
                .label_with(move |font, _| text("Delete rule").font(font).color(rune::Color::WHITE))
                .on_press(actions::delete)
                .build(k)
                .fill(crate::theme::destructive_fill(k, p))
                .key("rule-remove")
                .press_on_return(),
        );
        layers.push(crate::shell::dialog_layer(body.child(controls), p));
        return;
    }
    if let Some(d) = current(s)
        .and_then(|root| s.rules.drafts.get(root))
        .filter(|d| d.full)
    {
        let mut menus = Vec::new();
        layers.push(full(s, d, p, k, &mut menus));
        layers.extend(menus);
    }
}
