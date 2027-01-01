//! A chat with an installed agent, as the window shows it. The chat store
//! owns what was sent and received; this keeps the page beside it in step and
//! passes each control back to it.
use super::{review::Review, *};
use crate::workspace::{actions, live, live::store};
use serde_json::json;
use std::time::Duration;
use store::{Act, Row};

/// How often the open chat is read: while the agent works, and otherwise.
const WORKING: f64 = 0.22;
const RESTING: f64 = 1.8;
/// How often Catalyst's own record of the open chat is read.
const RECORD: f64 = 3.;

/// A project file the agent named, opened to read.
pub(super) struct File {
    pub path: String,
    pub text: String,
    ticket: Arc<()>,
}

#[derive(Default)]
pub(in crate::workspace) struct Extra {
    /// The chat's record has actions that wait for the developer.
    waiting: Vec<String>,
    /// The page shows the chat's own record beside it.
    pub(super) linked: bool,
    /// The message was handed over and is cleared once the agent took it.
    sending: bool,
    next: f64,
    record: f64,
    looking: bool,
    looked: bool,
    turn: Option<String>,
    pub(super) file: Option<File>,
    pub(super) copied: Option<(String, bool)>,
    pub(super) review: Option<Review>,
    pub(super) plan: Option<(String, TextEdit)>,
}
impl Extra {
    pub(super) fn waiting(&self) -> bool {
        !self.waiting.is_empty()
    }
    /// The first look at Catalyst's record is still going.
    pub(super) fn reading(&self) -> bool {
        self.looking && !self.looked
    }
    /// Another page is shown. The chat itself goes on.
    pub(super) fn leave(&mut self) {
        self.linked = false;
        self.file = None;
        self.review = None;
    }
}

fn row(s: &Desktop) -> Option<&Row> {
    Some(&current(s)?.run.live()?.row)
}
/// The chat on screen, if it is live.
pub(crate) fn shown(s: &Desktop) -> bool {
    row(s).is_some()
}
/// What Catalyst recorded may be behind this chat, so nothing is decided on it.
pub(crate) fn stale(s: &Desktop) -> bool {
    row(s).is_some_and(|r| r.disconnected || r.refreshing_failed || r.uncertain_turn.is_some())
}
/// The page shows the chat's own record, like a chat opened from the list.
pub(in crate::workspace) fn linked(w: &State) -> bool {
    let c = &w.conversations;
    c.active
        .and_then(|i| c.chats.get(i))
        .is_some_and(|chat| chat.connected.linked)
}
/// The list's own row for a live chat, which stands for both.
pub(in crate::workspace) fn matches(run: &Row, record: &Value) -> bool {
    run.provider_session_id
        .as_deref()
        .is_some_and(|id| !id.is_empty() && record["session_id"] == id)
        && record["tool"] == run.provider.as_str()
        && record["project_root"] == run.folder.path.as_str()
        && run
            .session_ref
            .as_deref()
            .is_none_or(|id| record["session_ref"] == id)
        && !archived(record)
}
/// The open live chat that a row of the list stands for.
fn of_row(s: &Desktop, record: &Value) -> Option<usize> {
    s.workspace.conversations.chats.iter().position(|chat| {
        chat.run
            .live()
            .is_some_and(|l| !l.row.disconnected && matches(&l.row, record))
    })
}
/// A chat that already runs here opens as itself, not as its record.
pub(in crate::workspace) fn open_row(s: &mut Desktop, id: &str) -> bool {
    let found = rows_for_toolbar(s)
        .find(|r| reference(r) == id)
        .and_then(|r| of_row(s, r));
    if let Some(index) = found {
        receipts::leave(s);
        select(s, index);
    }
    found.is_some()
}
/// Until Catalyst has read a goal, the row takes the chat's first words.
pub(in crate::workspace) fn row_title<'a>(s: &'a Desktop, record: &Value) -> Option<&'a str> {
    if !field(&record["goal"], "text").trim().is_empty() {
        return None;
    }
    let index = of_row(s, record)?;
    Some(s.workspace.conversations.chats[index].title())
}

/// Hands one operation to the store and brings the page up to date.
fn act(s: &mut Desktop, op: impl FnOnce(&mut store::Store, &str) -> Vec<store::Outgoing>) -> bool {
    let Some(run) = row(s).map(|row| row.run.clone()) else {
        return false;
    };
    let requests = op(&mut s.workspace.live_chats.store, &run);
    live::post(s, requests);
    sync(s);
    true
}

/// The editor's message, with a picked command under the agent's own revision.
fn words(live: &Live, draft: &Draft) -> store::Draft {
    let mut words = live::draft_of(draft);
    if let Some(catalog) = &live.row.catalog {
        words.selection = draft.choice(&live.revision, &catalog.revision);
    }
    words
}

fn problem(live: &Live, words: &store::Draft) -> Option<&'static str> {
    store::command_problem(words, live.row.catalog.as_ref(), &live.row.provider)
}

/// None when the message would not go to an installed agent.
pub(super) fn can_send(s: &Desktop) -> Option<bool> {
    let Some(chat) = current(s) else {
        return live::available(s).then(|| live::start::ready(s));
    };
    let live = chat.run.live()?;
    let words = words(live, &s.workspace.draft);
    Some(
        !live.held()
            && live.row.pending.is_none()
            && !commands::open(s)
            && !words.is_empty()
            && !words.unresolved_reference()
            && problem(live, &words).is_none(),
    )
}
pub(super) fn send(s: &mut Desktop, tx: &mut Tx) -> bool {
    let Some(chat) = current(s) else {
        let live = live::available(s);
        if live {
            live::start::start(s);
        }
        return live;
    };
    let Some(live) = chat.run.live() else {
        return false;
    };
    let draft = words(live, &s.workspace.draft);
    let working = live.row.turn.is_some();
    if let Some(chat) = current_mut(s) {
        chat.connected.sending = true;
        chat.commands = Default::default();
    }
    act(s, |store, run| {
        store.edit(run, draft);
        if working {
            store.enqueue(run);
            Vec::new()
        } else {
            store.send(run)
        }
    });
    tx.focus_when_shown("new-chat-message", true);
    soon(s, tx);
    true
}
pub(super) fn stop(s: &mut Desktop) -> bool {
    act(s, |store, run| {
        let Some((generation, turn)) = store
            .row(run)
            .and_then(|r| Some((r.generation, r.turn.clone()?)))
        else {
            return Vec::new();
        };
        store.act(run, Act::Cancel { generation, turn })
    })
}
pub(super) fn decide(s: &mut Desktop, allow: bool) -> bool {
    act(s, |store, run| {
        let asked = store
            .row(run)
            .and_then(|r| Some((r.generation, r.turn.clone()?, r.pending.clone()?)));
        let Some((generation, turn, action_id)) = asked else {
            return Vec::new();
        };
        store.act(
            run,
            Act::Permission {
                generation,
                turn,
                action_id,
                allow,
            },
        )
    })
}
pub(super) fn reload(s: &mut Desktop) -> bool {
    act(s, |store, run| store.act(run, Act::Reload))
}
pub(super) fn close(s: &mut Desktop) -> bool {
    act(s, |store, run| store.act(run, Act::Close))
}
/// Whether the agent can be asked to end now.
pub(super) fn closable(chat: &Chat) -> bool {
    match chat.run.live() {
        Some(live) => {
            let r = &live.row;
            !r.busy
                && (r.turn.is_none()
                    || r.disconnected
                    || r.refreshing_failed
                    || r.uncertain_turn.is_some())
        }
        None => !chat.run.busy(),
    }
}
pub(super) fn queue(s: &mut Desktop, id: &str, change: store::QueueChange) {
    act(s, |store, run| {
        store.change_queued(run, id, change);
        Vec::new()
    });
}
/// True when a live chat's queue was paused or let go again.
pub(super) fn hold(s: &mut Desktop, pause: bool) -> bool {
    act(s, |store, run| {
        if pause {
            store.pause_queue(run);
            Vec::new()
        } else {
            store.resume_queue(run)
        }
    })
}
pub(super) fn approve(s: &mut Desktop, turn: &str, text: &str) {
    act(s, |store, run| store.execute_plan(run, turn, text));
}
pub(super) fn comment(s: &mut Desktop, revision: store::Revision) {
    act(s, |store, run| store.request_revision(run, revision));
}
fn reconnect(s: &mut Desktop) {
    act(s, |store, run| store.reconnect(run));
}
/// Another account may have signed in while the window was elsewhere.
pub(crate) fn focused(s: &mut Desktop) {
    let requests = s.workspace.live_chats.store.verify_accounts();
    live::post(s, requests);
    sync(s);
}

/// Reads a file of the chat's project through its host, which checks the path
/// again. False when the chat on screen has no host.
pub(in crate::workspace) fn read_file(
    s: &mut Desktop,
    path: &str,
    start: Option<u64>,
    end: Option<u64>,
    then: impl FnOnce(&mut Desktop, Option<String>) + Send + 'static,
) -> bool {
    let Some(row) = row(s) else {
        return false;
    };
    let mut request = json!({"action":"readContext","run":row.run,"generation":row.generation,
        "path":path});
    for (name, line) in [("start", start), ("end", end)] {
        if let Some(line) = line {
            request[name] = line.into();
        }
    }
    live::ask(s, request, None, move |s, reply| {
        if reply["kind"] == "unsupported" && reply["reason"] == "accountChanged" {
            live::forget(s)
        }
        let text = (reply["kind"] == "context").then(|| field(reply, "text").to_owned());
        then(s, text)
    });
    true
}
pub(super) fn preview_file(s: &mut Desktop, path: &str) {
    let ticket = Arc::new(());
    let mine = ticket.clone();
    let asked = read_file(s, path, None, None, move |s, text| {
        for chat in &mut s.workspace.conversations.chats {
            if let Some(file) = &mut chat.connected.file
                && Arc::ptr_eq(&file.ticket, &mine)
            {
                file.text = text.unwrap_or_else(|| "Couldn’t open this file.".into());
                return;
            }
        }
    });
    if let Some(chat) = current_mut(s).filter(|_| asked) {
        chat.connected.file = Some(File {
            path: path.to_owned(),
            text: "Reading…".into(),
            ticket,
        });
    }
}

/// Opens a chat that just started. Its message stays in the editor until the
/// agent took it.
pub(in crate::workspace) fn open(s: &mut Desktop, run: &str) {
    let Some(row) = s.workspace.live_chats.store.row(run).cloned() else {
        return;
    };
    let mut chat = adopt(row);
    chat.connected.sending = true;
    let written = s.workspace.draft.take_message();
    let place = std::mem::replace(&mut chat.editor, written);
    chat.editor.project = place.project.clone();
    chat.editor.agent = place.agent;
    s.workspace.draft.active = false;
    let index = s.workspace.conversations.chats.len();
    s.workspace.conversations.chats.push(chat);
    select(s, index);
}
fn adopt(row: Row) -> Chat {
    let agent = AGENTS.iter().find(|(id, _)| *id == row.provider);
    let mut editor = Draft::default();
    editor.project = Some(row.folder.path.clone());
    editor.agent = agent.map(|(id, _)| *id);
    let mut chat = Chat::new(Talk::Live(Box::new(Live::new(row))));
    chat.editor = editor;
    chat
}

fn remove(s: &mut Desktop, index: usize) {
    let c = &s.workspace.conversations;
    if c.active == Some(index) {
        let recorded = c.chats[index].connected.linked;
        leave(&mut s.workspace);
        s.workspace.draft.active = false;
        if recorded {
            back_to_list(s);
        }
    }
    let c = &mut s.workspace.conversations;
    c.chats.remove(index);
    for kept in [&mut c.active, &mut c.return_to] {
        *kept = kept
            .filter(|i| *i != index)
            .map(|i| if i > index { i - 1 } else { i });
    }
}

/// Brings every live chat's page up to date with the store.
pub(in crate::workspace) fn sync(s: &mut Desktop) {
    let gone = |s: &Desktop| {
        let store = &s.workspace.live_chats.store;
        s.workspace.conversations.chats.iter().position(|chat| {
            let live = chat.run.live();
            live.is_some_and(|l| store.row(&l.row.run).is_none())
        })
    };
    while let Some(index) = gone(s) {
        remove(s, index);
    }
    let rows = s.workspace.live_chats.store.rows().to_vec();
    // A plan approved on screen carries on in the chat it started.
    let planned = row(s).map(|row| row.run.clone());
    for row in rows.into_iter().rev() {
        let w = &mut s.workspace;
        let c = &mut w.conversations;
        let place = c
            .chats
            .iter()
            .position(|chat| chat.run.live().is_some_and(|l| l.row.run == row.run));
        let Some(index) = place else {
            c.chats.push(adopt(row));
            continue;
        };
        let active = c.active == Some(index);
        // The store keeps the words it could not hand over.
        let taken = !row.busy && row.draft.is_empty();
        let sent = c.chats[index].connected.sending && taken;
        if sent && active {
            w.draft.take_message();
        } else if sent {
            c.chats[index].editor.take_message();
        }
        let chat = &mut c.chats[index];
        chat.connected.sending &= row.busy;
        follow(chat, row);
        if sent {
            chat.commands = Default::default();
        }
    }
    let started = planned
        .and_then(|run| {
            let store = &s.workspace.live_chats.store;
            store.row(&run)?.executed_plan.clone()
        })
        .and_then(|plan| {
            let chats = &s.workspace.conversations.chats;
            let index = chats
                .iter()
                .position(|c| c.run.live().is_some_and(|l| l.row.run == plan.run))?;
            // Opened once: going back to the plan's own chat stays there.
            (!chats[index].connected.looked).then_some(index)
        });
    if let Some(index) = started {
        s.workspace.conversations.chats[index].connected.looked = true;
        select(s, index);
    }
    review::follow(s);
}

fn follow(chat: &mut Chat, row: Row) {
    chat.error.clone_from(&row.error);
    let Some(live) = chat.run.live_mut() else {
        return;
    };
    let more = row.messages.len() != live.row.messages.len();
    if row.gap != live.row.gap {
        // Earlier activity went missing, so positions no longer line up.
        chat.sent.clear();
        chat.skills.clear();
        chat.expanded.clear();
    }
    live.follow(row);
    for message in &live.row.messages {
        let Some(index) = live.index(&message.turn) else {
            continue;
        };
        if message.skill {
            chat.skills.insert(index);
        }
        if !message.attachments.is_empty() {
            chat.sent
                .entry(index)
                .or_insert_with(|| Draft::received(&message.attachments));
        }
    }
    if more {
        // A new message is read from its end, wherever the reader was.
        chat.scroll.follow();
    }
    chat.queue.follow(&live.row);
    if store::completed_plan(&live.row).map(|p| p.turn)
        != chat.connected.plan.as_ref().map(|p| p.0.clone())
    {
        chat.connected.plan =
            store::completed_plan(&live.row).map(|p| (p.turn, TextEdit::new(&p.text)));
    }
}

/// Looks again at the chat on screen soon.
fn soon(s: &mut Desktop, tx: &mut Tx) {
    if let Some(chat) = current_mut(s) {
        chat.connected.next = 0.;
    }
    tx.wake_after(Duration::ZERO);
}

/// Puts the chat's own record beside it, as for a chat opened from the list.
fn link(s: &mut Desktop) {
    let Some(id) = row(s).and_then(|row| row.session_ref.clone()) else {
        return;
    };
    let Some(chat) = current_mut(s) else { return };
    if chat.connected.linked {
        return;
    }
    chat.connected.linked = true;
    let (open, tab) = chat.toolbar.take();
    if open {
        s.workspace.checks_open = true;
        s.workspace.tab = tab;
    }
    s.filters.session = Some(id);
    s.docs.remove("timeline");
    s.docs.remove("session_cost");
    s.reload();
}
/// The chat was brought on screen: read it now, and show the record it has.
pub(super) fn selected(s: &mut Desktop) {
    if let Some(chat) = current_mut(s) {
        chat.connected.next = 0.;
        chat.connected.record = 0.;
    }
    link(s);
}
/// Reads the record of the chat on screen again.
fn look(s: &mut Desktop) {
    let Some(row) = row(s) else { return };
    let run = row.run.clone();
    let Some(id) = row.provider_session_id.clone() else {
        return;
    };
    let query = crate::data::request("session_detail", &["session", "show", "--session", &id]);
    if let Some(chat) = current_mut(s) {
        chat.connected.looking = true;
    }
    s.look(vec![query], move |s, docs| {
        let doc = docs.into_iter().next().flatten();
        recorded(s, &run, doc);
    });
}
fn recorded(s: &mut Desktop, run: &str, doc: Option<Value>) {
    let chats = &mut s.workspace.conversations.chats;
    let Some(chat) = chats
        .iter_mut()
        .find(|chat| chat.run.live().is_some_and(|l| l.row.run == run))
    else {
        return;
    };
    chat.connected.looking = false;
    chat.connected.looked = true;
    let Some(live) = chat.run.live() else { return };
    let doc = doc.filter(|doc| matches(&live.row, doc));
    let asked: Vec<String> = doc
        .iter()
        .flat_map(|doc| array(&doc["questions"]))
        .map(|q| field(q, "id").to_owned())
        .collect();
    let news = chat.connected.waiting != asked;
    chat.connected.waiting = asked;
    let shown = current(s).is_some_and(|c| c.run.live().is_some_and(|l| l.row.run == run));
    let Some(doc) = doc else {
        // What was read before is not evidence any more.
        if shown && linked(&s.workspace) {
            s.docs.remove("session_detail");
        }
        return;
    };
    let live = &mut s.workspace.live_chats.store;
    if let Some(row) = live.row(run).filter(|row| row.session_ref.is_none()) {
        let (generation, id) = (row.generation, field(&doc, "session_id").to_owned());
        live.bind(run, generation, &id, reference(&doc));
        sync(s);
    }
    if !shown {
        return;
    }
    let first = !linked(&s.workspace);
    s.docs.insert("session_detail", doc);
    link(s);
    if news && !first {
        // The count beside Decisions and the list follow what is waiting.
        s.page_again();
    }
}

/// Reads what is on screen: the chat from its host, and its own record.
pub(crate) fn poll(s: &mut Desktop, now: f64, tx: &mut Tx) -> bool {
    live::guard(s);
    let changed = live::receive(s, tx);
    if s.closed || !live::available(s) || s.nav.current() != crate::Section::Workspace {
        return changed;
    }
    if new_chat::showing(s) {
        new_chat::check(s);
    }
    let Some(chat) = current_mut(s) else {
        return changed;
    };
    let Some(live) = chat.run.live() else {
        return changed;
    };
    let row = &live.row;
    let known = row.provider_session_id.is_some();
    let read = !row.disconnected && !row.busy;
    let pace = if row.turn.is_some() || row.catalog.is_none() {
        WORKING
    } else {
        RESTING
    };
    let turned = known && chat.connected.turn != row.turn;
    if turned {
        chat.connected.turn.clone_from(&row.turn);
        chat.connected.record = 0.;
    }
    let extra = &mut chat.connected;
    // A quieter chat waits longer, a busier one no longer than its new pace.
    extra.next = extra.next.min(now + pace);
    let due = read && now >= extra.next;
    if due {
        extra.next = now + pace;
    }
    let evidence = known && !extra.looking && now >= extra.record;
    if evidence {
        extra.record = now + RECORD;
    }
    let mut wake = extra.next;
    if known {
        wake = wake.min(extra.record);
    }
    if read || known {
        tx.wake_after(Duration::from_secs_f64((wake - now).max(0.02)));
    }
    let linked = extra.linked;
    if due {
        act(s, |store, run| store.refresh(run));
    }
    if evidence {
        look(s);
    }
    if turned && linked {
        s.page_again();
    }
    changed
}

/// Beside the message: what keeps it from going, or what can be typed.
pub(super) fn note(s: &Desktop, live: &Live, p: Palette) -> El {
    let words = words(live, &s.workspace.draft);
    let error = problem(live, &words);
    let line = match (error, live.row.catalog.is_some()) {
        (Some(error), _) if !words.attachments.is_empty() => error,
        (Some(_), false) => {
            "Commands can’t be checked right now. Remove the command to send your message."
        }
        (Some(error), true) if !commands::open(s) => error,
        (None, false) => "Suggestions unavailable",
        _ if live.row.provider == "codex" => "$ skills",
        _ => "",
    };
    text(line)
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(p.muted)
        .key("turn-command-error")
        .role("status")
        .w(0.)
        .min_w(0.)
        .grow(1.)
        .wrap()
}

/// The line under the conversation: what the agent is doing.
pub(super) fn status(live: &Live, name: &str) -> String {
    let row = &live.row;
    if row.disconnected {
        "Agent disconnected. Earlier messages are still visible.".into()
    } else if row.cancelling {
        "Stopping…".into()
    } else if row.pending.is_some() {
        "Waiting for your decision".into()
    } else if row.turn.is_some() {
        format!("{name} is working…")
    } else if row.busy {
        "Connecting…".into()
    } else {
        String::new()
    }
}

/// Everything between the conversation and the messages that wait.
pub(super) fn above(s: &Desktop, chat: &Chat, live: &Live, p: Palette, k: &Kit) -> Vec<El> {
    let row = &live.row;
    let mut out = Vec::new();
    let line = |words: String| {
        text(words)
            .font(TextStyle::new(14., 400.).lh(20.))
            .color(p.foreground)
            .wrap()
            .mb(8.)
    };
    if row.refreshing_failed {
        out.push(line("Couldn’t refresh this chat. Trying again…".into()).role("status"));
    }
    if let Some(error) = &chat.error {
        out.push(line(error.clone()).role("alert").key("chat-error"));
    }
    if row.disconnected || row.refreshing_failed || row.uncertain_turn.is_some() {
        out.push(
            rune::row().mb(8.).child(
                crate::theme::secondary_button(k, "Check connection", |b| {
                    b.disabled(row.busy).on_press(reconnect)
                })
                .key("chat-reconnect")
                .press_on_return(),
            ),
        );
    }
    if chat.connected.waiting() {
        out.push(body::waiting_banner(p).mb(8.));
    }
    if row.mode != store::Mode::Execute {
        out.push(
            text(format!("{} · Some actions limited", row.mode.name()))
                .font(TextStyle::new(12., 400.).lh(18.))
                .color(p.muted),
        );
    }
    out.extend(plan::view(s, chat, row, p, k));
    out.push(
        rune::row().child(
            Button::new("Review changes")
                .icon(crate::branding::lucide_icon("file-text"))
                .variant(ButtonVariant::Outline)
                .control_size(ControlSize::Small)
                .on_press(review::open)
                .build(k)
                .key("review-changes")
                .fill(crate::theme::control_on_page(k, p))
                .press_on_return(),
        ),
    );
    out
}

/// The chat's paused actions, after its latest turn.
pub(super) fn decisions(s: &Desktop, chat: &Chat, p: Palette, k: &Kit) -> Vec<El> {
    if !chat.connected.linked {
        return Vec::new();
    }
    let Some(doc) = actions::detail(s) else {
        return Vec::new();
    };
    array(&doc["questions"])
        .iter()
        .filter(|q| q["session_ref"] == doc["session_ref"] && q["provider"] == doc["tool"])
        .map(|item| {
            let kind = crate::history::decision_kind(item);
            col()
                .role("region")
                .label("Decision needed")
                .key(format!("chat-decision-{}", field(item, "id")))
                .w_full()
                .padding(1.)
                .radius(12.)
                .border(1., p.ring)
                .fill(p.card)
                .child(
                    rune::row()
                        .w_full()
                        .pt(12.)
                        .px(16.)
                        .corners([11., 11., 0., 0.])
                        .fill(p.info.bg)
                        .child(
                            text(format!("{} is waiting for you", chat.name()))
                                .font(TextStyle::new(12., 600.).lh(18.))
                                .color(p.info.fg),
                        )
                        .child(
                            text(format!(" · {kind}"))
                                .font(TextStyle::new(12., 400.).lh(18.))
                                .color(p.muted),
                        ),
                )
                .child(crate::history::session_decision(s, doc, item, p, k))
        })
        .collect()
}

/// Dialogs that stand over the whole window.
pub(crate) fn dialogs(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    layers.extend(new_chat::dialog(s, p, k));
    let Some(chat) = current(s) else { return };
    if let Some(dialog) = review::dialog(s, chat, p, k, layers) {
        layers.push(dialog);
    }
    let Some(file) = &chat.connected.file else {
        return;
    };
    let close = |s: &mut Desktop| {
        if let Some(chat) = current_mut(s) {
            chat.connected.file = None
        }
    };
    layers.push(crate::shell::modal(
        "file-preview",
        file.path.clone(),
        512.,
        close,
        col()
            .w_full()
            .px(25.)
            .gap(16.)
            .min_h(0.)
            .shrink()
            .child(text("Project file preview").font(k.ty.ui).color(p.muted))
            .child(
                col()
                    .key("file-preview-text")
                    .w_full()
                    .max_h(420.)
                    .focusable(true)
                    .scroll(ScrollSpec {
                        stick_bottom: false,
                    })
                    .child(
                        text(file.text.clone())
                            .font(TextStyle::new(12., 400.).mono().lh(18.))
                            .color(p.foreground)
                            .wrap_anywhere()
                            .selectable(true),
                    ),
            ),
        rune::row().w_full().justify_end().padding(25.).child(
            crate::theme::dialog_button(k, "Close", |b| b.on_press(close))
                .key("file-preview-close")
                .press_on_return(),
        ),
        p,
    ));
}
