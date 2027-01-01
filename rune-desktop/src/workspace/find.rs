//! Finding words in the open conversation, and moving between its prompts.
//! What is on screen is searched at once. The command-line tool searches the
//! whole chat, long messages included, and older pages are read until every
//! match has its row.
use super::reading::{Index, Row, Step};
use super::timeline_reads::{self as reads, Reply};
use super::*;
use std::{cell::RefCell, ops::Range, sync::Arc, time::Duration};

const MAX_QUERY_BYTES: usize = 256;
const DELAY: f64 = 0.25;
/// How far under the top edge a prompt lands. Less than the space between
/// two rows, so that the row before it is out of sight.
const TOP: f32 = 8.;

/// Where to go once the older pages it needs were read.
enum Seek {
    Start,
    /// The prompt before this row.
    Before(String),
}

#[derive(Default)]
pub(super) struct State {
    chat: String,
    edit: TextEdit,
    focused: bool,
    query: String,
    due: Option<f64>,
    /// The row of the match the reader is at.
    at: Option<String>,
    seek: Option<Seek>,
    /// The rows on screen.
    rows: Range<usize>,
    found: RefCell<Option<(String, Arc<Found>)>>,
}

#[derive(Debug, Default, PartialEq)]
pub(super) struct Found {
    rows: Vec<String>,
    /// Some matches are in pages that were not read yet.
    older: bool,
}

fn holds(text: &str, query: &str) -> bool {
    text.to_lowercase().contains(query)
}
fn turn(group: &Value) -> (&str, &str) {
    (field(group, "thread_id"), field(group, "turn_id"))
}

/// The rows that hold the words. `whole` is the tool's own search of the chat.
fn find(doc: &Value, rows: &[Row], query: &str, whole: Option<&Value>) -> Found {
    let query = query.to_lowercase();
    let (items, groups) = (array(&doc["items"]), array(&doc["groups"]));
    let matched: HashSet<_> = whole.map_or_else(HashSet::new, |whole| {
        let items = array(&whole["items"]).iter();
        items.map(|item| field(item, "activity_id")).collect()
    });
    let mut hits: Vec<bool> = rows
        .iter()
        .map(|row| {
            let group = &groups[row.group];
            match &row.step {
                Step::Prompt => holds(&prompt_text(&group["prompt"]).unwrap_or_default(), &query),
                Step::Entry { at, .. } => holds(field(&group["entries"][*at], "text"), &query),
                Step::Work(places) => places.iter().any(|at| {
                    let item = &items[*at];
                    matched.contains(field(item, "activity_id"))
                        || holds(field(item, "preview"), &query)
                }),
                Step::Omitted(_) => false,
            }
        })
        .collect();
    let mut older = false;
    if let Some(whole) = whole {
        let loaded: HashSet<_> = items.iter().map(|i| field(i, "activity_id")).collect();
        older = matched.iter().any(|id| !loaded.contains(id));
        for group in array(&whole["groups"]) {
            let mut own = (0..rows.len())
                .filter(|i| turn(&groups[rows[*i].group]) == turn(group))
                .peekable();
            let Some(&first) = own.peek() else {
                older |= !groups.iter().any(|each| turn(each) == turn(group));
                continue;
            };
            let own: Vec<_> = own.collect();
            if own.iter().any(|i| hits[*i]) {
                continue;
            }
            // The words are in a part of the turn the list had to cut.
            let cut = own.iter().find(|i| {
                let row = &rows[**i];
                let group = &groups[row.group];
                match &row.step {
                    Step::Prompt => group["prompt"]["truncated"] == true,
                    Step::Entry { at, .. } => group["entries"][*at]["truncated"] == true,
                    _ => false,
                }
            });
            hits[*cut.unwrap_or(&first)] = true;
        }
    }
    Found {
        rows: rows
            .iter()
            .zip(hits)
            .filter(|(_, hit)| *hit)
            .map(|(row, _)| row.key.clone())
            .collect(),
        older,
    }
}

/// The read that searches the whole chat. Its last word is not an argument:
/// the words to find go through standard input only.
fn request(s: &Desktop) -> Option<Vec<String>> {
    let query = &s.workspace.find.query;
    if query.is_empty() {
        return None;
    }
    let mut args = reads::args(s, &["--from-end", "--query-stdin"])?;
    args.extend(crate::runtime::LONG_PAGE.map(str::to_owned));
    args.push(query.clone());
    Some(args)
}

fn found(s: &Desktop, doc: &Value, stamp: &str, index: &Index) -> Arc<Found> {
    let state = &s.workspace.find;
    let args = request(s);
    let whole = args.as_ref().and_then(|args| match reads::reply(s, args) {
        Reply::Ready(doc) => Some(doc),
        _ => None,
    });
    let stamp = format!("{stamp}{}{}", whole.is_some(), state.query);
    let mut kept = state.found.borrow_mut();
    if let Some((_, found)) = kept.as_ref().filter(|kept| kept.0 == stamp) {
        return found.clone();
    }
    let found = Arc::new(if state.query.is_empty() {
        Found::default()
    } else {
        find(doc, &index.rows, &state.query, whole)
    });
    kept.insert((stamp, found)).1.clone()
}

/// Shows a row and says that it is the match the reader is at.
fn go(s: &mut Desktop, key: &str, tx: &mut Tx) {
    if key.starts_with("work:") {
        s.workspace.reading.open.insert(key.to_owned());
    }
    s.workspace.find.at = Some(key.to_owned());
    tx.scroll_key_to(key.to_owned(), 96.);
}
fn step(s: &mut Desktop, back: bool, tx: &mut Tx) {
    let Some((_, found)) = here(s) else { return };
    let n = found.rows.len();
    if n == 0 {
        return;
    }
    let at = s.workspace.find.at.as_ref();
    let at = at.and_then(|key| found.rows.iter().position(|row| row == key));
    let next = match (at, back) {
        (None, _) => n - 1,
        (Some(at), true) => (at + n - 1) % n,
        (Some(at), false) => (at + 1) % n,
    };
    go(s, &found.rows[next], tx)
}

/// The rows on screen and the matches among them.
fn here(s: &Desktop) -> Option<(Arc<Index>, Arc<Found>)> {
    let id = s.filters.session.as_deref()?;
    let doc = s.docs.get("timeline");
    let doc = doc.filter(|doc| timeline_items(doc, id).is_some())?;
    let (stamp, index) = reading::indexed(s, id, doc);
    let found = found(s, doc, &format!("{stamp:?}"), &index);
    Some((index, found))
}

fn prompt(s: &mut Desktop, back: bool, tx: &mut Tx) {
    let Some((index, _)) = here(s) else { return };
    let top = s.workspace.find.rows.start;
    let is = |i: &usize| index.rows[*i].step == Step::Prompt;
    let n = index.rows.len();
    let next = if back {
        (0..top.min(n)).rev().find(is)
    } else {
        (top + 1..n).find(is)
    };
    match next {
        Some(i) => tx.scroll_key_to(index.rows[i].key.clone(), TOP),
        None if back => {
            let from = index.rows.first().map(|row| row.key.clone());
            s.workspace.find.seek = from.map(Seek::Before);
            tx.wake_after(Duration::from_millis(1));
        }
        None => latest(s, tx),
    }
}
fn latest(s: &mut Desktop, tx: &mut Tx) {
    s.workspace.find.seek = None;
    if let Some(id) = &s.filters.session {
        tx.scroll_to_bottom_instant(format!("recorded-{id}"))
    }
}

pub(super) fn visible(s: &mut Desktop, rows: Range<usize>) -> bool {
    s.workspace.find.rows = rows;
    false
}

fn typed(s: &mut Desktop, tx: &mut Tx) {
    let find = &mut s.workspace.find;
    if find.edit.text.trim().is_empty() {
        (find.due, find.at) = (None, None);
        find.query.clear();
    } else {
        find.due = Some(tx.clock() + DELAY);
        tx.wake_after(Duration::from_secs_f64(DELAY));
    }
}

pub(super) fn poll(s: &mut Desktop, tx: &mut Tx) -> bool {
    if !reading::shown(s) {
        if !s.workspace.find.chat.is_empty() {
            s.workspace.find = State::default();
        }
        return false;
    }
    let chat = s.filters.session.clone().unwrap_or_default();
    if s.workspace.find.chat != chat {
        s.workspace.find = State {
            chat,
            rows: s.workspace.find.rows.clone(),
            ..Default::default()
        };
        return true;
    }
    let mut changed = false;
    if let Some(due) = s.workspace.find.due {
        let left = due - tx.clock();
        if left > 0. {
            tx.wake_after(Duration::from_secs_f64(left));
        } else {
            let find = &mut s.workspace.find;
            find.due = None;
            let query = find.edit.text.trim();
            if query.len() <= MAX_QUERY_BYTES && query != find.query {
                find.query = query.to_owned();
                find.at = None;
                changed = true;
            }
        }
    }
    if s.workspace.find.query.is_empty() && s.workspace.find.seek.is_none() {
        return changed;
    }
    let Some((index, found)) = here(s) else {
        return changed;
    };
    if let Some(args) = request(s)
        && matches!(reads::reply(s, &args), Reply::Idle)
    {
        reads::want(s, args, false, tx);
    }
    if s.workspace.find.at.is_none()
        && let Some(newest) = found.rows.last()
    {
        go(s, newest, tx);
        changed = true;
    }
    let (reading, failed) = history_pages::progress(s);
    let more = s.docs.get("timeline").and_then(history_pages::previous);
    let more = more.is_some() && !failed;
    let mut wanted = found.older && more;
    if let Some(seek) = s.workspace.find.seek.take() {
        let target = match &seek {
            Seek::Start => None,
            Seek::Before(key) => index.rows.iter().position(|row| &row.key == key),
        };
        let prompt = target.and_then(|at| {
            let mut above = index.rows[..at].iter().rev();
            above.find(|row| row.step == Step::Prompt)
        });
        if let Some(row) = prompt {
            tx.scroll_key_to(row.key.clone(), TOP);
        } else if more {
            s.workspace.find.seek = Some(seek);
            wanted = true;
        } else if !failed && let Some(id) = &s.filters.session {
            tx.scroll_to_y(format!("recorded-{id}"), 0.);
        }
        changed = true;
    }
    if wanted {
        if !reading && !s.loading {
            history_pages::load_older(s);
        }
        tx.wake_after(Duration::from_millis(40));
    }
    changed
}

/// Whether more matches may still turn up.
fn busy(s: &Desktop, found: &Found) -> bool {
    let args = request(s);
    let reply = args.as_ref().map(|args| reads::reply(s, args));
    matches!(reply, Some(Reply::Idle | Reply::Loading))
        || found.older && !history_pages::progress(s).1
}
#[cfg(test)]
pub(crate) fn find_words(s: &mut Desktop, words: &str, tx: &mut Tx) {
    s.workspace.find.edit = TextEdit::new(words);
    typed(s, tx);
    s.workspace.find.due = Some(tx.clock());
}
/// How many rows were found, and whether more may turn up.
#[cfg(test)]
pub(crate) fn finding(s: &Desktop) -> (usize, bool) {
    let found = here(s).map(|(_, found)| found).unwrap_or_default();
    (found.rows.len(), busy(s, &found))
}

/// Marks the words in what a row shows, and the row the reader is at.
pub(super) fn marked(s: &Desktop, p: Palette, key: &str, row: El) -> El {
    let find = &s.workspace.find;
    if find.query.is_empty() {
        return row;
    }
    let query = find.query.to_ascii_lowercase();
    let here = find.at.as_deref() == Some(key);
    let color = p.warning.fg.alpha(if here { 0.4 } else { 0.2 });
    row.highlight_texts(move |text| {
        // Only ASCII changes its case, so that every offset stays the same.
        let lower = text.to_ascii_lowercase();
        lower
            .match_indices(&query)
            .map(|(at, words)| rune::TextHighlight::new(at..at + words.len(), color))
            .collect::<Vec<_>>()
    })
}

fn small_button(
    k: &Kit,
    p: Palette,
    (name, key): (&str, &'static str),
    icon: El,
    enabled: bool,
    press: fn(&mut Desktop, &mut Tx),
) -> El {
    let button = row()
        .key(key)
        .role("button")
        .label(name.to_owned())
        .size(28., 28.)
        .center()
        .radius(k.radius.md)
        .child(icon);
    if !enabled {
        return button.opacity(0.4).disabled(true);
    }
    button
        .focusable(true)
        .press_on_return()
        .focus_ring(2., -2., p.ring)
        .hover_fill(p.hover)
        .on_press_tx(press)
}

/// The bar above the conversation.
pub(super) fn bar(s: &Desktop, p: Palette, k: &Kit, window: f32) -> El {
    let state = &s.workspace.find;
    let (_, found) = here(s).unzip();
    let found = found.unwrap_or_default();
    let up = || {
        crate::branding::lucide("chevron-left", 16., p.foreground)
            .rotate(std::f32::consts::FRAC_PI_2)
    };
    let down = || crate::branding::lucide("chevron-down", 16., p.foreground);
    let quiet = |words: String| {
        text(words)
            .font(TextStyle::new(12., 400.).lh(18.))
            .color(p.muted)
    };
    let mut bar = row()
        .key("reading-bar")
        .role("toolbar")
        .label("Move through this chat")
        .w_full()
        .items_center()
        .gap(4.)
        .child(
            timeline_view::ghost(k, "Start", |s, tx| {
                s.workspace.find.seek = Some(Seek::Start);
                tx.wake_after(Duration::from_millis(1));
            })
            .key("reading-start"),
        )
        .child(timeline_view::ghost(k, "Latest", latest).key("reading-latest"))
        .child(small_button(
            k,
            p,
            ("Previous prompt", "prompt-previous"),
            up(),
            true,
            |s, tx| prompt(s, true, tx),
        ))
        .child(small_button(
            k,
            p,
            ("Next prompt", "prompt-next"),
            down(),
            true,
            |s, tx| prompt(s, false, tx),
        ))
        .child(quiet("Prompts".into()));
    if state.seek.is_some() {
        bar = bar.child(
            quiet("Loading earlier activity…".into())
                .role("status")
                .pl(8.),
        );
    }
    bar = bar.child(el().grow(1.));
    if !state.query.is_empty() {
        let args = request(s);
        let reply = args.as_ref().map(|args| reads::reply(s, args));
        let busy = busy(s, &found);
        let at = state.at.as_ref();
        let at = at.and_then(|key| found.rows.iter().position(|row| row == key));
        let n = found.rows.len();
        let mut words = match (n, at) {
            (0, _) if busy => "Searching…".to_owned(),
            (0, _) => "No matches".to_owned(),
            (_, Some(at)) => format!("{} of {n}", at + 1),
            _ => format!("{n} found"),
        };
        if n > 0 && busy {
            words.push_str(" · Searching…");
        } else if matches!(reply, Some(Reply::Failed | Reply::Stale)) {
            words.push_str(" in the loaded part");
        }
        bar = bar
            .child(quiet(words).role("status").key("find-count"))
            .child(small_button(
                k,
                p,
                ("Previous match", "find-previous"),
                up(),
                n > 0,
                |s, tx| step(s, true, tx),
            ))
            .child(small_button(
                k,
                p,
                ("Next match", "find-next"),
                down(),
                n > 0,
                |s, tx| step(s, false, tx),
            ));
    }
    let search = crate::shell::Search {
        edit: &state.edit,
        label: "Find in this chat",
        focused: state.focused,
        window,
        on_edit: |s| &mut s.workspace.find.edit,
        on_change: typed,
        on_focus: |s, within| s.workspace.find.focused = within,
    }
    .build(k, p)
    .key("find-in-chat");
    bar.child(
        row()
            .on_key(|s: &mut Desktop, event: &KeyEvent, tx| {
                if event.key != Key::Enter || s.workspace.find.query.is_empty() {
                    return false;
                }
                step(s, !event.mods.shift, tx);
                true
            })
            .child(search),
    )
}

#[cfg(test)]
#[path = "find_tests.rs"]
mod tests;
