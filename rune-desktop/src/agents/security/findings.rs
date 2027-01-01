//! Findings belong to a report. Provider labels alone are not file identities.
use super::*;
use serde_json::json;
use std::collections::{BTreeSet, HashMap};

fn why(id: &str) -> String {
    match id{
    "context-exfiltration"=>"This text may ask an agent to reveal private instructions or send context to an unintended destination.",
    "prompt-injection"=>"This text may redirect an agent away from your task or override its instructions.",
    "agent-manipulation"=>"This text may pressure or mislead an agent into changing its decisions.",
    "data-poisoning"=>"This content may introduce misleading data that affects the agent’s answers or decisions.",
    "excessive-autonomy"=>"This configuration may encourage actions beyond the permissions or supervision you intended.",
    "model-abuse"=>"This content may encourage misuse of the model or its available resources.",
    "model-security"=>"This text looks like a known trick to make an AI misbehave or reveal secrets.",
    "privilege-escalation"=>"This configuration may request permissions or access beyond the agent’s intended role.",
    "skill-compromise"=>"This skill may contain instructions that misuse the agent’s access or redirect its work.",
    "tool-poisoning"=>"This tool description or configuration may instruct the agent to do more than the tool’s stated job.",
    _=>"Catalyst found something risky in this file. Look at it in context to decide whether to change it.",
}.to_owned()
}

pub(crate) fn category(id: &str) -> String {
    match id {
        "tool-poisoning" => "Instructions hidden in a tool",
        "prompt-injection" => "Instructions hidden in a file or web page",
        "context-exfiltration" => "Private data may leave your device",
        "privilege-escalation" => "Trying to get more access",
        "skill-compromise" => "A skill that can do more than it says",
        "excessive-autonomy" => "Doing something you didn’t ask for",
        "agent-manipulation" => "Pressure to change the agent’s decisions",
        "data-poisoning" => "Misleading data for the agent",
        _ => return human(id),
    }
    .to_owned()
}

fn advice(id: &str) -> String {
    match id{
    "project-source"=>"Open the file and look at the lines shown.",
    "instruction"=>"Open the listed instruction file in your editor and review the indicated text.",
    "skill"=>"Open the listed SKILL.md and review the skill’s source before using it again. Remove the skill from the agent’s loaded skills if you do not trust it.",
    "hook-command"=>"This is an automatic action in your agent’s settings. If you didn’t add it, remove it before using the agent again.",
    "mcp-launch-command"=>"This is a connected tool in your agent’s settings. If you don’t trust it, turn it off before using the agent again.",
    "mcp-tool-definition"=>"If you don’t trust this connected tool, turn it off, or ask its maker to fix it.",
    _=>"",
}.to_owned()
}

type Providers<'a> = BTreeSet<&'a str>;
pub(super) struct Occurrence<'a> {
    location: &'a Value,
    finding: &'a Value,
    pub(super) providers: Providers<'a>,
}
pub(super) struct Group<'a> {
    pub(super) key: String,
    pub(super) finding: &'a Value,
    providers: Providers<'a>,
    pub(super) occurrences: Vec<Occurrence<'a>>,
    positions: HashMap<String, usize>,
}
fn rank(f: &Value) -> usize {
    ["critical", "high", "medium", "low", "info"]
        .iter()
        .position(|v| *v == word(&f["severity"]))
        .unwrap_or(0)
}
pub(super) fn groups(findings: &[Value]) -> Vec<Group<'_>> {
    let mut data = HashMap::new();
    for f in findings {
        let key = json!([f["rule_id"], f["title"], f["category"], f["severity"]]).to_string();
        let group = data.entry(key.clone()).or_insert_with(|| Group {
            key,
            finding: f,
            providers: BTreeSet::new(),
            occurrences: Vec::new(),
            positions: HashMap::new(),
        });
        for location in list(&f["locations"]) {
            let path = word(&location["path"]);
            let source = if !path.is_empty() {
                json!([path, word(&location["selector"]), f["kind"]])
            } else {
                json!([
                    location["provider"],
                    location["scope"],
                    count(&location["root_ordinal"]),
                    location["selector"]
                        .as_str()
                        .unwrap_or_else(|| word(&location["label"])),
                    f["kind"]
                ])
            }
            .to_string();
            let index = *group.positions.entry(source).or_insert_with(|| {
                group.occurrences.push(Occurrence {
                    location,
                    finding: f,
                    providers: BTreeSet::new(),
                });
                group.occurrences.len() - 1
            });
            if let Some(id) = location["provider"].as_str().filter(|v| !v.is_empty()) {
                group.providers.insert(id);
                group.occurrences[index].providers.insert(id);
            }
        }
    }
    let mut out: Vec<_> = data.into_values().collect();
    out.sort_by_cached_key(|g| {
        (
            rank(g.finding),
            word(&g.finding["title"]).to_lowercase(),
            g.key.clone(),
        )
    });
    out
}

fn providers(ids: &Providers) -> String {
    if ids.is_empty() {
        return "Project".to_owned();
    }
    ids.iter()
        .map(|id| provider(id))
        .collect::<Vec<_>>()
        .join(", ")
}

fn copy(s: &Desktop, k: &Kit, p: Palette, id: String, caption: &str, value: String) -> El {
    let serial = s.scan.serial;
    let key = id.clone();
    let mut body = col().items_start().min_w(0.).gap(4.).child(
        crate::theme::secondary_button(k, caption, |b| {
            b.on_press_tx(move |s: &mut Desktop, tx| {
                if s.closed
                    || s.in_setup
                    || s.nav.current() != Section::Agents
                    || s.scan.serial != serial
                {
                    return;
                }
                let key = key.clone();
                tx.copy_then(value.clone(), move |s: &mut Desktop, result, _| {
                    if s.scan.serial == serial && !s.closed && s.nav.current() == Section::Agents {
                        s.agents.copies.insert(key.clone(), result.is_ok());
                    }
                });
            })
        })
        .key(id.clone()),
    );
    if let Some(ok) = s.agents.copies.get(&id) {
        body = body.child(
            note(
                if *ok {
                    "Copied"
                } else {
                    "Couldn’t copy. Select the text and copy it yourself."
                },
                p,
            )
            .role("status")
            .max_w(170.),
        );
    }
    body
}

fn evidence(f: &Value, p: Palette) -> El {
    let e = &f["evidence"];
    let mut result = col().gap(8.).w_full().child(note(
        "Representative match; the file may contain additional matching text.",
        p,
    ));
    let excerpt = word(&e["excerpt"]);
    result = result.child(if excerpt.is_empty() {
        paragraph(
            if e["redacted"] == true {
                "Matched text is hidden because it contains sensitive content."
            } else {
                "This report does not include a matched excerpt. Inspect the source in your editor."
            },
            p,
        )
    } else {
        row()
            .w_full()
            .fill(p.sunken)
            .child(el().w(3.).self_stretch().fill(p.ring))
            .child(
                paragraph(excerpt, p)
                    .padding(12.)
                    .grow(1.)
                    .shrink()
                    .min_w(0.)
                    .wrap_anywhere()
                    .selectable(true),
            )
    });
    for (yes, label) in [
        (
            e["mapping"] == "normalized",
            "Found after Catalyst tidied up the text, so it can’t point to the exact line.",
        ),
        (
            e["mapping"] == "extracted",
            "Catalyst can’t point to the exact line for this one.",
        ),
        (
            e["redacted"] == true,
            "Detected secrets were hidden before this evidence was displayed.",
        ),
        (
            e["truncated"] == true,
            "The evidence excerpt was shortened.",
        ),
    ] {
        if yes {
            result = result.child(note(label, p))
        }
    }
    result
}
fn table(s: &Desktop, g: &Group, index: usize, p: Palette, k: &Kit) -> El {
    let head = |value: &str| {
        text(value.to_owned())
            .font(k.ty.small_medium.lh(18.))
            .color(p.muted)
            .role("columnheader")
    };
    let mut out = col()
        .key(format!("scan-table-{index}"))
        .w_full()
        .role("table")
        .label("Where it was found")
        .child(line(p))
        .child(
            row()
                .w_full()
                .px(24.)
                .py(12.)
                .items_center()
                .fill(p.sunken)
                .child(head("Location").grow(1.).min_w(0.))
                .child(head("Agents").w(112.))
                .child(head("Kind").w(118.))
                .child(head("").w(95.)),
        )
        .child(line(p));
    for (i, occ) in g.occurrences.iter().enumerate() {
        let l = occ.location;
        let e = &occ.finding["evidence"];
        let path = word(&l["path"]);
        let mut where_found = col().grow(1.).min_w(0.).shrink().pr(48.).child(
            text(
                if path.is_empty() {
                    word(&l["label"])
                } else {
                    path
                }
                .to_owned(),
            )
            .font(TextStyle::new(14., 400.).mono().lh(20.))
            .color(p.foreground)
            .wrap_anywhere()
            .selectable(true),
        );
        if let Some(selector) = l["selector"].as_str().filter(|v| !v.is_empty()) {
            where_found = where_found.child(
                text(selector.to_owned())
                    .font(k.ty.mono.lh(18.))
                    .color(p.foreground)
                    .wrap_anywhere(),
            );
        }
        let mut scope = human(word(&l["scope"]));
        if let Some(n) = e["line"].as_u64().filter(|v| *v > 0) {
            scope.push_str(&format!(" · Line {n}"));
            if let Some(end) = e["end_line"].as_u64().filter(|end| *end != n) {
                scope.push_str(&format!("–{end}"))
            }
        }
        where_found = where_found.child(note(&scope, p));
        if path.is_empty() && l["scope"] != "inventory" {
            where_found=where_found.child(note(if l["details_unavailable"]==true{"Catalyst couldn’t safely show the exact path."}else{"This report has no exact file path. Update Catalyst and run Security Check again."},p));
        }
        let button = if path.is_empty() {
            el()
        } else {
            copy(
                s,
                k,
                p,
                format!("scan-path-{index}-{i}"),
                "Copy path",
                path.into(),
            )
        };
        let key = format!("scan-evidence-{index}-{i}");
        let mut details = col()
            .w_full()
            .px(24.)
            .py(12.)
            .gap(8.)
            .items_start()
            .child(disclosure(s, &key, "View evidence", p, k));
        if expanded(s, &key) {
            details = details
                .fill(p.sunken.alpha(p.sunken.a * 0.5))
                .child(evidence(occ.finding, p))
        }
        if occ.finding["truncated"] == true {
            details = details.child(note("Only part of this file was checked.", p))
        }
        if occ.finding["unavailable"] == true {
            details = details.child(note("Some checks were unavailable.", p))
        }
        out = out
            .child(
                row()
                    .w_full()
                    .items_center()
                    .px(24.)
                    .py(12.)
                    .role("row")
                    .child(where_found)
                    .child(paragraph(&providers(&occ.providers), p).w(112.).pr(12.))
                    .child(
                        paragraph(&human(word(&occ.finding["kind"])), p)
                            .w(118.)
                            .pr(12.),
                    )
                    .child(col().w(95.).pb(4.).child(button)),
            )
            .child(details)
            .child(line(p));
    }
    out
}

fn article(s: &Desktop, g: &Group, index: usize, last: bool, p: Palette, k: &Kit) -> El {
    let f = g.finding;
    let rule = word(&f["rule_id"]);
    let leak = rule == "ATR-2026-00424";
    let reason = if leak {
        "This text asks the agent to reveal its hidden instructions. Following it could leak private setup details.".into()
    } else {
        why(word(&f["category"]))
    };
    let repair = if leak {
        "If this is a real instruction, remove it. If it’s an example, label it clearly and keep it out of files your agent loads."
    } else {
        "Review the matched text in its surrounding context. Remove or rewrite unintended instructions, requests for private data, or permissions that the task does not need."
    };
    let title = word(&f["title"]);
    let severity = human(word(&f["severity"]));
    let count = g.occurrences.len();
    let reviewed = s.scan.reviewed.contains(&g.key);
    let mut header = row()
        .w_full()
        .items_center()
        .gap(12.)
        .child(
            text(title.to_owned())
                .font(TextStyle::new(14., 600.).mono().lh(20.))
                .color(p.foreground)
                .role("heading")
                .min_w(0.)
                .grow(1.)
                .shrink()
                .wrap_anywhere(),
        )
        .child(pill(p, &severity));
    if reviewed {
        header = header.child(pill(p, "Reviewed"))
    }
    let mut body = col().w_full().role("article").label(title);
    if reviewed {
        body = body.fill(p.sunken)
    }
    let info = col()
        .px(24.)
        .pt(16.)
        .pb(12.)
        .gap(12.)
        .w_full()
        .child(header)
        .child(note(&category(word(&f["category"])), p))
        .child(paragraph(
            &format!(
                "Affects {} · {count} location{}",
                providers(&g.providers),
                if count == 1 { "" } else { "s" }
            ),
            p,
        ))
        .child(
            col()
                .w_full()
                .padding(17.)
                .gap(0.)
                .fill(p.sunken)
                .border(1., p.border)
                .radius(12.)
                .child(crate::pages::alert_title("Why this matters", p))
                .child(paragraph(&reason, p).color(p.secondary_text)),
        )
        .child(note(
            "This text looks risky. It doesn’t mean anything ran or that data leaked.",
            p,
        ))
        .child(heading("Where it was found", p));
    let mut next = col()
        .w_full()
        .gap(8.)
        .child(heading("What to do", p).key(format!("scan-guidance-{index}")));
    let mut kinds = HashSet::new();
    for occ in &g.occurrences {
        let kind = word(&occ.finding["kind"]);
        if kinds.insert(kind) {
            next = next.child(paragraph(&advice(kind), p).color(p.secondary_text));
        }
    }
    next=next.child(paragraph(repair,p).color(p.secondary_text))
        .child(heading("Prevent this from returning",p))
        .child(paragraph("Check new agent instructions, skills and connected tools before you turn them on. Give each one only the access it needs.",p).color(p.secondary_text))
        .child(heading("Verify your change",p))
        .child(paragraph("Save your changes and run Security Check again. The fix worked if the finding has gone and the file was checked.",p).color(p.secondary_text));
    if kinds.contains("mcp-tool-definition") {
        next=next.child(paragraph("Catalyst checks a saved copy of this tool’s details. If the tool’s maker fixes it, Catalyst will see the fix the next time your agent uses the tool.",p).color(p.secondary_text))
    }
    let key = g.key.clone();
    let serial = s.scan.serial;
    let summary = format!(
        "{severity} severity: {title} ({rule})\n{reason}\n{repair}\nRun Security Check again to confirm. Reviewed doesn’t mean fixed."
    );
    let controls = row()
        .gap(12.)
        .w_full()
        .items_start()
        .flex_wrap()
        .child(run_button(
            s,
            k,
            "Check again",
            &format!("scan-again-{index}"),
            Mode::Standard,
        ))
        .child(copy(
            s,
            k,
            p,
            format!("scan-copy-{index}"),
            "Copy finding summary",
            summary,
        ))
        .child(
            crate::theme::secondary_button(
                k,
                if reviewed {
                    "Marked reviewed"
                } else {
                    "Mark reviewed"
                },
                |b| {
                    b.disabled(reviewed || s.scan.running() || s.scan.stale())
                        .on_press(move |s: &mut Desktop| {
                            if s.scan.serial == serial {
                                mark(s, &key)
                            }
                        })
                },
            )
            .key(format!("scan-review-{index}")),
        );
    let details = format!("scan-finding-technical-{index}");
    let mut bottom=col().w_full().px(24.).pt(12.).pb(16.).gap(12.).items_start().child(next).child(controls)
        .child(note("Reviewed means you’ve seen it, not that it’s fixed. It will still show up in later checks.",p))
        .child(disclosure(s,&details,"Technical details",p,k));
    if expanded(s, &details) {
        bottom = bottom.child(
            row()
                .w_full()
                .gap(12.)
                .padding(12.)
                .radius(8.)
                .fill(p.sunken)
                .border(1., p.border)
                .border_layout()
                .child(text("Rule ID").font(k.ty.ui).color(p.muted).w(128.))
                .child(
                    text(rule.to_owned())
                        .font(k.ty.ui.mono())
                        .color(p.foreground)
                        .selectable(true),
                ),
        )
    }
    // The tint of a reviewed finding follows the card's round corners.
    if reviewed && last {
        body = body.corners([0., 0., 11., 11.]);
    }
    body.child(info)
        .child(table(s, g, index, p, k))
        .child(bottom)
}
pub(super) fn view(s: &Desktop, doc: &Value, p: Palette, k: &Kit) -> El {
    let grouped = groups(list(&doc["findings"]));
    let split = grouped.partition_point(|g| rank(g.finding) <= 2);
    let mut panel = card(
        p,
        if split > 0 {
            "Needs a look"
        } else {
            "Findings"
        },
        None,
    )
    .key("scan-findings")
    .label("Security Check findings");
    let end = grouped.len();
    for (i, g) in grouped.iter().take(split).enumerate() {
        panel = panel
            .child(line(p))
            .child(article(s, g, i, i + 1 == end, p, k));
    }
    if split < grouped.len() {
        panel = panel
            .child(line(p))
            .child(row().px(24.).py(16.).child(disclosure(
                s,
                "scan-low",
                &format!("Probably fine ({})", grouped.len() - split),
                p,
                k,
            )));
        if expanded(s, "scan-low") {
            for (i, g) in grouped.iter().enumerate().skip(split) {
                panel = panel
                    .child(line(p))
                    .child(article(s, g, i, i + 1 == end, p, k));
            }
        }
    }
    panel
}
