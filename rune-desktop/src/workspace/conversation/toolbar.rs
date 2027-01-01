//! A simulated run may have its own linked goal, but never borrows the last
//! selected history record for its checks, favorites or refresh actions.
use super::*;
use crate::workspace::governance::Tab;
use rune_kit::{Menu, MenuItem, Placement};

#[derive(Default)]
pub(super) struct State {
    checks: bool,
    tab: Tab,
}

impl State {
    /// The panel moves on to the chat's own record.
    pub(super) fn take(&mut self) -> (bool, Tab) {
        (std::mem::take(&mut self.checks), self.tab)
    }
}

fn close_checks(s: &mut Desktop, tx: &mut Tx) {
    if let Some(chat) = current_mut(s) {
        chat.toolbar.checks = false;
        tx.focus_when_shown("chat-checks", true);
    }
}

const VIEWS: [(Tab, &str); 3] = [
    (Tab::Goal, "Goal & rules"),
    (Tab::Timeline, "Timeline"),
    (Tab::Receipts, "Changes made"),
];

fn show_checks(s: &mut Desktop, tab: Tab) {
    s.workspace.menu = None;
    if let Some(chat) = current_mut(s) {
        chat.toolbar.checks = true;
        chat.toolbar.tab = tab;
    }
}

/// Ends the chat on screen, unless its agent is still working.
fn end_chat(s: &mut Desktop, tx: &mut Tx) {
    s.workspace.menu = None;
    if current(s).is_some_and(connected::closable) {
        close_chat(s, tx);
    }
}
/// "Close chat" for a live chat shown with its record.
pub(in crate::workspace) fn close_item(s: &Desktop) -> Option<MenuItem> {
    let chat = current(s)?;
    Some(
        MenuItem::new("Close chat")
            .key("close-chat")
            .danger(true)
            .disabled(!connected::closable(chat))
            .on_select_tx(end_chat),
    )
}

pub(crate) fn controls(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) -> Option<El> {
    // A chat with a record of its own has the same controls as a listed one.
    let chat = current(s).filter(|chat| !chat.connected.linked)?;
    static INSPECTOR: rune::Icon = rune::Icon::svg(
        "panel-right",
        include_str!("../../../assets/panel-right.svg"),
    );
    static MORE: rune::Icon =
        rune::Icon::svg("ellipsis", include_str!("../../../assets/ellipsis.svg"));
    let icon = |name: &str, glyph: &'static rune::Icon| {
        row()
            .role("button")
            .label(name)
            .focusable(true)
            .press_on_return()
            .size(36., 36.)
            .center()
            .radius(8.)
            .hover_fill(p.hover)
            .focus_ring(2., 0., p.ring)
            .child(rune::icon(glyph, 16.).color(p.foreground).a11y_hidden())
    };
    let mut checks = icon("What Catalyst checked", &INSPECTOR)
        .key("chat-checks")
        .help("Checks")
        .expanded(chat.toolbar.checks)
        .on_press_tx(|s: &mut Desktop, tx| {
            if let Some(chat) = current(s) {
                if chat.toolbar.checks {
                    close_checks(s, tx);
                } else {
                    show_checks(s, chat.toolbar.tab);
                }
            }
        });
    if chat.toolbar.checks {
        checks = checks.fill(p.sunken);
    }
    let mut menu_kit = k.clone();
    menu_kit.metrics.popup_row = Some(rune_kit::PopupRowMetrics {
        height: 32.,
        radius: 6.,
    });
    let mut menu = Menu::new("chat-more")
        .label("More actions")
        .padding(5.)
        .min_width(130.)
        .placement(Placement::BottomEnd)
        .open(s.workspace.menu == Some("chat-more"))
        .trigger(icon("More actions", &MORE).on_press(|s: &mut Desktop| {
            s.workspace.menu = (s.workspace.menu != Some("chat-more")).then_some("chat-more")
        }))
        .on_close(|s: &mut Desktop| s.workspace.menu = None);
    for (tab, name) in VIEWS {
        menu = menu.item(
            MenuItem::new(name)
                .key(format!("chat-view-{name}"))
                .on_select(move |s| show_checks(s, tab)),
        );
    }
    let menu = menu
        .item(
            MenuItem::new("Add to favorites")
                .key("chat-favorite")
                .disabled(true),
        )
        .separator()
        .item(
            MenuItem::new("Close chat")
                .key("close-chat")
                .danger(true)
                .disabled(!connected::closable(chat))
                .on_select_tx(end_chat),
        );
    Some(
        row()
            .gap(8.)
            .pr(8.)
            .items_center()
            .child(checks)
            .child(menu.build(&menu_kit, layers)),
    )
}

pub(crate) fn wrap(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    view: El,
    layers: &mut Vec<El>,
    width: f32,
) -> El {
    if let Some(chat) = current(s).filter(|chat| chat.toolbar.checks && !chat.connected.linked) {
        with_checks(p, k, view, layers, width, Some(chat))
    } else {
        view
    }
}

fn linked_checks(chat: &Chat, goal: &Value, rules: &[Value], p: Palette, k: &Kit) -> El {
    let tab = chat.toolbar.tab;
    let mut tabs = row()
        .role("navigation")
        .label("Check views")
        .w_full()
        .px(16.)
        .gap(4.);
    for (which, name) in VIEWS {
        let mut button = bar(format!("check-view-{name}"), name, p, move |s| {
            show_checks(s, which)
        })
        .h(40.)
        .px(8.)
        .child(label(
            name,
            14.,
            500.,
            if tab == which { p.foreground } else { p.muted },
        ));
        if which == tab {
            button = button
                .current(rune::Current::Page)
                .child(el().absolute(0., 38.).w_full().h(2.).fill(p.primary));
        }
        tabs = tabs.child(button);
    }
    let mut body = crate::workspace::scroll("check-contents")
        .gap(20.)
        .padding(16.);
    // The in-memory governance transport returns an empty timeline for this
    // session. A pending question is not a checked tool or a receipt.
    let unavailable = |name: &str| {
        crate::theme::secondary_button(k, name, |b| b.disabled(true))
            .help("Unavailable for simulated chats")
    };
    let way = |name: &'static str, key: &str| {
        checks::way(k, p, name, key, false, |_| {}).help("Unavailable for simulated chats")
    };
    match tab {
        Tab::Goal => {
            let words = field(goal, "text");
            let edit = rune_kit::IconButton::new(crate::branding::lucide_icon("pencil"))
                .variant(rune_kit::IconButtonVariant::Ghost)
                .control_size(ControlSize::Small)
                .label("Edit goal")
                .disabled(true)
                .build(k)
                .help("Unavailable for simulated chats");
            let manage = crate::shell::quiet_button(k, "Manage", |b| b.disabled(true))
                .help("Unavailable for simulated chats");
            let active = rules.iter().filter(|rule| rule["released"] != true);
            let mut list = col().w_full().gap(6.);
            for rule in active.clone() {
                list = list.child(side_panel::rule_card(rule, None, p, k));
            }
            let list = col()
                .key("linked-rules")
                .w_full()
                .gap(8.)
                .child(
                    row()
                        .w_full()
                        .items_center()
                        .child(checks::section("Rules", Some(active.count()), p).grow(1.))
                        .child(manage),
                )
                .child(list);
            body = body
                .child(
                    col()
                        .w_full()
                        .gap(8.)
                        .child(checks::section(
                            "Goals",
                            Some(usize::from(!words.is_empty())),
                            p,
                        ))
                        .child(checks::goal_card(goal, Some(edit), p)),
                )
                .child(
                    col()
                        .w_full()
                        .gap(8.)
                        .child(heading("Checks in this chat", p))
                        .child(checks::tiles(checks::counts(&[]), p)),
                )
                .child(
                    list.child(
                        text("No protected files")
                            .font(k.ty.small.lh(18.))
                            .color(p.muted),
                    ),
                )
                .child(way("Open the full goal and rules", "linked-full-goal"));
        }
        Tab::Timeline => {
            body = body.child(
                col()
                    .key("linked-timeline")
                    .w_full()
                    .gap(8.)
                    .child(checks::actions_head(p, k))
                    .child(
                        text("Checked actions appear here.")
                            .font(k.ty.ui)
                            .color(p.muted),
                    )
                    .child(
                        col()
                            .pt(8.)
                            .child(way("Open the full timeline", "linked-full-timeline")),
                    ),
            );
        }
        Tab::Receipts => {
            body = body
                .child(checks::cost(k, p, "—", true, "linked-cost"))
                .child(checks::changes(k, p, unavailable("See changes made")));
        }
    }
    col()
        .w_full()
        .min_h(0.)
        .grow(1.)
        .child(tabs)
        .child(el().h(1.).w_full().fill(p.border))
        .child(body)
}

fn with_checks(
    p: Palette,
    k: &Kit,
    view: El,
    layers: &mut Vec<El>,
    width: f32,
    chat: Option<&Chat>,
) -> El {
    const UNRECORDED: &str =
        "Catalyst hasn’t recorded this chat yet. Until it does, we can’t show what was checked.";
    let known = chat.is_some_and(|chat| {
        chat.run
            .live()
            .is_some_and(|l| l.row.provider_session_id.is_some())
    });
    let reading = known && chat.is_some_and(|chat| chat.connected.reading());
    let wide = width >= 1200.;
    let pane = col()
        .w(384.)
        .h_full()
        .fill(p.card)
        .border(1., p.border)
        .label("What Catalyst checked")
        .key(if wide { "checks-aside" } else { "checks-sheet" })
        .role(if wide { "complementary" } else { "dialog" })
        .child(checks::head(p, wide, close_checks))
        .child(
            if let Some(chat) = chat
                && let Some((goal, rules)) = chat.run.linked_goal()
            {
                linked_checks(chat, goal, rules, p, k)
            } else {
                col()
                    .w_full()
                    .padding(16.)
                    .gap(12.)
                    .child(if reading {
                        label("Checking Catalyst records…", 14., 400., p.muted)
                    } else {
                        label(UNRECORDED, 14., 400., p.foreground)
                            .role("status")
                            .wrap()
                    })
                    .child(
                        crate::theme::secondary_button(k, "Refresh", |b| {
                            b.disabled(!known).on_press(connected::selected)
                        })
                        .key("checks-refresh")
                        .size(86., 36.),
                    )
            },
        );
    if wide {
        row()
            .w_full()
            .min_h(0.)
            .child(view.grow(1.).min_w(0.).shrink())
            .child(pane)
    } else {
        layers.push(
            row()
                .absolute(0., 0.)
                .w_full()
                .h_full()
                .justify_end()
                .fill(p.scrim)
                .child(
                    pane.modal_tx(true, close_checks)
                        .focus_return("chat-checks"),
                ),
        );
        view
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use rune::{Cx, Env, Runtime};

    #[test]
    #[ignore = "requires an isolated Workspace governance recording"]
    fn linked_checks_switch_views_without_reading_a_saved_session_or_answering() {
        let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
        let mut state = crate::fixtures::simulator(&root).unwrap();
        new_chat::begin(&mut state);
        state.workspace.draft.text = TextEdit::new("Review the protected README");
        let mut rt = Runtime::new(state, crate::view, (960., 680.), Env::new(false, 1.));
        rt.frame(0.);
        rt.update(send);
        rt.frame(0.);
        rt.update(|s, tx| {
            crate::poll(s, 1., tx);
        });
        rt.frame(0.);
        rt.settle_all();
        rt.frame(0.);
        let key = current(&rt.state).unwrap().run.decision_key().unwrap();
        let click = |rt: &mut Runtime<Desktop>, name: &str| {
            let (x, y) = rt.find(name).unwrap_or_else(|| panic!("Missing {name}"));
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            rt.frame(1. / 60.);
            rt.settle_all();
            rt.frame(0.);
        };
        click(&mut rt, "chat-checks");
        for (tab, content) in [
            ("Goal & rules", "linked-rules"),
            ("Timeline", "linked-timeline"),
            ("Changes made", "linked-cost"),
            ("Goal & rules", "linked-rules"),
        ] {
            click(&mut rt, &format!("check-view-{tab}"));
            assert!(rt.presented(content).is_some());
            assert!(rt.presented("checks-refresh").is_none());
            assert!(rt.state.filters.session.is_none());
            assert!(rt.state.reader.is_none());
        }
        click(&mut rt, "close-checks");
        assert!(rt.presented("checks-sheet").is_none());
        assert!(std::sync::Arc::ptr_eq(
            &key,
            &current(&rt.state).unwrap().run.decision_key().unwrap()
        ));
    }

    #[test]
    fn checks_switch_between_sheet_and_aside_without_using_saved_chat_details() {
        fn render(_: &Desktop, cx: &mut Cx<Desktop>) -> El {
            let mut layers = Vec::new();
            let content = with_checks(
                Palette::new(false),
                &crate::theme::kit(false),
                col().key("conversation").w_full().h_full(),
                &mut layers,
                cx.window_size().0,
                None,
            );
            rune_kit::root(content, layers)
        }
        for width in [960., 1199., 1200., 1440.] {
            let mut rt = Runtime::new(
                Desktop::default(),
                render,
                (width, 680.),
                Env::new(false, 1.),
            );
            rt.frame(0.);
            assert_eq!(rt.presented("checks-sheet").is_some(), width < 1200.);
            assert_eq!(rt.presented("checks-aside").is_some(), width >= 1200.);
            assert!(rt.presented("close-checks").is_some());
            assert!(rt.presented("checks-refresh").is_some());
            assert_eq!(
                rt.presented("conversation").unwrap().0[2],
                if width < 1200. { width } else { width - 384. }
            );
        }
    }
}
