use super::*;

fn current(k: &Kit, key: &str, title: &str, shown: &str) -> El {
    let p = Palette::new(k.dark);
    // The box is as wide as what it says.
    let width = crate::theme::fit_select(shown, k);
    let select = Select::new(key, &[shown])
        .label(title)
        .current(Some(shown))
        .appearance(SelectAppearance::Field)
        .width(width)
        .disabled(true)
        .build(&crate::theme::form_fields(k, p), &mut Vec::new());
    crate::theme::form_select(select, k)
        .pr(5.)
        .w(width)
        .help("This setting is read-only in this Rune build.")
}

/// A pop-up of a setting held for the save bar. Each choice is a value and
/// what it is called.
struct Pick<'a> {
    key: &'a str,
    title: &'a str,
    choices: Vec<(String, String)>,
    chosen: Option<String>,
    /// Shown while nothing is chosen.
    none: &'a str,
    disabled: bool,
}
impl Pick<'_> {
    fn build(
        self,
        s: &Desktop,
        k: &Kit,
        layers: &mut Vec<El>,
        choose: impl Fn(&mut Desktop, &str) + Clone + 'static,
    ) -> El {
        let name = self.chosen.as_ref().and_then(|chosen| {
            let known = self.choices.iter().find(|(value, _)| value == chosen);
            known.map(|(_, name)| name.clone())
        });
        let words = name.clone().unwrap_or_else(|| self.none.to_owned());
        if !s.can_change() {
            return current(k, self.key, self.title, &words);
        }
        let width = crate::theme::fit_select(&words, k);
        let names: Vec<&str> = self.choices.iter().map(|(_, name)| &**name).collect();
        let (open, choices) = (self.key.to_owned(), self.choices.clone());
        let select = Select::new(self.key, &names)
            .label(self.title)
            .current(name.as_deref())
            .placeholder(self.none)
            .appearance(SelectAppearance::Field)
            .width(width)
            .disabled(self.disabled || busy(s))
            .open(s.settings.held.open.as_deref() == Some(self.key))
            .on_toggle(move |s: &mut Desktop| {
                let held = &mut s.settings.held.open;
                *held = (held.as_ref() != Some(&open)).then(|| open.clone())
            })
            .on_close(|s: &mut Desktop| s.settings.held.open = None)
            .on_choose(move |s: &mut Desktop, name, _| {
                s.settings.held.open = None;
                if let Some((value, _)) = choices.iter().find(|(_, known)| known == name) {
                    choose(s, value)
                }
            })
            .build(&crate::theme::form_fields(k, Palette::new(k.dark)), layers);
        crate::theme::form_select(select, k).pr(5.).w(width)
    }
}

/// A few words that open an answer, set in the line they belong to.
fn question(name: &'static str, size: f32, info: Info, key: &str, p: Palette) -> El {
    text(name)
        .font(TextStyle::new(size, 500.).lh(if size < 14. { 18. } else { 20. }))
        .color(p.primary)
        .role("button")
        .label(name)
        .key(key.to_owned())
        .focusable(true)
        .focus_ring(2., 2., p.ring)
        .press_on_return()
        .on_press(move |s: &mut Desktop| s.settings.info = Some(info))
}

fn default_provider(s: &Desktop) -> &str {
    value(s, "inference.default.provider")
        .as_str()
        .filter(|v| !v.is_empty())
        .or_else(|| {
            list(&doc(s, "status")["tools"])
                .iter()
                .find(|t| t["selected"] == true)?["provider"]
                .as_str()
        })
        .unwrap_or("claude-code")
}

pub(super) fn dialog(s: &Desktop, p: Palette, k: &Kit, info: Info, layers: &mut Vec<El>) {
    let (title, body) = match info {
        Info::Team if personal(s) => return team::dialog(s, p, k, layers),
        Info::Team => (
            "Your Team plan",
            paragraph(
                p,
                &if s.owner.connected() {
                    let lock = crate::owner::organization::mode_lock(entry(s, "mode"));
                    let name = value(s, "organization").as_str().unwrap_or_default();
                    let place = if name.is_empty() {
                        "your organization".to_owned()
                    } else {
                        name.to_owned()
                    };
                    let words =
                        format!("Connected to {place}. Your organization’s rules now apply.");
                    lock.map_or(words.clone(), |lock| format!("{words} {lock}"))
                } else {
                    "Your organization’s rules apply. Changing your connection requires the signed account service.".to_owned()
                },
            ),
        ),
        Info::Analytics => (
            "What is counted?",
            paragraph(p, crate::disclosures::ANALYTICS_COUNTED).color(p.secondary_text),
        ),
        Info::Sent => ("What is sent?", sent_rows(s, p)),
    };
    let done = |s: &mut Desktop| s.settings.info = None;
    let checked = list(&s.status["tools"])
        .iter()
        .any(|t| t["governed"] == true);
    let free = crate::owner::organization::mode_lock(entry(s, "mode")).is_none();
    let leave = (matches!(info, Info::Team) && s.owner.connected() && checked && free).then(|| {
        action(k, "Disconnect", crate::owner::organization::disconnect).key("team-disconnect")
    });
    let panel = col()
        .w_full()
        .max_w(480.)
        .shrink()
        .min_h(0.)
        .role("dialog")
        .label(title)
        .modal(false, done)
        .radius(16.)
        .border(1., p.border)
        .fill(p.card)
        .shadow(8., 18., rune::Color::BLACK.alpha(0.1))
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .child(
            col()
                .w_full()
                .padding(25.)
                .gap(16.)
                .child(
                    text(title)
                        .font(TextStyle::new(18., 600.).mono().lh(28.))
                        .role("heading")
                        .color(p.foreground),
                )
                .child(body)
                .child(
                    row()
                        .w_full()
                        .pt(4.)
                        .gap(8.)
                        .justify_end()
                        .children(leave)
                        .child(
                            primary(k, "Done", done)
                                .size(67., 36.)
                                .autofocus()
                                .key("settings-info-done")
                                .press_on_return(),
                        ),
                ),
        );
    layers.push(super::dialog_layer(panel, p));
}

// Runtime status takes precedence. A per-provider preference alone does not
// establish that capture is active, or that it applies to every selected tool.
fn sent_rows(s: &Desktop, p: Palette) -> El {
    let rows = crate::disclosures::sent(
        provider(default_provider(s)),
        device(s),
        !personal(s),
        held::shown(s, held::ANALYTICS) == true,
    );
    let mut body = col().w_full().role("region").label("What is sent");
    for (key, title, about) in rows {
        body = body.child(
            col().w_full().key(key).child(line(p)).child(
                col()
                    .w_full()
                    .py(12.)
                    .child(
                        text(title)
                            .font(TextStyle::new(14., 600.).lh(20.))
                            .color(p.foreground),
                    )
                    .child(paragraph(p, &about).w_full().key(format!("{key}-copy"))),
            ),
        );
    }
    body
}

fn days_name(days: u64) -> String {
    match days {
        7 => "1 week".into(),
        30 => "1 month".into(),
        90 => "3 months".into(),
        365 => "1 year".into(),
        1 => "1 day".into(),
        n => format!("{n} days"),
    }
}

/// A question that has to be answered before something is chosen or saved.
pub(super) fn question_dialog(s: &Desktop, p: Palette, k: &Kit, ask: held::Ask) -> El {
    use held::Ask;
    let line = |words: &str| {
        text(words.to_owned())
            .font(TextStyle::new(14., 400.).lh(20.))
            .color(p.secondary_text)
            .wrap()
    };
    let mut body = col().w_full().gap(16.);
    let mut buttons = row().w_full().pt(4.).gap(8.).justify_end();
    let danger = |name: &'static str, disabled: bool, press: fn(&mut Desktop)| {
        Button::new(name)
            .variant(ButtonVariant::Ghost)
            .disabled(disabled)
            .label_with(move |font, _| text(name).font(font).color(rune::Color::WHITE))
            .on_press(press)
            .build(k)
            .fill(crate::theme::destructive_fill(k, p))
            .hover_fill(p.destructive.alpha(0.9))
    };
    let (title, close): (_, fn(&mut Desktop)) = match ask {
        Ask::Delegate => {
            body = body
                .child(line("When Catalyst stops an action, the agent can allow it once without asking you. It can still leave a decision to you."))
                .child(line("You can see what it decided in the chat. Rules set to Block still block, and the agent can never approve changes to protected files or skip an unfinished Security Check."));
            ("Let your agent decide?", held::close_ask)
        }
        Ask::Shorten(days) => {
            body = body.child(line(&format!(
                "Records older than {} will be deleted at the next cleanup and can’t be recovered. Daily summaries, settings and rules are kept. To keep a copy, export a backup in General first.",
                days_name(days)
            )));
            ("Keep records for less time?", held::stay)
        }
        Ask::Clear => {
            body = body
                .child(line(&format!(
                    "Task names, costs and receipts are removed from this {}. This can't be undone.",
                    device(s)
                )))
                .child(
                    col()
                        .w_full()
                        .gap(6.)
                        .child(label("Type CLEAR to confirm", 14., 500., p.foreground))
                        .child(
                            rune_kit::TextInput::new(&s.settings.held.typed)
                                .label("Type CLEAR to confirm")
                                .width(None)
                                .height(36.)
                                .on_edit(|s: &mut Desktop| &mut s.settings.held.typed)
                                .build(&crate::theme::form_fields(k, p))
                                .border(1., p.input)
                                .w_full()
                                .key("usage-clear-typed")
                                .autofocus(),
                        ),
                );
            if let Some(failure) = s.changes.error(held::CLEAR) {
                let words = crate::changes::in_app_words(failure.text());
                body = body.child(crate::shell::error_note(words, p, k).w_full())
            }
            ("Clear all usage and cost data?", |s| {
                if !s.changes.busy(held::CLEAR) {
                    held::close_ask(s)
                }
            })
        }
    };
    let clearing = s.changes.busy(held::CLEAR);
    buttons = buttons.child(
        crate::theme::dialog_button(k, "Cancel", |b| b.disabled(clearing).on_press(close))
            .key("settings-ask-cancel"),
    );
    buttons = buttons.child(
        match ask {
            Ask::Delegate => Button::new("Let my agent decide")
                .variant(ButtonVariant::Contrast)
                .on_press(|s: &mut Desktop| {
                    held::close_ask(s);
                    held::put(s, held::DECIDES, true.into())
                })
                .build(k),
            Ask::Shorten(_) => danger("Shorten", false, held::write),
            Ask::Clear => danger(
                "Clear all",
                clearing || s.settings.held.typed.text != "CLEAR",
                held::clear,
            ),
        }
        .h(36.)
        .px(16.)
        .key("settings-ask-confirm"),
    );
    let clear = ask == Ask::Clear;
    let mut panel = col()
        .key("settings-ask-dialog")
        .role(if clear { "dialog" } else { "alertdialog" })
        .label(title)
        // Only its own buttons answer it.
        .modal(true, |_: &mut Desktop| {})
        .modal_click_outside(false)
        .w_full()
        .max_w(if clear { 480. } else { 512. })
        .min_h(0.)
        .shrink()
        .padding(25.)
        .gap(16.)
        .radius(16.)
        .fill(p.card)
        .border(1., p.border)
        .shadow(8., 18., rune::Color::BLACK.alpha(0.1))
        .scroll(ScrollSpec {
            stick_bottom: false,
        });
    if clear {
        static TRASH: rune::Icon =
            rune::Icon::svg("trash-2", include_str!("../../assets/trash-2.svg"));
        panel = panel.child(
            el().size(40., 40.)
                .radius(10.)
                .center()
                .fill(p.error_surface)
                .a11y_hidden()
                .child(rune::icon(&TRASH, 20.).color(p.destructive)),
        );
    }
    panel = panel
        .child(
            text(title)
                .font(TextStyle::new(18., 600.).mono().lh(28.))
                .color(p.foreground)
                .role("heading")
                .wrap(),
        )
        .child(body)
        .child(buttons);
    dialog_layer(panel, p)
}

pub(super) fn privacy(s: &Desktop, p: Palette, k: &Kit, mut page: El, layers: &mut Vec<El>) -> El {
    let id = default_provider(s);
    let target = match id {
        "claude-code" => "Anthropic through Claude Code",
        "codex" => "OpenAI through Codex",
        other => provider(other),
    };
    let sent = format!(
        "To understand your requests, Catalyst sends them to {target}, using your plan. Passwords and keys are hidden first. "
    );
    let from = sent.len();
    let sent = format!("{sent}What is sent?");
    let to = sent.len();
    let mut data = section(p, "Your data").child(line(p)).child(
        col()
            .w_full()
            .py(12.)
            .child(
                text("What is sent")
                    .font(TextStyle::new(14., 600.).lh(20.))
                    .color(p.foreground),
            )
            .child(
                paragraph(p, &sent)
                    .w_full()
                    .spans(vec![
                        rune::Span::new(from, to).weight(500.).color(p.primary),
                    ])
                    .link(rune::Link::new(from..to, "what-is-sent"))
                    .on_link(|s: &mut Desktop, _, _| s.settings.info = Some(Info::Sent))
                    .key("what-is-sent"),
            ),
    );
    let tools = list(&doc(s, "status")["tools"])
        .iter()
        .filter(|t| t["selected"] == true)
        .collect::<Vec<_>>();
    if !tools.is_empty() {
        let desc = if personal(s) {
            "Keep prompts and action details in local history.".to_owned()
        } else {
            format!(
                "On: your prompts, the agent’s replies and the commands it runs are sent to your organization’s OpenBox dashboard and kept on this {}. Passwords and keys are hidden first, though Catalyst may miss some. Off: only which files were touched, and when, is kept.",
                device(s)
            )
        };
        let later = list(&doc(s, "schema")["keys"])
            .iter()
            .any(|k| k["key"] == "content_capture" && k["applies"] == "reinit");
        let applies = text(if later {
            "Applies after each agent is set up again."
        } else {
            "Applies from now on. Older records, and your agents’ own chat history, are kept."
        })
        .font(k.ty.small.lh(18.))
        .color(p.muted)
        .mt(2.)
        .wrap();
        // Never imply one agent's capture setting describes a mixed installation.
        let captures = tools
            .iter()
            .filter_map(|t| t["capture"]["state"].as_str())
            .collect::<Vec<_>>();
        let title = "Save chat content";
        if !s.can_change() && captures.contains(&"enabled") && captures.contains(&"disabled") {
            data = data.child(item_with(
                p,
                title,
                &format!("{desc} Applies to every agent."),
                Some(applies),
                label("Mixed", 14., 500., p.muted),
            ));
        } else if let Some(row) = shared(s, p, k, "content_capture", title, &desc, Some(applies)) {
            data = data.child(row)
        }
    }
    let title = "Share app analytics";
    let sharing = held::shown(s, held::ANALYTICS) == true;
    // A CLI that does not know the question leaves nothing to answer.
    let sharing = if doc(s, "status")["analytics"]["consent"].is_string() {
        toggle(s, k, held::ANALYTICS, title, sharing, sharing)
    } else {
        readonly(k, title, sharing)
    };
    data = data.child(item_with(
        p,
        title,
        "Send optional usage statistics to help improve Catalyst.",
        Some(row().child(question(
            "What is counted?",
            12.,
            Info::Analytics,
            "what-is-counted",
            p,
        ))),
        sharing,
    ));
    let days = held::shown(s, held::RETENTION).as_u64();
    let effective = doc(s, "status")["retention"]["retain_days"]
        .as_u64()
        .or(days);
    let period = match effective {
        Some(7) => "Detailed records cover seven days.".into(),
        Some(1) => "Detailed records cover one day.".into(),
        Some(n) => format!("Detailed records cover {n} days."),
        None => "The retention period is unavailable.".into(),
    };
    let mut history = section(p, "History").child(item(
        p,
        "",
        &format!("{period} History on this {} isn’t encrypted.", device(s)),
        el(),
    ));
    if let Some(n) = days {
        let title = "Keep detailed records for";
        let mut choices = vec![7, 30, 90, 365];
        if !choices.contains(&n) {
            choices.push(n);
            choices.sort_unstable();
        }
        let picker = Pick {
            key: "retention",
            title,
            choices: choices
                .into_iter()
                .map(|n| (n.to_string(), days_name(n)))
                .collect(),
            chosen: Some(n.to_string()),
            none: "",
            disabled: entry(s, held::RETENTION)["read_only"] == true,
        }
        .build(s, k, layers, |s, days| {
            if let Ok(days) = days.parse::<u64>() {
                held::put(s, held::RETENTION, days.into())
            }
        });
        history=history.child(item(p,title,&format!("Detailed activity, findings and usage on this {}. Daily summaries are kept for up to 400 days.",device(s)),picker));
        if let Some(note) = lock(s, "retention_days") {
            history = history.child(paragraph(p, note))
        }
        let saved = entry(s, held::RETENTION);
        if saved["source"] == "invalid" {
            let why = saved["reason"]
                .as_str()
                .map(|reason| format!(" ({reason})"))
                .unwrap_or_default();
            history = history.child(
                row()
                    .gap(8.)
                    .items_center()
                    .child(
                        paragraph(
                            p,
                            &format!(
                                "Couldn’t read the saved setting{why}, so the default is shown."
                            ),
                        )
                        .role("status"),
                    )
                    .child(crate::theme::secondary_button(k, "Use default", |b| {
                        b.disabled(!s.can_change() || busy(s))
                            .on_press(move |s: &mut Desktop| {
                                held::put(s, held::RETENTION, n.into())
                            })
                    })),
            );
        }
    }
    let held = &s.settings.held;
    let clear = crate::theme::tinted_button(k, "Clear all…", Some(p.error_ink), |b| {
        b.disabled(!s.can_change() || held.usage.is_none())
            .on_press(|s: &mut Desktop| {
                held::close_ask(s);
                s.settings.held.ask = Some(held::Ask::Clear)
            })
    })
    .key("usage-clear");
    let clear = if s.can_change() {
        clear
    } else {
        clear.help("This action is unavailable in this Rune build.")
    };
    let cleared = if held.cleared { "Cleared." } else { "" };
    let mut usage = item(p, "Usage and cost data", cleared, clear);
    if held::usage_error(s) {
        usage = usage.child(
            crate::shell::error_note("Costs could not read its ledger. Try again.", p, k).w_full(),
        )
    }
    if held
        .usage
        .as_ref()
        .is_some_and(|v| v["data"]["capacity_warning"] == true)
    {
        usage = usage.child(
            label(
                "Your disk is nearly full. Catalyst may stop recording until there’s room.",
                12.,
                400.,
                p.muted,
            )
            .role("status"),
        )
    }
    page = page.child(data).child(history.child(usage));
    evidence::view(s, p, k, page)
}

fn model_rows(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    rows: El,
    role: held::Role,
    layers: &mut Vec<El>,
) -> El {
    let default = role == held::Role::Default;
    let (prefix, title, desc, model_label, effort_label) = if default {
        (
            "inference.default",
            "Model for understanding your requests",
            "Reads your requests and writes rules from them.",
            "Default model",
            "Default effort",
        )
    } else {
        (
            "inference",
            "Model for checking actions",
            "Checks each action against your goal and rules.",
            "Checking model",
            "Checking effort",
        )
    };
    let key = format!("{prefix}.model");
    let effort_name = |v: &str| {
        if v == "xhigh" {
            "Extra high".to_owned()
        } else {
            crate::setup::model_name(v)
        }
    };
    // Nothing checks actions while the goal is off and no agent decides.
    let idle = !default
        && held::shown(s, "local_constraints.enabled") == false
        && held::shown(s, held::DECIDES) != true;
    let disabled = idle
        || if default {
            entry(s, &key)["read_only"] == true
        } else {
            entry(s, "inference.provider")["read_only"] == true
        };
    let (choices, chosen) = held::choices(s, role);
    let desc = if default && chosen.is_none() {
        "Choose the model that reads your requests and writes rules from them."
    } else {
        desc
    };
    let model = Pick {
        key: &key,
        title: model_label,
        choices,
        chosen,
        none: "Choose a model",
        disabled,
    }
    .build(s, k, layers, move |s, choice| {
        held::choose_model(s, role, choice)
    });
    let mut rows = rows.child(item(p, title, desc, model));
    if let Some(note) = lock(s, &key) {
        rows = rows.child(paragraph(p, note))
    }
    let provider_id = held::model_provider(s, role);
    let offer = held::offer(s, &provider_id);
    if offer["available"] == false {
        let name = provider(&provider_id);
        let signed_out = offer["sign_in"] == "signed_out";
        let small = |words: &str, ink| label(words, 12., 400., ink).wrap();
        let mut note = col()
            .w_full()
            .gap(4.)
            .items_start()
            .child(crate::shell::error_note(
                if signed_out {
                    format!("{name} is signed out, so Catalyst can’t use it.")
                } else {
                    format!("{name} isn’t available, so Catalyst can’t use it.")
                },
                p,
                k,
            ));
        if signed_out {
            note = note
                .child(small(
                    &format!("Sign in to {name}, or choose another model."),
                    p.secondary_text,
                ))
                .child(sign_in(s, k, &provider_id))
        } else {
            note = note.child(small("Choose another model.", p.secondary_text));
            if let Some(reason) = offer["reason"].as_str() {
                note = note.child(small(reason, p.muted))
            }
        }
        rows = rows.child(note)
    }
    let effort_key = role.keys()[2];
    let mut efforts = held::efforts(s, role);
    let effort = held::words(s, effort_key);
    let none = efforts.is_empty();
    // What is saved is still named where nothing can be chosen.
    if !s.can_change() && !effort.is_empty() && !efforts.contains(&effort) {
        efforts.push(effort.clone())
    }
    let effort = Pick {
        key: effort_key,
        title: effort_label,
        choices: efforts
            .into_iter()
            .map(|e| (e.clone(), effort_name(&e)))
            .collect(),
        chosen: Some(effort),
        none: "Choose effort",
        disabled: disabled || none,
    }
    .build(s, k, layers, move |s, effort| {
        held::put(s, effort_key, effort.into())
    });
    rows.child(item(p, "Effort", "", effort))
}

/// Signs an agent in from the model that needs it.
fn sign_in(s: &Desktop, k: &Kit, id: &str) -> El {
    use crate::setup::accounts::{Phase, phase, sign_in};
    if !s.owner.connected() {
        return unavailable(s, k, "Sign in…");
    }
    let p = Palette::new(k.dark);
    let waiting = phase(s, id);
    if waiting == Phase::SigningIn {
        return crate::setup::bundled_row::waiting(s, id, p, k);
    }
    let agent = id.to_owned();
    let mut all = col().gap(8.).items_start().child(
        action(k, "Sign in…", move |s| sign_in(s, &agent)).key(format!("model-sign-in-{id}")),
    );
    if let Phase::SignInFailed(why) = waiting {
        let title = format!("Couldn’t sign in to {}", provider(id));
        all = all.child(crate::setup::bundled_row::error(title, &why, p, k));
    }
    all
}

/// How long an action waits for an approver, in seconds.
fn approval_wait(s: &Desktop, p: Palette, k: &Kit) -> El {
    const KEY: &str = "approval_hold_ms";
    let most = list(&doc(s, "schema")["keys"])
        .iter()
        .find(|o| o["key"] == KEY)
        .and_then(|o| o["max"].as_u64())
        .unwrap_or(3_600_000)
        / 1000;
    let now = held::shown_wait(s);
    let off = !s.can_change() || busy(s) || entry(s, KEY)["read_only"] == true;
    let set = move |s: &mut Desktop, seconds: u64| {
        held::put(s, KEY, (seconds.min(most) * 1000).into());
    };
    let step = |name: &'static str, sign: &'static str, off: bool, to: u64| {
        crate::theme::secondary_button(k, sign, |b| {
            b.disabled(off).on_press(move |s: &mut Desktop| {
                set(s, to);
                s.settings.held.seconds = rune::TextEdit::new(to.to_string());
            })
        })
        .label(name)
        .size(32., 32.)
        .px(0.)
        .press_on_return()
    };
    let field = rune_kit::TextInput::new(&s.settings.held.seconds)
        .label("Seconds to wait for an answer")
        .width(Some(80.))
        .height(32.)
        .read_only(off)
        .on_edit(|s: &mut Desktop| &mut s.settings.held.seconds)
        .on_change(move |s: &mut Desktop, _| {
            let typed = s.settings.held.seconds.text.trim().parse::<f64>();
            set(s, typed.unwrap_or_default().round().max(0.) as u64)
        })
        .build(&crate::theme::form_fields(k, p))
        .key("approval-wait");
    let control = row()
        .gap(8.)
        .items_center()
        .child(field)
        .child(step(
            "Fewer seconds",
            "−",
            off || now == 0,
            now.saturating_sub(5),
        ))
        .child(step(
            "More seconds",
            "+",
            off || now >= most,
            (now + 5).min(most),
        ))
        .child(label("seconds", 14., 400., p.muted));
    let mut out = item(
        p,
        "Block if no one answers within",
        "0 blocks straight away.",
        control,
    );
    if let Some(note) = lock(s, KEY) {
        out = out.child(label(note, 12., 400., p.muted))
    }
    out
}

pub(super) fn agent(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    mut page: El,
    id: &str,
    layers: &mut Vec<El>,
) -> El {
    if doc(s, "config")["provider"] != id {
        return page
            .child(paragraph(p, "Couldn’t load settings for this agent.").role("alert"))
            .child(action(k, "Try again", Desktop::refresh));
    }
    let name = provider(id);
    let checked = list(&doc(s, "status")["tools"])
        .iter()
        .any(|t| t["provider"] == id && t["governed"] == true);
    let (desc, badge) = if doc(s, "status")["protection_suspended"] == true {
        (
            "Catalyst is paused. Your agents are running without checks.".into(),
            "Paused",
        )
    } else if checked {
        (
            format!("Catalyst checks {name}’s actions on this {}.", device(s)),
            "Checks on",
        )
    } else {
        (
            format!("{name} isn’t set up for Catalyst yet."),
            "Not set up",
        )
    };
    let connection = section(p, name).child(item(
        p,
        "Connection",
        &desc,
        crate::shell::badge(
            badge,
            match badge {
                "Checks on" => p.success,
                "Paused" => p.warning,
                _ => p.neutral,
            },
            k,
        ),
    ));
    let role = held::Role::Default;
    let mut connection = model_rows(s, p, k, connection, role, layers);
    if checked {
        // Opening an agent here is part of setting it up.
        let title = format!("Open {name}");
        let button = if s.owner.connected() {
            let agent = id.to_owned();
            action(k, &title, move |s| {
                crate::owner::connection::begin(s, &agent)
            })
            .key("check-connection")
        } else {
            unavailable(s, k, &title)
        };
        connection = connection.child(item(
            p,
            "Check the connection",
            &format!("Start a fresh chat to confirm Catalyst can see {name} at work."),
            button,
        ));
    }
    page = page.child(connection);
    let mut activity = section(
        p,
        if personal(s) {
            "Activity settings"
        } else {
            "Sent to your organization"
        },
    );
    let mut visible = false;
    if let Some(toggle) = setting(
        s,
        p,
        k,
        "telemetry",
        if personal(s) {
            "Record token usage"
        } else {
            "Send activity to OpenBox"
        },
        &format!(
            "How much {name} uses its AI model, so Costs can show what you spend. Off: Costs won’t include {name}."
        ),
    ) {
        activity = activity.child(toggle);
        visible = true;
    }
    if !personal(s)
        && let Some(toggle) = setting(
            s,
            p,
            k,
            "finops",
            "Send token usage",
            "How much each reply cost and which model wrote it is sent to your organization’s OpenBox dashboard.",
        )
    {
        activity = activity.child(toggle);
        visible = true;
    }
    if visible {
        page = page.child(activity)
    }
    let mut goal = section(p, "Goal and chat rules");
    if let Some(toggle) = setting(
        s,
        p,
        k,
        "local_constraints.enabled",
        "Remember goals and chat rules",
        "",
    ) {
        goal = goal.child(toggle)
    }
    // An engine that can't set the checking model doesn't list its key.
    if list(&doc(s, "schema")["keys"])
        .iter()
        .any(|o| o["key"] == "inference.provider")
    {
        goal = model_rows(s, p, k, goal, held::Role::Checker, layers)
    }
    page = page.child(goal).child(
        row().child(
            crate::shell::disclosure("Advanced", s.settings.advanced, p, k, |s| {
                s.settings.advanced = !s.settings.advanced
            })
            .key("settings-advanced"),
        ),
    );
    if s.settings.advanced {
        let mut rows = col().w_full().max_w(1024.);
        for (key, title, desc) in [
            ("findings", "Show findings in the chat", ""),
            (
                "secret_detection",
                "Hide passwords and keys",
                "Catalyst hides them on this device before anything is saved or sent. It may miss some.",
            ),
            ("realtime_flush", "Send activity straight away", ""),
            ("org_constraints", "Apply organization rules", ""),
        ] {
            if key == "org_constraints" && personal(s) {
                continue;
            }
            if let Some(toggle) = setting(s, p, k, key, title, desc) {
                rows = rows.child(toggle)
            }
        }
        if !value(s, "approval_hold_ms").is_null() {
            rows = rows.child(if value(s, "mode") == "standalone" {
                item(
                    p,
                    "Ask",
                    &format!("Catalyst pauses the action. You answer in {name}’s chat, unless you’ve let your agent decide."),
                    el(),
                )
            } else {
                approval_wait(s, p, k)
            });
        }
        page = page.child(rows);
    }
    page
}

pub(super) fn safety(s: &Desktop, p: Palette, k: &Kit, mut page: El, layers: &mut Vec<El>) -> El {
    let checks = list(&doc(s, "safety")["checks"]);
    let options = list(&doc(s, "schema")["keys"])
        .iter()
        .find(|o| o["key"] == "safety.preset")
        .map(|o| list(&o["values"]))
        .unwrap_or_default();
    let names = options
        .iter()
        .filter_map(Value::as_str)
        .map(crate::setup::model_name)
        .collect::<Vec<_>>();
    let active = &*held::shown_preset(s);
    let custom = held::custom(s);
    let mut panel = section(p, "Safety preset").child(line(p));
    if names.is_empty() {
        panel = panel.child(label(
            crate::setup::model_name(active),
            14.,
            600.,
            p.foreground,
        ));
    } else {
        let choices: Vec<_> = names.iter().map(|name| (&**name, None)).collect();
        let chosen = options.iter().position(|o| o == active && !custom);
        let values: Vec<String> = options
            .iter()
            .filter_map(|o| o.as_str().map(str::to_owned))
            .collect();
        let track = crate::shell::segmented(
            "safety-preset",
            "Safety preset",
            &choices,
            chosen,
            p,
            k,
            move |s, i| {
                if let Some(preset) = values.get(i) {
                    held::put(s, held::PRESET, preset.clone().into())
                }
            },
        );
        let busy = busy(s) || entry(s, held::PRESET)["read_only"] == true;
        let track = if s.can_change() && !busy {
            track
        } else if s.can_change() {
            track.disabled(true).opacity(0.5)
        } else {
            track
                .disabled(true)
                .opacity(0.5)
                .help("Safety changes require a protected configuration write.")
        };
        panel = panel.child(row().pt(12.).pb(8.).child(track));
    }
    let production = if checks.iter().any(|c| c["check"] == "cloud_production") {
        " Production systems checks stay off until you turn them on."
    } else {
        ""
    };
    let about = if custom {
        "Custom: you’ve changed some checks. Choose a preset to reset them."
    } else {
        sentence_for(s, active)
    };
    panel=panel.child(paragraph(p,&format!("{about}{production} Checks run on this {}, and Catalyst keeps a short record of each finding here. Turn a check off to stop its warnings.",device(s))));
    if let Some(note) = lock(s, "safety.preset") {
        panel = panel.child(paragraph(p, note))
    }
    page = page.child(panel.pb(12.));
    if checks.is_empty() {
        return page;
    }
    let mut groups = section(p, "Checks");
    let mut count = 0;
    for (title, about, ids) in [
        (
            "Risky commands",
            "Warns when a command could delete files or reach outside this project.",
            &["threat_in_tool_call"][..],
        ),
        (
            "Hidden instructions",
            "Warns when a file or web page tries to give your agent orders.",
            &["threat_in_prompt", "threat_in_tool_result"][..],
        ),
        (
            "Secret detection",
            "Warns when passwords, keys or tokens show up in what your agent reads or writes.",
            &[
                "secret_in_prompt",
                "secret_in_tool_call",
                "secret_in_tool_result",
                "proxy_secret_hold",
            ][..],
        ),
    ] {
        let included = checks
            .iter()
            .filter(|c| c["check"].as_str().is_some_and(|id| ids.contains(&id)))
            .collect::<Vec<_>>();
        if included.is_empty() {
            continue;
        }
        let named = included
            .iter()
            .filter_map(|c| c["check"].as_str())
            .map(|id| format!("{}{id}", held::CHECKS))
            .collect::<Vec<_>>();
        let on = named.iter().any(|key| held::check_mode(s, key) != "off");
        let open = named.iter().any(|key| !held::check_locked(s, key));
        let control = if s.can_change() {
            switch(title, on)
                .disabled(busy(s) || !open)
                .on_toggle(move |s: &mut Desktop| held::set_checks(s, ids, !on))
                .build(k)
                .key(format!("checks-{}", ids[0]))
        } else {
            readonly(k, title, on)
        };
        groups = groups.child(item(p, title, about, control));
        count += 1;
    }
    if count > 0 {
        page = page.child(groups)
    }
    page = page.child(
        row().child(
            crate::shell::disclosure("Every check", s.settings.checks, p, k, |s| {
                s.settings.checks = !s.settings.checks
            })
            .key("settings-checks"),
        ),
    );
    if s.settings.checks {
        let sections = [
            (
                "Secrets and data",
                &[
                    "secret_in_prompt",
                    "secret_in_tool_call",
                    "secret_in_tool_result",
                    "proxy_secret_hold",
                    "personal_data",
                    "personal_data_transfer",
                ][..],
            ),
            (
                "Threats",
                &[
                    "clear_harm",
                    "threat_in_prompt",
                    "threat_in_tool_call",
                    "threat_in_tool_result",
                ][..],
            ),
            ("Organization", &["org_block_list"][..]),
            ("Catalyst checks", &["self_protection"][..]),
            (
                "Production systems",
                &[
                    "cloud_production",
                    "database_destruction",
                    "infrastructure_destruction",
                    "kubernetes_production",
                ][..],
            ),
        ];
        let known = |id: &str| sections.iter().any(|(_, keys)| keys.contains(&id));
        for (group, keys) in sections.into_iter().chain([("Other checks", &[][..])]) {
            let mut rows = section(p, group);
            let mut visible = false;
            for check in checks {
                let Some(id) = check["check"].as_str() else {
                    continue;
                };
                if !(keys.contains(&id) || (keys.is_empty() && !known(id))) {
                    continue;
                }
                let key = format!("{}{id}", held::CHECKS);
                let title = &*match id {
                    "secret_in_prompt"
                    | "secret_in_tool_call"
                    | "secret_in_tool_result"
                    | "personal_data" => held::title_of(&key),
                    _ => check["title"].as_str().unwrap_or(id).to_owned(),
                };
                let locked = check["locked"] == true || lock(s, &key).is_some();
                let now = held::check_mode(s, &key);
                // Personal use offers Block only for clear harms and where it is
                // already set.
                let mut modes = vec!["off", "monitor"];
                let warns = held::only_warns(s, &key);
                if !warns || locked || now == "enforce" {
                    modes.push("enforce")
                }
                let change = key.clone();
                let picker = Pick {
                    key: &key,
                    title,
                    choices: modes
                        .into_iter()
                        .map(|m| (m.to_owned(), mode(m, warns, locked).to_owned()))
                        .collect(),
                    chosen: Some(now),
                    none: "Unknown",
                    disabled: locked,
                }
                .build(s, k, layers, move |s, mode| {
                    held::put(s, &change, mode.into())
                });
                rows = rows.child(item(
                    p,
                    title,
                    check["description"].as_str().unwrap_or_default(),
                    picker,
                ));
                if locked {
                    rows = rows.child(paragraph(
                        p,
                        lock(s, &key).unwrap_or("Set by your organization"),
                    ))
                }
                let measured = check["measured"].as_str().map(str::trim);
                if let Some(measured) = measured.filter(|m| !m.is_empty())
                    && !personal(s)
                    && !held::changed(s, &key)
                {
                    rows = rows.child(
                        label(
                            format!("Changed by your answers: {measured}. If you set it yourself, Catalyst won’t change it again."),
                            12.,
                            400.,
                            p.muted,
                        )
                        .wrap(),
                    )
                }
                visible = true;
            }
            if visible {
                page = page.child(rows)
            }
        }
    }
    page
}
