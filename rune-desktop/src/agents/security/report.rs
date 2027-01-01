use super::*;

/// What a check leaves out, in words. None for one this app does not know.
fn gap(name: &str) -> Option<&'static str> {
    Some(match name {
        "claude_additional_instructions" => "Additional Claude Code instructions",
        "claude_managed_drop_ins" => "Claude Code settings files from your organization",
        "claude_managed_mdm_registry" => "Claude Code settings from your organization",
        "claude_managed_server_policy" => "Claude Code server settings from your organization",
        "claude_managed_unsupported_os" => "Claude Code settings for this {device}",
        "claude_non_command_hook" => "Claude Code automatic actions",
        "claude_unsupported_mcp_identity" => "Claude Code connected tool Catalyst can’t identify",
        "codex_additional_hooks" => "Additional Codex automatic actions",
        "codex_additional_instructions" => "Additional Codex instructions",
        "codex_nested_project_settings" => "Codex settings in folders inside a project",
        "codex_non_command_hook" => "Codex automatic actions",
        "codex_unsupported_mcp_identity" => "Codex connected tool Catalyst can’t identify",
        "muse_instructions" => "Your own Muse Code rules and memory",
        "muse_skills" => "Skills from Muse Code plugins",
        "muse_mcp" => "Muse Code connected tools",
        "muse_unsupported_mcp_identity" => "Muse Code connected tool Catalyst can’t identify",
        "muse_non_command_hook" => "Muse Code automatic actions",
        "remote_mcp_identity" => "Online connected tool",
        "skill_deep_scan" => "Code inside skills, which the deep Security Check reads",
        _ => return None,
    })
}
fn skip_reason(skip: &Value, device: &str) -> String {
    match gap(word(&skip["detail"])) {
        Some(known) => known,
        None => match word(&skip["reason"]) {
            "absent" => "File missing",
            "unsupported_surface" => "Not covered",
            "permission" => "Couldn’t open",
            "malformed" => "Settings unreadable",
            "oversize" => "File size limit reached",
            "invalid_text" => "Not plain text",
            "symlink" => "Shortcut skipped",
            "special_file" => "Skipped",
            "vanished_or_raced" => "File changed during scan",
            "artifact_budget" => "File limit reached",
            "root_budget" => "Project limit reached",
            "entry_budget" => "Too many files in folder",
            "byte_budget" => "Scan size limit reached",
            "time_budget" => "Scan time limit reached",
            "evaluator_unavailable" => "Check unavailable",
            "stored_definition_unavailable" => "Tool details missing",
            "read_failed" => "Unable to read file",
            "skill_deep_scan_unavailable" => "The deep Security Check of skills was incomplete",
            "project_deep_scan_unavailable" => {
                "The deep Security Check of the project was incomplete"
            }
            other => return human(other),
        },
    }
    .replace("{device}", device)
}
fn skip_title(skip: &Value) -> String {
    let mut parts = Vec::new();
    let agent = word(&skip["provider"]);
    if !agent.is_empty() {
        parts.push(provider(agent).to_owned())
    }
    parts.push(word(&skip["label"]).to_owned());
    let root = count(&skip["root_ordinal"]);
    if root > 0 {
        parts.push(format!("Project {root}"))
    }
    parts.push(human(word(&skip["scope"])));
    parts.join(" · ")
}

fn quantity(n: u64, noun: &str) -> String {
    format!("{n} {noun}{}", if n == 1 { "" } else { "s" })
}
fn report_title(doc: &Value) -> String {
    let summary = &doc["summary"];
    let findings = count(&summary["findings"]);
    if findings > 0 {
        return quantity(findings, "finding");
    }
    if count(&summary["scanned"]) == 0 {
        let agents = list(&doc["providers"]);
        if agents
            .iter()
            .any(|a| a["installed"] == true || a["governed"] == true)
        {
            return "Nothing to check".into();
        }
        if agents.iter().any(|a| a["evidence_unknown"] == true) {
            return "Catalyst couldn’t confirm your agents".into();
        }
        return "No agents found".into();
    }
    if doc["scope"]["coverage"] == "partial" {
        "Check incomplete"
    } else {
        "No findings"
    }
    .into()
}

fn checked_agents(doc: &Value) -> String {
    list(&doc["providers"])
        .iter()
        .filter(|a| count(&a["scanned"]) > 0)
        .map(|a| provider(word(&a["name"])))
        .collect::<Vec<_>>()
        .join(", ")
}

fn coverage(doc: &Value) -> &'static str {
    match word(&doc["scope"]["coverage"]) {
        "complete" => "Complete",
        "partial" => "Incomplete",
        _ => "Nothing to check here",
    }
}

fn chip(p: Palette, caption: &str, dot: bool) -> El {
    let tone = match caption {
        "Complete" | "Checked" => p.success,
        "Incomplete" | "Medium" => p.warning,
        "Critical" | "High" => p.danger,
        _ => p.neutral,
    };
    let mut chip = row()
        .gap(4.)
        .items_center()
        .h(24.)
        .px(9.)
        .radius(12.)
        .fill(tone.bg)
        .border(1., tone.border);
    if dot {
        chip = chip.child(el().size(6., 6.).radius(3.).fill(tone.fg))
    }
    chip.child(label(caption, 12., 500., tone.fg))
}

fn callout(p: Palette, warning: bool, title: &str) -> El {
    let (fill, edge) = if warning {
        (p.warning_surface, p.warning.border)
    } else {
        (p.sunken, p.border)
    };
    col()
        .w_full()
        .padding(17.)
        .gap(2.)
        .radius(12.)
        .fill(fill)
        .border(1., edge)
        .child(crate::pages::alert_title(title, p))
}
/// A sentence inside a callout.
fn remark(message: &str, p: Palette) -> El {
    paragraph(message, p).color(p.secondary_text)
}
fn coverage_notes(s: &Desktop, doc: &Value, p: Palette, k: &Kit, when: &str, mut body: El) -> El {
    // Every sentence here stands in a callout.
    let note = remark;
    if s.scan.stale() {
        body = body.child(callout(p, true, "This result is out of date").child(note(
            &format!("The latest check didn’t finish, so this is the result from {when}."),
            p,
        )));
    }
    let scope = &doc["scope"];
    let summary = &doc["summary"];
    let scanned = quantity(count(&summary["scanned"]), "item");
    let has_findings = count(&summary["findings"]) > 0;
    if scope["coverage"] == "partial" {
        let mut warning = callout(p, true, "Check incomplete")
            .child(note(
                &format!("{scanned} checked · {}.", gap_summary(doc)),
                p,
            ))
            .child(note(
                if has_findings {
                    "The findings below cover only what was checked."
                } else {
                    "Nothing found in what was checked, but some items couldn’t be checked."
                },
                p,
            ));
        let skipped = |reasons: &[&str]| {
            list(&doc["skips"])
                .iter()
                .any(|skip| reasons.contains(&word(&skip["reason"])))
        };
        if skipped(&[
            "permission",
            "read_failed",
            "malformed",
            "invalid_text",
            "vanished_or_raced",
            "stored_definition_unavailable",
        ]) {
            warning = warning.child(note(
                "Catalyst couldn’t open the files listed under Not checked. Check you have access to them, then try again.",
                p,
            ));
        }
        if scope["regexp2_exhausted"] == true
            || skipped(&[
                "oversize",
                "artifact_budget",
                "root_budget",
                "entry_budget",
                "byte_budget",
                "time_budget",
            ])
        {
            warning = warning.child(note(
                "Some items reached a size or time limit. Trying again checks them under the same limits.",
                p,
            ));
        }
        let retry = run_button(s, k, "Try again", "scan-retry", s.scan.mode);
        body = body.child(
            warning.child(note(
                "Trying again only reruns the check. It reads your agent settings and doesn’t change them.",
                p,
            )).child(row().child(retry)),
        );
    } else if scope["coverage"] == "complete" && !has_findings {
        let mut desc = format!("{scanned} checked");
        let checked = checked_agents(doc);
        if !checked.is_empty() {
            desc.push_str(&format!(" for {checked}"))
        }
        let roots = count(&scope["known_roots"]);
        if roots > 0 {
            desc.push_str(&format!(" and {}", quantity(roots, "project folder")))
        }
        body = body.child(
            callout(p, false, "No issues flagged in the items checked")
            .child(note(&format!("{desc} · {when}"), p))
            .child(note(
                    "This covers the items in this check’s scope. It does not show that nothing else is wrong.",
                    p,
                )),
        );
    }
    body
}
fn overview(doc: &Value, p: Palette, when: &str, width: f32) -> El {
    let summary = &doc["summary"];
    let mut badges = row()
        .items_center()
        .gap(8.)
        .child(chip(p, coverage(doc), true));
    if let Some(level) = summary["max_severity"].as_str() {
        badges = badges.child(chip(p, &human(level), false));
    }
    badges = badges.child(label(when, 12., 400., p.muted));
    let metric = |name: &str, key: &str| {
        col()
            .key(format!("scan-count-{key}"))
            .w(0.)
            .min_w(0.)
            .grow(1.)
            .gap(8.)
            .child(
                text(name.to_owned())
                    .font(TextStyle::new(14., 400.).lh(20.))
                    .color(p.muted),
            )
            .child(
                text(count(&summary[key]).to_string())
                    .font(
                        TextStyle::new(if width < 900. { 20. } else { 24. }, 600.)
                            .lh(if width < 900. { 28. } else { 32. })
                            .mono(),
                    )
                    .color(p.foreground)
                    .truncate(),
            )
    };
    let pair = || {
        if width < 1100. {
            row().w_full().gap(16.)
        } else {
            row().w(0.).grow(1.).gap(16.)
        }
    };
    let metrics = if width < 1100. { col() } else { row() }
        .w_full()
        .px(24.)
        .py(16.)
        .gap(16.)
        .child(
            pair()
                .child(metric("Checked", "scanned"))
                .child(metric("Skipped", "skipped")),
        )
        .child(
            pair()
                .child(metric("Read in part", "truncated"))
                .child(metric("Unavailable", "unavailable")),
        );
    let mut panel = card(p, &report_title(doc), Some(badges))
        .key("scan-report")
        .child(line(p))
        .child(metrics);
    if let (Some(score), Some(level)) = (
        summary["skill_risk_score"].as_u64(),
        summary["skill_risk_level"].as_str(),
    ) {
        let details = format!("{} · {score}/100", human(&level.to_lowercase()));
        panel = panel.child(top_item(
            p,
            "Highest skill risk",
            "",
            label(details, 14., 400., p.foreground),
        ));
    }
    panel
}

fn technical(doc: &Value, p: Palette) -> El {
    let summary = &doc["summary"];
    let scope = &doc["scope"];
    let corpus = &doc["corpus"];
    let checked = checked_agents(doc);
    let mut rows = vec![
        ("Checked at", word(&doc["scanned_at"]).to_owned()),
        ("Coverage", coverage(doc).to_owned()),
        (
            "Agents checked",
            if checked.is_empty() {
                "None".to_owned()
            } else {
                checked
            },
        ),
        (
            "Items",
            format!(
                "{} found · {} checked · {} skipped · {} unavailable · {} shortened",
                count(&summary["discovered"]),
                count(&summary["scanned"]),
                count(&summary["skipped"]),
                count(&summary["unavailable"]),
                count(&summary["truncated"])
            ),
        ),
        (
            "Rules",
            format!(
                "{} · {} rules",
                word(&corpus["version"]),
                count(&corpus["rule_count"])
            ),
        ),
    ];
    if let Some(version) = corpus["skill_version"].as_str() {
        rows.push((
            "Skill rules",
            format!("{version} · {} rules", count(&corpus["skill_rule_count"])),
        ));
    }
    let packs = &corpus["structural_rules"];
    if packs.is_object() {
        rows.push((
            "Security audit pack SHA-256",
            word(&packs["security_audit_sha256"]).to_owned(),
        ));
        rows.push((
            "Secrets pack SHA-256",
            word(&packs["secrets_sha256"]).to_owned(),
        ));
    }
    rows.push((
        "Known project roots",
        count(&scope["known_roots"]).to_string(),
    ));
    for (n, what, how) in [
        (&summary["findings_omitted"], "finding detail", "omitted"),
        (&summary["skips_omitted"], "skip detail", "omitted"),
        (&scope["roots_omitted"], "project root", "omitted"),
        (&summary["strings_truncated"], "report label", "shortened"),
    ] {
        if count(n) > 0 {
            rows.push(("Left out", format!("{} {how}", quantity(count(n), what))))
        }
    }
    if scope["regexp2_exhausted"] == true {
        rows.push((
            "Pattern matching",
            "Reached its evaluation time limit".into(),
        ))
    }
    let mut panel = col()
        .w_full()
        .radius(8.)
        .border(1., p.border)
        .border_layout()
        .fill(p.sunken)
        .padding(12.)
        .gap(8.);
    for (name, value) in rows {
        let style = TextStyle::new(14., 400.).lh(20.);
        let font = if name == "Checked at" {
            style.mono()
        } else {
            style
        };
        panel = panel.child(
            row()
                .w_full()
                .gap(12.)
                .child(text(name).font(style).w(128.).color(p.muted).wrap())
                .child(
                    text(value)
                        .font(font)
                        .w(0.)
                        .grow(1.)
                        .min_w(0.)
                        .color(p.foreground)
                        .wrap_anywhere(),
                ),
        );
    }
    panel
}

pub(super) fn view(
    s: &Desktop,
    doc: &Value,
    p: Palette,
    k: &Kit,
    device: &str,
    body: El,
    width: f32,
) -> El {
    let when = crate::history::time(s, word(&doc["scanned_at"]), true);
    let mut body = coverage_notes(s, doc, p, k, &when, body).child(overview(doc, p, &when, width));
    let advice = list(&doc["checker_advice"]);
    if !advice.is_empty() {
        let mut panel = card(p, "Model review", None);
        for a in advice {
            let message = match word(&a["status"]) {
                "review_recommended" => "Review recommended",
                "no_additional_concern" => "No additional concern",
                "no_eligible_evidence" => "Nothing to review",
                _ => "Model check unavailable",
            };
            let n = count(&a["reviewed"]);
            let details = if n > 0 {
                format!("{} reviewed by the model", quantity(n, "finding"))
            } else {
                String::new()
            };
            panel = panel.child(top_item(
                p,
                provider(word(&a["provider"])),
                &details,
                label(message, 14., 400., p.foreground),
            ));
        }
        body = body.child(panel);
    }
    let skips = list(&doc["skips"]);
    if !skips.is_empty() {
        let mut panel = card(p, "Not checked", None);
        for skip in skips {
            panel = panel.child(item(
                p,
                &skip_title(skip),
                &skip_reason(skip, device),
                None,
                el(),
            ));
        }
        body = body.child(panel);
    }
    let left_out = list(&doc["not_covered"]);
    if !left_out.is_empty() {
        let mut panel = card(p, "Not covered by this check", None);
        for row in left_out {
            let surface = word(&row["surface"]);
            let words = gap(surface).map_or_else(|| human(surface), str::to_owned);
            panel = panel.child(item(
                p,
                provider(word(&row["provider"])),
                &words.replace("{device}", device),
                None,
                el(),
            ));
        }
        body = body.child(panel);
    }
    let agents = list(&doc["providers"]);
    if !agents.is_empty() {
        let mut panel = card(p, "Agents", None).label("Checked agents");
        for a in agents {
            let state = if a["governed"] == true {
                "Checked"
            } else if a["installed"] == true {
                "Off"
            } else {
                "Not installed"
            };
            let mut detail = format!(
                "{} checked · {} skipped · {} unavailable",
                count(&a["scanned"]),
                count(&a["skipped"]),
                count(&a["unavailable"])
            );
            let shortened = count(&a["truncated"]);
            if shortened > 0 {
                detail.push_str(&format!(" · {shortened} shortened"))
            }
            panel = panel.child(item(
                p,
                provider(word(&a["name"])),
                &detail,
                None,
                chip(p, state, true),
            ));
        }
        body = body.child(panel);
    }
    let mut details = col().w_full().gap(8.).child(row().child(disclosure(
        s,
        "scan-technical",
        "Technical details",
        p,
        k,
    )));
    if expanded(s, "scan-technical") {
        details = details.child(technical(doc, p))
    }
    body.child(details)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn partial_checks_and_unknown_agents_do_not_claim_a_clean_report() {
        let mut doc = json!({"scope":{"coverage":"partial"},"summary":{"scanned":4,"findings":0},"providers":[]});
        assert_eq!(report_title(&doc), "Check incomplete");
        doc["summary"]["findings"] = json!(3);
        assert_eq!(report_title(&doc), "3 findings");
        doc["summary"] = json!({"scanned":0,"findings":0});
        doc["providers"] = json!([{"evidence_unknown":true}]);
        assert_eq!(report_title(&doc), "Catalyst couldn’t confirm your agents");
        doc["providers"][0]["installed"] = json!(true);
        assert_eq!(report_title(&doc), "Nothing to check");
    }

    #[test]
    fn skipped_items_use_reported_project_and_specific_gap() {
        let skip = json!({"provider":"claude-code","scope":"project","root_ordinal":2,"label":"settings","reason":"unsupported_surface","detail":"claude_managed_unsupported_os"});
        assert_eq!(
            skip_title(&skip),
            "Claude Code · settings · Project 2 · Project"
        );
        assert_eq!(skip_reason(&skip, "PC"), "Claude Code settings for this PC");
        assert_eq!(
            skip_reason(&json!({"reason":"permission"}), "Mac"),
            "Couldn’t open"
        );
    }

    #[test]
    fn what_a_check_never_reads_is_listed() {
        let doc = json!({"scanned_at":"2026-12-30T09:00:00Z","scope":{"coverage":"complete"},
            "summary":{"scanned":4,"findings":0},"not_covered":[
                {"provider":"muse","surface":"muse_skills"},
                {"provider":"codex","surface":"something_new"}]});
        let mut rt = rune::Runtime::new(
            Desktop::default(),
            |s, _| {
                let p = Palette::new(false);
                let kit = crate::theme::kit(false);
                view(
                    s,
                    s.docs.get("scan").unwrap_or(&Value::Null),
                    p,
                    &kit,
                    "Mac",
                    col(),
                    1000.,
                )
            },
            (1000., 1400.),
            rune::Env::new(false, 1.),
        );
        rt.update(|s, _| {
            s.docs.insert("scan", doc);
        });
        rt.frame(0.);
        let shown: Vec<_> = rt.elements().into_iter().filter_map(|e| e.text).collect();
        for words in [
            "Not covered by this check",
            "Skills from Muse Code plugins",
            "Something new",
        ] {
            assert!(shown.iter().any(|t| t == words), "{words} in {shown:?}");
        }
    }

    #[test]
    fn report_metrics_follow_the_window_breakpoint() {
        let doc: Value = serde_json::from_str(include_str!(
            "../../../../desktop/src/cli/__fixtures__/scan__clean.json.golden"
        ))
        .unwrap();
        for width in [899., 960., 1099., 1100., 1280.] {
            let mut rt = rune::Runtime::new(
                doc.clone(),
                |doc, cx| overview(doc, Palette::new(false), "Today", cx.window_size().0),
                (width, 680.),
                rune::Env::new(false, 1.),
            );
            rt.frame(0.);
            let top = |key| rt.presented(key).unwrap().0[1];
            assert_eq!(top("scan-count-scanned"), top("scan-count-skipped"));
            assert_eq!(top("scan-count-truncated"), top("scan-count-unavailable"));
            assert_eq!(
                top("scan-count-scanned") == top("scan-count-truncated"),
                width >= 1100.,
                "window {width}"
            );
        }
    }
}
