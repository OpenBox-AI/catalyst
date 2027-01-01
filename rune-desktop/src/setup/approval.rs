use super::*;

pub(super) fn names(selected: &[String]) -> String {
    match selected.split_last() {
        None => "the agents you choose".into(),
        Some((last, [])) => name(last).into(),
        Some((last, rest)) => {
            let first = rest
                .iter()
                .map(|id| name(id))
                .collect::<Vec<_>>()
                .join(", ");
            format!("{first} and {}", name(last))
        }
    }
}

fn link(k: &Kit, p: Palette, title: String, action: fn(&mut Desktop)) -> El {
    Button::new(title.clone())
        .variant(ButtonVariant::Ghost)
        .label_with(move |font, _| rune::text(title).font(font).color(p.primary))
        .on_press(action)
        .build(k)
        .px(0.)
        .h(20.)
        .press_on_return()
}

pub(super) fn primary(
    k: &Kit,
    p: Palette,
    title: &'static str,
    disabled: bool,
    action: fn(&mut Desktop),
) -> El {
    Button::new(title)
        .variant(ButtonVariant::Ghost)
        .control_size(ControlSize::Large)
        .label_with(move |font, _| rune::text(title).font(font).color(p.primary_text))
        .disabled(disabled)
        .on_press(action)
        .build(k)
        .fill(p.primary)
        .hover_fill(p.primary.alpha(0.9))
        .press_on_return()
}

pub(super) fn approval(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    d: &Discovery,
    mut content: El,
    footer: El,
) -> (El, El) {
    let agents = names(&d.selected);
    let explanation = format!(
        "Catalyst installs a background service and connects it to {agents}. Checks continue when you close the app."
    );
    content = content.child(
        rune::text(explanation)
            .font(rune::TextStyle::new(14., 400.).lh(20.))
            .color(p.secondary_text)
            .wrap(),
    );
    if live::active(s) {
        content = content.children(live::check_note(s, p, k));
        if let Some(message) = s.owner.error("setup") {
            content = content.child(bundled_row::error("Setup couldn’t start", message, p, k));
        }
    } else if !s.is_preview_setup() {
        content = content.child(
            label(
                "Activation requires the signed setup service. Nothing was installed.",
                14.,
                500.,
                p.warning.fg,
            )
            .wrap(),
        );
    }
    content = content.child(
        row().child(
            link(k, p, format!("What changes on this {DEVICE}?"), |s| {
                s.setup.changes = true
            })
            .key("setup-changes")
            .expanded(s.setup.changes),
        ),
    );
    if live::sharing(s) {
        content = content.child(
            label(crate::disclosures::ANALYTICS_NOTICE, 12., 400., p.muted)
                .font(k.ty.small.lh(18.))
                .wrap(),
        );
    }
    let footer = footer
        .child(
            Button::new("Decline")
                .variant(ButtonVariant::Ghost)
                .on_press(|s: &mut Desktop| {
                    s.setup.step = Step::Declined;
                    s.setup.changes = false;
                })
                .build(k)
                .key("setup-decline"),
        )
        .child(el().grow(1.))
        .child(primary(k, p, "Continue", !can_activate(s), activate).key("setup-continue"));
    (content, footer)
}

/// What turning on puts on this computer, and what it leaves alone.
pub(super) fn what_changes(agents: &str, p: Palette, k: &Kit) -> El {
    let path = if cfg!(windows) {
        r"C:\Program Files\OpenBox\openbox.exe"
    } else {
        "/Library/Application Support/OpenBox/bin/openbox"
    };
    let mut card = col()
        .w_full()
        .border(1., p.border)
        .fill(p.card)
        .padding(1.)
        .radius(12.)
        .role("region")
        .label("What turning on changes");
    for (icon, title, desc) in [
        (
            Some("shield"),
            "A background helper".to_owned(),
            format!("Runs Catalyst’s checks. Details: {path}"),
        ),
        (
            Some("lock"),
            format!("A setting in {} so Catalyst sees each action", agents),
            "Only an administrator can change it.".into(),
        ),
        (
            Some("check"),
            "An approval prompt".into(),
            "Asks you before a held action goes ahead.".into(),
        ),
        (
            None,
            "Your agents’ own settings".into(),
            "Kept as they are. Catalyst adds its checks beside them.".into(),
        ),
    ] {
        let mut entry = row().w_full().gap(16.).items_center().px(24.).py(16.);
        if let Some(icon) = icon {
            entry = entry.child(crate::shell::icon_tile(icon, p));
        }
        card = card
            .child(
                entry.child(
                    col()
                        .grow(1.)
                        .shrink()
                        .min_w(0.)
                        .gap(2.)
                        .child(
                            rune::text(title)
                                .font(k.ty.ui_medium)
                                .color(p.foreground)
                                .wrap(),
                        )
                        .child(
                            rune::text(desc)
                                .font(k.ty.small.lh(18.))
                                .color(p.muted)
                                .wrap_anywhere(),
                        ),
                ),
            )
            .child(el().w_full().h(1.).fill(p.border));
    }
    card.child(
        rune::text("You can remove it from Settings › General.")
            .font(k.ty.small.lh(18.))
            .color(p.muted)
            .px(24.)
            .py(16.)
            .wrap(),
    )
}

pub(super) fn changes(d: &Discovery, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    let card = what_changes(&names(&d.selected), p, k);
    let close = |s: &mut Desktop| s.setup.changes = false;
    layers.push(crate::shell::modal(
        "setup-what-changes",
        format!("What changes on this {DEVICE}?"),
        480.,
        close,
        col()
            .px(25.)
            .w_full()
            .min_h(0.)
            .shrink()
            .scroll(ScrollSpec {
                stick_bottom: false,
            })
            .child(card),
        row().w_full().px(25.).pt(20.).pb(25.).justify_end().child(
            Button::new("Done")
                .variant(ButtonVariant::Contrast)
                .on_press(close)
                .build(k)
                .key("setup-changes-done")
                .autofocus()
                .press_on_return(),
        ),
        p,
    ));
}

pub(super) fn paragraph(p: Palette, text: impl Into<String>) -> El {
    rune::text(text.into())
        .font(rune::TextStyle::new(14., 400.).lh(22.75))
        .color(p.secondary_text)
        .wrap()
}

pub(super) fn callout(p: Palette, icon: El, warning: bool, body: El) -> El {
    row()
        .w_full()
        .items_start()
        .gap(12.)
        .padding(17.)
        .radius(12.)
        .fill(if warning { p.warning_surface } else { p.sunken })
        .border(1., if warning { p.warning.border } else { p.border })
        .child(icon.mt(2.).a11y_hidden())
        .child(body.grow(1.).shrink().min_w(0.))
}

const CANCELLED: &str = if cfg!(windows) {
    "Catalyst needs an administrator’s approval once, so agents can’t switch its checks off."
} else {
    "Catalyst needs an administrator’s password once, so agents can’t switch its checks off."
};

pub(super) fn declined(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    d: &Discovery,
    mut content: El,
    footer: El,
) -> (El, El) {
    let rejected = s.setup.step == Step::Rejected;
    if live::nothing_enabled(s) {
        content = content.child(callout(
            p,
            rune::icon(k.glyph.lock, 16.).color(p.secondary_text),
            true,
            paragraph(p, "No background checks were enabled."),
        ));
    }
    if rejected && live::active(s) {
        content = live::why(s, content, p, k);
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if rejected && !live::active(s) {
        content = content.child(failure(s, p, k, Some(&d.selected)));
    }
    #[cfg(not(any(test, feature = "fixture-preview")))]
    let _ = d;
    if s.setup.help {
        let advice = "If this account isn’t an administrator, ask one to approve the prompt, or ask IT to deploy Catalyst for you. You can remove everything later in Settings.";
        let help = col()
            .gap(4.)
            .child(paragraph(p, CANCELLED))
            .child(paragraph(p, advice));
        content = content.child(
            callout(
                p,
                crate::branding::icon("Help", p.secondary_text),
                false,
                help,
            )
            .role("region")
            .label("Get help"),
        );
    }
    let footer = footer
        .child(
            Button::new("Back to agents")
                .variant(ButtonVariant::Ghost)
                .on_press(|s: &mut Desktop| leave_declined(s, Step::Agents))
                .build(k)
                .key("setup-back-agents"),
        )
        .child(
            link(k, p, "Get help".into(), |s| s.setup.help = !s.setup.help)
                .key("setup-decline-help")
                .expanded(s.setup.help),
        )
        .child(el().grow(1.))
        .child(
            primary(
                k,
                p,
                if rejected {
                    "Ask for approval again"
                } else {
                    "Try again"
                },
                false,
                |s| leave_declined(s, Step::Approval),
            )
            .key("setup-retry"),
        );
    (content, footer)
}

fn leave_declined(s: &mut Desktop, next: Step) {
    s.setup.step = next;
    s.setup.help = false;
    s.setup.admin_details = false;
    s.setup.admin_copied = false;
}

#[cfg(any(test, feature = "fixture-preview"))]
pub(super) fn signature_failure(s: &Desktop, p: Palette, k: &Kit) -> El {
    failure(s, p, k, None)
}

/// Why the administrator step did not finish.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum Kind {
    Cancelled,
    NotAdmin,
    EngineSignature,
    ApplyFailed,
    Failed,
}
impl Kind {
    pub(super) fn named(name: &str) -> Self {
        match name {
            "cancelled" => Self::Cancelled,
            "not_admin" => Self::NotAdmin,
            "engine_signature" => Self::EngineSignature,
            "apply_failed" => Self::ApplyFailed,
            _ => Self::Failed,
        }
    }
    /// Read from the raw text of a message that names no kind.
    pub(super) fn of(detail: &str) -> Self {
        let says = |words: &[&str]| words.iter().any(|word| detail.contains(word));
        if says(&[
            "(-128)",
            "prompt was cancelled",
            "closed the administrator prompt",
            "was declined",
        ]) {
            Self::Cancelled
        } else if says(&["(-60005)", "(-60007)"]) {
            Self::NotAdmin
        } else if says(&[
            "hardened runtime",
            "refusing the engine",
            "does not satisfy",
            "code object is not signed",
            "invalid signature",
            "cannot install its engine",
        ]) {
            Self::EngineSignature
        } else {
            Self::ApplyFailed
        }
    }
    fn code(self) -> &'static str {
        match self {
            Self::Cancelled => "OBX-ADMIN-CANCELLED",
            Self::NotAdmin => "OBX-ADMIN-NOT-ADMIN",
            Self::EngineSignature => "OBX-ENGINE-SIGNATURE",
            Self::ApplyFailed => "OBX-ADMIN-APPLY",
            Self::Failed => "OBX-ADMIN-START",
        }
    }
    /// What happened, what it means and what to do.
    fn words(self) -> (&'static str, String, &'static str) {
        const AGAIN: &str = "Try again. If it happens again, choose Help › Send feedback… and include the technical details.";
        match self {
            Self::Cancelled => (
                if cfg!(windows) {
                    "The administrator prompt was closed"
                } else {
                    "The password prompt was closed"
                },
                CANCELLED.into(),
                "Start setup again when you’re ready.",
            ),
            Self::NotAdmin => (
                "This account can’t approve the install",
                format!(
                    "Setting up Catalyst needs an administrator account, and this one isn’t. Ask whoever manages this {DEVICE}."
                ),
                "Ask an administrator to enter their name and password at the prompt, or ask IT to deploy Catalyst for you.",
            ),
            Self::EngineSignature => (
                "This copy of Catalyst can’t finish setup",
                format!(
                    "This download of Catalyst is damaged. Download it again from openbox.ai. (Your {DEVICE} is fine.)"
                ),
                "Download the latest Catalyst, then open setup again. Your choices so far are kept.",
            ),
            Self::ApplyFailed => (
                "Catalyst’s checks couldn’t be installed",
                "The administrator step didn’t finish. Try again.".into(),
                AGAIN,
            ),
            Self::Failed => (
                "The administrator step couldn’t start",
                "Catalyst couldn’t prepare the install.".into(),
                AGAIN,
            ),
        }
    }
}

// These are the two rollback outcomes of the browser simulator. Neither
// outcome is evidence about a native install or a partially applied change.
#[cfg(any(test, feature = "fixture-preview"))]
fn failure(s: &Desktop, p: Palette, k: &Kit, cancelled: Option<&[String]>) -> El {
    let (kind, detail) = match cancelled {
        Some(ids) if cfg!(windows) => (
            Kind::Cancelled,
            format!(
                "the administrator step was declined, so OpenBox's hooks were not installed for {}. Nothing was changed; anything installed before keeps working. Run the same command again to retry",
                ids.join(", ")
            ),
        ),
        Some(_) => (
            Kind::Cancelled,
            "The administrator prompt was cancelled, so this administrator step changed nothing."
                .to_owned(),
        ),
        None => (
            Kind::EngineSignature,
            if cfg!(windows) {
                "this copy of OpenBox cannot install its engine: the Windows signature is invalid. Nothing was changed"
            } else {
                "this copy of OpenBox cannot install its engine: /Applications/OpenBox.app/Contents/MacOS/openbox is not signed with the hardened runtime (codesign -o runtime). Nothing was changed"
            }
            .to_owned(),
        ),
    };
    admin_failure(s, p, k, kind, &detail, false)
}

/// An administrator step that did not finish: what happened, whether anything
/// changed and what to do. Its raw text waits behind a button.
pub(super) fn admin_failure(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    kind: Kind,
    detail: &str,
    changed: bool,
) -> El {
    let (title, body, next) = kind.words();
    let code = kind.code();
    let changes = if changed {
        "Some changes may already be in place. Try again to finish.".to_owned()
    } else {
        format!("The administrator step made no changes on your {DEVICE}.")
    };
    let text = col()
        .gap(4.)
        .child(crate::pages::alert_title(title, p).mb(-2.))
        .child(paragraph(p, body))
        .child(paragraph(p, changes))
        .child(paragraph(p, next));
    let open = s.setup.admin_details;
    let mut panel = col().w_full().gap(12.).role("alert").child(callout(
        p,
        rune::icon(k.glyph.lock, 16.).color(p.secondary_text),
        kind != Kind::Cancelled,
        text,
    ));
    if detail.is_empty() {
        return panel;
    }
    panel = panel.child(
        row().child(
            Button::new(if open {
                "Hide technical details"
            } else {
                "Show technical details"
            })
            .variant(ButtonVariant::Ghost)
            .on_press(|s: &mut Desktop| s.setup.admin_details = !s.setup.admin_details)
            .build(k)
            .key("setup-admin-details")
            .expanded(open),
        ),
    );
    if open {
        let report = format!("{code}\n{detail}");
        let copy = crate::theme::secondary_button(
            k,
            if s.setup.admin_copied {
                "Copied"
            } else {
                "Copy details"
            },
            |b| {
                b.on_press_tx(move |_: &mut Desktop, tx| {
                    tx.copy_then(report.clone(), move |s: &mut Desktop, result, _| {
                        if s.setup.admin_details {
                            s.setup.admin_copied = result.is_ok();
                        }
                    });
                })
            },
        );
        panel = panel.child(
            col()
                .w_full()
                .gap(8.)
                .padding(12.)
                .radius(8.)
                .fill(p.sunken)
                .child(
                    rune::text(detail.to_owned())
                        .font(k.ty.mono)
                        .color(p.foreground)
                        .wrap_anywhere(),
                )
                .child(
                    row()
                        .items_center()
                        .gap(12.)
                        .child(rune::text(code).font(k.ty.mono).color(p.muted))
                        .child(copy.key("setup-copy-details")),
                ),
        );
    }
    panel
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn approval_names_match_the_selection() {
        let agents = ["claude-code", "codex", "muse", "future"].map(String::from);
        assert_eq!(names(&agents[..1]), "Claude Code");
        assert_eq!(names(&agents[..2]), "Claude Code and Codex");
        assert_eq!(names(&agents[..3]), "Claude Code, Codex and Muse Code");
        assert_eq!(names(&agents), "Claude Code, Codex, Muse Code and future");
    }

    #[test]
    fn closing_the_prompt_keeps_details_private_until_requested() {
        let mut s = Desktop::default();
        s.setup.step = Step::Rejected;
        s.docs.insert(
            "setup",
            serde_json::json!({"tools":[],"checker_options":[]}),
        );
        let mut rt = rune::Runtime::new(
            s,
            |s, _| super::super::view(s, Palette::new(false), &crate::theme::kit(false)),
            (960., 680.),
            rune::Env::new(false, 1.),
        );
        rt.frame(0.);
        assert!(rt.find("setup-copy-details").is_none());
        for key in ["setup-admin-details", "setup-retry"] {
            let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            rt.frame(1. / 60.);
            rt.settle_all();
            rt.frame(0.);
            if key == "setup-admin-details" {
                assert!(rt.find("setup-copy-details").is_some());
            }
        }
        assert!(rt.state.setup.step == Step::Approval);
        assert!(!rt.state.setup.admin_details);
        assert_eq!(rt.state.generation, 0);
    }
}
