//! One agent that Catalyst keeps its own copy of: its download and account.
use super::*;
use crate::theme::secondary_button;
use accounts::{Phase, cancel, phase, sign_in, toggle};
use rune::{TextStyle, text};
use rune_kit::TextInput;

pub(super) fn ready(p: Palette, k: &Kit) -> El {
    row()
        .w_full()
        .padding(17.)
        .items_center()
        .gap(12.)
        .radius(12.)
        .fill(p.tint_brand)
        .border(1., p.info.border)
        .child(
            rune::icon(k.glyph.check, 16.)
                .color(p.secondary_text)
                .a11y_hidden(),
        )
        .child(
            text("Everything’s ready to turn on.")
                .font(k.ty.ui)
                .color(p.secondary_text)
                .wrap(),
        )
}

fn unused(tool: &Value) -> Option<String> {
    let detected = &tool["detected"];
    if tool["installed"] == true || detected["verified"] == true {
        return None;
    }
    let mut detail = detected["path"]
        .as_str()
        .filter(|s| !s.is_empty())?
        .to_string();
    if let Some(reason) = detected["reason"].as_str().filter(|s| !s.is_empty()) {
        detail.push_str(": ");
        detail.push_str(reason);
        if !reason.ends_with(['.', '!', '?']) {
            detail.push('.');
        }
    }
    Some(detail)
}

fn dialog(
    k: &Kit,
    p: Palette,
    key: String,
    title: String,
    body: String,
    detail: String,
    layers: &mut Vec<El>,
) {
    let close = |s: &mut Desktop| s.setup.why = None;
    layers.push(crate::shell::modal(
        &key,
        title,
        480.,
        close,
        col()
            .w_full()
            .px(25.)
            .gap(12.)
            .shrink()
            .min_h(0.)
            .scroll(ScrollSpec {
                stick_bottom: false,
            })
            .child(text(body).font(k.ty.ui).color(p.secondary_text).wrap())
            .child(
                text(detail)
                    .font(k.ty.ui)
                    .color(p.secondary_text)
                    .wrap_anywhere(),
            ),
        row().w_full().px(25.).pt(20.).pb(25.).justify_end().child(
            Button::new("Done")
                .variant(ButtonVariant::Contrast)
                .on_press(close)
                .build(k)
                .key(key.clone())
                .autofocus()
                .press_on_return(),
        ),
        p,
    ));
}

fn status(tool: &Value, id: &str, p: Palette, k: &Kit) -> El {
    let rejected = unused(tool).is_some();
    let (line, ink) = if rejected {
        (format!("Can’t use the copy on this {DEVICE}"), p.warning.fg)
    } else if tool["installed"] != true {
        (format!("Not installed on this {DEVICE}"), p.muted)
    } else {
        match tool["sign_in"].as_str() {
            Some("signed_in") => ("Signed in · Ready".into(), p.success.fg),
            Some("signed_out") => ("Signed out".into(), p.warning.fg),
            _ => ("Can’t confirm sign-in".into(), p.warning.fg),
        }
    };
    let line = row()
        .items_center()
        .gap(6.)
        .child(el().size(6., 6.).radius(3.).fill(ink).a11y_hidden())
        .child(
            text(line)
                .font(k.ty.small.lh(18.))
                .color(ink)
                .shrink()
                .wrap(),
        );
    if !rejected {
        return line;
    }
    let provider = id.to_owned();
    line.child(label("·", 12., 400., p.muted).a11y_hidden())
        .child(
            Button::new("Why?")
                .variant(ButtonVariant::Ghost)
                .label_with(move |font, _| text("Why?").font(font).color(p.primary))
                .on_press(move |s: &mut Desktop| s.setup.why = Some(provider.clone()))
                .build(k)
                .px(0.)
                .h(20.)
                .key(format!("agent-why-{id}")),
        )
}

fn progress(id: &str, pct: u8, stopping: bool, p: Palette, k: &Kit) -> El {
    let provider = id.to_owned();
    let fraction = f32::from(pct.min(100)) / 100.;
    let heading = if stopping {
        "Cancelling…"
    } else if pct >= 100 {
        "Checking…"
    } else {
        "Downloading…"
    };
    let pct_label = format!("{pct}%");
    let progress = col()
        .w(112.)
        .gap(4.)
        .child(
            row()
                .w_full()
                .items_center()
                .role("status")
                .child(text(heading).font(k.ty.small.lh(18.)).color(p.muted))
                .child(el().grow(1.))
                .child(
                    text(pct_label.clone())
                        .font(k.ty.small.lh(18.))
                        .color(p.muted),
                ),
        )
        .child(
            row()
                .w_full()
                .h(8.)
                .radius(4.)
                .clip_rounded(4.)
                .fill(p.primary.alpha(0.2))
                .role("progressbar")
                .label(format!("Download {}", name(id)))
                .range_value(fraction.into(), 0., 1.)
                .a11y_value(pct_label)
                .child(el().w_frac(fraction).h(8.).fill(p.primary)),
        );
    row().gap(6.).items_center().child(progress).child(
        Button::new("×")
            .variant(ButtonVariant::Ghost)
            .control_size(ControlSize::Small)
            .label_with({
                let font = k.ty.ui_medium;
                move |_, ink| text("×").font(font).color(ink)
            })
            .disabled(stopping)
            .on_press(move |s: &mut Desktop| cancel(s, &provider))
            .build(k)
            .px(6.)
            .label(format!("Cancel {} download", name(id)))
            .help("Cancel download")
            .key(format!("agent-download-cancel-{id}")),
    )
}

/// The wait for an answer in the browser: a code to compare there, and the
/// page it is on.
pub(crate) fn browser_wait(url: Option<&str>, code: Option<&str>, p: Palette, k: &Kit) -> El {
    let mut browser = col().w_full().gap(12.);
    if let Some(code) = code {
        browser = browser.child(
            row().child(
                text(code.to_owned())
                    .font(TextStyle::new(30., 700.).mono().tracking(3.).lh(36.))
                    .color(p.foreground)
                    .px(25.)
                    .py(17.)
                    .border(1., p.input)
                    .border_dash(3., 3.)
                    .radius(12.)
                    .fill(p.sunken),
            ),
        );
    }
    browser = browser.child(
        row()
            .items_center()
            .gap(12.)
            .child(crate::shell::spinner(16., p.foreground))
            .child(
                text("Waiting for the sign-in in your browser…")
                    .font(k.ty.ui)
                    .color(p.foreground)
                    .shrink()
                    .wrap(),
            ),
    );
    browser.children(url.map(|url| {
        text(url.to_owned())
            .font(k.ty.mono.lh(18.))
            .color(p.muted)
            .wrap_anywhere()
    }))
}

pub(crate) fn waiting(s: &Desktop, id: &str, p: Palette, k: &Kit) -> El {
    let prompt = accounts::prompt(s, id);
    let browser = match &prompt {
        Some((url, code)) => {
            let shown = (id != "claude-code").then_some(url.as_str());
            browser_wait(shown, code.as_deref(), p, k)
        }
        None => row()
            .items_center()
            .gap(12.)
            .child(crate::shell::spinner(16., p.foreground))
            .child(
                text(format!("Starting {} sign-in…", name(id)))
                    .font(k.ty.ui)
                    .color(p.foreground),
            ),
    };
    let provider = id.to_owned();
    let page = prompt.map(|(url, _)| url).filter(|url| !url.is_empty());
    let browser_id = format!("browser-{id}");
    let mut panel = col().w_full().gap(8.).child(browser.mt(12.)).child(
        row()
            .flex_wrap()
            .gap(12.)
            .child(
                secondary_button(k, "Cancel", |b| {
                    b.on_press(move |s: &mut Desktop| cancel(s, &provider))
                })
                .key(format!("agent-sign-in-cancel-{id}")),
            )
            .child({
                let page = page.clone();
                secondary_button(k, "Open browser", |b| {
                    b.disabled(page.is_none())
                        .on_press_tx(move |s: &mut Desktop, tx| match &page {
                            Some(url) if s.owner.connected() => crate::owner::open_url(s, url, tx),
                            _ => s.setup.why = Some(browser_id.clone()),
                        })
                })
                .key(format!("agent-browser-{id}"))
            }),
    );
    if let Some(why) = s.owner.error("browser") {
        panel = panel.child(error("Couldn’t open the page", why, p, k));
    }
    if let Some(other) = accounts::wants_code(s, id) {
        panel = panel.child(code(s, id, &other, page.as_deref(), p, k));
    }
    panel
}

/// Claude may show a code to copy. It goes to the waiting sign-in and is
/// kept nowhere.
fn code(s: &Desktop, id: &str, other: &str, page: Option<&str>, p: Palette, k: &Kit) -> El {
    let key = accounts::login_key(id);
    if s.owner.error(&format!("{key}-code")).is_some() {
        return error(
            "Couldn’t submit the sign-in code",
            "Cancel, then sign in again to get a new code.",
            p,
            k,
        );
    }
    if s.setup.code.sent {
        return text("Finishing Claude Code sign-in…")
            .font(k.ty.ui)
            .color(p.muted)
            .role("status");
    }
    let fields = crate::theme::form_fields(k, p);
    let input = TextInput::new(&s.setup.code.text)
        .secure()
        .label("Claude sign-in code")
        .width(None)
        .height(36.)
        .on_edit(|s: &mut Desktop| &mut s.setup.code.text)
        .build(&fields)
        .fill(fields.c.bg_base)
        .w_full()
        .border(1., p.input)
        .key("agent-code");
    let submit = secondary_button(k, "Submit code", |b| {
        b.disabled(s.setup.code.text.text.trim().is_empty())
            .on_press(move |s: &mut Desktop| {
                let typed = std::mem::take(&mut s.setup.code);
                let code = typed.text.text.trim().to_owned();
                if !code.is_empty() {
                    s.setup.code.sent = true;
                    s.submit_code(&key, &code, |_, _| {})
                }
            })
    });
    let mut buttons = row().gap(12.).child(submit.key("agent-code-submit"));
    if !other.is_empty() && page != Some(other) {
        let url = other.to_owned();
        buttons = buttons.child(
            secondary_button(k, "Open code page", |b| {
                b.on_press_tx(move |s: &mut Desktop, tx| crate::owner::open_url(s, &url, tx))
            })
            .key("agent-code-page"),
        );
    }
    col()
        .w_full()
        .gap(8.)
        .child(
            text("Claude sign-in code")
                .font(k.ty.ui_medium)
                .color(p.foreground),
        )
        .child(input)
        .child(
            text("If Claude asks you to copy a code, paste it here.")
                .font(k.ty.ui)
                .color(p.muted)
                .wrap(),
        )
        .child(buttons)
}

pub(crate) fn error(title: impl Into<String>, message: &str, p: Palette, k: &Kit) -> El {
    let title: String = title.into();
    let title = (!title.is_empty()).then(|| {
        text(title)
            .font(k.ty.ui_medium.tracking(-0.35))
            .color(p.danger.fg)
            .wrap()
    });
    col()
        .w_full()
        .role("alert")
        .px(17.)
        .py(13.)
        .gap(2.)
        .radius(8.)
        .fill(p.error_surface)
        .children(title)
        .child(
            text(message.to_owned())
                .font(k.ty.ui)
                .color(p.danger.fg)
                .wrap_anywhere(),
        )
}

/// An agent's name, and the version it was found with.
pub(super) fn heading(title: &str, version: Option<&str>, p: Palette, k: &Kit) -> El {
    let chip = |version: &str| {
        text(version.to_owned())
            .font(k.ty.mono.lh(18.))
            .color(p.muted)
            .border(1., p.border)
            .fill(p.background)
            .radius(6.)
            .px(7.)
            .py(1.)
            .shrink()
            .wrap_anywhere()
    };
    row()
        .gap(8.)
        .items_center()
        .child(
            text(title.to_owned())
                .font(k.ty.ui_medium)
                .color(p.foreground),
        )
        .children(version.filter(|v| !v.is_empty()).map(chip))
}

pub(super) fn row_view(
    tool: &Value,
    d: &Discovery,
    s: &Desktop,
    p: Palette,
    k: &Kit,
    layers: &mut Vec<El>,
) -> El {
    let id = tool["provider"].as_str().unwrap_or_default();
    let title = name(id);
    let state = phase(s, id);
    let downloading = matches!(state, Phase::Downloading(_) | Phase::Stopping(_));
    let installed = tool["installed"] == true && !downloading;
    let provider = id.to_owned();
    let mut check_kit = k.clone();
    check_kit.c.border_weak = p.input;
    check_kit.radius.sm = 4.;
    let ticked = d.selected.contains(&provider);
    let check = Checkbox::new(ticked)
        .icon(k.glyph.check)
        .label(format!("Use with {title}"))
        .hide_label()
        .on_toggle(move |s: &mut Desktop| toggle(s, &provider))
        .build(&check_kit)
        .key(format!("agent-{id}"))
        .w(16.);
    let version = tool["runtime_version"].as_str().filter(|_| installed);
    let heading = heading(title, version, p, k);
    let mut info = col().grow(1.).shrink().min_w(0.).child(heading);
    if !downloading {
        info = info.child(status(tool, id, p, k).mt(2.));
    }
    if installed && tool["auth_mode"] == "api_key" {
        let guidance = format!(
            "{title} is signed in with an API key. To use your plan instead, sign in to {title} with your account."
        );
        info = info.child(text(guidance).font(k.ty.small).color(p.muted).wrap());
    }
    let mut line = row()
        .w_full()
        .px(18.)
        .py(12.)
        .items_center()
        .gap(14.)
        .child(check)
        .child(crate::marks::mark(id, k.dark));
    match state {
        Phase::Downloading(pct) => return line.child(info).child(progress(id, pct, false, p, k)),
        Phase::Stopping(pct) => return line.child(info).child(progress(id, pct, true, p, k)),
        Phase::DownloadFailed(msg) => info = info.child(error("Couldn’t download", &msg, p, k)),
        Phase::SigningIn => {
            browser(s, id, p, k, layers);
            info = info.child(waiting(s, id, p, k));
            return line.child(info).child(
                row()
                    .items_center()
                    .gap(4.)
                    .px(9.)
                    .py(3.)
                    .radius(12.)
                    .border(1., p.info.border)
                    .fill(p.info.bg)
                    .child(crate::shell::spinner(12., p.info.fg))
                    .child(
                        text("Signing in")
                            .font(k.ty.small_medium.lh(18.))
                            .color(p.info.fg),
                    ),
            );
        }
        Phase::SignInCancelled => {
            info = info.child(
                error(
                    format!("Couldn’t sign in to {title}"),
                    "The sign-in was canceled.",
                    p,
                    k,
                )
                .mt(12.),
            )
        }
        Phase::SignInFailed(msg) if msg.contains(" did not finish signing in (") => {
            let opened = s.setup.agent_details.as_deref() == Some(id);
            let provider = id.to_owned();
            let mut note = error(
                format!("{title} didn’t finish signing in"),
                "Try again.",
                p,
                k,
            )
            .mt(12.)
            .child(
                row().pt(2.).child(
                    crate::shell::disclosure("Details", opened, p, k, move |s| {
                        s.setup.agent_details = (!opened).then(|| provider.clone())
                    })
                    .key(format!("agent-details-{id}")),
                ),
            );
            if opened {
                note = note.child(
                    text(msg)
                        .font(k.ty.mono.lh(20.))
                        .color(p.danger.fg)
                        .wrap_anywhere(),
                );
            }
            info = info.child(note);
        }
        Phase::SignInFailed(msg) => {
            info = info.child(error(format!("Couldn’t sign in to {title}"), &msg, p, k).mt(12.))
        }
        Phase::Idle => {}
    }
    if s.setup.why.as_deref() == Some(id)
        && let Some(detail) = unused(tool)
    {
        dialog(
            k,
            p,
            format!("agent-why-done-{id}"),
            format!("Why can’t Catalyst use this copy of {title}?"),
            format!("We found {title}, but Catalyst can’t use this copy."),
            detail,
            layers,
        );
    }
    line = line.child(info);
    if installed && tool["sign_in"] != "signed_in" {
        let provider = id.to_owned();
        line = line.child(
            secondary_button(k, "Sign in…", |b| {
                b.on_press(move |s: &mut Desktop| {
                    s.setup.why = None;
                    sign_in(s, &provider);
                })
            })
            .w(112.)
            .label(format!("Sign in to {title}"))
            .help("Opens sign-in in your browser")
            .key(format!("agent-sign-in-{id}")),
        );
    }
    line
}

pub(crate) fn browser(s: &Desktop, id: &str, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    let title = name(id);
    if s.setup
        .why
        .as_deref()
        .and_then(|value| value.strip_prefix("browser-"))
        == Some(id)
    {
        dialog(
            k,
            p,
            format!("agent-browser-done-{id}"),
            format!("Sign in to {title}"),
            "Simulated sign-in. This page stays in the preview.".into(),
            accounts::prompt(s, id).unwrap_or_default().0,
            layers,
        );
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn only_unused_unverified_installs_offer_an_explanation() {
        for tool in [
            json!({"installed":true,"detected":{"path":"agent"}}),
            json!({"detected":{"path":"agent","verified":true}}),
            json!({"detected":{"path":""}}),
            json!({"detected":{"path":false}}),
        ] {
            assert_eq!(unused(&tool), None);
        }
        for reason in ["Not a binary", "Not a binary."] {
            assert_eq!(
                unused(&json!({"installed":false,"detected":{"path":"agent","reason":reason}}))
                    .as_deref(),
                Some("agent: Not a binary.")
            );
        }
    }

    #[test]
    fn simulated_prompts_only_show_device_code_for_muse() {
        assert_eq!(
            bundled::prompt("muse"),
            (
                "https://auth.example.test/device/".to_owned(),
                Some("LTRP-PDFR".to_owned())
            )
        );
        for agent in ["claude-code", "codex"] {
            assert_eq!(
                bundled::prompt(agent),
                (format!("https://auth.example.test/{agent}/authorize"), None)
            );
        }
    }
}
