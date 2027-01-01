//! What stands under the first message: whether the agent can run here, what
//! starting it allows, and what needs a yes first.
use super::*;
use crate::workspace::live::{
    self,
    start::{self, Shown},
    store::Mode,
};
use rune_kit::Checkbox;

/// A question answered in a dialog, so the page itself stays where it is.
#[derive(Clone, Copy, PartialEq)]
pub(in crate::workspace) enum Question {
    Checks,
    Keeps,
}
impl Question {
    fn title(self) -> &'static str {
        match self {
            Self::Checks => "What does Catalyst check?",
            Self::Keeps => "What does Catalyst keep?",
        }
    }
}

fn small(value: impl Into<String>, ink: rune::Color) -> El {
    text(value.into())
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(ink)
        .wrap_anywhere()
}
fn ask(question: Question, p: Palette) -> El {
    let title = question.title();
    bar(
        match question {
            Question::Checks => "explain-agent",
            Question::Keeps => "explain-keep",
        }
        .into(),
        title,
        p,
        move |s| s.workspace.draft.question = Some(question),
    )
    .child(label(title, 12., 500., p.primary).wrap())
}

pub(in crate::workspace) fn dialog(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let draft = &s.workspace.draft;
    let question = draft
        .question
        .filter(|_| conversation::current(s).is_none())?;
    let name = draft.name();
    let lines = match question {
        Question::Checks => vec![
            format!(
                "Catalyst checks whether this installation of {name} supports the commands needed for Workspace chats. It repeats the check when you start a session."
            ),
            format!("If you update or reinstall {name}, choose Check again."),
        ],
        Question::Keeps => vec![
            format!("{name} will be able to run commands and change files in this folder."),
            "Catalyst keeps copies of changed files while the chat is open so you can review them."
                .into(),
            format!("Messages count toward your {name} plan (or are charged to your API account)."),
        ],
    };
    let close = |s: &mut Desktop| s.workspace.draft.question = None;
    let body = col().w_full().px(25.).gap(12.).children(
        lines
            .into_iter()
            .map(|line| text(line).font(k.ty.ui).color(p.secondary_text).wrap()),
    );
    let foot = row().w_full().justify_end().padding(25.).child(
        Button::new("Done")
            .variant(ButtonVariant::Contrast)
            .on_press(close)
            .build(k)
            .key("explain-done")
            .autofocus()
            .press_on_return(),
    );
    Some(crate::shell::modal(
        "explain",
        question.title(),
        480.,
        close,
        body,
        foot,
        p,
    ))
}

/// The heading and sentence for an agent that can't run, from what is known.
fn words(doc: &Value) -> (String, String) {
    let name = crate::pages::provider(field(doc, "provider"));
    let missing = field(doc, "missing");
    if missing == "trial" {
        return (UNAVAILABLE_TITLE.into(), UNAVAILABLE_BODY.into());
    }
    if doc["installed"] != true {
        return (
            format!("{name} isn’t ready for the Workspace"),
            format!(
                "Catalyst couldn’t find a copy of {name} it can run. Open Protection to fix it, then try again."
            ),
        );
    }
    let version = field(doc, "version");
    let version = if version.is_empty() {
        String::new()
    } else {
        format!(" {version}")
    };
    (
        format!("{name}{version} can’t run in the Workspace yet"),
        match missing {
            "source" => format!("Open Protection to choose a supported installation of {name}."),
            "" => format!(
                "Catalyst couldn’t check {name}. Check the installation in Protection and try again."
            ),
            missing => format!(
                "Catalyst couldn’t verify support for {missing}. Check for an update to {name} and try again."
            ),
        },
    )
}

pub(super) fn unsupported(s: &Desktop, doc: &Value, p: Palette, k: &Kit) -> El {
    let (title, body) = words(doc);
    let checking = start::checking_support(s) || !live::available(s);
    let others: Vec<_> = AGENTS[1..]
        .iter()
        .filter(|(id, _)| *id != field(doc, "provider") && start::supported(s, id))
        .collect();
    let mut actions = row().flex_wrap().items_center().gap(8.);
    for (i, &&(id, name)) in others.iter().enumerate() {
        actions = actions.child(
            Button::new(format!("Use {name}"))
                .variant(if i == 0 {
                    ButtonVariant::Contrast
                } else {
                    ButtonVariant::Outline
                })
                .control_size(ControlSize::Small)
                .on_press(move |s: &mut Desktop| choose_agent(s, id))
                .build(k)
                .key(format!("use-{id}"))
                .press_on_return(),
        );
    }
    let again = Button::new("Check again")
        .variant(if others.is_empty() {
            ButtonVariant::Contrast
        } else {
            ButtonVariant::Outline
        })
        .control_size(ControlSize::Small)
        .disabled(checking)
        .on_press(|s: &mut Desktop| {
            start::check_support(s);
            start::again(s);
        })
        .build(k)
        .key("agent-check-again")
        .press_on_return();
    if start::checking_support(s) {
        actions = actions.child(crate::shell::spinner(14., p.muted));
    }
    actions = actions
        .child(again)
        .child(ask(Question::Checks, p).h(32.).ml(4.));
    row()
        .w_full()
        .key("new-chat-unavailable")
        .role("region")
        .label(title.clone())
        .px(16.)
        .py(12.)
        .gap(12.)
        .radius(12.)
        .fill(p.warning.bg)
        .border(1., p.warning.border)
        .child(
            rune::icon(&glyphs::CLOCK, 18.)
                .color(p.warning.fg)
                .a11y_hidden(),
        )
        .child(
            col()
                .grow(1.)
                .shrink()
                .min_w(0.)
                .gap(8.)
                .child(
                    col()
                        .child(label(title, 14., 600., p.foreground).wrap())
                        .child(label(body, 14., 400., p.secondary_text).wrap()),
                )
                .child(actions),
        )
}

/// "Claude Team · you@…" is the plan and an address; only the plan is said.
pub(super) fn plan(s: &Desktop, p: Palette) -> Option<El> {
    let Some(Shown::Ready(info)) = start::shown(s) else {
        return None;
    };
    let plan = info.account.split(" · ").next().unwrap_or_default();
    let plan = if plan.is_empty() { &info.account } else { plan };
    let billing = if info.api_billing {
        "Messages are charged to your API account."
    } else {
        "Messages use your plan’s allowance."
    };
    Some(small(format!("Signed in to {plan}. {billing}"), p.muted).key("first-agent-plan"))
}

/// Under the message, once it is known whether it can go.
pub(super) fn note(s: &Desktop, steps: bool, p: Palette, k: &Kit) -> El {
    let draft = &s.workspace.draft;
    let status = |words: &str| small(words, p.muted).role("status").key("start-note");
    if draft.project.is_none() {
        return status(if steps {
            "Choose a project, then send it. Nothing runs until you do."
        } else {
            "Choose a project to start in."
        });
    }
    let info = match start::shown(s) {
        Some(Shown::Blocked(doc)) if !steps => return unsupported(s, doc, p, k),
        Some(Shown::Blocked(_)) => return status("Choose an agent that can run, then send it."),
        Some(Shown::Failed(reason)) => return failed(s, reason, p, k),
        Some(Shown::Ready(info)) => info,
        Some(Shown::Checking) | None if steps && !armed(s) => {
            return status("Ready when you are.");
        }
        Some(Shown::Checking) | None => {
            return status("Checking the agent for this project…");
        }
    };
    let folder = last(draft.project.as_deref().unwrap_or_default());
    let can = if start::mode(s) == Mode::Execute {
        "run commands and change files"
    } else {
        "read files"
    };
    let mut out = col().key("start-note").w_full().gap(8.).child(
        row()
            .w_full()
            .items_center()
            .flex_wrap()
            .gap(6.)
            .child(crate::branding::lucide("lock", 13., p.muted))
            .child(
                small(
                    format!("Starting lets {} {can} in {folder}.", draft.name()),
                    p.muted,
                )
                .min_w(0.)
                .shrink(),
            )
            .child(ask(Question::Keeps, p)),
    );
    if info.needs_consent() {
        out = out.child(
            Checkbox::new(start::consent(s))
                .icon(k.glyph.check)
                .label("I understand")
                .disabled(start::busy(s))
                .on_toggle(|s: &mut Desktop| {
                    let yes = !start::consent(s);
                    start::set_consent(s, yes)
                })
                .build(k)
                .gap(8.)
                .key("start-consent"),
        );
    }
    out
}

fn failed(s: &Desktop, reason: &str, p: Palette, k: &Kit) -> El {
    let busy = start::busy(s);
    col()
        .key("start-error")
        .role("alert")
        .w_full()
        .gap(8.)
        .child(
            text(reason.to_owned())
                .font(k.ty.ui)
                .color(p.foreground)
                .wrap(),
        )
        .child(
            row()
                .flex_wrap()
                .gap(8.)
                .child(
                    crate::theme::secondary_button(k, "Check again", |b| {
                        b.disabled(busy).on_press(start::again)
                    })
                    .key("start-again")
                    .press_on_return(),
                )
                .child(
                    Button::new("Open Protection")
                        .variant(ButtonVariant::Ghost)
                        .control_size(ControlSize::Small)
                        .disabled(busy)
                        .on_press(|s: &mut Desktop| s.go(crate::Section::Agents))
                        .build(k)
                        .key("start-protection")
                        .press_on_return(),
                ),
        )
}

pub(super) fn choose_agent(s: &mut Desktop, id: &'static str) {
    let draft = &mut s.workspace.draft;
    draft.agent = Some(id);
    draft.question = None;
    s.workspace.menu = None;
}

/// The agent is only checked once the developer begins: an empty Workspace
/// starts nothing by being looked at.
fn armed(s: &Desktop) -> bool {
    let draft = &s.workspace.draft;
    draft.active
        || draft.starting
        || draft.text.focused
        || draft.agent.is_some()
        || !draft.text.text.is_empty()
}

/// A page that starts a chat is on screen.
pub(in crate::workspace) fn showing(s: &Desktop) -> bool {
    !s.closed
        && !s.in_setup
        && s.nav.current() == crate::Section::Workspace
        && conversation::current(s).is_none()
        && (s.workspace.draft.active || first_chat_visible(s))
}
/// Keeps the agent's check in step with the project and agent on screen.
pub(in crate::workspace) fn check(s: &mut Desktop) {
    let path = s.workspace.draft.project.clone();
    let known = path.and_then(|path| {
        rows_for_toolbar(s)
            .find(|r| eligible(r) && field(r, "project_root") == path)
            .map(|r| reference(r).to_owned())
    });
    start::follow(s, known, armed(s));
}
