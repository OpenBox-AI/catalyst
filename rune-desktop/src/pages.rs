use crate::{
    Desktop, Section, machine,
    shell::{button, heading, label},
    theme::Palette,
};
use rune::{El, ScrollSpec, col, el, row};
use rune_kit::Kit;
use serde_json::Value;

fn doc<'a>(s: &'a Desktop, name: &str) -> &'a Value {
    s.docs.get(name).unwrap_or(&Value::Null)
}
fn list(v: &Value) -> &[Value] {
    v.as_array().map(Vec::as_slice).unwrap_or_default()
}
fn string(v: &Value) -> &str {
    v.as_str().unwrap_or("—")
}
pub(crate) fn number(n: u64) -> String {
    let mut digits = n.to_string();
    for idx in (1..digits.len()).rev().skip(2).step_by(3) {
        digits.insert(idx, ',');
    }
    digits
}
fn count(v: &Value) -> String {
    v.as_u64().map_or("—".into(), number)
}
pub fn provider(id: &str) -> &str {
    match id {
        "claude-code" => "Claude Code",
        "codex" => "Codex",
        "muse" => "Muse Code",
        other => other,
    }
}
fn link(name: &'static str, k: &Kit, on_press: impl Fn(&mut Desktop) + 'static) -> El {
    let font = k.ty.ui_medium;
    let color = k.c.text_accent;
    rune_kit::Button::new(name)
        .variant(rune_kit::ButtonVariant::Ghost)
        .control_size(rune_kit::ControlSize::Small)
        .label_with(move |_, _| rune::text(name).font(font).color(color))
        .on_press(on_press)
        .build(k)
        .press_on_return()
}
fn panel(p: Palette) -> El {
    col()
        .w_full()
        .padding(1.)
        .radius(12.)
        .border(1., p.border)
        .fill(p.card)
        .shadow(1., 3., rune::Color::BLACK.alpha(0.08))
}
fn body() -> El {
    col().px(32.).py(24.).gap(24.).scroll(ScrollSpec {
        stick_bottom: false,
    })
}
fn divider(p: Palette) -> El {
    el().h(1.).w_full().fill(p.border)
}
/// Where a chat was opened from, with what that page showed.
pub(crate) struct Origin {
    chat: String,
    section: Section,
    filters: crate::data::Filters,
    history: crate::history::View,
    /// The chat's own page was opened, and not its conversation.
    pub(crate) details: bool,
    /// The control that opened it.
    pub(crate) focus: Option<String>,
}
/// Goes back to the page the open chat came from. False when it was opened in
/// Workspace, which has its own list to go back to.
pub(crate) fn return_to_origin(s: &mut Desktop, tx: &mut rune::Tx) -> bool {
    let open = s.filters.session.as_ref();
    let Some(origin) = s.origin.take_if(|origin| Some(&origin.chat) == open) else {
        return false;
    };
    s.go(origin.section);
    if s.nav.current() == origin.section {
        s.filters = origin.filters;
        s.history.show(origin.history);
        s.refresh();
        if let Some(control) = origin.focus {
            tx.focus_when_shown(control, true);
        }
    }
    true
}
pub(crate) fn open_session(s: &mut Desktop, id: String) {
    let section = s.nav.current();
    let origin = Origin {
        chat: id.clone(),
        section,
        filters: s.filters.clone(),
        history: s.history.view(),
        details: false,
        focus: None,
    };
    s.go(Section::Workspace);
    if s.nav.current() == Section::Workspace {
        if section != Section::Workspace {
            s.origin = Some(origin);
        }
        s.filters.session = Some(id);
        s.refresh();
    }
}
pub fn cost(v: &Value) -> String {
    let (Some(1..), Some(n)) = (
        v["priced_units"].as_u64(),
        v["estimated_usd_nanos"].as_u64(),
    ) else {
        return "—".into();
    };
    if (1..10_000_000).contains(&n) {
        return "<$0.01".into();
    }
    let cents = n / 10_000_000 + u64::from(n % 10_000_000 >= 5_000_000);
    format!("${}.{:02}", cents / 100, cents % 100)
}
fn tile(title: &str, value: String, p: Palette, narrow: bool) -> El {
    col()
        .key(title.to_owned())
        .grow(1.)
        .w(0.)
        // Rune borders paint over the box without consuming the browser's one-point inset.
        .px(17.)
        .py(15.)
        .radius(12.)
        .border(1., p.border)
        .child(
            rune::text(value)
                .font(
                    rune::TextStyle::new(if narrow { 30. } else { 24. }, 600.)
                        .family(rune::Family::Mono)
                        .lh(if narrow { 38. } else { 32. }),
                )
                .color(p.foreground)
                .truncate(),
        )
        .child(
            rune::text(title.to_owned())
                .font(rune::TextStyle::new(14., 400.).lh(20.))
                .color(p.muted),
        )
}
fn badge(k: &Kit, caption: &str, tone: rune_kit::StateColors) -> El {
    let mut kit = k.clone();
    kit.c.surface_raised_base = tone.bg;
    kit.c.std_text = tone.fg;
    kit.c.border_weak = tone.border;
    kit.ty.text_small_medium = k.ty.small_medium;
    rune_kit::Badge::new(caption)
        .standard()
        .build(&kit)
        .h(24.)
        .px(9.)
        .radius(12.)
        .border(1., kit.c.border_weak)
}

fn primary(
    k: &Kit,
    title: &'static str,
    action: impl Fn(&mut Desktop, &mut rune::Tx) + 'static,
) -> El {
    let font = k.ty.ui_medium;
    let ink = k.c.text_contrast;
    // Contrast carries a native sheen. The desktop primary is a solid Kit accent.
    rune_kit::Button::new(title)
        .variant(rune_kit::ButtonVariant::Ghost)
        .control_size(rune_kit::ControlSize::Small)
        .label_with(move |_, _| rune::text(title).font(font).color(ink))
        .on_press_tx(action)
        .build(k)
        .press_on_return()
        .fill(k.c.bg_contrast)
        .hover_fill(k.c.bg_contrast.alpha(0.9))
}
pub(crate) fn alert_title(title: &str, p: Palette) -> El {
    // shadcn AlertTitle uses tracking-tight (-0.025em).
    rune::text(title.to_owned())
        .font(
            rune::TextStyle::new(14., 600.)
                .lh(20.)
                .tracking(-0.025 * 14.),
        )
        .color(p.foreground)
        .wrap()
}

pub(super) fn callout(p: Palette, danger: bool, title: &str, message: &str, action: El) -> El {
    row()
        .w_full()
        .items_start()
        .padding(17.)
        .radius(12.)
        .gap(12.)
        .fill(if danger {
            p.error_surface
        } else {
            p.warning_surface
        })
        .border(
            1.,
            if danger {
                p.danger.border
            } else {
                p.warning.border
            },
        )
        .child(
            col()
                .grow(1.)
                .shrink()
                .min_w(0.)
                .children((!title.is_empty()).then(|| alert_title(title, p)))
                .child(
                    rune::text(message.to_owned())
                        .font(rune::TextStyle::new(14., 400.).lh(20.))
                        .color(p.secondary_text)
                        .wrap(),
                ),
        )
        .child(action)
}

fn issue(status: &Value) -> Option<(bool, String, &str)> {
    let lost = list(&status["tools"])
        .iter()
        .filter(|t| t["installed"] == true && t["selected"] == true && t["governed"] == false)
        .filter_map(|t| t["provider"].as_str())
        .map(provider)
        .collect::<Vec<_>>();
    if !lost.is_empty() {
        return Some((
            true,
            format!("Catalyst can’t see {}", lost.join(" and ")),
            "Actions from it aren’t checked until this is fixed.",
        ));
    }
    let title = "Catalyst needs attention".to_owned();
    match status["protection_lifecycle"].as_str() {
        Some("paused") => return None,
        Some(phase) if !phase.is_empty() => {
            return Some((
                false,
                title,
                "Catalyst is updating. Open Settings › General to check progress.",
            ));
        }
        _ => {}
    }
    health(status).map(|(danger, summary)| (danger, title, summary))
}
fn health(status: &Value) -> Option<(bool, &str)> {
    for severity in ["danger", "attention"] {
        if let Some(summary) = list(&status["health_reasons"])
            .iter()
            .find(|r| r["severity"] == severity)
            .and_then(|r| r["summary"].as_str())
        {
            return Some((severity == "danger", summary));
        }
    }
    None
}

pub(super) fn agent_indicator(status: &Value) -> Option<(bool, String)> {
    match status["protection_lifecycle"].as_str() {
        Some("paused") => {
            return Some((false, "Catalyst is paused. Resume it in Settings.".into()));
        }
        Some(phase) if !phase.is_empty() => {
            return Some((false, "Catalyst needs your attention in Settings".into()));
        }
        _ => {}
    }
    let reason = health(status);
    if let Some((true, summary)) = reason {
        return Some((true, format!("Checks stopped: {summary}")));
    }
    let mut migration = list(&status["tools"])
        .iter()
        .filter(|t| crate::agents::hooks_wait(t));
    if let Some(first) = migration.next() {
        let count = 1 + migration.count();
        let label = if count == 1 {
            format!("{} needs attention", provider(string(&first["provider"])))
        } else {
            format!("{count} agents need attention")
        };
        return Some((false, label));
    }
    reason.map(|(_, summary)| (false, format!("Needs attention: {summary}")))
}

fn chat_meta(chat: &Value) -> String {
    let root = string(&chat["project_root"]);
    let project = root
        .rsplit(['/', '\\'])
        .find(|s| !s.is_empty())
        .unwrap_or(root);
    format!("{project} · {}", provider(string(&chat["tool"])))
}

fn setting_row() -> El {
    row().w_full().items_center().px(24.).py(16.).gap(16.)
}
fn description(title: &str, detail: &str, p: Palette, truncate: bool) -> El {
    let heading =
        label(title, 14., 500., p.foreground).font(rune::TextStyle::new(14., 500.).lh(20.));
    let caption = label(detail, 12., 400., p.muted).font(rune::TextStyle::new(12., 400.).lh(18.));
    col()
        .grow(1.)
        .shrink()
        .min_w(0.)
        .gap(2.)
        .child(if truncate {
            heading.truncate()
        } else {
            heading.wrap()
        })
        .child(if truncate {
            caption.truncate()
        } else {
            caption.wrap()
        })
}

fn chat_row(s: &Desktop, chat: &Value, p: Palette, k: &Kit) -> Option<El> {
    let id = chat["session_ref"].as_str()?.to_owned();
    let goal = chat["goal"]["text"].as_str().unwrap_or_default();
    let first = goal.lines().next().unwrap_or_default().trim();
    let title = if first.is_empty() {
        "Goal not read yet"
    } else {
        first
    };
    let (caption, tone, active) = if chat["pending_question"] == true {
        ("Waiting for you", p.info, true)
    } else if chat["drifted"] == true {
        ("Off goal", p.warning, false)
    } else {
        match chat["goal"]["status"].as_str() {
            Some("released") => ("Not checking goal", p.neutral, false),
            Some("complete") => ("Done", p.neutral, false),
            _ => ("On track", p.success, true),
        }
    };
    let when = if active {
        "Active".into()
    } else {
        crate::history::time(s, string(&chat["updated_at"]), false)
    };
    let detail = format!("{} · {when}", chat_meta(chat));
    let target = id.clone();
    let mut item = setting_row()
        .key(format!("recent-{id}"))
        .role("button")
        .focusable(true)
        .press_on_return()
        .label(title.to_owned())
        .hover_fill(p.hover)
        .on_press(move |s: &mut Desktop| open_session(s, target.clone()))
        .child(crate::marks::mark(string(&chat["tool"]), k.dark))
        .child(description(title, &detail, p, true))
        .child(
            row()
                .gap(8.)
                .items_center()
                .child(badge(k, caption, tone))
                .child(
                    button(k, "Open", move |s| open_session(s, id.clone())).label(format!(
                        "Open {}",
                        if first.is_empty() { "chat" } else { first }
                    )),
                ),
        );
    if !goal.is_empty() {
        item = item.help(goal.to_owned());
    }
    Some(item)
}

fn latest_block(s: &Desktop, last: &Value, sessions: &[Value], p: Palette, k: &Kit) -> El {
    let session = last["session_ref"]
        .as_str()
        .filter(|v| !v.is_empty())
        .and_then(|id| sessions.iter().find(|c| c["session_ref"] == id));
    let title = crate::history::finding_name(last);
    let mut item = setting_row();
    let mut meta = crate::history::time(s, string(&last["ts"]), false);
    if let Some(chat) = session {
        item = item.child(crate::marks::mark(string(&chat["tool"]), k.dark));
        meta = format!("{} · {meta}", chat_meta(chat));
    }
    let ask = last["outcome"] == "needs_answer";
    let (name, caption, tone) = if ask {
        ("Decide", "Waiting for you", p.info)
    } else {
        ("View", "Blocked", p.danger)
    };
    let entry = last.clone();
    let action = button(k, name, move |s| {
        if ask {
            s.go(Section::Decisions)
        } else {
            crate::history::finding::open(s, entry.clone());
        }
    })
    .key("latest-action")
    .label(format!("{name}: {title}"));
    panel(p)
        .key("latest-block")
        .child(
            row()
                .w_full()
                .h(56.)
                .px(24.)
                .items_center()
                .child(heading("Latest block", p)),
        )
        .child(divider(p))
        .child(
            item.child(description(title, &meta, p, true)).child(
                row()
                    .gap(8.)
                    .items_center()
                    .child(badge(k, caption, tone))
                    .child(action),
            ),
        )
}

fn card(title: &'static str, dest: Section, p: Palette, k: &Kit) -> El {
    noted_card(title, None, dest, p, k)
}
/// A card with a few words beside its title, which move nothing below it.
fn noted_card(title: &'static str, note: Option<El>, dest: Section, p: Palette, k: &Kit) -> El {
    panel(p).child(
        row()
            .w_full()
            .px(24.)
            .py(16.)
            .items_start()
            .child(
                rune::text(title)
                    .font(
                        rune::TextStyle::new(16., 600.)
                            .family(rune::Family::Mono)
                            .lh(24.),
                    )
                    .color(p.foreground)
                    .grow(1.),
            )
            .children(note.map(|note| note.pt(7.)))
            .child(link("Show all", k, move |s| s.go(dest))),
    )
}

fn agents_card(s: &Desktop, sessions: &[Value], p: Palette, k: &Kit) -> El {
    let status = doc(s, "status");
    let phase = status["protection_lifecycle"].as_str();
    let mut card = card("Agents", Section::Agents, p, k);
    let mut connected = false;
    for tool in list(&status["tools"])
        .iter()
        .filter(|t| t["governed"] == true || (t["installed"] == true && t["selected"] == true))
    {
        connected = true;
        let id = string(&tool["provider"]);
        let seen = sessions.iter().any(|chat| chat["tool"] == id);
        let detail = if tool["governed"] != true {
            "Not connected"
        } else if phase == Some("paused") {
            "Paused"
        } else if seen {
            "Checks on · first action seen"
        } else {
            "Waiting for first action"
        };
        let (caption, tone) = match phase {
            _ if tool["governed"] != true => ("Off", p.neutral),
            Some("paused") => ("Paused", p.warning),
            Some("preparing" | "pausing" | "resuming") => ("Changing…", p.warning),
            _ if crate::agents::hooks_wait(tool) => ("Needs attention", p.warning),
            _ => ("Checks on", p.success),
        };
        card = card.child(divider(p)).child(
            setting_row()
                .child(crate::marks::mark(id, k.dark))
                .child(description(provider(id), detail, p, false))
                .child(badge(k, caption, tone)),
        );
    }
    if s.loading && status.is_null() {
        card = card.child(divider(p)).child(setting_row().child(label(
            "Loading agents…",
            14.,
            400.,
            p.muted,
        )));
    }
    if !connected && !status.is_null() {
        card = card
            .child(divider(p))
            .child(setting_row().child(description(
                "No agent connected",
                "Add one in Agents.",
                p,
                false,
            )));
    }
    let found = s
        .last_scan
        .as_ref()
        .and_then(|scan| scan["summary"]["findings"].as_u64());
    let summary = if s.scan.running() {
        "Checking…".into()
    } else {
        match found {
            None => "Not run yet".into(),
            Some(0) => "No issues flagged".into(),
            Some(1) => "1 finding to review".into(),
            Some(n) => format!("{} findings to review", number(n)),
        }
    };
    let scan = link(
        if found.is_some() || s.scan.running() {
            "See results"
        } else {
            "Run Security Check"
        },
        k,
        move |s| {
            s.go(Section::Agents);
            if found.is_none()
                && s.nav.current() == Section::Agents
                && s.scope == crate::startup::Route::Ready
            {
                crate::agents::security::start(s, crate::agents::security::Mode::Standard);
            }
        },
    );
    card.child(divider(p)).child(
        setting_row()
            .child(description("Security Check", &summary, p, false))
            .child(scan.key("overview-scan")),
    )
}
fn first_chat(s: &Desktop, status: &Value, p: Palette, k: &Kit) -> El {
    let tools = list(&status["tools"]);
    let running = !matches!(
        status["protection_lifecycle"].as_str(),
        Some("paused" | "pausing" | "preparing" | "resuming")
    );
    let agent = tools
        .iter()
        .find(|t| running && t["governed"] == true)
        .or_else(|| {
            tools
                .iter()
                .find(|t| t["installed"] == true && t["selected"] == true)
        })
        .and_then(|t| t["provider"].as_str())
        .unwrap_or("claude-code")
        .to_owned();
    let mark = crate::marks::mark(&agent, k.dark);
    let shown = agent.clone();
    let action = primary(k, "Start a chat", move |s, tx| {
        if s.scope == crate::startup::Route::Restored {
            s.enter_setup();
        } else {
            crate::workspace::first_chat(s, tx, &agent);
        }
    })
    .key("first-chat");
    let action = if crate::owner::terminal::offered(s) {
        crate::owner::terminal::view(s, &shown, false, p, k)
    } else {
        action
    };
    let prompt = "Open a new chat in the Workspace. The first prompt is written for you. Send it when you’re ready.";
    let body = col()
        .grow(1.)
        .shrink()
        .min_w(0.)
        .gap(8.)
        .items_start()
        .child(
            heading("See your first action", p)
                .font(rune::TextStyle::new(16., 600.).mono().lh(24.)),
        )
        .child(label(prompt, 14., 400., p.foreground).font(k.ty.ui).wrap())
        .child(action);
    panel(p)
        .role("region")
        .label("See your first action")
        .child(setting_row().items_start().child(mark).child(body))
}

fn metrics(s: &Desktop, p: Palette, width: f32) -> El {
    let counts = &doc(s, "status")["counts"];
    let total = doc(s, "waiting")["page"]["total"]
        .as_u64()
        .zip(doc(s, "on_track")["page"]["total"].as_u64())
        .and_then(|(a, b)| a.checked_add(b))
        .map_or("—".into(), number);
    let coding = &doc(s, "summary")["data"]["coding"];
    let metric = |name: &str, value: String| tile(name, value, p, width < 900.);
    let partial = coding["priced_units"].as_u64().unwrap_or_default() > 0
        && coding["unpriced_units"].as_u64().unwrap_or_default() > 0;
    let mut money = metric(
        if partial {
            "Cost this week (so far)"
        } else {
            "Cost this week"
        },
        cost(coding),
    );
    if coding["priced_units"] == 0 {
        money = money.child(
            rune::text("Nothing priced yet")
                .font(rune::TextStyle::new(12., 400.).lh(18.))
                .color(p.muted),
        );
    } else if coding.is_null() && !s.loading && !doc(s, "status").is_null() {
        money = money.child(
            rune::text("Couldn’t load costs")
                .font(rune::TextStyle::new(12., 400.).lh(18.))
                .color(p.muted),
        );
    }
    let tiles = || row().w_full().gap(16.);
    let first = tiles()
        .child(metric("Active chats", total))
        .child(metric("Blocked today", count(&counts["blocked_today"])));
    let findings = metric("Findings today", count(&counts["findings_today"]));
    if width >= 1100. {
        first.child(findings).child(money)
    } else {
        col()
            .w_full()
            .gap(16.)
            .child(first)
            .child(tiles().child(findings).child(money))
    }
}

fn overview(s: &Desktop, p: Palette, k: &Kit, width: f32) -> El {
    let mut out = body()
        .key("overview-page")
        .px(crate::shell::page_gutter(s, width));
    let status = doc(s, "status");
    let restored = s.scope == crate::startup::Route::Restored;
    if status["protection_lifecycle"] == "paused" {
        out = out.child(callout(
            p,
            false,
            "Catalyst is paused",
            "Agents aren’t being checked. Actions run without Catalyst until you resume.",
            primary(k, "Resume", |s, _| {
                if s.owner.connected() {
                    crate::owner::protect::change(s, "resume")
                } else {
                    s.go(Section::Settings)
                }
            })
            .key("overview-resume"),
        ));
    }
    if let Some((danger, title, detail)) = issue(status) {
        out = out.child(
            callout(
                p,
                danger,
                &title,
                detail,
                primary(k, "Fix it", |s, _| s.go(Section::Agents)),
            )
            .key("agent-problem"),
        );
    }
    let sessions = &doc(s, "sessions")["sessions"];
    let empty = sessions.as_array().is_some_and(Vec::is_empty);
    let recent_chats = &doc(s, "recent")["sessions"];
    let chats_missing = s.loading && recent_chats.is_null();
    if !empty {
        out = out.child(metrics(s, p, width).key("overview-metrics"));
    }
    if let Some(n) = s.badge.filter(|v| *v > 0) {
        let message: String = if n == 1 {
            "1 action needs you".into()
        } else {
            format!("{} actions need you", number(n))
        };
        out = out.child(
            row()
                .w_full()
                .key("waiting-callout")
                .padding(17.)
                .radius(12.)
                .items_start()
                .fill(p.warning_surface)
                .border(1., p.warning.border)
                .gap(12.)
                .child(
                    col()
                        .pt(2.)
                        .child(crate::branding::icon("Decisions", p.secondary_text)),
                )
                .child(alert_title(&message, p).grow(1.))
                .child(
                    crate::theme::tinted_button(k, "Review now", Some(p.secondary_text), |b| {
                        b.on_press(|s: &mut Desktop| s.go(Section::Decisions))
                    })
                    .press_on_return(),
                ),
        );
    }
    let model = &doc(s, "model")["compilation"];
    if !restored && model.is_object() && model["provider"].as_str().is_none_or(str::is_empty) {
        out = out.child(callout(
            p,
            false,
            "Choose a default model",
            "Catalyst needs a model to work out goals, check rules and summarize costs.",
            button(k, "Choose…", |s| s.go(Section::Settings)),
        ));
    }
    if empty {
        out = out.child(first_chat(s, status, p, k));
    } else {
        let sessions = list(sessions);
        let note = crate::workspace::updating(s, p);
        let mut chats =
            noted_card("Recent chats", note, Section::Workspace, p, k).key("recent-chats");
        if chats_missing {
            chats = chats.child(divider(p)).child(setting_row().child(label(
                "Loading chats…",
                14.,
                400.,
                p.muted,
            )));
        }
        if recent_chats.as_array().is_some_and(Vec::is_empty) {
            chats = chats.child(divider(p)).child(
                setting_row().child(label(crate::workspace::NO_CHATS, 14., 400., p.muted).wrap()),
            );
        }
        for chat in list(recent_chats)
            .iter()
            .take(3)
            .filter_map(|chat| chat_row(s, chat, p, k))
        {
            chats = chats.child(divider(p)).child(chat);
        }
        let mut recent = col().w_full().gap(20.).child(chats);
        let timestamp = |item: &Value| {
            item["ts"]
                .as_str()
                .and_then(|ts| chrono::DateTime::parse_from_rfc3339(ts).ok())
        };
        if let Some(last) = list(&doc(s, "today")["blocked"])
            .iter()
            .reduce(|last, entry| {
                if timestamp(entry) > timestamp(last) {
                    entry
                } else {
                    last
                }
            })
        {
            recent = recent.child(latest_block(s, last, sessions, p, k));
        }
        let protection = agents_card(s, sessions, p, k);
        out = out.child(if width >= 1100. {
            row()
                .w_full()
                .items_start()
                .gap(20.)
                .child(recent.w(0.).grow(3.).min_w(0.))
                .child(col().w(0.).grow(2.).min_w(0.).child(protection))
        } else {
            col().w_full().gap(20.).child(recent).child(protection)
        });
    }
    if let Some(pin) = crate::help::pinned(s, p, k) {
        out.child(pin)
    } else {
        out
    }
}
fn tab(p: Palette, title: &str, on: bool, action: impl Fn(&mut Desktop) + 'static) -> El {
    let key = format!("settings-{title}");
    let shown = key.clone();
    let mut button = col()
        .key(key)
        .h(28.)
        .px(9.)
        .center()
        .radius(6.)
        .role("tab")
        .press_on_return()
        .checked(on)
        .label(title.to_owned())
        .focusable(true)
        .hover_fill(p.hover)
        // A strip wider than the window never leaves the chosen tab cut off.
        .on_press_tx(move |s: &mut Desktop, tx| {
            action(s);
            tx.scroll_into_view_in("settings-tabs", shown.clone());
        })
        .child(label(
            title,
            14.,
            500.,
            if on { p.foreground } else { p.tab_text },
        ));
    if on {
        button = button.child(el().absolute(0., 29.).w_full().h(2.).fill(p.primary))
    }
    button
}
/// A tab row that has only the page it shows.
pub(crate) fn one_tab(p: Palette, title: &str, gutter: f32) -> El {
    row()
        .role("tablist")
        .label("Settings")
        .w_full()
        .h(36.)
        .px(gutter)
        .items_center()
        .child(el().absolute(0., 35.).h(1.).w_full().fill(p.border))
        .child(tab(p, title, true, |_| {}).px(9.))
}
pub fn tabs(s: &Desktop, p: Palette, width: f32) -> El {
    let inset = if width < 900. { 6. } else { 9. };
    let mut bar = row()
        .key("settings-tabs")
        .role("tablist")
        .label("Settings")
        .w_full()
        .h(36.)
        .px(crate::shell::page_gutter(s, width))
        .items_center()
        .gap(if width < 900. { 4. } else { 16. })
        .scroll_x()
        .scroll_edge_fade(20.)
        .scroll_margin(32.)
        .child(el().absolute(0., 35.).h(1.).w_full().fill(p.border));
    for (id, title) in [
        ("", "General"),
        ("claude-code", "Claude Code"),
        ("codex", "Codex"),
        ("muse", "Muse Code"),
        ("safety", "Safety checks"),
        ("relay", "Browser chats"),
        ("privacy", "Privacy"),
    ] {
        // Outside this release. It stays only while it is on.
        if id == "relay" && !crate::owner::relay::on(s) && s.settings_tab != id {
            continue;
        }
        let is_provider = matches!(id, "claude-code" | "codex" | "muse");
        if is_provider
            && !list(&s.status["tools"])
                .iter()
                .any(|tool| tool["provider"] == id && tool["selected"] == true)
        {
            continue;
        }
        bar = bar.child(
            tab(
                p,
                title,
                s.nav.current() == Section::Settings && s.settings_tab == id,
                move |s| {
                    s.go(Section::Settings);
                    if s.nav.current() == Section::Settings {
                        crate::settings::request_tab(s, id)
                    }
                },
            )
            .px(inset),
        )
    }
    for section in [Section::Resources, Section::Storage, Section::Vault] {
        if cfg!(windows) && section == Section::Vault {
            bar = bar.child(
                label(section.label(), 14., 500., p.muted)
                    .role("tab")
                    .disabled(true),
            );
            continue;
        }
        bar = bar.child(
            tab(p, section.label(), s.nav.current() == section, move |s| {
                s.go(section)
            })
            .px(inset),
        );
    }
    bar
}
pub fn view(s: &Desktop, p: Palette, k: &Kit, size: (f32, f32)) -> El {
    use Section::*;
    let width = size.0;
    match s.nav.current() {
        Overview => overview(s, p, k, width).child(crate::shell::page_end(24.)),
        Activity | Decisions => crate::history::view(s, p, k, width),
        Agents => crate::agents::view(s, p, k, width),
        Costs => crate::costs::view(s, p, k, width),
        Settings => crate::settings::view(s, p, k, width),
        Resources | Storage | Vault => body()
            .px(crate::shell::page_gutter(s, width))
            .child(machine::view(s, p, k, size))
            .child(crate::shell::page_end(24.)),
        Rules => crate::rules::view(s, p, k, width),
        Workspace => crate::workspace::view(s, p, k, width),
    }
}

#[cfg(test)]
mod overview_tests {
    use super::*;
    use rune::{Env, Key, KeyEvent, Runtime};
    use serde_json::json;

    fn sample() -> Desktop {
        let mut s = Desktop::default();
        s.docs.insert("sessions", json!({"sessions":[
            {"session_ref":"one","project_root":"/repo/","tool":"codex","goal":{"text":" First line\nprivate details","status":"active"}},
            {"session_ref":"two","tool":"muse","goal":{"status":"complete"}},
            {"session_ref":"three","tool":"claude-code","pending_question":true,"drifted":true}
        ]}));
        let chats = s.docs["sessions"].clone();
        s.docs.insert("recent", chats);
        s.docs.insert(
            "status",
            json!({"tools":[{"provider":"codex","governed":true}]}),
        );
        s.docs.insert("today",json!({"blocked":[{"ts":"2026-10-10T09:30:00Z","session_ref":"one","kind":"rule","outcome":"needs_answer"}]}));
        s
    }

    #[test]
    fn activity_and_overview_preserve_all_finding_outcomes() {
        for (outcome, verdict) in [
            ("allowed_once", "ALLOW"),
            ("allowed_always", "ALLOW"),
            ("blocked", "BLOCK"),
            ("held", "BLOCK"),
            ("needs_answer", "REQUIRE_APPROVAL"),
        ] {
            let mut s = sample();
            s.finding = Some(json!({"outcome":outcome}));
            let mut rt = Runtime::new(s, crate::view, (960., 680.), Env::new(false, 1.));
            rt.frame(0.);
            assert!(
                rt.elements()
                    .iter()
                    .any(|e| e.label.as_deref() == Some(verdict)),
                "{outcome}"
            );
        }
    }
    #[test]
    fn wide_cards_share_the_available_space_without_counting_card_insets_twice() {
        for width in [1100., 1440.] {
            let mut rt = Runtime::new(sample(), crate::view, (width, 900.), Env::new(false, 1.));
            rt.frame(0.);
            let expected = (width - 224. - 64. - 20.) * 0.6;
            assert!((rt.presented("recent-chats").unwrap().0[2] - expected).abs() < 0.01);
        }
    }
    #[test]
    fn latest_block_opens_private_details_on_request_and_returns_focus() {
        let mut state = sample();
        state.docs.insert("today",json!({"blocked":[{"ts":"2026-10-10T09:30:00Z","finding_id":"audit-1","title":"Stopped action","command":"sample command","outcome":"blocked"}]}));
        let mut rt = Runtime::new(state, crate::view, (1100., 900.), Env::new(false, 1.));
        rt.frame(0.);
        let key = |rt: &mut Runtime<Desktop>, key| {
            rt.key(KeyEvent {
                key,
                mods: Default::default(),
            });
            rt.frame(1. / 60.);
            rt.frame(1. / 60.);
        };
        for _ in 0..24 {
            key(&mut rt, Key::Tab);
            if rt.presented_focus_key() == Some("latest-action") {
                break;
            }
        }
        assert_eq!(rt.presented_focus_key(), Some("latest-action"));
        key(&mut rt, Key::Enter);
        assert_eq!(
            rt.presented("finding-panel").unwrap().0,
            [540., 0., 560., 900.]
        );
        assert_eq!(rt.presented_focus_key(), Some("close-finding"));
        assert!(rt.presented("finding-command").is_none());
        let (x, y) = rt.find("trigger").unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        assert!(rt.presented("finding-command").is_some());
        key(&mut rt, Key::Escape);
        assert!(rt.state.finding.is_none());
        assert_eq!(rt.presented_focus_key(), Some("latest-action"));
        assert_eq!(rt.state.nav.current(), Section::Overview);
    }
    #[test]
    fn status_prioritizes_lost_installed_agents_then_lifecycle_and_health() {
        let mut status = json!({"tools":[{"installed":false,"selected":true,"governed":false,"provider":"muse"}],
        "health_reasons":[{"severity":"attention","summary":"Check"},{"severity":"danger","summary":"Stopped"}]});
        assert_eq!(
            issue(&status),
            Some((true, "Catalyst needs attention".into(), "Stopped"))
        );
        status["protection_lifecycle"] = json!("paused");
        assert_eq!(issue(&status), None);
        status["tools"][0]["installed"] = json!(true);
        assert_eq!(issue(&status).unwrap().1, "Catalyst can’t see Muse Code");
        assert_eq!(number(12345678), "12,345,678");
    }

    #[test]
    fn cached_scan_links_to_results_without_rerunning() {
        let mut s = sample();
        s.scope = crate::startup::Route::Ready;
        s.last_scan = Some(
            serde_json::from_str(include_str!(
                "../../desktop/src/cli/__fixtures__/scan__findings.json.golden"
            ))
            .unwrap(),
        );
        let mut rt = Runtime::new(s, crate::view, (1100., 900.), Env::new(false, 1.));
        rt.frame(0.);
        assert!(
            rt.elements()
                .iter()
                .any(|e| e.label.as_deref() == Some("See results"))
        );
        let (x, y) = rt.find("overview-scan").unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        assert_eq!(rt.state.nav.current(), Section::Agents);
        assert!(rt.state.filters.state.is_none());
    }

    #[test]
    fn overview_labels_and_actions_follow_session_and_finding_state() {
        let mut rt = Runtime::new(sample(), crate::view, (1100., 900.), Env::new(false, 1.));
        rt.frame(0.);
        let tree = rt.elements();
        for name in [
            "On track",
            "Done",
            "Waiting for you",
            "Checks on",
            "Open First line",
            "Open chat",
            "Decide: Rule block",
            "Run Security Check",
        ] {
            assert!(
                tree.iter().any(|e| e.label.as_deref() == Some(name)),
                "{name}"
            );
        }
        let (x, y) = rt.find("latest-action").unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        assert_eq!(rt.state.nav.current(), Section::Decisions);
    }

    #[test]
    fn return_on_recent_chat_opens_that_session() {
        let mut rt = Runtime::new(sample(), crate::view, (960., 680.), Env::new(true, 1.));
        rt.frame(0.);
        for _ in 0..24 {
            rt.key(KeyEvent {
                key: Key::Tab,
                mods: Default::default(),
            });
            rt.frame(0.);
            if rt.presented_focus_key() == Some("recent-one") {
                break;
            }
        }
        assert_eq!(rt.presented_focus_key(), Some("recent-one"));
        rt.key(KeyEvent {
            key: Key::Enter,
            mods: Default::default(),
        });
        rt.frame(0.);
        assert_eq!(rt.state.nav.current(), Section::Workspace);
        assert_eq!(rt.state.filters.session.as_deref(), Some("one"));
    }

    #[test]
    fn restored_history_shows_setup_even_without_lost_agents() {
        let mut s = sample();
        s.scope = crate::startup::Route::Restored;
        let mut rt = Runtime::new(s, crate::view, (960., 680.), Env::new(false, 1.));
        rt.frame(0.);
        assert_eq!(
            rt.presented("restore-callout").unwrap().0,
            [256., 65., 672., 94.]
        );
        assert!(rt.presented("agent-problem").is_none());
    }
}
