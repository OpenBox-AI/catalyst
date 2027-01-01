//! Render the compiler and dry-run receipts. A displayed path is always
//! metadata, including when the compiler proposes updating a lock file.
use super::*;
use rune::TextStyle;

fn method(value: &Value) -> &'static str {
    match val(value, "method") {
        "exact" => "Clear rule",
        "judged" => "Needs judgment",
        _ => "Not ready yet",
    }
}

fn preview(compiled: &Value, proposed: &Value, personal: bool, transfer: bool) -> (String, String) {
    let file = proposed["file"].as_str().unwrap_or(if personal {
        "~/.openbox/rules.yaml"
    } else {
        ".openbox/constraints.yaml"
    });
    let candidate = &compiled["candidate"];
    if !candidate.is_object() {
        let contents = proposed["rule_file"]
            .as_str()
            .map(str::to_owned)
            .unwrap_or_else(|| format!("{proposed:#}"));
        return (file.to_owned(), contents);
    }
    let file = proposed["lock_file"].as_str().unwrap_or(file);
    let rule = &candidate["rule"];
    let mut contents = val(rule, "text").to_owned();
    if !transfer && rule["selector"]["version"] != 2 {
        let paths = list(&rule["paths"])
            .iter()
            .filter_map(Value::as_str)
            .collect::<Vec<_>>()
            .join(", ");
        contents.push_str(&format!(
            "\n\nFiles: {}\n\nCurrent: {}\n\nProposed: {}\n\n{}",
            if paths.is_empty() {
                "all files"
            } else {
                &paths
            },
            method(&candidate["current"]),
            method(compiled),
            val(compiled, "explanation")
        ));
    }
    (file.to_owned(), contents)
}

fn samples(history: &Value) -> Vec<String> {
    if history["counts_only"] == true {
        return Vec::new();
    }
    let diff = &history["diff"];
    let mut seen = HashSet::new();
    let mut lines = Vec::new();
    for (items, change) in [
        (&diff["newly_passed"], "Would stop → would allow · "),
        (&diff["newly_held"], "Would allow → would stop · "),
        (&diff["marked_real_passed"], "Would stop → would allow · "),
        (&history["matches"], ""),
    ] {
        for sample in list(items) {
            let at = val(sample, "at");
            let action = val(sample, "action");
            if !seen.insert((at, action)) {
                continue;
            }
            let suffix = if sample["marked_real"] == true {
                " (you said it should have stopped)"
            } else if sample["held_then"] == true {
                " (stopped at the time)"
            } else {
                ""
            };
            let stamp = at.chars().take(16).collect::<String>().replace('T', " ");
            lines.push(format!("{change}{stamp} {action}{suffix}"));
            if lines.len() == 5 {
                return lines;
            }
        }
    }
    lines
}

fn plural(n: u64, noun: &str) -> String {
    format!("{n} {noun}{}", if n == 1 { "" } else { "s" })
}

fn replay_lines(h: &Value) -> Vec<String> {
    let date = |s: &str| s.chars().take(10).collect::<String>();
    let n = count(h, "replayable");
    let actions = plural(n, "past action");
    let mut lines = vec![format!(
        "From {} to {}, Catalyst could test this rule on {actions} ({} couldn’t be tested).",
        date(val(&h["window"], "from")),
        date(val(h, "until")),
        count(&h["not_replayable"], "total")
    )];
    let status = val(h, "status");
    if status != "replayed" {
        let message = val(h, "message");
        let mut chars = message.chars();
        if let Some(first) = chars.next() {
            lines.push(format!(
                "{}{}{}",
                first.to_uppercase(),
                chars.as_str(),
                if message.ends_with('.') { "" } else { "." }
            ));
        }
    }
    if matches!(status, "unsupported" | "not_checked_per_action") {
        return lines;
    }
    let diff = &h["diff"];
    if n > 0
        && count(diff, "scope_compared") == n
        && let Some(scope) = h["in_scope"].as_u64()
    {
        lines.push(format!(
            "Actions in scope: {} before, {scope} proposed.",
            count(diff, "previous_in_scope")
        ));
    }
    let matched = count(h, "matched");
    if h["judged"]["sampled"] == 0 && n > 0 {
        let covered = h["in_scope"].as_u64().map_or_else(
            || "Covered actions unknown".to_owned(),
            |total| format!("{} covered", plural(total, "action")),
        );
        lines.push(format!("{covered}. This preview only shows which actions the rule covers, not whether it would stop them."));
    } else if count(h, "undecided") > 0 {
        lines.push(format!(
            "{} couldn’t be decided from what was recorded. {matched} matched.",
            count(h, "undecided")
        ));
    } else if n > 0 {
        lines.push(if matched==0{
            format!("This rule wouldn’t have stopped any of {actions}. Actions Catalyst didn’t record aren’t included.")
        }else{
            format!("This rule would have matched {matched} of {actions} over {}. {} of those weren’t stopped at the time.",plural(list(&h["days"]).len() as u64,"day"),count(h,"not_held_then"))
        });
    }
    if !val(diff, "note").is_empty() {
        lines.push(val(diff, "note").to_owned())
    }
    if diff["compared"] == true {
        lines.push(format!(
            "Compared with the current rule: {} more would stop, {} more would go through.",
            count(diff, "newly_held_count"),
            count(diff, "newly_passed_count")
        ));
    }
    if !val(diff, "evidence").is_empty() {
        lines.push(format!(
            "Actions you said it should have stopped: {}.",
            val(diff, "evidence")
        ));
    } else if count(diff, "marked_real_passed_count") > 0 {
        lines.push(format!(
            "The change lets through {} of the {} you said it should have stopped.",
            count(diff, "marked_real_passed_count"),
            plural(count(diff, "marked_real"), "action")
        ));
    }
    if h["counts_only"] == true {
        lines.push("Only the numbers are shown here, not the actions themselves.".into());
    }
    lines
}

fn mono(value: &str, color: rune::Color) -> El {
    text(value.to_owned())
        .font(TextStyle::new(12., 400.).lh(18.).mono())
        .color(color)
        .wrap_anywhere()
        .selectable(true)
}
fn note(value: &str, p: Palette) -> El {
    text(value.to_owned())
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(p.muted)
        .wrap_anywhere()
}
fn code(value: &str, key: &str, p: Palette) -> El {
    col()
        .key(key.to_owned())
        .w_full()
        .max_h(340.)
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .padding(12.)
        .border(1., p.border)
        .border_layout()
        .radius(8.)
        .fill(p.sunken)
        .child(mono(value, p.foreground))
}
fn chip(name: &str, p: Palette) -> El {
    let tone = match name {
        "Warn" | "Would warn" | "Stops" => p.warning,
        "No warning" | "Lets through" => p.success,
        "Ask" => p.info,
        "Block" => p.danger,
        _ => p.neutral,
    };
    let mut row = row()
        .h(24.)
        .gap(4.)
        .px(9.)
        .radius(12.)
        .items_center()
        .border(1., tone.border)
        .fill(tone.bg);
    if matches!(name, "Would warn" | "Stops" | "No warning" | "Lets through") {
        row = row.child(el().size(6., 6.).radius(3.).fill(tone.fg));
    }
    row.child(label(name, 12., 500., tone.fg))
}

fn examples(d: &Draft, compiled: &Value, p: Palette, k: &Kit) -> El {
    let mut table = col().w_full();
    let warn = d.mode == 0;
    for (i, example) in list(&compiled["examples"]).iter().enumerate() {
        let outcome = [val(example, "got"), val(example, "expect")]
            .into_iter()
            .find(|s| matches!(*s, "allow" | "block"));
        let Some(verdict) = outcome else { continue };
        let caption = match (verdict, warn) {
            ("block", true) => "Would warn",
            ("block", false) => "Stops",
            (_, true) => "No warning",
            (_, false) => "Lets through",
        };
        let wrong = Button::new("Wrong?")
            .variant(ButtonVariant::Ghost)
            .disabled(d.busy())
            .on_press(move |s: &mut Desktop| draft::wrong(s, i))
            .build(k)
            .h(32.)
            .px(12.)
            .key(format!("rule-wrong-{i}"));
        let cells = row()
            .w_full()
            .items_center()
            .gap(12.)
            .py(12.)
            .child(
                row()
                    .w(if warn { 96. } else { 100. })
                    .child(chip(caption, p)),
            )
            .child(
                mono(val(example, "action"), p.foreground)
                    .w(0.)
                    .grow(1.)
                    .min_w(0.),
            )
            .child(wrong);
        table = table.child(line(p)).child(cells)
    }
    table
}

fn history(h: &Value, p: Palette) -> El {
    if !h["status"].is_string()
        || !h["message"].is_string()
        || !h["replayable"].is_u64()
        || !h["until"].is_string()
        || !h["window"]["from"].is_string()
        || !h["not_replayable"]["total"].is_u64()
        || !h["days"].is_array()
    {
        return note("Recorded history unavailable.", p);
    }
    let mut panel = col().w_full().gap(8.).child(line(p)).child(label(
        "On recorded history",
        14.,
        500.,
        p.foreground,
    ));
    for summary in replay_lines(h) {
        panel = panel.child(label(summary, 14., 400., p.muted).wrap_anywhere())
    }
    for action in samples(h) {
        panel = panel.child(mono(&action, p.foreground))
    }
    panel
}

fn policy(d: &Draft, compiled: &Value, proposed: &Value, p: Palette) -> El {
    let mut row = row().w_full().items_center().flex_wrap().gap(12.).child(
        text("After this change")
            .font(TextStyle::new(14., 500.).lh(20.))
            .color(p.foreground),
    );
    if let Some(status) = proposed["status"]
        .as_str()
        .or_else(|| compiled["candidate"]["rule"]["status"].as_str())
        .filter(|s| !s.is_empty())
    {
        row = row.child(chip(status, p))
    }
    let effective = match proposed["on_violation"].as_str() {
        Some("warn") => Some("Warn"),
        Some("acknowledge") => Some("Ask"),
        Some("block") => Some("Block"),
        Some("approve") => Some("Approval required"),
        Some("") => Some(if compiled["method"] == "exact" {
            "Block"
        } else {
            "Ask"
        }),
        Some(_) => None,
        None => ["Warn", "Ask", "Block", "Approval required"]
            .get(d.mode)
            .copied(),
    };
    if let Some(name) = effective {
        row = row.child(chip(name, p))
    }
    let mut policy = col().w_full().gap(8.).child(row);
    if !val(proposed, "failure_behavior").is_empty() {
        policy = policy.child(note(
            &format!("When unavailable: {}", val(proposed, "failure_behavior")),
            p,
        ))
    }
    if !val(proposed, "note").is_empty() {
        policy = policy.child(note(val(proposed, "note"), p))
    }
    policy
}

pub(super) fn view(s: &Desktop, d: &draft::Draft, p: Palette, k: &Kit) -> El {
    let Some(review) = &d.review else { return el() };
    let compiled = &review.compiled;
    let proposed = &review.proposed;
    let candidate = &compiled["candidate"];
    let payment = &candidate["rule"]["selector"];
    let transfer = d.selector.transfer() || payment["version"] == 2;
    let mut controls = row().items_center().flex_wrap().gap(12.).child(chip(
        if transfer {
            "Clear rule"
        } else {
            method(compiled)
        },
        p,
    ));
    if !transfer
        && compiled["method"] == "judged"
        && d.original
            .as_ref()
            .is_some_and(|r| response(r) == "Reminder" && rule_text(r) == d.text.text)
    {
        controls = controls.child(
            chip("Reminder", p)
                .help("Catalyst reminds the agent of this rule at the time you choose."),
        );
    }
    let retry = crate::theme::secondary_button(k, "Check again", |b| {
        b.disabled(d.busy() || !d.valid()).on_press(draft::retry)
    })
    .key("rule-check-again");
    controls = controls.child(retry);
    let mut body = col()
        .w_full()
        .px(24.)
        .py(16.)
        .gap(8.)
        .child(policy(d, compiled, proposed, p));
    let paragraph = |value: &str| {
        text(value.to_owned())
            .font(TextStyle::new(14., 400.).lh(20.))
            .color(p.foreground)
            .wrap_anywhere()
    };
    if transfer {
        let limit = payment["review_above_pence"]
            .as_u64()
            .or_else(|| review.input["scope"]["selector"]["review_above_pence"].as_u64())
            .or_else(|| d.selector.payload()?["review_above_pence"].as_u64());
        if let Some(amount) = limit {
            let message = format!(
                "Payments over £{}.{:02}, or to someone new, are paused for you to approve. Catalyst also pauses a payment it can’t check properly.",
                amount / 100,
                amount % 100
            );
            body = body.child(paragraph(&message));
        }
    } else {
        if !val(compiled, "model").is_empty() {
            body = body.child(note(&format!("Model: {}", val(compiled, "model")), p))
        }
        if candidate.is_object() {
            body = body.child(paragraph(&format!(
                "Current: {}. Proposed: {}.",
                method(&candidate["current"]),
                method(compiled)
            )))
        }
        body = body.child(paragraph(val(compiled, "explanation")));
        if !list(&compiled["examples"]).is_empty() {
            body = body.child(examples(d, compiled, p, k))
        }
        if !d.corrections.is_empty() {
            body = body.child(note("(corrected)", p))
        }
    }
    body = body.child(history(&compiled["history"], p));
    let expression = val(&compiled["check"], "expr");
    if !transfer && compiled["method"] == "exact" && !expression.is_empty() {
        let name = if d.expression {
            "Hide technical check"
        } else {
            "Show technical check"
        };
        let toggle = Button::new(name)
            .variant(ButtonVariant::Ghost)
            .expanded(d.expression)
            .label_with(move |_, _| label(name, 14., 500., p.primary))
            .on_press(|s: &mut Desktop| {
                if let Some(d) = draft::active_mut(s) {
                    d.expression = !d.expression
                }
            })
            .build(k)
            .h(36.)
            .px(0.)
            .hover(rune::Color::TRANSPARENT)
            .key("rule-technical");
        body = body.child(row().child(toggle));
        if d.expression {
            body = body.child(code(expression, "rule-expression", p))
        }
    }
    let check = card("How Catalyst checks it", p, Some(controls))
        .key("rule-check-card")
        .child(line(p))
        .child(body);
    let (file, contents) = preview(compiled, proposed, d.personal, transfer);
    let confirmation = if s.windows {
        "Windows asks you to confirm on a separate screen. An agent can’t answer it."
    } else {
        "macOS asks for Touch ID or your password. An agent can’t answer it."
    };
    let change = card("Review change", p, None).child(line(p)).child(
        col()
            .w_full()
            .px(24.)
            .py(16.)
            .gap(8.)
            .child(mono(&file, p.muted))
            .child(code(&contents, "rule-file-preview", p))
            .child(note(
                &format!("Catalyst saves your rule and this check together. {confirmation}"),
                p,
            )),
    );
    col().w_full().gap(16.).child(check).child(change)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn previews_show_only_recorded_text_and_use_the_candidate_lock_file() {
        let proposed = json!({"file":"repo/rules.yaml","lock_file":"repo/rules.lock.yaml","rule_file":"- id: sample"});
        let compiled = json!({"method":"judged","explanation":"Ask first.","candidate":{"rule":{"text":"Review updates","paths":["src/**","docs/**"]},"current":{"method":"exact"}}});
        let (file, contents) = preview(&compiled, &proposed, false, false);
        assert_eq!(file, "repo/rules.lock.yaml");
        assert_eq!(
            contents,
            "Review updates\n\nFiles: src/**, docs/**\n\nCurrent: Clear rule\n\nProposed: Needs judgment\n\nAsk first."
        );
        assert_eq!(
            preview(&compiled, &proposed, false, true).1,
            "Review updates"
        );
        let personal = json!({"rule_file":"- id: private"});
        assert_eq!(
            preview(&Value::Null, &personal, true, false),
            (
                "~/.openbox/rules.yaml".to_owned(),
                "- id: private".to_owned()
            )
        );
    }

    #[test]
    fn replay_hides_counts_only_actions_and_prefers_differences_to_duplicate_matches() {
        let sample = json!({"at":"2026-12-20T08:50:00Z","action":"Edit docs.md","held_then":true});
        let mut history =
            json!({"diff":{"newly_passed":[sample]},"matches":[sample],"counts_only":true});
        assert!(samples(&history).is_empty());
        history["counts_only"] = json!(false);
        assert_eq!(
            samples(&history),
            ["Would stop → would allow · 2026-12-20 08:50 Edit docs.md (stopped at the time)"]
        );
    }
}
