//! What stands between a chat's work and handing it over: the rules it was
//! checked against, and what each still needs.
use super::*;

const NONE: Value = Value::Null;

/// What the chat's own page knows and a waiting decision does not.
pub(crate) struct Readiness<'a> {
    pub complete: Option<bool>,
    /// The last read failed or its history has a gap, so the numbers are old.
    pub stale: bool,
    pub retired: &'a Value,
}
pub(crate) struct Review<'a> {
    /// Keeps this review's open parts apart from another's.
    pub key: &'a str,
    pub reviews: &'a Value,
    pub tracked: &'a Value,
    pub binding: &'a str,
    /// The reason an older CLI gives in place of reviews.
    pub legacy: &'a str,
    pub readiness: Option<Readiness<'a>>,
}

/// A review with the checks no earlier group already shows.
struct Row<'a> {
    review: &'a Value,
    count: usize,
}
struct Groups<'a> {
    open: Vec<Row<'a>>,
    uncertain: Vec<Row<'a>>,
    outstanding: Vec<Row<'a>>,
    verified: Vec<Row<'a>>,
    closed: Vec<Row<'a>>,
    excluded: Vec<Row<'a>>,
}

/// An observation to act on wins over a finished or excluded one that shares
/// its checks.
fn groups(reviews: &Value) -> Groups<'_> {
    let mut seen = HashSet::new();
    let mut take = |keep: &dyn Fn(&Value) -> bool| -> Vec<Row<'_>> {
        list(reviews)
            .iter()
            .filter(|r| keep(r))
            .filter_map(|review| {
                let count = list(&review["refs"])
                    .iter()
                    .filter_map(Value::as_str)
                    .filter(|id| seen.insert(*id))
                    .count();
                (count > 0).then_some(Row { review, count })
            })
            .collect()
    };
    let applies = |r: &Value| r["applicability"] == "applies";
    let done = |r: &Value| r["verification"] == "verified" && r["outstanding"] != true;
    let old = |r: &Value| val(r, "applicability").is_empty();
    Groups {
        open: take(&|r| applies(r) && !done(r)),
        uncertain: take(&|r| r["applicability"] == "uncertain"),
        outstanding: take(&|r| old(r) && r["outstanding"] == true),
        verified: take(&|r| applies(r) && done(r)),
        closed: take(&|r| old(r) && r["outstanding"] != true),
        excluded: take(&|r| r["applicability"] == "not_applicable"),
    }
}
fn count(rows: &[Row]) -> usize {
    rows.iter().map(|row| row.count).sum()
}

fn source(name: &str) -> String {
    if name == "repo" {
        "Repository".into()
    } else {
        humanize(name)
    }
}

/// The number in "C 2", which an older CLI wrote in place of the rule's text.
fn bare_id(review: &Value) -> Option<&str> {
    if !matches!(val(review, "source"), "" | "session") {
        return None;
    }
    const LEAD: &str = "session constraint ";
    let title = val(review, "title");
    let title = match title.get(..LEAD.len()) {
        Some(lead) if lead.eq_ignore_ascii_case(LEAD) => &title[LEAD.len()..],
        _ => title,
    };
    let number = title.strip_prefix(['C', 'c'])?.strip_prefix(['-', ' '])?;
    (!number.is_empty() && number.bytes().all(|b| b.is_ascii_digit())).then_some(number)
}

fn small(words: impl Into<String>, p: Palette) -> El {
    text(words.into())
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(p.muted)
        .wrap_anywhere()
}
fn plain(words: impl Into<String>, p: Palette) -> El {
    text(words.into())
        .font(TextStyle::new(14., 400.).lh(20.))
        .color(p.foreground)
        .wrap_anywhere()
}
fn code(words: &str, p: Palette) -> El {
    text(words.to_owned())
        .font(TextStyle::new(12., 400.).mono().lh(18.))
        .color(p.foreground)
        .selectable(true)
        .wrap_anywhere()
}

fn reviews(rows: &[Row], p: Palette, k: &Kit) -> El {
    let mut out = col().w_full().role("list");
    for (i, Row { review, count }) in rows.iter().enumerate() {
        let excluded = review["applicability"] == "not_applicable";
        let old = bare_id(review);
        let id = match (val(review, "constraint_id"), old) {
            ("", Some(n)) => format!("C-{n}"),
            (id, _) => id.to_owned(),
        };
        let title = match val(review, "title") {
            _ if old.is_some() => "Rule for this chat",
            "" if !id.is_empty() => "Rule for this chat",
            "" => "Rule description unavailable",
            title => title,
        };
        let mut facts = row().w_full().flex_wrap().items_center().gap(8.);
        if !val(review, "source").is_empty() {
            facts = facts.child(small(source(val(review, "source")), p));
        }
        if !id.is_empty() {
            facts = facts.child(small(id, p));
        }
        let state = match val(review, "verification") {
            _ if review["applicability"] == "uncertain" => "Check what this covers",
            _ if excluded => "",
            "pending" => "Pending",
            "violated" => "Broken",
            "unverified" => "Couldn’t check",
            "verified" => "Verified",
            _ => "",
        };
        if !state.is_empty() {
            facts = facts.child(crate::shell::badge(state, p.neutral, k));
        }
        if *count > 1 {
            facts = facts.child(crate::shell::badge(format!("{count} checks"), p.neutral, k));
        }
        let mut item = col()
            .w_full()
            .role("listitem")
            .py(12.)
            .gap(4.)
            .child(plain(title, p).font(TextStyle::new(14., 500.).lh(20.)))
            .child(facts);
        let reason = val(review, "reason");
        let because = val(review, "applies_because");
        if !because.is_empty() && because != reason {
            item = item.child(small(because, p));
        }
        if !reason.is_empty() {
            item = item.child(plain(reason, p));
        }
        let step = val(review, "next_step");
        if !step.is_empty() && !excluded {
            const LEAD: &str = "Next step · ";
            item = item.child(
                plain(format!("{LEAD}{step}"), p)
                    .spans(vec![rune::Span::new(0, LEAD.len()).weight(500.)]),
            );
        }
        if i > 0 {
            out = out.child(line(p));
        }
        out = out.child(item);
    }
    out
}

/// A part that stays closed until asked for.
fn part(s: &Desktop, key: &str, name: &str, p: Palette, k: &Kit, body: impl FnOnce() -> El) -> El {
    let id = format!("handover-{key}-{}", name.split(" (").next().unwrap_or(name));
    let open = s.history.details.contains(&id);
    let toggled = id.clone();
    let trigger = crate::shell::disclosure(name, open, p, k, move |s| {
        toggle(&mut s.history.details, &toggled)
    })
    .key(id);
    let mut out = col().w_full().gap(8.).child(row().child(trigger));
    if open {
        out = out.child(body());
    }
    out
}

fn reference(s: &Desktop, id: &str, p: Palette, k: &Kit) -> El {
    let key = id.to_owned();
    let copied = s.history.copied.as_deref() == Some(id);
    row()
        .w_full()
        .flex_wrap()
        .items_center()
        .gap(8.)
        .child(code(id, p).min_w(0.).shrink())
        .child(
            crate::shell::quiet_button(k, "Copy handover reference", |b| {
                b.on_press_tx(move |_: &mut Desktop, tx| {
                    let id = key.clone();
                    tx.copy_then(key.clone(), move |s: &mut Desktop, result, _| {
                        s.history.copied = result.is_ok().then_some(id);
                    });
                })
            })
            .key("copy-handover-reference"),
        )
        .child(small(if copied { "Copied" } else { "" }, p).role("status"))
}

fn summary(review: &Review, groups: &Groups) -> String {
    let Some(readiness) = &review.readiness else {
        return String::new();
    };
    if readiness.stale {
        return "Showing previous results. Refresh to check the current work.".into();
    }
    let mut said = Vec::new();
    if readiness.complete == Some(false) || review.binding == "unverified" {
        said.push("Last check incomplete".to_owned());
    }
    let done = count(&groups.verified);
    let total = count(&groups.open) + done;
    if total > 0 {
        said.push(format!("{done} of {total} verified"));
    }
    match count(&groups.uncertain) {
        0 => {}
        1 => said.push("1 needs review".into()),
        n => said.push(format!("{n} need review")),
    }
    let legacy = !groups.outstanding.is_empty() || !groups.closed.is_empty();
    if readiness.complete == Some(true) && review.binding.is_empty() && said.is_empty() && !legacy {
        said.push("No rules apply right now".into());
    }
    said.join(" · ")
}

pub(crate) fn review(s: &Desktop, p: Palette, k: &Kit, review: &Review) -> El {
    let groups = groups(review.reviews);
    let mut out = col().w_full().gap(8.);
    let said = summary(review, &groups);
    if !said.is_empty() {
        out = out.child(
            plain(said, p)
                .font(TextStyle::new(14., 500.).lh(20.))
                .role("status"),
        );
    }
    let to_do: Vec<Row> = [groups.open, groups.outstanding, groups.uncertain]
        .into_iter()
        .flatten()
        .collect();
    if !to_do.is_empty() {
        out = out.child(reviews(&to_do, p, k));
    }
    for (name, rows) in [
        ("Verified", &groups.verified),
        ("No action needed", &groups.closed),
        ("Not applicable", &groups.excluded),
    ] {
        if !rows.is_empty() {
            let name = format!("{name} ({})", count(rows));
            out = out.child(part(s, review.key, &name, p, k, || reviews(rows, p, k)));
        }
    }
    let retired = review.readiness.as_ref().map_or(&NONE, |r| r.retired);
    let retired = list(retired);
    if !retired.is_empty() {
        let name = format!("Earlier violations ({})", retired.len());
        out = out.child(part(s, review.key, &name, p, k, || {
            let mut all = col().w_full().child(small(
                "These violations were recorded before the rules changed or were removed. They are excluded from current checks.",
                p,
            ));
            for (i, item) in retired.iter().enumerate() {
                let mut from = source(val(item, "source"));
                if let Some(at) = item["checked_at"].as_str() {
                    from.push_str(&format!(" · {}", time(s, at, true)));
                }
                if i > 0 {
                    all = all.child(line(p));
                }
                all = all.child(
                    col()
                        .w_full()
                        .py(8.)
                        .gap(4.)
                        .child(small(from, p))
                        .child(code(val(item, "ref"), p)),
                );
            }
            all
        }));
    }
    let tracked = list(review.tracked);
    let reviewed = !list(review.reviews).is_empty();
    let known = review
        .readiness
        .as_ref()
        .is_some_and(|r| r.complete.is_some());
    if !known && !reviewed && !tracked.is_empty() {
        out = out.child(small(
            "Rule descriptions are unavailable. Check the rules in this session before deciding.",
            p,
        ));
    }
    let bound = review.binding.len() == 64
        && review
            .binding
            .bytes()
            .all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'));
    let legacy = !reviewed && !review.legacy.is_empty();
    if bound || !tracked.is_empty() || legacy {
        out = out.child(part(
            s,
            review.key,
            "Handover technical details",
            p,
            k,
            || {
                let mut facts = col().w_full().gap(8.);
                if bound {
                    facts = facts.child(reference(s, review.binding, p, k));
                }
                if legacy {
                    facts = facts.child(small(review.legacy, p).color(p.foreground));
                }
                for rule in tracked {
                    let receipt = if rule["acknowledged"] == true {
                        "Acknowledged"
                    } else if rule["delivered"] == true {
                        "Notice sent"
                    } else {
                        "Not confirmed delivered"
                    };
                    let [mode, outcome] = ["mode", "outcome"].map(|v| humanize(val(rule, v)));
                    facts = facts.child(
                        col()
                            .w_full()
                            .child(code(val(rule, "rule_uid"), p))
                            .child(small(format!("{mode} · {receipt} · {outcome}"), p)),
                    );
                }
                facts
            },
        ));
    }
    out
}

/// What a waiting handover says before its rules.
pub(crate) fn intro(item: &Value) -> &'static str {
    if item["question_id"] == "unverified" {
        "Catalyst couldn’t check the work against your rules. Try again, or send it back to the agent to fix. Nothing is approved until you decide."
    } else {
        "If anything changed, choose Review again. Dismiss closes this request without approving it."
    }
}
/// The rules behind a waiting handover.
pub(crate) fn waiting(s: &Desktop, p: Palette, k: &Kit, item: &Value) -> El {
    review(
        s,
        p,
        k,
        &Review {
            key: val(item, "id"),
            reviews: &item["rule_reviews"],
            tracked: &NONE,
            binding: val(item, "question_id"),
            legacy: val(item, "reason"),
            readiness: None,
        },
    )
}

/// Whether this chat has anything to say about being handed over.
pub(crate) fn has_readiness(doc: &Value) -> bool {
    doc["readiness_complete"].is_boolean()
        || doc["rule_reviews"].is_array()
        || !list(&doc["retired_violations"]).is_empty()
        || !val(doc, "pending_handoff").is_empty()
        || !list(&doc["tracked_rules"]).is_empty()
}
/// The chat's own readiness, for its Goal & rules page.
pub(crate) fn readiness(s: &Desktop, doc: &Value, p: Palette, k: &Kit) -> El {
    let present = |v: &Value| !(v.is_null() || *v == Value::Bool(false) || *v == "");
    let pending = val(doc, "pending_handoff");
    let mut out = col().w_full().gap(8.);
    if !pending.is_empty() {
        out = out.child(plain(
            if pending == "unverified" {
                "A handover is waiting. Catalyst couldn’t check the work against your rules. Open Decisions to try again or send it back."
            } else {
                "Review the outstanding rules in Decisions, then return the work for correction or authorise this handover once."
            },
            p,
        ));
    }
    let checked = doc["readiness_checked_at"]
        .as_str()
        .map_or_else(|| "unavailable".into(), |at| time(s, at, true));
    out.child(review(
        s,
        p,
        k,
        &Review {
            key: val(doc, "session_ref"),
            reviews: &doc["rule_reviews"],
            tracked: &doc["tracked_rules"],
            binding: pending,
            legacy: "",
            readiness: Some(Readiness {
                complete: doc["readiness_complete"].as_bool(),
                stale: s.error.is_some()
                    || present(&doc["recovery"])
                    || present(&doc["history_gap"]),
                retired: &doc["retired_violations"],
            }),
        },
    ))
    .child(small(
        format!("Last check {checked}. Catalyst checks the current work again before handover."),
        p,
    ))
}

/// A transfer the test fixture is waiting on. Tauri's release builds leave it
/// out, and so does this app's.
#[cfg(any(test, feature = "fixture-preview"))]
pub(crate) fn transfer(s: &Desktop, review: &Value, open: Option<El>, p: Palette) -> Option<El> {
    let (title, guidance) = decisions::transfer_status(
        review.as_object().map(|_| review)?,
        now(s).timestamp_millis(),
    );
    let done = title == "Receiver confirmed";
    let mut words = col()
        .grow(1.)
        .min_w(0.)
        .shrink()
        .child(crate::pages::alert_title(
            &format!("Transfer review · {title}"),
            p,
        ))
        .child(
            text(guidance)
                .font(TextStyle::new(14., 400.).lh(22.75))
                .color(p.secondary_text)
                .wrap()
                .role("status"),
        );
    let deadline = val(review, "expires_at");
    if let Ok(at) = DateTime::parse_from_rfc3339(deadline) {
        let at = at.with_timezone(&Local).format("%-m/%-d/%Y, %-I:%M:%S %p");
        words = words.child(
            text(format!("Review deadline {at}"))
                .font(TextStyle::new(14., 400.).lh(22.75))
                .color(p.secondary_text)
                .mt(4.),
        );
    }
    let (fill, edge) = if done {
        (p.sunken, p.border)
    } else {
        (p.warning_surface, p.warning.border)
    };
    Some(
        row()
            .w_full()
            .items_start()
            .gap(12.)
            .padding(17.)
            .radius(12.)
            .fill(fill)
            .border(1., edge)
            .role("region")
            .label("Transfer review")
            .child(words)
            .children(open),
    )
}

#[cfg(test)]
#[path = "handover_tests.rs"]
mod tests;
