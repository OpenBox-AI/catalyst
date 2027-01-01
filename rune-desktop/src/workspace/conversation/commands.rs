use super::*;

#[derive(Default)]
pub(super) struct State {
    active: usize,
    dismissed: Option<usize>,
}

struct Token {
    start: usize,
    end: usize,
    trigger: char,
    query: String,
}

// Rune stores byte offsets. Both the picker and submission use the same spans.
fn tokens(text: &str, provider: &str) -> Vec<Token> {
    let mut out = Vec::new();
    let mut fence = "";
    let space = |c: char| c == '\u{feff}' || (c.is_whitespace() && c != '\u{85}');
    let first = text.len() - text.trim_start_matches(space).len();
    let mut offset = 0;
    for line in text.split_inclusive(['\r', '\n', '\u{2028}', '\u{2029}']) {
        let base = offset;
        offset += line.len();
        let trimmed = line.trim_matches(space);
        let marker = match trimmed.as_bytes().first() {
            Some(c @ (b'~' | b'`')) => &trimmed[..trimmed.bytes().take_while(|b| b == c).count()],
            _ => "",
        };
        if !fence.is_empty() {
            if marker.starts_with(fence) && marker == trimmed {
                fence = "";
            }
            continue;
        }
        if marker.len() >= 3 {
            fence = marker;
            continue;
        }
        let mut start = base;
        for part in line.split_inclusive(space) {
            let pos = start;
            start += part.len();
            let word = part.trim_end_matches(space);
            let trigger = match word.as_bytes().first() {
                Some(b'/') if pos == first => '/',
                Some(b'$') if provider == "codex" => '$',
                _ => continue,
            };
            if !new_chat::has_command(word, provider) {
                continue;
            }
            let head = word.split([',', ';', '!', '?', ')']).next().unwrap();
            let end = pos + head.strip_suffix('.').unwrap_or(head).len();
            out.push(Token {
                start: pos,
                end,
                trigger,
                query: String::new(),
            });
        }
    }
    out
}

fn token(edit: &TextEdit, provider: &str) -> Option<Token> {
    if edit.is_composing() || edit.anchor != edit.focus {
        return None;
    }
    let mut t = tokens(&edit.text, provider)
        .into_iter()
        .find(|t| t.start < edit.focus && edit.focus <= t.end)?;
    t.query = edit.text.get(t.start + 1..edit.focus)?.to_lowercase();
    Some(t)
}

pub(in crate::workspace) struct Selection {
    entry: String,
    revision: std::sync::Arc<()>,
    start: usize,
    end: usize,
    previous: String,
}

impl Draft {
    /// The picked command, named by the catalog it still belongs to.
    pub(super) fn choice(
        &self,
        revision: &std::sync::Arc<()>,
        catalog: &str,
    ) -> Option<crate::workspace::live::store::Selection> {
        let choice = self.selection.as_ref()?;
        let same = std::sync::Arc::ptr_eq(&choice.revision, revision);
        Some(crate::workspace::live::store::Selection {
            entry: choice.entry.clone(),
            revision: if same { catalog.into() } else { String::new() },
            start: choice.start,
            end: choice.end,
        })
    }
}

pub(super) fn edited(draft: &mut Draft) {
    draft.reset_literal();
    let Some(choice) = &mut draft.selection else {
        return;
    };
    let text = &draft.text.text;
    if !text.starts_with(&choice.previous[..choice.end]) {
        let tail = &choice.previous[choice.start..];
        if !text.ends_with(tail) {
            draft.selection = None;
            return;
        }
        let len = choice.end - choice.start;
        choice.start = text.len() - tail.len();
        choice.end = choice.start + len;
    }
    choice.previous.clone_from(text);
}

#[cfg(any(test, feature = "fixture-preview"))]
pub(super) fn submission(
    run: &Talk,
    draft: &Draft,
) -> Result<Option<(&'static str, String)>, String> {
    const STALE: &str = "This choice changed or is unavailable. Select it again.";
    if draft.preparing() {
        return Err("Finish reviewing attachments before sending.".into());
    }
    let text = &draft.text.text;
    let commands = tokens(text, run.provider());
    if draft.has_files() && (draft.selection.is_some() || !commands.is_empty()) {
        return Err("Send attachments separately from commands and skills.".into());
    }
    if commands.len() > 1 {
        return Err("Choose only one command or skill per message.".into());
    }
    let Some(choice) = &draft.selection else {
        if commands.is_empty() {
            return Ok(None);
        }
        return Err("Select a command or skill from the suggestions before sending.".into());
    };
    let t = commands.first().ok_or(STALE)?;
    let label = &text[t.start + 1..t.end];
    let mut matches = run.entries().iter().filter(|e| {
        e["enabled"] == true && e["trigger"] == text[t.start..t.start + 1] && e["label"] == label
    });
    if (choice.start, choice.end) != (t.start, t.end)
        || draft
            .agent
            .is_some_and(|provider| provider != run.provider())
        || !std::sync::Arc::ptr_eq(&choice.revision, run.revision())
        || matches.next().is_none_or(|e| e["id"] != choice.entry)
        || matches.next().is_some()
    {
        return Err(STALE.into());
    }
    let suffix = &text[t.end..];
    let args = text[..t.start].to_owned() + suffix.strip_prefix(' ').unwrap_or(suffix);
    let name = match label {
        "compact" if run.provider() == "codex" && t.trigger == '/' && !args.trim().is_empty() => {
            return Err("/compact can’t take extra text. Remove it to continue.".into());
        }
        "compact" => "compact",
        "review" => "review",
        "explain" => "explain",
        _ => return Err(STALE.into()),
    };
    Ok(Some((name, args)))
}

impl Token {
    fn choose(&self, draft: &mut Draft, entry: String, revision: std::sync::Arc<()>, label: &str) {
        let name = format!("{}{label}", self.trigger);
        self.insert(&mut draft.text, &name);
        draft.selection = Some(Selection {
            entry,
            revision,
            start: self.start,
            end: self.start + name.len(),
            previous: draft.text.text.clone(),
        });
    }
    fn matches(&self, e: &Value) -> bool {
        field(e, "trigger").starts_with(self.trigger)
            && ["label", "description"]
                .iter()
                .any(|name| field(e, name).to_lowercase().contains(&self.query))
    }

    fn insert(&self, edit: &mut TextEdit, command: &str) {
        let at_end = self.end == edit.text.len();
        edit.set_selection(self.start, self.end);
        if at_end {
            edit.insert(&format!("{command} "));
        } else {
            edit.insert(command);
            if edit.text[edit.focus..].starts_with(' ') {
                edit.set_caret(edit.focus + 1);
            }
        }
    }
}

pub(in crate::workspace) fn changed(s: &mut Desktop) {
    edited(&mut s.workspace.draft);
    if let Some(chat) = current_mut(s) {
        chat.commands = State::default();
    }
}

fn visible(s: &Desktop) -> Option<(&Chat, Token)> {
    let chat = current(s)?;
    let edit = &s.workspace.draft.text;
    // Without a catalog there is nothing to choose from.
    let listed = chat.run.live().is_none_or(|l| l.row.catalog.is_some());
    if !listed || !edit.focused || chat.commands.dismissed == Some(edit.focus) {
        return None;
    }
    Some((chat, token(edit, chat.run.provider())?))
}

pub(super) fn open(s: &Desktop) -> bool {
    visible(s).is_some()
}

fn pick(s: &mut Desktop, index: usize, tx: &mut Tx) {
    let Some((chat, t)) = visible(s) else { return };
    let Some(e) = chat
        .run
        .entries()
        .get(index)
        .filter(|e| e["enabled"] == true && t.matches(e))
    else {
        return;
    };
    let entry = field(e, "id").to_owned();
    let label = field(e, "label").to_owned();
    let revision = chat.run.revision().clone();
    t.choose(&mut s.workspace.draft, entry, revision, &label);
    let caret = s.workspace.draft.text.focus;
    if let Some(chat) = current_mut(s) {
        chat.commands.dismissed = Some(caret);
    }
    tx.focus_when_shown("new-chat-message", true);
}

#[derive(Debug, PartialEq)]
enum Action {
    Pass,
    Consume,
    Dismiss,
    Move(usize),
    Pick(usize),
}

fn action(event: &KeyEvent, enabled: &[usize], active: usize) -> Action {
    if event.key == Key::Escape {
        return Action::Dismiss;
    }
    let mods = &event.mods;
    if mods.shift || mods.alt || mods.cmd || mods.ctrl {
        return Action::Pass;
    }
    if enabled.is_empty() {
        return if event.key == Key::Enter {
            Action::Consume
        } else {
            Action::Pass
        };
    }
    let pos = enabled.iter().position(|i| *i == active).unwrap_or(0);
    let n = enabled.len();
    match event.key {
        Key::Up => Action::Move(enabled[(pos + n - 1) % n]),
        Key::Down => Action::Move(enabled[(pos + 1) % n]),
        Key::Enter | Key::Tab => Action::Pick(enabled[pos]),
        _ => Action::Pass,
    }
}

pub(in crate::workspace) fn key(s: &mut Desktop, event: &KeyEvent, tx: &mut Tx) -> bool {
    let Some((chat, t)) = visible(s) else {
        return false;
    };
    let enabled: Vec<_> = chat
        .run
        .entries()
        .iter()
        .enumerate()
        .filter(|(_, e)| e["enabled"] == true && t.matches(e))
        .map(|(i, _)| i)
        .collect();
    let caret = s.workspace.draft.text.focus;
    match action(event, &enabled, chat.commands.active) {
        Action::Pass => return false,
        Action::Consume => (),
        Action::Dismiss => current_mut(s).unwrap().commands.dismissed = Some(caret),
        Action::Move(i) => {
            tx.scroll_into_view(option_key(&chat.run.entries()[i]));
            current_mut(s).unwrap().commands.active = i;
        }
        Action::Pick(i) => pick(s, i, tx),
    }
    true
}

fn option_key(entry: &Value) -> String {
    format!("chat-command-{}", field(entry, "label"))
}

pub(super) fn popup(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    let Some((chat, t)) = visible(s) else { return };
    let choices: Vec<_> = chat
        .run
        .entries()
        .iter()
        .enumerate()
        .filter(|(_, e)| t.matches(e))
        .collect();
    let mut enabled = choices
        .iter()
        .filter(|(_, e)| e["enabled"] == true)
        .map(|(i, _)| *i);
    let selected = enabled
        .clone()
        .find(|i| *i == chat.commands.active)
        .or_else(|| enabled.next());
    let mut panel = col()
        .key("chat-commands")
        .role("listbox")
        .label("Commands and skills")
        .preserve_focus_on_press(true)
        .w(s.workspace.conversations.composer_width)
        .max_h(192.)
        .padding(5.)
        .radius(8.)
        .fill(p.card)
        .border(1., p.border)
        .shadow(3., 12., rune::Color::BLACK.alpha(0.12))
        .scroll(ScrollSpec {
            stick_bottom: false,
        });
    if choices.is_empty() {
        panel =
            panel.child(label("No matching commands or skills", 14., 400., p.muted).padding(8.));
    }
    for (pos, (i, e)) in choices.iter().copied().enumerate() {
        let name = format!("{}{}", t.trigger, field(e, "label"));
        let available = e["enabled"] == true;
        let source = if !available {
            "Unavailable"
        } else {
            match field(e, "source").to_lowercase().as_str() {
                "project" | "repo" => "Project",
                "personal" | "user" => "Personal",
                _ => "",
            }
        };
        let description = field(e, "description");
        let mut item = col()
            .key(option_key(e))
            .role("option")
            .label(&name)
            .description(description)
            .position_in_set(pos + 1, choices.len())
            .focus_selected(selected == Some(i))
            .disabled(!available)
            .preserve_focus_on_press(true)
            .w_full()
            .px(12.)
            .py(8.)
            .radius(6.)
            .child(
                row()
                    .w_full()
                    .items_center()
                    .gap(8.)
                    .child(
                        text(name)
                            .font(TextStyle::new(14., 500.).lh(20.))
                            .color(if available { p.foreground } else { p.muted }),
                    )
                    .child(
                        label(field(e, "hint"), 12., 400., p.muted)
                            .grow(1.)
                            .shrink()
                            .truncate(),
                    )
                    .child(label(
                        source,
                        12.,
                        400.,
                        if selected == Some(i) {
                            p.foreground
                        } else {
                            p.muted
                        },
                    )),
            );
        if !description.is_empty() {
            item = item.child(
                text(description.to_owned())
                    .font(TextStyle::new(12., 400.).lh(18.))
                    .color(p.muted)
                    .w_full()
                    .wrap(),
            );
        }
        if selected == Some(i) {
            item = item.fill(p.control_hover);
        }
        if available {
            item = item
                .on_pointer_move(move |s: &mut Desktop, _| {
                    if let Some(chat) = current_mut(s) {
                        chat.commands.active = i;
                    }
                })
                .on_press_tx(move |s: &mut Desktop, tx| pick(s, i, tx));
        }
        panel = panel.child(item);
    }
    layers.push(rune_kit::popover::anchored(
        k,
        panel,
        "new-chat-message",
        rune_kit::Placement::TopStart,
        4.,
    ));
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    #[ignore = "requires exported offline workspace turns"]
    fn keyboard_and_pointer_select_without_sending_then_edit_arguments_request_permission() {
        let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
        let mut s = crate::fixtures::open(&root).unwrap();
        s.go(crate::Section::Workspace);
        let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
        let press = |rt: &mut rune::Runtime<Desktop>, name: &str| {
            rt.settle_all();
            rt.frame(0.);
            let (x, y) = rt.find(name).unwrap_or_else(|| panic!("missing {name}"));
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            rt.frame(1. / 60.);
            rt.settle_all();
            rt.frame(0.);
        };
        rt.frame(0.);
        press(&mut rt, "new-chat");
        press(&mut rt, "draft-agent-trigger");
        press(&mut rt, "choose-codex");
        press(&mut rt, "new-chat-message");
        rt.ime(rune::Ime::Commit("Read the README".into()));
        rt.frame(0.);
        press(&mut rt, "draft-send");
        for step in 1..=10 {
            rt.update(|s, tx| {
                crate::poll(s, step as f64, tx);
            });
            rt.frame(0.);
        }
        let count = current(&rt.state).unwrap().run.messages().len();
        press(&mut rt, "draft-commands");
        assert!(rt.presented("chat-command-compact").is_some());
        let input = rt.presented("new-chat-message").unwrap().0;
        let menu = rt.presented("chat-commands").unwrap().0;
        assert!(
            (input[2] - menu[2]).abs() < 1.,
            "commands {menu:?}, composer {input:?}"
        );
        rt.key(KeyEvent {
            key: Key::Escape,
            mods: Default::default(),
        });
        rt.frame(0.);
        assert!(!open(&rt.state));
        rt.ime(rune::Ime::Commit("com".into()));
        rt.frame(0.);
        assert!(open(&rt.state));
        rt.key(KeyEvent {
            key: Key::Tab,
            mods: Default::default(),
        });
        rt.frame(0.);
        assert_eq!(rt.state.workspace.draft.text.text, "/compact ");
        rt.update(|s, _| {
            s.workspace.draft.text.replace_text("/");
            s.workspace.draft.text.set_caret(1);
            changed(s);
        });
        rt.frame(0.);
        press(&mut rt, "chat-command-compact");
        assert_eq!(rt.state.workspace.draft.text.text, "/compact ");
        rt.update(|s, _| {
            s.workspace.draft.text.set_selection(0, "/compact ".len());
        });
        rt.frame(0.);
        rt.ime(rune::Ime::Commit("$".into()));
        rt.frame(0.);
        assert!(rt.presented("chat-command-review").is_some());
        assert!(rt.presented("chat-command-explain").is_some());
        for key in [Key::Down, Key::Enter] {
            rt.key(KeyEvent {
                key,
                mods: Default::default(),
            });
            rt.frame(0.);
        }
        assert_eq!(rt.state.workspace.draft.text.text, "$explain ");
        let chat = current(&rt.state).unwrap();
        assert_eq!(
            submission(&chat.run, &rt.state.workspace.draft),
            Ok(Some(("explain", String::new())))
        );
        assert_eq!(current(&rt.state).unwrap().run.messages().len(), count);
        rt.ime(rune::Ime::Commit("fix README".into()));
        rt.frame(0.);
        rt.key(KeyEvent {
            key: Key::Enter,
            mods: Default::default(),
        });
        rt.frame(0.);
        for step in 11..=20 {
            rt.update(|s, tx| {
                crate::poll(s, step as f64, tx);
            });
            rt.frame(0.);
        }
        let run = &current(&rt.state).unwrap().run;
        assert!(
            matches!(&run.messages()[count..], [Message::User(text), Message::Event(first), ..]
            if text == "$explain fix README" && first.text == "Using $explain. ")
        );
        assert!(run.permission());
        assert!(rt.presented("turn-allow").is_some());
        assert!(rt.state.workspace.draft.selection.is_none());
    }

    #[test]
    #[ignore = "requires exported offline workspace turns"]
    fn selected_command_is_bound_to_the_run_and_preserves_only_surrounding_edits() {
        let path = std::env::var_os("RUNE_DOCUMENTS").unwrap();
        let pages: Value = serde_json::from_slice(&std::fs::read(path).unwrap()).unwrap();
        let make = |provider| {
            let path = field(&pages["turns"][0], "path");
            Talk::Tape(Box::new(Run::new(&pages["turns"], path, provider).unwrap()))
        };
        let run = make("codex");
        let mut draft = Draft::default();
        let change = |d: &mut Draft, text: &str| {
            d.text = TextEdit::new(text);
            edited(d);
        };
        change(&mut draft, "$review");
        assert_eq!(
            submission(&run, &draft).unwrap_err(),
            "Select a command or skill from the suggestions before sending."
        );
        let select = |d: &mut Draft, run: &Talk, label: &str| {
            let t = token(&d.text, run.provider()).unwrap();
            let e = run.entries().iter().find(|e| e["label"] == label).unwrap();
            t.choose(d, field(e, "id").to_owned(), run.revision().clone(), label);
        };
        select(&mut draft, &run, "review");
        change(&mut draft, "$review  fix this");
        change(&mut draft, "Đọc $review  fix this");
        assert_eq!(
            submission(&run, &draft),
            Ok(Some(("review", "Đọc  fix this".into())))
        );
        assert_eq!(
            submission(&make("codex"), &draft).unwrap_err(),
            "This choice changed or is unavailable. Select it again."
        );
        change(&mut draft, "Đọc $review $explain");
        assert_eq!(
            submission(&run, &draft).unwrap_err(),
            "Choose only one command or skill per message."
        );
        change(&mut draft, "Đọc $explain ");
        assert!(draft.selection.is_none());
        assert!(submission(&run, &draft).is_err());
        change(&mut draft, "/compact");
        select(&mut draft, &run, "compact");
        change(&mut draft, "/compact fix");
        assert_eq!(
            submission(&run, &draft).unwrap_err(),
            "/compact can’t take extra text. Remove it to continue."
        );
        let claude = make("claude-code");
        change(&mut draft, "/compact");
        select(&mut draft, &claude, "compact");
        change(&mut draft, "/compact fix");
        assert_eq!(
            submission(&claude, &draft),
            Ok(Some(("compact", "fix".into())))
        );
        change(&mut draft, "$explain");
        assert_eq!(submission(&claude, &draft), Ok(None));
    }

    #[test]
    fn suggestions_follow_provider_boundaries_and_ignore_fenced_examples() {
        for input in [
            "$5",
            "/usr/bin",
            "example /review",
            "a$review",
            "$explain\n~~~js\n$re",
            "/compact\n```\n$",
        ] {
            assert!(token(&TextEdit::new(input), "codex").is_none(), "{input}");
        }
        assert!(token(&TextEdit::new("$re"), "claude-code").is_none());
        assert!(token(&TextEdit::new("   /"), "claude-code").is_some());
        assert!(token(&TextEdit::new("~~~\n$ex\n~~~\n$"), "codex").is_some());
        let mut edit = TextEdit::new("/review");
        edit.set_selection(1, 3);
        assert!(token(&edit, "claude-code").is_none());
    }

    #[test]
    fn choices_filter_by_trigger_description_and_only_the_prefix_before_the_caret() {
        let mut edit = TextEdit::new("Làm $ChAngeS, please");
        edit.set_caret("Làm $ChA".len());
        let t = token(&edit, "codex").unwrap();
        let review = serde_json::json!({"trigger":"$", "label":"review", "description":"Review the changes"});
        assert!(t.matches(&review));
        assert!(!t.matches(&serde_json::json!({"trigger":"/", "label":"changes"})));
        t.insert(&mut edit, "$review");
        assert_eq!(edit.text, "Làm $review, please");
        assert_eq!(edit.focus, "Làm $review".len());
        let mut edit = TextEdit::new("/re");
        token(&edit, "claude-code")
            .unwrap()
            .insert(&mut edit, "/review");
        assert_eq!(edit.text, "/review ");
        assert_eq!(edit.focus, edit.text.len());
    }

    #[test]
    fn navigation_wraps_skips_disabled_rows_and_never_sends_an_empty_match() {
        let key = |key| KeyEvent {
            key,
            mods: Default::default(),
        };
        assert_eq!(action(&key(Key::Up), &[0, 2], 0), Action::Move(2));
        assert_eq!(action(&key(Key::Down), &[0, 2], 2), Action::Move(0));
        for k in [Key::Enter, Key::Tab] {
            assert_eq!(action(&key(k), &[1, 2], 0), Action::Pick(1));
        }
        assert_eq!(action(&key(Key::Enter), &[], 0), Action::Consume);
        assert_eq!(action(&key(Key::Tab), &[], 0), Action::Pass);
        assert_eq!(action(&key(Key::Escape), &[], 0), Action::Dismiss);
        let mut shift = key(Key::Enter);
        shift.mods.shift = true;
        assert_eq!(action(&shift, &[1], 1), Action::Pass);
    }
}
