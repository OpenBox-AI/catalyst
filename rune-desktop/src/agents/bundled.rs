//! Browser-recorded accounts after onboarding, rendered in the Agents card.
use super::*;
use crate::setup::{
    bundled::Phase,
    bundled_row::{error, waiting},
};

fn control(k: &Kit, id: &str, title: &str, key: &str, apply: fn(&mut Desktop, &str)) -> El {
    let provider = id.to_owned();
    action(k, title, move |s| apply(s, &provider)).key(format!("{key}-{id}"))
}

fn account_badge(p: Palette, k: &Kit, t: &Value, signing: bool) -> El {
    let id = word(&t["provider"]);
    let signed_in = t["sign_in"] == "signed_in";
    let (caption, fg, bg, edge) = if signing {
        ("Signing in", p.info.fg, p.info.bg, p.info.border)
    } else if signed_in {
        ("Signed in", p.success.fg, p.success.bg, p.success.border)
    } else {
        (
            if t["sign_in"] == "signed_out" {
                "Signed out"
            } else {
                "Can’t confirm sign-in"
            },
            p.warning.fg,
            p.warning.bg,
            p.warning.border,
        )
    };
    let mark = if signing {
        crate::shell::spinner(12., fg)
    } else {
        el().size(6., 6.).radius(3.).fill(fg).a11y_hidden()
    };
    let chip = row()
        .h(24.)
        .items_center()
        .gap(4.)
        .px(9.)
        .radius(12.)
        .fill(bg)
        .border(1., edge)
        .child(mark)
        .child(text(caption).font(k.ty.small_medium).color(fg));
    if signing || signed_in {
        return chip;
    }
    row().gap(12.).items_center().child(chip).child(
        control(k, id, "Sign in…", "sign-in", account::sign_in)
            .label(format!("Sign in to {}", provider(id))),
    )
}

fn description(s: &Desktop, t: &Value, installed: bool) -> String {
    let id = word(&t["provider"]);
    if !installed {
        return match account::size(s, id) {
            Some(n) if n >= 1_000_000_000 => format!("{:.1} GB", n as f64 / 1e9),
            Some(n) if n > 0 => format!("{} MB", (n + 500_000) / 1_000_000),
            _ => "Download required".into(),
        };
    }
    let version = word(&t["runtime_version"]);
    if t["runtime_source"] == "external-verified" {
        let suffix = if version.is_empty() {
            String::new()
        } else {
            format!(" {version}")
        };
        format!(
            "Using your installed {}{suffix}, signed by its publisher and verified by Catalyst.",
            provider(id)
        )
    } else {
        version.into()
    }
}

fn progress(k: &Kit, p: Palette, id: &str, pct: u8) -> El {
    let label = if pct >= 100 {
        "Checking download…"
    } else {
        "Downloading…"
    };
    let value = format!("{pct}%");
    let fraction = f32::from(pct.min(100)) / 100.;
    let meter = col()
        .grow(1.)
        .shrink()
        .min_w(0.)
        .gap(8.)
        .child(
            row()
                .w_full()
                .role("status")
                .child(text(label).font(k.ty.small).color(p.muted))
                .child(el().grow(1.))
                .child(text(value.clone()).font(k.ty.small).color(p.muted)),
        )
        .child(
            row()
                .w_full()
                .h(8.)
                .radius(4.)
                .clip_rounded(4.)
                .fill(p.primary.alpha(0.2))
                .role("progressbar")
                .label(format!("Download {}", provider(id)))
                .range_value(fraction.into(), 0., 1.)
                .a11y_value(value)
                .child(el().w_frac(fraction).h(8.).fill(p.primary)),
        );
    row()
        .w_full()
        .mt(12.)
        .gap(12.)
        .items_center()
        .child(meter)
        .child(
            control(k, id, "Cancel", "agent-download-cancel", account::cancel)
                .label(format!("Cancel {} download", provider(id))),
        )
}

fn note(k: &Kit, p: Palette, value: String) -> El {
    text(value).font(k.ty.small.lh(18.)).color(p.muted).wrap()
}

fn extra(s: &Desktop, t: &Value, k: &Kit, p: Palette, device: &str) -> El {
    let id = word(&t["provider"]);
    let signed_in = t["sign_in"] == "signed_in";
    let governed = t["governed"] == true;
    let mut extra = col().w_full().mt(8.).gap(8.);
    if governed {
        let summary = facts(s, t, device);
        if !summary.is_empty() {
            extra = extra.child(note(k, p, summary));
        }
    }
    let mut buttons = row().w_full().items_center().flex_wrap().gap(8.);
    if signed_in {
        if !governed {
            buttons = buttons.child(control(k, id, "Set up", "setup", account::set_up));
        }
        buttons = buttons.child(control(
            k,
            id,
            "Check model",
            "check-model",
            account::check_model,
        ));
    }
    if governed {
        buttons = buttons.child(control(
            k,
            id,
            "Open in Workspace",
            "workspace",
            account::workspace,
        ));
    }
    if t["selected"] == true {
        buttons = buttons.child(control(k, id, "Settings", "settings", settings_for));
    }
    extra.child(buttons)
}

fn sign_in_error(s: &Desktop, id: &str, message: &str, p: Palette, k: &Kit) -> El {
    let name = provider(id);
    if !message.contains(" did not finish signing in (") {
        return error(format!("Couldn’t sign in to {name}"), message, p, k);
    }
    let open = s.setup.agent_details.as_deref() == Some(id);
    let target = id.to_owned();
    let mut panel = error(
        format!("{name} didn’t finish signing in"),
        "Try again.",
        p,
        k,
    )
    .child(
        row().pt(2.).child(
            crate::shell::disclosure("Details", open, p, k, move |s| {
                s.setup.agent_details = (!open).then(|| target.clone())
            })
            .key(format!("agent-details-{id}")),
        ),
    );
    if open {
        panel = panel.child(
            text(message.to_owned())
                .font(k.ty.mono.lh(20.))
                .color(p.danger.fg)
                .wrap_anywhere(),
        );
    }
    panel
}

pub(super) fn row_view(s: &Desktop, t: &Value, p: Palette, k: &Kit, device: &str) -> El {
    let id = word(&t["provider"]);
    let name = provider(id);
    let phase = account::phase(s, id);
    let downloading = matches!(phase, Phase::Downloading(_));
    let installed = t["installed"] == true && !downloading;
    let state = badge(
        t["governed"] == true,
        super::hooks_wait(t),
        document(s, "status")["protection_lifecycle"].as_str(),
    );
    let mut info = col().grow(1.).shrink().min_w(0.).child(
        text(name.to_owned())
            .font(k.ty.ui_medium)
            .color(p.foreground)
            .wrap(),
    );
    let description = description(s, t, installed);
    if !description.is_empty() {
        info = info.child(note(k, p, description).mt(2.));
    }
    if installed && t["auth_mode"] == "api_key" {
        let message = format!(
            "{name} is signed in with an API key. To use your plan instead, sign in to {name} with your account."
        );
        info = info.child(note(k, p, message));
    }
    match &phase {
        Phase::Downloading(pct) | Phase::Stopping(pct) => {
            info = info.child(progress(k, p, id, *pct))
        }
        Phase::DownloadFailed(message) => {
            info = info.child(error("Couldn’t download", message, p, k))
        }
        Phase::SigningIn => info = info.child(waiting(s, id, p, k)),
        Phase::SignInFailed(message) => {
            info = info.child(sign_in_error(s, id, message, p, k).mt(12.))
        }
        Phase::SignInCancelled => {
            info = info.child(sign_in_error(s, id, "The sign-in was canceled.", p, k).mt(12.))
        }
        Phase::Idle => {}
    }
    if installed {
        info = info.child(extra(s, t, k, p, device));
    }
    info = info.child(row().mt(6.).child(pill(p, state)));
    let mut body = row()
        .w_full()
        .px(24.)
        .py(16.)
        .items_center()
        .gap(16.)
        .child(marks::mark(id, k.dark))
        .child(info);
    if installed {
        body = body.child(account_badge(p, k, t, matches!(phase, Phase::SigningIn)));
    } else if !downloading {
        let caption = if matches!(phase, Phase::DownloadFailed(_)) {
            "Retry"
        } else {
            "Download"
        };
        body = body.child(
            control(k, id, caption, "download", account::download)
                .label(format!("{caption} {name}")),
        );
    }
    col().w_full().child(line(p)).child(body)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn account_actions_follow_install_sign_in_and_protection_independently() {
        for (tool, expected) in [
            (json!({"installed":false}), vec!["download"]),
            (
                json!({"installed":true,"sign_in":"signed_out"}),
                vec!["sign-in"],
            ),
            (
                json!({"installed":true,"sign_in":"signed_in"}),
                vec!["setup", "check-model"],
            ),
            (
                json!({"installed":true,"sign_in":"signed_in","governed":true,"selected":true}),
                vec!["check-model", "workspace", "settings"],
            ),
            (
                json!({"installed":true,"sign_in":"signed_out","governed":true,"selected":true}),
                vec!["sign-in", "workspace", "settings"],
            ),
        ] {
            let mut s = Desktop::default();
            let mut tool = tool;
            tool["provider"] = json!("codex");
            s.docs.insert("status", json!({"tools":[tool]}));
            let mut rt = rune::Runtime::new(
                s,
                |s, _| {
                    row_view(
                        s,
                        &document(s, "status")["tools"][0],
                        Palette::new(false),
                        &crate::theme::kit(false),
                        "Mac",
                    )
                },
                (672., 480.),
                rune::Env::new(false, 1.),
            );
            rt.frame(0.);
            for key in [
                "download",
                "sign-in",
                "setup",
                "check-model",
                "workspace",
                "settings",
            ] {
                assert_eq!(
                    rt.find(&format!("{key}-codex")).is_some(),
                    expected.contains(&key),
                    "{key} for {expected:?}"
                );
            }
        }
    }
}
