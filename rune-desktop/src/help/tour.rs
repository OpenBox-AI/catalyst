//! A tour over the page as it is: one control at a time is cut out of a dimmed
//! window, with a card beside it.
//!
//! It moves as the shipping tours do. A step without its control is passed
//! over where the source allows it, and is not counted. Some steps wait for
//! the person to use the control itself, and go on with what that opened.
use super::{
    close,
    tours::{Side, Step},
};
use crate::{Desktop, Section, shell::heading, theme::Palette, workspace};
use rune::{Cx, El, Key, KeyEvent, TextStyle, Tx, col, el, row, text};
use rune_kit::{Button, ButtonVariant, ControlSize, Kit};
use std::{
    cell::RefCell,
    collections::{BTreeSet, HashMap},
    time::Duration,
};

/// How long a step waits for its control once it was asked for.
const WAIT: f64 = 3.;
/// How long what a click opened has to be on screen before it counts.
const DRAWN: f64 = 0.25;
/// How far the card stays inside the window, and from its control.
const EDGE: f32 = 16.;
const GAP: f32 = 12.;
/// How far the cut-out reaches around its control.
const PAD: f32 = 4.;
const WIDTH: f32 = 320.;
/// Where the page begins, under its header and tabs.
pub(crate) const PAGE_TOP: &str = "page-top";
const HINT: &str = "Click the highlighted part, or Next, to go on.";

pub(super) struct Tour {
    steps: Vec<Step>,
    index: usize,
    pub(super) welcome: bool,
    /// It shows an open chat.
    session: bool,
    /// On the way to another step, and since when.
    going: Option<Going>,
    /// Steps that were shown. They count even when their control has gone.
    visited: BTreeSet<usize>,
    /// The answer to the made-up decision.
    pub(super) practice: Option<bool>,
    /// The step the window was last arranged for.
    arranged: Option<usize>,
    /// Each control that is on screen: its element, and where it is.
    seen: RefCell<HashMap<String, (String, Rect)>>,
    /// The card's height, which decides where it fits.
    card: f32,
}
#[derive(Clone, Copy)]
struct Going {
    forward: bool,
    since: f64,
    chosen: bool,
}

type Rect = [f32; 4];

/// The keys of the elements that stand for a control the source names.
fn keys(s: &Desktop, name: &str) -> Vec<String> {
    let own = match name {
        "attention-open-session" => crate::history::first_decision(s),
        "rules-rule-judged" => crate::rules::first_editable(s, true),
        "rules-rule" => crate::rules::first_editable(s, false),
        _ => None,
    };
    let fixed: &[&str] = match name {
        "sidebar-sessions" => &["nav-Workspace"],
        "sidebar-attention" => &["nav-Decisions"],
        "sidebar-help" => &["nav-Help"],
        "overview-metrics" => &["overview-metrics"],
        "attention-decision" => &["tour-decision"],
        // A chat that was answered meanwhile has only its goal left.
        "session-decisions" => &["session-decisions", "session-goal"],
        "sessions-row" => &["tour-chat"],
        "session-goal" => &["session-goal"],
        "session-tabs-goal" => &["checks-goal"],
        "session-tabs-timeline" => &["checks-timeline"],
        "session-timeline" => &["timeline-view"],
        "activity-tabs-findings" => &["history-tab-1"],
        "activity-finding" => &["tour-finding"],
        "finding-detail" => &["finding-panel"],
        "finops-metrics" => &["cost-metrics"],
        "finops-cost-by" => &["cost-groups"],
        "finops-tasks" => &["tour-task"],
        "receipt-answers" => &["receipt-answers"],
        "receipt-effort" => &["receipt-effort"],
        "resources-memory" => &["resources-memory"],
        "resources-holders" => &["resources-holders"],
        "resources-decisions" => &["resources-decisions"],
        "resources-mode" => &["resources-mode"],
        "rule-editor-text" => &["rule-editor-text", "rule-text"],
        "rule-editor-check" => &["rule-save", "rule-confirm"],
        "protection-tabs-agents" => &["agent-list"],
        "protection-tabs-scan" => &["agents-scan"],
        "scan-start" => &["security-check"],
        "protection-tabs-diagnostics" => &["agents-diagnostics"],
        "storage-metrics" => &["storage-estimates"],
        "storage-trash" => &["storage-trash"],
        "storage-restore" => &["tour-restore"],
        "storage-settings" => &["storage-settings"],
        "vault-requests" => &["vault-requests"],
        "vault-accounts" => &["vault-accounts"],
        "vault-add" => &["add-account"],
        "vault-grants" => &["vault-grants"],
        "settings-tabs-general" => &["settings-General"],
        "settings-tabs-safety" => &["settings-Safety checks"],
        "settings-tabs-privacy" => &["settings-Privacy"],
        name if name.starts_with("page-") => &["page-header"],
        _ => &[],
    };
    let fixed = fixed.iter().map(|key| (*key).to_owned());
    own.into_iter().chain(fixed).collect()
}

/// Whether the person has used the control of a step that waits for it.
fn used(s: &Desktop, step: &Step) -> bool {
    let of = |name: &str| step.target.iter().any(|t| t == name);
    let in_chat = s.nav.current() == Section::Workspace && s.filters.session.is_some();
    if of("attention-open-session") || of("sessions-row") {
        in_chat
    } else if of("session-tabs-timeline") {
        workspace::shows_timeline(s)
    } else if of("activity-tabs-findings") {
        s.filters.state.as_deref() == Some("findings")
    } else if of("activity-finding") {
        s.finding.is_some()
    } else if of("finops-tasks") {
        s.filters.cost_item.is_some()
    } else if of("rules-rule") {
        crate::rules::editing(s)
    } else if of("settings-tabs-safety") {
        s.settings_tab == "safety"
    } else {
        false
    }
}
/// Shows the tab a step needs. The other names are parts of one page here.
fn choose(s: &mut Desktop, view: &str) {
    match view {
        "session-tabs-goal" | "session-tabs-timeline" => {
            workspace::show_tab(s, view == "session-tabs-goal")
        }
        "settings-tabs-general" => crate::settings::request_tab(s, "general"),
        _ => {}
    }
}

impl Tour {
    pub(super) fn new(steps: Vec<Step>, welcome: bool, session: bool) -> Self {
        Self {
            steps,
            index: 0,
            welcome,
            session,
            going: None,
            visited: BTreeSet::new(),
            practice: None,
            arranged: None,
            seen: RefCell::default(),
            card: 180.,
        }
    }
    fn step(&self) -> &Step {
        &self.steps[self.index]
    }
    fn rect(&self, step: &Step) -> Option<Rect> {
        let seen = self.seen.borrow();
        let seen = step.target.iter().find_map(|name| seen.get(name));
        seen.map(|(_, rect)| *rect)
    }
    /// Without its control only a step the source says so of is passed over.
    fn here(&self, i: usize) -> bool {
        !self.steps[i].optional || self.rect(&self.steps[i]).is_some()
    }
    /// The step a move shows, and whether one was passed over that may still
    /// come while the page is read.
    fn destination(&self, forward: bool) -> (Option<usize>, bool) {
        let (mut at, mut unsure, mut opened) = (self.index, false, true);
        loop {
            let next = if forward {
                at + 1
            } else {
                match at.checked_sub(1) {
                    Some(before) => before,
                    None => return (None, unsure),
                }
            };
            at = next;
            let Some(step) = self.steps.get(at) else {
                return (None, unsure);
            };
            if step.sub && !opened {
                continue;
            }
            if self.here(at) {
                return (Some(at), unsure);
            }
            unsure = true;
            opened &= step.click.is_none();
        }
    }
    /// Which of how many steps this is. Those passed over do not count.
    fn count(&self) -> (usize, usize) {
        // What a click will show is not known yet, so it counts until it is.
        let (mut opened, mut ahead) = (true, false);
        let (mut at, mut all) = (0, 0);
        for (i, step) in self.steps.iter().enumerate() {
            let counts = if i <= self.index {
                i == self.index || self.visited.contains(&i)
            } else if step.sub {
                opened
            } else {
                ahead || self.here(i)
            };
            ahead |= counts && i >= self.index && step.click.is_some();
            if !step.sub {
                opened = counts || step.click.is_none();
            }
            all += usize::from(counts);
            at += usize::from(counts && i <= self.index);
        }
        (at, all)
    }
    /// A click that opened something cannot be taken back.
    fn can_go_back(&self) -> bool {
        self.index > 0
            && self.steps[self.index - 1].click.is_none()
            && self.destination(false).0.is_some()
    }
    /// Whether the person goes on with the control itself.
    fn waits_for_click(&self, s: &Desktop) -> bool {
        self.step().click.is_some() && self.rect(self.step()).is_some() && !used(s, self.step())
    }
}

/// The page or tab may change while a tour runs, if its own click did it.
pub(crate) fn follows(s: &Desktop, before: Section) -> bool {
    s.help_state.tour.as_ref().is_some_and(|tour| {
        s.help && s.nav.current() == before
            || s.help
                && tour.step().click.is_some()
                && tour.steps.get(tour.index + 1).is_some_and(|next| next.sub)
                && s.nav.current() == Section::Workspace
    })
}
pub(super) fn go(s: &mut Desktop, forward: bool, tx: &mut Tx) {
    let waits = s
        .help_state
        .tour
        .as_ref()
        .is_some_and(|t| t.waits_for_click(s));
    let Some(tour) = &mut s.help_state.tour else {
        return;
    };
    let held = tour.step().practice && tour.practice.is_none();
    if tour.going.is_some() || forward && (waits || held) || !forward && !tour.can_go_back() {
        return;
    }
    tour.going = Some(Going {
        forward,
        since: tx.clock(),
        chosen: false,
    });
    poll(s, tx.clock(), tx);
}
pub(super) fn answer(s: &mut Desktop, block: bool, tx: &mut Tx) {
    if let Some(tour) = &mut s.help_state.tour {
        tour.practice = Some(block);
        tx.focus_when_shown("tour-next", true);
    }
}
pub(super) fn key(s: &mut Desktop, event: &KeyEvent, tx: &mut Tx) -> bool {
    match event.key {
        Key::Escape => close(s, tx),
        Key::Left | Key::Right => go(s, event.key == Key::Right, tx),
        _ => return false,
    }
    true
}

/// The tour of a chat was gone through to its end.
fn finished(s: &mut Desktop) {
    let run = if s.help_state.toured {
        "replay"
    } else {
        "first"
    };
    let props = serde_json::json!({"entry_point":"help","run":run});
    s.track("tutorial_complete", props);
    if !std::mem::replace(&mut s.help_state.toured, true) {
        s.save_preferences()
    }
}

/// Moves on once the page shows what the next step is about.
pub(crate) fn poll(s: &mut Desktop, now: f64, tx: &mut Tx) {
    if !s.help {
        return;
    }
    let Some(tour) = &s.help_state.tour else {
        return;
    };
    let step = tour.step();
    // The control was used, so the tour goes on by itself.
    let arrived = tour.going.is_none() && tour.arranged == Some(tour.index);
    if arrived && step.click.is_some() && used(s, step) && tour.visited.contains(&tour.index) {
        let tour = s.help_state.tour.as_mut().expect("a tour");
        tour.going = Some(Going {
            forward: true,
            since: now,
            chosen: false,
        });
    }
    let tour = s.help_state.tour.as_ref().expect("a tour");
    let Some(going) = tour.going else {
        return arrange(s, now, tx);
    };
    let late = now - going.since >= WAIT;
    let (to, unsure) = tour.destination(going.forward);
    // A control may still come while the page is read.
    let drawn = tour.step().click.is_none() || now - going.since >= DRAWN;
    let reading = s.loading || !s.shown.settled() || !drawn;
    if unsure && reading && !late {
        return tx.wake_after(Duration::from_millis(50));
    }
    let Some(to) = to else {
        if going.forward {
            if tour.session {
                finished(s)
            }
            close(s, tx);
        } else if let Some(tour) = &mut s.help_state.tour {
            tour.going = None;
        }
        return;
    };
    let next = tour.steps[to].clone();
    if let Some(view) = next.view.as_ref().filter(|_| !going.chosen) {
        choose(s, view);
        if let Some(tour) = &mut s.help_state.tour {
            tour.going = Some(Going {
                chosen: true,
                ..going
            });
        }
        // What was just chosen is drawn first.
        return tx.wake_after(Duration::from_millis(20));
    }
    let there = next.target.is_empty() || tour.rect(&next).is_some();
    if !there && !late {
        return tx.wake_after(Duration::from_millis(50));
    }
    let tour = s.help_state.tour.as_mut().expect("a tour");
    tour.visited.insert(tour.index);
    (tour.index, tour.going, tour.practice) = (to, None, None);
    arrange(s, now, tx);
}
/// Brings the control of a new step into view and puts the keyboard there.
fn arrange(s: &mut Desktop, _now: f64, tx: &mut Tx) {
    let waits = s
        .help_state
        .tour
        .as_ref()
        .is_some_and(|t| t.waits_for_click(s));
    let Some(tour) = &mut s.help_state.tour else {
        return;
    };
    if tour.arranged == Some(tour.index) {
        return;
    }
    let target = {
        let seen = tour.seen.borrow();
        let mut names = tour.step().target.iter();
        names.find_map(|name| Some(seen.get(name)?.0.clone()))
    };
    tour.arranged = Some(tour.index);
    if waits {
        tour.visited.insert(tour.index);
    }
    let practice = tour.step().practice;
    if let Some(key) = &target {
        tx.scroll_into_view(key.clone());
    }
    match target.filter(|_| waits) {
        Some(key) => tx.focus_when_shown(key, true),
        None if practice => tx.focus_when_shown("practice-retry", true),
        None => tx.focus_when_shown("tour-next", true),
    }
}
/// Where the card goes: on the side the step asks for, else on the opposite
/// one, else where it covers least. It never leaves the window.
fn place(target: Option<Rect>, side: Side, size: (f32, f32), window: (f32, f32)) -> (f32, f32) {
    let (w, h) = size;
    let inside = |x: f32, y: f32| {
        (
            x.min(window.0 - EDGE - w).max(EDGE),
            y.min(window.1 - EDGE - h).max(EDGE),
        )
    };
    let Some([x, y, tw, th]) = target else {
        return inside((window.0 - w) / 2., (window.1 - h) / 2.);
    };
    let (right, bottom) = (x + tw, y + th);
    let at = |side| match side {
        Side::Left => (x - GAP - w, y),
        Side::Right => (right + GAP, y),
        Side::Top => (x, y - GAP - h),
        Side::Bottom => (x, bottom + GAP),
    };
    let fits = |side: &Side| match side {
        Side::Left => x - GAP - w >= EDGE,
        Side::Right => right + GAP + w <= window.0 - EDGE,
        Side::Top => y - GAP - h >= EDGE,
        Side::Bottom => bottom + GAP + h <= window.1 - EDGE,
    };
    let order = match side {
        Side::Left => [Side::Left, Side::Right, Side::Bottom, Side::Top],
        Side::Right => [Side::Right, Side::Left, Side::Bottom, Side::Top],
        Side::Top => [Side::Top, Side::Bottom, Side::Right, Side::Left],
        Side::Bottom => [Side::Bottom, Side::Top, Side::Right, Side::Left],
    };
    match order.into_iter().find(fits) {
        Some(side) => {
            let (x, y) = at(side);
            inside(x, y)
        }
        // A control as large as the page has the card in its far corner.
        None => inside(window.0, window.1),
    }
}

/// How much room the page makes under its header, so the card covers none of
/// it.
pub(crate) fn room(s: &Desktop) -> El {
    let tour = s.help_state.tour.as_ref().filter(|_| s.help);
    let room = tour
        .filter(|t| t.step().room && t.rect(t.step()).is_some())
        .map_or(0., |t| t.card + 2. * GAP);
    el().key(PAGE_TOP).w_full().h(room)
}

pub(crate) fn view(s: &Desktop, cx: &Cx<Desktop>, p: Palette, k: &Kit) -> Option<El> {
    let tour = s.help_state.tour.as_ref().filter(|_| s.help)?;
    {
        let mut seen = tour.seen.borrow_mut();
        seen.clear();
        for name in tour.steps.iter().flat_map(|step| &step.target) {
            let on_screen = |key: String| {
                let rect = cx.window_layout(&key);
                Some((key, rect.filter(|r| r[2] > 0. && r[3] > 0.)?))
            };
            if let Some(found) = keys(s, name).into_iter().find_map(on_screen) {
                seen.insert(name.clone(), found);
            }
        }
    }
    let step = tour.step();
    let window = cx.window_size();
    let hole = tour.rect(step).map(|[x, y, w, h]| {
        let (l, t) = ((x - PAD).max(0.), (y - PAD).max(0.));
        let (r, b) = ((x + w + PAD).min(window.0), (y + h + PAD).min(window.1));
        [l, t, (r - l).max(0.), (b - t).max(0.)]
    });
    let waits = tour.waits_for_click(s);
    let mut overlay = el().absolute(0., 0.).w_full().h_full().key("tour-overlay");
    if !waits {
        // Everything but the card is only shown.
        overlay = overlay.modal_tx(false, close).focus_return("nav-Help");
    }
    let shade = |[x, y, w, h]: Rect, name: &'static str| {
        el().key(name)
            .absolute(x, y)
            .size(w.max(0.), h.max(0.))
            .fill(p.scrim)
            .on_press_tx(close)
    };
    let [l, t, w, h] = hole.unwrap_or_default();
    let (r, b) = (l + w, t + h);
    overlay = if hole.is_some() {
        overlay
            .child(shade([0., 0., window.0, t], "tour-shade-top"))
            .child(shade([0., b, window.0, window.1 - b], "tour-shade-bottom"))
            .child(shade([0., t, l, h], "tour-shade-left"))
            .child(shade([r, t, window.0 - r, h], "tour-shade-right"))
    } else {
        overlay.child(shade([0., 0., window.0, window.1], "tour-shade-top"))
    };
    if hole.is_some() {
        let ring = el()
            .key("tour-stage")
            .absolute(l, t)
            .size(w, h)
            .radius(8.)
            .border(2.5, p.ring);
        // The control takes the click itself where the step asks for it.
        overlay = overlay.child(if waits {
            ring.inert()
        } else {
            ring.on_press_tx(|s: &mut Desktop, tx| go(s, true, tx))
        });
    }
    let size = (WIDTH, tour.card);
    let (x, y) = match cx
        .window_layout(PAGE_TOP)
        .filter(|_| step.room && hole.is_some())
    {
        Some([_, top, ..]) => {
            let (x, _) = place(hole, Side::Bottom, size, window);
            (x, (top + GAP).min(window.1 - EDGE - tour.card).max(EDGE))
        }
        None => place(hole, step.side, size, window),
    };
    Some(overlay.child(card(s, tour, waits, p, k).absolute(x, y)))
}

fn card(s: &Desktop, tour: &Tour, waits: bool, p: Palette, k: &Kit) -> El {
    let step = tour.step();
    let device = if s.windows { "PC" } else { "Mac" };
    let words = |copy: &str| {
        text(copy.replace("{device}", device))
            .font(TextStyle::new(14., 400.).lh(20.))
            .color(p.secondary_text)
            .wrap()
    };
    let small = |name: &'static str, variant| {
        Button::new(name)
            .control_size(ControlSize::Small)
            .variant(variant)
    };
    let title = step.title.replace("{device}", device);
    let mut card = col()
        .key("help-tour")
        .w(WIDTH)
        .role("dialog")
        .label(title.clone())
        .on_layout(|s: &mut Desktop, [_, _, _, h]| {
            if let Some(tour) = &mut s.help_state.tour {
                tour.card = h
            }
        })
        // Nothing under the card takes its clicks.
        .on_press(|_: &mut Desktop| {})
        .padding(16.)
        .gap(4.)
        .radius(12.)
        .fill(p.card)
        .border(1., p.border)
        .shadow(4., 18., rune::Color::BLACK.alpha(0.16))
        .child(
            row()
                .items_center()
                .w_full()
                .child(heading(&title, p).min_w(0.).shrink().grow(1.).wrap())
                .child(
                    small("×", ButtonVariant::Ghost)
                        .on_press_tx(close)
                        .build(k)
                        .key("tour-close")
                        .label("Close tour")
                        .press_on_return(),
                ),
        )
        .child(words(&step.description));
    if let Some(line) = step.click.as_ref().filter(|_| waits) {
        card = card.child(
            text(line.clone())
                .font(TextStyle::new(13., 600.).lh(20.))
                .color(p.primary)
                .mt(4.)
                .wrap(),
        );
    } else if tour.steps.iter().position(|step| step.click.is_none()) == Some(tour.index)
        && tour.rect(step).is_some()
    {
        card = card.child(
            text(HINT)
                .font(TextStyle::new(13., 400.).lh(20.))
                .color(p.muted)
                .mt(4.)
                .wrap(),
        );
    }
    if step.practice {
        card = card.child(super::practice_decision(tour.practice, p, k));
    }
    let (at, all) = tour.count();
    let last = tour.destination(true).0.is_none();
    let busy = tour.going.is_some();
    let mut actions = row().w_full().gap(8.).items_center().child(
        text(format!("{at} of {all}"))
            .font(TextStyle::new(12., 500.).lh(18.))
            .color(p.muted)
            .role("status"),
    );
    actions = actions.child(el().grow(1.));
    if !last || waits {
        actions = actions.child(
            small("Skip tour", ButtonVariant::Ghost)
                .on_press_tx(close)
                .build(k)
                .key("tour-skip")
                .press_on_return(),
        );
    }
    if tour.can_go_back() {
        actions = actions.child(
            crate::theme::secondary_button(k, "Back", |b| {
                b.disabled(busy)
                    .on_press_tx(|s: &mut Desktop, tx| go(s, false, tx))
            })
            .key("tour-back")
            .press_on_return(),
        )
    }
    if !waits {
        let name = match (last, tour.welcome) {
            (false, _) => "Next",
            (true, true) => "Got it",
            (true, false) => "Finish",
        };
        actions = actions.child(
            small(name, ButtonVariant::Contrast)
                .disabled(busy || step.practice && tour.practice.is_none())
                .on_press_tx(|s: &mut Desktop, tx| go(s, true, tx))
                .build(k)
                .key("tour-next")
                .press_on_return()
                .autofocus(),
        );
    }
    card.child(actions.mt(12.))
}

#[cfg(test)]
#[path = "tour_tests.rs"]
mod tests;
