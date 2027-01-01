use super::*;
use crate::workspace::live::store::{self, QueueChange, Row};

#[derive(Default)]
pub(super) struct State {
    pub(super) paused: bool,
    items: Vec<Item>,
    next_id: usize,
    last_sent: Option<usize>,
    /// A live chat says itself how its last queued message went.
    delivery: Option<String>,
}
struct Item {
    id: usize,
    draft: Draft,
    /// The live chat's own name for it.
    run: Option<String>,
    sending: bool,
    /// Files a live chat keeps itself.
    files: Vec<String>,
}
#[derive(Clone, Copy)]
enum Change {
    Up,
    Down,
    Remove,
}
impl State {
    /// Shows what a live chat has waiting. Words being edited keep their caret.
    pub(super) fn follow(&mut self, row: &Row) {
        self.paused = row.queue_paused;
        let mut old = std::mem::take(&mut self.items);
        for queued in &row.queue {
            let known = old
                .iter()
                .position(|i| i.run.as_ref() == Some(&queued.id))
                .map(|i| old.remove(i));
            let mut item = known.unwrap_or_else(|| {
                self.next_id += 1;
                Item {
                    id: self.next_id,
                    draft: Draft::default(),
                    run: Some(queued.id.clone()),
                    sending: false,
                    files: Vec::new(),
                }
            });
            if item.draft.text.text != queued.draft.text {
                item.draft.text = TextEdit::new(&queued.draft.text);
            }
            item.files = queued
                .draft
                .attachments
                .iter()
                .map(|a| a.name.clone())
                .collect();
            item.sending = row.queue_sending.as_ref() == Some(&queued.id);
            self.items.push(item);
        }
        let last = row.last_queued_turn.as_ref();
        let last = last.filter(|t| row.messages.last().is_some_and(|m| m.turn == **t));
        self.delivery = last.map(|turn| {
            let answered = |e: &store::Event| {
                e.turn == *turn && !matches!(e.kind, Kind::Error | Kind::Cancelled)
            };
            if row.uncertain_turn.as_ref() == Some(turn) {
                "Not sure it was sent".into()
            } else if row.events.iter().any(answered) {
                format!("Received by {}", crate::pages::provider(&row.provider))
            } else {
                "Sent".into()
            }
        });
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    fn push(&mut self, draft: &mut Draft) -> bool {
        if self.items.len() >= 8 {
            return false;
        }
        if self.items.is_empty() {
            self.paused = false;
        }
        self.items.push(Item {
            id: self.next_id,
            draft: draft.take_message(),
            run: None,
            sending: false,
            files: Vec::new(),
        });
        self.next_id += 1;
        true
    }
    fn edit(&mut self, id: usize) -> &mut Draft {
        &mut self
            .items
            .iter_mut()
            .find(|i| i.id == id)
            .expect("mounted queued message")
            .draft
    }
    fn change(&mut self, id: usize, change: Change) {
        let Some(index) = self.items.iter().position(|i| i.id == id) else {
            return;
        };
        match change {
            Change::Up if index > 0 => self.items.swap(index, index - 1),
            Change::Down if index + 1 < self.items.len() => self.items.swap(index, index + 1),
            Change::Remove => {
                self.items.remove(index);
                if self.items.is_empty() {
                    self.paused = false;
                }
            }
            _ => (),
        }
    }
}

#[cfg(any(test, feature = "fixture-preview"))]
fn validate(chat: &Chat, draft: &Draft) -> Result<(), String> {
    if !draft.ready_message() {
        return Err("Enter a message or attach a file.".into());
    }
    commands::submission(&chat.run, draft).map(|_| ())
}

#[cfg(any(test, feature = "fixture-preview"))]
pub(super) fn enqueue(chat: &mut Chat, draft: &mut Draft) {
    if !chat.run.busy() || chat.run.permission() {
        return;
    }
    if let Err(error) = validate(chat, draft) {
        chat.error = Some(error);
        chat.queue.paused = true;
    } else if !chat.queue.push(draft) {
        chat.error = Some(format!(
            "Too many messages waiting. Remove one, or wait for {} to finish.",
            chat.name()
        ));
        chat.queue.paused = true;
    } else {
        chat.error = None;
        chat.commands = Default::default();
    }
}

// Only a newly completed reply can release a follow-up automatically. Explicit
// resume may also send the first retained message after a stop or permission.
#[cfg(any(test, feature = "fixture-preview"))]
pub(super) fn advance(chat: &mut Chat) {
    if chat.queue.items.is_empty() || chat.queue.paused || chat.run.busy() {
        return;
    }
    if matches!(chat.run.messages().last(),Some(Message::Event(event)) if event.kind==Kind::Completed)
    {
        deliver(chat);
    } else {
        chat.queue.paused = true;
    }
}

#[cfg(any(test, feature = "fixture-preview"))]
fn deliver(chat: &mut Chat) {
    let index = chat.run.messages().len();
    let mut item = chat.queue.items.remove(0);
    if let Err(error) = validate(chat, &item.draft).and_then(|_| chat.submit(&mut item.draft)) {
        chat.queue.items.insert(0, item);
        chat.queue.paused = true;
        chat.error = Some(error);
    } else {
        chat.queue.last_sent = Some(index);
    }
}

fn pause(s: &mut Desktop) {
    if connected::hold(s, true) {
        return;
    }
    if let Some(chat) = current_mut(s) {
        chat.queue.paused = true;
    }
}

fn resume(s: &mut Desktop, tx: &mut Tx) {
    if current(s).is_some_and(|chat| chat.run.live().is_some()) {
        tx.focus_when_shown("new-chat-message", true);
        connected::hold(s, false);
    } else {
        #[cfg(any(test, feature = "fixture-preview"))]
        replay(s, tx);
    }
}
#[cfg(any(test, feature = "fixture-preview"))]
fn replay(s: &mut Desktop, tx: &mut Tx) {
    let Some(chat) = current_mut(s) else { return };
    let Some(item) = chat.queue.items.first() else {
        return;
    };
    if !chat.queue.paused || chat.run.permission() {
        return;
    }
    if let Err(error) = validate(chat, &item.draft) {
        chat.error = Some(error);
        return;
    }
    // Replacing Resume would otherwise move focus into the first queued
    // editor, immediately pausing the queue again.
    tx.focus_when_shown("new-chat-message", true);
    chat.queue.paused = false;
    chat.error = None;
    if !chat.run.busy() {
        deliver(chat);
        tx.wake_after(std::time::Duration::ZERO);
    }
}

fn delivery(chat: &Chat) -> Option<String> {
    if chat.run.live().is_some() {
        return chat.queue.delivery.clone();
    }
    let since = chat.run.messages().get(chat.queue.last_sent? + 1..)?;
    if since.iter().any(|m| matches!(m, Message::User(_))) {
        return None;
    }
    let received = since
        .iter()
        .any(|m| matches!(m, Message::Event(e) if !matches!(e.kind,Kind::Error|Kind::Cancelled)));
    Some(if received {
        format!("Received by {}", chat.name())
    } else {
        "Sent".into()
    })
}

fn message(item: &Item, index: usize, len: usize, locked: bool, p: Palette, k: &Kit) -> El {
    let n = index + 1;
    let id = item.id;
    let rename = item.run.clone();
    let area = rune_kit::TextArea::new(&item.draft.text)
        .label(format!("Queued message {n}"))
        .width(None)
        .auto_grow(1, 5)
        .max_height(112.)
        .on_focus_change(move |s: &mut Desktop, focused, _| {
            if focused {
                pause(s)
            }
        })
        .on_edit(move |s: &mut Desktop| {
            &mut current_mut(s).expect("mounted chat").queue.edit(id).text
        })
        .read_only(locked)
        .on_change(move |s: &mut Desktop, _| {
            if let Some(run) = &rename {
                let words = current_mut(s).map(|chat| chat.queue.edit(id).text.text.clone());
                if let Some(words) = words {
                    connected::queue(s, run, QueueChange::Text(words));
                }
            } else if let Some(chat) = current_mut(s) {
                chat.queue.paused = true;
                let edit = &mut chat.queue.edit(id).text;
                if edit.text.encode_utf16().count() > 65536 {
                    edit.undo();
                }
                commands::edited(chat.queue.edit(id));
            }
        })
        .build(k)
        .w_full()
        .min_h(32.)
        .key(format!("queue-message-{id}"));
    let mut editor = col().grow(1.).min_w(0.).shrink().child(area);
    for name in item.draft.file_names().iter().chain(&item.files) {
        let name = name.clone();
        editor = editor.child(label(name, 12., 400., p.muted).wrap_anywhere());
    }
    let mut line = row().w_full().gap(4.).py(8.).items_center().child(editor);
    if item.sending {
        line = line.child(label("Sending…", 12., 400., p.foreground).role("status"));
        return col()
            .key(format!("queue-item-{id}"))
            .w_full()
            .role("listitem")
            .child(el().w_full().h(1.).fill(p.border))
            .child(line);
    }
    for (action, key, name, icon, disabled) in [
        (
            Change::Up,
            "up",
            format!("Move message {n} up"),
            &glyphs::CHEVRON_UP,
            index == 0,
        ),
        (
            Change::Down,
            "down",
            format!("Move message {n} down"),
            &glyphs::CHEVRON_DOWN,
            n == len,
        ),
        (
            Change::Remove,
            "remove",
            format!("Remove message {n}"),
            &glyphs::CLOSE,
            false,
        ),
    ] {
        let disabled = disabled || locked;
        let run = item.run.clone();
        line = line.child(
            bar(format!("queue-{key}-{id}"), name, p, move |s| {
                if let Some(run) = &run {
                    let change = match action {
                        Change::Up => QueueChange::Up,
                        Change::Down => QueueChange::Down,
                        Change::Remove => QueueChange::Remove,
                    };
                    connected::queue(s, run, change);
                } else if let Some(chat) = current_mut(s) {
                    chat.queue.change(id, action);
                }
            })
            .size(32., 32.)
            .center()
            .disabled(disabled)
            .child(
                rune::icon(icon, 16.)
                    .color(if disabled { p.muted } else { p.foreground })
                    .a11y_hidden(),
            ),
        );
    }
    col()
        .key(format!("queue-item-{id}"))
        .w_full()
        .role("listitem")
        .child(el().w_full().h(1.).fill(p.border))
        .child(line)
}

pub(super) fn view(chat: &Chat, p: Palette, k: &Kit) -> El {
    let mut section = col().w_full().role("region").label("Follow-up messages");
    if let Some(status) = delivery(chat) {
        section = section.child(label(status, 12., 400., p.muted).role("status").py(4.));
    }
    let count = chat.queue.items.len();
    let live = chat.run.live();
    let held = live.is_some_and(Live::held);
    let locked = live.is_some_and(|l| l.row.busy);
    if count == 0 {
        return section;
    }
    let (status, button) = if chat.queue.paused {
        let title = if chat.run.busy() {
            "Resume queue"
        } else {
            "Send next and resume"
        };
        (
            "Paused".to_owned(),
            Button::new(title)
                .variant(ButtonVariant::Outline)
                .control_size(ControlSize::Small)
                .disabled(chat.run.permission() || held)
                .on_press_tx(resume)
                .build(k)
                .key("queue-resume"),
        )
    } else {
        (
            format!("Sends when {} finishes its current reply", chat.name()),
            Button::new("Pause queue")
                .variant(ButtonVariant::Ghost)
                .control_size(ControlSize::Small)
                .disabled(locked)
                .on_press(pause)
                .build(k)
                .key("queue-pause"),
        )
    };
    let header = row()
        .items_center()
        .gap(8.)
        .w_full()
        .child(
            rune::icon(&glyphs::CLOCK, 14.)
                .color(p.foreground)
                .a11y_hidden(),
        )
        .child(
            label(
                format!("{count} queued · {status}"),
                12.,
                400.,
                p.foreground,
            )
            .role("status")
            .grow(1.)
            .min_w(0.)
            .shrink()
            .wrap_anywhere(),
        )
        .child(button.press_on_return());
    let mut list = col()
        .w_full()
        .role("list")
        .key("queue-items")
        .max_h(176.)
        .scroll(ScrollSpec {
            stick_bottom: false,
        });
    for (index, item) in chat.queue.items.iter().enumerate() {
        list = list.child(message(item, index, count, locked, p, k));
    }
    section.child(
        col()
            .w_full()
            .radius(8.)
            .border(1., p.border)
            .fill(p.card)
            .px(12.)
            .py(8.)
            .child(header)
            .child(list),
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reordering_keeps_edits_on_the_same_item_and_removing_the_last_unpauses() {
        let mut queue = State::default();
        for value in ["one", "two"] {
            let mut draft = Draft::default();
            draft.text = TextEdit::new(value);
            assert!(queue.push(&mut draft));
            assert!(draft.text.text.is_empty());
        }
        let id = queue.items[1].id;
        queue.change(id, Change::Up);
        queue.change(id, Change::Up);
        assert_eq!(queue.items[0].draft.text.text, "two");
        queue.paused = true;
        queue.edit(id).text = TextEdit::new("edited");
        queue.change(id, Change::Down);
        queue.change(id, Change::Down);
        assert_eq!(queue.items[1].draft.text.text, "edited");
        queue.change(id, Change::Remove);
        assert!(queue.paused);
        queue.change(id, Change::Remove);
        assert_eq!(queue.items.len(), 1);
        queue.change(queue.items[0].id, Change::Remove);
        assert!(!queue.paused);
    }

    #[test]
    fn ninth_message_stays_in_the_composer() {
        let mut queue = State::default();
        let mut draft = Draft::default();
        for n in 1..=9 {
            draft.text = TextEdit::new(n.to_string());
            assert_eq!(queue.push(&mut draft), n <= 8);
        }
        assert_eq!(queue.items.len(), 8);
        assert_eq!(draft.text.text, "9");
    }

    #[test]
    #[ignore = "requires exported offline workspace turns"]
    fn only_completion_advances_the_queue_and_invalid_edits_stay_pending() {
        let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
        let mut s = crate::fixtures::open(&root).unwrap();
        s.go(crate::Section::Workspace);
        let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
        rt.frame(0.);
        let click = |rt: &mut rune::Runtime<Desktop>, key: &str| {
            rt.settle_all();
            rt.frame(0.);
            let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            rt.frame(1. / 60.);
            rt.settle_all();
            rt.frame(0.);
        };
        click(&mut rt, "new-chat");
        click(&mut rt, "new-chat-message");
        rt.ime(rune::Ime::Commit("Read the README".into()));
        rt.frame(0.);
        click(&mut rt, "draft-send");
        for prompt in ["Fix the README", "Check the change"] {
            click(&mut rt, "new-chat-message");
            rt.ime(rune::Ime::Commit(prompt.into()));
            rt.frame(0.);
            click(&mut rt, "turn-queue");
        }
        click(&mut rt, "queue-up-1");
        assert_eq!(current(&rt.state).unwrap().queue.items[0].id, 1);
        click(&mut rt, "queue-down-1");
        click(&mut rt, "queue-message-1");
        assert!(current(&rt.state).unwrap().queue.paused);
        rt.ime(rune::Ime::Commit("more".into()));
        rt.frame(0.);
        assert!(
            current(&rt.state).unwrap().queue.items[1]
                .draft
                .text
                .text
                .contains("more")
        );
        click(&mut rt, "queue-resume");
        let chat = current(&rt.state).unwrap();
        assert!(!chat.queue.paused);
        click(&mut rt, "queue-pause");
        assert!(current(&rt.state).unwrap().queue.paused);
        click(&mut rt, "queue-resume");
        let tick = |rt: &mut rune::Runtime<Desktop>, step: usize| {
            rt.update(|s, tx| {
                crate::poll(s, step as f64, tx);
            });
            rt.frame(0.);
        };
        for step in 1..=20 {
            tick(&mut rt, step);
        }
        let chat = current(&rt.state).unwrap();
        assert!(chat.run.permission());
        assert_eq!(chat.queue.items.len(), 1);
        assert!(chat.queue.paused);
        click(&mut rt, "turn-allow");
        for step in 21..=26 {
            tick(&mut rt, step);
        }
        assert!(!current(&rt.state).unwrap().run.busy());
        rt.update(|s, _| current_mut(s).unwrap().queue.items[0].draft.text = TextEdit::new(""));
        rt.frame(0.);
        click(&mut rt, "queue-resume");
        let chat = current(&rt.state).unwrap();
        assert!(chat.queue.paused && chat.error.is_some());
        assert_eq!(chat.queue.items.len(), 1);
        rt.update(|s, _| {
            current_mut(s).unwrap().queue.items[0].draft.text = TextEdit::new("Review")
        });
        rt.frame(0.);
        click(&mut rt, "queue-resume");
        let chat = current(&rt.state).unwrap();
        assert!(chat.queue.items.is_empty());
        assert!(matches!(chat.run.messages().last(),Some(Message::User(t)) if t=="Review"));
        assert_eq!(delivery(chat).as_deref(), Some("Sent"));
        tick(&mut rt, 27);
        assert_eq!(
            delivery(current(&rt.state).unwrap()).as_deref(),
            Some("Received by Claude Code")
        );
        click(&mut rt, "new-chat-message");
        rt.ime(rune::Ime::Commit("Keep this".into()));
        rt.frame(0.);
        click(&mut rt, "turn-queue");
        click(&mut rt, "turn-stop");
        tick(&mut rt, 28);
        assert!(current(&rt.state).unwrap().queue.paused);
        click(&mut rt, "queue-remove-2");
        assert!(current(&rt.state).unwrap().queue.items.is_empty());
    }
}
