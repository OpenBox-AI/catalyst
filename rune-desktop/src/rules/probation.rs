//! Review simulated interventions without ever activating a rule automatically.
use super::*;
use crate::theme::secondary_button;

const NOTE: &str = "While a rule is testing, Catalyst checks every action against it but doesn’t stop anything. Once you activate it, it stops matching actions.";

fn checked(rule: &Value) -> bool {
    matches!(val(rule, "method"), "exact" | "judged")
}

fn figures(rule: &Value) -> Option<&Value> {
    let p = &rule["probation"];
    (rule["status"] == "probation"
        && p["measured"].is_boolean()
        && p["text"].is_string()
        && p["offer"].is_boolean()
        && p["reminder"].is_boolean())
    .then_some(p)
}

pub(super) fn summary(rule: &Value) -> String {
    let Some(p) = figures(rule) else {
        return if checked(rule) {
            "Testing."
        } else {
            "Testing, and not checked yet. You can activate it once it has been."
        }
        .into();
    };
    let mut chars = val(p, "text").chars();
    let mut line = chars
        .next()
        .map(|c| c.to_uppercase().to_string())
        .unwrap_or_default();
    line.push_str(chars.as_str());
    if !line.ends_with('.') {
        line.push('.');
    }
    if p["measured"] == true {
        if p["offer"] == true {
            line.push_str(&format!(" Ready to activate: tested for 7 days on {} actions, and everything it would have stopped, you agreed with.",count(p,"evaluated")));
        } else if p["reminder"] == true {
            line.push_str(&format!(" This rule has been testing for {} days without being ready, so it still stops nothing. Activate it, edit it or delete it.",count(p,"retained_days")));
        } else if let Some(reason) = p["offer_not_measured"].as_str().filter(|s| !s.is_empty()) {
            line.push_str(&format!(" Not ready to activate yet: {reason}."));
        }
    }
    line
}

fn revision(rule: &Value) -> String {
    format!(
        "{}\0{}",
        val(rule, "rule_uid"),
        val(rule, "rule_revision_uid")
    )
}

fn notice(rule: &Value, hidden: &HashSet<String>) -> Option<bool> {
    let metrics = figures(rule)?;
    if metrics["measured"] != true {
        return None;
    }
    if metrics["offer"] == true && !hidden.contains(&revision(rule)) {
        return Some(true);
    }
    (metrics["reminder"] == true).then_some(false)
}

fn lookup<'a>(s: &'a Desktop, key: &str) -> Option<&'a Value> {
    let root = current(s)?;
    let document = doc(s, "rules");
    if !can_write(s) || !super::of_project(document, root) {
        return None;
    }
    list(&document["rules"]).iter().find(|rule| {
        rule["status"] == "probation" && editable(rule, true) && rule_key(rule, root) == key
    })
}

pub(super) fn show(s: &mut Desktop, rule: &Value) {
    let Some(root) = current(s) else { return };
    let key = rule_key(rule, root);
    if lookup(s, &key) == Some(rule) {
        s.rules.error = None;
        s.rules.probing = Some(key);
    }
}
fn close(s: &mut Desktop) {
    s.rules.probing = None;
    s.rules.error = None;
}

fn change(s: &mut Desktop, rule: &Value, action: Option<&str>) {
    let Some(root) = current(s).map(str::to_owned) else {
        return;
    };
    if lookup(s, &rule_key(rule, &root)) != Some(rule) {
        return;
    }
    let mut args = vec![
        "rules",
        if action.is_some() {
            "confirm-real"
        } else {
            "arm"
        },
        "--repo",
        &root,
    ];
    if rule["authority"] == "personal" {
        args.push("--personal");
    }
    args.push(val(rule, "label"));
    if let Some(id) = action {
        args.push(id);
    }
    let arming = action.is_none();
    s.rules.error = None;
    actions::send(s, actions::CHANGE, &args, None, move |s, answer| {
        match answer {
            Err(message) => {
                s.rules.error = Some(message);
                return;
            }
            Ok(_) if arming => close(s),
            Ok(_) => {}
        }
        actions::reread(s);
    });
}
pub(super) fn arm(s: &mut Desktop, rule: &Value) {
    if checked(rule) {
        change(s, rule, None);
    }
}

/// The developer agrees that a testing rule was right to stop this action.
pub(super) fn agree(s: &mut Desktop, action: &str) {
    if let Some(rule) = selected(s).cloned() {
        change(s, &rule, Some(action));
    }
}

pub(super) fn notices(s: &Desktop, p: Palette, k: &Kit, mut page: El) -> El {
    if !can_write(s) {
        return page;
    }
    let mut first = true;
    for rule in list(&doc(s, "rules")["rules"])
        .iter()
        .filter(|r| editable(r, true))
    {
        let Some(offered) = notice(rule, &s.rules.hidden) else {
            continue;
        };
        let mut buttons = row().gap(8.).items_center();
        let key = |base: &str| {
            if first {
                base.to_owned()
            } else {
                format!("{base}-{}", revision(rule))
            }
        };
        if offered {
            let revision = revision(rule);
            buttons = buttons.child(
                Button::new("Not now")
                    .variant(ButtonVariant::Ghost)
                    .control_size(ControlSize::Small)
                    .label_with(move |_, _| {
                        text("Not now")
                            .font(rune::TextStyle::new(14., 500.).lh(20.))
                            .color(p.foreground)
                    })
                    .on_press(move |s: &mut Desktop| {
                        s.rules.hidden.insert(revision.clone());
                    })
                    .build(k)
                    .key(key("rule-not-now")),
            );
        }
        let selected = rule.clone();
        buttons = buttons.child(
            secondary_button(k, "Review…", |b| {
                b.on_press(move |s: &mut Desktop| show(s, &selected))
            })
            .key(key("rule-offer-review")),
        );
        let (title, fill, border) = if offered {
            ("Ready to activate", p.tint_brand, p.info.border)
        } else {
            ("Still testing", p.warning_surface, p.warning.border)
        };
        let words = col()
            .grow(1.)
            .shrink()
            .min_w(0.)
            .child(
                text(title)
                    .font(rune::TextStyle::new(14., 600.).lh(20.).tracking(-0.35))
                    .color(p.foreground),
            )
            .child(
                text(rule_text(rule).to_owned())
                    .font(k.ty.ui)
                    .color(p.secondary_text)
                    .wrap_anywhere(),
            )
            .child(
                text(format!(": {}", summary(rule)))
                    .font(k.ty.ui)
                    .color(p.secondary_text)
                    .mt(4.)
                    .wrap(),
            );
        page = page.child(
            row()
                .w_full()
                .padding(17.)
                .radius(12.)
                .fill(fill)
                .border(1., border)
                .gap(12.)
                .items_start()
                .child(words)
                .child(buttons),
        );
        first = false;
    }
    page
}

pub(super) fn note(s: &Desktop, p: Palette, k: &Kit, page: El) -> El {
    if list(&doc(s, "rules")["rules"])
        .iter()
        .any(|r| r["status"] == "probation")
    {
        page.child(text(NOTE).font(k.ty.small.lh(18.)).color(p.muted).wrap())
    } else {
        page
    }
}

fn intervention(action: &Value, index: usize, p: Palette, k: &Kit) -> El {
    let at = chrono::DateTime::parse_from_rfc3339(val(action, "at"))
        .map(|date| {
            date.with_timezone(&chrono::Local)
                .format("%-m/%-d/%Y, %-I:%M:%S %p")
                .to_string()
        })
        .unwrap_or_else(|_| "Invalid Date".into());
    let mut detail = val(action, "tool").to_owned();
    if !detail.is_empty() {
        detail.push_str(" · ");
    }
    detail.push_str(if action["undecided"] == true {
        "could not decide; would have asked"
    } else {
        "would have stopped"
    });
    let control = if action["confirmed_real"] == true {
        row()
            .h(24.)
            .px(9.)
            .radius(12.)
            .border(1., p.success.border)
            .fill(p.success.bg)
            .items_center()
            .child(
                text("Confirmed")
                    .font(k.ty.small_medium)
                    .color(p.success.fg),
            )
            .key(format!("rule-confirmed-{index}"))
    } else {
        let id = val(action, "id").to_owned();
        let font = k.ty.ui_medium;
        Button::new("Should have stopped")
            .variant(ButtonVariant::Ghost)
            .control_size(ControlSize::Small)
            .label_with(move |_, _| text("Should have stopped").font(font).color(p.foreground))
            .on_press(move |s: &mut Desktop| agree(s, &id))
            .build(k)
            .key(format!("rule-real-{index}"))
    };
    row()
        .w_full()
        .py(12.)
        .gap(12.)
        .items_center()
        .child(text(at).font(k.ty.ui).color(p.foreground))
        .child(
            text(detail)
                .font(k.ty.small.lh(18.))
                .color(p.foreground)
                .grow(1.)
                .min_w(0.)
                .shrink()
                .wrap_anywhere(),
        )
        .child(control)
}

fn selected(s: &Desktop) -> Option<&Value> {
    lookup(s, s.rules.probing.as_deref()?)
}
pub(super) fn overlay(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    let Some(rule) = selected(s) else { return };
    let mut body = col()
        .w_full()
        .gap(16.)
        .px(25.)
        .shrink()
        .min_h(0.)
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .child(
            text(rule_text(rule).to_owned())
                .font(k.ty.ui)
                .color(p.foreground)
                .wrap_anywhere(),
        )
        .child(text(summary(rule)).font(k.ty.ui).color(p.foreground).wrap())
        .child(text(NOTE).font(k.ty.small.lh(18.)).color(p.muted).wrap());
    let actions = figures(rule)
        .map(|p| list(&p["actions"]))
        .unwrap_or_default();
    let mut table = col().w_full();
    let mut has_actions = false;
    for (index, action) in actions
        .iter()
        .filter(|v| !val(v, "id").is_empty() && v["at"].is_string())
        .enumerate()
    {
        table = table
            .child(line(p))
            .child(intervention(action, index, p, k));
        has_actions = true;
    }
    if has_actions {
        let system = if s.windows {
            "Windows asks you to confirm on a separate screen."
        } else {
            "macOS asks for Touch ID or your password."
        };
        let hint = format!(
            "Marking actions it should have stopped helps Catalyst decide when to suggest activating this rule. It isn’t used for anything else. {system} An agent can’t answer it."
        );
        body = body
            .child(table)
            .child(text(hint).font(k.ty.small.lh(18.)).color(p.muted).wrap());
    }
    if let Some(message) = &s.rules.error {
        body = body.child(
            text(message.clone())
                .font(k.ty.ui)
                .color(p.danger.fg)
                .wrap_anywhere()
                .role("alert"),
        );
    }
    let buttons = row()
        .w_full()
        .justify_end()
        .px(25.)
        .pt(20.)
        .pb(25.)
        .gap(8.)
        .child(
            crate::theme::dialog_button(k, "Close", |b| b.on_press(close))
                .key("rule-probation-close"),
        )
        .child(
            Button::new("Activate rule")
                .variant(ButtonVariant::Ghost)
                .label_with(move |font, _| text("Activate rule").font(font).color(p.primary_text))
                .disabled(!checked(rule) || s.changes.busy(actions::CHANGE))
                .on_press(|s: &mut Desktop| {
                    if let Some(rule) = selected(s).cloned() {
                        arm(s, &rule);
                    }
                })
                .build(k)
                .fill(p.primary)
                .hover_fill(p.primary.alpha(0.9))
                .key("rule-activate"),
        );
    layers.push(crate::shell::modal(
        "rule-testing",
        "Rule in testing",
        640.,
        close,
        body,
        buttons,
        p,
    ));
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn unreadable_results_never_prompt_activation() {
        let mut rule = json!({"status":"probation","method":"uncompiled","probation":{"measured":false,"offer":true,"reminder":true,"text":"not measured"}});
        assert_eq!(summary(&rule), "Not measured.");
        assert!(notice(&rule, &HashSet::new()).is_none());
        rule["probation"]["measured"] = json!("maybe");
        assert_eq!(
            summary(&rule),
            "Testing, and not checked yet. You can activate it once it has been."
        );
        assert!(!checked(&rule));
        assert!(notice(&rule, &HashSet::new()).is_none());
    }

    #[test]
    fn putting_off_an_offer_is_revision_specific_and_never_hides_a_reminder() {
        let mut rule = json!({"rule_uid":"r","rule_revision_uid":"one","status":"probation","method":"exact","probation":{"measured":true,"evaluated":23,"offer":true,"reminder":false,"text":"in probation"}});
        assert_eq!(notice(&rule, &HashSet::new()), Some(true));
        assert!(summary(&rule).contains("tested for 7 days on 23 actions"));
        let hidden = HashSet::from([revision(&rule)]);
        assert_eq!(notice(&rule, &hidden), None);
        rule["rule_revision_uid"] = json!("two");
        assert_eq!(notice(&rule, &hidden), Some(true));
        rule["rule_revision_uid"] = json!("one");
        rule["probation"]["offer"] = json!(false);
        rule["probation"]["reminder"] = json!(true);
        assert_eq!(notice(&rule, &hidden), Some(false));
        rule["status"] = json!("active");
        assert_eq!(notice(&rule, &hidden), None);
    }
}
