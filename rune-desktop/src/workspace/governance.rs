//! The Workspace inspector stays beside the conversation on wide windows.
//! Its controls only read the selected session, never another project's record.
use super::*;
use rune_kit::{Menu, MenuItem, Placement};

#[derive(Default, Clone, Copy, PartialEq, Eq)]
pub(super) enum Tab {
    #[default]
    Goal,
    Timeline,
    Receipts,
}
const TABS: [(Tab, &str); 3] = [
    (Tab::Goal, "Goal & rules"),
    (Tab::Timeline, "Timeline"),
    (Tab::Receipts, "Changes made"),
];

fn current(s: &Desktop) -> Option<&Value> {
    let id = s.filters.session.as_deref()?;
    if s.workspace.creating() || s.workspace.timeline {
        return None;
    }
    // A chat that just began may not be listed yet, but its record is read.
    rows_for_toolbar(s)
        .find(|r| reference(r) == id)
        .or_else(|| actions::detail(s).filter(|_| conversation::connected::linked(&s.workspace)))
}

pub(crate) fn cancel_cost(s: &mut Desktop) {
    if s.workspace.cost_pending.take() == Some(s.generation) {
        s.cancel.store(true, std::sync::atomic::Ordering::Release);
        s.generation += 1;
        s.loading = false;
    }
    s.docs.remove("session_cost");
}
pub(crate) fn after_refresh(s: &mut Desktop) {
    if s.workspace.checks_open && s.workspace.tab == Tab::Receipts && current(s).is_some() {
        show(s, Tab::Receipts);
    }
}

fn close(s: &mut Desktop, tx: &mut Tx) {
    cancel_cost(s);
    s.workspace.checks_open = false;
    tx.focus_when_shown("chat-checks", true);
}

pub(super) fn show(s: &mut Desktop, tab: Tab) {
    cancel_cost(s);
    s.workspace.checks_open = true;
    s.workspace.tab = tab;
    s.workspace.menu = None;
    if tab != Tab::Receipts
        || s.loading
        || s.scope != crate::startup::Route::Ready
        || actions::menu(s).is_none()
    {
        return;
    }
    let Some(id) = s.filters.session.as_deref() else {
        return;
    };
    let mut query = crate::data::request("session_cost", &["finops", "receipt", "--query-stdin"]);
    query.input = Some(serde_json::json!({"session_ref":id,"limit":1}).to_string());
    s.docs.remove("session_cost");
    s.cancel.store(true, std::sync::atomic::Ordering::Release);
    s.generation += 1;
    s.workspace.cost_pending = Some(s.generation);
    #[cfg(any(test, feature = "fixture-preview"))]
    if let Some(tape) = &s.preview {
        let result = tape.read_page(s, vec![query], None);
        accept_cost(s, s.generation, result);
        return;
    }
    if s.reader.is_some() {
        s.loading = true;
        s.submit(vec![query], Default::default(), s.scope);
    }
}

pub(crate) fn accept_cost(
    s: &mut Desktop,
    generation: u64,
    result: Result<crate::data::Documents, String>,
) {
    if s.generation != generation || s.workspace.cost_pending != Some(generation) {
        return;
    }
    s.workspace.cost_pending = None;
    s.loading = false;
    if !s.workspace.checks_open || s.workspace.tab != Tab::Receipts || actions::menu(s).is_none() {
        return;
    }
    if let Ok(mut docs) = result
        && let Some(cost) = docs.remove("session_cost")
    {
        s.docs.insert("session_cost", cost);
    }
}

fn cost_label(s: &Desktop) -> String {
    if s.loading {
        return "Reading recorded usage…".into();
    }
    let Some(doc) = s.docs.get("session_cost") else {
        return "This chat’s cost isn’t available yet.".into();
    };
    let coding = &doc["data"]["summary"]["coding"];
    let mut cost = crate::pages::cost(coding);
    if cost != "—" && coding["unpriced_units"].as_u64().is_some_and(|n| n > 0) {
        cost.push_str(" priced so far");
    }
    cost
}

pub(crate) fn toolbar(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) -> Option<El> {
    let session = current(s)?;
    static INSPECTOR: rune::Icon =
        rune::Icon::svg("panel-right", include_str!("../../assets/panel-right.svg"));
    static MORE: rune::Icon =
        rune::Icon::svg("ellipsis", include_str!("../../assets/ellipsis.svg"));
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
    let mut inspect = icon("What Catalyst checked", &INSPECTOR)
        .help("Checks")
        .key("chat-checks")
        .expanded(s.workspace.checks_open)
        .on_press_tx(|s: &mut Desktop, tx| {
            if s.workspace.checks_open {
                close(s, tx)
            } else {
                show(s, s.workspace.tab)
            }
        });
    if s.workspace.checks_open {
        inspect = inspect.fill(p.sunken);
    }
    let mut menu_kit = k.clone();
    menu_kit.metrics.popup_row = Some(rune_kit::PopupRowMetrics {
        height: 32.,
        radius: 6.,
    });
    let mut options = Menu::new("chat-more")
        .label("More actions")
        .min_width(130.)
        .placement(Placement::BottomEnd)
        .open(s.workspace.menu == Some("chat-more"))
        .trigger(icon("More actions", &MORE).on_press(|s: &mut Desktop| {
            s.workspace.menu = (s.workspace.menu != Some("chat-more")).then_some("chat-more")
        }))
        .on_close(|s: &mut Desktop| s.workspace.menu = None);
    for (tab, name) in TABS {
        if tab == Tab::Receipts && archived(session) {
            continue;
        }
        options = options.item(
            MenuItem::new(name)
                .key(format!("chat-view-{name}"))
                .on_select(move |s: &mut Desktop| show(s, tab)),
        )
    }
    let id = reference(session).to_owned();
    let favorite = s.workspace.favorite(&id);
    options = options.item(
        MenuItem::new(if favorite {
            "Remove from favorites"
        } else {
            "Add to favorites"
        })
        .key("chat-favorite")
        .on_select(move |s: &mut Desktop| {
            s.workspace.menu = None;
            if s.filters.session.as_deref() == Some(id.as_str()) {
                toggle(&mut s.workspace.favorites, &id)
            }
        }),
    );
    if let Some(close) = conversation::toolbar::close_item(s) {
        options = options.separator().item(close);
    }
    Some(
        row()
            .gap(8.)
            .pr(8.)
            .items_center()
            .child(inspect)
            .child(options.build(&menu_kit, layers)),
    )
}

pub(crate) fn panel(s: &Desktop, p: Palette, k: &Kit, wide: bool) -> Option<El> {
    current(s)?;
    if !s.workspace.checks_open {
        return None;
    }
    let mut pane = col()
        .w(384.)
        .h_full()
        .fill(p.card)
        .border(1., p.border)
        .label("What Catalyst checked")
        .key(if wide { "checks-aside" } else { "checks-sheet" })
        .role(if wide { "complementary" } else { "dialog" });
    pane = pane.child(checks::head(p, wide, close));
    if let Some(doc) = actions::detail(s) {
        let tab = if archived(doc) && s.workspace.tab == Tab::Receipts {
            Tab::Goal
        } else {
            s.workspace.tab
        };
        let mut tabs = row()
            .role("navigation")
            .label("Check views")
            .w_full()
            .px(16.)
            .gap(4.);
        for (which, name) in TABS {
            if which == Tab::Receipts && archived(doc) {
                continue;
            }
            let mut btn = bar(format!("check-view-{name}"), name, p, move |s| {
                show(s, which)
            })
            .h(40.)
            .px(8.)
            .child(label(
                name,
                14.,
                500.,
                if tab == which { p.foreground } else { p.muted },
            ));
            if tab == which {
                btn = btn
                    .current(rune::Current::Page)
                    .child(el().absolute(0., 38.).w_full().h(2.).fill(p.primary))
            }
            tabs = tabs.child(btn);
        }
        pane = pane.child(tabs).child(el().h(1.).w_full().fill(p.border));
        let mut body = scroll("check-contents").gap(20.).padding(16.);
        if conversation::connected::stale(s) {
            body = body.child(
                text("This chat may be out of date. Refresh to answer its decisions.")
                    .font(k.ty.ui)
                    .color(p.foreground)
                    .role("status")
                    .key("checks-stale")
                    .wrap(),
            );
        }
        match tab {
            Tab::Goal => {
                body = body
                    .children(side_panel::goal(s, doc, p, k))
                    .child(checks::way(
                        k,
                        p,
                        "Open the full goal and rules",
                        "open-full-goal",
                        true,
                        |s| s.workspace.tour_tab(true),
                    ))
            }
            Tab::Timeline => {
                body = body.child(
                    col()
                        .w_full()
                        .gap(8.)
                        .child(checks::actions_head(p, k))
                        .child(checks::actions(s, doc, p, k))
                        .child(checks::way(
                            k,
                            p,
                            "Open the full timeline",
                            "open-full-timeline",
                            true,
                            |s| s.workspace.open_timeline(None),
                        )),
                );
            }
            Tab::Receipts => {
                let cost = cost_label(s);
                // A sentence stands in for the figure until there is one.
                let figure = s.docs.contains_key("session_cost") && !s.loading;
                body = body
                    .child(checks::cost(k, p, &cost, figure, "session-cost"))
                    .child(checks::changes(
                        k,
                        p,
                        crate::shell::button(k, "See changes made", receipts::open)
                            .key("open-changes"),
                    ));
            }
        }
        pane = pane.child(body);
    } else {
        let mut message = col().w_full().padding(16.).gap(12.);
        if s.loading {
            message = message.child(label("Checking Catalyst records…", 14., 400., p.muted))
        } else {
            message = message
                .child(
                    label("Couldn’t load this chat’s record.", 14., 400., p.foreground)
                        .role("status")
                        .h(20.),
                )
                .child(
                    crate::shell::button(k, "Refresh", Desktop::refresh)
                        .key("checks-refresh")
                        .size(86., 36.),
                )
        }
        pane = pane.child(message);
    }
    Some(if wide {
        pane
    } else {
        row()
            .absolute(0., 0.)
            .w_full()
            .h_full()
            .justify_end()
            .fill(p.scrim)
            .child(pane.modal_tx(true, close).focus_return("chat-checks"))
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    #[ignore = "requires browser simulator session receipts"]
    fn changes_made_loads_the_selected_session_cost_and_never_reuses_it_for_another_chat() {
        let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
        let mut s = crate::fixtures::simulator(&root).unwrap();
        let rows = s.docs["sessions"]["sessions"].clone();
        s.filters.session = Some(reference(&rows[0]).to_owned());
        s.refresh();
        show(&mut s, Tab::Receipts);
        assert!(s.docs.contains_key("session_cost"));
        assert!(s.docs.contains_key("timeline"));
        s.docs.get_mut("session_cost").unwrap()["stale_marker"] = true.into();
        s.refresh();
        assert!(s.docs.contains_key("session_cost"));
        assert!(s.docs["session_cost"].get("stale_marker").is_none());
        s.docs.get_mut("session_cost").unwrap()["stale_marker"] = true.into();
        s.filters.session = Some(reference(&rows[1]).to_owned());
        s.refresh();
        assert!(s.docs.contains_key("session_cost"));
        assert!(s.docs["session_cost"].get("stale_marker").is_none());
        show(&mut s, Tab::Receipts);
        assert!(s.docs.contains_key("session_cost"));
        s.scope = crate::startup::Route::Restored;
        s.docs.remove("session_cost");
        show(&mut s, Tab::Receipts);
        assert!(!s.docs.contains_key("session_cost"));
    }
}

#[cfg(test)]
mod switch_tests {
    use super::*;
    #[test]
    fn switching_tabs_cancels_cost_loading_and_ignores_late_response() {
        let mut s = Desktop::default();
        s.nav.go(crate::Section::Workspace);
        s.scope = crate::startup::Route::Ready;
        s.filters.session = Some("chat".into());
        let (wake, rx) = std::sync::mpsc::sync_channel(1);
        s.reader = Some(crate::Reader {
            wake,
            next: Default::default(),
        });
        s.docs.insert("session_detail",serde_json::json!({"schema_version":1,"session_id":"one","session_ref":"chat","goal":{"status":"active","text":"Review"},"constraints":[]}));
        show(&mut s, Tab::Receipts);
        rx.try_recv().unwrap();
        let pending = s.generation;
        let cancel = s.cancel.clone();
        show(&mut s, Tab::Timeline);
        assert!(cancel.load(std::sync::atomic::Ordering::Acquire));
        assert!(!s.loading);
        s.loading = true;
        accept_cost(&mut s, pending, Err("late".into()));
        assert!(s.loading);
    }
}
