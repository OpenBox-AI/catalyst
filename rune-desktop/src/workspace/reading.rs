//! The recorded conversation: what the developer asked, what the agent said,
//! and one line for the work between. Only the rows near the screen are built.
use super::timeline_log::{self as log, Action, Line};
use super::timeline_reads::{self as reads, Reply};
use super::*;
use crate::branding::lucide as icon;
use rune::GrowthSpec;
use std::{cell::RefCell, sync::Arc};

/// The reading width, as in the agents' own apps.
const WIDTH: f32 = 768.;
/// The most of one message that is drawn in place. The details hold the rest.
const DRAWN: usize = 64 << 10;

#[derive(Default)]
pub(super) struct State {
    /// The lines of work the developer opened.
    pub(super) open: HashSet<String>,
    index: RefCell<Option<(Stamp, Arc<Index>)>>,
}

/// What the rows were made of. A document keeps them while its snapshot and
/// its lists stay where they are.
#[derive(Clone, Debug, PartialEq, Hash)]
pub(super) struct Stamp {
    lists: [(usize, usize); 2],
    snapshot: String,
    agent: &'static str,
    root: String,
}

#[derive(Clone, Debug, PartialEq)]
pub(super) enum Step {
    Prompt,
    /// One of the turn's messages, replies or notes.
    Entry {
        at: usize,
        named: bool,
    },
    /// Actions in a row, by their place in the document.
    Work(Vec<usize>),
    Omitted(u64),
}
#[derive(Debug)]
pub(super) struct Row {
    pub(super) key: String,
    pub(super) group: usize,
    pub(super) step: Step,
}
pub(super) struct Index {
    agent: &'static str,
    root: String,
    pub(super) rows: Vec<Row>,
}

/// An action that ran as asked although a check had something to say. It is
/// counted on the line of its work, so that the conversation stays readable.
fn passed(item: &Value) -> bool {
    matches!(field(item, "status"), "warning" | "snapshotted") && item["snapshot_partial"] != true
}

pub(super) fn rows(doc: &Value, agent: &str) -> Vec<Row> {
    let items = array(&doc["items"]);
    let places: HashMap<_, _> = items
        .iter()
        .enumerate()
        .map(|(at, item)| (field(item, "activity_id"), at))
        .collect();
    let mut rows = Vec::new();
    for (group, turn) in array(&doc["groups"]).iter().enumerate() {
        if turn["kind"] != "turn" {
            continue;
        }
        let mut push = |key: String, step| rows.push(Row { key, group, step });
        // The newest action never changes when an older page arrives above.
        let newest = array(&turn["activity_ids"]).last().and_then(Value::as_str);
        let turn_key = format!(
            "{}:{}:{}",
            field(turn, "thread_id"),
            field(turn, "turn_id"),
            newest.map_or_else(|| group.to_string(), str::to_owned)
        );
        if turn["continued_before"] != true && prompt_text(&turn["prompt"]).is_some() {
            push(format!("ask:{turn_key}"), Step::Prompt);
        }
        let mut named = false;
        let mut work: Vec<usize> = Vec::new();
        let entries = array(&turn["entries"]);
        let flush = |work: &mut Vec<usize>, push: &mut dyn FnMut(String, Step)| {
            if let Some(last) = work.last() {
                let key = format!("work:{}", field(&items[*last], "activity_id"));
                push(key, Step::Work(std::mem::take(work)));
            }
        };
        for line in turn_lines(turn, items, &places) {
            match line {
                TurnLine::Tool(at) => {
                    // An action that needs a look keeps a line of its own.
                    let flagged = |at: usize| {
                        !passed(&items[at])
                            && log::status(&items[at], agent).is_some_and(|s| s.attention)
                    };
                    if work.last().is_some_and(|last| flagged(*last)) || flagged(at) {
                        flush(&mut work, &mut push);
                    }
                    work.push(at);
                }
                TurnLine::Entry(at) => {
                    let entry = &entries[at];
                    let said = matches!(field(entry, "kind"), "message" | "reply");
                    if !said && !matches!(field(entry, "kind"), "stop" | "could_not_review") {
                        continue;
                    }
                    flush(&mut work, &mut push);
                    let step = Step::Entry {
                        at,
                        named: said && !named,
                    };
                    named |= said;
                    push(format!("said:{turn_key}:{at}"), step);
                }
            }
        }
        flush(&mut work, &mut push);
        if let Some(n) = turn["omitted_messages"].as_u64().filter(|n| *n > 0) {
            push(format!("omitted:{turn_key}"), Step::Omitted(n));
        }
    }
    rows
}

pub(super) fn indexed(s: &Desktop, id: &str, doc: &Value) -> (Stamp, Arc<Index>) {
    let (agent, root) = timeline_view::agent_and_root(s, id);
    let list = |key: &str| {
        let list = array(&doc[key]);
        (list.as_ptr() as usize, list.len())
    };
    let stamp = Stamp {
        lists: [list("items"), list("groups")],
        snapshot: field(doc, "snapshot").to_owned(),
        agent,
        root: root.clone(),
    };
    let mut kept = s.workspace.reading.index.borrow_mut();
    if let Some(kept) = kept.as_ref().filter(|kept| kept.0 == stamp) {
        return kept.clone();
    }
    let rows = rows(doc, agent);
    let index = Arc::new(Index { agent, root, rows });
    kept.insert((stamp, index)).clone()
}

struct Page<'a> {
    s: &'a Desktop,
    p: Palette,
    k: &'a Kit,
    provider: &'a str,
    index: &'a Index,
}

impl Page<'_> {
    fn quiet(&self, words: impl Into<String>) -> El {
        text(words.into())
            .font(TextStyle::new(12., 400.).lh(18.))
            .color(self.p.muted)
            .wrap()
    }

    /// The whole of a text the list had to cut, once it was read.
    fn whole(&self, entry: &Value, keys: [&str; 2]) -> (Option<String>, Option<El>) {
        if entry["truncated"] != true {
            return (None, None);
        }
        let id = field(entry, "activity_id").to_owned();
        let Some(args) = reads::args(self.s, &["--activity-id", &id, "--bodies"]) else {
            return (None, Some(self.quiet("Shortened")));
        };
        let reply = reads::reply(self.s, &args);
        let open = |title: &str| {
            let (key, id) = (format!("whole-{id}"), id.clone());
            timeline_view::ghost(self.k, title, move |s, _| inspector::open(s, &id)).key(key)
        };
        match reply {
            Reply::Ready(doc) => {
                let whole = keys
                    .iter()
                    .find_map(|key| inspector::captured(&doc["content"][*key]));
                let Some(whole) = whole else {
                    return (None, Some(open("Shortened. Open details")));
                };
                if whole.len() <= DRAWN {
                    return (Some(whole.to_owned()), None);
                }
                let cut = whole.floor_char_boundary(DRAWN);
                (Some(whole[..cut].to_owned()), Some(open("Open the rest")))
            }
            Reply::Failed | Reply::Stale => (None, Some(open("Shortened. Open details"))),
            // Asked for as the row comes near the screen.
            Reply::Idle | Reply::Loading => (
                None,
                Some(
                    self.quiet("Loading the rest…")
                        .key(format!("rest-{id}"))
                        .on_mount(move |s: &mut Desktop, tx| {
                            reads::want(s, args.clone(), false, tx)
                        }),
                ),
            ),
        }
    }

    fn prompt(&self, key: &str, prompt: &Value) -> El {
        let p = self.p;
        let shown = prompt_text(prompt).unwrap_or_default();
        if prompt["state"] != "captured" {
            return self.quiet(shown);
        }
        let (whole, more) = self.whole(prompt, ["prompt", "input"]);
        let mut sent = whole.unwrap_or(shown);
        let mut source = None;
        // One an app wrote shows what it says, and all of it when asked.
        if let Some(words) = automated::read(&sent) {
            let open = self.s.workspace.reading.open.contains(key);
            if !open {
                sent = words.unwrap_or_else(|| "Automated message".into());
            }
            let title = if open { "Show less" } else { "Show as sent" };
            let (at, owned) = (format!("sent-{key}"), key.to_owned());
            source = Some(
                row().w_full().child(el().grow(1.)).child(
                    timeline_view::ghost(self.k, title, move |s: &mut Desktop, _| {
                        toggle(&mut s.workspace.reading.open, &owned)
                    })
                    .key(at),
                ),
            );
        }
        let words = text(sent)
            .font(TextStyle::new(14., 400.).lh(22.))
            .color(p.foreground)
            .selectable(true)
            .wrap_anywhere();
        row().w_full().child(el().grow(1.)).child(
            col()
                .role("note")
                .label("You")
                .max_w(WIDTH * 0.8)
                .min_w(0.)
                .shrink()
                .gap(4.)
                .px(16.)
                .py(10.)
                .radius(16.)
                .fill(p.tint_brand)
                .child(words)
                .children(more)
                .children(source),
        )
    }

    fn said(&self, entry: &Value, named: bool) -> El {
        let (whole, more) = self.whole(entry, ["output", "message"]);
        let words = whole.as_deref().unwrap_or(field(entry, "text"));
        let mut line = col().w_full().min_w(0.).gap(6.);
        if named {
            line = line.child(
                row()
                    .items_center()
                    .gap(8.)
                    .child(crate::marks::small(self.provider, self.k.dark))
                    .child(label(
                        log::capitalised(self.index.agent),
                        14.,
                        600.,
                        self.p.foreground,
                    )),
            );
        }
        line.child(prose::render(words, self.p, self.k))
            .children(more)
    }

    fn work(&self, key: &str, places: &[usize], items: &[Value]) -> El {
        let (s, p, k) = (self.s, self.p, self.k);
        let actions: Vec<_> = places
            .iter()
            .filter_map(|at| items.get(*at))
            .map(|item| Action::new(item, self.index.agent, &self.index.root))
            .collect();
        let line = |action| timeline_view::line(s, p, k, self.index.agent, &Line::Action(action));
        let warned = places
            .iter()
            .filter_map(|at| items.get(*at))
            .filter(|item| field(item, "status") == "warning" && passed(item))
            .count() as u64;
        if actions.len() == 1 && warned == 0 {
            return col()
                .w_full()
                .min_w(0.)
                .children(actions.into_iter().map(line));
        }
        let open = s.workspace.reading.open.contains(key);
        let title = log::work_line(&actions);
        let owned = key.to_owned();
        let head = row()
            .key(key.to_owned())
            .role("button")
            .label(if warned == 0 {
                title.clone()
            } else {
                format!("{title}, {}", log::plural(warned, "warning"))
            })
            .expanded(open)
            .focusable(true)
            .press_on_return()
            .focus_ring(2., -2., p.ring)
            .hover_fill(p.hover)
            .radius(k.radius.lg)
            .w_full()
            .min_w(0.)
            .items_center()
            .gap(10.)
            .px(12.)
            .py(6.)
            .on_press_tx(move |s: &mut Desktop, tx| {
                tx.keep_on_screen(owned.clone());
                toggle(&mut s.workspace.reading.open, &owned)
            })
            .child(icon("chevron-right", 14., p.muted).rotate(if open {
                std::f32::consts::FRAC_PI_2
            } else {
                0.
            }))
            .child(
                text(title)
                    .font(TextStyle::new(14., 400.).lh(20.))
                    .color(p.muted)
                    .truncate()
                    .min_w(0.)
                    .shrink(),
            )
            .children((warned > 0).then(|| {
                text(log::plural(warned, "warning"))
                    .font(TextStyle::new(12., 500.).lh(18.))
                    .color(p.warning.fg)
            }));
        let mut out = col().w_full().min_w(0.).child(head);
        if open {
            out = out.child(
                col().w_full().min_w(0.).pl(18.).child(
                    col()
                        .w_full()
                        .min_w(0.)
                        .pl(6.)
                        .border_sides([0., 0., 0., 1.], p.border)
                        .border_layout()
                        .children(actions.into_iter().map(line)),
                ),
            );
        }
        out
    }

    fn row(&self, doc: &Value, row: &Row) -> El {
        let turn = &array(&doc["groups"])[row.group];
        let entries = array(&turn["entries"]);
        let line = match &row.step {
            Step::Prompt => self.prompt(&row.key, &turn["prompt"]).pt(12.),
            Step::Entry { at, named } => match (&entries[*at], field(&entries[*at], "kind")) {
                (entry, "stop") => timeline_view::line(
                    self.s,
                    self.p,
                    self.k,
                    self.index.agent,
                    &Line::Stop(entry),
                ),
                (entry, "could_not_review") => timeline_view::line(
                    self.s,
                    self.p,
                    self.k,
                    self.index.agent,
                    &Line::Review(entry),
                ),
                (entry, _) => self.said(entry, *named),
            },
            Step::Work(places) => self.work(&row.key, places, array(&doc["items"])),
            Step::Omitted(n) => self.quiet(format!("Messages omitted from this view · {n}")),
        };
        // Wide windows keep the lines short enough to read.
        rune::row()
            .w_full()
            .justify_center()
            .child(col().w_full().max_w(WIDTH).min_w(0.).shrink().child(line))
    }
}

/// Whether the recorded conversation is what the page shows.
pub(super) fn shown(s: &Desktop) -> bool {
    s.filters.session.is_some()
        && !s.workspace.timeline
        && !s.workspace.live
        && !s.workspace.creating()
        && conversation::current(s).is_none()
}

pub(super) fn view(s: &Desktop, p: Palette, k: &Kit, id: &str, session: &Value, window: f32) -> El {
    let provider = field(session, "tool");
    let pane = col()
        .w_full()
        .min_h(0.)
        .grow(1.)
        .shrink()
        .px(24.)
        .pb(12.)
        .gap(8.);
    let Some(doc) = s
        .docs
        .get("timeline")
        .filter(|doc| timeline_items(doc, id).is_some())
    else {
        return pane
            .child(history_pages::missing(s, p, k, "Loading recorded history"))
            .child(
                timeline_view::ghost(k, "Goal & rules", |s, tx| {
                    s.workspace.open_timeline(None);
                    s.workspace.goal = true;
                    tx.focus_when_shown("checks-goal", true);
                })
                .key("recorded-timeline"),
            );
    };
    let (stamp, index) = indexed(s, id, doc);
    let scroller = format!("recorded-{id}");
    let list = if index.rows.is_empty() {
        label("No recorded conversation in this view.", 14., 400., p.muted).wrap()
    } else {
        let (keys, kit, provider) = (index.clone(), k.clone(), provider.to_owned());
        col()
            .key("conversation-rows")
            .w_full()
            .min_w(0.)
            .gap(12.)
            .growth(GrowthSpec::default())
            .virtual_rows(
                index.rows.len(),
                48.,
                move |_: &Desktop, i| keys.rows[i].key.clone().into(),
                move |s: &Desktop, i| {
                    let page = Page {
                        s,
                        p,
                        k: &kit,
                        provider: &provider,
                        index: &index,
                    };
                    // A row outlives its document for the frame that replaces it.
                    let doc = s.docs.get("timeline");
                    let doc = doc.filter(|doc| array(&doc["groups"]).len() > index.rows[i].group);
                    let row = &index.rows[i];
                    doc.map_or_else(el, |doc| find::marked(s, p, &row.key, page.row(doc, row)))
                },
            )
            .virtual_rows_version(&stamp)
            .on_visible_rows(find::visible)
    };
    let end = scroller.clone();
    let content = col()
        .key(format!("reading-{}", field(doc, "snapshot")))
        .w_full()
        .min_w(0.)
        .gap(16.)
        .on_mount(move |_: &mut Desktop, tx| tx.scroll_to_bottom_instant(end.clone()))
        .children(timeline_view::edge(s, doc, p, k))
        .child(list)
        .child(el().h(16.));
    let body = col()
        .key(scroller)
        .role("region")
        .label("Recorded conversation")
        .focusable(true)
        .w_full()
        .grow(1.)
        .shrink()
        .min_h(0.)
        // A recording gets no new rows below. Holding on to its end would undo
        // every jump that starts there.
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .scroll_anchor()
        .child(content);
    let closed = matches!(field(&session["goal"], "status"), "released" | "complete");
    let note = if closed {
        "Closed chat · Some activity may be missing."
    } else {
        "Read-only history · Some activity may be missing."
    };
    let mut foot = row()
        .w_full()
        .flex_wrap()
        .center()
        .gap(8.)
        .child(label(note, 12., 400., p.muted).wrap());
    if s.workspace.timeline_reads.newer {
        foot = foot.child(
            timeline_view::ghost(k, "Show new activity", |s, _| {
                timeline_filters::show_newer(s)
            })
            .key("reading-newer"),
        );
    }
    foot = foot.child(
        timeline_view::ghost(k, "What Catalyst checked", |s, _| {
            governance::show(s, governance::Tab::Timeline)
        })
        .key("recorded-timeline"),
    );
    pane.pt(8.)
        .child(find::bar(s, p, k, window))
        .child(body)
        .child(foot)
}

#[cfg(test)]
#[path = "reading_tests.rs"]
mod tests;
