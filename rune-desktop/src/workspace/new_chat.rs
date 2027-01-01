//! Drafts stay in the window. Recorded paths and agent settings are display
//! data, never a project handle, support disclosure, or authorization to send.
use super::{live::store::Mode, *};
mod attachments;
mod project_picker;
mod start_card;
pub use attachments::poll_attachments;
pub(crate) use attachments::video_dialog;
pub(crate) use project_picker::poll as poll_project_picker;
use rune_kit::{Menu, MenuItem, TextArea};
pub(super) use start_card::{check, dialog, showing};

pub(super) const SUGGESTIONS: [&str; 3] = [
    "Read the README and tell me how to run the tests.",
    "Explain how this project is organized",
    "Find and fix a failing test",
];
pub(super) const UNAVAILABLE_TITLE: &str = "Live Workspace chats are unavailable";
pub(super) const UNAVAILABLE_BODY: &str =
    "This build of Catalyst doesn’t support live chats on this computer.";
static ATTACH: rune::Icon =
    rune::Icon::svg("paperclip", include_str!("../../assets/paperclip.svg"));

#[derive(Default)]
pub(super) struct Draft {
    attachments: attachments::Selection,
    pub(super) selection: Option<conversation::commands::Selection>,
    project_picker: project_picker::Picker,
    pub active: bool,
    pub starting: bool,
    changing: bool,
    pub text: TextEdit,
    pub project: Option<String>,
    pub agent: Option<&'static str>,
    /// The explanation that is open.
    question: Option<start_card::Question>,
}

impl Draft {
    pub(super) fn close_question(&mut self) {
        self.question = None;
    }
    pub fn provider(&self) -> &'static str {
        self.agent.unwrap_or(AGENTS[1].0)
    }
    fn name(&self) -> &'static str {
        crate::pages::provider(self.provider())
    }
}
pub(super) struct Choice<'a> {
    pub path: &'a str,
    pub reference: &'a str,
}

const MAX_PROJECTS: usize = 6;

fn eligible(r: &Value) -> bool {
    !archived(r) && !field(r, "project_root").trim().is_empty() && !reference(r).is_empty()
}
pub(super) fn choices<'a>(rows: &[&'a Value], selected: Option<&str>) -> Vec<Choice<'a>> {
    let mut seen = HashSet::new();
    let mut out = Vec::new();
    for &r in rows {
        let path = field(r, "project_root");
        if eligible(r) && seen.insert(path) && (out.len() < MAX_PROJECTS || selected == Some(path))
        {
            out.push(Choice {
                path,
                reference: reference(r),
            });
        }
    }
    out
}
pub(super) fn last(path: &str) -> &str {
    path.rsplit(['/', '\\'])
        .find(|s| !s.is_empty())
        .unwrap_or(path)
}
pub(super) fn start_from_overview(s: &mut Desktop, provider: &str) {
    start_with(s, provider, SUGGESTIONS[0]);
}
pub(crate) fn start_with(s: &mut Desktop, provider: &str, prompt: &str) {
    let Some(&(provider, _)) = AGENTS[1..].iter().find(|(id, _)| *id == provider) else {
        return;
    };
    if s.in_setup {
        return;
    }
    s.go(crate::Section::Workspace);
    if s.nav.current() != crate::Section::Workspace || s.nav.pending().is_some() {
        return;
    }
    let draft = &mut s.workspace.draft;
    if draft.empty() {
        *draft = Draft {
            text: TextEdit::new(prompt),
            agent: Some(provider),
            ..Default::default()
        };
    }
    draft.active = true;
    draft.starting = true;
    s.workspace.live = false;
}
pub fn first_chat(s: &mut Desktop, tx: &mut Tx, provider: &str) {
    start_from_overview(s, provider);
    if s.workspace.draft.starting && !s.in_setup {
        tx.focus_when_shown("new-chat-message", true);
    }
}
pub(super) fn begin(s: &mut Desktop) {
    s.workspace.live = false;
    let parent = conversation::current(s)
        .map(|_| (s.workspace.draft.agent, s.workspace.draft.project.clone()));
    conversation::leave(&mut s.workspace);
    s.workspace.draft.starting = false;
    s.workspace.menu = None;
    if !s.workspace.draft.active && s.workspace.draft.empty() {
        if let Some((agent, project)) = parent {
            let draft = &mut s.workspace.draft;
            draft.agent = agent;
            draft.project = project;
            draft.active = true;
            return;
        }
        let rows = s
            .docs
            .get("sessions")
            .and_then(|v| loaded(&s.workspace.previous, v, &s.filters))
            .unwrap_or_default();
        let active = rows
            .iter()
            .copied()
            .find(|r| Some(reference(r)) == s.filters.session.as_deref() && eligible(r));
        let project = active.or_else(|| {
            let key = s.workspace.project.as_ref()?;
            rows.iter()
                .copied()
                .find(|r| eligible(r) && project_info(r).0 == *key)
        });
        if let Some(r) = active {
            s.workspace.draft.agent = AGENTS[1..]
                .iter()
                .find(|(id, _)| *id == field(r, "tool"))
                .map(|a| a.0);
        }
        let draft = &mut s.workspace.draft;
        let preferred = draft.project.as_deref().filter(|path| {
            draft.project_picker.picked.iter().any(|p| p == path)
                || rows
                    .iter()
                    .any(|r| eligible(r) && field(r, "project_root") == *path)
        });
        let selected = project
            .map(|r| field(r, "project_root"))
            .or(preferred)
            .or_else(|| {
                rows.iter()
                    .copied()
                    .find(|r| {
                        eligible(r)
                            && s.filters
                                .provider
                                .as_ref()
                                .is_none_or(|id| r["tool"] == id.as_str())
                    })
                    .map(|r| field(r, "project_root"))
            });
        draft.project = selected.map(str::to_owned);
    }
    s.workspace.draft.active = true;
}
pub fn new_chat(s: &mut Desktop, tx: &mut Tx) {
    begin(s);
    tx.focus_when_shown("new-chat-message", true);
}
pub fn back_from_draft(s: &mut Desktop, tx: &mut Tx) {
    if s.workspace.menu.take().is_some() {
        return;
    }
    if conversation::connected::linked(&s.workspace) {
        back_to_list(s);
        return;
    }
    conversation::leave(&mut s.workspace);
    s.workspace.draft.cancel_selection();
    s.workspace.draft.active = false;
    s.workspace.draft.starting = false;
    s.workspace.draft.question = None;
    tx.focus_when_shown(
        if s.workspace.collapsed {
            "chat-list-toggle"
        } else {
            "new-chat"
        },
        true,
    );
}

fn dropdown(s: &Desktop, key: &'static str, caption: &str, trigger: El) -> Menu {
    Menu::new(key)
        .label(caption)
        .open(s.workspace.menu == Some(key))
        .trigger(
            trigger
                .role("button")
                .label(caption)
                .focusable(true)
                .press_on_return()
                .on_press(move |s: &mut Desktop| {
                    s.workspace.menu = (s.workspace.menu != Some(key)).then_some(key)
                }),
        )
        .on_close(|s: &mut Desktop| s.workspace.menu = None)
}
fn trigger(p: Palette) -> El {
    row()
        .gap(6.)
        .h(32.)
        .px(10.)
        .items_center()
        .radius(8.)
        .hover_fill(p.hover)
        .focus_ring(2., 0., p.ring)
}
fn chev(p: Palette) -> El {
    crate::branding::lucide("chevron-down", 14., p.muted)
}
fn project(s: &Desktop, p: Palette, k: &Kit, rows: &[&Value], layers: &mut Vec<El>) -> El {
    let selected = s.workspace.draft.project.as_deref();
    let choices = s.workspace.draft.project_options(rows, "recent-");
    let shown = selected.and_then(|path| choices.iter().find(|c| c.path == path));
    let title = shown.map_or("Choose a project", |c| last(c.path));
    let caption = shown.map_or_else(
        || title.to_owned(),
        |c| format!("Project: {}", last(c.path)),
    );
    let head = trigger(p)
        .max_w(224.)
        .child(crate::branding::lucide("folder", 15., p.secondary_text))
        .child(
            label(title, 14., 500., p.secondary_text)
                .shrink()
                .min_w(0.)
                .truncate(),
        )
        .child(chev(p));
    let mut options = dropdown(s, "draft-project", &caption, head).min_width(256.);
    let mut labels = HashMap::new();
    for choice in &choices {
        *labels.entry(last(choice.path)).or_insert(0) += 1
    }
    for choice in &choices {
        let path = choice.path.to_owned();
        let name = last(&path);
        let mut option = MenuItem::new(name)
            .a11y_label(path.clone())
            .checked(selected == Some(choice.path))
            .key(choice.key.clone());
        if labels[name] > 1 {
            option = option.description(path.clone())
        }
        options = options.item(option.on_select(move |s: &mut Desktop| {
            s.workspace.draft.select_project(path.clone());
            s.workspace.menu = None;
        }));
    }
    if !choices.is_empty() {
        options = options.separator()
    }
    options
        .item(
            MenuItem::new("Choose a folder…")
                .key("choose-project-folder")
                .icon(crate::branding::lucide_icon("folder"))
                .on_select_tx(project_picker::choose),
        )
        .build(k, layers)
}
fn agent(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) -> El {
    let draft = &s.workspace.draft;
    let head = trigger(p)
        .child(crate::marks::small(draft.provider(), k.dark))
        .child(label(draft.name(), 14., 500., p.secondary_text))
        .child(chev(p));
    let mut menu =
        dropdown(s, "draft-agent", &format!("Agent: {}", draft.name()), head).min_width(224.);
    for &(id, name) in &AGENTS[1..] {
        menu = menu.item(
            {
                let item = MenuItem::new(name);
                match live::start::version(s, id) {
                    Some(version) => item.shortcut(version),
                    None => item,
                }
            }
            .key(format!("choose-{id}"))
            .checked(id == draft.provider())
            .lead(crate::marks::small(id, k.dark))
            .on_select(move |s: &mut Desktop| {
                start_card::choose_agent(s, id);
            }),
        );
    }
    menu.build(k, layers)
}
fn mode(s: &Desktop, p: Palette, k: &Kit, rows: &[&Value], layers: &mut Vec<El>) -> El {
    let chosen = live::start::mode(s);
    let head = trigger(p)
        .px(12.)
        .border(1., if k.dark { p.input } else { p.border })
        .fill(crate::theme::control_on_card(k))
        .child(label(chosen.name(), 14., 500., p.muted))
        .child(chev(p));
    let open = s.workspace.menu == Some("draft-mode");
    let trigger = head
        .key("draft-mode-trigger")
        .role("button")
        .label(format!("Mode: {}", chosen.name()))
        .expanded(open)
        .focusable(true)
        .press_on_return()
        .on_press(|s: &mut Desktop| s.workspace.menu = Some("draft-mode"));
    if !open {
        return trigger;
    }
    let checked = match live::start::shown(s) {
        Some(shown) => matches!(shown, live::start::Shown::Ready(_)),
        #[cfg(any(test, feature = "fixture-preview"))]
        None => matches!(inspection(s, rows), Some(Inspection::Disclosure(_))),
        #[cfg(not(any(test, feature = "fixture-preview")))]
        None => {
            let _ = rows;
            false
        }
    };
    // MenuItem truncates descriptions. The mode radio items and reason must wrap.
    let small = |copy: &str| {
        text(copy.to_owned())
            .font(TextStyle::new(12., 400.).lh(18.))
            .color(p.muted)
            .w_full()
            .wrap()
    };
    let close = |s: &mut Desktop| s.workspace.menu = None;
    let mut content = col().w_full().padding(4.).focus_group();
    let mut off = Vec::new();
    for (mode, description) in [
        (
            Mode::Execute,
            "Runs commands and changes files. Each action is checked.",
        ),
        (Mode::Ask, "Answers without changing files."),
        (Mode::Plan, "Writes a plan for you to approve first."),
    ] {
        let (key, name) = (mode.wire(), mode.name());
        let selected = mode == chosen;
        let open = live::start::allows(s, mode);
        if !open {
            off.push(name);
        }
        let title = if !open && checked {
            format!("{name} · not available for {}", s.workspace.draft.name())
        } else {
            name.into()
        };
        let mut item = row()
            .key(format!("draft-mode-{key}"))
            .role("menuitemradio")
            .label(title.clone())
            .description(description)
            .checked(selected)
            .disabled(!open)
            .w_full()
            .items_start()
            .py(6.)
            .px(8.)
            .gap(8.)
            .radius(6.);
        let mut mark = row().w(16.).h(16.).center().a11y_hidden();
        if selected {
            mark = mark.child(el().size(7., 7.).radius(4.).fill(p.foreground));
        }
        if open {
            item = item
                .focusable(true)
                .press_on_return()
                .hover_fill(p.hover)
                .focus_ring(2., -2., p.ring)
                .on_press(move |s: &mut Desktop| {
                    live::start::set_mode(s, mode);
                    s.workspace.menu = None;
                });
        } else {
            item = item.opacity(0.5);
        }
        content = content.child(
            item.child(mark).child(
                col()
                    .min_w(0.)
                    .grow(1.)
                    .shrink()
                    .child(
                        text(title)
                            .font(TextStyle::new(14., 600.).lh(20.))
                            .color(p.foreground)
                            .w_full()
                            .wrap(),
                    )
                    .child(small(description)),
            ),
        );
    }
    if checked && !off.is_empty() {
        let reason = format!(
            "{} aren’t available for this agent yet, because Catalyst can’t limit what it does in those modes.",
            off.join(" and ")
        );
        content = content
            .child(el().w_full().h(1.).mt(4.).mb(4.).fill(p.border))
            .child(
                col()
                    .key("draft-mode-explanation")
                    .w_full()
                    .px(8.)
                    .py(6.)
                    .child(small(&reason)),
            );
    }
    let panel = col()
        .key("draft-mode-content")
        .w(288.)
        .role("menu")
        .label("Mode")
        .modal(true, close)
        .focus_return("draft-mode-trigger")
        .radius(8.)
        .fill(p.card)
        .border(1., p.border)
        .shadow(3., 12., rune::Color::BLACK.alpha(0.12))
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .child(content);
    layers.push(el().absolute(0., 0.).w_full().h_full().on_press(close));
    layers.push(rune_kit::popover::anchored(
        k,
        panel,
        "draft-mode-trigger",
        rune_kit::Placement::BottomEnd,
        4.,
    ));
    trigger
}
fn composer(s: &Desktop, p: Palette, k: &Kit, rows: &[&Value], layers: &mut Vec<El>) -> El {
    let draft = &s.workspace.draft;
    let (reply, busy, enabled) = (
        conversation::current(s).is_some(),
        conversation::busy(s),
        conversation::can_send(s),
    );
    let waiting = conversation::rule_waiting(s);
    let locked = conversation::locked(s);
    let hint = if waiting {
        "Write your next message…".into()
    } else if reply {
        format!("Reply to {}…", draft.name())
    } else if draft.active && !draft.starting {
        format!(
            "Ask {} to do something. Catalyst checks each action.",
            draft.name()
        )
    } else {
        "Describe the task to get started.".to_owned()
    };
    let field = TextArea::new(&draft.text)
        .plain()
        .width(None)
        .auto_grow(2, 7)
        .max_height(160.)
        .label("Message")
        .placeholder(hint)
        .read_only(draft.preparing() || locked)
        .on_input_paste(attachments::paste)
        .on_edit(|s: &mut Desktop| &mut s.workspace.draft.text)
        .on_change(|s: &mut Desktop, _| {
            conversation::changed(s);
        })
        .on_key(|s: &mut Desktop, event, tx| {
            if conversation::key(s, event, tx) {
                return true;
            }
            let submit = event.key == Key::Enter
                && !event.mods.shift
                && !event.mods.alt
                && !event.mods.ctrl
                && !event.mods.cmd;
            if submit {
                conversation::send(s, tx);
            }
            submit
        })
        .build(k)
        .key("new-chat-message")
        .radius(8.)
        .focus_within_ring(3., 0., p.ring.alpha(0.45))
        .px(12.)
        .w_full()
        .min_h(64.);
    let caption = k.ty.small_medium;
    let buttons = row()
        .w_full()
        .gap(8.)
        .items_center()
        .flex_wrap()
        .px(12.)
        .pt(4.)
        .pb(8.)
        .child(attachments::picker(draft, p, false))
        .child(attachments::picker(draft, p, true))
        .child(
            Button::new("/ commands")
                .disabled(draft.preparing() || locked)
                .variant(ButtonVariant::Ghost)
                .control_size(ControlSize::Small)
                .label_with(move |_, _| text("/ commands").font(caption).color(p.muted))
                .on_press_tx(start_command)
                .build(k)
                .key("draft-commands")
                .press_on_return()
                .help("Start with an empty message to see available commands and skills.")
                .h(28.)
                .px(8.),
        )
        .child(if reply {
            conversation::command_note(s, p)
        } else if has_command(&draft.text.text, draft.provider()) {
            label(
                "Clear the message and start the chat to choose a command or skill.",
                12.,
                400.,
                p.muted,
            )
            .role("status")
            .key("draft-command-note")
            .w(0.)
            .min_w(0.)
            .grow(1.)
            .wrap()
        } else {
            el().grow(1.).min_w(0.)
        });
    let buttons = if reply && conversation::can_reload(s) {
        buttons.child(conversation::reload_button(p).disabled(locked))
    } else {
        buttons
    };
    let buttons = if !reply {
        buttons.child(mode(s, p, k, rows, layers))
    } else {
        buttons
    };
    let buttons = if busy {
        buttons.child(conversation::controls(s, p, k, enabled))
    } else {
        buttons
    };
    let buttons = if busy {
        buttons
    } else {
        let send = row()
            .size(32., 32.)
            .key("draft-send")
            .role("button")
            .label("Send")
            .disabled(!enabled)
            .focusable(enabled)
            .press_on_return()
            .focus_ring(2., 0., p.ring)
            .center()
            .radius(8.)
            .fill(p.primary)
            .opacity(if enabled { 1. } else { 0.5 })
            .child(
                rune::icon(&glyphs::ARROW_RIGHT, 16.)
                    .rotate(-std::f32::consts::FRAC_PI_2)
                    .color(p.primary_text)
                    .a11y_hidden(),
            );
        let send = send.on_press_tx(conversation::send);
        buttons.child(send)
    };
    col()
        .w_full()
        .padding(1.)
        .radius(12.)
        .fill(p.card)
        .border(1., if draft.text.focused { p.ring } else { p.input })
        .focus_within_ring(2., 0., p.ring.alpha(0.3))
        .on_drop_files(attachments::drop_files)
        .child(attachments::preview(draft, p, k, reply))
        .child(field)
        .child(buttons)
}

// The browser prompt accepts any local display name. The recorded simulator
// checks the agent independently of that name and never opens the directory.
#[cfg(any(test, feature = "fixture-preview"))]
pub(super) fn recording_path(s: &Desktop) -> Option<&str> {
    let draft = &s.workspace.draft;
    let path = draft.project.as_deref()?;
    if let Some(recorded) = project_picker::simulation(s) {
        return draft
            .project_picker
            .picked
            .iter()
            .any(|p| p == path)
            .then_some(recorded);
    }
    Some(path)
}

// The browser recording is display-only and never supplies a runtime ticket.
#[cfg(any(test, feature = "fixture-preview"))]
pub(super) enum Inspection<'a> {
    Disclosure(&'a str),
    Unsupported(&'static str),
}

#[cfg(any(test, feature = "fixture-preview"))]
pub(super) fn inspection<'a>(s: &'a Desktop, rows: &[&Value]) -> Option<Inspection<'a>> {
    if s.reader.is_some() || (!cfg!(test) && s.preview.is_none()) {
        return None;
    }
    let draft = &s.workspace.draft;
    let path = recording_path(s)?;
    let provider = draft.provider();
    if project_picker::simulation(s).is_none()
        && !rows
            .iter()
            .any(|row| eligible(row) && field(row, "project_root") == path)
    {
        return None;
    }
    let mut matches = s
        .docs
        .get("inspections")?
        .as_array()?
        .iter()
        .filter(|row| row["path"] == path && row["provider"] == provider);
    let reply = &matches.next()?["reply"];
    if matches.next().is_some() || reply.get("ticket").is_some() {
        return None;
    }
    match field(reply, "kind") {
        "disclosure"
            if reply["path"] == path
                && reply["provider"] == provider
                && reply["resume"] == false
                && reply["apiBilling"] == false
                && reply["signIn"] == false =>
        {
            let account = reply["account"].as_str()?.split(" · ").next()?;
            Some(Inspection::Disclosure(account))
        }
        "unsupported" => Some(Inspection::Unsupported(match field(reply, "reason") {
            "unavailable" => "Check agent installation, sign-in and hooks in Protection.",
            "unknownBilling" => {
                "Usage charges couldn’t be verified. Live sessions are unavailable."
            }
            "stale" => "This selection expired. Check the project or select the command again.",
            _ => return None,
        })),
        _ => None,
    }
}

#[cfg(any(test, feature = "fixture-preview"))]
fn start_note(s: &Desktop, p: Palette, k: &Kit, rows: &[&Value]) -> El {
    match inspection(s, rows) {
        Some(Inspection::Disclosure(_)) => {
            let draft = &s.workspace.draft;
            let folder = last(draft.project.as_deref().unwrap_or_default());
            let note = format!(
                "Starting lets {} run commands and change files in {folder}.",
                draft.name()
            );
            row()
                .key("preview-start-note")
                .w_full()
                .items_center()
                .flex_wrap()
                .child(crate::branding::lucide("lock", 13., p.muted).mr(6.))
                .child(
                    text(note)
                        .font(TextStyle::new(12., 400.).lh(18.))
                        .color(p.muted)
                        .min_w(0.)
                        .shrink()
                        .wrap_anywhere(),
                )
        }
        Some(Inspection::Unsupported(reason)) => col()
            .key("preview-inspection-error")
            .role("alert")
            .gap(8.)
            .child(label(reason, 14., 400., p.foreground).wrap())
            .child(
                row()
                    .flex_wrap()
                    .gap(8.)
                    .child(
                        crate::theme::secondary_button(k, "Check again", |b| {
                            b.on_press(Desktop::refresh)
                        })
                        .key("preview-inspect-retry"),
                    )
                    .child(
                        Button::new("Open Agents")
                            .variant(ButtonVariant::Ghost)
                            .on_press(|s: &mut Desktop| s.go(crate::Section::Agents))
                            .build(k)
                            .key("preview-inspect-protection"),
                    ),
            ),
        None => unavailable(s, p, k),
    }
}

/// This build, or this computer, has no way to run a chat.
fn unavailable(s: &Desktop, p: Palette, k: &Kit) -> El {
    let doc = serde_json::json!({"provider":s.workspace.draft.provider(),"missing":"trial"});
    start_card::unsupported(s, &doc, p, k)
}

fn step(n: u8, title: &str, content: El, p: Palette, current: bool, done: bool) -> El {
    let marker = if done {
        row()
            .size(24., 24.)
            .center()
            .radius(12.)
            .fill(p.success.bg)
            .child(rune::icon(&glyphs::CHECK, 14.).color(p.success.fg))
    } else {
        row()
            .size(24., 24.)
            .center()
            .radius(12.)
            .fill(if current { p.primary } else { p.card })
            .border(1., if current { p.primary } else { p.input })
            .child(label(
                n.to_string(),
                12.,
                600.,
                if current { p.primary_text } else { p.muted },
            ))
    };
    let mut block = row()
        .role("region")
        .label(format!("Step {n}: {title}"))
        .w_full()
        .px(20.)
        .py(16.)
        .gap(14.)
        .items_start()
        .fill(if current {
            crate::theme::over_opaque(p.tint_brand.alpha(p.tint_brand.a * 0.4), p.card)
        } else {
            p.card
        })
        .child(marker.a11y_hidden())
        .child(
            col()
                .min_w(0.)
                .grow(1.)
                .shrink()
                .gap(10.)
                .child(label(title, 14., 600., p.foreground).h(20.))
                .child(content),
        );
    if current {
        block = block.child(
            el().pin(Some(0.), Some(0.), None, Some(0.))
                .w(3.)
                .fill(p.brand),
        )
    }
    block
}

fn first(s: &Desktop, p: Palette, k: &Kit, rows: &[&Value], layers: &mut Vec<El>) -> El {
    let draft = &s.workspace.draft;
    let kfont = k.ty.ui_medium;
    let mut project = col()
        .items_start()
        .gap(10.)
        .child(
            label(
                format!(
                    "{} works inside one folder. Choose the project to start in.",
                    draft.name()
                ),
                14.,
                400.,
                p.secondary_text,
            )
            .font(k.ty.ui)
            .wrap(),
        )
        .child(
            Button::new("Choose a folder…")
                .icon(crate::branding::lucide_icon("folder"))
                .variant(ButtonVariant::Contrast)
                .label_with(move |_, _| text("Choose a folder…").font(kfont).color(p.primary_text))
                .control_size(ControlSize::Small)
                .on_press_tx(project_picker::choose)
                .build(k)
                .px(10.)
                .fill(p.primary)
                .key("choose-project-folder"),
        );
    let recent = draft.project_options(rows, "first-project-");
    let selected = recent
        .iter()
        .find(|c| Some(c.path) == draft.project.as_deref());
    if let Some(choice) = selected.filter(|_| !draft.changing) {
        project = row()
            .w_full()
            .items_center()
            .gap(10.)
            .radius(8.)
            .fill(p.sunken)
            .px(12.)
            .py(10.)
            .child(crate::branding::lucide("folder", 18., p.secondary_text))
            .child(
                col()
                    .grow(1.)
                    .min_w(0.)
                    .shrink()
                    .child(
                        text(last(choice.path).to_owned())
                            .font(TextStyle::new(14., 600.).lh(20.))
                            .color(p.foreground)
                            .truncate(),
                    )
                    .child(
                        text(choice.path.to_owned())
                            .font(TextStyle::new(12., 400.).lh(18.))
                            .color(p.muted)
                            .truncate(),
                    ),
            )
            .child(
                Button::new("Change")
                    .variant(ButtonVariant::Ghost)
                    .control_size(ControlSize::Small)
                    .label_with(move |_, _| text("Change").font(kfont).color(p.primary))
                    .on_press(|s: &mut Desktop| s.workspace.draft.changing = true)
                    .build(k)
                    .key("first-change"),
            );
    } else if !recent.is_empty() {
        if selected.is_some() {
            project = project.child(
                Button::new("Use this folder")
                    .variant(ButtonVariant::Ghost)
                    .on_press(|s: &mut Desktop| s.workspace.draft.changing = false)
                    .build(k),
            );
        }
        let mut options = row()
            .w_full()
            .gap(8.)
            .flex_wrap()
            .role("radiogroup")
            .label("Recent projects")
            .focus_group();
        for choice in &recent {
            let path = choice.path.to_owned();
            let selected = Some(choice.path) == draft.project.as_deref();
            let name = last(choice.path);
            let title = if recent.iter().filter(|c| last(c.path) == name).count() > 1 {
                choice.path
            } else {
                name
            };
            options = options.child(
                bar(choice.key.clone(), choice.path, p, move |s| {
                    s.workspace.draft.select_project(path.clone());
                })
                .role("radio")
                .checked(selected)
                .focus_selected(selected)
                .max_w(224.)
                .h(32.)
                .gap(6.)
                .px(10.)
                .border(1., p.border)
                .child(crate::branding::lucide("folder", 14., p.secondary_text))
                .child(
                    label(title, 14., 500., p.secondary_text)
                        .min_w(0.)
                        .shrink()
                        .truncate(),
                ),
            );
        }
        project = project
            .child(label("Recent", 12., 400., p.muted))
            .child(options)
    }
    let mut agents = row()
        .w_full()
        .role("radiogroup")
        .label("Coding agent")
        .focus_group()
        .gap(8.);
    for &(id, name) in &AGENTS[1..] {
        let selected = id == draft.provider();
        agents = agents.child(
            bar(format!("start-{id}"), name, p, move |s| {
                start_card::choose_agent(s, id);
            })
            .role("radio")
            .checked(selected)
            .focus_selected(selected)
            .gap(10.)
            .w(0.)
            .min_w(0.)
            .grow(1.)
            .px(13.)
            .h(46.)
            .fill(if selected { p.info.bg } else { p.card })
            .border(
                if selected { 2. } else { 1. },
                if selected { p.primary } else { p.border },
            )
            .child(crate::marks::small(id, k.dark))
            .child(
                col()
                    .grow(1.)
                    .min_w(0.)
                    .shrink()
                    .child(label(name, 14., 600., p.foreground).truncate())
                    .children(live::start::version(s, id).map(|version| {
                        text(version.to_owned())
                            .font(TextStyle::new(12., 400.).lh(15.))
                            .color(p.muted)
                            .truncate()
                    })),
            ),
        );
    }
    let divider = || el().h(1.).w_full().fill(p.border);
    let project_ready = selected.is_some() && !draft.changing;
    let live = live::available(s);
    let blocked = live::start::blocked(s, draft.provider()).filter(|_| live);
    #[cfg(any(test, feature = "fixture-preview"))]
    let (checked, support) = match inspection(s, rows) {
        _ if live => (
            blocked.is_none(),
            match blocked {
                Some(doc) => Some(start_card::unsupported(s, doc, p, k)),
                None => start_card::plan(s, p),
            },
        ),
        Some(Inspection::Disclosure(plan)) => (
            true,
            Some(
                text(format!(
                    "Signed in to {plan}. Messages use your plan’s allowance."
                ))
                .font(TextStyle::new(12., 400.).lh(18.))
                .color(p.muted)
                .key("first-agent-plan")
                .wrap(),
            ),
        ),
        // The agent is chosen. What stops the chat stands under the message.
        Some(Inspection::Unsupported(_)) => (true, None),
        None => (false, Some(unavailable(s, p, k))),
    };
    #[cfg(not(any(test, feature = "fixture-preview")))]
    let (checked, support) = match blocked {
        Some(doc) => (false, Some(start_card::unsupported(s, doc, p, k))),
        None if live => (true, start_card::plan(s, p)),
        None => (false, Some(unavailable(s, p, k))),
    };
    #[cfg(any(test, feature = "fixture-preview"))]
    let preflight = project_picker::simulation(s).is_some() && draft.project.is_none();
    #[cfg(not(any(test, feature = "fixture-preview")))]
    let preflight = false;
    let mut message = col().gap(10.).child(composer(s, p, k, rows, layers));
    if live {
        message = message.child(start_card::note(s, true, p, k));
    } else if !checked {
        let note = if selected.is_some() {
            "Choose an agent that can run, then send it."
        } else {
            "Choose a project, then send it. Nothing runs until you do."
        };
        message = message.child(
            text(note)
                .font(TextStyle::new(12., 400.).lh(18.))
                .color(p.muted)
                .wrap(),
        );
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if checked && !live {
        message = message.child(start_note(s, p, k, rows));
    }
    let steps = col()
        .w_full()
        .padding(1.)
        .radius(16.)
        .fill(p.card)
        .border(1., p.border)
        .shadow(1., 2., rune::Color::BLACK.alpha(0.05))
        .child(
            col()
                .w_full()
                .clip_rounded(15.)
                .child(step(
                    1,
                    "Project",
                    project,
                    p,
                    !project_ready,
                    project_ready,
                ))
                .child(divider())
                .child(step(
                    2,
                    "Agent",
                    if preflight {
                        agents
                    } else {
                        col().gap(10.).child(agents).children(support)
                    },
                    p,
                    project_ready && !checked,
                    checked || preflight,
                ))
                .child(divider())
                .child(step(
                    3,
                    "Message",
                    message,
                    p,
                    project_ready && checked,
                    false,
                )),
        );
    let mut ideas = row()
        .items_center()
        .justify_center()
        .gap(4.)
        .flex_wrap()
        .w_full()
        .child(label("Other ideas:", 12., 400., p.muted));
    let mut started = false;
    for (i, value) in SUGGESTIONS.iter().copied().enumerate() {
        if value != draft.text.text.trim() {
            if started {
                ideas = ideas.child(label("·", 12., 400., p.muted));
            }
            started = true;
            ideas = ideas.child(
                Button::new(value)
                    .label_with(move |_, _| {
                        text(value)
                            .font(TextStyle::new(12., 500.).lh(18.))
                            .color(p.primary)
                    })
                    .control_size(ControlSize::Small)
                    .variant(ButtonVariant::Ghost)
                    .on_press_tx(move |s: &mut Desktop, tx| {
                        s.workspace.draft.text = TextEdit::new(value);
                        tx.focus_when_shown("new-chat-message", true);
                    })
                    .build(k)
                    .h(18.)
                    .px(0.)
                    .fill(rune::Color::TRANSPARENT)
                    .key(format!("chat-idea-{i}")),
            );
        }
    }
    col()
        .gap(16.)
        .w_full()
        .child(
            col()
                .gap(4.)
                .child(
                    text("Start a new chat")
                        .font(TextStyle::new(24., 600.).family(rune::Family::Mono))
                        .color(p.foreground)
                        .wrap(),
                )
                .child(
                    label(
                        "Catalyst checks each action against what you ask for.",
                        14.,
                        400.,
                        p.secondary_text,
                    )
                    .wrap(),
                ),
        )
        .child(steps)
        .child(ideas)
}
pub(super) fn view(s: &Desktop, p: Palette, k: &Kit, rows: &[&Value], layers: &mut Vec<El>) -> El {
    let mut kit = k.clone();
    kit.metrics.text_area = Some(rune_kit::TextAreaMetrics {
        style: k.ty.ui,
        padding: 8.,
    });
    kit.c.text_faint = p.muted;
    let k = &kit;
    if let Some(chat) = conversation::current(s) {
        let compose = composer(s, p, k, rows, layers);
        return conversation::view(s, chat, p, k, compose, layers);
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    project_picker::prompt(s, k, layers);
    let compact = s.workspace.creating() && !s.workspace.draft.starting;
    let content = if compact {
        let note = if live::available(s) {
            start_card::note(s, false, p, k)
        } else {
            #[cfg(any(test, feature = "fixture-preview"))]
            let note = start_note(s, p, k, rows);
            #[cfg(not(any(test, feature = "fixture-preview")))]
            let note = unavailable(s, p, k);
            note
        };
        col()
            .gap(12.)
            .w_full()
            .child(
                row().w_full().justify_center().child(
                    text("What would you like to work on?")
                        .font(TextStyle::new(20., 600.).lh(28.).family(rune::Family::Mono))
                        .color(p.foreground)
                        .shrink()
                        .min_w(0.)
                        .wrap(),
                ),
            )
            .child(composer(s, p, k, rows, layers))
            .child(
                row()
                    .w_full()
                    .items_center()
                    .gap(4.)
                    .flex_wrap()
                    .child(project(s, p, k, rows, layers))
                    .child(agent(s, p, k, layers)),
            )
            .child(note)
    } else {
        first(s, p, k, rows, layers)
    };
    let content = if let Some(error) = s.workspace.draft.project_picker.error {
        content.child(label(error, 14., 400., p.foreground).role("alert"))
    } else {
        content
    };
    let margin = if compact { el().grow(1.) } else { el() };
    scroll("new-chat-pane")
        .items_center()
        .py(40.)
        .child(margin)
        .child(col().w_full().max_w(672.).px(32.).child(content))
        .child(el().grow(1.))
}

// The initial message has no live catalog. Recognize command-shaped tokens
// using the same boundaries as command-picker.ts, without executing anything.
pub(super) fn has_command(text: &str, provider: &str) -> bool {
    use icu_properties::{
        CodePointMapData,
        props::{GeneralCategory, GeneralCategoryGroup},
    };
    let categories = CodePointMapData::<GeneralCategory>::new();
    let letter = |c: char| GeneralCategoryGroup::Letter.contains(categories.get(c));
    let valid = |token: &str| {
        let mut chars = token.chars().peekable();
        while let Some(c) = chars.next() {
            if matches!(c, ',' | ';' | '!' | '?' | ')') {
                return true;
            }
            if c == '.' {
                match chars.peek().copied() {
                    None => return true,
                    Some(n) if letter(n) || n.is_ascii_digit() || matches!(n, '_' | '-') => {
                        continue;
                    }
                    _ => return false,
                }
            }
            if !letter(c)
                && !GeneralCategoryGroup::Mark.contains(categories.get(c))
                && !c.is_ascii_digit()
                && !matches!(c, '_' | ':' | '-')
            {
                return false;
            }
        }
        true
    };
    if let Some(command) = text
        .split_whitespace()
        .next()
        .and_then(|s| s.strip_prefix('/'))
        && valid(command)
    {
        return true;
    }
    if provider != "codex" {
        return false;
    }
    let mut fence: Option<&str> = None;
    for line in text.lines() {
        let line = line.trim();
        let marker = match line.as_bytes().first() {
            Some(b) if matches!(*b, b'~' | b'`') => {
                &line[..line.bytes().take_while(|v| v == b).count()]
            }
            _ => "",
        };
        if let Some(open) = fence {
            if marker.starts_with(open) && marker == line {
                fence = None
            }
        } else if marker.len() >= 3 {
            fence = Some(marker)
        } else if line
            .split_whitespace()
            .filter_map(|word| word.strip_prefix('$'))
            .any(|skill| !skill.as_bytes().first().is_some_and(u8::is_ascii_digit) && valid(skill))
        {
            return true;
        }
    }
    false
}

fn start_command(s: &mut Desktop, tx: &mut Tx) {
    let draft = &mut s.workspace.draft;
    if draft.text.text.trim().is_empty() {
        draft.text = TextEdit::new("/");
    }
    conversation::changed(s);
    tx.focus_when_shown("new-chat-message", true);
}
