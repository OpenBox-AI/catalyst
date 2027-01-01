//! Draws the Timeline: turns in boxes, one line per action, and the opened
//! story of a row that needs a look. What a row says comes from timeline_log.
use super::timeline_log::{Action, Glyph, Index, Line, Mark, Node, Tone};
use super::timeline_reads::{self as reads, Reply};
use super::*;
use crate::branding::lucide as icon;
use crate::shell::{badge, empty, error_note};
use rune::{Color, GrowthSpec};
use rune_kit::StateColors;
use std::{cell::RefCell, sync::Arc};
use timeline_log::Counts;

const DIM: &str =
    "Only actions Catalyst recorded appear here. An empty list doesn’t mean the agent did nothing.";
pub(super) const OUTPUT_FINDING: &str =
    "Catalyst found this in the tool output, after the tool returned.";

#[derive(Default)]
pub(super) struct Rows {
    /// Turns the developer opened or closed. Others follow the default.
    turns: HashMap<String, bool>,
    stories: HashSet<String>,
    runs: HashSet<String>,
    evidence: Option<String>,
    cursors: Vec<String>,
    /// The activity the log was opened on and has scrolled to.
    reached: Option<String>,
    index: RefCell<Option<(Stamp, Counts, Arc<Index>)>>,
}

/// What an index was made of. A document keeps its rows while its snapshot and
/// its lists stay where they are.
#[derive(Clone, Debug, PartialEq, Hash)]
struct Stamp {
    lists: [(usize, usize); 2],
    snapshot: String,
    filters: String,
    agent: &'static str,
    root: String,
}

/// The rows of the open log and its counts, worked out again only when the
/// document or the filters changed.
fn indexed(s: &Desktop, id: &str, doc: &Value) -> (Stamp, Counts, Arc<Index>) {
    let filters = &s.workspace.timeline_filters;
    let (agent, root) = agent_and_root(s, id);
    let list = |key: &str| {
        let list = array(&doc[key]);
        (list.as_ptr() as usize, list.len())
    };
    let stamp = Stamp {
        lists: [list("items"), list("groups")],
        snapshot: field(doc, "snapshot").to_owned(),
        filters: filters.stamp(),
        agent,
        root: root.clone(),
    };
    let mut kept = filters.rows.index.borrow_mut();
    if let Some(kept) = kept.as_ref().filter(|kept| kept.0 == stamp) {
        return kept.clone();
    }
    let counts = timeline_log::counts(doc, agent, &root);
    let query = filters.query().trim().to_lowercase();
    let index = Arc::new(Index::new(doc, agent, root, filters.narrow(), query));
    kept.insert((stamp, counts, index)).clone()
}

pub(super) fn tone(p: Palette, tone: Tone) -> StateColors {
    match tone {
        Tone::Neutral => p.neutral,
        Tone::Brand => p.info,
        Tone::Good => p.success,
        Tone::Warning => p.warning,
        Tone::Danger => p.danger,
    }
}
fn faded(color: Color, share: f32) -> Color {
    color.alpha(color.a * share)
}
fn small(value: impl Into<String>, color: Color) -> El {
    text(value.into())
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(color)
}
fn body(value: impl Into<String>, weight: f32, color: Color) -> El {
    text(value.into())
        .font(TextStyle::new(14., weight).lh(20.))
        .color(color)
}
fn mono(value: impl Into<String>, color: Color) -> El {
    text(value.into())
        .font(TextStyle::new(12., 400.).mono().lh(18.))
        .color(color)
}
fn clock(s: &Desktop, stamp: &str) -> String {
    crate::history::time(s, stamp, false)
}
fn time(s: &Desktop, stamp: &str, p: Palette) -> El {
    mono(clock(s, stamp), p.muted).w(64.)
}
fn slot(child: El) -> El {
    row().w(16.).center().child(child)
}
fn chevron(open: bool, p: Palette) -> El {
    slot(icon("chevron-right", 14., p.muted).rotate(if open {
        std::f32::consts::FRAC_PI_2
    } else {
        0.
    }))
}
fn line_row(
    key: String,
    name: String,
    p: Palette,
    k: &Kit,
    press: impl Fn(&mut Desktop, &mut Tx) + 'static,
) -> El {
    row()
        .key(key)
        .role("button")
        .label(name)
        .focusable(true)
        .press_on_return()
        .on_press_tx(press)
        .focus_ring(2., -2., p.ring)
        .hover_fill(faded(p.sunken, 0.6))
        .radius(k.radius.lg)
        .items_center()
        .w_full()
        .min_w(0.)
        .gap(10.)
        .px(12.)
        .py(6.)
}
/// A row that needs a look carries its tone as an edge and a tint.
fn flagged(row: El, tone: Tone, p: Palette, k: &Kit) -> El {
    let (edge, fill) = match tone {
        Tone::Neutral => (p.border, faded(p.sunken, 0.4)),
        Tone::Good => (p.success.fg, Color::TRANSPARENT),
        _ => {
            let c = self::tone(p, tone);
            (c.fg, faded(c.bg, 0.5))
        }
    };
    row.fill(fill)
        .corners([0., k.radius.lg, k.radius.lg, 0.])
        .border_sides([0., 0., 0., 3.], edge)
        .border_layout()
}
fn link(
    key: String,
    title: &str,
    p: Palette,
    press: impl Fn(&mut Desktop, &mut Tx) + 'static,
) -> El {
    row()
        .key(key)
        .role("button")
        .label(title)
        .focusable(true)
        .press_on_return()
        .focus_ring(2., 0., p.ring)
        .radius(6.)
        .on_press_tx(press)
        .child(body(title, 500., p.primary))
}
fn verdict(action: &Action, p: Palette, k: &Kit) -> Option<El> {
    let status = action.status.as_ref()?;
    Some(
        badge(status.short, tone(p, status.tone), k)
            .help(status.label.clone())
            .label(format!("{}, {}", status.short, status.label)),
    )
}
fn glyph(verb: Glyph) -> &'static str {
    match verb {
        Glyph::Terminal => "square-terminal",
        Glyph::Book => "book-open",
        Glyph::Clip => "paperclip",
        Glyph::Scan => "scan-search",
        Glyph::External => "external-link",
        Glyph::Check => "check",
        Glyph::List => "list",
        Glyph::Gear => "settings",
    }
}
fn mark(mark: Mark, p: Palette) -> El {
    let fill = match mark {
        Mark::Safety => p.info.fg,
        Mark::Rules => p.success.fg,
        Mark::Organization => p.foreground,
        Mark::Approval | Mark::WarnOnly => p.warning.fg,
        Mark::Agent | Mark::Command => p.muted,
    };
    row()
        .size(18., 18.)
        .center()
        .radius(4.)
        .fill(fill)
        .a11y_hidden()
        .child(
            text(mark.letter())
                .font(TextStyle::new(12., 700.).lh(18.))
                .color(p.card),
        )
}

pub(super) fn agent_and_root(s: &Desktop, id: &str) -> (&'static str, String) {
    let entry = rows_for_toolbar(s).find(|r| reference(r) == id);
    let detail = s
        .docs
        .get("session_detail")
        .filter(|doc| reference(doc) == id);
    let find = |key: &str| {
        detail
            .and_then(|doc| doc[key].as_str())
            .or_else(|| entry.and_then(|row| row[key].as_str()))
            .unwrap_or_default()
    };
    let provider = find("tool");
    let agent = AGENTS
        .iter()
        .skip(1)
        .find(|pair| pair.0 == provider)
        .map_or("the agent", |pair| pair.1);
    (agent, find("project_root").to_owned())
}
pub(super) fn agent(s: &Desktop, id: &str) -> &'static str {
    agent_and_root(s, id).0
}
pub(super) fn counts(s: &Desktop, id: &str, doc: &Value) -> Counts {
    indexed(s, id, doc).1
}

/// The recorded activity behind a row, once it was read.
fn detail<'a>(s: &'a Desktop, id: &str) -> Reply<'a> {
    reads::args(s, &["--activity-id", id]).map_or(Reply::Idle, |args| reads::reply(s, &args))
}
fn want(s: &mut Desktop, id: &str, again: bool, tx: &mut Tx) {
    if let Some(args) = reads::args(s, &["--activity-id", id]) {
        reads::want(s, args, again, tx);
    }
}
/// The recorded details of every opened story, for the answers inside them.
pub(super) fn open_details(s: &Desktop) -> impl Iterator<Item = &Value> {
    s.workspace
        .timeline_filters
        .rows
        .stories
        .iter()
        .filter_map(|id| match detail(s, id) {
            Reply::Ready(doc) => Some(doc),
            _ => None,
        })
}

struct Page<'a> {
    s: &'a Desktop,
    p: Palette,
    k: &'a Kit,
    agent: &'static str,
}

impl Page<'_> {
    fn selected(&self, id: &str) -> bool {
        inspector::selected(self.s, id)
    }

    fn action(&self, action: &Action, nested: bool) -> El {
        let (s, p) = (self.s, self.p);
        let id = action.id().to_owned();
        let target = if action.target.is_empty() {
            action
                .notice
                .map(|notice| small(notice, p.muted).truncate().min_w(0.).shrink())
        } else {
            Some(
                mono(one_line(&action.target), p.muted)
                    .truncate()
                    .min_w(0.)
                    .shrink(),
            )
        };
        let words = action.words();
        let mut text = col().grow(1.).shrink().min_w(0.).child(
            row()
                .w_full()
                .min_w(0.)
                .gap(8.)
                .items_center()
                .child(body(words.clone(), 500., p.foreground))
                .children(target),
        );
        if action.key() == "not_checked" {
            let allowed = if action.allowed() {
                "Allowed by Catalyst. "
            } else {
                ""
            };
            text = text.child(
                small(
                    format!("{allowed}{}", execution(action.item).unwrap_or_default()),
                    p.muted,
                )
                .wrap(),
            );
        }
        let reason = field(action.item, "check_reason");
        if !reason.is_empty() {
            text = text.child(small(reason, p.muted).wrap_anywhere());
        }
        let name = format!("{} {words} {}", clock(s, action.at()), action.target);
        let mut line = line_row(format!("activity-{id}"), name, p, self.k, {
            let id = id.clone();
            move |s, _| inspector::open(s, &id)
        })
        .expanded(self.selected(&id))
        .child(time(s, action.at(), p))
        .child(slot(icon(glyph(action.verb().glyph()), 15., p.muted)))
        .child(text)
        .children(verdict(action, p, self.k));
        if nested {
            line = line.py(4.);
        }
        if self.selected(&id) {
            line = line.fill(p.tint_brand);
        }
        line
    }

    fn run(&self, actions: &[Action]) -> El {
        let (s, p) = (self.s, self.p);
        let key = actions[0].id().to_owned();
        // A row opened from the conversation must not stay folded.
        let sought = s.workspace.activity.as_deref();
        let open = s.workspace.timeline_filters.rows.runs.contains(&key)
            != actions.iter().any(|a| Some(a.id()) == sought);
        let title = timeline_log::fold_line(actions);
        let files = timeline_log::fold_targets(actions);
        let mut line = line_row(
            format!("run-{key}"),
            format!("{} {title}", clock(s, actions[0].at())),
            p,
            self.k,
            move |s, tx| {
                tx.keep_on_screen(format!("run-{key}"));
                toggle(&mut s.workspace.timeline_filters.rows.runs, &key)
            },
        )
        .expanded(open)
        .child(time(s, actions[0].at(), p))
        .child(chevron(open, p))
        .child(
            row()
                .grow(1.)
                .shrink()
                .min_w(0.)
                .gap(8.)
                .items_center()
                .child(
                    body(title, 500., p.foreground)
                        .truncate()
                        .min_w(0.)
                        .shrink(),
                )
                .children(
                    (!files.is_empty()).then(|| mono(files, p.muted).truncate().min_w(0.).shrink()),
                ),
        );
        let unsure = actions.iter().filter(|a| a.key() == "not_checked").count();
        if unsure > 0 {
            line = line.child(badge(
                format!("{unsure} with an inconclusive check"),
                p.neutral,
                self.k,
            ));
        }
        if actions.iter().all(|a| a.key() == "ok") {
            line = line.child(badge("Allowed", p.success, self.k));
        }
        let mut block = col().w_full().min_w(0.).child(line);
        if open {
            block = block.child(
                col().w_full().min_w(0.).pl(24.).child(
                    col()
                        .w_full()
                        .min_w(0.)
                        .pl(4.)
                        .border_sides([0., 0., 0., 1.], p.border)
                        .border_layout()
                        .children(actions.iter().map(|a| self.action(a, true))),
                ),
            );
        }
        block
    }

    fn problem(&self, action: &Action) -> El {
        let (s, p, k) = (self.s, self.p, self.k);
        let id = action.id().to_owned();
        let open = s.workspace.timeline_filters.rows.stories.contains(&id);
        let reply = detail(s, &id);
        let doc = match reply {
            Reply::Ready(doc) => Some(doc),
            _ => None,
        };
        let findings = array(&action.item["findings"]);
        let recorded = field(action.item, "check_reason");
        let reason = doc
            .and_then(|doc| inspector::captured(&doc["content"]["reason"]))
            .map(str::trim)
            .filter(|text| !text.is_empty())
            .or_else(|| doc.map(|doc| field(&doc["activity"], "check_reason")))
            .filter(|text| !text.is_empty())
            .unwrap_or(recorded)
            .to_owned();
        let triggers = findings
            .iter()
            .map(timeline_log::trigger)
            .collect::<Vec<_>>()
            .join(", ");
        let reason = if reason.is_empty() { triggers } else { reason };
        let in_output = findings.iter().find(|f| f["tool_output"] == true);
        let why = if let Some(finding) = in_output {
            format!(
                "Found in what the agent got back · {}",
                timeline_log::trigger(finding)
            )
        } else if reason.is_empty() && action.item["snapshot_partial"] == true {
            "Some of this call was not saved".into()
        } else {
            reason.clone()
        };
        let command = action.verb() == timeline_log::Verb::Command;
        let missing = doc
            .and_then(|doc| {
                timeline_log::command_notice(&doc["activity"], &doc["content"]["input"])
            })
            .or(action.notice)
            .unwrap_or(if command {
                "Open full detail to view the command."
            } else {
                "Original tool input unavailable."
            });
        let words = action.words();
        let mut top = row()
            .w_full()
            .min_w(0.)
            .gap(10.)
            .items_center()
            .child(time(s, action.at(), p))
            .child(chevron(open, p))
            .children(verdict(action, p, k));
        if let Some(decider) = &action.decider {
            top = top.child(
                row()
                    .gap(6.)
                    .items_center()
                    .child(mark(decider.mark, p))
                    .child(
                        text(decider.who.clone())
                            .font(TextStyle::new(12., 600.).lh(18.))
                            .color(p.foreground),
                    ),
            );
        }
        top = top.child(
            body(one_line(&why), 400., p.foreground)
                .truncate()
                .min_w(0.)
                .grow(1.)
                .shrink(),
        );
        let tried = if !action.target.is_empty() {
            mono(one_line(&action.target), p.muted)
        } else if command {
            small(missing, p.muted)
        } else {
            small("", p.muted)
        };
        let short = action.status.as_ref().map_or("", |s| s.short);
        let who = action.decider.as_ref().map_or("", |d| d.who.as_str());
        let name = format!(
            "{} {short} {who} {why} {words} {}",
            clock(s, action.at()),
            action.target
        );
        let line = line_row(format!("activity-{id}"), name, p, k, {
            let id = id.clone();
            move |s, tx| {
                want(s, &id, false, tx);
                tx.keep_on_screen(format!("activity-{id}"));
                toggle(&mut s.workspace.timeline_filters.rows.stories, &id)
            }
        })
        .hover_fill(Color::TRANSPARENT)
        .expanded(open)
        .child(
            col().w_full().min_w(0.).gap(2.).child(top).child(
                row()
                    .w_full()
                    .min_w(0.)
                    .pl(112.)
                    .gap(8.)
                    .items_center()
                    .child(
                        text(words)
                            .font(TextStyle::new(12., 500.).lh(18.))
                            .color(p.foreground),
                    )
                    .child(tried.truncate().min_w(0.).shrink()),
            ),
        );
        let kind = action.status.as_ref().map_or(Tone::Neutral, |s| s.tone);
        let mut block = flagged(col().w_full().min_w(0.).my(2.), kind, p, k)
            .key(format!("problem-{id}"))
            .on_visible({
                let id = id.clone();
                move |s: &mut Desktop, on, tx| {
                    if on {
                        want(s, &id, false, tx)
                    }
                }
            })
            .child(line);
        if self.selected(&id) {
            block = block.fill(p.tint_brand);
        }
        if open {
            block = block.child(self.story(action, reply, reason, in_output.is_some(), missing));
        }
        block
    }

    fn story(
        &self,
        action: &Action,
        reply: Reply,
        reason: String,
        in_output: bool,
        missing: &str,
    ) -> El {
        let (s, p, k) = (self.s, self.p, self.k);
        let id = action.id().to_owned();
        let hold = &action.item["hold_outcome"];
        let held = hold.is_object();
        let entry = |name: &str, value: El| {
            row()
                .w_full()
                .min_w(0.)
                .gap(12.)
                .items_start()
                .child(
                    text(name.to_uppercase())
                        .font(TextStyle::new(12., 600.).lh(18.).tracking(0.3))
                        .color(p.muted)
                        .w(112.)
                        .pt(2.),
                )
                .child(value.min_w(0.).grow(1.).shrink())
        };
        let plain = |value: String| body(value, 400., p.foreground).wrap_anywhere();
        let (loading, failed, doc) = match reply {
            Reply::Loading => (true, false, None),
            Reply::Failed | Reply::Stale => (false, true, None),
            Reply::Idle => (false, false, None),
            Reply::Ready(doc) => (false, false, Some(doc)),
        };
        let who = action
            .decider
            .as_ref()
            .map_or_else(|| "Catalyst.".into(), |d| d.sentence(self.agent));
        let said = if loading {
            "Reading…".into()
        } else if !reason.is_empty() {
            reason
        } else if failed {
            "The activity details could not be read.".into()
        } else {
            "No reason was recorded for this one.".into()
        };
        let mut story = col()
            .key(format!("story-{id}"))
            .w_full()
            .min_w(0.)
            .gap(8.)
            .padding(13.)
            .radius(k.radius.lg)
            .border(1., p.border)
            .fill(p.card)
            .child(entry(
                if held { "Held by" } else { "Decided by" },
                plain(who),
            ))
            .child(entry(if held { "Why held" } else { "Reason" }, plain(said)));
        if failed && s.reader.is_some() {
            let id = id.clone();
            story = story.child(row().child(link(
                format!("retry-{id}"),
                "Retry details",
                p,
                move |s, tx| want(s, &id, true, tx),
            )));
        }
        if in_output {
            story = story.child(entry("Timing", plain(OUTPUT_FINDING.into())));
        }
        let input = doc
            .and_then(|doc| {
                let content = &doc["content"];
                inspector::captured(&content["input"]).or_else(|| {
                    (action.item["kind"] != "tool")
                        .then(|| inspector::captured(&content["prompt"]))
                        .flatten()
                })
            })
            .or(action.input);
        story = story.child(entry(
            "What it tried",
            match input {
                Some(raw) => {
                    let command = action.verb() == timeline_log::Verb::Command;
                    let (main, other) = inspector::formatted(raw, command);
                    let block = |key: &str, value: String| {
                        col()
                            .key(format!("{key}-{id}"))
                            .w_full()
                            .max_h(160.)
                            .scroll(ScrollSpec {
                                stick_bottom: false,
                            })
                            .px(10.)
                            .py(8.)
                            .radius(8.)
                            .fill(p.sunken)
                            .child(mono(value, p.foreground).selectable(true).wrap_anywhere())
                    };
                    let mut tried = col().gap(4.).child(block("tried", main));
                    if let Some(other) = other {
                        tried = tried
                            .child(small("Other tool arguments", p.muted))
                            .child(block("tried-other", other));
                    }
                    tried
                }
                None => body(missing, 400., p.muted).wrap(),
            },
        ));
        if action.item["snapshot"].is_object() {
            story = story.child(entry("Undo it", self.undo(action.item)));
        }
        story = if held {
            let outcome = doc
                .map(|doc| &doc["activity"]["hold_outcome"])
                .filter(|outcome| outcome.is_object())
                .unwrap_or(hold);
            story.child(hold_details(outcome, loading, p, k))
        } else {
            let label = action.status.as_ref().map_or("", |s| s.label.as_str());
            story.child(entry(
                "What happened",
                plain(format!(
                    "{label}. {}",
                    execution(action.item).unwrap_or_default()
                )),
            ))
        };
        if let Some(doc) = doc
            && !array(&doc["occurrences"]).is_empty()
        {
            story = story.child(entry(
                "Was it wrong?",
                inspector::occurrences::list(s, doc, &format!("story-{id}"), p, k),
            ));
        }
        let mut links = row().gap(16.).pl(124.).flex_wrap();
        let change = action.decider.as_ref().map(|d| d.mark);
        if change == Some(Mark::Safety) {
            links = links.child(link(
                format!("safety-{id}"),
                "Change safety checks",
                p,
                |s, _| crate::history::open_safety(s),
            ));
        } else if change == Some(Mark::Rules) {
            links = links.child(link(
                format!("rules-{id}"),
                "View goal & rules",
                p,
                |s, _| s.workspace.goal = true,
            ));
        }
        links = links.child(link(
            format!("detail-{id}"),
            "Open full detail",
            p,
            move |s, _| inspector::open(s, &id),
        ));
        row()
            .w_full()
            .min_w(0.)
            .pl(112.)
            .pr(12.)
            .pb(10.)
            .child(story.child(links))
    }

    /// What was saved before the action ran, and the way to put it back. Each
    /// work tree the call saved is restored on its own.
    fn undo(&self, item: &Value) -> El {
        let (p, k) = (self.p, self.k);
        let more = array(&item["more_snapshots"]);
        let saved = || std::iter::once(&item["snapshot"]).chain(more);
        let files = saved().filter_map(|s| s["files"].as_u64()).sum();
        let total = more.len() + 1;
        let mut block = col().gap(8.).items_start();
        if item["snapshot_partial"] == true {
            block = block.child(
                body(
                    "Some of this call was not saved. Restoring puts back only what Catalyst did save.",
                    500.,
                    p.warning.fg,
                )
                .wrap(),
            );
        }
        block = block.child(
            body(
                format!(
                    "Catalyst saved a copy of {} before this ran. Restore puts them back, but skips any file that has changed since unless you choose to replace it.",
                    timeline_log::plural(files, "file")
                ),
                400.,
                p.foreground,
            )
            .wrap(),
        );
        let mut buttons = row().gap(12.).flex_wrap();
        for (i, snapshot) in (1..).zip(saved()) {
            let id = field(snapshot, "id").to_owned();
            let part = (total > 1).then_some((i, total));
            let title = if total > 1 {
                format!("Restore files… ({i} of {total})")
            } else {
                "Restore files…".into()
            };
            buttons = buttons.child(crate::theme::secondary_button(k, &title, |b| {
                b.disabled(!self.s.can_change())
                    .on_press(move |s: &mut Desktop| restore::open(s, &id, part))
            }));
        }
        block.child(buttons)
    }

    fn note(&self, entry: &Value) -> El {
        let (s, p, k) = (self.s, self.p, self.k);
        let stamp = timeline_log::at(entry);
        let id = field(entry, "activity_id").to_owned();
        let review = entry["kind"] == "could_not_review";
        let (title, extra, caption) = if review {
            (review_title(entry), String::new(), "Not reviewed")
        } else {
            let question = field(entry, "question").trim();
            let mut said = if question.is_empty() {
                format!("It asked {} to explain its changes.", self.agent)
            } else {
                format!("It asked: “{question}”")
            };
            if entry["reached"] != true {
                said.push_str(&format!(
                    " {} didn’t get the message.",
                    timeline_log::capitalised(self.agent)
                ));
            }
            ("Catalyst stopped the turn".into(), said, "Stopped")
        };
        let mut words = col()
            .grow(1.)
            .shrink()
            .min_w(0.)
            .child(body(title.clone(), 500., p.foreground).wrap());
        if !extra.is_empty() {
            words = words.child(small(extra, p.muted).mt(2.).max_lines(2).wrap());
        }
        let name = format!("{} {title}", clock(s, stamp));
        let line = if review {
            let id = id.clone();
            line_row(format!("activity-{id}"), name, p, k, move |s, _| {
                inspector::open(s, &id)
            })
            .expanded(self.selected(field(entry, "activity_id")))
        } else {
            row()
                .key(format!("activity-{id}"))
                .role("note")
                .label(name)
                .w_full()
                .min_w(0.)
                .gap(10.)
                .px(12.)
                .py(6.)
                .items_center()
        };
        let line = flagged(line, Tone::Warning, p, k)
            .child(time(s, stamp, p))
            .child(slot(icon("shield", 15., p.muted)))
            .child(words)
            .child(badge(caption, p.warning, k));
        if self.selected(&id) {
            line.fill(p.tint_brand)
        } else {
            line
        }
    }

    fn line(&self, line: &Line) -> El {
        match line {
            Line::Action(action) if action.attention() => self.problem(action),
            Line::Action(action) => self.action(action, false),
            Line::Run(actions) => self.run(actions),
            Line::Stop(entry) | Line::Review(entry) => self.note(entry),
        }
    }

    fn head(&self, node: &Node, group: &Value, key: &str, at: &str, open: bool) -> El {
        let (s, p, k) = (self.s, self.p, self.k);
        let (prompt, typed) = timeline_log::prompt(group);
        let shown = if typed {
            format!("You: {prompt}")
        } else {
            prompt.clone()
        };
        let meta = timeline_log::summary(group);
        let owned = key.to_owned();
        let mut line = line_row(
            format!("head-{key}"),
            format!("{} {shown} {meta}", clock(s, at)),
            p,
            k,
            move |s, tx| {
                tx.keep_on_screen(format!("head-{owned}"));
                s.workspace
                    .timeline_filters
                    .rows
                    .turns
                    .insert(owned.clone(), !open);
            },
        )
        .help(prompt)
        .expanded(open)
        .grow(1.)
        .shrink()
        .child(if at.is_empty() {
            el().w(64.)
        } else {
            time(s, at, p)
        })
        .child(chevron(open, p))
        .child(
            body(
                shown,
                if typed { 600. } else { 400. },
                if typed { p.foreground } else { p.muted },
            )
            .truncate()
            .min_w(0.)
            .shrink(),
        );
        if node.flagged() {
            line = line.child(
                el().size(6., 6.)
                    .radius(3.)
                    .fill(p.warning.fg)
                    .label("Something in this turn needs a look"),
            );
        }
        line = line.child(el().grow(1.)).child(small(meta, p.muted).pl(8.));
        let mut head = row().w_full().min_w(0.).gap(8.).items_center().child(line);
        let id = field(&group["prompt"], "activity_id").to_owned();
        if typed && group["prompt"]["truncated"] == true && !id.is_empty() {
            head = head.child(
                row()
                    .key(format!("activity-{id}"))
                    .role("button")
                    .label("Full prompt")
                    .focusable(true)
                    .press_on_return()
                    .focus_ring(2., 0., p.ring)
                    .radius(6.)
                    .px(8.)
                    .on_press(move |s: &mut Desktop| inspector::open(s, &id))
                    .child(
                        text("Full prompt")
                            .font(TextStyle::new(12., 500.).lh(18.))
                            .color(p.primary),
                    ),
            );
        }
        head
    }

    fn marker(&self, item: &Value) -> El {
        let (s, p, k) = (self.s, self.p, self.k);
        let (caption, file, extra) = timeline_log::marker_text(&item["marker"], self.agent);
        let stamp = timeline_log::at(item);
        let rule = || el().h(1.).grow(1.).min_w(0.).fill(p.border);
        let mut words = row()
            .flex_wrap()
            .justify_center()
            .items_center()
            .gaps(2., 8.)
            .min_w(0.)
            .shrink()
            .child(mono(clock(s, stamp), p.muted));
        let mut title = row().items_center().gap(3.).min_w(0.).child(
            text(caption)
                .font(TextStyle::new(12., 500.).lh(18.))
                .color(p.foreground),
        );
        if !file.is_empty() {
            title = title.child(
                text(file)
                    .font(TextStyle::new(12., 500.).mono().lh(18.))
                    .color(p.foreground)
                    .truncate()
                    .shrink(),
            );
        }
        words = words.child(title);
        if !extra.is_empty() {
            words = words.child(small(extra, p.muted).wrap());
        }
        if let Some(status) =
            timeline_log::status(item, self.agent).filter(|_| item["status"] != "ok")
        {
            words = words.child(badge(status.label, tone(p, status.tone), k));
        }
        row()
            .role("separator")
            .w_full()
            .min_w(0.)
            .items_center()
            .gap(12.)
            .px(12.)
            .py(10.)
            .child(rule())
            .child(words)
            .child(rule())
    }

    fn list(&self, stamp: &Stamp, index: Arc<Index>) -> El {
        let (p, k) = (self.p, self.k);
        let mut bar = row()
            .w_full()
            .flex_wrap()
            .items_center()
            .gaps(4., 16.)
            .px(4.);
        if !index.marks.is_empty() {
            let mut legend = row()
                .flex_wrap()
                .min_w(0.)
                .shrink()
                .items_center()
                .gaps(4., 12.)
                .child(
                    text("Who decided:")
                        .font(TextStyle::new(12., 600.).lh(18.))
                        .color(p.foreground),
                );
            for each in &index.marks {
                legend = legend.child(
                    row()
                        .gap(6.)
                        .items_center()
                        .child(mark(*each, p))
                        .child(small(each.legend(), p.muted)),
                );
            }
            bar = bar.child(legend);
        }
        if index.rows.iter().any(|row| row.head) {
            let mut buttons = row().gap(4.);
            // These take the bar's own ink, like the legend beside them.
            let mut quiet = k.clone();
            quiet.c.text_base = p.muted;
            for (title, open) in [("Expand all", true), ("Collapse all", false)] {
                let index = index.clone();
                buttons = buttons.child(
                    ghost(&quiet, title, move |s, _| {
                        let heads = index.rows.iter().filter(|row| row.head);
                        s.workspace.timeline_filters.rows.turns =
                            heads.map(|row| (row.key.clone(), open)).collect()
                    })
                    .key(if open {
                        "expand-turns"
                    } else {
                        "collapse-turns"
                    }),
                );
            }
            bar = bar.child(row().grow(1.).justify_end().child(buttons));
        }
        // Only the turns near the screen are built.
        let (keys, kit) = (index.clone(), k.clone());
        let log = col()
            .key("timeline-turns")
            .w_full()
            .min_w(0.)
            .gap(12.)
            .growth(GrowthSpec::default())
            .virtual_rows(
                index.rows.len(),
                52.,
                move |_: &Desktop, i| keys.rows[i].key.clone().into(),
                move |s: &Desktop, i| {
                    let page = Page {
                        s,
                        p,
                        k: &kit,
                        agent: index.agent,
                    };
                    let doc = s.docs.get("timeline");
                    let node = doc.and_then(|doc| index.node(doc, &index.rows[i]));
                    node.map_or_else(el, |node| page.node(&node, &index))
                },
            )
            .virtual_rows_version(stamp);
        col().w_full().min_w(0.).gap(8.).child(bar).child(log)
    }

    fn node(&self, node: &Node, index: &Index) -> El {
        let (s, p, k) = (self.s, self.p, self.k);
        let (key, head, at, lines) = match node {
            Node::Marker(item) => return self.marker(item),
            Node::Turn {
                key,
                head,
                at,
                lines,
            } => (key, head, at, lines),
        };
        let sought = s.workspace.activity.as_deref();
        let holds = sought.is_some()
            && lines.iter().any(|line| match line {
                Line::Action(a) => Some(a.id()) == sought,
                Line::Run(run) => run.iter().any(|a| Some(a.id()) == sought),
                _ => false,
            });
        let rows = &s.workspace.timeline_filters.rows;
        let narrowed = index.narrow != timeline_log::Narrow::None;
        let open = head.is_none()
            || rows.turns.get(key).copied().unwrap_or(
                narrowed || holds || index.newest.as_ref() == Some(key) || node.flagged(),
            );
        let mut card = col()
            .w_full()
            .min_w(0.)
            .padding(6.)
            .radius(k.radius.xl)
            .border(1., p.border)
            .border_layout()
            .fill(p.card)
            .shadow(1., 2., Color::BLACK.alpha(0.05));
        if holds && rows.reached.as_deref() != sought {
            card = card.on_mount(|s: &mut Desktop, tx| {
                let sought = s.workspace.activity.clone();
                if let Some(id) = &sought {
                    tx.scroll_into_view(format!("activity-{id}"));
                }
                s.workspace.timeline_filters.rows.reached = sought;
            });
        }
        if let Some(group) = head {
            card = card.child(self.head(node, group, key, at, open));
        }
        if open {
            let lines = col()
                .w_full()
                .min_w(0.)
                .children(lines.iter().map(|line| self.line(line)));
            card = card.child(if head.is_some() {
                col().w_full().min_w(0.).pl(32.).pt(4.).pb(4.).child(
                    lines
                        .pl(6.)
                        .border_sides([0., 0., 0., 1.], p.border)
                        .border_layout(),
                )
            } else {
                lines
            });
        }
        card
    }
}

/// One line of work as the log shows it, for the conversation beside it.
pub(super) fn line(s: &Desktop, p: Palette, k: &Kit, agent: &'static str, line: &Line) -> El {
    Page { s, p, k, agent }.line(line)
}

pub(super) fn review_title(entry: &Value) -> String {
    format!(
        "Catalyst couldn’t review {}",
        timeline_log::plural(
            entry["flagged"].as_u64().unwrap_or_default(),
            "flagged change"
        )
    )
}

fn one_line(value: &str) -> String {
    value.split_whitespace().collect::<Vec<_>>().join(" ")
}

pub(super) fn ghost(k: &Kit, title: &str, press: impl Fn(&mut Desktop, &mut Tx) + 'static) -> El {
    let caption = title.to_owned();
    let font = k.ty.ui_medium;
    Button::new(title)
        .variant(ButtonVariant::Ghost)
        .control_size(ControlSize::Small)
        .label_with(move |_, ink| text(caption).font(font).color(ink))
        .on_press_tx(press)
        .build(k)
        .press_on_return()
}

/// What came of a paused action: the decision, who made it, and the retry.
pub(super) fn hold_details(outcome: &Value, loading: bool, p: Palette, k: &Kit) -> El {
    let decision = &outcome["decision"];
    let developer = decision["actor"] == "developer";
    let mut items: Vec<(&str, String)> = Vec::new();
    if outcome["source"] == "catalyst" {
        items.push(("Initial decision", "Denied".into()));
    }
    items.push((
        "Decision",
        if outcome["final_decision"] == "allow" {
            if developer {
                "You allowed it once".into()
            } else {
                "One retry allowed by the coding agent".into()
            }
        } else if decision.is_object() {
            format!(
                "{} · {}",
                crate::history::outcome_label(decision, p),
                if developer {
                    "Developer"
                } else {
                    "Coding agent"
                }
            )
        } else {
            "No decision was recorded.".into()
        },
    ));
    if decision["protection_bypass"] == true {
        items.push((
            "Protection",
            "This allowed retry bypassed a Catalyst protection.".into(),
        ));
    }
    if decision.is_object() && !developer {
        let reason = field(decision, "reason").trim();
        items.push((
            "Decision reason",
            if !reason.is_empty() {
                reason.into()
            } else if loading {
                "Reading…".into()
            } else {
                "Decision reason unavailable.".into()
            },
        ));
    }
    items.push((
        "Retry",
        match field(outcome, "retry_execution") {
            "succeeded" => "The matching retry succeeded.",
            "failed" => "The matching retry failed.",
            "cancelled" => "The matching retry was cancelled.",
            "result_received" => "A result was received for the matching retry.",
            "prevented" => "The retry didn’t run.",
            _ => "The agent hasn’t tried again yet.",
        }
        .into(),
    ));
    let font = k.ty.ui;
    let width = items
        .iter()
        .map(|(name, _)| rune::text::measure(name, &[], font, None).0)
        .fold(0., f32::max)
        .ceil();
    col()
        .w_full()
        .gap(8.)
        .children(items.into_iter().map(|(name, value)| {
            row()
                .w_full()
                .gap(12.)
                .items_start()
                .child(body(name, 400., p.muted).w(width))
                .child(
                    body(value, 400., p.foreground)
                        .wrap_anywhere()
                        .min_w(0.)
                        .grow(1.)
                        .shrink(),
                )
        }))
}

fn skeleton(label: &str, lines: usize, p: Palette) -> El {
    col()
        .role("status")
        .label(label)
        .w_full()
        .gap(12.)
        .children((0..lines).map(|i| {
            let bar = el().h(16.).radius(8.).fill(p.control_hover);
            if lines > 1 && i + 1 == lines {
                row()
                    .w_full()
                    .child(bar.w(0.).grow(2.))
                    .child(el().w(0.).grow(1.))
            } else {
                bar.w_full()
            }
        }))
}

pub(super) fn edge(s: &Desktop, doc: &Value, p: Palette, k: &Kit) -> Option<El> {
    if let Some(cursor) = history_pages::previous(doc) {
        let (pending, failed) = history_pages::progress(s);
        return Some(if pending {
            skeleton("Loading earlier activity…", 2, p).no_scroll_anchor()
        } else if failed {
            row()
                .w_full()
                .no_scroll_anchor()
                .items_center()
                .gap(12.)
                .padding(17.)
                .radius(k.radius.xl)
                .border(1., p.warning.border)
                .fill(p.warning_surface)
                .child(
                    body("Couldn't load earlier activity.", 400., p.secondary_text)
                        .role("alert")
                        .wrap()
                        .grow(1.)
                        .shrink(),
                )
                .child(
                    crate::theme::secondary_button(k, "Retry", |b| {
                        b.on_press(history_pages::load_older)
                    })
                    .key("load-older-history")
                    .press_on_return(),
                )
        } else {
            // Coming near the top reads the page before it, so it is usually
            // there before the reader is. The watched area reaches below it.
            row()
                .w_full()
                .no_scroll_anchor()
                .justify_center()
                .child(
                    el().key(format!("older-{cursor}"))
                        .absolute(0., 0.)
                        .size(1., 400.)
                        .a11y_hidden()
                        .on_visible(|s: &mut Desktop, on, _| {
                            if on {
                                history_pages::load_older(s)
                            }
                        }),
                )
                .child(
                    ghost(k, "Load earlier activity", |s, _| {
                        history_pages::load_older(s)
                    })
                    .key("load-older-history"),
                )
        });
    }
    (!array(&doc["groups"]).is_empty()).then(|| {
        let rule = || el().h(1.).grow(1.).fill(p.border);
        row()
            .role("separator")
            .w_full()
            .items_center()
            .gap(12.)
            .child(rule())
            .child(small("Start of session", p.muted))
            .child(rule())
    })
}

fn pinned(s: &Desktop, id: &str, doc: &Value, p: Palette, k: &Kit) -> Option<El> {
    let (agent, root) = agent_and_root(s, id);
    let action = timeline_log::held(doc, agent, &root)?;
    let target = action.id().to_owned();
    Some(
        row()
            .key("timeline-held")
            .role("status")
            .w_full()
            .items_center()
            .gap(12.)
            .px(17.)
            .py(11.)
            .radius(k.radius.xl)
            .border(1., p.warning.border)
            .fill(p.warning.bg)
            .child(
                row()
                    .px(8.)
                    .py(2.)
                    .radius(11.)
                    .fill(faded(p.card, 0.6))
                    .child(
                        text("WAITING FOR YOU")
                            .font(TextStyle::new(12., 600.).lh(18.))
                            .color(p.warning.fg),
                    ),
            )
            .child(
                body(
                    format!(
                        "{} asked to {} {}, and Catalyst held it for your approval at {}.",
                        timeline_log::capitalised(agent),
                        action.request(),
                        one_line(&action.target),
                        crate::history::time(s, action.at(), true)
                    ),
                    400.,
                    p.foreground,
                )
                .wrap_anywhere()
                .min_w(0.)
                .grow(1.)
                .shrink(),
            )
            .child(
                Button::new("Review")
                    .variant(ButtonVariant::Contrast)
                    .control_size(ControlSize::Small)
                    .on_press(move |s: &mut Desktop| inspector::open(s, &target))
                    .build(k)
                    .key("timeline-review")
                    .press_on_return(),
            ),
    )
}

/// The page moved on since this was read. Only a fresh page helps.
fn stale(p: Palette, k: &Kit) -> El {
    col()
        .gap(8.)
        .items_start()
        .child(error_note("This may be out of date. Refresh to see the latest.", p, k).w_full())
        .child(
            crate::theme::secondary_button(k, "Refresh", |b| {
                b.on_press(timeline_filters::show_newer)
            })
            .key("refresh-timeline")
            .press_on_return(),
        )
}

/// The technical log lists what Catalyst recorded, one page at a time.
fn raw(s: &Desktop, p: Palette, k: &Kit) -> El {
    let rows = &s.workspace.timeline_filters.rows;
    let mut extra = vec!["--raw"];
    if let Some(cursor) = rows.cursors.last() {
        extra.extend(["--cursor", cursor.as_str()]);
    }
    let Some(args) = reads::args(s, &extra) else {
        return history_pages::missing(s, p, k, "Loading timeline…");
    };
    let page = rows.cursors.len();
    let request = args.clone();
    let pane = col()
        .key(format!("technical-log-{page}"))
        .w_full()
        .gap(16.)
        .on_mount(move |s: &mut Desktop, tx| reads::want(s, request.clone(), false, tx));
    let doc = match reads::reply(s, &args) {
        Reply::Ready(doc) => doc,
        Reply::Stale => return pane.child(stale(p, k)),
        Reply::Failed => {
            return pane
                .items_start()
                .child(
                    error_note("The timeline could not be read. Retry the request.", p, k).w_full(),
                )
                .child(
                    crate::theme::secondary_button(k, "Retry", |b| {
                        b.on_press_tx(move |s: &mut Desktop, tx| {
                            reads::want(s, args.clone(), true, tx)
                        })
                    })
                    .key("retry-technical-log")
                    .press_on_return(),
                );
        }
        _ => return pane.child(skeleton("Loading timeline…", 3, p)),
    };
    let coverage = &doc["coverage"];
    let mut span = "Recorded".to_owned();
    for (key, word) in [("retained_from", "from"), ("retained_until", "to")] {
        if let Some(stamp) = coverage[key].as_str() {
            span.push_str(&format!(" {word} {}", crate::history::time(s, stamp, true)));
        }
    }
    let mut notes = row()
        .w_full()
        .flex_wrap()
        .gaps(4., 16.)
        .items_center()
        .min_h(54.)
        .padding(17.)
        .radius(k.radius.xl)
        .border(1., p.border)
        .fill(p.sunken)
        .role("region")
        .label("Recorded")
        .child(small("Snapshot", p.muted))
        .child(small(
            format!("{span} · {}", field(coverage, "completeness")),
            p.muted,
        ));
    for gap in array(&coverage["gaps"]) {
        notes = notes.child(small(
            gap.as_str().unwrap_or_default().replace('_', " "),
            p.muted,
        ));
    }
    let mut pane = pane.child(notes);
    let records = array(&doc["rows"]);
    if records.is_empty() {
        pane = pane.child(empty("Nothing recorded here.", None, p));
    } else {
        let caption = |value: &str| {
            text(value.to_owned())
                .font(TextStyle::new(12., 500.).lh(18.))
                .color(p.muted)
        };
        let mut table = col()
            .role("table")
            .label("Technical log")
            .w_full()
            .radius(k.radius.xl)
            .clip_rounded(k.radius.xl)
            .border(1., p.border)
            .border_layout()
            .fill(p.card)
            .shadow(1., 2., Color::BLACK.alpha(0.05))
            .child(
                row()
                    .w_full()
                    .px(24.)
                    .py(12.)
                    .gap(48.)
                    .fill(p.sunken)
                    .child(caption("Stage").grow(1.))
                    .child(caption("Time").w(116.))
                    .child(el().w(146.)),
            );
        for (i, record) in records.iter().enumerate() {
            let id = field(record, "evidence_id").to_owned();
            let open = rows.evidence.as_deref() == Some(id.as_str());
            let provider = match field(&record["record"], "provider") {
                "" => "Provider unreported",
                provider => provider,
            };
            let stamp = crate::history::time(s, field(&record["record"], "ts"), true);
            table = table.child(el().w_full().h(1.).fill(p.border)).child(
                row()
                    .w_full()
                    .px(24.)
                    .py(12.)
                    .gap(48.)
                    .items_center()
                    .child(
                        col()
                            .grow(1.)
                            .min_w(0.)
                            .shrink()
                            .child(
                                body(field(&record["record"], "stage"), 400., p.foreground)
                                    .wrap_anywhere(),
                            )
                            .child(small(provider, p.muted)),
                    )
                    .child(small(stamp, p.muted).w(116.))
                    .child(
                        row().w(146.).justify_end().child(
                            crate::theme::secondary_button(
                                k,
                                &format!("Inspect evidence {}", i + 1),
                                |b| {
                                    let id = id.clone();
                                    b.on_press(move |s: &mut Desktop| {
                                        s.workspace.timeline_filters.rows.evidence =
                                            (!open).then(|| id.clone())
                                    })
                                },
                            )
                            .key(format!("evidence-{i}"))
                            .expanded(open)
                            .press_on_return(),
                        ),
                    ),
            );
            if open {
                table = table.child(
                    col()
                        .w_full()
                        .px(24.)
                        .py(12.)
                        .fill(faded(p.sunken, 0.5))
                        .child(evidence(s, &id, p, k)),
                );
            }
        }
        pane = pane.child(table);
    }
    let next = field(&doc["page"], "next_cursor").to_owned();
    pane.child(
        col()
            .w_full()
            .gap(16.)
            .child(el().w_full().h(1.).fill(p.border))
            .child(
                row()
                    .role("navigation")
                    .label("Timeline pages")
                    .w_full()
                    .justify_center()
                    .items_center()
                    .gap(12.)
                    .child(
                        crate::theme::secondary_button(k, "Previous page", |b| {
                            b.disabled(page == 0).on_press(|s: &mut Desktop| {
                                let rows = &mut s.workspace.timeline_filters.rows;
                                rows.evidence = None;
                                rows.cursors.pop();
                            })
                        })
                        .key("technical-previous"),
                    )
                    .child(small(
                        format!(
                            "Page {} · {} records",
                            page + 1,
                            doc["page"]["total"].as_u64().unwrap_or_default()
                        ),
                        p.muted,
                    ))
                    .child(
                        crate::theme::secondary_button(k, "Next page", |b| {
                            b.disabled(next.is_empty())
                                .on_press(move |s: &mut Desktop| {
                                    let rows = &mut s.workspace.timeline_filters.rows;
                                    rows.evidence = None;
                                    rows.cursors.push(next.clone());
                                })
                        })
                        .key("technical-next"),
                    ),
            ),
    )
}

fn evidence(s: &Desktop, id: &str, p: Palette, k: &Kit) -> El {
    let Some(bounded) = reads::args(s, &["--evidence-id", id]) else {
        return el();
    };
    let mut full = bounded.clone();
    full.push("--bodies".into());
    let (doc, whole) = match reads::reply(s, &full) {
        Reply::Ready(doc) => (Reply::Ready(doc), true),
        Reply::Loading => (Reply::Loading, true),
        _ => (reads::reply(s, &bounded), false),
    };
    let request = bounded.clone();
    let pane = col()
        .key(format!("evidence-record-{id}"))
        .w_full()
        .gap(8.)
        .items_start()
        .on_mount(move |s: &mut Desktop, tx| reads::want(s, request.clone(), false, tx));
    let Reply::Ready(doc) = doc else {
        return if matches!(doc, Reply::Stale) {
            pane.child(stale(p, k))
        } else if matches!(doc, Reply::Failed) {
            pane.child(
                error_note("The timeline could not be read. Retry the request.", p, k).w_full(),
            )
            .child(
                crate::theme::secondary_button(k, "Retry", |b| {
                    b.on_press_tx(move |s: &mut Desktop, tx| {
                        reads::want(s, bounded.clone(), true, tx)
                    })
                })
                .press_on_return(),
            )
        } else {
            pane.child(skeleton("Loading evidence…", 2, p))
        };
    };
    let shown = &doc["evidence"];
    let record = &shown["record"];
    let provider = match field(record, "provider") {
        "" => "Agent didn’t say",
        provider => provider,
    };
    let mut pane = pane
        .child(body(field(record, "stage"), 500., p.muted))
        .child(small(
            format!(
                "{provider} · {}",
                crate::history::time(s, field(record, "ts"), true)
            ),
            p.muted,
        ));
    if !field(record, "err").is_empty() {
        pane = pane.child(body(field(record, "err"), 400., p.foreground).wrap_anywhere());
    }
    let shortened = shown["representation"]["truncated"] == true;
    if shortened {
        pane = pane.child(small("Shortened to fit.", p.muted));
    }
    pane = pane.child(inspector::snippet(p, "evidence", &format!("{record:#}")));
    if shortened && !whole && s.reader.is_some() {
        pane = pane.child(
            crate::theme::secondary_button(k, "Show everything", |b| {
                b.on_press_tx(move |s: &mut Desktop, tx| reads::want(s, full.clone(), true, tx))
            })
            .press_on_return(),
        );
    }
    pane
}

pub(super) fn page(s: &Desktop, p: Palette, k: &Kit, id: &str, width: f32) -> El {
    let gutter = crate::shell::page_gutter(s, width);
    let filters = &s.workspace.timeline_filters;
    let doc = s
        .docs
        .get("timeline")
        .filter(|doc| timeline_items(doc, id).is_some());
    let inset = |child: El, top: f32| col().w_full().px(gutter).pt(top).child(child);
    let mut frame = col()
        .key("timeline-view")
        .w_full()
        .h_full()
        .min_h(0.)
        .grow(1.)
        .shrink();
    if s.workspace.timeline_reads.newer {
        frame = frame
            .child(
                row().w_full().justify_center().px(gutter).py(8.).child(
                    Button::new("Show new activity")
                        .variant(ButtonVariant::Contrast)
                        .control_size(ControlSize::Small)
                        .disabled(s.loading)
                        .on_press(timeline_filters::show_newer)
                        .build(k)
                        .key("timeline-newer")
                        .press_on_return(),
                ),
            )
            .child(el().w_full().h(1.).fill(p.border));
    }
    frame = frame.child(inset(timeline_filters::segments(s, id, p, k), 16.));
    if let Some(numbers) = timeline_filters::decisions(s, id, p, k) {
        frame = frame.child(inset(numbers, 12.));
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if let Some(chat) = s.docs.get("session_detail")
        && chat["session_ref"] == id
        && chat["archived"] != true
        && let Some(notice) = crate::history::handover::transfer(
            s,
            &chat["transfer_review"],
            Some(crate::theme::secondary_button(
                k,
                "Open Goal & rules",
                |b| b.on_press(|s: &mut Desktop| s.workspace.tour_tab(true)),
            )),
            p,
        )
    {
        frame = frame.child(inset(notice, 12.));
    }
    if let Some(banner) = doc
        .filter(|_| filters.conversation())
        .and_then(|doc| pinned(s, id, doc, p, k))
    {
        frame = frame.child(inset(banner, 12.));
    }
    let scroller = format!("timeline-{id}");
    let mut pane = col()
        .key(scroller.clone())
        .role("region")
        .label("Session activity timeline")
        .w_full()
        .grow(1.)
        .shrink()
        .min_h(256.)
        // The log opens on its newest turn and stays there while the pages
        // above it arrive. A row that opens holds its own place instead.
        .scroll(ScrollSpec {
            stick_bottom: s.workspace.activity.is_none() && !filters.technical(),
        })
        .scroll_anchor()
        .px(gutter)
        .pt(24.)
        .gap(16.);
    if filters.too_long() {
        pane = pane.child(
            body(
                "That search is too long. Try a shorter one.",
                400.,
                p.danger.fg,
            )
            .role("alert")
            .wrap(),
        );
    }
    if filters.technical() {
        return frame.child(pane.child(raw(s, p, k)).child(el().h(24.)));
    }
    let Some(doc) = doc else {
        return frame.child(pane.child(if s.loading {
            skeleton("Loading timeline…", 3, p)
        } else {
            history_pages::missing(s, p, k, "Loading timeline…")
        }));
    };
    let narrow = filters.narrow();
    let (stamp, _, index) = indexed(s, id, doc);
    let agent = index.agent;
    // The turn to open on, which need not be near the end that is drawn first.
    let sought = s.workspace.activity.as_deref();
    let sought = sought.map(|id| index.holding(doc, id).map(|row| row.key.clone()));
    let list = if index.rows.is_empty() {
        let extra = if narrow == timeline_log::Narrow::None {
            Some(body(DIM, 400., p.muted).wrap())
        } else {
            filters.clearable().then(|| {
                crate::theme::tinted_button(k, "Clear filters", Some(p.muted), |b| {
                    b.on_press(timeline_filters::clear)
                })
                .key("clear-timeline-search")
                .mt(8.)
                .press_on_return()
            })
        };
        let empty = empty(filters.empty_message(), extra, p);
        if narrow == timeline_log::Narrow::None {
            empty
        } else {
            empty.mt(24.)
        }
    } else {
        Page { s, p, k, agent }.list(&stamp, index)
    };
    // A fresh read opens on its newest turn. An older page above keeps the
    // reader where they were, because the key stays the same.
    let content = col()
        .key(format!(
            "log-{}-{}",
            field(doc, "snapshot"),
            filters.stamp()
        ))
        .w_full()
        .min_w(0.)
        .gap(24.)
        .on_mount(move |_: &mut Desktop, tx| match &sought {
            None => tx.scroll_to_bottom_instant(scroller.clone()),
            Some(Some(turn)) => tx.scroll_into_view(turn.clone()),
            Some(None) => {}
        })
        .children(edge(s, doc, p, k))
        .child(list);
    frame.child(
        pane.child(
            col()
                .key("timeline-content")
                .w_full()
                .min_w(0.)
                .child(content)
                .child(el().h(40.)),
        ),
    )
}
