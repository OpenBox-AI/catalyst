//! The conversations open in this window: live chats with an installed agent,
//! and in the offline preview, chats replayed from a browser recording.
#[cfg(any(test, feature = "fixture-preview"))]
use super::turn::Run;
use super::turn::{Event, Message};
use super::*;
use new_chat::Draft;
use rune_argv::workspace::Kind;
use std::sync::Arc;
mod body;
pub(super) mod commands;
pub(crate) mod connected;
pub(super) use commands::{changed, key};
#[cfg(any(test, feature = "fixture-preview"))]
pub(crate) mod inbox;
mod plan;
mod queue;
mod response;
mod review;
mod rows;
#[cfg(any(test, feature = "fixture-preview"))]
mod rule_prompt;
mod scroll;
mod talk;
pub(super) use rows::LiveRows;
pub(super) use talk::{Live, Talk};
pub(crate) mod toolbar;

#[derive(Default)]
pub(super) struct Conversations {
    chats: Vec<Chat>,
    return_to: Option<usize>,
    #[cfg(any(test, feature = "fixture-preview"))]
    serial: u64,
    #[cfg(any(test, feature = "fixture-preview"))]
    answered: HashMap<String, Value>,
    active: Option<usize>,
    composer_width: f32,
    #[cfg(any(test, feature = "fixture-preview"))]
    next: Option<f64>,
    initial: Draft,
}
pub(super) struct Chat {
    run: Talk,
    scroll: scroll::Reading,
    editor: Draft,
    sent: HashMap<usize, Draft>,
    expanded: HashSet<usize>,
    skills: HashSet<usize>,
    commands: commands::State,
    toolbar: toolbar::State,
    #[cfg(any(test, feature = "fixture-preview"))]
    rule_prompt: rule_prompt::State,
    #[cfg(any(test, feature = "fixture-preview"))]
    rule_notice: Option<bool>,
    #[cfg(any(test, feature = "fixture-preview"))]
    question_serial: u64,
    connected: connected::Extra,
    queue: queue::State,
    error: Option<String>,
}
impl Chat {
    fn new(run: Talk) -> Self {
        Self {
            run,
            scroll: Default::default(),
            editor: Default::default(),
            sent: Default::default(),
            expanded: Default::default(),
            skills: Default::default(),
            commands: Default::default(),
            toolbar: Default::default(),
            #[cfg(any(test, feature = "fixture-preview"))]
            rule_prompt: Default::default(),
            #[cfg(any(test, feature = "fixture-preview"))]
            rule_notice: None,
            #[cfg(any(test, feature = "fixture-preview"))]
            question_serial: 0,
            connected: Default::default(),
            queue: Default::default(),
            error: None,
        }
    }
    fn name(&self) -> &'static str {
        AGENTS
            .iter()
            .find(|(id, _)| *id == self.run.provider())
            .unwrap()
            .1
    }
    fn folder(&self) -> &str {
        new_chat::last(self.run.path())
    }
    fn title(&self) -> &str {
        let words = self.run.messages().iter().find_map(|m| match m {
            Message::User(t) => t.trim().lines().next(),
            _ => None,
        });
        let file = || {
            let first = self.run.live()?.row.messages.first()?;
            Some(first.attachments.first()?.name.as_str())
        };
        words.or_else(file).unwrap_or("New chat")
    }
    fn status(&self) -> &'static str {
        if self.run.permission() || self.run.question().is_some() || self.connected.waiting() {
            "Waiting for you"
        } else if self.run.busy() {
            "Working"
        } else {
            "On track"
        }
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    fn submit(&mut self, draft: &mut Draft) -> Result<(), String> {
        let index = self.run.messages().len();
        let text = &draft.text.text;
        let command = commands::submission(&self.run, draft)?;
        let tape = self.run.tape().ok_or("This chat is not a recording.")?;
        if let Some((label, args)) = command {
            tape.invoke(text, label, &args)?;
            self.skills.insert(index);
        } else if draft.has_files() {
            tape.send_with_attachments(text, true)?;
        } else {
            tape.send(text)?;
        }
        let sent = draft.take_message();
        if sent.has_files() {
            self.sent.insert(index, sent);
        }
        self.commands = Default::default();
        self.error = None;
        Ok(())
    }
}
/// Brings the only chat on screen in a state given by a picture's scene.
#[cfg(test)]
pub(super) fn hold(s: &mut Desktop, review: &Value) {
    connected::sync(s);
    select(s, 0);
    if review.is_object() {
        review::hold(s, review)
    }
}
#[cfg(test)]
pub(super) fn write_comment(s: &mut Desktop, words: &str) {
    review::write(s, words)
}
/// A conversation that runs here is on screen.
pub(crate) fn open(s: &Desktop) -> bool {
    current(s).is_some()
}
pub(super) fn current(s: &Desktop) -> Option<&Chat> {
    let c = &s.workspace.conversations;
    c.chats.get(c.active?)
}
fn current_mut(s: &mut Desktop) -> Option<&mut Chat> {
    let c = &mut s.workspace.conversations;
    c.chats.get_mut(c.active?)
}
pub(super) fn title(s: &Desktop) -> Option<(String, String)> {
    let chat = current(s)?;
    Some((
        chat.title().into(),
        format!("{} · {} · {}", chat.folder(), chat.name(), chat.status()),
    ))
}
pub(crate) fn remember(s: &mut Desktop) {
    let c = &mut s.workspace.conversations;
    c.return_to = c.active;
}
pub(crate) fn restore(s: &mut Desktop) {
    if let Some(index) = s.workspace.conversations.return_to.take() {
        select(s, index);
    }
}
pub(super) fn leave(w: &mut State) {
    let c = &mut w.conversations;
    if let Some(index) = c.active.take() {
        w.draft.cancel_selection();
        c.chats[index].connected.leave();
        #[cfg(any(test, feature = "fixture-preview"))]
        {
            c.chats[index].rule_notice = None;
            c.chats[index].rule_prompt = Default::default();
        }
        c.chats[index].editor = std::mem::take(&mut w.draft);
        w.draft = std::mem::take(&mut c.initial);
    }
}
fn select(s: &mut Desktop, index: usize) {
    let w = &mut s.workspace;
    if index >= w.conversations.chats.len() {
        return;
    }
    leave(w);
    w.draft.cancel_selection();
    w.conversations.initial = std::mem::take(&mut w.draft);
    w.draft = std::mem::take(&mut w.conversations.chats[index].editor);
    w.draft.active = true;
    w.menu = None;
    w.live = false;
    w.timeline = false;
    w.checks_open = false;
    w.conversations.active = Some(index);
    s.filters.session = None;
    connected::selected(s);
}
fn close_chat(s: &mut Desktop, tx: &mut Tx) {
    if let Some(index) = s.workspace.conversations.active {
        if connected::close(s) {
            return;
        }
        new_chat::back_from_draft(s, tx);
        if s.workspace.conversations.active.is_none() {
            s.workspace.conversations.chats.remove(index);
        }
    }
}
#[cfg(any(test, feature = "fixture-preview"))]
fn start(s: &Desktop) -> Option<Run> {
    if s.reader.is_some()
        || s.preview.is_none()
        || s.in_setup
        || s.closed
        || s.nav.current() != crate::Section::Workspace
    {
        return None;
    }
    let d = &s.workspace.draft;
    let rows: Vec<_> = rows_for_toolbar(s).collect();
    if !matches!(
        new_chat::inspection(s, &rows),
        Some(new_chat::Inspection::Disclosure(_))
    ) {
        return None;
    }
    let mut run = Run::new(
        s.docs.get("turns")?,
        new_chat::recording_path(s)?,
        d.provider(),
    )?;
    run.path = d.project.clone()?;
    Some(run)
}
/// Why the recorded chat cannot read a linked file.
#[cfg(any(test, feature = "fixture-preview"))]
pub(super) fn context_failure(s: &Desktop) -> Option<&'static str> {
    let Talk::Tape(tape) = &current(s)?.run else {
        return None;
    };
    if s.workspace.draft.reference().is_none() || s.workspace.draft.preparing() {
        return None;
    }
    tape.context_failure()
}
pub(super) fn can_send(s: &Desktop) -> bool {
    if let Some(ready) = connected::can_send(s) {
        return ready;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    return can_replay(s);
    #[cfg(not(any(test, feature = "fixture-preview")))]
    false
}
#[cfg(any(test, feature = "fixture-preview"))]
fn can_replay(s: &Desktop) -> bool {
    let draft = &s.workspace.draft;
    if !draft.valid_message() || s.reader.is_some() || s.preview.is_none() {
        return false;
    }
    if let Some(chat) = current(s) {
        draft.reference().is_none()
            && !chat.run.permission()
            && !commands::open(s)
            && commands::submission(&chat.run, draft).is_ok()
    } else {
        !draft.text.text.trim().is_empty()
            && !new_chat::has_command(&draft.text.text, draft.provider())
            && start(s).is_some()
    }
}
pub(super) fn send(s: &mut Desktop, tx: &mut Tx) {
    if can_send(s) && !connected::send(s, tx) {
        #[cfg(any(test, feature = "fixture-preview"))]
        replay(s, tx);
    }
}
#[cfg(any(test, feature = "fixture-preview"))]
fn replay(s: &mut Desktop, tx: &mut Tx) {
    if let Some(index) = s.workspace.conversations.active {
        let chat = &mut s.workspace.conversations.chats[index];
        if chat.run.busy() {
            queue::enqueue(chat, &mut s.workspace.draft);
        } else if let Err(error) = chat.submit(&mut s.workspace.draft) {
            chat.error = Some(error);
        }
    } else if let Some(run) = start(s) {
        let mut chat = Chat::new(Talk::Tape(Box::new(run)));
        // Starting opens the editor. An unresolved reference must not create a turn.
        if s.workspace.draft.reference().is_some() {
            chat.editor = s.workspace.draft.take_message();
        } else if chat.submit(&mut s.workspace.draft).is_err() {
            return;
        }
        chat.editor.project = Some(chat.run.path().to_owned());
        chat.editor.agent = Some(s.workspace.draft.provider());
        s.workspace.draft.active = false;
        let index = s.workspace.conversations.chats.len();
        s.workspace.conversations.chats.push(chat);
        select(s, index);
    }
    tx.focus_when_shown("new-chat-message", true);
    tx.wake_after(std::time::Duration::ZERO);
}
pub(super) fn rule_waiting(s: &Desktop) -> bool {
    current(s).is_some_and(|chat| chat.run.question().is_some() || chat.connected.waiting())
}
#[cfg(any(test, feature = "fixture-preview"))]
pub(crate) fn decision_badge(s: &Desktop) -> Option<u64> {
    let extra = s
        .workspace
        .conversations
        .chats
        .iter()
        .filter(|c| c.run.question().is_some())
        .count() as u64;
    if let Some(base) = s
        .recorded(&["attention"])
        .and_then(|v| v["total_items"].as_u64())
    {
        Some(
            base.saturating_sub(s.workspace.conversations.answered.len() as u64)
                .saturating_add(extra),
        )
    } else {
        s.badge
    }
}

#[cfg(any(test, feature = "fixture-preview"))]
fn answer_rule(s: &mut Desktop, tx: &mut Tx, key: &std::sync::Arc<()>, allow: bool) {
    if s.reader.is_some()
        || s.preview.is_none()
        || s.in_setup
        || s.closed
        || s.nav.current() != crate::Section::Workspace
    {
        return;
    }
    if let Some(chat) = current_mut(s)
        && chat
            .run
            .tape()
            .is_some_and(|tape| tape.answer_rule(key, allow))
    {
        chat.rule_notice = Some(allow);
        chat.rule_prompt = Default::default();
        tx.wake_after(std::time::Duration::ZERO);
    }
}
fn decide(s: &mut Desktop, tx: &mut Tx, allow: bool) {
    if connected::decide(s, allow) {
        return;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if let Some(tape) = current_mut(s).and_then(|chat| chat.run.tape()) {
        tape.decide(allow);
    }
    tx.wake_after(std::time::Duration::ZERO);
}
fn stop(s: &mut Desktop, tx: &mut Tx) {
    if connected::stop(s) {
        return;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if let Some(chat) = current_mut(s) {
        if let Some(tape) = chat.run.tape() {
            tape.stop();
        }
        chat.queue.paused = true;
    }
    tx.wake_after(std::time::Duration::ZERO);
}
fn toggle_action(s: &mut Desktop, index: usize) {
    if let Some(chat) = current_mut(s)
        && !chat.expanded.remove(&index)
    {
        chat.expanded.insert(index);
    }
}
fn sent_files(chat: &Chat, index: usize, p: Palette) -> El {
    chat.sent
        .get(&index)
        .map_or_else(el, |draft| draft.sent_files(index, p))
}
pub(super) fn sent_mut(s: &mut Desktop, index: usize) -> Option<&mut Draft> {
    current_mut(s)?.sent.get_mut(&index)
}
#[cfg(any(test, feature = "fixture-preview"))]
pub(crate) fn poll(s: &mut Desktop, now: f64, tx: &mut Tx) -> bool {
    if s.preview.is_none() || s.reader.is_some() || s.in_setup {
        return false;
    }
    let c = &mut s.workspace.conversations;
    let due = now >= c.next.unwrap_or(0.);
    let mut changed = false;
    let mut running = false;
    let mut refresh = false;
    for chat in &mut c.chats {
        let Talk::Tape(tape) = &mut chat.run else {
            continue;
        };
        if tape.has_events() && due {
            tape.step();
            if chat.run.question().is_some() {
                c.serial += 1;
                chat.question_serial = c.serial;
                refresh = true;
            }
            if chat.run.permission() {
                chat.queue.paused = true;
            } else if !chat.run.busy() {
                queue::advance(chat);
            }
            changed = true;
        }
        running |= matches!(&chat.run, Talk::Tape(tape) if tape.has_events());
    }
    if running {
        let next = if due { now + 0.220 } else { c.next.unwrap() };
        c.next = Some(next);
        tx.wake_after(std::time::Duration::from_secs_f64(next - now));
    } else {
        c.next = None;
    }
    if refresh && s.nav.current() == crate::Section::Decisions {
        s.refresh();
    }
    changed
}
pub(super) fn busy(s: &Desktop) -> bool {
    current(s).is_some_and(|chat| match chat.run.live() {
        // An agent that is gone or already stopping cannot be stopped again.
        Some(live) => chat.run.busy() && !live.row.disconnected && !live.row.cancelling,
        None => chat.run.busy(),
    })
}
/// The agent can read its commands and skills again.
pub(super) fn can_reload(s: &Desktop) -> bool {
    current(s).is_some_and(|chat| chat.run.provider() == "codex" && !chat.run.busy())
}
/// The message box waits until the last step is settled.
pub(super) fn locked(s: &Desktop) -> bool {
    match current(s) {
        Some(chat) => chat.run.live().is_some_and(Live::held),
        None => live::start::busy(s),
    }
}
pub(super) fn command_note(s: &Desktop, p: Palette) -> El {
    let Some(chat) = current(s) else { return el() };
    if let Some(live) = chat.run.live() {
        return connected::note(s, live, p);
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if !commands::open(s)
        && let Err(reason) = commands::submission(&chat.run, &s.workspace.draft)
    {
        return label(reason, 12., 400., p.muted)
            .key("turn-command-error")
            .role("status")
            .w(0.)
            .min_w(0.)
            .grow(1.)
            .wrap();
    }
    label(
        if chat.run.provider() == "codex" {
            "$ skills"
        } else {
            ""
        },
        12.,
        400.,
        p.muted,
    )
    .min_w(0.)
    .grow(1.)
}
/// Reads the recording's commands again.
#[cfg(any(test, feature = "fixture-preview"))]
fn rewind(s: &mut Desktop) {
    let Some(chat) = current(s) else {
        return;
    };
    if chat.run.busy() || chat.run.provider() != "codex" {
        return;
    }
    let Some(recording) = s.docs.get("turns") else {
        return;
    };
    let Some(fresh) = Run::new(recording, chat.run.path(), "codex") else {
        return;
    };
    if let Some(chat) = current_mut(s)
        && let Some(tape) = chat.run.tape()
    {
        tape.reload(fresh);
        chat.queue.paused = true;
        chat.commands = Default::default();
    }
}
pub(super) fn reload_button(p: Palette) -> El {
    static REFRESH: rune::Icon =
        rune::Icon::svg("refresh-cw", include_str!("../../assets/refresh-cw.svg"));
    bar("turn-reload".into(), "Reload commands and skills", p, |s| {
        if !connected::reload(s) {
            #[cfg(any(test, feature = "fixture-preview"))]
            rewind(s);
        }
    })
    .help("Reload commands and skills")
    .size(32., 32.)
    .center()
    .child(rune::icon(&REFRESH, 16.).color(p.muted).a11y_hidden())
}
pub(super) fn controls(s: &Desktop, p: Palette, k: &Kit, enabled: bool) -> El {
    let Some(chat) = current(s) else { return el() };
    let mut buttons = row().items_center().gap(8.);
    if chat.run.busy() {
        if !chat.run.permission() {
            buttons = buttons.child(
                crate::theme::tinted_button(k, "Send after this", Some(p.muted), |b| {
                    b.disabled(!enabled).on_press_tx(send)
                })
                .key("turn-queue")
                .press_on_return(),
            );
        }
        buttons = buttons.child(
            row()
                .key("turn-stop")
                .role("button")
                .label("Stop")
                .focusable(true)
                .disabled(chat.run.live().is_some_and(Live::held))
                .press_on_return()
                .focus_ring(2., 0., p.ring)
                .on_press_tx(stop)
                .radius(8.)
                .size(32., 32.)
                .center()
                .fill(p.primary)
                .child(el().size(12., 12.).radius(3.).fill(p.primary_text)),
        );
    }
    buttons
}
pub(super) fn view(
    s: &Desktop,
    chat: &Chat,
    p: Palette,
    k: &Kit,
    composer: El,
    layers: &mut Vec<El>,
) -> El {
    commands::popup(s, p, k, layers);
    let composer = composer.on_layout(|s: &mut Desktop, bounds| {
        s.workspace.conversations.composer_width = (bounds[2] - 2.).max(0.)
    });
    let mut footer = col().w_full().max_w(768.).px(32.).pb(16.);
    if let Some(live) = chat.run.live() {
        footer = footer.children(connected::above(s, chat, live, p, k));
    } else if let Some(error) = &chat.error {
        footer = footer.child(
            label(error.clone(), 14., 400., p.danger.fg)
                .role("alert")
                .wrap(),
        );
    }
    if chat.run.question().is_some() {
        footer = footer.child(body::waiting_banner(p).mb(8.));
    }
    footer = footer.child(queue::view(chat, p, k)).child(composer).child(
        row().w_full().justify_center().child(
            text(if chat.run.live().is_some() {
                "Catalyst checks each action before it runs."
            } else {
                "Simulation · No files or accounts are changed"
            })
            .font(TextStyle::new(12., 400.).lh(18.))
            .color(p.muted)
            .mt(8.)
            .wrap(),
        ),
    );
    col()
        .w_full()
        .h_full()
        .min_h(0.)
        .items_center()
        .child(scroll::viewport(s, chat, p, k))
        .child(footer)
}
