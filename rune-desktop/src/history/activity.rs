use super::*;

pub(super) fn cause(group: &Value) -> (&'static str, &'static str) {
    let raw = val(group, "cause").to_ascii_lowercase();
    let has = |name: &str| raw.split(',').any(|c| c.trim() == name);
    match (has("drift"), has("constraint") || has("judged")) {
        (true, true) => ("Goal and chat rule check", "Off goal · Chat rule"),
        (true, false) => ("Goal check", "Off goal"),
        (false, true) => ("Chat rule check", "Chat rule"),
        _ if has("intent_pending") => ("Goal check pending", "Goal pending"),
        _ if has("self_ack") => ("Agent acknowledged", "Acknowledged"),
        _ if has("catalyst") => ("Catalyst check", "Checked"),
        _ => ("Chat check", "Checked"),
    }
}
pub(super) fn route(group: &Value) -> Option<&str> {
    group["route"]["session_ref"]
        .as_str()
        .filter(|id| !id.is_empty())
}
pub(super) fn title<'a>(group: &'a Value, sessions: &'a Value) -> &'a str {
    let first = |s: &'a str| s.lines().next().map(str::trim).filter(|t| !t.is_empty());
    first(val(group, "goal_text"))
        .or_else(|| {
            let id = route(group).or_else(|| group["session_ref"].as_str())?;
            let row = list(&sessions["sessions"])
                .iter()
                .find(|r| val(r, "session_ref") == id)?;
            first(val(&row["goal"], "text"))
        })
        .unwrap_or(cause(group).0)
}
pub(super) fn status(group: &Value) -> &'static str {
    let c = &group["outcome_counts"];
    for (key, name) in [
        ("blocked", "Blocked"),
        ("warned", "Warned"),
        ("retried", "Tried again"),
        ("resolved", "Answered"),
    ] {
        if num(c, key) > 0 {
            return name;
        }
    }
    "Checked"
}
fn badge(name: &str, p: Palette) -> El {
    let tone = match name {
        "Blocked" => p.danger,
        "Warned" | "Fires often" | "Moved back to Warn" => p.warning,
        "Checked" | "Answered" | "Allowed" | "Restored" => p.success,
        s if s.ends_with(" flagged") => p.warning,
        "Asked" | "Waiting" | "Checking" | "Moved to Block" => p.info,
        _ => p.neutral,
    };
    row()
        .px(9.)
        .h(24.)
        .center()
        .radius(12.)
        .fill(tone.bg)
        .border(1., tone.border)
        .child(
            text(name.to_owned())
                .font(TextStyle::new(12., 500.).lh(18.))
                .color(tone.fg),
        )
}
fn card(title: &str, summary: String, p: Palette) -> El {
    panel(p)
        .shadow(1., 3., rune::Color::BLACK.alpha(0.08))
        .child(
            row()
                .w_full()
                .gap(12.)
                .px(24.)
                .py(16.)
                .items_center()
                .child(heading(title, p).font(TextStyle::new(16., 700.).mono().lh(24.)))
                .child(el().grow(1.))
                .child(label(summary, 14., 400., p.muted).shrink().min_w(0.).wrap()),
        )
}
fn words(name: &str, detail: String, p: Palette) -> El {
    col()
        .grow(1.)
        .min_w(0.)
        .shrink()
        .gap(2.)
        .child(
            text(name.to_owned())
                .font(TextStyle::new(14., 500.).lh(20.))
                .color(p.foreground)
                .truncate(),
        )
        .child(
            text(detail)
                .font(TextStyle::new(12., 400.).lh(18.))
                .color(p.muted)
                .truncate(),
        )
}
fn event() -> El {
    row().w_full().px(24.).h(72.).items_center().gap(12.)
}
fn checks(page: El, s: &Desktop, p: Palette, k: &Kit) -> El {
    let data = doc(s, "activity");
    let info = &data["page"];
    if info["total"] == 0 {
        return page.child(empty(
            "No goal checks yet",
            "Catalyst compares each chat’s actions with its goal. Results appear here.",
            p,
        ));
    }
    let mut summary = vec![format!("Passed {}", num(info, "total"))];
    for (key, title) in [
        ("blocked", "Blocked"),
        ("warned", "Warned"),
        ("resolved", "Answered by you"),
        ("retried", "Retried"),
    ] {
        let n = num(&data["summary"], key);
        if n > 0 {
            summary.push(format!("{title} {n}"))
        }
    }
    let mut out = card("Goal checks", summary.join(" · "), p);
    for (i, g) in list(&data["groups"]).iter().enumerate() {
        let name = title(g, doc(s, "sessions"));
        let project = g["project"]
            .as_str()
            .map(str::trim)
            .filter(|p| !p.is_empty())
            .unwrap_or("Unknown project");
        let tool = val(g, "provider");
        let detail = format!(
            "{project} · {} · {} · {}",
            provider(tool),
            time(s, val(g, "last_at"), false),
            cause(g).1
        );
        let mut entry = event()
            .key(format!("check-{i}"))
            .child(crate::marks::mark(tool, k.dark))
            .child(words(name, detail, p));
        let mut end = row().items_center().gap(8.).child(badge(status(g), p));
        if let Some(id) = route(g).map(str::to_owned) {
            let view = id.clone();
            entry = entry
                .role("button")
                .label(format!("View {name}"))
                .focusable(true)
                .press_on_return()
                .focus_ring(2., -2., p.ring)
                .hover_fill(p.hover)
                .on_press(move |s: &mut Desktop| open(s, id.clone(), None));
            end = end.child(
                action(k, "View", move |s| open(s, view.clone(), None))
                    .label(format!("View {name}"))
                    .w(59.),
            );
        }
        out = out.child(line(p)).child(entry.child(end))
    }
    if num(&data["summary"], "history_gaps") > 0 {
        out=out.child(line(p)).child(row().px(24.).py(12.).child(text("Some history for this period is missing because Catalyst was off for part of it.").font(k.ty.small).color(p.muted).wrap()))
    }
    if num(info, "pages") > 1 {
        out = out
            .child(line(p))
            .child(row().w_full().px(24.).child(pager(info, false, p, k)))
    }
    page.child(out)
}
pub(crate) fn availability(entry: &Value) -> &'static str {
    if !val(entry, "command").is_empty() {
        "Command text saved"
    } else if entry["path"] == "tool_input.command" {
        "Command text not saved"
    } else if !val(entry, "path").is_empty() {
        "Action details saved"
    } else {
        "No action details recorded"
    }
}
pub(crate) fn finding_name(entry: &Value) -> &str {
    entry["title"]
        .as_str()
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .unwrap_or(match val(entry, "kind") {
            "rule" => "Rule block",
            "catalyst" => "Catalyst check",
            _ => "Safety check",
        })
}
fn finding(entry: &Value, s: &Desktop, p: Palette, k: &Kit) -> El {
    let name = finding_name(entry);
    let key = format!("{}-{}", val(entry, "finding_id"), val(entry, "ts"));
    let status = match val(entry, "outcome") {
        "needs_answer" => "Waiting",
        "held" | "blocked" => "Blocked",
        _ => "Allowed",
    };
    let tool = entry["tool"]
        .as_str()
        .filter(|s| !s.is_empty())
        .unwrap_or("Prompt");
    let mut detail = format!(
        "{tool} · {} · {}",
        availability(entry),
        time(s, val(entry, "ts"), false)
    );
    if entry["report"] == "useful_block" {
        detail += " · Prevented a mistake";
    }
    let selected = entry.clone();
    let reveal = move |s: &mut Desktop| {
        finding::open(s, selected.clone());
    };
    let primary = row()
        .grow(1.)
        .shrink()
        .min_w(0.)
        .gap(12.)
        .items_center()
        .h_full()
        .key(format!("finding-row-{key}"))
        .role("button")
        .label(name)
        .focusable(true)
        .press_on_return()
        .focus_ring(2., -2., p.ring)
        .on_press(reveal.clone())
        .child(
            el().size(40., 40.)
                .radius(10.)
                .center()
                .fill(if status == "Blocked" {
                    p.error_surface
                } else {
                    p.tint_brand
                })
                .border(
                    1.,
                    if status == "Blocked" {
                        p.error_surface
                    } else {
                        p.border
                    },
                )
                .child(crate::branding::lucide(
                    "shield",
                    20.,
                    if status == "Blocked" {
                        p.error_icon
                    } else {
                        p.tint_brand_text
                    },
                )),
        )
        .child(words(name, detail, p))
        .child(finding::verdict(entry, p));
    let action = if status == "Waiting" {
        crate::theme::secondary_button(k, "Decide", |b| {
            b.on_press(|s: &mut Desktop| s.go(Section::Decisions))
        })
        .label(format!("Decide {name}"))
        .key(format!("finding-decide-{key}"))
    } else {
        crate::theme::secondary_button(k, "View", |b| b.on_press(reveal))
            .press_on_return()
            .label(format!("View {name}"))
            .key(format!("finding-view-{key}"))
    };
    col().w_full().child(line(p)).child(
        event()
            .gap(8.)
            .hover_fill(p.hover)
            .child(primary)
            .child(action),
    )
}

pub(crate) fn safety(s: &mut Desktop) {
    s.go(Section::Settings);
    if s.nav.current() == Section::Settings {
        s.settings_tab = "safety".to_owned()
    }
}
pub(super) fn scan_summary(s: &Desktop) -> (String, String) {
    if s.scan.running() {
        return ("Checking…".into(), "Checking".into());
    }
    let Some(doc) = s.last_scan.as_ref() else {
        return (
            if s.scan.failed() {
                "The last check didn’t finish."
            } else {
                "Not checked yet."
            }
            .into(),
            "Not checked".into(),
        );
    };
    let partial = if doc["outcome"] == "partial" {
        " Some items could not be checked."
    } else {
        ""
    };
    let n = num(&doc["summary"], "findings");
    if n == 0 {
        return (
            format!("No issues flagged in the items checked.{partial}"),
            "Checked".into(),
        );
    }
    let total = crate::pages::number(n);
    (
        format!(
            "{total} issue{} flagged in the items checked.{partial}",
            if n == 1 { "" } else { "s" }
        ),
        format!("{total} flagged"),
    )
}

fn findings(mut page: El, s: &Desktop, p: Palette, k: &Kit) -> El {
    let base = doc(s, "today");
    let (summary, status) = scan_summary(s);
    page = page.child(
        card("Security Check", String::new(), p)
            .key("activity-scan")
            .child(line(p))
            .child(
                event()
                    .gap(8.)
                    .child(words(
                        "Agent settings, instructions and connected tools",
                        summary,
                        p,
                    ))
                    .child(badge(&status, p))
                    .child(
                        link("See results", p, |s| s.go(Section::Agents))
                            .px(12.)
                            .key("activity-scan-results"),
                    ),
            ),
    );
    let total = |name: &str| num(&base[name], "total");
    let blocked = total("blocked_page");
    let allowed = total("allowed_page");
    let flagged = blocked.saturating_add(allowed);
    if flagged == 0 {
        page = page.child(empty(
            "No findings",
            "Warnings about private data and risky commands appear here.",
            p,
        ));
    } else {
        let mut summary = vec![format!("{flagged} flagged")];
        if blocked > 0 {
            summary.push(format!("{blocked} blocked"))
        }
        if allowed > 0 {
            summary.push(format!("{allowed} allowed by you"))
        }
        let mut out = card("Flagged in sessions", summary.join(" · "), p);
        let mut leads = true;
        for (section, key) in [("blocked", "blocked_page"), ("allowed", "allowed_page")] {
            let d = s.docs.get(section).unwrap_or(base);
            for entry in list(&d[section]) {
                let row = finding(entry, s, p, k);
                // A tour points at the first finding.
                out = out.child(if std::mem::take(&mut leads) {
                    row.key("tour-finding")
                } else {
                    row
                })
            }
            if num(&d[key], "pages") > 1 {
                out = out.child(line(p)).child(row().w_full().px(24.).child(pager(
                    &d[key],
                    section == "allowed",
                    p,
                    k,
                )))
            }
        }
        page = page.child(out)
    }
    for (section, name) in [("watched", "Seen today"), ("acknowledged", "Acknowledged")] {
        let rows = list(&base[section]);
        if rows.is_empty() {
            continue;
        }
        let watching = section == "watched";
        let pages = rows.len().div_ceil(10);
        let at = if watching {
            s.history.watched_page
        } else {
            s.history.acknowledged_page
        }
        .min(pages - 1);
        let mut out = card(name, String::new(), p);
        for (index, entry) in rows.iter().enumerate().skip(at * 10).take(10) {
            let content = if watching {
                let category = quality::humanize(val(entry, "category"));
                let selected = entry.clone();
                control(category.clone(), p, move |s| {
                    s.history.watching = Some(selected.clone())
                })
                .key(format!("watched-{index}"))
                .w_full()
                .px(24.)
                .py(16.)
                .items_center()
                .child(
                    text(category)
                        .font(k.ty.ui)
                        .color(p.foreground)
                        .grow(1.)
                        .min_w(0.)
                        .wrap_anywhere(),
                )
                .child(
                    text(crate::pages::number(num(entry, "count")))
                        .font(k.ty.ui)
                        .color(p.muted),
                )
            } else {
                let key = format!("acknowledged-{index}");
                let detail = if entry["type"] == "wrong" {
                    "Marked wrong".into()
                } else {
                    quality::humanize(val(entry, "type"))
                };
                col()
                    .w_full()
                    .gap(8.)
                    .px(24.)
                    .py(16.)
                    .child(
                        row()
                            .w_full()
                            .gap(16.)
                            .items_center()
                            .child(
                                col()
                                    .grow(1.)
                                    .shrink()
                                    .min_w(0.)
                                    .gap(2.)
                                    .child(
                                        text(val(entry, "reason").to_owned())
                                            .font(k.ty.ui)
                                            .color(p.foreground)
                                            .wrap_anywhere(),
                                    )
                                    .child(text(detail).font(k.ty.small).color(p.muted)),
                            )
                            .child(label(time(s, val(entry, "at"), false), 12., 400., p.muted)),
                    )
                    .child(details(
                        s,
                        &key,
                        vec![("Rule ID", val(entry, "rule").into())],
                        p,
                        k,
                    ))
            };
            out = out.child(line(p)).child(content)
        }
        if pages > 1 {
            let set = move |s: &mut Desktop, n: usize| {
                if watching {
                    s.history.watched_page = n
                } else {
                    s.history.acknowledged_page = n
                }
            };
            out = out.child(line(p)).child(
                row()
                    .w_full()
                    .px(24.)
                    .py(12.)
                    .items_center()
                    .justify_between()
                    .child(crate::theme::secondary_button(k, "Previous", |b| {
                        b.disabled(at == 0)
                            .on_press(move |s: &mut Desktop| set(s, at.saturating_sub(1)))
                    }))
                    .child(label(
                        format!("Page {} of {pages}", at + 1),
                        14.,
                        400.,
                        p.muted,
                    ))
                    .child(crate::theme::secondary_button(k, "Next", |b| {
                        b.disabled(at + 1 >= pages)
                            .on_press(move |s: &mut Desktop| set(s, (at + 1).min(pages - 1)))
                    })),
            );
        }
        page = page.child(out)
    }
    let mut facts = vec![("Found by", val(base, "scanner").to_owned())];
    if let Some(rules) = base["rules"].as_object() {
        facts.push((
            "Rules",
            format!(
                "{} · {}",
                quality::humanize(
                    rules
                        .get("state")
                        .and_then(Value::as_str)
                        .unwrap_or_default()
                ),
                num(&base["rules"], "rules")
            ),
        ))
    }
    page.child(details(s, "finding-list-details", facts, p, k))
}

fn details(s: &Desktop, id: &str, facts: Vec<(&'static str, String)>, p: Palette, k: &Kit) -> El {
    let open = s.history.finding_details.contains(id);
    let key = id.to_owned();
    let mut panel = col()
        .w_full()
        .gap(8.)
        .child(row().child(finding::disclosure(
            "Technical details",
            id,
            open,
            p,
            move |s| toggle(&mut s.history.finding_details, &key),
        )));
    if open {
        let mut body = col()
            .w_full()
            .gap(8.)
            .padding(13.)
            .radius(8.)
            .fill(p.sunken)
            .border(1., p.border);
        for (caption, value) in facts {
            body = body.child(
                row()
                    .w_full()
                    .gap(12.)
                    .items_start()
                    .child(text(caption).font(k.ty.ui).color(p.muted).w(128.))
                    .child(
                        text(value)
                            .font(if caption == "Rules" {
                                k.ty.ui
                            } else {
                                k.ty.ui.mono()
                            })
                            .color(p.foreground)
                            .grow(1.)
                            .shrink()
                            .min_w(0.)
                            .wrap_anywhere()
                            .selectable(true),
                    ),
            );
        }
        panel = panel.child(body)
    }
    panel
}
// A preview can describe a recorded suggestion, but never run its command.
pub(super) fn suggestion(fix: &str) -> Option<String> {
    match fix.split_whitespace().collect::<Vec<_>>().as_slice() {
        ["openbox", "safety", "preset", name] => {
            Some(format!("Switch to {}", quality::humanize(name)))
        }
        ["openbox", "safety", "set", _, mode] => Some(match *mode {
            "monitor" => "Only watch this check".into(),
            "off" => "Turn this check off".into(),
            _ => format!("Set this check to {mode}"),
        }),
        _ => None,
    }
}
pub(super) fn reports(rule: &Value) -> String {
    let mut counts = vec![format!("{} blocked", num(rule, "blocked"))];
    for (n, singular, plural) in [
        (
            num(rule, "allowed_once"),
            "retry allowed",
            "retries allowed",
        ),
        (
            num(rule, "allowed_always"),
            "always allowed",
            "always allowed",
        ),
        (
            num(rule, "wrong").saturating_add(num(rule, "false_alarm")),
            "reported wrong",
            "reported wrong",
        ),
        (
            num(rule, "real_attack"),
            "reported as an attack",
            "reported as attacks",
        ),
        (
            num(rule, "useful_block"),
            "marked helpful",
            "marked helpful",
        ),
    ] {
        if n > 0 {
            counts.push(format!("{n} {}", if n == 1 { singular } else { plural }))
        }
    }
    counts.join(" · ")
}
pub(super) fn rule_title(rule: &Value) -> &str {
    fn catalog_code(title: &str) -> bool {
        let prefix = title.bytes().take_while(u8::is_ascii_uppercase).count();
        if !(2..=6).contains(&prefix) {
            return false;
        }
        let digits = &title[prefix..];
        let digits = digits.strip_prefix(['-', '_', ' ']).unwrap_or(digits);
        let Some((year, tail)) = digits.split_at_checked(4) else {
            return false;
        };
        let suffix = tail.strip_prefix(['-', '_', ' ']).unwrap_or(tail);
        year.bytes().all(|c| c.is_ascii_digit())
            && suffix.len() >= 3
            && suffix.bytes().all(|c| c.is_ascii_digit())
    }
    let title = val(rule, "title").trim();
    if !title.is_empty() && !catalog_code(title) {
        title
    } else if rule["kind"] == "safety" {
        "Built-in check"
    } else {
        "Blocked by a rule"
    }
}
pub(super) fn last_line(s: &Desktop, rule: &Value) -> String {
    let verb = if num(rule, "blocked") > 0 {
        "Last blocked"
    } else {
        "Last seen"
    };
    let at = val(rule, "last_at");
    let Ok(parsed) = DateTime::parse_from_rfc3339(at) else {
        return format!("{verb} {at}");
    };
    let local = parsed.with_timezone(&Local);
    let day = if local.date_naive() == now(s).date_naive() {
        "today".to_owned()
    } else {
        local.format("%b %-d").to_string()
    };
    format!("{verb} {day} at {}", time(s, at, false))
}
pub(super) fn body(page: El, s: &Desktop, p: Palette, k: &Kit, active: &str) -> El {
    match active {
        "findings" => findings(page, s, p, k),
        "rules" => rule_activity::body(page, s, p, k),
        _ => checks(page, s, p, k),
    }
}
