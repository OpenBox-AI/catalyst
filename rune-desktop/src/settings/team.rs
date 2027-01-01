//! The plan comparison and the local, unsubmitted organization form.
use super::*;
use rune::TextEdit;
use rune_kit::TextInput;

#[derive(Default)]
pub(super) struct Draft {
    connecting: bool,
    missing_name: bool,
    /// No program here opens an email address.
    no_mail: bool,
    sign_in: bool,
    pub(super) self_hosted: bool,
    core: TextEdit,
    pub(super) organization: TextEdit,
    pub(super) server: TextEdit,
}

const CONTACT: &str = "mailto:contact@openbox.ai?subject=Upgrade%20to%20the%20Team%20plan";

fn close(s: &mut Desktop) {
    if s.owner.connected() {
        return crate::owner::organization::close(s);
    }
    s.settings.dismiss_dialog();
}

/// Continue on the sign-in form.
fn go_on(s: &mut Desktop) {
    let draft = &s.settings.team;
    let text = |edit: &TextEdit| edit.text.trim().to_owned();
    let (name, server, core) = (
        text(&draft.organization),
        text(&draft.server),
        text(&draft.core),
    );
    let own = draft.self_hosted.then_some((&*server, &*core));
    crate::owner::organization::sign_in(s, &name, own)
}

fn tile(index: usize, p: Palette) -> El {
    macro_rules! symbol {
        ($name:literal) => {{
            static ICON: rune::Icon =
                rune::Icon::svg($name, include_str!(concat!("../../assets/", $name, ".svg")));
            &ICON
        }};
    }
    let glyph = match index {
        0 => symbol!("shield-check"),
        1 => symbol!("user-check"),
        2 => symbol!("chart-column"),
        3 => symbol!("eye"),
        4 => symbol!("key-round"),
        _ => symbol!("layout-dashboard"),
    };
    col()
        .size(36., 36.)
        .radius(8.)
        .fill(p.info.bg)
        .center()
        .child(rune::icon(glyph, 18.).color(p.info.fg).a11y_hidden())
}

fn title(value: &str, size: f32, lh: f32, p: Palette) -> El {
    text(value.to_owned())
        .font(TextStyle::new(size, 600.).mono().lh(lh))
        .color(p.foreground)
        .role("heading")
}

pub(super) fn benefit_fill(p: Palette) -> rune::Color {
    crate::theme::over_opaque(p.sunken.alpha(0.4), p.card)
}

fn benefits(p: Palette, device: &str) -> El {
    let fill = benefit_fill(p);
    let dashboard = format!(
        "Administrators manage everything from the web. Each {device} keeps working if it goes offline."
    );
    let cards = [
        (
            "Team rules",
            "One set of rules for all your team’s projects, set by an administrator.",
            "They run alongside your personal rules. When the two disagree, the stricter one wins.",
        ),
        (
            "Team approvals",
            "Send approvals to a colleague who can decide.",
            "When an action needs a yes or no and you’re not the right person, a teammate answers it from their own Catalyst.",
        ),
        (
            "Team costs",
            "Compare usage across your team’s agents and projects.",
            "See which agents and projects use the most, so budgets don’t surprise anyone.",
        ),
        (
            "Team presence",
            "See what colleagues are working on, so two agents don’t edit the same thing.",
            "Catalyst warns you before your agent touches files a teammate’s agent is changing.",
        ),
        (
            "Team Vault",
            "Request a shared account without passing its password around.",
            "Your agent gets access for the task. Nobody copies the password into chat or a file.",
        ),
        (
            "One dashboard",
            "Your organization’s rules, approvals and history in one place.",
            dashboard.as_str(),
        ),
    ];
    let mut panel = col()
        .w_full()
        .gap(10.)
        .role("region")
        .label("What the Team plan adds")
        .key("team-benefits")
        .child(title("What Team adds", 14., 20., p));
    for (r, group) in cards.chunks(3).enumerate() {
        let mut line = row().w_full().gap(10.);
        for (c, &(name, summary, detail)) in group.iter().enumerate() {
            let words = col()
                .grow(1.)
                .min_w(0.)
                .shrink()
                .child(
                    text(name)
                        .font(TextStyle::new(14., 600.).lh(20.))
                        .color(p.foreground)
                        .wrap(),
                )
                .child(
                    text(summary)
                        .font(TextStyle::new(14., 400.).lh(20.))
                        .mt(2.)
                        .color(p.secondary_text)
                        .wrap(),
                )
                .child(
                    text(detail.to_owned())
                        .font(TextStyle::new(12., 400.).lh(18.))
                        .mt(4.)
                        .color(p.muted)
                        .wrap(),
                );
            line = line.child(
                row()
                    .w(0.)
                    .grow(1.)
                    .min_w(0.)
                    .padding(15.)
                    .gap(12.)
                    .radius(12.)
                    .border(1., p.border)
                    .fill(fill)
                    .child(tile(3 * r + c, p))
                    .child(words),
            );
        }
        panel = panel.child(line);
    }
    let mut steps = row().w_full().gap(16.);
    for (i, (title, body)) in [
        (
            "Contact the team".into(),
            "Email contact@openbox.ai. We set up your organization’s Team plan with you.".into(),
        ),
        (
            format!("Connect this {device}"),
            format!("Sign in with your organization. Your team’s rules download to this {device}."),
        ),
        (
            "Work as before".into(),
            "Catalyst checks your agents the same way, with your team’s rules added.".into(),
        ),
    ]
    .into_iter()
    .enumerate()
    {
        steps = steps.child(
            row()
                .w(0.)
                .grow(1.)
                .gap(10.)
                .child(
                    col()
                        .size(22., 22.)
                        .center()
                        .border(1., p.primary)
                        .radius(11.)
                        .child(label((i + 1).to_string(), 12., 600., p.primary)),
                )
                .child(
                    col()
                        .grow(1.)
                        .shrink()
                        .min_w(0.)
                        .child(label(title, 14., 600., p.foreground).h(20.).wrap())
                        .child(
                            text(body)
                                .font(TextStyle::new(12., 400.).lh(18.))
                                .mt(2.)
                                .color(p.muted)
                                .wrap(),
                        ),
                ),
        );
    }
    panel
        .child(title("How it works", 14., 20., p).mt(6.))
        .child(steps)
}

pub(super) fn validate(s: &mut Desktop) {
    let draft = &mut s.settings.team;
    draft.missing_name = draft.organization.text.trim().is_empty();
    if !draft.missing_name {
        draft.organization = TextEdit::new(draft.organization.text.trim().to_owned());
        draft.server = TextEdit::new(draft.server.text.trim().to_owned());
        draft.self_hosted =
            !draft.server.text.is_empty() && draft.server.text != "https://api.openbox.ai";
        draft.sign_in = true;
    }
}

fn form(s: &Desktop, p: Palette, k: &Kit) -> El {
    let draft = &s.settings.team;
    let fields = crate::theme::form_fields(k, p);
    let field_border = |edit: &TextEdit| if edit.focused { p.ring } else { p.input };
    let organization = TextInput::new(&draft.organization)
        .label("Organization name")
        .placeholder("acme.dev")
        .on_edit(|s: &mut Desktop| &mut s.settings.team.organization)
        .on_change(|s: &mut Desktop, _| s.settings.team.missing_name = false)
        .on_submit(|s: &mut Desktop, _| validate(s))
        .invalid(draft.missing_name)
        .height(36.)
        .width(None)
        .build(&fields)
        .border(
            1.,
            if draft.missing_name {
                p.destructive
            } else {
                field_border(&draft.organization)
            },
        )
        .w_full()
        .key("team-organization");
    let organization = if draft.missing_name && !draft.organization.focused {
        organization.outline(0., 0., p.danger.fg)
    } else {
        organization.autofocus()
    };
    let server = TextInput::new(&draft.server)
        .label("Server address (optional)")
        .placeholder("https://openbox.example.com")
        .on_edit(|s: &mut Desktop| &mut s.settings.team.server)
        .on_submit(|s: &mut Desktop, _| validate(s))
        .height(36.)
        .width(None)
        .build(&fields)
        .border(1., field_border(&draft.server))
        .w_full()
        .key("team-server");
    let instructions = "Sign in with your organization. Leave the server address blank unless your organization hosts OpenBox itself.";
    let mut name = col()
        .w_full()
        .gap(6.)
        .child(label("Organization name", 14., 600., p.foreground).h(20.))
        .child(organization);
    if draft.missing_name {
        name = name.child(
            text("Enter your organization’s name to connect.")
                .font(k.ty.small)
                .color(p.error_ink)
                .key("team-name-error")
                .role("alert"),
        );
    }
    col()
        .w_full()
        .role("region")
        .label("Connect your organization")
        .gap(14.)
        .padding(19.)
        .border(1., p.border)
        .radius(12.)
        .child(
            col()
                .gap(2.)
                .w_full()
                .child(title("Already on the Team plan?", 16., 24., p))
                .child(paragraph(p, instructions)),
        )
        .child(name)
        .child(
            col()
                .w_full()
                .gap(6.)
                .child(
                    row()
                        .gap(4.)
                        .child(label("Server address", 14., 600., p.foreground).h(20.))
                        .child(label("(optional)", 14., 400., p.muted)),
                )
                .child(server),
        )
}

pub(super) fn dialog(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    if s.settings.team.sign_in {
        layers.push(sign_in(s, p, k));
        return;
    }
    let device = device(s);
    let mut footer = row().items_center().gap(8.).w_full().flex_wrap();
    let content = if s.settings.team.connecting {
        footer = footer
            .child(el().grow(1.))
            .child(
                Button::new("Back")
                    .variant(ButtonVariant::Ghost)
                    .on_press(|s: &mut Desktop| s.settings.team.connecting = false)
                    .build(k)
                    .key("team-back")
                    .size(65., 36.)
                    .press_on_return(),
            )
            .child(
                primary(k, "Connect", validate)
                    .key("team-connect")
                    .size(89., 36.)
                    .press_on_return(),
            );
        form(s, p, k)
    } else {
        footer = footer
            .child(label("Already on the Team plan?", 14., 400., p.muted))
            .child(
                Button::new("Connect your organization")
                    .variant(ButtonVariant::Ghost)
                    .label_with(move |_, _| {
                        text("Connect your organization")
                            .font(TextStyle::new(14., 500.).lh(20.))
                            .color(p.primary)
                    })
                    .on_press(|s: &mut Desktop| s.settings.team.connecting = true)
                    .build(k)
                    .px(0.)
                    .h(20.)
                    .key("team-connect-intro")
                    .press_on_return(),
            )
            .child(el().grow(1.))
            .child(
                Button::new("Stay on Personal")
                    .variant(ButtonVariant::Ghost)
                    .on_press(close)
                    .build(k)
                    .key("team-stay")
                    .press_on_return(),
            )
            .child(
                Button::new("Contact the team")
                    .variant(ButtonVariant::Contrast)
                    .on_press_tx(|s: &mut Desktop, tx| {
                        s.settings.team.no_mail = tx.open_url(CONTACT).is_err()
                    })
                    .build(k)
                    .key("team-contact"),
            );
        let mut all = col().w_full().gap(10.).child(benefits(p, device));
        if s.settings.team.no_mail {
            all = all.child(crate::shell::error_note(
                "Catalyst couldn’t open your email app. Write to contact@openbox.ai.",
                p,
                k,
            ));
        }
        all
    };
    let current =
        format!("· Security Check and personal rules, free. Your history stays on this {device}.");
    let banner = row()
        .w_full()
        .gap(4.)
        .items_center()
        .fill(p.sunken)
        .radius(10.)
        .px(14.)
        .py(10.)
        .child(label("Personal", 14., 600., p.foreground))
        .child(paragraph(p, &current).grow(1.).shrink())
        .child(
            row()
                .border(1., p.neutral.border)
                .fill(p.neutral.bg)
                .radius(12.)
                .px(9.)
                .h(24.)
                .center()
                .child(text("Current").font(k.ty.small_medium).color(p.neutral.fg)),
        );
    let heading = "Upgrade to the Team plan";
    let description = "Everything in Personal stays. Team adds shared rules, approvals and visibility across your organization.";
    let content = col()
        .w_full()
        .gap(16.)
        .px(29.)
        .py(25.)
        .child(
            col()
                .w_full()
                .gap(4.)
                .child(title(heading, 20., 30., p))
                .child(paragraph(p, description)),
        )
        .child(banner)
        .child(content)
        .child(footer);
    let panel = col()
        .w_full()
        .max_w(980.)
        .min_h(0.)
        .shrink()
        .role("dialog")
        .label(heading)
        .modal(false, close)
        .radius(16.)
        .fill(p.card)
        .border(1., p.border)
        .shadow(8., 18., rune::Color::BLACK.alpha(0.1))
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .child(content);
    layers.push(super::dialog_layer(panel, p));
}

fn sign_in(s: &Desktop, p: Palette, k: &Kit) -> El {
    let draft = &s.settings.team;
    let field = |name: &str, input: El| {
        col()
            .gap(6.)
            .w_full()
            .child(label(name, 14., 600., p.foreground))
            .child(input)
    };
    let heading = "Connect your organization";
    let mut content = col()
        .w_full()
        .padding(25.)
        .gap(16.)
        .child(title(heading, 18., 28., p));
    if !draft.self_hosted {
        content = content.child(field(
            "Organization",
            TextInput::new(&draft.organization)
                .label("Organization")
                .placeholder("acme")
                .on_edit(|s: &mut Desktop| &mut s.settings.team.organization)
                .width(None)
                .height(36.)
                .build(k)
                .key("signin-org")
                .w_full()
                .autofocus(),
        ));
    }
    content = content.child(
        rune_kit::Checkbox::new(draft.self_hosted)
            .icon(k.glyph.check)
            .label("Self-hosted")
            .on_toggle(|s: &mut Desktop| s.settings.team.self_hosted = !s.settings.team.self_hosted)
            .build(k)
            .key("signin-self-hosted"),
    );
    if draft.self_hosted {
        content = content
            .child(field(
                "Dashboard address",
                TextInput::new(&draft.server)
                    .label("Dashboard address")
                    .placeholder("https://openbox.example.com")
                    .on_edit(|s: &mut Desktop| &mut s.settings.team.server)
                    .width(None)
                    .height(36.)
                    .build(k)
                    .w_full()
                    .key("signin-dashboard"),
            ))
            .child(field(
                "Data address",
                TextInput::new(&draft.core)
                    .label("Data address")
                    .placeholder("https://core.openbox.example.com")
                    .on_edit(|s: &mut Desktop| &mut s.settings.team.core)
                    .width(None)
                    .height(36.)
                    .build(k)
                    .w_full()
                    .key("signin-data"),
            ));
    }
    let owns = s.owner.connected();
    let busy = crate::owner::organization::signing(s);
    if !owns {
        content = content.child(paragraph(
            p,
            s.why_off("Sign-in is unavailable in this Rune build. Cancel clears these fields."),
        ));
    } else if let Some(why) = crate::owner::organization::problem(s) {
        content = content
            .child(crate::shell::error_note(why, p, k))
            .child(paragraph(
                p,
                "Your agents, rules and sharing settings are unchanged.",
            ));
    }
    let filled = |edit: &TextEdit| !edit.text.trim().is_empty();
    let ready = if draft.self_hosted {
        filled(&draft.server) && filled(&draft.core)
    } else {
        filled(&draft.organization)
    };
    let next = if owns {
        Button::new("Continue")
            .variant(ButtonVariant::Contrast)
            .disabled(busy || !ready)
            .on_press(go_on)
            .build(k)
            .key("signin-continue")
    } else {
        unavailable(s, k, "Continue")
    };
    content = content.child(
        row()
            .w_full()
            .gap(8.)
            .justify_end()
            .child(action(k, "Cancel", close).key("signin-cancel"))
            .child(next),
    );
    super::dialog_layer(
        col()
            .role("dialog")
            .label(heading)
            .modal_trap()
            .w_full()
            .max_w(480.)
            .shrink()
            .min_h(0.)
            .radius(16.)
            .border(1., p.border)
            .fill(p.card)
            .scroll(ScrollSpec {
                stick_bottom: false,
            })
            .child(content),
        p,
    )
}
