use super::*;

fn card(name: &str, action: Option<El>, p: Palette) -> El {
    let mut header = row()
        .w_full()
        .px(24.)
        .py(16.)
        .gap(8.)
        .items_start()
        .flex_wrap()
        .child(
            crate::shell::heading(name, p)
                .font(TextStyle::new(16., 700.).family(rune::Family::Mono).lh(24.))
                .grow(1.),
        );
    if let Some(button) = action {
        header = header.child(button)
    }
    col()
        .w_full()
        .padding(1.)
        .radius(12.)
        .fill(p.card)
        .border(1., p.border)
        .shadow(1., 3., rune::Color::BLACK.alpha(0.08))
        .label(name)
        .child(header)
}

fn line(p: Palette) -> El {
    el().w_full().h(1.).fill(p.border)
}
fn item() -> El {
    row().w_full().px(24.).py(16.).gap(8.).items_center()
}
fn body(value: impl Into<String>, p: Palette) -> El {
    text(value.into())
        .font(TextStyle::new(14., 400.).lh(20.))
        .color(p.foreground)
        .wrap_anywhere()
}

fn disclosure(s: &Desktop, id: String, name: &str, p: Palette) -> (El, bool) {
    let open = s.workspace.expanded.contains(&id);
    let button = bar(id.clone(), name, p, move |s| {
        toggle(&mut s.workspace.expanded, &id)
    })
    .h(32.)
    .gap(6.)
    .checked(open)
    .child(crate::branding::lucide(
        if open {
            "chevron-down"
        } else {
            "chevron-right"
        },
        16.,
        p.secondary_text,
    ))
    .child(label(name, 14., 600., p.secondary_text));
    (button, open)
}

fn rule_status(rule: &Value) -> (&'static str, &'static str) {
    if rule["released"] == true {
        return ("Released", "This rule is no longer active in this session.");
    }
    match field(rule, "check") {
        "" | "pending" => (
            "Pending",
            "Catalyst is still working out how to check this rule.",
        ),
        v if v.starts_with("advisory") => (
            "Reminder only",
            "Catalyst reminds the agent of this rule but doesn’t check it automatically.",
        ),
        _ => (
            "Checked",
            "Catalyst checks this rule automatically. Results appear in the timeline.",
        ),
    }
}

fn editor(rule: &Value, read_only: bool) -> Option<&str> {
    rule["uid"].as_str().filter(|id| {
        !read_only && !id.is_empty() && rule["released"] != true && locked(rule).is_none()
    })
}

fn rule_card(
    s: &Desktop,
    doc: &Value,
    read_only: bool,
    p: Palette,
    k: &Kit,
    layers: &mut Vec<El>,
) -> El {
    let mut out = card(
        "Rules",
        (!read_only).then(|| add(k, "Add rule", "session:add-rule", "chat-add-rule", false)),
        p,
    );
    let mut popup = k.clone();
    popup.metrics.popup_row = Some(rune_kit::PopupRowMetrics {
        height: 32.,
        radius: 6.,
    });
    let mut empty = true;
    for (i, rule) in array(&doc["constraints"])
        .iter()
        .enumerate()
        .filter(|(_, r)| read_only || r["released"] != true)
    {
        empty = false;
        let (status, description) = rule_status(rule);
        let key = format!("goal-rule-{}-{i}", reference(doc));
        let trigger = format!("{key}-menu");
        let open = s.workspace.menu == Some("goal-rule") && s.workspace.expanded.contains(&trigger);
        let mut options = rune_kit::Menu::new(key.clone())
            .label("Rule actions")
            .open(open)
            .trigger(
                bar(trigger.clone(), "Rule actions", p, move |s| {
                    s.workspace
                        .expanded
                        .retain(|id| !id.starts_with("goal-rule-") || !id.ends_with("-menu"));
                    s.workspace.menu = (!open).then_some("goal-rule");
                    if !open {
                        s.workspace.expanded.insert(trigger.clone());
                    }
                })
                .size(32., 32.)
                .center()
                .child(crate::branding::lucide("ellipsis", 16., p.secondary_text)),
            )
            .on_close(|s: &mut Desktop| s.workspace.menu = None)
            .placement(rune_kit::Placement::BottomEnd)
            .min_width(176.);
        let uid = editor(rule, read_only);
        let id = field(rule, "id");
        let words = field(rule, "text");
        // A saved record shows the whole rule. A live one keeps to a line, and
        // its id tells rules that begin alike apart.
        let line_of = if read_only {
            body(words, p)
        } else {
            text(words.to_owned())
                .font(TextStyle::new(14., 400.).lh(20.))
                .color(p.foreground)
                .truncate()
                .w_full()
                .help(words.to_owned())
        };
        let mut title = col()
            .min_w(0.)
            .grow(1.)
            .shrink()
            .gap(2.)
            .child(line_of)
            .child(rule_id(rule, p));
        if let Some(uid) = uid {
            let target = uid.to_owned();
            title = bar(
                format!("edit-rule-{id}"),
                format!("{words} {id}"),
                p,
                move |s| begin(s, Edit::ExistingRule, Some(&target)),
            )
            .min_w(0.)
            .grow(1.)
            .shrink()
            .child(title);
            let id = uid.to_owned();
            options = options.item(
                rune_kit::MenuItem::new("Edit…")
                    .shortcut("↩")
                    .key(format!("{key}-edit"))
                    .on_select(move |s: &mut Desktop| begin(s, Edit::ExistingRule, Some(&id))),
            );
        }
        let help_key = key.clone();
        options = options.item(
            rune_kit::MenuItem::new("About this status")
                .key(format!("{key}-about"))
                .on_select(move |s: &mut Desktop| {
                    status_help::open(s, help_key.clone(), status, description)
                }),
        );
        if let Some(uid) = uid {
            let session = reference(doc).to_owned();
            let uid = uid.to_owned();
            let remove = rune_kit::MenuItem::new("Remove")
                .description(id.to_owned())
                .key(format!("{key}-remove"))
                .danger(true)
                .disabled(!edits::supported(s, edits::Change::Remove(&uid)))
                .on_select(move |s: &mut Desktop| {
                    edits::remove(s, &session, edits::Change::Remove(&uid))
                });
            options = options.separator().item(remove);
        }
        let mut controls = row().gap(8.).items_center().child(
            row()
                .h(24.)
                .px(9.)
                .center()
                .radius(12.)
                .fill(p.neutral.bg)
                .border(1., p.neutral.border)
                .help(description)
                .child(label(status, 12., 500., p.neutral.fg)),
        );
        if !read_only && let Some(reason) = locked(rule) {
            controls = controls.child(
                rune::icon(crate::branding::lucide_icon("lock"), 14.)
                    .color(p.muted)
                    .role("img")
                    .label(reason)
                    .help(reason),
            );
        }
        out = out.child(line(p)).child(
            item()
                .child(title)
                .child(controls.child(options.build(&popup, layers))),
        );
    }
    if empty {
        out = out.child(line(p)).child(item().child(label(
            "No rules for this session",
            14.,
            500.,
            p.muted,
        )))
    }
    out
}

fn add(k: &Kit, title: &str, command_id: &'static str, key: &str, disabled: bool) -> El {
    crate::theme::secondary_button(k, title, |b| {
        b.disabled(disabled)
            .icon(&glyphs::PLUS)
            .on_press(move |s: &mut Desktop| command(s, command_id))
    })
    .press_on_return()
    .px(10.)
    .key(key)
}

fn protection(s: &Desktop, doc: &Value, p: Palette, k: &Kit) -> El {
    let saved = edits::protection_pending(s, doc);
    let room = remaining(doc);
    let mut out = card(
        "Protected files",
        room.map(|n| {
            add(
                k,
                "Protect files",
                "session:protect-files",
                "chat-protect",
                n == 0 || saved,
            )
        }),
        p,
    );
    let Some(_) = room else {
        return out.child(line(p)).child(item().child(label(
            "Update Catalyst to protect files.",
            12.,
            400.,
            p.muted,
        )));
    };
    let mut empty = true;
    for preset in array(&doc["protection"]["presets"])
        .iter()
        .filter(|v| v["status"] == "active")
    {
        empty = false;
        let mut paths = col().min_w(0.).grow(1.).shrink();
        for path in array(&preset["paths"]).iter().filter_map(Value::as_str) {
            paths = paths.child(
                text(path.to_owned())
                    .font(TextStyle::new(12., 400.).family(rune::Family::Mono).lh(16.))
                    .color(p.foreground)
                    .wrap_anywhere(),
            )
        }
        let id = field(preset, "id").to_owned();
        let name = array(&preset["paths"])
            .iter()
            .filter_map(Value::as_str)
            .collect::<Vec<_>>()
            .join(", ");
        let session = reference(doc).to_owned();
        let preset_id = id.clone();
        let remove = Button::new("Remove")
            .variant(ButtonVariant::Ghost)
            .disabled(saved || !edits::supported(s, edits::Change::Unprotect(&id)))
            .on_press(move |s: &mut Desktop| {
                edits::remove(s, &session, edits::Change::Unprotect(&preset_id))
            })
            .build(k)
            .key(format!("unprotect-{id}"))
            .h(32.)
            .px(12.)
            .press_on_return()
            .label(format!("Remove protection for {name}"));
        out = out.child(line(p)).child(item().child(paths).child(remove));
    }
    if empty {
        out =
            out.child(line(p))
                .child(item().child(label("No protected files", 14., 500., p.muted)))
    }
    out
}

fn pending_drift(doc: &Value) -> Vec<&Value> {
    let drift = &doc["drift"];
    let answered: HashSet<_> = array(&drift["resolutions"])
        .iter()
        .filter(|r| r["outcome"] == "applied")
        .map(|r| field(r, "id"))
        .collect();
    array(&drift["questions"])
        .iter()
        .filter(|q| {
            q["goal_revision"] == doc["goal"]["revision"] && !answered.contains(field(q, "id"))
        })
        .collect()
}

fn scope(mut out: El, goal: &Value, current: bool, p: Palette) -> El {
    for (key, title) in [
        (
            "area_paths",
            if current { "Protected files" } else { "Files" },
        ),
        ("requirements", if current { "" } else { "Must do" }),
        ("non_goals", "Not part of this task"),
    ] {
        let values = array(&goal[key]);
        if values.is_empty() {
            continue;
        }
        let mut list = col().w_full().gap(4.);
        if !title.is_empty() {
            list = list.child(label(title, 12., 600., p.muted))
        }
        for value in values.iter().filter_map(Value::as_str) {
            list = list.child(body(format!("•  {value}"), p));
        }
        out = out.child(list);
    }
    out
}

fn goal_card(s: &Desktop, doc: &Value, read_only: bool, p: Palette, k: &Kit) -> El {
    let goal = &doc["goal"];
    let value = field(goal, "text");
    let released = goal["status"] == "released";
    let has = !value.trim().is_empty() && !released;
    let extracted = goal["source"] == "extracted";
    let edit = (!read_only).then(|| {
        crate::shell::button(k, if has { "Edit goal…" } else { "Set goal…" }, |s| {
            command(s, "session:edit-goal")
        })
        .key("chat-edit-goal")
    });
    let mut content = col().w_full().gap(12.).px(24.).py(16.);
    let statement = if read_only && value.is_empty() {
        "No goal recorded.".into()
    } else if read_only {
        value.to_owned()
    } else if released {
        "Not checking a goal until you give a new task.".into()
    } else if !has {
        "No goal yet.".into()
    } else if extracted {
        format!("We think you want: {value}")
    } else {
        value.to_owned()
    };
    if !read_only {
        let note = match field(&doc["intent_capture"], "status") {
            "" | "applied" => None,
            "pending" => Some("Working out your goal…".to_owned()),
            "unavailable" => Some("Catalyst couldn’t work out your goal.".to_owned()),
            _ => Some(format!(
                "In {}, tell it where your plan file is.",
                crate::pages::provider(field(doc, "tool"))
            )),
        };
        if let Some(note) = note {
            content = content.child(label(note, 12., 400., p.muted).wrap_anywhere())
        }
    }
    content = content.child(body(statement, p));
    if has || read_only {
        content = scope(content, goal, !read_only, p)
    }
    if has && !read_only {
        if extracted {
            content = content.child(crate::shell::button(k, "That’s not right", |s| {
                command(s, "session:edit-goal")
            }))
        }
        let mut note = String::from(if extracted {
            "Read from your prompt"
        } else {
            "Set by you"
        });
        if goal["status"] == "complete" {
            note.push_str(" · Done")
        }
        let updated = field(goal, "updated_at");
        if !updated.is_empty() {
            note.push_str(&format!(
                " · updated {}",
                crate::history::time(s, updated, true)
            ))
        }
        content = content.child(
            text(note)
                .font(TextStyle::new(12., 400.).lh(18.))
                .color(p.muted)
                .wrap_anywhere(),
        );
    }
    let plan: Vec<_> = array(&doc["agent_plan"])
        .iter()
        .filter_map(Value::as_str)
        .filter(|task| !task.trim().is_empty())
        .collect();
    if !plan.is_empty() {
        content=content.child(line(p)).child(label("Agent's plan",12.,600.,p.muted))
            .child(label("The agent’s own to-do list. Your goal always comes first. The plan can’t add to it.",12.,400.,p.muted).wrap_anywhere());
        for (i, task) in plan.iter().enumerate() {
            if i == 5 {
                let (button, open) = disclosure(
                    s,
                    format!("goal-plan-{}", reference(doc)),
                    &format!("Show all {} tasks", plan.len()),
                    p,
                );
                content = content.child(button);
                if !open {
                    break;
                }
            }
            content = content.child(body(format!("{}. {task}", i + 1), p));
        }
    }
    let history = array(&doc["goal_history"]);
    if !history.is_empty() {
        let (button, open) = disclosure(
            s,
            format!("goal-history-{}", reference(doc)),
            "Previous goals",
            p,
        );
        content = content.child(button);
        if open {
            for prior in history {
                content = content
                    .child(line(p))
                    .child(body(field(prior, "text"), p))
                    .child(label(
                        format!("Version {}", prior["revision"]),
                        12.,
                        400.,
                        p.muted,
                    ));
                content = scope(content, prior, false, p);
            }
        }
    }
    card("Goal", edit, p)
        .key("session-goal")
        .child(line(p))
        .child(content)
}

fn technical(s: &Desktop, doc: &Value, p: Palette) -> El {
    let (button, open) = disclosure(
        s,
        format!("goal-technical-{}", reference(doc)),
        "Technical details",
        p,
    );
    let mut out = col().w_full().gap(8.).child(button);
    if !open {
        return out;
    }
    let mut values = vec![
        ("Project", field(doc, "project_root").to_owned()),
        ("Session", field(doc, "session_id").to_owned()),
    ];
    if let Some(n) = doc["goal"]["revision"].as_u64() {
        values.push(("Goal revision", n.to_string()))
    }
    let policy = &doc["alignment_policy"];
    let mode = match field(policy, "mode") {
        "inactive" | "off" => "Off",
        "block" if doc["advisory_only"] != true => "Block",
        "block" | "notify" => "Warn",
        _ => "",
    };
    if !mode.is_empty() {
        let source = match field(policy, "source") {
            "config" => "Configuration",
            "managed-invalid" => {
                "Your organization’s rules couldn’t be read. Ask your administrator."
            }
            "no-goal" => "No active goal",
            other => other,
        };
        let mut checks = vec![
            mode.to_owned(),
            source.to_owned(),
            crate::history::time(s, field(policy, "observed_at"), true),
        ];
        if let Some(commit) = policy["commit"].as_str().filter(|v| !v.is_empty()) {
            checks.push(format!(
                "hook build {}",
                commit.chars().take(7).collect::<String>()
            ))
        }
        checks.retain(|v| !v.is_empty());
        values.push(("Goal checks", checks.join(" · ")))
    }
    let inference = &doc["inference"];
    let provider = field(inference, "provider");
    let model = field(inference, "model");
    if !provider.trim().is_empty() && !model.trim().is_empty() {
        let parts = [
            crate::pages::provider(provider),
            model,
            field(inference, "effort"),
        ];
        values.push((
            "Checked with",
            parts
                .into_iter()
                .filter(|v| !v.trim().is_empty())
                .collect::<Vec<_>>()
                .join(" · "),
        ))
    }
    if let Some(timeline) = s
        .docs
        .get("timeline")
        .filter(|d| timeline_items(d, reference(doc)).is_some())
    {
        let paths: Vec<_> = array(&timeline["session"]["instruction_files"])
            .iter()
            .filter_map(|f| f["path"].as_str())
            .collect();
        if !paths.is_empty() {
            values.push(("Instruction files", paths.join("\n")))
        }
    }
    for (name, value) in values {
        out = out.child(
            row()
                .w_full()
                .gap(12.)
                .child(label(name, 12., 500., p.muted).w(120.))
                .child(body(value, p).min_w(0.).grow(1.).shrink()),
        );
    }
    out
}

pub(in crate::workspace) fn view(
    s: &Desktop,
    doc: &Value,
    p: Palette,
    k: &Kit,
    layers: &mut Vec<El>,
) -> El {
    let mut page = scroll(&format!("goal-page-{}", reference(doc)))
        .px(32.)
        .py(24.)
        .gap(24.);
    let read_only = menu(s).is_none();
    // An open dialog shows its own refusal.
    if s.workspace.action.is_none() {
        page = page.children(edits::error(s, p, k));
    }
    if read_only {
        page = page.child(body("This is a restored record of a previous session.", p))
    } else {
        #[cfg(any(test, feature = "fixture-preview"))]
        {
            let review = &doc["transfer_review"];
            page = page.children(crate::history::handover::transfer(s, review, None, p));
        }
        if crate::history::handover::has_readiness(doc) {
            let body = crate::history::handover::readiness(s, doc, p, k);
            page = page.child(
                card("Ready to hand over?", None, p)
                    .child(line(p))
                    .child(item().child(body)),
            );
        }
        page = page.children(replies::notices(s, doc, p, k));
        let questions = array(&doc["questions"]);
        if !questions.is_empty() {
            let mut decisions = card("Decisions", None, p).key("session-decisions");
            for question in questions {
                decisions = decisions
                    .child(line(p))
                    .child(crate::history::session_decision(s, doc, question, p, k));
            }
            page = page.child(decisions);
        }
        let pending = pending_drift(doc);
        let legacy = if doc["drift"]["questions"].is_array() {
            ""
        } else {
            field(&doc["drift"], "pending_question")
        };
        if !pending.is_empty() || !legacy.is_empty() {
            let mut drift = card("Off-goal questions", None, p);
            for question in pending {
                let mut info = col()
                    .grow(1.)
                    .shrink()
                    .min_w(0.)
                    .gap(4.)
                    .child(body(field(question, "question"), p))
                    .child(label(
                        crate::history::time(s, field(question, "at"), true),
                        12.,
                        400.,
                        p.muted,
                    ));
                for path in array(&question["paths"]).iter().filter_map(Value::as_str) {
                    info = info.child(label(path, 12., 400., p.muted).wrap_anywhere());
                }
                let retry = replies::retry(s, doc, question, k);
                drift = drift
                    .child(line(p))
                    .child(item().child(info).children(retry));
            }
            if !legacy.is_empty() {
                drift = drift.child(line(p)).child(item().child(body(legacy, p)))
            }
            let agent = crate::pages::provider(field(doc, "tool"));
            let how = if doc["drift_approval"] == true && legacy.is_empty() {
                format!(
                    "Reply in {agent} from any device, or allow only this exact action once on this {}.",
                    if s.windows { "PC" } else { "Mac" }
                )
            } else {
                format!("Reply in {agent}.")
            };
            page = page.child(drift.child(item().child(label(how, 12., 400., p.muted).wrap())));
        }
    }
    page = page
        .child(goal_card(s, doc, read_only, p, k))
        .child(rule_card(s, doc, read_only, p, k, layers));
    if !read_only {
        let blocks = replies::blocks(s, doc, p, k);
        if !blocks.is_empty() {
            let mut list = card("Rule blocks", None, p);
            for (words, state) in blocks {
                list = list.child(line(p)).child(item().child(words).child(state));
            }
            page = page.child(list);
        }
        if let Some(form) = replies::answer(s, doc, p, k) {
            page = page.child(card("Answer a block", None, p).child(line(p)).child(form));
        }
        page = page
            .child(protection(s, doc, p, k))
            .child(technical(s, doc, p))
    }
    page
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn archived_rules_keep_released_status_and_have_no_editor() {
        let rule = json!({"uid":"one","source":"prompt","check":"advisory"});
        assert_eq!(rule_status(&rule).0, "Reminder only");
        assert_eq!(editor(&rule, false), Some("one"));
        assert_eq!(editor(&rule, true), None);
        let released = json!({"uid":"one","source":"prompt","released":true});
        assert_eq!(rule_status(&released).0, "Released");
        assert_eq!(editor(&released, false), None);
        for source in ["repo", "group", "org"] {
            assert_eq!(editor(&json!({"uid":"one","source": source}), false), None);
        }
    }

    #[test]
    fn only_current_unanswered_drift_is_shown() {
        let doc = json!({"goal":{"revision":2},"drift":{"questions":[
            {"id":"old","goal_revision":1},{"id":"answered","goal_revision":2},
            {"id":"pending","goal_revision":2}
        ],"resolutions":[{"id":"answered","outcome":"applied"},{"id":"pending","outcome":"failed"}]}});
        assert_eq!(pending_drift(&doc), vec![&doc["drift"]["questions"][2]]);
    }

    #[test]
    fn saved_rule_menu_explains_locked_rules_and_edits_only_local_rules() {
        let mut s = Desktop::default();
        s.nav.go(crate::Section::Workspace);
        s.scope = Route::Ready;
        s.filters.session = Some("chat".to_owned());
        s.workspace.tour_tab(true);
        s.docs.insert(
            "sessions",
            json!({"page":{"number":1,"as_of":"now","pages":1},"sessions":[
                {"session_ref":"chat","session_id":"one","tool":"codex","project_root":"/one"}
            ]}),
        );
        s.docs.insert("session_detail",json!({"schema_version":1,"session_id":"one","session_ref":"chat","tool":"codex","project_root":"/one","goal":{"text":"Review"},"constraints":[
            {"source":"repo","uid":"one","id":"r1","text":"Repo"},
            {"source":"prompt","uid":"two","id":"r2","text":"Developer"}
        ]}));
        let mut rt = rune::Runtime::new(s, crate::view, (960., 840.), rune::Env::new(false, 1.));
        rt.frame(0.);
        let mut press = |key: &str| {
            let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            rt.frame(1. / 60.);
            rt.settle_all();
            rt.frame(0.);
        };
        press("goal-technical-chat");
        press("goal-rule-chat-0-menu");
        press("goal-rule-chat-0-about");
        press("rule-status-close");
        press("goal-rule-chat-1-menu");
        press("goal-rule-chat-1-edit");
        assert!(rt.state.workspace.expanded.contains("goal-technical-chat"));
        assert!(rt.state.workspace.status_help.is_none());
        assert_eq!(
            rt.state.workspace.action.as_ref().unwrap().draft.text,
            "Developer"
        );
    }
}
