//! Repository-scoped rules. The CLI checks and saves every change.
mod actions;
mod check;
mod draft;
mod editor;
#[cfg(test)]
mod live_tests;
mod probation;
mod selector;
mod setting;
#[cfg(any(test, feature = "fixture-preview"))]
mod simulator;
#[cfg(test)]
mod tests;
use crate::{
    Desktop, Section,
    pages::provider,
    shell::{heading, label},
    theme::{Palette, dialog_button, outlined, tinted_button},
};
use draft::Draft;
use rune::{El, ScrollSpec, TextEdit, col, el, row, text};
use rune_kit::{
    Button, ButtonVariant, ControlSize, Kit, Select, SelectAppearance, TextInput, glyphs,
};
use serde_json::Value;
use std::collections::{HashMap, HashSet};

#[derive(Default)]
pub struct State {
    picker: bool,
    show_new: bool,
    wanted: Option<String>,
    expanded: HashSet<String>,
    drafts: HashMap<String, Draft>,
    pages: HashMap<String, usize>,
    searching: bool,
    error: Option<String>,
    compilation_error: Option<(String, String)>,
    deleting: Option<(String, Value)>,
    softened: bool,
    preview: Option<(String, Value)>,
    /// What checking every rule of a project ended with.
    compiled: Option<(String, Value)>,
    /// Numbers each save, so a stopped one never answers for the next.
    attempt: u64,
    #[cfg(any(test, feature = "fixture-preview"))]
    store: simulator::Store,
    probing: Option<String>,
    hidden: HashSet<String>,
    /// Project folders chosen here, newest first.
    chosen: Vec<String>,
    /// The words Add rule opens on once a project is chosen.
    start_with: Option<String>,
    choosing: bool,
    pick_error: Option<&'static str>,
}

#[cfg(any(test, feature = "fixture-preview"))]
pub(crate) fn seed(s: &mut Desktop, tape: &Value) -> Result<(), String> {
    let mut store = simulator::Store::default();
    for record in list(&tape["entries"]) {
        let args = list(&record["args"]);
        if args.len() == 5
            && args[..4] == ["rules", "show", "--local", "--repo"]
            && args[4] == record["body"]["repo"]
        {
            store.seed(&record["body"])?;
        }
    }
    s.rules.store = store;
    Ok(())
}

fn can_write(s: &Desktop) -> bool {
    simulated(s) || live(s)
}
/// The CLI can change the rules shown here. Organization rules are read-only.
fn live(s: &Desktop) -> bool {
    s.can_change()
        && !s.in_setup
        && s.nav.current() == Section::Rules
        && local(s)
        && current(s).is_some_and(|repo| {
            let rules = doc(s, "rules");
            rules["rules"].is_array() && of_project(rules, repo)
        })
}
/// The rules are the ones from before. They may have been changed elsewhere,
/// and a change here would put the old words back.
fn unsure(s: &Desktop) -> bool {
    ["rules", "status"].iter().any(|name| s.shown.unread(name))
}
/// An offline recording that keeps its own rules.
fn simulated(s: &Desktop) -> bool {
    #[cfg(any(test, feature = "fixture-preview"))]
    return s.preview.is_some()
        && s.reader.is_none()
        && !s.closed
        && !s.in_setup
        && !s.loading
        && s.error.is_none()
        && s.scope == crate::startup::Route::Ready
        && s.nav.current() == Section::Rules
        && local(s)
        && current(s).is_some_and(|repo| {
            s.rules.store.has(repo)
                && doc(s, "rules")["repo"] == repo
                && doc(s, "rules")["mode"] == "standalone"
        });
    #[cfg(not(any(test, feature = "fixture-preview")))]
    {
        let _ = s;
        false
    }
}
fn doc<'a>(s: &'a Desktop, name: &str) -> &'a Value {
    s.docs.get(name).unwrap_or(&Value::Null)
}
fn list(v: &Value) -> &[Value] {
    v.as_array().map_or(&[], Vec::as_slice)
}
fn val<'a>(v: &'a Value, k: &str) -> &'a str {
    v[k].as_str().unwrap_or_default()
}
fn count(v: &Value, k: &str) -> u64 {
    v[k].as_u64().unwrap_or_default()
}
fn basename(root: &str) -> &str {
    root.trim_end_matches(['/', '\\'])
        .rsplit(['/', '\\'])
        .next()
        .filter(|v| !v.is_empty())
        .unwrap_or(root)
}
fn projects(sessions: &Value, chosen: &[String], selected: Option<&str>) -> Vec<(String, String)> {
    let mut unique = HashSet::new();
    let roots: Vec<_> = chosen
        .iter()
        .map(String::as_str)
        .chain(
            list(&sessions["sessions"])
                .iter()
                .map(|r| val(r, "project_root")),
        )
        .chain(selected)
        .filter(|r| !r.trim().is_empty() && unique.insert(*r))
        .collect();
    let mut names = HashMap::new();
    for &root in &roots {
        *names.entry(basename(root)).or_insert(0) += 1
    }
    roots
        .into_iter()
        .map(|root| {
            let name = basename(root);
            (
                root.to_owned(),
                if names[name] > 1 { root } else { name }.to_owned(),
            )
        })
        .collect()
}
fn current(s: &Desktop) -> Option<&str> {
    s.filters.repo.as_deref().or_else(|| {
        list(&doc(s, "sessions")["sessions"])
            .iter()
            .filter_map(|r| r["project_root"].as_str())
            .find(|v| !v.trim().is_empty())
    })
}
/// Whether these rules were read for the project in this folder.
fn of_project(rules: &Value, root: &str) -> bool {
    let named = rules["read_for"].as_str().or(rules["repo"].as_str());
    named.is_none_or(|folder| folder.is_empty() || folder == root)
}
/// The project on screen, when its rules were read for another one.
pub(crate) fn moved(s: &Desktop) -> bool {
    let rules = doc(s, "rules");
    !rules.is_null() && current(s).is_some_and(|root| !of_project(rules, root))
}
fn local(s: &Desktop) -> bool {
    doc(s, "status")["mode"] == "standalone"
}
fn rule_text(rule: &Value) -> &str {
    ["text", "instruction", "label"]
        .into_iter()
        .map(|k| val(rule, k))
        .find(|t| !t.is_empty())
        .unwrap_or_default()
}
fn matches_rule(rule: &Value, query: &str) -> bool {
    rule_text(rule)
        .to_lowercase()
        .contains(&query.trim().to_lowercase())
}
fn editable(rule: &Value, local: bool) -> bool {
    local && matches!(val(rule, "authority"), "personal" | "repo")
}
fn ready(hooks: &Value, root: &str) -> bool {
    let entries = list(&hooks["hooks"]);
    hooks["repository"] == root
        && hooks["ready"] == true
        && entries.len() == 2
        && ["post-commit", "prepare-commit-msg"].iter().all(|name| {
            entries
                .iter()
                .any(|h| h["name"] == *name && h["state"] == "ready")
        })
}
pub(crate) fn leave(s: &mut Desktop) {
    draft::leave(s);
    s.rules.deleting = None;
    s.rules.picker = false;
    s.rules.probing = None;
}
pub(crate) fn modal(s: &Desktop) -> bool {
    if s.nav.current() != Section::Rules {
        return false;
    }
    if s.rules.probing.is_some() {
        return true;
    }
    s.rules.deleting.is_some()
        || current(s)
            .and_then(|r| s.rules.drafts.get(r))
            .is_some_and(|d| d.full)
}
pub(crate) fn recheck(s: &mut Desktop) {
    if can_write(s)
        && !modal(s)
        && !s.changes.busy(actions::RECHECK)
        && list(&doc(s, "rules")["rules"])
            .iter()
            .any(|r| editable(r, true) && r["method"] == "uncompiled")
    {
        actions::recheck_all(s);
    }
}
fn start(s: &mut Desktop, value: &str) {
    if !local(s) {
        return;
    }
    if let Some(root) = current(s).map(str::to_owned) {
        s.rules.error = None;
        s.rules.softened = false;
        s.rules
            .drafts
            .entry(root.clone())
            .or_insert_with(|| Draft::new(value, &root));
        s.rules.show_new = false;
    }
}
pub fn new_rule(s: &mut Desktop) {
    if s.nav.current() != Section::Rules {
        s.go(Section::Rules)
    }
    if s.nav.current() != Section::Rules {
        return;
    }
    if s.loading {
        s.rules.show_new = true
    } else {
        start(s, "")
    }
}
pub fn choose_project(s: &mut Desktop) {
    if s.nav.current() != Section::Rules {
        s.go(Section::Rules)
    }
    if s.nav.current() == Section::Rules {
        s.rules.picker = true
    }
}
pub fn open_rule(s: &mut Desktop, id: String) {
    s.go(Section::Rules);
    if s.nav.current() == Section::Rules && s.error.is_none() {
        s.rules.wanted = Some(id);
        // In-memory reads may already have delivered the selected repository.
        if !s.loading {
            loaded(s)
        }
    }
}
fn line(p: Palette) -> El {
    el().w_full().h(1.).fill(p.border)
}
fn card(title: &str, p: Palette, extra: Option<El>) -> El {
    let mut bar = row()
        .w_full()
        .px(24.)
        .py(16.)
        .items_center()
        .child(heading(title, p).h(24.).grow(1.).min_w(0.).shrink());
    if let Some(control) = extra {
        bar = bar.child(control)
    }
    col()
        .w_full()
        .padding(1.)
        .radius(12.)
        .border(1., p.border)
        .fill(p.card)
        .shadow(1., 3., rune::Color::BLACK.alpha(0.08))
        .child(bar)
}
fn button(name: impl Into<String>, change: impl Fn(&mut Desktop) + 'static) -> Button {
    Button::new(name.into())
        .variant(ButtonVariant::Outline)
        .control_size(ControlSize::Small)
        .on_press(change)
}
fn link(name: &str, p: Palette, change: impl Fn(&mut Desktop) + 'static) -> El {
    row()
        .role("button")
        .label(name)
        .focusable(true)
        .focus_ring(2., -2., p.ring)
        .h(32.)
        .px(12.)
        .items_center()
        .radius(8.)
        .hover_fill(p.hover)
        .on_press(change)
        .child(label(name, 14., 500., p.primary))
}
fn badge(name: &str, p: Palette) -> El {
    let tone = match name {
        "Warn" | "Needs attention" => p.warning,
        "Block" => p.danger,
        "Ready" => p.success,
        "Reminder" | "Approval required" => p.neutral,
        _ => p.info,
    };
    toned(name, tone)
}
fn toned(name: &str, tone: rune_kit::StateColors) -> El {
    row()
        .px(9.)
        .h(24.)
        .center()
        .radius(12.)
        .fill(tone.bg)
        .border(1., tone.border)
        .child(label(name, 12., 500., tone.fg))
}
fn entry(title: &str, detail: &str, p: Palette) -> El {
    row().w_full().px(24.).py(16.).gap(12.).items_start().child(
        col()
            .min_w(0.)
            .shrink()
            .grow(1.)
            .gap(2.)
            .child(
                text(title.to_owned())
                    .font(rune::TextStyle::new(14., 500.).lh(20.))
                    .color(p.foreground)
                    .wrap_anywhere(),
            )
            .child(
                text(detail.to_owned())
                    .font(rune::TextStyle::new(12., 400.).lh(18.))
                    .color(p.muted)
                    .wrap_anywhere(),
            ),
    )
}
fn builtin(s: &Desktop, p: Palette) -> El {
    let device = if s.windows { "PC" } else { "Mac" };
    let mut out = card(
        "Built-in checks",
        p,
        Some(link("Change…", p, |s| {
            s.go(Section::Settings);
            if s.nav.current() == Section::Settings {
                s.settings_tab = "safety".into()
            }
        })),
    );
    for (name, detail, mode) in [
        (
            "Risky actions".to_owned(),
            "Catalyst warns about risky commands and misleading instructions.".to_owned(),
            "Warn",
        ),
        (
            format!("Private data leaving this {device}"),
            format!("Catalyst asks before detected private data leaves this {device}."),
            "Ask",
        ),
        (
            "Protected files".to_owned(),
            "Agents can’t change protected files.".to_owned(),
            "Block",
        ),
    ] {
        out = out
            .child(line(p))
            .child(entry(&name, &detail, p).child(badge(mode, p)))
    }
    out
}
fn hooks(s: &Desktop, root: &str, p: Palette, k: &Kit) -> El {
    let doc = doc(s, "hooks");
    let waiting = s.loading && doc.is_null();
    let valid = doc["repository"] == root;
    let mut out = card("Link commits to chats", p, None).child(line(p));
    let mut explanation = String::new();
    let status = if waiting {
        badge("Checking…", p)
    } else if !valid {
        button("Check again", Desktop::refresh).build(k)
    } else if ready(doc, root) {
        badge("Ready", p)
    } else if doc["can_install"] == true && s.can_change() {
        let root = root.to_owned();
        crate::theme::secondary_button(k, "Set up", |b| {
            b.disabled(s.changes.busy("git-hooks"))
                .on_press(move |s: &mut Desktop| actions::stamp_commits(s, &root))
        })
        .key("rules-stamp-commits")
    } else {
        explanation = list(&doc["hooks"])
            .iter()
            .filter(|h| h["state"] != "ready")
            .map(|h| val(h, "detail"))
            .collect::<Vec<_>>()
            .join(" ");
        badge("Needs attention", p)
    };
    out = out.child(
        entry(
            "Adds a note to each commit saying which chat made it.",
            &explanation,
            p,
        )
        .child(status),
    );
    if let Some(failure) = s.changes.error("git-hooks") {
        out = out.child(col().w_full().px(24.).pb(16.).child(
            crate::shell::error_note(crate::changes::in_app_words(failure.text()), p, k).w_full(),
        ));
    }
    let attribution = &doc["attribution"];
    if valid && ready(doc, root) && attribution["state"] == "unavailable" {
        out = out.child(line(p)).child(
            entry(
                provider(val(attribution, "provider")),
                val(attribution, "detail"),
                p,
            )
            .child(badge("Can’t record commits", p)),
        );
    }
    out
}
fn select_project(s: &mut Desktop, repo: String) {
    if let Some(d) = draft::active_mut(s) {
        d.invalidate();
    }
    s.rules.deleting = None;
    s.rules.error = None;
    s.rules.softened = false;
    s.filters.repo = Some(repo);
    s.rules.pages.clear();
    s.rules.wanted = None;
    s.refresh();
}
/// Asks for a project folder. `start` opens Add rule on those words after.
fn add_project(s: &mut Desktop, start: Option<&str>, tx: &mut rune::Tx) {
    if !s.can_change() || s.rules.choosing {
        return;
    }
    s.rules.choosing = true;
    s.rules.pick_error = None;
    s.rules.start_with = start.map(str::to_owned);
    tx.open_folder(
        rune::FileDialogOptions {
            title: "Choose a project".into(),
            ..rune::FileDialogOptions::new().add_to_recent(false)
        },
        |s: &mut Desktop, result, _| {
            let picked = result.map(|path| {
                path.and_then(|path| path.to_str().map(str::to_owned))
                    .filter(|path| !path.is_empty())
            });
            picked_project(s, picked.map_err(drop))
        },
    );
}
fn picked_project(s: &mut Desktop, picked: Result<Option<String>, ()>) {
    if !std::mem::take(&mut s.rules.choosing) || s.nav.current() != Section::Rules {
        return;
    }
    match picked {
        Ok(Some(path)) if s.can_change() => {
            if !s.rules.chosen.contains(&path) {
                s.rules.chosen.insert(0, path.clone());
            }
            select_project(s, path);
        }
        Ok(_) => s.rules.start_with = None,
        Err(()) => {
            s.rules.start_with = None;
            s.rules.pick_error = Some("Catalyst could not open the folder picker. Try again.");
        }
    }
}
/// Before there is a project: a rule to start from, then its folder.
fn first_rule(k: &Kit, p: Palette) -> El {
    let choose = |name: &'static str, start: Option<&'static str>, quiet: bool| {
        let press = move |s: &mut Desktop, tx: &mut rune::Tx| add_project(s, start, tx);
        if quiet {
            crate::shell::quiet_button(k, name, |b| b.on_press_tx(press))
        } else {
            crate::theme::secondary_button(k, name, |b| b.on_press_tx(press))
        }
        .press_on_return()
    };
    let mut examples = row().gap(8.).flex_wrap();
    for words in [
        "Never change config.json",
        "Never commit .env files",
        "Don’t add features I didn’t ask for",
    ] {
        examples = examples.child(choose(words, Some(words), false));
    }
    col()
        .w_full()
        .px(24.)
        .py(16.)
        .gap(12.)
        .child(
            text("Start from an example, or write your own. A rule belongs to a project, so you choose the project folder next.")
                .font(k.ty.ui)
                .color(p.foreground)
                .wrap(),
        )
        .child(examples)
        .child(
            row()
                .gap(8.)
                .flex_wrap()
                .child(choose("Write your own…", Some(""), true).key("rule-write-own"))
                .child(choose("Add project…", None, true).key("rule-add-project")),
        )
}
fn toolbar(s: &Desktop, p: Palette, k: &Kit, width: f32, layers: &mut Vec<El>) -> El {
    let gutter = crate::shell::page_gutter(s, width);
    let root = current(s);
    let repos = projects(
        doc(s, "sessions"),
        &s.rules.chosen,
        s.filters.repo.as_deref(),
    );
    let mut header = row()
        .key("page-header")
        .w_full()
        .px(gutter)
        .py(10.)
        .items_center()
        .gap(8.)
        .flex_wrap()
        .child(heading("Rules", p).grow(1.));
    if let Some(selected) =
        root.and_then(|root| repos.iter().find(|r| r.0 == root).map(|r| r.1.clone()))
    {
        let mut labels: Vec<_> = repos.iter().map(|row| row.1.clone()).collect();
        if simulated(s) || s.can_change() {
            labels.push("Add project…".into())
        }
        let width = crate::theme::fit_select(&selected, k).clamp(106., 192.);
        header = header.child(
            Select::new("rule-project", &labels)
                .label("Project")
                .appearance(SelectAppearance::Field)
                .width(width)
                .menu_width(204.)
                .current(Some(&selected))
                .open(s.rules.picker)
                .on_toggle(|s: &mut Desktop| s.rules.picker = !s.rules.picker)
                .on_close(|s: &mut Desktop| s.rules.picker = false)
                .on_choose(move |s: &mut Desktop, name, tx| {
                    s.rules.picker = false;
                    if name == "Add project…" && s.can_change() {
                        add_project(s, None, tx);
                        return;
                    }
                    if let Some((repo, _)) = repos.iter().find(|r| r.1 == name).or_else(|| {
                        repos
                            .iter()
                            .find(|r| r.0 == "/workspace/openbox" && name == "Add project…")
                    }) {
                        select_project(s, repo.clone())
                    }
                })
                .build(&crate::theme::form_fields(k, p), layers)
                .px(5.)
                .fill(crate::theme::control_on_page(k, p))
                .h(32.)
                .border(1., p.input),
        );
    }
    header = header.child(
        // In a narrow window the box folds to its magnifier until it is used.
        crate::shell::Search {
            edit: &s.search,
            label: "Search rules",
            window: width,
            focused: s.rules.searching,
            on_edit: |s| &mut s.search,
            on_change: |s, _| s.rules.pages.clear(),
            on_focus: |s, within| s.rules.searching = within,
        }
        .build(k, p)
        .key("rules-search"),
    );
    if local(s) {
        let unchecked = list(&doc(s, "rules")["rules"])
            .iter()
            .any(|r| editable(r, true) && r["method"] == "uncompiled");
        let recheck = crate::theme::secondary_button(k, "Recheck all", |b| {
            b.disabled(!can_write(s) || !unchecked || s.changes.busy(actions::RECHECK))
                .on_press(self::recheck)
        });
        let active = root.is_some_and(|r| s.rules.drafts.contains_key(r));
        header = header.child(recheck.key("rule-recheck-all").w(103.)).child(
            button("Add rule", |s| {
                if draft::active_mut(s).is_some() {
                    draft::cancel(s)
                } else {
                    new_rule(s)
                }
            })
            .variant(ButtonVariant::Contrast)
            .icon(&glyphs::PLUS)
            .disabled(root.is_none())
            .build(k)
            .key("rules-add")
            .w(98.)
            .fill(p.primary)
            .expanded(active),
        );
    }
    let mut out = col().w_full().child(header);
    if !local(s) {
        let tools: Vec<_> = list(&doc(s, "status")["tools"])
            .iter()
            .filter(|t| t["installed"] == true || t["governed"] == true)
            .map(|t| val(t, "provider"))
            .collect();
        if tools.len() > 1 {
            let mut tabs = row().w_full().px(gutter).gap(8.).flex_wrap();
            let active = s.filters.provider.as_deref().unwrap_or(tools[0]);
            for id in tools {
                let name = provider(id);
                let chosen = id == active;
                let key = id.to_owned();
                tabs = tabs.child(
                    button(name, move |s| {
                        s.filters.provider = Some(key.clone());
                        s.rules.pages.clear();
                        s.refresh()
                    })
                    .pressed(chosen)
                    .variant(ButtonVariant::Ghost)
                    .build(k),
                );
            }
            out = out.child(tabs);
        }
    }
    out.child(line(p))
}

fn response(rule: &Value) -> &'static str {
    if rule["method"] == "judged"
        && rule["trigger"]["selector"]["version"] != 2
        && (rule["mode"] == "reminder" || rule["mode"].is_null() && rule["class"] == "workflow")
    {
        return "Reminder";
    }
    match val(rule, "on_violation") {
        "block" => "Block",
        "warn" => "Warn",
        "acknowledge" | "approve" => "Ask",
        "" if rule["method"] == "exact" => "Block",
        "" => "Ask",
        _ => "",
    }
}
fn scope(v: &str) -> &str {
    match v {
        "org" => "Organization",
        "group" => "Your groups",
        "repo" => "This project",
        "personal" => "All projects",
        _ => v,
    }
}
fn rule_key(rule: &Value, root: &str) -> String {
    let source = rule["source_file"]
        .as_str()
        .unwrap_or(val(rule, "scope_type"));
    format!(
        "{root}:{}:{source}:{}",
        val(rule, "rule_uid"),
        val(rule, "label")
    )
}
fn state(rule: &Value) -> &'static str {
    if rule["status"] == "disabled" {
        "Off"
    } else if rule["status"] == "probation" {
        "Testing · stops nothing yet"
    } else if rule["method"] == "exact" || rule["trigger"]["selector"]["version"] == 2 {
        "Active · Clear rule"
    } else if rule["method"] == "judged" {
        "Active · Needs judgment"
    } else {
        "Draft · not checked yet"
    }
}
pub fn loaded(s: &mut Desktop) {
    if s.nav.current() != Section::Rules {
        return;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if simulated(s)
        && let Some(repo) = current(s)
    {
        let current_doc = s.rules.store.show(repo);
        s.docs.insert("rules", current_doc);
    }
    if std::mem::take(&mut s.rules.show_new) {
        start(s, "")
    }
    if let Some(words) = s.rules.start_with.take()
        && can_write(s)
    {
        start(s, &words)
    }
    let Some(id) = s.rules.wanted.take() else {
        return;
    };
    let Some(root) = current(s).map(str::to_owned) else {
        return;
    };
    let data = doc(s, "rules");
    if !of_project(data, &root) {
        return;
    }
    let Some(rule) = list(&data["rules"]).iter().find(|r| r["label"] == id) else {
        return;
    };
    let key = rule_key(rule, &root);
    if editable(rule, local(s)) {
        let draft = Draft::edit(rule, &root);
        s.rules.drafts.entry(root).or_insert(draft);
    }
    s.rules.expanded.insert(key);
}
fn toggle(s: &mut Desktop, key: &str) {
    if !s.rules.expanded.remove(key) {
        s.rules.expanded.insert(key.to_owned());
    }
}
fn rule_row(s: &Desktop, rule: &Value, root: &str, p: Palette, k: &Kit) -> El {
    if can_write(s) && editable(rule, true) {
        return editable_row(s, rule, root, p, k);
    }
    let key = rule_key(rule, root);
    let expanded = s.rules.expanded.contains(&key);
    let location = match val(rule, "authority") {
        "personal" => "All projects",
        "repo" => basename(root),
        _ => scope(val(rule, "scope_type")),
    };
    let name = rule_text(rule);
    let info = format!("{location} · {}", state(rule));
    let mut bar = entry(name, &info, p)
        .role("button")
        .label(name)
        .focusable(true)
        .expanded(expanded)
        .on_press(move |s: &mut Desktop| toggle(s, &key))
        .focus_ring(2., -2., p.ring)
        .hover_fill(p.hover);
    let mode = response(rule);
    if !(mode.is_empty() || local(s) && rule["method"] == "uncompiled") {
        bar = bar.child(badge(mode, p))
    }
    let mut body = col().w_full().child(line(p)).child(bar);
    if !expanded {
        return body;
    }
    let mut details = col().w_full().px(24.).pb(16.).gap(8.);
    let selector = &rule["trigger"]["selector"];
    for (name, value) in [
        ("Rule", val(rule, "label")),
        ("Source", val(rule, "source_file")),
        ("How it works", val(rule, "explanation")),
        ("Note", val(rule, "note")),
        ("Server", val(selector, "server")),
        ("Operation", val(selector, "operation")),
        ("If a check fails", val(rule, "failure_behavior")),
    ] {
        if !value.is_empty() {
            details = details.child(
                label(format!("{name} · {value}"), 14., 400., p.secondary_text).wrap_anywhere(),
            )
        }
    }
    for path in list(&rule["trigger"]["paths"])
        .iter()
        .filter_map(Value::as_str)
    {
        details = details.child(
            text(path.to_owned())
                .font(k.ty.mono)
                .color(p.foreground)
                .wrap_anywhere(),
        )
    }
    if rule["status"] == "probation" {
        let metrics = &rule["probation"];
        let message = if metrics["measured"] == true {
            format!(
                "{} evaluated · {} would have stopped · {} confirmed",
                count(metrics, "evaluated"),
                count(metrics, "would_have_stopped"),
                count(metrics, "confirmed_real")
            )
        } else {
            "Not measured".to_owned()
        };
        details = details.child(label(message, 14., 500., p.foreground));
        for event in list(&metrics["actions"]) {
            details = details.child(label(
                format!("{} · {}", val(event, "tool"), val(event, "at")),
                12.,
                400.,
                p.muted,
            ));
        }
    }
    if editable(rule, local(s)) {
        let rule = rule.clone();
        let root = root.to_owned();
        let disabled = s.rules.drafts.contains_key(&root);
        details = details.child(
            row().child(
                button("Edit rule", move |s| {
                    if local(s) && current(s) == Some(&root) {
                        s.rules
                            .drafts
                            .entry(root.clone())
                            .or_insert_with(|| Draft::edit(&rule, &root));
                    }
                })
                .build(k)
                .disabled(disabled),
            ),
        )
    }
    body = body.child(details);
    body
}
fn group(s: &Desktop, title: &str, root: &str, rows: &[&Value], p: Palette, k: &Kit) -> El {
    let mut out = card(title, p, None);
    let shown: Vec<_> = rows
        .iter()
        .filter(|rule| matches_rule(rule, &s.search.text))
        .collect();
    if shown.is_empty() {
        let searching = !s.search.text.trim().is_empty();
        let mut body = col().w_full().px(24.).py(16.).gap(12.).child(
            text(if searching {
                "No matching rules."
            } else {
                "No rules for this project yet."
            })
            .font(k.ty.ui)
            .color(p.muted),
        );
        if local(s) && !searching {
            let mut examples = row().w_full().flex_wrap().gap(8.);
            for example in [
                "Never change config.json",
                "Never commit .env files",
                "Don’t add features I didn’t ask for",
            ] {
                examples = examples.child(
                    outlined(button(example, move |s| start(s, example)).build(k), k)
                        .disabled(s.rules.drafts.contains_key(root)),
                );
            }
            body = body.child(examples)
        }
        return out.child(line(p)).child(body);
    }
    let pages = shown.len().div_ceil(10);
    let page = s
        .rules
        .pages
        .get(title)
        .copied()
        .unwrap_or(0)
        .min(pages - 1);
    for rule in shown.into_iter().skip(page * 10).take(10) {
        out = out.child(rule_row(s, rule, root, p, k))
    }
    if pages > 1 {
        let prev = title.to_owned();
        let next = prev.clone();
        out = out.child(line(p)).child(
            row()
                .w_full()
                .px(24.)
                .py(12.)
                .items_center()
                .justify_between()
                .child(
                    button("Previous", move |s| {
                        s.rules.pages.insert(prev.clone(), page.saturating_sub(1));
                    })
                    .build(k)
                    .disabled(page == 0),
                )
                .child(label(
                    format!("Page {} of {pages}", page + 1),
                    14.,
                    400.,
                    p.muted,
                ))
                .child(
                    button("Next", move |s| {
                        s.rules
                            .pages
                            .insert(next.clone(), (page + 1).min(pages - 1));
                    })
                    .build(k)
                    .disabled(page + 1 == pages),
                ),
        );
    }
    out
}
fn model(s: &Desktop, p: Palette, k: &Kit) -> El {
    let model = doc(s, "model");
    if model.is_null() {
        return col()
            .key("model-warning")
            .w_full()
            .px(17.)
            .py(13.)
            .gap(2.)
            .radius(12.)
            .fill(p.error_surface)
            .child(
                text("Catalyst can’t check rules right now")
                    .font(k.ty.ui_medium)
                    .color(p.danger.fg),
            )
            .child(
                text("Start the local model in Settings › Resources, then choose Recheck all.")
                    .font(k.ty.ui)
                    .color(p.danger.fg)
                    .wrap(),
            );
    }
    let compilation = &model["compilation"];
    let tool = val(compilation, "provider");
    let reason = val(compilation, "reason");
    if !reason.is_empty() || tool.is_empty() {
        return row()
            .w_full()
            .padding(16.)
            .gap(8.)
            .radius(12.)
            .fill(p.warning_surface)
            .items_center()
            .child(
                label(
                    if !reason.is_empty() {
                        reason
                    } else {
                        "Choose a default model in Settings to check rules."
                    },
                    14.,
                    400.,
                    p.warning.fg,
                )
                .grow(1.)
                .shrink()
                .wrap(),
            )
            .child(button("Open Settings", |s| s.go(Section::Settings)).build(k));
    }
    let mut details = col().items_start().child(
        link("Details", p, |s| toggle(s, "model"))
            .px(0.)
            .key("rules-details")
            .expanded(s.rules.expanded.contains("model")),
    );
    if s.rules.expanded.contains("model") {
        let name = match val(compilation, "model") {
            "" | "default" => format!("{}'s default model", provider(tool)),
            model => format!("{} · {}", crate::setup::model_name(model), provider(tool)),
        };
        let device = if s.windows { "PC" } else { "Mac" };
        details=details.child(label(format!("{name} turns new rules into checks. Catalyst then checks each action against them on this {device}."),12.,400.,p.muted).wrap())
            .child(link("Change model",p,|s|s.go(Section::Settings)));
    }
    details
}
#[cfg(any(test, feature = "fixture-preview"))]
pub(crate) fn poll(s: &mut Desktop, now: f64, tx: &mut rune::Tx) -> bool {
    draft::poll(s, now, tx)
}

pub(crate) fn overlay(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    editor::overlay(s, p, k, layers);
    if layers.is_empty() {
        probation::overlay(s, p, k, layers)
    }
}

pub(crate) fn editing(s: &Desktop) -> bool {
    current(s).is_some_and(|root| s.rules.drafts.contains_key(root))
}
/// The name of the first rule on the page that opens for editing.
pub(crate) fn first_editable(s: &Desktop, judged: bool) -> Option<String> {
    let rule = list(&doc(s, "rules")["rules"])
        .iter()
        .find(|r| editable(r, local(s)) && (!judged || r["method"] == "judged"))?;
    Some(format!("rule-edit-{}", val(rule, "label")))
}

fn show_editor(s: &mut Desktop, rule: &Value, recheck: bool) {
    let Some(root) = current(s).map(str::to_owned) else {
        return;
    };
    if unsure(s) || !editable(rule, local(s)) || !list(&doc(s, "rules")["rules"]).contains(rule) {
        return;
    }
    let mut form = Draft::edit(rule, &root);
    form.recheck = recheck;
    s.rules.drafts.insert(root, form);
    s.rules.error = None;
}

fn editable_row(s: &Desktop, rule: &Value, root: &str, p: Palette, k: &Kit) -> El {
    let busy = s.changes.busy(actions::CHANGE) || unsure(s);
    let id = val(rule, "label");
    let name = rule_text(rule);
    let edited = rule.clone();
    let delete = rule.clone();
    let key_root = root.to_string();
    let remove = move |s: &mut Desktop| {
        if actions::selected(s, &key_root, &delete) {
            s.rules.deleting = Some((key_root.clone(), delete.clone()));
            s.rules.error = None
        }
    };
    let shortcut = remove.clone();
    let caption = text(name.to_owned())
        .font(rune::TextStyle::new(14., 600.).lh(20.))
        .color(p.foreground)
        .role("button")
        .label(name)
        .help(name)
        .focusable(true)
        .press_on_return()
        .focus_ring(2., 0., p.ring)
        .key(format!("rule-edit-{id}"))
        .w_full()
        .truncate()
        .on_key(move |s: &mut Desktop, e, _| {
            if matches!(e.key, rune::Key::Delete | rune::Key::Backspace) {
                shortcut(s);
                true
            } else {
                false
            }
        })
        .on_press(move |s: &mut Desktop| show_editor(s, &edited, false));
    let mode = response(rule);
    let mut mark = row().min_w(56.);
    if !mode.is_empty() && rule["method"] != "uncompiled" {
        mark = mark.child(badge(mode, p));
    }
    let location = if rule["authority"] == "personal" {
        "All projects"
    } else {
        basename(root)
    };
    let testing = rule["status"] == "probation";
    let mut info = col().min_w(0.).grow(1.).shrink().gap(2.).child(caption);
    let mut controls = row().gap(8.).items_center();
    if testing {
        let choice = rule.clone();
        let arm = rule.clone();
        let label_text = match val(rule, "method") {
            "exact" => "Testing · stops nothing yet · Clear rule",
            "judged" => "Testing · stops nothing yet · Needs judgment",
            _ => "Testing · stops nothing yet",
        };
        info = info
            .child(
                row()
                    .items_center()
                    .flex_wrap()
                    .child(label(format!("{location} · "), 12., 400., p.muted))
                    .child(
                        link(label_text, p, move |s| probation::show(s, &choice))
                            .h(18.)
                            .px(0.)
                            .key(format!("rule-testing-{id}")),
                    ),
            )
            .child(
                text(probation::summary(rule))
                    .font(k.ty.small.lh(18.))
                    .color(p.muted)
                    .wrap(),
            );
        controls = controls.child(
            crate::theme::secondary_button(k, "Activate rule", |b| {
                b.disabled(busy || rule["method"] == "uncompiled")
                    .on_press(move |s: &mut Desktop| probation::arm(s, &arm))
            })
            .key(format!("rule-arm-{id}")),
        );
    } else {
        info = info.child(
            text(format!("{location} · {}", state(rule)))
                .font(k.ty.small.lh(18.))
                .color(p.muted)
                .wrap(),
        );
    }
    let old = rule.clone();
    let change = old.clone();
    let project = root.to_owned();
    controls = controls
        .child(
            link("Recheck", p, move |s| show_editor(s, &old, true))
                .key(format!("rule-recheck-{id}")),
        )
        .child(
            link(
                "Delete",
                Palette {
                    primary: p.destructive,
                    ..p
                },
                remove,
            )
            .key(format!("rule-delete-{id}")),
        )
        .child(
            rune_kit::Switch::new(rule["status"] != "disabled")
                .label("On")
                .control_size(ControlSize::Regular)
                .hide_label()
                .flat()
                .disabled(busy)
                .on_toggle(move |s: &mut Desktop| actions::set_enabled(s, &project, &change))
                .build(k)
                .key(format!("rule-switch-{id}")),
        );
    col().w_full().child(line(p)).child(
        row()
            .w_full()
            .px(24.)
            .py(16.)
            .gap(16.)
            .items_center()
            .hover_fill(p.hover)
            .child(mark)
            .child(info)
            .child(controls),
    )
}

/// The model a check used, and what the CLI last said about its timing.
fn timing(s: &Desktop, key: &str, p: Palette, k: &Kit) -> Vec<El> {
    const OPEN: &str = "timing-details";
    let events = s.changes.progress(key);
    let Some(latest) = events.iter().rfind(|e| e["event"] == "compilation") else {
        return Vec::new();
    };
    let mut out = Vec::new();
    if !val(latest, "model").is_empty() {
        let model = format!("Model: {}", val(latest, "model"));
        out.push(label(model, 12., 400., p.muted).wrap());
    }
    if !latest["progress"].is_object() {
        return out;
    }
    let open = s.rules.expanded.contains(OPEN);
    let trigger = crate::shell::disclosure("Timing details", open, p, k, |s| {
        if !s.rules.expanded.remove(OPEN) {
            s.rules.expanded.insert(OPEN.into());
        }
    });
    out.push(row().child(trigger.key(OPEN)));
    if open {
        let raw = serde_json::to_string_pretty(&latest["progress"]).unwrap_or_default();
        out.push(
            col()
                .key("timing-details-text")
                .w_full()
                .max_h(340.)
                .scroll(ScrollSpec {
                    stick_bottom: false,
                })
                .padding(12.)
                .radius(6.)
                .border(1., p.border)
                .fill(p.sunken)
                .child(
                    text(raw)
                        .font(k.ty.mono.lh(18.))
                        .color(p.foreground)
                        .selectable(true)
                        .wrap_anywhere(),
                ),
        );
    }
    out
}

/// Where a running check has got to.
fn checking(latest: &Value, stopping: bool, p: Palette) -> El {
    let mut words = if stopping {
        "Stopping…".to_owned()
    } else {
        let state = latest["progress"]["state"].as_str();
        crate::history::humanize(state.unwrap_or("waiting"))
    };
    if !val(latest, "id").is_empty() {
        words.push_str(&format!(" · {}", val(latest, "id")))
    }
    row()
        .items_center()
        .gap(8.)
        .role("status")
        .child(crate::shell::spinner(16., p.muted))
        .child(label(words, 14., 400., p.foreground).wrap())
}
fn stop_checking(s: &Desktop, key: &str, k: &Kit) -> El {
    let stopping = s.changes.stopping(key);
    let name = if stopping {
        "Stopping…"
    } else {
        "Stop checking rules"
    };
    let key = key.to_owned();
    crate::theme::secondary_button(k, name, |b| {
        b.disabled(stopping)
            .on_press(move |s: &mut Desktop| s.changes.cancel(&key))
    })
    .key("rules-stop-check")
}

/// Checking one saved rule again: while it runs, and if it failed.
fn rechecking(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let project = current(s)?;
    let d = s.rules.drafts.get(project).filter(|d| d.recheck)?;
    let key = draft::key(s);
    let running = s.changes.busy(&key);
    if !running && d.error.is_none() {
        return None;
    }
    let mut body = col().w_full().px(24.).py(16.).gap(8.).child(
        text(project.to_owned())
            .font(k.ty.mono.lh(18.))
            .color(p.muted)
            .wrap_anywhere(),
    );
    let mut title = "Some rules weren’t checked";
    let mut stop = None;
    if running {
        title = "Rechecking rule";
        stop = Some(stop_checking(s, &key, k));
        let events = s.changes.progress(&key);
        let latest = events.iter().rfind(|e| e["event"] == "compilation");
        let stopping = s.changes.stopping(&key);
        body = body.child(checking(latest.unwrap_or(&Value::Null), stopping, p));
    }
    let body = body.children(timing(s, &key, p, k));
    Some(card(title, p, stop).child(line(p)).child(body))
}

/// Checking every rule of a project: while it runs, then what it kept.
fn restoring(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let running = s.changes.busy(actions::RECHECK);
    let ended = s.rules.compiled.as_ref();
    if !running && ended.is_none() {
        return None;
    }
    let project = ended.map_or_else(|| current(s).unwrap_or_default(), |(repo, _)| repo);
    let mut body = col().w_full().px(24.).py(16.).gap(8.).child(
        text(project.to_owned())
            .font(k.ty.mono.lh(18.))
            .color(p.muted)
            .wrap_anywhere(),
    );
    let said = |words: String| label(words, 14., 400., p.foreground).wrap();
    let mut stop = None;
    let totals = |files: &[&Value]| {
        let kept: usize = files.iter().map(|f| list(&f["compiled"]).len()).sum();
        let left: u64 = files.iter().map(|f| count(f, "remaining_unchecked")).sum();
        let left = if files.iter().any(|f| f["remaining_unknown"] == true) {
            "count unavailable".to_owned()
        } else {
            format!(
                "{left} {} still to check",
                if left == 1 { "rule" } else { "rules" }
            )
        };
        (kept, left)
    };
    if running {
        let stopping = s.changes.stopping(actions::RECHECK);
        stop = Some(stop_checking(s, actions::RECHECK, k));
        let events = s.changes.progress(actions::RECHECK);
        let latest = events.iter().rfind(|e| e["event"] == "compilation");
        body = body.child(checking(latest.unwrap_or(&Value::Null), stopping, p));
        // Each file reports more than once. Its last report counts.
        let mut files: Vec<&Value> = Vec::new();
        for event in events.iter().filter(|e| e["event"] == "compilation_file") {
            let file = &event["file"];
            if file["file"].is_string() {
                files.retain(|known| known["file"] != file["file"]);
                files.push(file);
            }
        }
        if !files.is_empty() {
            let (kept, left) = totals(&files);
            body = body.child(said(format!("{kept} saved so far · {left}")).role("status"));
        }
    } else if let Some((_, result)) = ended {
        let files = list(&result["files"]);
        let (kept, left) = totals(&files.iter().collect::<Vec<_>>());
        let cancelled = if result["cancelled"] == true {
            " · Cancelled"
        } else {
            ""
        };
        body = body.child(said(format!("{kept} checked · {left}{cancelled}")).role("status"));
        for file in files {
            for message in [&file["note"]]
                .into_iter()
                .chain(list(&file["failed"]))
                .chain(list(&file["conflicts"]))
                .filter_map(Value::as_str)
                .filter(|m| !m.is_empty())
            {
                body = body.child(said(message.to_owned()).wrap_anywhere());
            }
            let stopped = list(&file["cancelled"]).len();
            if stopped > 0 {
                body = body.child(said(format!(
                    "{stopped} cancelled. Completed checks were kept."
                )));
            }
        }
    }
    let body = body.children(timing(s, actions::RECHECK, p, k));
    Some(card("Restoring rules", p, stop).child(line(p)).child(body))
}

pub fn view(s: &Desktop, p: Palette, k: &Kit, width: f32) -> El {
    let mut controls = k.clone();
    controls.ty.small_medium = k.ty.ui_medium;
    let k = &controls;
    let mut layers = vec![];
    let gutter = crate::shell::page_gutter(s, width);
    let toolbar = toolbar(s, p, k, width, &mut layers);
    let mut page = col()
        .key("rules-page")
        .min_h(0.)
        .grow(1.)
        .shrink()
        .w_full()
        .px(gutter)
        .py(24.)
        .gap(24.)
        .scroll(ScrollSpec {
            stick_bottom: false,
        });
    if let Some(words) = s.rules.pick_error {
        page = page.child(crate::shell::error_note(words, p, k).w_full());
    }
    if let Some(root) = current(s) {
        let data = doc(s, "rules");
        let rows: Vec<_> = list(&data["rules"]).iter().collect();
        if local(s) {
            if let Some(draft) = s.rules.drafts.get(root).filter(|v| !v.full) {
                page = page.child(editor::inline(s, draft, p, k))
            }
            if s.rules.softened {
                page = page.child(
                    label(
                        "This rule needs judgement, so it asks you instead of blocking.",
                        12.,
                        400.,
                        p.muted,
                    )
                    .role("status"),
                )
            }
            page = page.child(model(s, p, k));
            if let Some(error) = &s.rules.error {
                page = page.child(
                    label(error, 14., 400., p.danger.fg)
                        .role("alert")
                        .label(error)
                        .wrap(),
                );
            }
            if let Some((project, error)) = &s.rules.compilation_error {
                page = page.child(
                    card("Restoring rules", p, None).child(line(p)).child(
                        col()
                            .w_full()
                            .px(24.)
                            .py(16.)
                            .gap(16.)
                            .child(
                                text(project.to_owned())
                                    .font(k.ty.mono.lh(18.))
                                    .color(p.muted)
                                    .wrap_anywhere(),
                            )
                            .child(
                                row()
                                    .w_full()
                                    .role("alert")
                                    .label(error)
                                    .key("rules-compile-error")
                                    .px(17.)
                                    .py(13.)
                                    .fill(p.error_surface)
                                    .radius(12.)
                                    .child(
                                        text(error.to_owned())
                                            .font(k.ty.ui)
                                            .color(p.danger.fg)
                                            .wrap(),
                                    ),
                            )
                            .children(timing(s, actions::RECHECK, p, k)),
                    ),
                );
            }
            if let Some((repo, _)) = &s.rules.preview {
                page = page.child(
                    card("Preview ready", p, None).child(line(p)).child(
                        col()
                            .w_full()
                            .px(24.)
                            .pt(16.)
                            .pb(24.)
                            .gap(8.)
                            .child(
                                text(repo.clone())
                                    .font(k.ty.mono.lh(18.))
                                    .color(p.muted)
                                    .wrap_anywhere(),
                            )
                            .children(timing(s, &draft::key(s), p, k)),
                    ),
                );
            }
            page = page.children(rechecking(s, p, k));
            page = page.children(restoring(s, p, k));
            page = probation::notices(s, p, k, page);
            if let Some((repo, rule)) = &s.rules.preview {
                let repo = repo.clone();
                let rule = rule.clone();
                page = page.child(
                    row().child(
                        dialog_button(k, "Open recheck", |b| {
                            b.on_press(move |s: &mut Desktop| {
                                s.filters.repo = Some(repo.clone());
                                s.refresh();
                                if let Some(fresh) = list(&doc(s, "rules")["rules"])
                                    .iter()
                                    .find(|v| {
                                        v["authority"] == rule["authority"]
                                            && v["label"] == rule["label"]
                                    })
                                    .cloned()
                                {
                                    show_editor(s, &fresh, true)
                                }
                            })
                        })
                        .key("rule-open-recheck"),
                    ),
                );
            }
            page = probation::note(s, p, k, page);
        }
        if data.is_null() || !of_project(data, root) {
            page = page.child(
                card("Rules", p, None).child(line(p)).child(
                    entry("Couldn’t load rules for this project.", "", p)
                        .child(button("Try again", Desktop::refresh).build(k)),
                ),
            );
        } else if local(s) {
            page = page.child(group(s, "Your rules", root, &rows, p, k))
        } else {
            let mut scopes = vec!["org", "group", "repo"];
            for rule in &rows {
                let name = val(rule, "scope_type");
                if !scopes.contains(&name) {
                    scopes.push(name)
                }
            }
            if rows.is_empty() {
                page = page.child(label("No rules for this project yet.", 14., 400., p.muted))
            }
            for name in scopes {
                let scoped: Vec<_> = rows
                    .iter()
                    .copied()
                    .filter(|rule| val(rule, "scope_type") == name)
                    .collect();
                if !scoped.is_empty() {
                    page = page.child(group(s, scope(name), root, &scoped, p, k))
                }
            }
        }
        page = page.child(builtin(s, p)).child(hooks(s, root, p, k));
    } else {
        page = page
            .child(
                card("What should your agents never do?", p, None)
                    .child(line(p))
                    .child(if s.can_change() {
                        first_rule(k, p)
                    } else {
                        entry(
                            "Choose a project",
                            "Open a chat in the project folder to see it here.",
                            p,
                        )
                        .child(button("Refresh", Desktop::refresh).build(k))
                    }),
            )
            .child(builtin(s, p));
    }
    col()
        .w_full()
        .min_h(0.)
        .child(toolbar)
        .child(crate::help::tour::room(s))
        .child(page.child(crate::shell::page_end(24.)))
        .children(layers)
}
