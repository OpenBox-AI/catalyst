//! How a saved rule is used: told to the agent as a reminder, or checked, and
//! which actions it is about. Each has its own command. It names the words it
//! was shown for, so a rule that changed meanwhile is left alone.
use super::*;
use rune::TextStyle;
use rune_kit::{RadioGroup, RadioItem, Switch, TextArea};

pub(super) const CHANGE: &str = "rule-setting";

pub(super) struct Setting {
    reminder: bool,
    first_change: bool,
    changes_only: bool,
    about: TextEdit,
    size: crate::theme::EditorSize,
    /// What the scope would do, for exactly these words.
    preview: Option<(String, Value)>,
}

fn joined(v: &Value) -> String {
    let lines: Vec<&str> = list(v).iter().filter_map(Value::as_str).collect();
    lines.join("\n")
}
fn saved_about(rule: &Value) -> String {
    if list(&rule["about"]).is_empty() {
        joined(&rule["suggested_about"])
    } else {
        joined(&rule["about"])
    }
}
fn lines(words: &str) -> Vec<&str> {
    words
        .lines()
        .map(str::trim)
        .filter(|line| !line.is_empty())
        .collect()
}
impl Setting {
    pub(super) fn of(rule: &Value) -> Option<Self> {
        let known = matches!(val(rule, "mode"), "reminder" | "enforcement");
        (known && !val(rule, "text_hash").is_empty()).then(|| Self {
            reminder: rule["mode"] == "reminder",
            first_change: rule["moment"] == "first_change",
            changes_only: rule["scope"] == "changes",
            about: TextEdit::new(saved_about(rule)),
            size: Default::default(),
            preview: None,
        })
    }
    fn changed(&self, rule: &Value) -> bool {
        self.reminder != (rule["mode"] == "reminder")
            || if self.reminder {
                self.moment() != val(rule, "moment")
            } else {
                self.changes_only != (rule["scope"] == "changes")
            }
    }
    fn moment(&self) -> &'static str {
        if self.first_change {
            "first_change"
        } else {
            "every_prompt"
        }
    }
    fn mode(&self, rule: &Value) -> Vec<String> {
        if self.reminder {
            let when = self.moment().replace('_', "-");
            return vec!["reminder".into(), "--when".into(), when];
        }
        let mut args = vec!["enforcement".to_owned()];
        if self.changes_only {
            args.push("--changes-only".into())
        }
        for command in list(&rule["commands"]).iter().filter_map(Value::as_str) {
            args.extend(["--command".into(), command.to_owned()])
        }
        args
    }
}

fn state(s: &mut Desktop) -> Option<&mut Setting> {
    draft::active_mut(s)?.setting.as_mut()
}
/// The command for the open rule, if it is still the one that was opened.
fn command(s: &Desktop, verb: &str, more: Vec<String>) -> Option<Vec<String>> {
    let root = current(s)?;
    let d = s.rules.drafts.get(root)?;
    let rule = d.original.as_ref()?;
    if !s.can_change() || !d.untouched() || !actions::selected(s, root, rule) {
        return None;
    }
    let mut args = vec!["rules".to_owned(), verb.into(), val(rule, "label").into()];
    args.extend(more);
    args.extend(["--repo".into(), root.to_owned()]);
    if d.personal {
        args.push("--personal".into())
    }
    args.extend([
        "--expected-text-hash".into(),
        val(rule, "text_hash").to_owned(),
    ]);
    Some(args)
}
fn send(s: &mut Desktop, verb: &str, more: Vec<String>) {
    let Some(args) = command(s, verb, more) else {
        return;
    };
    let Some(root) = current(s).map(str::to_owned) else {
        return;
    };
    let args: Vec<&str> = args.iter().map(String::as_str).collect();
    s.change(CHANGE, &args, None, move |s, answer| match answer {
        Ok(doc) if doc["ok"] == false => {
            s.changes
                .distrust(CHANGE, "Couldn’t save this change. Try again.");
        }
        Ok(_) => {
            s.rules.drafts.remove(&root);
            actions::reread(s);
        }
        Err(_) => {}
    });
}
fn save_mode(s: &mut Desktop) {
    let Some(d) = draft::active_mut(s) else {
        return;
    };
    let (Some(setting), Some(rule)) = (&d.setting, &d.original) else {
        return;
    };
    let args = setting.mode(rule);
    send(s, "mode", args)
}
fn use_suggestion(s: &mut Desktop) {
    send(s, "mode", vec!["--suggested".into()])
}
fn about(words: &str) -> Vec<String> {
    lines(words)
        .into_iter()
        .flat_map(|line| ["--about".to_owned(), line.to_owned()])
        .collect()
}
fn review_scope(s: &mut Desktop) {
    let Some(words) = state(s).map(|setting| setting.about.text.clone()) else {
        return;
    };
    let mut more = about(&words);
    if more.is_empty() {
        return;
    }
    more.push("--preview".into());
    let Some(args) = command(s, "scope", more) else {
        return;
    };
    let args: Vec<&str> = args.iter().map(String::as_str).collect();
    s.change(CHANGE, &args, None, move |s, answer| {
        let Ok(doc) = answer else { return };
        let preview = &doc["preview"];
        if !preview["checked"].is_string() || !preview["skipped"].is_string() {
            return;
        }
        // An answer for words edited meanwhile says nothing about the new ones.
        if let Some(setting) = state(s)
            && setting.about.text == words
        {
            setting.preview = Some((words, preview.clone()))
        }
    });
}
fn confirm_scope(s: &mut Desktop) {
    let Some(setting) = state(s) else { return };
    // Only what was just shown is confirmed.
    let shown = setting.preview.as_ref().map(|(words, _)| words.clone());
    if shown.as_ref() != Some(&setting.about.text) {
        return;
    }
    let args = about(&setting.about.text);
    send(s, "scope", args)
}

fn note(words: impl Into<String>, p: Palette) -> El {
    text(words.into())
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(p.muted)
        .wrap_anywhere()
}
fn heading(title: &str, tag: Option<El>, p: Palette) -> El {
    row()
        .gap(8.)
        .items_center()
        .child(
            text(title.to_owned())
                .font(TextStyle::new(14., 500.).lh(20.))
                .color(p.foreground),
        )
        .children(tag)
}
fn small(k: &Kit, name: &str, off: bool, press: fn(&mut Desktop), key: &'static str) -> El {
    crate::theme::secondary_button(k, name, |b| b.disabled(off).on_press(press))
        .key(key)
        .press_on_return()
}

fn mode_view(s: &Desktop, d: &Draft, rule: &Value, setting: &Setting, p: Palette, k: &Kit) -> El {
    let off = !s.can_change() || d.busy() || s.changes.busy(CHANGE);
    let own = rule["chosen_by"] == "developer";
    let again = rule["reconfirm"] == true;
    let tag = if again {
        Some(crate::shell::badge("Confirm again", p.warning, k))
    } else {
        (rule["chosen_by"] == "suggested").then(|| crate::shell::badge("Suggested", p.neutral, k))
    };
    let choices = [("Reminder", None), ("Check", None)];
    let track = crate::shell::segmented(
        "rule-mode",
        "Rule mode",
        &choices,
        Some(usize::from(!setting.reminder)),
        p,
        k,
        |s, i| {
            if let Some(setting) = state(s) {
                setting.reminder = i == 0
            }
        },
    );
    let track = if off {
        track.disabled(true).opacity(0.5)
    } else {
        track
    };
    let mut out = col()
        .w_full()
        .gap(8.)
        .child(heading("Rule mode", tag, p))
        .child(row().child(track));
    if setting.reminder {
        out = out.child(note(
            "A reminder is passed to the agent but never checked.",
            p,
        ));
        let mut when = RadioGroup::new().disabled(off);
        for (first, name) in [
            (false, "Every prompt"),
            (true, "Before the first file change in a turn"),
        ] {
            when = when.item(
                RadioItem::new(name, setting.first_change == first).on_select(
                    move |s: &mut Desktop| {
                        if let Some(setting) = state(s) {
                            setting.first_change = first
                        }
                    },
                ),
            );
        }
        out = out.child(when.build(k).label("When to remind"));
        if rule["states_prohibition"] == true {
            out = out.child(note(
                "This rule says never to do something. As a reminder, the agent is told about it, but Catalyst won’t check it.",
                p,
            ));
        }
    } else {
        let name = "Only on file changes";
        out = out.child(
            row()
                .gap(8.)
                .items_center()
                .child(
                    Switch::new(setting.changes_only)
                        .flat()
                        .control_size(ControlSize::Small)
                        .label(name)
                        .hide_label()
                        .disabled(off)
                        .on_toggle(|s: &mut Desktop| {
                            if let Some(setting) = state(s) {
                                setting.changes_only = !setting.changes_only
                            }
                        })
                        .build(k)
                        .key("rule-changes-only"),
                )
                .child(text(name).font(k.ty.ui).color(p.foreground)),
        );
        let commands = joined(&rule["commands"]).replace('\n', ", ");
        if !commands.is_empty() {
            out = out.child(note(format!("Commands starting with: {commands}"), p));
        }
    }
    let settled = !setting.changed(rule) && !again && own;
    let mut buttons = row().gap(8.).child(small(
        k,
        "Save mode",
        off || settled,
        save_mode,
        "rule-mode-save",
    ));
    if own || again {
        buttons = buttons.child(
            crate::shell::quiet_button(k, "Use suggestion", |b| {
                b.disabled(off).on_press(use_suggestion)
            })
            .key("rule-mode-suggested")
            .press_on_return(),
        );
    }
    out.child(buttons)
}
fn scope_view(s: &Desktop, d: &Draft, rule: &Value, setting: &Setting, p: Palette, k: &Kit) -> El {
    let off = !s.can_change() || d.busy() || s.changes.busy(CHANGE);
    let confirmed = !list(&rule["about"]).is_empty();
    let saved = saved_about(rule);
    let tag = if confirmed {
        Some("Confirmed")
    } else {
        (!saved.is_empty()).then_some("Suggested")
    };
    let title = "Only check these actions";
    let area = TextArea::new(&setting.about)
        .label(title)
        .placeholder("change src/legacy/**\ncommand git push")
        .width(None)
        .wrap_anywhere()
        .read_only(off)
        .on_edit(|s: &mut Desktop| &mut state(s).expect("the rule is open").about);
    let input = setting
        .size
        .field(area, "rule-about", k.ty.mono, p, k, |s| {
            state(s).map(|setting| &mut setting.size)
        });
    let mut out = col()
        .w_full()
        .gap(8.)
        .child(heading(
            title,
            tag.map(|tag| crate::shell::badge(tag, p.neutral, k)),
            p,
        ))
        .child(input)
        .child(note(
            "One per line: change, read or delete with optional paths, network, or command and its first words. Without a scope, every action is checked.",
            p,
        ));
    let words = &setting.about.text;
    let shown = setting.preview.as_ref().filter(|(shown, _)| shown == words);
    let Some((_, preview)) = shown else {
        let same = lines(words).is_empty() || confirmed && *words == saved;
        return out.child(row().child(small(
            k,
            "Review scope",
            off || same,
            review_scope,
            "rule-scope-review",
        )));
    };
    let mut result = col().w_full().gap(8.).role("status");
    let unmatched = joined(&preview["unmatched"]).replace('\n', ", ");
    for (lead, words) in [
        ("Still checked", val(preview, "checked")),
        ("No longer checked", val(preview, "skipped")),
        ("Matches no file here yet", &unmatched),
    ] {
        if !words.is_empty() {
            result = result.child(note(format!("{lead}: {words}"), p))
        }
    }
    out = out.child(result.child(note(
        "An action Catalyst can’t read in full is still checked.",
        p,
    )));
    out.child(row().child(small(
        k,
        "Confirm scope",
        off,
        confirm_scope,
        "rule-scope-confirm",
    )))
}
/// The controls, shown while the rule's own words are as they were saved.
pub(super) fn view(s: &Desktop, d: &Draft, p: Palette, k: &Kit) -> Option<El> {
    let setting = d.setting.as_ref()?;
    let rule = d.original.as_ref()?;
    if !d.untouched() {
        return None;
    }
    let mut out = col()
        .w_full()
        .gap(16.)
        .child(mode_view(s, d, rule, setting, p, k));
    if rule["scope_review"] == true && rule["mode"] == "enforcement" {
        out = out.child(scope_view(s, d, rule, setting, p, k));
    }
    if s.changes.busy(CHANGE) {
        out = out.child(text("Saving…").font(k.ty.ui).color(p.muted).role("status"));
    }
    if let Some(failure) = s.changes.error(CHANGE) {
        let words = crate::changes::in_app_words(failure.text());
        out = out.child(crate::shell::error_note(words, p, k).w_full());
    }
    Some(out)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::{runtime::Failure, startup::Route};
    use serde_json::json;

    const ROOT: &str = "/work/openbox";
    fn hash() -> String {
        "a".repeat(64)
    }
    fn open(extra: Value) -> Desktop {
        let mut rule = json!({"label":"keep-tests","text":"Keep tests","authority":"personal",
            "status":"active","method":"judged","on_violation":"acknowledge","mode":"enforcement",
            "scope":"all","chosen_by":"suggested","text_hash":hash(),"commands":["git push"],
            "scope_review":true,"suggested_about":["change tests/**"],"trigger":{"paths":[]}});
        for (key, value) in extra.as_object().unwrap() {
            rule[key] = value.clone()
        }
        let mut s = Desktop::default();
        s.go(Section::Rules);
        s.scope = Route::Ready;
        s.loading = false;
        s.changes.script = Some(Default::default());
        s.filters.repo = Some(ROOT.into());
        s.docs
            .insert("status", json!({"mode":"standalone","tools":[]}));
        s.docs.insert(
            "rules",
            json!({"repo":ROOT,"mode":"standalone","rules":[rule]}),
        );
        let rule = s.docs["rules"]["rules"][0].clone();
        show_editor(&mut s, &rule, false);
        assert!(
            state(&mut s).is_some(),
            "the editor opened with its setting"
        );
        s
    }
    fn sent(s: &Desktop) -> Vec<String> {
        let script = s.changes.script.as_ref().unwrap();
        script.sent.iter().map(|c| c.argv.join(" ")).collect()
    }

    #[test]
    fn a_mode_names_the_words_it_was_chosen_for() {
        let mut s = open(json!({}));
        state(&mut s).unwrap().changes_only = true;
        save_mode(&mut s);
        save_mode(&mut s);
        assert_eq!(sent(&s).len(), 1);
        for part in [
            "rules mode",
            "keep-tests",
            "enforcement",
            "--changes-only",
            "--command git push",
            "--personal",
            &format!("--expected-text-hash {}", hash()),
        ] {
            assert!(sent(&s)[0].contains(part), "{part} in {}", sent(&s)[0]);
        }
        s.answer(Err(Failure::new("not_confirmed", "Nothing was changed")));
        assert!(state(&mut s).is_some(), "it stays open to try again");
        let setting = state(&mut s).unwrap();
        setting.reminder = true;
        setting.first_change = true;
        save_mode(&mut s);
        assert!(sent(&s)[1].contains("--when first-change"));
        s.answer(Ok(json!({"schema_version":1,"event":"result","ok":true})));
        assert!(s.rules.drafts.is_empty());
    }

    #[test]
    fn a_scope_is_confirmed_only_as_it_was_shown() {
        let mut s = open(json!({}));
        confirm_scope(&mut s);
        assert!(sent(&s).is_empty(), "nothing was shown yet");
        review_scope(&mut s);
        assert!(sent(&s)[0].contains("--about change tests/**"));
        assert!(sent(&s)[0].contains("--preview"));
        state(&mut s).unwrap().about = TextEdit::new("network");
        let shown = json!({"schema_version":1,"preview":{"checked":"tests","skipped":"the rest"}});
        s.answer(Ok(shown.clone()));
        assert!(
            state(&mut s).unwrap().preview.is_none(),
            "it was for other words"
        );
        review_scope(&mut s);
        s.answer(Ok(shown));
        confirm_scope(&mut s);
        assert!(sent(&s)[2].contains("--about network"));
        assert!(!sent(&s)[2].contains("--preview"));
    }

    #[test]
    fn rewording_the_rule_puts_its_setting_away() {
        let mut s = open(json!({}));
        draft::active_mut(&mut s).unwrap().text = TextEdit::new("Keep all tests");
        save_mode(&mut s);
        use_suggestion(&mut s);
        assert!(sent(&s).is_empty());
    }
}
