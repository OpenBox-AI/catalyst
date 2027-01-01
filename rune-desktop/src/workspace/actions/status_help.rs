use super::*;

pub(crate) struct State {
    session: String,
    trigger: String,
    status: &'static str,
    description: &'static str,
}

pub(super) fn open(s: &mut Desktop, key: String, status: &'static str, description: &'static str) {
    s.workspace.menu = None;
    let Some(doc) = detail(s) else { return };
    s.workspace.status_help = Some(State {
        session: reference(doc).into(),
        trigger: format!("{key}-menu"),
        status,
        description,
    });
}

pub(in crate::workspace) fn close(s: &mut Desktop) {
    s.workspace.status_help = None;
}

pub(super) fn overlay(s: &Desktop, p: Palette, _k: &Kit) -> Option<El> {
    let help = s.workspace.status_help.as_ref()?;
    if reference(detail(s)?) != help.session || !s.workspace.goal {
        return None;
    }
    let dismiss = bar("rule-status-close".into(), "Close", p, close)
        .size(32., 32.)
        .pin(None, Some(8.), Some(8.), None)
        .center()
        .autofocus()
        .child(crate::branding::lucide("x", 16., p.secondary_text));
    let dialog = col()
        .key("rule-status-dialog")
        .role("dialog")
        .label(help.status)
        .modal(true, close)
        .focus_return(help.trigger.clone())
        .w_full()
        .max_w(512.)
        .radius(12.)
        .border(1., p.border)
        .fill(p.card)
        .shadow(8., 18., rune::Color::BLACK.alpha(0.1))
        .padding(25.)
        .gap(8.)
        .child(
            text(help.status)
                .font(TextStyle::new(18., 600.).mono().lh(18.))
                .role("heading")
                .color(p.foreground),
        )
        .child(
            text(help.description)
                .font(TextStyle::new(14., 400.).lh(20.))
                .color(p.muted)
                .wrap_anywhere(),
        )
        .child(dismiss);
    Some(crate::shell::dialog_layer(dialog, p))
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn press(rt: &mut rune::Runtime<Desktop>, key: &str) {
        let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        rt.settle_all();
        rt.frame(0.);
    }

    #[test]
    fn status_dialog_traps_focus_and_returns_to_each_rule_menu() {
        for (source, archived, expected) in [
            ("prompt", false, "Checked"),
            ("repo", false, "Pending"),
            ("prompt", true, "Released"),
        ] {
            let mut s = Desktop::default();
            s.nav.go(crate::Section::Workspace);
            s.scope = Route::Ready;
            s.filters.session = Some("chat".into());
            s.workspace.tour_tab(true);
            s.docs.insert("sessions", json!({
                "page":{"number":1,"as_of":"now","pages":1},
                "sessions":[{"session_ref":"chat","session_id":"one","tool":"codex","project_root":"/one","archived":archived}]
            }));
            s.docs.insert("session_detail",json!({
                "schema_version":1,"session_id":"one","session_ref":"chat","tool":"codex",
                "project_root":"/one","goal":{"text":"Review"},"archived":archived,
                "constraints":[{"source":source,"uid":"one","id":"r1","text":"Rule",
                    "check":if source=="repo" {"pending"} else {"automatic"},"released":archived}]
            }));
            let mut rt =
                rune::Runtime::new(s, crate::view, (960., 724.), rune::Env::new(false, 1.));
            rt.frame(0.);
            let trigger = "goal-rule-chat-0-menu";
            press(&mut rt, trigger);
            press(&mut rt, "goal-rule-chat-0-about");
            assert_eq!(
                rt.presented("rule-status-dialog").unwrap().0,
                [224., 314., 512., 96.]
            );
            assert_eq!(
                rt.state.workspace.status_help.as_ref().unwrap().status,
                expected
            );
            assert_eq!(rt.presented_focus_key(), Some("rule-status-close"));
            rt.key(KeyEvent {
                key: Key::Tab,
                mods: Default::default(),
            });
            rt.frame(1. / 60.);
            assert_eq!(rt.presented_focus_key(), Some("rule-status-close"));
            match expected {
                "Checked" => press(&mut rt, "rule-status-close"),
                "Pending" => {
                    rt.key(KeyEvent {
                        key: Key::Escape,
                        mods: Default::default(),
                    });
                }
                _ => {
                    rt.pointer_down(10., 10.);
                    rt.pointer_up(10., 10.);
                }
            }
            rt.frame(1. / 60.);
            rt.frame(0.);
            assert!(rt.state.workspace.status_help.is_none());
            assert_eq!(rt.presented_focus_key(), Some(trigger));
            assert!(rt.state.workspace.action.is_none());
        }
    }
}
