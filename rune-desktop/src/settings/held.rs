//! Settings held for the save bar, and how they are saved.
//!
//! Every choice waits here until Save. The CLI's settings go first, in one
//! command, then what this window keeps itself, then app analytics. What was
//! saved before a failure leaves the draft; the rest stays for another try.
use super::*;
use serde_json::{Map, json};
use std::collections::{BTreeMap, HashMap};

pub(super) const ANALYTICS: &str = "app:analytics";
pub(super) const DECIDES: &str = "local_constraints.autonomous_judging";
pub(super) const RETENTION: &str = "retention_days";
pub(super) const PRESET: &str = "safety.preset";
pub(super) const CHECKS: &str = "safety.checks.";
/// Each agent's own setting, shown once and saved for every selected agent.
pub(super) const SHARED: [&str; 2] = ["multiplayer", "content_capture"];
const CHECKER: [&str; 3] = ["inference.provider", "inference.model", "inference.effort"];
const DEFAULT: [&str; 3] = [
    "inference.default.provider",
    "inference.default.model",
    "inference.default.effort",
];
const CHANGE: &str = "settings";
const UNSAVED: &str = "Catalyst couldn’t save these settings. Try again.";

#[derive(Clone, Copy, PartialEq)]
pub(super) enum Ask {
    Delegate,
    /// Keep records for this many days, which is less than now.
    Shorten(u64),
    Clear,
}

#[derive(Default)]
pub(super) struct Held {
    pub(super) values: BTreeMap<String, Value>,
    running: bool,
    /// Tells a late answer that its draft was discarded.
    turn: u64,
    verifying: bool,
    pub(super) error: Option<String>,
    /// What read back differently from what was written.
    pub(super) unconfirmed: Vec<String>,
    pub(super) ask: Option<Ask>,
    /// The open pop-up.
    pub(super) open: Option<String>,
    pub(super) typed: rune::TextEdit,
    pub(super) seconds: rune::TextEdit,
    pub(super) cleared: bool,
    /// The usage store's state, which clearing it needs.
    pub(super) usage: Option<Value>,
    usage_error: bool,
    /// The other selected agents' own values.
    others: HashMap<String, Value>,
    read: Option<(u64, String)>,
    /// The agent that has to be set up again before a saved change applies.
    pub(super) again: Option<String>,
}

impl Held {
    pub(super) fn fail(&mut self, why: Option<&str>) {
        self.error = why.map(str::to_owned)
    }
    pub(crate) fn applied(&mut self) {
        self.again = None
    }
    /// Without the draft. What was read or finished stays.
    pub(super) fn emptied(self) -> Self {
        Self {
            turn: self.turn + 1,
            usage: self.usage,
            others: self.others,
            read: self.read,
            cleared: self.cleared,
            again: self.again,
            ..Default::default()
        }
    }
    /// The profile closed under a running save, so no answer will come.
    pub(super) fn interrupted(&mut self) {
        self.turn += 1;
        self.running = false;
        self.verifying = false;
        self.ask = None;
    }
    pub(super) fn busy(&self) -> bool {
        self.running
    }
    pub(super) fn verifying(&self) -> bool {
        self.running && self.verifying
    }
    /// A save is under way, or waits for an answer it needs first.
    pub(super) fn saving(&self) -> bool {
        self.running || matches!(self.ask, Some(Ask::Shorten(_)))
    }
}

fn same(a: &Value, b: &Value) -> bool {
    let words = |v: &Value| v.as_str().map_or_else(|| v.to_string(), str::to_owned);
    words(a) == words(b)
}
pub(super) fn selected(s: &Desktop) -> Vec<&str> {
    list(&doc(s, "status")["tools"])
        .iter()
        .filter(|t| t["selected"] == true)
        .filter_map(|t| t["provider"].as_str())
        .collect()
}
fn agent(s: &Desktop) -> Option<String> {
    doc(s, "config")["provider"]
        .as_str()
        .filter(|id| !id.is_empty())
        .map(str::to_owned)
}

fn saved(s: &Desktop, key: &str) -> Value {
    match key {
        ANALYTICS => (doc(s, "status")["analytics"]["consent"] == "granted").into(),
        DECIDES => (value(s, key) == true).into(),
        _ => value(s, key).clone(),
    }
}
/// A setting as shown: the unsaved choice, else the saved value.
pub(super) fn shown(s: &Desktop, key: &str) -> Value {
    s.settings
        .held
        .values
        .get(key)
        .cloned()
        .unwrap_or_else(|| saved(s, key))
}
pub(super) fn words(s: &Desktop, key: &str) -> String {
    shown(s, key).as_str().unwrap_or_default().to_owned()
}
pub(super) fn changed(s: &Desktop, key: &str) -> bool {
    s.settings.held.values.contains_key(key)
}
/// Whether the selected agents disagree on a shared setting: who has it on,
/// and who has it off. Nothing until every agent has been read.
pub(super) fn mixed(s: &Desktop, key: &str) -> Option<(Vec<String>, Vec<String>)> {
    let own = agent(s)?;
    let (mut on, mut off) = (Vec::new(), Vec::new());
    for id in selected(s) {
        let value = if id == own {
            value(s, key)
        } else {
            find(s.settings.held.others.get(id)?, key)
        };
        if value.is_null() {
            return None;
        }
        let side = if is_on(value) { &mut on } else { &mut off };
        side.push(provider(id).to_owned());
    }
    (!on.is_empty() && !off.is_empty()).then_some((on, off))
}
fn find<'a>(config: &'a Value, key: &str) -> &'a Value {
    list(&config["values"])
        .iter()
        .find(|v| v["key"] == key)
        .map_or(&Value::Null, |v| &v["value"])
}
/// A shared switch is on unless it was turned off.
pub(super) fn is_on(v: &Value) -> bool {
    v != false && v != "false"
}

pub(super) fn put(s: &mut Desktop, key: &str, value: Value) {
    put_all(s, vec![(key.to_owned(), value)])
}
pub(super) fn put_all(s: &mut Desktop, updates: Vec<(String, Value)>) {
    if !s.can_change() || s.settings.held.running {
        return;
    }
    s.settings.held.error = None;
    s.settings.held.unconfirmed.clear();
    let custom = customized(s);
    let presets: Vec<String> = list(&doc(s, "safety")["checks"])
        .iter()
        .filter(|c| c["presets"].is_object())
        .filter_map(|c| Some(format!("{CHECKS}{}", c["check"].as_str()?)))
        .collect();
    for (key, value) in updates {
        // A preset is a fresh start: it drops unsaved edits to its checks.
        if key == PRESET {
            for check in &presets {
                s.settings.held.values.remove(check);
            }
        }
        // Even the same value is a change when it would settle something: a
        // preset over changed checks, agents that differ, or a damaged file.
        let settles = key == PRESET && custom
            || SHARED.contains(&&*key) && mixed(s, &key).is_some()
            || entry(s, &key)["source"] == "invalid";
        if value == saved(s, &key) && !settles {
            s.settings.held.values.remove(&key);
        } else {
            s.settings.held.values.insert(key, value);
        }
    }
}

// Safety checks.
pub(super) fn check_of<'a>(s: &'a Desktop, key: &str) -> &'a Value {
    let id = key.strip_prefix(CHECKS).unwrap_or(key);
    list(&doc(s, "safety")["checks"])
        .iter()
        .find(|c| c["check"] == id)
        .unwrap_or(&Value::Null)
}
pub(super) fn check_locked(s: &Desktop, key: &str) -> bool {
    entry(s, key)["read_only"] == true || check_of(s, key)["locked"] == true
}
fn preset_mode<'a>(s: &'a Desktop, key: &str, preset: &str) -> Option<&'a str> {
    check_of(s, key)["presets"][preset]["mode"].as_str()
}
/// Whether a check can only warn or be off. In personal use that is every one
/// but the check for clear harms, so a saved Block warns there.
pub(super) fn only_warns(s: &Desktop, key: &str) -> bool {
    personal(s) && key.strip_prefix(CHECKS) != Some("clear_harm")
}
fn effective(s: &Desktop, key: &str, mode: &str) -> String {
    if only_warns(s, key) && mode == "enforce" {
        "monitor".into()
    } else {
        mode.into()
    }
}
fn saved_mode(s: &Desktop, key: &str) -> String {
    value(s, key)
        .as_str()
        .or_else(|| check_of(s, key)["mode"].as_str())
        .unwrap_or_default()
        .to_owned()
}
/// A check's mode as shown. An unsaved preset previews what it would give.
pub(super) fn check_mode(s: &Desktop, key: &str) -> String {
    if check_locked(s, key)
        && let Some(mode) = check_of(s, key)["mode"].as_str()
    {
        return mode.to_owned();
    }
    let held = &s.settings.held.values;
    let picked = held.get(PRESET).and_then(Value::as_str);
    let mode = held
        .get(key)
        .and_then(Value::as_str)
        .or_else(|| preset_mode(s, key, picked?))
        .map_or_else(|| saved_mode(s, key), str::to_owned);
    effective(s, key, &mode)
}
fn differs(s: &Desktop, preset: &str, mode: impl Fn(&str) -> String) -> bool {
    list(&doc(s, "safety")["checks"]).iter().any(|check| {
        let key = format!("{CHECKS}{}", check["check"].as_str().unwrap_or_default());
        preset_mode(s, &key, preset)
            .is_some_and(|want| effective(s, &key, &mode(&key)) != effective(s, &key, want))
    })
}
fn customized(s: &Desktop) -> bool {
    differs(s, preset(s), |key| saved_mode(s, key))
}
/// Whether what is shown no longer matches the shown preset.
pub(super) fn custom(s: &Desktop) -> bool {
    let preset = shown_preset(s);
    !preset.is_empty() && differs(s, &preset, |key| check_mode(s, key))
}
pub(super) fn shown_preset(s: &Desktop) -> String {
    match s.settings.held.values.get(PRESET).and_then(Value::as_str) {
        Some(preset) => preset.to_owned(),
        None => preset(s).to_owned(),
    }
}
/// Turns a group of checks on, each as the shown preset has it, or off.
pub(super) fn set_checks(s: &mut Desktop, ids: &[&str], on: bool) {
    let preset = shown_preset(s);
    let updates = ids
        .iter()
        .map(|id| format!("{CHECKS}{id}"))
        .filter(|key| !check_of(s, key).is_null() && !check_locked(s, key))
        .map(|key| {
            let mode = match preset_mode(s, &key, &preset) {
                _ if !on => "off",
                Some(mode) if mode != "off" => mode,
                _ => "monitor",
            };
            let mode = Value::from(mode);
            (key, mode)
        })
        .collect();
    put_all(s, updates);
}

// Models.
/// One model setting: the agent, the model and the effort it is saved under.
#[derive(Clone, Copy, PartialEq)]
pub(super) enum Role {
    Default,
    Checker,
}
impl Role {
    pub(super) fn keys(self) -> [&'static str; 3] {
        match self {
            Role::Default => DEFAULT,
            Role::Checker => CHECKER,
        }
    }
}
pub(super) fn offers(s: &Desktop) -> &[Value] {
    let offers = doc(s, "options")["checker_options"].as_array();
    offers
        .map(Vec::as_slice)
        .unwrap_or_else(|| list(&doc(s, "config")["checker_options"]))
}
pub(super) fn offer<'a>(s: &'a Desktop, id: &str) -> &'a Value {
    offers(s)
        .iter()
        .find(|o| o["provider"] == id)
        .unwrap_or(&Value::Null)
}
pub(super) fn model_provider(s: &Desktop, role: Role) -> String {
    let id = words(s, role.keys()[0]);
    if id == "same" {
        s.settings_tab.clone()
    } else {
        id
    }
}
pub(super) fn efforts(s: &Desktop, role: Role) -> Vec<String> {
    let model = words(s, role.keys()[1]);
    models(s, &model_provider(s, role))
        .iter()
        .find(|m| m["model"] == model.as_str())
        .map(|m| list(&m["efforts"]))
        .unwrap_or_default()
        .iter()
        .filter_map(|e| e.as_str().map(str::to_owned))
        .collect()
}
fn models<'a>(s: &'a Desktop, id: &str) -> &'a [Value] {
    list(&offer(s, id)["models"])
}
/// Every model that can be picked, as its value and its words. This agent's
/// own come first. A chosen model that is no longer offered stays listed.
pub(super) fn choices(s: &Desktop, role: Role) -> (Vec<(String, String)>, Option<String>) {
    let first = (role == Role::Checker).then_some(s.settings_tab.as_str());
    let provider_id = model_provider(s, role);
    let model = words(s, role.keys()[1]);
    let chosen =
        (!provider_id.is_empty() && !model.is_empty()).then(|| format!("{provider_id}:{model}"));
    let name =
        |id: &str, model: &str| format!("{} · {}", crate::setup::model_name(model), provider(id));
    let mut items = Vec::new();
    let mut ordered: Vec<&Value> = offers(s).iter().collect();
    ordered.sort_by_key(|o| o["provider"].as_str() != first);
    for option in ordered {
        let id = option["provider"].as_str().unwrap_or_default();
        let available = option["available"] == true;
        if !available && id != provider_id {
            continue;
        }
        for model in list(&option["models"]) {
            let model = model["model"].as_str().unwrap_or_default();
            let note = if available { "" } else { " (signed out)" };
            items.push((
                format!("{id}:{model}"),
                format!("{}{note}", name(id, model)),
            ));
        }
    }
    if let Some(chosen) = &chosen
        && !items.iter().any(|(value, _)| value == chosen)
    {
        items.push((chosen.clone(), name(&provider_id, &model)));
    }
    (items, chosen)
}
pub(super) fn choose_model(s: &mut Desktop, role: Role, choice: &str) {
    let Some((id, model)) = choice.split_once(':') else {
        return;
    };
    let offered: Vec<&str> = models(s, id)
        .iter()
        .find(|m| m["model"] == model)
        .map(|m| list(&m["efforts"]))
        .unwrap_or_default()
        .iter()
        .filter_map(Value::as_str)
        .collect();
    let [provider_key, model_key, effort_key] = role.keys();
    // The current effort if this model has it, else its first named one.
    let now = words(s, effort_key);
    let effort = if offered.contains(&&*now) {
        now
    } else {
        offered
            .iter()
            .find(|e| **e != "default")
            .or(offered.first())
            .map(|e| (*e).to_owned())
            .unwrap_or_default()
    };
    let id = if role == Role::Checker && id == s.settings_tab {
        "same"
    } else {
        id
    };
    let updates = vec![
        (provider_key.to_owned(), id.into()),
        (model_key.to_owned(), model.into()),
        (effort_key.to_owned(), effort.into()),
    ];
    put_all(s, updates);
}
fn pair_changed(s: &Desktop, role: Role) -> bool {
    role.keys().iter().any(|key| changed(s, key))
}
/// A picked model whose effort it does not offer cannot be saved.
pub(super) fn invalid(s: &Desktop) -> bool {
    [Role::Default, Role::Checker].into_iter().any(|role| {
        let offered = efforts(s, role);
        pair_changed(s, role) && !offered.is_empty() && !offered.contains(&words(s, role.keys()[2]))
    })
}

// Saving.
pub(super) fn start(s: &mut Desktop) {
    if s.settings.held.saving() || invalid(s) {
        return;
    }
    if !s.can_change() {
        let words = "Catalyst needs to finish something else first. Nothing was changed.";
        return stop(s, words.into());
    }
    s.settings.held.error = None;
    s.settings.held.unconfirmed.clear();
    let days = s
        .settings
        .held
        .values
        .get(RETENTION)
        .and_then(Value::as_u64);
    if let (Some(days), Some(now)) = (days, value(s, RETENTION).as_u64())
        && days < now
    {
        s.settings.held.ask = Some(Ask::Shorten(days));
        return;
    }
    write(s);
}
pub(super) fn write(s: &mut Desktop) {
    s.settings.held.ask = None;
    s.settings.held.running = true;
    s.settings.held.turn += 1;
    let turn = s.settings.held.turn;
    let config: Map<String, Value> = s
        .settings
        .held
        .values
        .iter()
        .filter(|(key, _)| !key.starts_with("app:"))
        .map(|(key, value)| (key.clone(), value.clone()))
        .collect();
    if config.is_empty() {
        return keep(s, turn, Vec::new());
    }
    let mut changes = config.clone();
    let mut verify = false;
    // A changed model is saved whole, so the CLI checks what is shown.
    for role in [Role::Default, Role::Checker] {
        if pair_changed(s, role) {
            verify = true;
            for key in role.keys() {
                changes.insert(key.into(), shown(s, key));
            }
        }
    }
    s.settings.held.verifying = verify;
    let provider = agent(s);
    let mut input = json!({"changes":changes});
    if let Some(provider) = &provider {
        input["provider"] = provider.clone().into();
    }
    if verify {
        input["verify_inference"] = true.into();
    }
    s.change(CHANGE, &["config", "set"], Some(input), move |s, answer| {
        if stale(s, turn) {
            return;
        }
        s.settings.held.verifying = false;
        let answer = match accepted(answer) {
            Ok(answer) => answer,
            Err(error) => return stop(s, error),
        };
        if list(&answer["changes"])
            .iter()
            .any(|c| c["applies"] == "reinit")
        {
            s.settings.held.again = provider.clone();
        }
        let others: Vec<String> = selected(s)
            .into_iter()
            .filter(|id| Some(*id) != provider.as_deref())
            .map(str::to_owned)
            .collect();
        let shared: Map<String, Value> = config
            .iter()
            .filter(|(key, _)| SHARED.contains(&key.as_str()))
            .map(|(key, value)| (key.clone(), value.clone()))
            .collect();
        spread(s, turn, others, shared, config);
    });
}
fn stale(s: &Desktop, turn: u64) -> bool {
    s.settings.held.turn != turn
}
fn accepted(answer: crate::changes::Answer) -> Result<Value, String> {
    match answer {
        Ok(doc) if doc["event"] == "result" && doc["ok"] == true => Ok(doc),
        Ok(_) => Err(UNSAVED.into()),
        Err(failure) => Err(crate::changes::in_app_words(failure.text())),
    }
}
/// The save ended early. Whatever wanted to leave stays.
fn stop(s: &mut Desktop, error: String) {
    s.settings.held.running = false;
    s.settings.held.verifying = false;
    s.settings.held.error = Some(error);
    stay(s);
}
pub(super) fn stay(s: &mut Desktop) {
    s.settings.held.ask = None;
    s.settings.pending = None;
    s.close_held = false;
    s.nav.resolve_leave(false);
}
/// Gives a shared setting to the other selected agents, one after another.
fn spread(
    s: &mut Desktop,
    turn: u64,
    mut others: Vec<String>,
    shared: Map<String, Value>,
    config: Map<String, Value>,
) {
    if shared.is_empty() || others.is_empty() {
        return confirm(s, turn, config);
    }
    let id = others.remove(0);
    let mut writable = shared.clone();
    if let Some(theirs) = s.settings.held.others.get(&id) {
        writable.retain(|key, _| {
            !list(&theirs["values"])
                .iter()
                .any(|v| v["key"] == key.as_str() && v["read_only"] == true)
        });
    }
    if writable.is_empty() {
        return spread(s, turn, others, shared, config);
    }
    let names: Vec<String> = writable.keys().map(|key| title_of(key)).collect();
    let input = json!({"provider":id,"changes":writable});
    s.change(CHANGE, &["config", "set"], Some(input), move |s, answer| {
        if stale(s, turn) {
            return;
        }
        if accepted(answer).is_err() {
            let first = agent(s).unwrap_or_default();
            let were = if names.len() == 1 { "was" } else { "were" };
            stop(
                s,
                format!(
                    "{} {were} saved for {} but not for {}. Save again to try again.",
                    names.join(" and "),
                    provider(&first),
                    provider(&id)
                ),
            );
            s.reload();
            return;
        }
        spread(s, turn, others, shared, config);
    });
}
/// Reads the values back, and names any that did not take.
fn confirm(s: &mut Desktop, turn: u64, config: Map<String, Value>) {
    let mut args = vec!["config", "get"];
    let provider = agent(s);
    if let Some(provider) = &provider {
        args.extend(["--provider", provider]);
    }
    let query = crate::data::request("config", &args);
    s.look(vec![query], move |s, docs| {
        if stale(s, turn) {
            return;
        }
        let mut off = Vec::new();
        match docs.into_iter().next().flatten() {
            None => off.push("Catalyst couldn’t read the settings back to confirm the change. Reopen Settings to check them.".to_owned()),
            Some(fresh) => {
                for (key, want) in &config {
                    let Some(now) = list(&fresh["values"]).iter().find(|v| v["key"] == key.as_str())
                    else {
                        continue;
                    };
                    if same(&now["value"], want) {
                        continue;
                    }
                    let by = match now["source"].as_str() {
                        Some("env") => format!(" Another program on this {} controls this setting.", device(s)),
                        Some("managed") => " Your organization controls this setting.".into(),
                        _ => String::new(),
                    };
                    off.push(format!("{} reads {} after saving.{by}", title_of(key), shown_as(&now["value"])));
                }
                s.docs.insert("config", fresh);
            }
        }
        for key in config.keys() {
            s.settings.held.values.remove(key);
        }
        keep(s, turn, off);
    });
}
/// What this window keeps itself, then app analytics.
fn keep(s: &mut Desktop, turn: u64, off: Vec<String>) {
    if !super::keep_preferences(s) {
        s.settings.held.running = false;
        return stay(s);
    }
    let Some(share) = s.settings.held.values.get(ANALYTICS).map(|v| v == true) else {
        return finish(s, off);
    };
    let args = ["analytics", if share { "enable" } else { "disable" }];
    s.change(CHANGE, &args, None, move |s, answer| {
        if stale(s, turn) {
            return;
        }
        if let Err(error) = accepted(answer) {
            return stop(s, error);
        }
        s.settings.held.values.remove(ANALYTICS);
        let status = crate::data::request("status", &["status", "--summary"]);
        s.look(vec![status], move |s, docs| {
            if stale(s, turn) {
                return;
            }
            let mut off = off;
            match docs.into_iter().next().flatten() {
                None => off.push("Catalyst couldn’t confirm the change to Share app analytics.".into()),
                Some(fresh) => {
                    if (fresh["analytics"]["consent"] == "granted") != share {
                        let still = if share { "off" } else { "on" };
                        off.push(format!("Catalyst couldn’t confirm the change to Share app analytics. It’s still {still}."));
                    }
                    s.docs.insert("status", fresh);
                }
            }
            finish(s, off);
        });
    });
}
fn finish(s: &mut Desktop, off: Vec<String>) {
    s.settings.held.running = false;
    s.settings.held.unconfirmed = off;
    super::moved_on(s, true);
}

const TITLES: [(&str, &str); 15] = [
    ("multiplayer", "Agent Sync"),
    ("content_capture", "Save chat content"),
    ("telemetry", "Send activity to OpenBox"),
    ("finops", "Send token usage"),
    ("findings", "Show findings in the chat"),
    ("secret_detection", "Hide passwords and keys"),
    ("realtime_flush", "Send activity straight away"),
    ("org_constraints", "Apply organization rules"),
    (RETENTION, "Keep detailed records for"),
    (DECIDES, "Let my agent decide"),
    ("local_constraints.enabled", "Remember goals and chat rules"),
    ("approval_hold_ms", "Block if no one answers within"),
    (PRESET, "Safety preset"),
    ("safety.checks.secret_in_prompt", "Secret in prompt"),
    ("safety.checks.personal_data", "Personal data"),
];
pub(super) fn title_of(key: &str) -> String {
    match key {
        "safety.checks.secret_in_tool_call" => return "Secret in an agent action".into(),
        "safety.checks.secret_in_tool_result" => {
            return "Secret in what the agent got back".into();
        }
        _ => {}
    }
    if let Some((_, title)) = TITLES.iter().find(|(known, _)| *known == key) {
        return (*title).to_owned();
    }
    label_of(key.strip_prefix(CHECKS).unwrap_or(key))
}
/// "local_constraints.enabled" is said "Local constraints enabled".
pub(super) fn label_of(key: &str) -> String {
    let words = key
        .split(['.', '_'])
        .filter(|w| !w.is_empty())
        .collect::<Vec<_>>()
        .join(" ");
    let mut chars = words.chars();
    chars
        .next()
        .map(|c| format!("{}{}", c.to_uppercase(), chars.as_str()))
        .unwrap_or_default()
}
fn shown_as(v: &Value) -> String {
    match v.as_str().unwrap_or_default() {
        _ if v == true => "On".into(),
        _ if v == false => "Off".into(),
        "true" => "On".into(),
        "false" | "off" => "Off".into(),
        "monitor" => "Warn".into(),
        "enforce" => "Block".into(),
        "" => v.to_string(),
        words => words.to_owned(),
    }
}
/// Settings whose change can lower protection. The system may ask first.
pub(super) fn protective(s: &Desktop) -> bool {
    let held = &s.settings.held.values;
    held.get(DECIDES).is_some_and(|v| v == true)
        || held.keys().any(|key| {
            key.starts_with("safety.")
                || matches!(
                    key.as_str(),
                    "local_constraints.enabled"
                        | "local_constraints.action"
                        | "secret_detection"
                        | "org_constraints"
                )
        })
}

// Usage records.
/// Reads what the shown tab needs beside the page's own documents.
pub(super) fn poll(s: &mut Desktop) -> bool {
    let shown = (s.generation, s.settings_tab.clone());
    if s.nav.current() != Section::Settings
        || s.loading
        || !s.can_change()
        || s.settings.held.read.as_ref() == Some(&shown)
    {
        return false;
    }
    s.settings.held.read = Some(shown);
    if s.settings_tab == "privacy" {
        measure(s);
    }
    let own = agent(s);
    let others: Vec<String> = selected(s)
        .into_iter()
        .filter(|id| Some(*id) != own.as_deref())
        .map(str::to_owned)
        .collect();
    let queries: Vec<_> = others
        .iter()
        .map(|id| crate::data::request("config", &["config", "get", "--provider", id]))
        .collect();
    if !queries.is_empty() {
        s.look(queries, move |s, docs| {
            s.settings.held.others = others
                .into_iter()
                .zip(docs)
                .filter_map(|(id, doc)| Some((id, doc?)))
                .collect();
        });
    }
    let ms = shown_wait(s);
    s.settings.held.seconds = rune::TextEdit::new(ms.to_string());
    true
}
pub(super) fn shown_wait(s: &Desktop) -> u64 {
    let ms = shown(s, "approval_hold_ms").as_f64().unwrap_or_default();
    (ms / 1000.).round().max(0.) as u64
}
fn measure(s: &mut Desktop) {
    let usage = crate::data::request("usage", &["finops", "status"]);
    s.look(vec![usage], |s, docs| {
        s.settings.held.usage = docs.into_iter().next().flatten();
        s.settings.held.usage_error = s.settings.held.usage.is_none();
    });
}
pub(super) fn usage_error(s: &Desktop) -> bool {
    s.settings.held.usage_error
}
pub(super) const CLEAR: &str = "usage-clear";
/// Removes every local usage record, once CLEAR has been typed.
pub(super) fn clear(s: &mut Desktop) {
    if s.settings.held.typed.text != "CLEAR" || s.changes.busy(CLEAR) {
        return;
    }
    let Some(usage) = &s.settings.held.usage else {
        return;
    };
    let input = json!({
        "operation_id": crate::costs::task_edit::operation(),
        "epoch": usage["data"]["epoch"],
        "expected_revision": usage["data"]["revision"],
        "clear": true,
    });
    let args = ["finops", "settings", "--request-stdin"];
    s.change(CLEAR, &args, Some(input), |s, answer| match answer {
        Ok(doc) if doc["kind"] == "settings" => {
            close_ask(s);
            s.settings.held.cleared = true;
            measure(s);
        }
        Ok(_) => s.changes.distrust(
            CLEAR,
            "Update Catalyst’s command-line tool to use local cost tracking.",
        ),
        Err(_) => {}
    });
}
pub(super) fn close_ask(s: &mut Desktop) {
    s.settings.held.ask = None;
    s.settings.held.typed = Default::default();
}
