use super::*;

fn selected_account<'a>(accounts: &'a [&Value], ask: &Value) -> &'a Value {
    accounts
        .iter()
        .copied()
        .find(|v| v["name"] == ask["account"])
        .unwrap_or(&Value::Null)
}
fn usage(account: &Value, grants: &[&Value], now: i64) -> String {
    let latest = grants
        .iter()
        .copied()
        .filter(|g| g["account"] == account["name"] && num(g, "uses") > 0)
        .map(|g| (g, g.get("last_used").unwrap_or(&g["created"])))
        .max_by_key(|(_, at)| timestamp(at));
    match latest {
        Some((g, at)) => format!(
            "Last used {} by {}",
            when(at, now),
            agent(field(g, "agent"))
        ),
        None => "Not used yet".into(),
    }
}

fn ended_note(g: &Value, now: i64) -> String {
    match field(g, "kind") {
        "password" => "The command saw the password. Change it to cut off what was seen.".into(),
        "aws" if !g["ended"].is_null() && timestamp(&g["expires"]).is_some_and(|at| at > now) => {
            format!(
                "Credentials already issued keep working until {}.",
                format_at(&g["expires"], "%I:%M %p")
            )
        }
        "github" if !g["ended"].is_null() => {
            let until = if timestamp(&g["credential_expires"]).is_some_and(|at| at > now) {
                format!(
                    " It stops working at {}.",
                    format_at(&g["credential_expires"], "%I:%M %p")
                )
            } else {
                " It stops working within an hour of approval.".into()
            };
            match field(g, "revocation") {
                "confirmed" => "GitHub revoked the token.".into(),
                "requested" => format!(
                    "Catalyst asked GitHub to revoke the token and is waiting for its answer.{until}"
                ),
                "failed" => format!("GitHub didn't revoke the token.{until}"),
                "unavailable" => {
                    format!("Catalyst restarted before it could revoke the token.{until}")
                }
                _ => format!("Catalyst can’t confirm that GitHub revoked the token.{until}"),
            }
        }
        _ => String::new(),
    }
}

impl Pane<'_> {
    fn request_card(&self, a: &Value, accounts: &[&Value]) -> El {
        let ask = &a["vault"];
        let account = selected_account(accounts, ask);
        let name = field(ask, "account");
        let provider = field(ask, "agent");
        let who = agent(provider);
        let mark = crate::marks::mark(
            if provider == "claude" {
                "claude-code"
            } else {
                provider
            },
            self.k.dark,
        );
        let mut header = row().w_full().items_center().gap(16.).child(mark);
        let title = if ask.is_object() {
            row()
                .items_center()
                .shrink()
                .min_w(0.)
                .grow(1.)
                .child(
                    text(format!("{who} wants "))
                        .font(TextStyle::new(16., 500.).lh(24.))
                        .color(self.p.foreground),
                )
                .child(
                    text(name.to_owned())
                        .font(TextStyle::new(16., 600.).lh(24.).mono())
                        .color(self.p.foreground)
                        .wrap()
                        .shrink(),
                )
        } else {
            self.title(field(a, "what")).grow(1.).shrink()
        };
        header = header.child(title).child(
            text(format!(
                "Answer by {}",
                format_at(&a["expires"], "%I:%M %p")
            ))
            .font(self.k.ty.small)
            .color(self.p.muted),
        );
        let mut panel = col()
            .w_full()
            .radius(12.)
            .border(1., self.p.primary)
            .box_shadow(rune::Shadow {
                spread: 3.,
                color: self.p.primary.alpha(0.1),
                ..Default::default()
            })
            .fill(self.p.card)
            .px(21.)
            .py(17.)
            .gap(12.)
            .child(header);
        if ask.is_object() {
            let mut facts = col().w_full().gap(6.).role("group").label("What is asked");
            let mut account_text = format!("{name} · {}", account_info(ask));
            if account.is_null() {
                account_text += " · Account details unknown";
            } else {
                let detail = summary(account);
                account_text += if detail.is_empty() {
                    " · No details saved"
                } else {
                    " · "
                };
                account_text += &detail;
            }
            let mut chat = format!("{who} · ");
            let session = field(ask, "session");
            let from = chat.len();
            chat.push_str(if session.is_empty() {
                "Unknown"
            } else {
                session
            });
            let mono = if session.is_empty() {
                Vec::new()
            } else {
                vec![rune::Span::new(from, chat.len()).mono()]
            };
            if !field(ask, "repo").is_empty() {
                chat += &format!(" in {}", field(ask, "repo"));
            }
            chat += &format!(" · asked {}", format_at(&a["created"], "%I:%M %p"));
            for (label, value) in [
                ("Account", account_text),
                ("Chat", chat),
                ("Reason", format!("“{}”", field(ask, "purpose"))),
                ("Permissions", permission(ask, account)),
                ("Expiry", expiry(ask)),
                ("Delivery", delivery(ask)),
            ] {
                facts = facts.child(
                    row()
                        .w_full()
                        .gap(12.)
                        .child(text(label).font(self.k.ty.ui).color(self.p.muted).w(112.))
                        .child(
                            text(value)
                                .font(self.k.ty.ui)
                                .spans(match label {
                                    // An account's or a chat's own name is set as code.
                                    "Account" => vec![rune::Span::new(0, name.len()).mono()],
                                    "Chat" => mono.clone(),
                                    _ => Vec::new(),
                                })
                                .color(self.p.secondary_text)
                                .grow(1.)
                                .min_w(0.)
                                .shrink()
                                .wrap(),
                        ),
                );
            }
            panel = panel.child(facts);
            let warning = match field(ask, "kind") {
                "github" if ask["repos"].as_array().is_none_or(|r| r.is_empty()) => {
                    "Every repository the app can reach."
                }
                "apikey"
                    if ask["scope"] == "full"
                        && account["scopes"]
                            .as_array()
                            .is_some_and(|v| v.iter().any(|s| s == "read")) =>
                {
                    "Full use of the API, including changes. This account also allows read-only use."
                }
                "aws" => "Everything the role allows, not only this task.",
                "password" => "The password keeps working until you change it.",
                _ => "",
            };
            if !warning.is_empty() {
                panel = panel.child(self.note(format!("Broader than the task · {warning}")))
            }
        }
        let allow = if matches!(field(ask, "kind"), "apikey" | "aws") {
            let n = num(ask, "minutes");
            format!(
                "Allow for {n} {}…",
                if n == 1 { "minute" } else { "minutes" }
            )
        } else {
            "Allow…".into()
        };
        let answer = |name: &str, primary, verdict: &'static str| {
            let id = field(a, "id").to_owned();
            self.control(name, primary, move |s| {
                s.machine.answering = Some(id.clone());
                actions::send(s, &words(&["vault", "answer", &id, verdict]));
            })
            .h(36.)
            .px(16.)
        };
        let mut foot = self.actions().w_full();
        if self.busy && self.state.answering.as_deref() == Some(field(a, "id")) {
            foot = foot.child(
                self.note("Confirm in the macOS prompt to give this access.")
                    .shrink()
                    .role("status"),
            );
        }
        panel.child(
            foot.child(el().grow(1.))
                .child(answer("Deny", false, "--deny"))
                .child(answer(&allow, true, "--approve")),
        )
    }

    pub(super) fn vault(&self, d: &Value, now: i64) -> El {
        if !d["via_app"].is_boolean()
            || !["accounts", "grants", "approvals"]
                .iter()
                .all(|key| d[*key].is_array())
        {
            return self.note("Vault isn’t running. Try again.");
        }
        let mut pane =
            col()
                .w_full()
                .gap(28.)
                .child(self.description(if cfg!(target_os = "macos") {
                "Accounts your agents use without seeing the secret. Secrets stay in your Keychain."
            } else {
                "Accounts your agents use without seeing the secret."
            }));
        if self.guest {
            pane = pane.child(self.description(crate::runtime::guest::OWNER_ONLY));
        } else if d["via_app"] != true {
            pane = pane.child(self.description(
                "Only the installed Catalyst app can approve requests and change accounts.",
            ));
        }
        let accounts = list(&d["accounts"]);
        let grants = list(&d["grants"]);
        let mut requests = col()
            .w_full()
            .gap(12.)
            .role("region")
            .label("Requests waiting");
        let mut pending = false;
        // The Vault answers only the installed app, so elsewhere these wait.
        let answers = Pane {
            writable: self.writable && !self.guest,
            busy: self.busy || d["via_app"] != true,
            ..*self
        };
        for a in list(&d["approvals"]) {
            if a["state"] == "pending" && live(a, now) {
                requests = requests.child(
                    answers
                        .request_card(a, &accounts)
                        .key(format!("vault-ask-{}", field(a, "id"))),
                );
                pending = true;
            }
        }
        if pending {
            pane = pane.child(requests.key("vault-requests"))
        }
        for (team, title) in [(false, "Personal accounts"), (true, "Team Vault")] {
            let mut rows = vec![];
            for a in accounts.iter().copied().filter(|a| team_account(a) == team) {
                let name = field(a, "name");
                let key = format!("account-{name}");
                let mut content = col()
                    .grow(1.)
                    .shrink()
                    .min_w(0.)
                    .child(
                        self.actions()
                            .child(
                                text(name.to_owned())
                                    .font(TextStyle::new(14., 600.).lh(20.).mono())
                                    .color(self.p.foreground)
                                    .wrap()
                                    .shrink(),
                            )
                            .child(self.badge(account_info(a))),
                    )
                    .child(self.description(summary(a)));
                if !field(a, "note").is_empty() {
                    content = content.child(self.note(field(a, "note")))
                }
                content = content.child(self.note(usage(a, &grants, now)));
                let mut controls = self.actions().child(self.badge("In the Vault"));
                if !team && d["via_app"] == true && !self.guest {
                    controls = controls.child(self.menu(&key, &format!("More for {name}")));
                }
                let item = self.line(content, controls);
                rows.push(if !team && d["via_app"] == true && !self.guest {
                    let remove = self.ask(
                        "Remove…",
                        Ask {
                            title: format!("Remove {name}?"),
                            // Windows has no Vault, so this is only ever read on a Mac.
                            body: vec!["Its secret is deleted from the Keychain and any access you gave to it ends now. macOS asks you to confirm.".into()],
                            confirm: "Remove",
                            destructive: true,
                            args: words(&["vault", "account", "remove", name]),
                        },
                    );
                    let target = name.to_owned();
                    let edit = self
                        .control("Edit…", false, move |s| account::open(s, Some(&target)))
                        .key(format!("edit-account-{name}"));
                    self.with_menu(&key, item, vec![edit, remove])
                } else {
                    item
                });
            }
            if team && d["team"].is_null() && rows.is_empty() {
                continue;
            }
            if rows.is_empty() {
                rows.push(self.description(if team{"No team accounts yet."}else{"No accounts yet. Add an API key, a GitHub app, an AWS role or a login. Agents ask for it by name, and you approve each use."}).py(12.))
            }
            let right = if team {
                self.badge(field(d, "team"))
            } else {
                answers
                    .control("Add a key", false, |s| account::open(s, None))
                    .key("add-account")
            };
            let group = self.group(title, right, rows);
            pane = pane.child(if team {
                group
            } else {
                group.key("vault-accounts")
            });
        }
        let mut current = vec![];
        let mut ended = vec![];
        for g in grants.iter().rev().copied() {
            let who = agent(field(g, "agent"));
            let name = field(g, "account");
            let n = num(g, "uses");
            let uses = if n == 1 { "use" } else { "uses" };
            if live(g, now) {
                let account = selected_account(&accounts, g);
                let detail = format!(
                    "“{}” · {} · {n} {uses}",
                    field(g, "purpose"),
                    permission(g, account)
                );
                current.push(
                    self.line(
                        self.content(format!("{who} · {name}"), detail),
                        self.actions()
                            .child(self.badge(&remaining(&g["expires"], now)))
                            .child(self.act("Revoke", false, &["vault", "revoke", field(g, "id")])),
                    ),
                );
            } else {
                let end = if g["ended"].is_null() {
                    &g["expires"]
                } else {
                    &g["ended"]
                };
                let mut detail = format!("Ended {} · {n} {uses}", when(end, now));
                let note = ended_note(g, now);
                if !note.is_empty() {
                    detail += &format!("\n{note}")
                }
                ended.push(self.item(
                    format!("{who} used {name} for “{}”", field(g, "purpose")),
                    detail,
                    "",
                ));
            }
        }
        if current.is_empty() {
            current.push(self.description("Nothing live. When you approve a request, it shows here with the time it has left.").py(12.))
        }
        if !ended.is_empty() {
            let mut details = col().w_full();
            let count = ended.len();
            for g in ended {
                details = details.child(g)
            }
            current.push(
                Collapsible::new(format!("Ended ({count})"), self.state.ended)
                    .ghost()
                    .arrow_always()
                    .child(details)
                    .on_toggle(|s: &mut Desktop| s.machine.ended = !s.machine.ended)
                    .build(self.k),
            );
        }
        let soonest = grants
            .iter()
            .copied()
            .filter(|g| live(g, now))
            .min_by_key(|g| timestamp(&g["expires"]));
        let right = soonest
            .map(|g| {
                format!(
                    "Next ends in {}",
                    remaining(&g["expires"], now).trim_end_matches(" left")
                )
            })
            .unwrap_or_else(|| "What agents can use right now".into());
        let mut steps = row()
            .w_full()
            .gap(10.)
            .role("group")
            .label("How the Vault works");
        for (i, label) in [
            "An agent asks for a key",
            "You approve, for a set time",
            "Access ends on its own",
        ]
        .iter()
        .enumerate()
        {
            steps = steps.child(
                row()
                    .grow(1.)
                    .w(0.)
                    .px(12.)
                    .py(10.)
                    .radius(8.)
                    .border(1., self.p.border)
                    .gap(6.)
                    .child(
                        text((i + 1).to_string())
                            .font(self.k.ty.ui_medium.mono())
                            .color(self.p.primary),
                    )
                    .child(
                        text(*label)
                            .font(self.k.ty.ui)
                            .color(self.p.foreground)
                            .wrap()
                            .shrink(),
                    ),
            );
        }
        pane.child(
            self.section("Live access", right, current)
                .key("vault-grants"),
        )
        .child(steps)
    }
}
