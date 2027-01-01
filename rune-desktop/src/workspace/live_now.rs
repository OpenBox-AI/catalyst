//! Workspace's read-only peer cards, sourced from the session peers document.
use super::*;

const STALE_MINUTES: i64 = 30;
const RADIO: rune::Icon = rune::Icon::svg(
    "live-now",
    r#"<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"><circle cx="12" cy="12" r="2"/><path d="M8 8 Q4 12 8 16 M16 8 Q20 12 16 16 M5 5 Q-1 12 5 19 M19 5 Q25 12 19 19"/></svg>"#,
);
const BRANCH: rune::Icon = rune::Icon::svg(
    "peer-branch",
    r#"<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"><circle cx="6" cy="18" r="3"/><circle cx="18" cy="6" r="3"/><path d="M6 3 V15 M9 18 Q18 18 18 9"/></svg>"#,
);

fn minutes(ts: &str, now: i64) -> i64 {
    DateTime::parse_from_rfc3339(ts)
        .map_or(0, |at| now.saturating_sub(at.timestamp_millis()) / 60_000)
}
fn ago(m: i64) -> String {
    match m {
        ..=0 => "just now".into(),
        1..=59 => format!("{m} min ago"),
        _ => format!("{} h ago", m / 60),
    }
}
fn activity(peer: &Value, now: i64) -> String {
    let m = minutes(field(peer, "last_active_at"), now);
    if m >= STALE_MINUTES {
        format!("Quiet, last active {}. It may have stopped.", ago(m))
    } else {
        format!("active {}", ago(m))
    }
}
fn running(doc: &Value, now: i64) -> usize {
    array(&doc["repos"])
        .iter()
        .flat_map(|r| array(&r["sessions"]))
        .filter(|peer| minutes(field(peer, "last_active_at"), now) < STALE_MINUTES)
        .count()
}

pub(super) fn button(s: &Desktop, p: Palette) -> Option<El> {
    let n = running(
        s.docs.get("peers")?,
        crate::history::now(s).timestamp_millis(),
    );
    if n == 0 && !s.workspace.live {
        return None;
    }
    let mut item = bar(
        "live-now".into(),
        format!("Live now {n} running"),
        p,
        open_live,
    )
    .w_full()
    .h(36.)
    .px(12.)
    .gap(8.)
    .child(
        rune::icon(&RADIO, 16.)
            .color(p.secondary_text)
            .a11y_hidden(),
    )
    .child(label("Live now", 14., 600., p.secondary_text).grow(1.))
    .child(label(format!("{n} running"), 12., 500., p.muted));
    if s.workspace.live {
        item = item.current(rune::Current::Page).fill(p.sunken);
    }
    Some(item)
}

fn message_line(repo: &Value, m: &Value, now: i64) -> String {
    let name = |id: &str, fallback: &str| {
        if id.is_empty() {
            return "a chat that has ended".to_owned();
        }
        let tool = array(&repo["sessions"])
            .iter()
            .find(|s| field(s, "session_id") == id)
            .map_or(fallback, |s| field(s, "tool"));
        format!("{tool} {}", id.chars().take(8).collect::<String>())
    };
    let from = name(
        field(m, "from_session_id"),
        m["from_tool"].as_str().unwrap_or("session"),
    );
    let mut line = match field(m, "kind") {
        "ask" => format!(
            "{from} asked {}",
            name(field(m, "to_session_id"), "session")
        ),
        "reply" => format!("{from} replied"),
        _ => from,
    };
    line.push_str(&format!(" · {}", ago(minutes(field(m, "at"), now))));
    if m["kind"] == "ask" && m["answered"] != true {
        line.push_str(" · waiting for an answer")
    }
    line
}

fn caption(value: impl Into<String>, color: rune::Color) -> El {
    text(value.into())
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(color)
}
fn mono(value: &str, color: rune::Color) -> El {
    text(value.to_owned())
        .font(TextStyle::new(12., 400.).lh(18.).family(rune::Family::Mono))
        .color(color)
        .min_w(0.)
        .shrink()
        .truncate()
}
fn body(value: &str, color: rune::Color) -> El {
    text(value.to_owned())
        .font(TextStyle::new(14., 400.).lh(20.))
        .color(color)
        .wrap_anywhere()
}

fn header(peer: &Value, p: Palette, k: &Kit, width: f32, now: i64) -> El {
    let provider = field(peer, "provider");
    let branch = field(peer, "branch");
    let stale = minutes(field(peer, "last_active_at"), now) >= STALE_MINUTES;
    let status = row()
        .items_center()
        .gap(6.)
        .child(
            el().size(6., 6.)
                .radius(3.)
                .fill(if stale { p.muted } else { p.success.fg }),
        )
        .child(
            caption(activity(peer, now), p.muted)
                .shrink()
                .min_w(0.)
                .wrap(),
        );
    let top = row()
        .items_center()
        .w_full()
        .gap(10.)
        .child(crate::marks::small(provider, k.dark))
        .child(
            col()
                .min_w(0.)
                .grow(1.)
                .shrink()
                .child(
                    text(crate::pages::provider(provider).to_owned())
                        .font(TextStyle::new(14., 600.).lh(20.))
                        .color(p.foreground)
                        .truncate(),
                )
                .child(status),
        );
    if branch.is_empty() {
        return top;
    }
    // Keep the provider and active time readable when a branch would cover them.
    let inline = width >= 320.;
    let branch_width = width - if inline { 200. } else { 30. };
    let badge = row()
        .items_center()
        .gap(4.)
        .px(8.)
        .h(22.)
        .radius(11.)
        .fill(p.sunken)
        .max_w(branch_width.clamp(0., 192.))
        .child(
            rune::icon(&BRANCH, 12.)
                .color(p.secondary_text)
                .a11y_hidden(),
        )
        .child(mono(branch, p.secondary_text));
    if inline {
        top.child(badge)
    } else {
        col()
            .w_full()
            .items_start()
            .gap(14.)
            .child(top)
            .child(badge)
    }
}

fn peer_target(s: &Desktop, peer: &Value) -> Option<String> {
    if !reference(peer).is_empty() {
        return Some(reference(peer).to_owned());
    }
    let id = field(peer, "session_id");
    rows_for_toolbar(s)
        .find(|r| !id.is_empty() && field(r, "session_id") == id && r["tool"] == peer["provider"])
        .map(|r| reference(r).to_owned())
}

fn peer_card(s: &Desktop, peer: &Value, p: Palette, k: &Kit, width: f32, now: i64) -> El {
    let mut card = col()
        .key(format!(
            "peer-{}-{}",
            field(peer, "provider"),
            field(peer, "session_id")
        ))
        .role("listitem")
        .w(width)
        .padding(15.)
        .gap(10.)
        .radius(10.)
        .border(1., p.border)
        .fill(p.card)
        .child(header(peer, p, k, width, now));
    if let Some(goal) = peer["goal"].as_str().filter(|v| !v.is_empty()) {
        card = card.child(body(goal, p.foreground).max_h(40.).clip_rounded(0.));
    }
    let edits = array(&peer["recent_edits"]);
    if !edits.is_empty() {
        let mut files = row().flex_wrap().gap(6.).w_full();
        for file in edits.iter().take(3) {
            files = files.child(
                row()
                    .max_w((width - 30.).max(0.))
                    .px(7.)
                    .py(3.)
                    .radius(6.)
                    .border(1., p.border)
                    .fill(p.background)
                    .child(mono(file.as_str().unwrap_or_default(), p.secondary_text)),
            );
        }
        if edits.len() > 3 {
            files = files.child(caption(format!("+{} more", edits.len() - 3), p.muted));
        }
        card = card.child(
            col()
                .gap(6.)
                .child(caption("Editing", p.muted))
                .child(files),
        );
    }
    let todo = array(&peer["todo"]);
    if !todo.is_empty() {
        let mut tasks = col().gap(2.);
        for item in todo.iter().take(4) {
            tasks =
                tasks.child(caption(item.as_str().unwrap_or_default(), p.foreground).truncate());
        }
        if todo.len() > 4 {
            tasks = tasks.child(caption(format!("+{} more", todo.len() - 4), p.muted));
        }
        card = card.child(col().gap(4.).child(caption("To-do", p.muted)).child(tasks));
    }
    let claims = array(&peer["claims"]);
    if !claims.is_empty() {
        let mut paths = col().gap(4.);
        for c in claims {
            paths = paths.child(
                row()
                    .items_center()
                    .gap(6.)
                    .child(
                        row()
                            .px(6.)
                            .py(2.)
                            .radius(6.)
                            .fill(p.info.bg)
                            .max_w((width - 50.).max(0.))
                            .child(mono(field(c, "path"), p.info.fg)),
                    )
                    .child(
                        caption(field(c, "reason"), p.muted)
                            .min_w(0.)
                            .shrink()
                            .truncate(),
                    ),
            );
        }
        card = card.child(paths);
    }
    let target = peer_target(s, peer);
    card = card.child(row().justify_end().child(crate::shell::button(
        k,
        "Open conversation",
        move |s| {
            if let Some(id) = &target {
                open_chat(s, id)
            }
        },
    )));
    if peer["shared"].is_object() {
        card = card.child(caption(sharing(&peer["shared"]), p.muted).truncate());
    }
    card
}

fn joined(values: &Value) -> String {
    array(values)
        .iter()
        .filter_map(Value::as_str)
        .collect::<Vec<_>>()
        .join(", ")
}

fn sharing(shared: &Value) -> String {
    let audience = if shared["audience_type"] == "org" {
        "organization"
    } else {
        "groups"
    };
    let branch = shared["branch"].as_str().unwrap_or("no branch");
    let mut line = format!("Shared with your {audience}: {branch}");
    let areas = joined(&shared["areas"]);
    if !areas.is_empty() {
        line.push_str(&format!(", in {areas}"));
    }
    let goal = field(shared, "goal_title");
    if !goal.is_empty() {
        line.push_str(&format!(", \"{goal}\""));
    }
    line
}

fn teammates(members: &[Value], p: Palette, now: i64) -> El {
    let mut list = col()
        .role("list")
        .label("Teammates")
        .gap(6.)
        .px(15.)
        .py(13.)
        .radius(10.)
        .border(1., p.border);
    for member in members {
        let name = field(member, "name");
        let tool = field(member, "tool");
        let branch = member["branch"]
            .as_str()
            .filter(|v| !v.is_empty())
            .map(|v| format!(" on {v}"))
            .unwrap_or_default();
        let active = ago(minutes(field(member, "last_seen_at"), now));
        let mut item = col().role("listitem").child(body(
            &format!("{name} · {tool}{branch} · active {active}"),
            p.foreground,
        ));
        let goal = field(member, "goal_title");
        if !goal.is_empty() {
            item = item.child(caption(goal, p.muted).truncate());
        }
        let areas = joined(&member["areas"]);
        if !areas.is_empty() {
            item = item.child(caption(format!("Working in {areas}"), p.muted).truncate());
        }
        list = list.child(item);
    }
    list
}

fn messages(repo: &Value, p: Palette, now: i64) -> El {
    let mut list = col()
        .role("list")
        .label("Messages between chats")
        .gap(8.)
        .px(15.)
        .py(13.)
        .radius(10.)
        .border(1., p.border)
        .fill(p.card);
    let entries = array(&repo["messages"]);
    for m in &entries[entries.len().saturating_sub(6)..] {
        let mut item = col()
            .gap(2.)
            .child(caption(message_line(repo, m, now), p.muted).wrap())
            .child(
                body(field(m, "text"), p.foreground)
                    .max_h(40.)
                    .clip_rounded(0.),
            );
        let files = joined(&m["release"]);
        if !files.is_empty() {
            item = item.child(caption(format!("Finished working on: {files}"), p.muted).wrap());
        }
        list = list.child(item);
    }
    list
}

// devconfig.PlanUpgradeURL publishes this page only for the hosted platform.
const BILLING: &str = "https://platform.openbox.ai/billing";
fn hosted_plan(doc: &Value) -> bool {
    doc["team"] == "needs_plan" && doc["upgrade_url"] == BILLING
}

fn notices(mut content: El, doc: &Value, p: Palette, k: &Kit) -> El {
    if doc["enabled"] == false {
        let action = crate::shell::button(k, "Turn it on in Settings", |s| {
            s.go(crate::Section::Settings);
            if s.nav.current() == crate::Section::Settings {
                crate::settings::request_tab(s, "general");
            }
        });
        content = content.child(
            col()
                .padding(14.)
                .gap(8.)
                .radius(10.)
                .fill(p.warning.bg)
                .child(body(
                    "Agent Sync is off, so your chats don’t check each other’s edits.",
                    p.warning.fg,
                ))
                .child(row().child(action.key("live-sync-settings"))),
        );
    }
    if doc["team"] == "needs_plan" {
        let hosted = hosted_plan(doc);
        let next = if hosted {
            "An administrator can upgrade the organization’s plan."
        } else {
            "Ask your administrator to turn on the Team plan."
        };
        let reason = "Your organization’s plan doesn’t include sharing chats with teammates. Your own chats still share with each other for free.";
        let mut notice = col()
            .padding(14.)
            .gap(8.)
            .radius(10.)
            .fill(p.info.bg)
            .child(body("Team presence is part of the Team plan", p.info.fg))
            .child(body(&format!("{reason} {next}"), p.foreground));
        if hosted {
            let action = crate::theme::secondary_button(k, "See plans", |b| {
                b.on_press_tx(|_: &mut Desktop, tx| {
                    if tx.open_url(BILLING).is_err() {
                        eprintln!("Could not open the Team plan page");
                    }
                })
            });
            notice = notice.child(row().child(action.key("live-see-plans")));
        }
        content = content.child(notice);
    }
    content
}

pub(super) fn view(s: &Desktop, p: Palette, k: &Kit, width: f32) -> El {
    let pane = scroll("live-peers").items_center();
    let Some(doc) = s.docs.get("peers") else {
        let status = if s.loading {
            "Loading live sessions…"
        } else {
            "Live sessions are unavailable right now."
        };
        return pane.child(body(status, p.muted).role("status"));
    };
    let now = crate::history::now(s).timestamp_millis();
    let intro = "Your chats in the same project know what each other is doing, and stop before changing a file another chat is editing.";
    let region = col()
        .w_full()
        .max_w(768.)
        .px(32.)
        .py(28.)
        .gap(16.)
        .role("region")
        .label("Live now")
        .child(body(intro, p.muted));
    let mut content = notices(region, doc, p, k);
    let available = (width.min(768.) - 64.).max(0.);
    let columns = if available >= 392. { 2 } else { 1 };
    let card_width = if columns == 2 {
        (available - 12.) / 2.
    } else {
        available
    };
    let mut empty = true;
    for (index, repo) in array(&doc["repos"]).iter().enumerate() {
        let peers = array(&repo["sessions"]);
        let members = array(&repo["teammates"]);
        if peers.is_empty() && members.is_empty() {
            continue;
        }
        empty = false;
        let path = field(repo, "repo");
        let name = path
            .strip_suffix("/.git")
            .unwrap_or(path)
            .trim_end_matches('/')
            .rsplit('/')
            .next()
            .unwrap_or(path);
        let mut title = row()
            .items_center()
            .gap(8.)
            .child(crate::branding::lucide("folder", 16., p.secondary_text))
            .child(heading(name, p));
        if peers.len() > 1 {
            title = title.child(caption(
                format!("{} sessions side by side", peers.len()),
                p.muted,
            ));
        }
        let mut section = col()
            .role("region")
            .label(name.to_owned())
            .gap(12.)
            .child(title);
        for pair in peers.chunks(columns) {
            let mut cards = row().role("list").items_stretch().gap(12.);
            for peer in pair {
                cards = cards.child(peer_card(s, peer, p, k, card_width, now));
            }
            section = section.child(cards);
        }
        if !members.is_empty() {
            section = section.child(teammates(members, p, now).key(format!("teammates-{index}")));
        }
        if !array(&repo["messages"]).is_empty() {
            section = section.child(messages(repo, p, now));
        }
        content = content.child(section);
    }
    if empty {
        content = content.child(heading("Nothing running", p)).child(body(
            "Sessions that are still working appear here.",
            p.muted,
        ));
    }
    pane.child(content)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn room_updates_keep_teammates_visible_without_local_sessions() {
        let mut s = Desktop::default();
        s.workspace.live = true;
        s.docs.insert("peers", json!({"enabled":false,"repos":[]}));
        let mut rt = rune::Runtime::new(
            s,
            |s, _| view(s, Palette::new(false), &crate::theme::kit(false), 472.),
            (472., 680.),
            rune::Env::new(false, 1.),
        );
        rt.frame(0.);
        assert!(rt.presented("live-sync-settings").is_some());
        rt.update(|s, _| {
            s.docs.insert(
                "peers",
                json!({"enabled":true,"team":"needs_plan","upgrade_url":BILLING,"repos":[]}),
            );
        });
        rt.frame(0.);
        rt.settle_all();
        rt.frame(0.);
        assert!(rt.presented("live-sync-settings").is_none());
        assert!(rt.presented("live-see-plans").is_some());
        rt.update(|s, _| {
            let member = json!({
                "name":"Developer","tool":"Muse Code","areas":["tests"],
                "last_seen_at":"2026-12-24T02:00:00Z"
            });
            let repo = json!({"repo":"example/.git","sessions":[],"teammates":[member]});
            s.docs
                .insert("peers", json!({"enabled":true,"team":"on","repos":[repo]}));
        });
        rt.frame(0.);
        rt.settle_all();
        rt.frame(0.);
        assert!(rt.presented("live-see-plans").is_none());
        assert!(rt.presented("teammates-0").is_some());
    }

    #[test]
    fn shared_summary_only_names_fields_published_to_the_room() {
        let shared = json!({"audience_type":"org", "areas":["src", "tests"], "goal_title":"Review", "todo":["private"]});
        assert_eq!(
            sharing(&shared),
            "Shared with your organization: no branch, in src, tests, \"Review\""
        );
        assert_eq!(
            sharing(&json!({"audience_type":"group","branch":"docs","areas":[]})),
            "Shared with your groups: docs"
        );
    }

    #[test]
    fn plan_action_only_opens_the_hosted_billing_destination() {
        assert!(hosted_plan(
            &json!({"team":"needs_plan","upgrade_url":"https://platform.openbox.ai/billing"})
        ));
        assert!(!hosted_plan(
            &json!({"team":"on","upgrade_url":"https://platform.openbox.ai/billing"})
        ));
        assert!(!hosted_plan(
            &json!({"team":"needs_plan","upgrade_url":"https://other.invalid"})
        ));
        assert!(!hosted_plan(&json!({"team":"needs_plan"})));
    }

    #[test]
    fn stale_peers_remain_visible_but_are_not_counted() {
        let now = 30 * 60_000;
        let repo = json!({"sessions":[
            {"tool":"Claude Code", "session_id":"abcdefghijk", "last_active_at":"1970-01-01T00:00:00Z"},
            {"tool":"Codex", "session_id":"xyz", "last_active_at":"1970-01-01T00:00:01Z"}
        ]});
        assert_eq!(running(&json!({"repos":[repo]}), now), 1);
        assert_eq!(
            activity(&repo["sessions"][0], now),
            "Quiet, last active 30 min ago. It may have stopped."
        );
        assert_eq!(activity(&repo["sessions"][1], now), "active 29 min ago");
        assert_eq!(ago(0), "just now");
        assert_eq!(ago(121), "2 h ago");
    }

    #[test]
    fn asks_use_the_peer_identity_and_replies_keep_the_sender() {
        let repo = json!({"sessions":[{"tool":"Claude Code","session_id":"abcdefghijk"}]});
        let mut m = json!({"kind":"ask", "from_session_id":"xyz", "from_tool":"Codex", "to_session_id":"abcdefghijk", "at":"1970-01-01T00:00:00Z"});
        assert_eq!(
            message_line(&repo, &m, 60_000),
            "Codex xyz asked Claude Code abcdefgh · 1 min ago · waiting for an answer"
        );
        m["kind"] = json!("reply");
        assert_eq!(message_line(&repo, &m, 0), "Codex xyz replied · just now");
    }
}
