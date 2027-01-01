//! A quiet note on a personal computer about what a team would add at this
//! moment. It reads only what the window already has and changes nothing but
//! the developer's own choice to hide it.
use crate::{Desktop, branding, theme};
use rune::{El, TextStyle, col, row, text};
use rune_kit::Kit;
use serde_json::Value;

struct Topic {
    id: &'static str,
    title: &'static str,
    body: &'static str,
    action: &'static str,
}
pub const SPEND: &str = "spend";
const TOPICS: [Topic; 1] = [Topic {
    id: SPEND,
    title: "How much did the whole team spend?",
    body: "Compare reported usage across agents and projects.",
    action: "Explore team costs",
}];
/// Every topic a saved choice may name, including those another page shows.
const SAVED: [&str; 5] = ["rules", "decisions", SPEND, "presence", "vault"];
pub fn valid(id: &str) -> bool {
    SAVED.contains(&id)
}

/// Whether the window may suggest a team now: a personal computer with nothing
/// waiting, wrong or unknown. A count that was not read keeps it hidden.
fn allowed(s: &Desktop) -> bool {
    let personal = s.status["mode"] == "standalone"
        && !s.status["tools"].as_array().is_some_and(|tools| {
            tools
                .iter()
                .any(|t| t["selected"] == true && t["mode"] == "cloud")
        });
    personal
        && s.team_suggestions
        && !s.in_setup
        && !s.help
        && s.finding.is_none()
        && s.badge == Some(0)
        && crate::pages::agent_indicator(&s.status).is_none()
        && s.status != Value::Null
}

/// The note for `id`, or nothing when this is not the moment for it.
pub fn card(s: &Desktop, id: &'static str, p: theme::Palette, k: &Kit) -> Option<El> {
    let topic = TOPICS.iter().find(|topic| topic.id == id)?;
    if !allowed(s) || s.dismissed_tips.iter().any(|seen| seen == id) {
        return None;
    }
    let dismiss = crate::shell::quiet_button(k, "Dismiss", |b| {
        b.on_press(move |s: &mut Desktop| {
            if !s.dismissed_tips.iter().any(|seen| seen == id) {
                s.dismissed_tips.push(id.to_owned());
                s.save_preferences();
            }
        })
    })
    .key(format!("dismiss-tip-{id}"));
    let explore =
        crate::shell::button(k, topic.action, crate::settings::open_plan).key(format!("tip-{id}"));
    Some(
        row()
            .key(format!("team-tip-{id}"))
            .role("region")
            .label(topic.title)
            .w_full()
            .items_start()
            .gap(12.)
            .padding(17.)
            .radius(12.)
            .border(1., p.border)
            .fill(p.sunken)
            .child(branding::icon("Team", p.foreground))
            .child(
                col()
                    .grow(1.)
                    .shrink()
                    .min_w(0.)
                    .child(crate::pages::alert_title(topic.title, p))
                    .child(
                        text(topic.body)
                            .font(TextStyle::new(14., 400.).lh(20.))
                            .color(p.secondary_text)
                            .wrap(),
                    ),
            )
            .child(row().gap(8.).child(dismiss).child(explore)),
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn quiet_computer() -> Desktop {
        let mut s = Desktop::default();
        s.status = json!({"mode":"standalone","tools":[{"provider":"codex","selected":true,"governed":true}]});
        s.team_suggestions = true;
        s.badge = Some(0);
        s
    }
    fn shown(s: &Desktop) -> bool {
        card(s, SPEND, theme::Palette::new(false), &theme::kit(false)).is_some()
    }

    #[test]
    fn a_team_is_suggested_only_when_nothing_needs_the_developer() {
        assert!(shown(&quiet_computer()));
        for change in [
            (|s: &mut Desktop| s.badge = Some(1)) as fn(&mut Desktop),
            |s| s.badge = None,
            |s| s.team_suggestions = false,
            |s| s.in_setup = true,
            |s| s.finding = Some(json!({})),
            |s| s.status["protection_lifecycle"] = json!("paused"),
            |s| s.status["tools"][0]["hooks_state"] = json!("needs_migration"),
            |s| s.status["tools"][0]["mode"] = json!("cloud"),
            |s| s.status["mode"] = json!("cloud"),
            |s| s.status = Value::Null,
        ] {
            let mut s = quiet_computer();
            change(&mut s);
            assert!(!shown(&s));
        }
    }

    #[test]
    fn a_dismissed_topic_stays_away() {
        let mut s = quiet_computer();
        s.dismissed_tips.push("vault".into());
        assert!(shown(&s));
        s.dismissed_tips.push(SPEND.into());
        assert!(!shown(&s));
    }
}
