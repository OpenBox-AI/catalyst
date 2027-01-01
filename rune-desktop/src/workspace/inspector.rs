use super::*;
pub(super) mod occurrences;

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn inspector_scopes_content_to_one_recorded_activity() {
        let valid = json!({"schema_version":1,"projection_version":2,"mode":"activity","session_ref":"chat","snapshot":"view","activity":{"activity_id":"row"},"checks":[],"content":{}});
        assert!(matches_detail(&valid, "chat", "view", "row"));
        for (session, snapshot, id) in [
            ("other", "view", "row"),
            ("chat", "stale", "row"),
            ("chat", "view", "other"),
        ] {
            assert!(!matches_detail(&valid, session, snapshot, id));
        }
        for key in [
            "mode",
            "schema_version",
            "projection_version",
            "checks",
            "content",
        ] {
            let mut malformed = valid.clone();
            malformed[key] = Value::Null;
            assert!(!matches_detail(&malformed, "chat", "view", "row"));
        }
    }

    #[test]
    fn inspector_never_uses_withheld_fields_or_infers_delivery() {
        for state in ["capture_disabled", "not_recorded", "provider_unreported"] {
            assert_eq!(captured(&json!({"state":state,"value":"private"})), None);
        }
        assert_eq!(
            captured(
                &json!({"state":"captured","withheld_reason":"private_session","value":"private"})
            ),
            None
        );
        let mut check = json!({"verdict":"block","emitted":true,"refused":true,"applied":"block","write_state":"partial"});
        assert!(check_text(&check, &json!({}), "Codex").contains("can’t confirm"));
        check["write_state"] = json!("complete");
        assert!(check_text(&check, &json!({}), "Codex").contains("didn’t run"));
        assert!(
            check_text(&check, &json!({"status":"conflicting"}), "Codex").contains("can’t confirm")
        );
    }

    #[test]
    #[ignore = "requires the isolated offline browser export with activity recordings"]
    fn inspector_reveals_full_recorded_reply() {
        let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
        let mut s = crate::fixtures::open(&root).unwrap();
        s.go(crate::Section::Workspace);
        let sessions = s.docs["sessions"]["sessions"].as_array().unwrap().clone();
        for row in sessions {
            s.filters.session = Some(reference(&row).into());
            s.refresh();
            let list = &s.docs["timeline"];
            let Some(reply) = cut_entries(list).find(|entry| entry["kind"] == "reply") else {
                continue;
            };
            let id = field(reply, "activity_id").to_owned();
            s.workspace.open_timeline(None);
            let mut rt =
                rune::Runtime::new(s, crate::view, (1100., 900.), rune::Env::new(false, 1.));
            rt.frame(0.);
            rt.update(|s, _| open(s, &id));
            for full in [false, true] {
                if full {
                    rt.update(|_, tx| tx.focus("activity-full", true));
                    rt.frame(0.);
                    assert_eq!(rt.presented_focus_key(), Some("activity-full"));
                    rt.key(KeyEvent {
                        key: Key::Enter,
                        mods: Default::default(),
                    });
                }
                for _ in 0..24 {
                    rt.frame(1. / 60.);
                }
                let q = rt.state.workspace.inspector.as_ref().unwrap();
                assert_eq!(q.bodies, full);
                let doc = q.read(&rt.state, q.bodies).unwrap();
                assert_eq!(doc["representation_truncated"]["output"] == true, !q.bodies);
                assert_eq!(
                    captured(&doc["content"]["output"])
                        .unwrap()
                        .encode_utf16()
                        .count()
                        > 8192,
                    q.bodies
                );
                assert!(rt.presented("detail-output").is_some());
                assert!(rt.state.reader.is_none());
            }
            return;
        }
        panic!("No truncated reply in the exported timeline");
    }

    #[test]
    fn inspector_keyboard_dismissal_restores_the_row() {
        let mut s = Desktop::default();
        s.nav.go(crate::Section::Workspace);
        s.workspace.open_timeline(None);
        s.filters.session = Some("chat".into());
        s.docs.insert("timeline", json!({"schema_version":1,"projection_version":2,"mode":"list","session_ref":"chat","snapshot":"snap","items":[{"activity_id":"row","kind":"tool","tool":"Bash","content_availability":{"input":{"state":"capture_disabled"}},"preview":"withheld"}],"groups":[{"kind":"turn","activity_ids":["row"],"continued_before":false,"continued_after":false,"prompt":{"state":"none"},"entries":[],"summary":{"actions":1}}]}));
        let mut rt = rune::Runtime::new(s, crate::view, (1100., 900.), rune::Env::new(false, 1.));
        rt.frame(0.);
        rt.update(|_, tx| tx.focus("activity-row", true));
        rt.frame(0.);
        let key = |rt: &mut rune::Runtime<Desktop>, key| {
            rt.key(KeyEvent {
                key,
                mods: Default::default(),
            });
            rt.frame(1. / 60.);
            rt.frame(1. / 60.);
        };
        key(&mut rt, Key::Enter);
        assert!(rt.presented("activity-detail-dialog").is_some());
        assert!(rt.presented("detail-input").is_none());
        key(&mut rt, Key::Escape);
        assert!(rt.state.workspace.inspector.is_none());
        for _ in 0..24 {
            rt.frame(1. / 60.);
        }
        assert!(rt.presented("activity-detail-dialog").is_none());
        assert_eq!(rt.presented_focus_key(), Some("activity-row"));
    }
}

#[derive(Clone)]
pub(super) struct Selection {
    session: String,
    snapshot: String,
    activity: String,
    generation: u64,
    bodies: bool,
}

pub(super) fn cut_entries(list: &Value) -> impl Iterator<Item = &Value> {
    array(&list["groups"])
        .iter()
        .flat_map(|group| std::iter::once(&group["prompt"]).chain(array(&group["entries"])))
        .filter(|entry| {
            entry["truncated"] == true
                && !field(entry, "activity_id").is_empty()
                && (matches!(field(entry, "kind"), "reply" | "message")
                    || entry["state"] == "captured")
        })
}

fn title(item: &Value) -> String {
    if item["kind"] == "could_not_review" {
        timeline_view::review_title(item)
    } else if item["kind"] == "reply" {
        "Full reply".into()
    } else if item["kind"] == "message" {
        "Full message".into()
    } else if item["state"] == "captured" {
        "Full prompt".into()
    } else if item["kind"] == "tool" {
        checks::tool_label(item)
    } else {
        field(item, "title").into()
    }
}
fn time(s: &Desktop, item: &Value) -> String {
    crate::history::time(
        s,
        item["occurred_at"]
            .as_str()
            .or_else(|| item["at"].as_str())
            .unwrap_or(field(item, "recorded_at")),
        true,
    )
}

use timeline_view::agent;

/// Opens one recorded activity of the list on screen.
pub(crate) fn open(s: &mut Desktop, id: &str) {
    let Some(doc) = s.docs.get("timeline") else {
        return;
    };
    let selection = Selection {
        session: reference(doc).into(),
        snapshot: field(doc, "snapshot").into(),
        activity: id.into(),
        generation: s.generation,
        bodies: false,
    };
    select(s, selection);
}
pub(super) fn selected(s: &Desktop, id: &str) -> bool {
    s.workspace
        .inspector
        .as_ref()
        .is_some_and(|q| q.activity == id && q.generation == s.generation)
}

fn matches_detail(doc: &Value, session: &str, snapshot: &str, id: &str) -> bool {
    !session.is_empty()
        && !snapshot.is_empty()
        && !id.is_empty()
        && doc["schema_version"] == 1
        && doc["projection_version"] == 2
        && doc["mode"] == "activity"
        && reference(doc) == session
        && doc["snapshot"] == snapshot
        && doc["activity"]["activity_id"] == id
        && doc["content"].is_object()
        && doc["checks"].is_array()
}

impl Selection {
    fn args(&self, bodies: bool) -> Vec<&str> {
        let mut args = vec![
            "timeline",
            "--session-ref",
            &self.session,
            "--snapshot",
            &self.snapshot,
            "--activity-id",
            &self.activity,
        ];
        if bodies {
            args.push("--bodies");
        }
        args
    }
    fn read<'a>(&self, s: &'a Desktop, bodies: bool) -> Option<&'a Value> {
        let list = s.docs.get("timeline")?;
        let result = if s.reader.is_some() {
            s.docs.get(if bodies {
                "full_activity"
            } else {
                "bounded_activity"
            })
        } else {
            s.recorded(&self.args(bodies))
        };
        result.filter(|doc| {
            matches_detail(doc, &self.session, &self.snapshot, &self.activity)
                && doc["archived"] == list["archived"]
                && doc["backup_id"] == list["backup_id"]
        })
    }
}

fn select(s: &mut Desktop, mut q: Selection) {
    if s.generation != q.generation
        || s.filters.session.as_deref() != Some(q.session.as_str())
        || !s
            .docs
            .get("timeline")
            .is_some_and(|v| reference(v) == q.session && v["snapshot"] == q.snapshot)
    {
        return;
    }
    if !q.bodies {
        crate::archive::clear_message(s);
    }
    if s.reader.is_none() {
        s.workspace.inspector = Some(q);
        return;
    }
    // Another action may be chosen while the details of one are read.
    let reading = s.workspace.inspector.as_ref();
    let reading = reading.is_some_and(|open| open.generation == s.generation);
    if s.loading && !reading
        || s.in_setup
        || !matches!(
            s.scope,
            crate::startup::Route::Ready | crate::startup::Route::Restored
        )
    {
        return;
    }
    if !q.bodies {
        s.docs.remove("bounded_activity");
    }
    s.docs.remove("full_activity");
    let query = crate::data::request("timeline_activity", &q.args(q.bodies));
    s.generation += 1;
    s.cancel.store(true, std::sync::atomic::Ordering::Release);
    q.generation = s.generation;
    s.workspace.inspector = Some(q);
    s.loading = true;
    s.submit(vec![query], Default::default(), s.scope);
    if let Some(q) = &s.workspace.inspector
        && !q.bodies
    {
        let session = q.session.clone();
        crate::archive::measure(s, &session);
    }
}

pub(crate) fn close(s: &mut Desktop) {
    crate::archive::clear_message(s);
    occurrences::close(s);
    if let Some(q) = s.workspace.inspector.take()
        && q.generation == s.generation
        && s.reader.is_some()
        && s.loading
    {
        s.cancel.store(true, std::sync::atomic::Ordering::Release);
        s.generation += 1;
        s.loading = false;
    }
    s.docs.remove("bounded_activity");
    s.docs.remove("full_activity");
}

pub(crate) fn accept(
    s: &mut Desktop,
    generation: u64,
    result: Result<crate::data::Documents, String>,
) {
    let Some(q) = s.workspace.inspector.as_ref() else {
        return;
    };
    if generation != s.generation || generation != q.generation {
        return;
    }
    s.loading = false;
    let Ok(mut docs) = result else { return };
    let Some(doc) = docs.remove("timeline_activity") else {
        return;
    };
    let Some(list) = s.docs.get("timeline") else {
        return;
    };
    if s.filters.session.as_deref() != Some(&q.session)
        || list["snapshot"] != q.snapshot
        || doc["archived"] != list["archived"]
        || doc["backup_id"] != list["backup_id"]
        || !matches_detail(&doc, &q.session, &q.snapshot, &q.activity)
    {
        return;
    }
    s.docs.insert(
        if q.bodies {
            "full_activity"
        } else {
            "bounded_activity"
        },
        doc,
    );
}

pub(super) fn captured(f: &Value) -> Option<&str> {
    (f["state"] == "captured" && f["withheld_reason"].is_null()).then(|| field(f, "value"))
}

pub(super) fn snippet(_p: Palette, key: &str, value: &str) -> El {
    col()
        .key(format!("detail-{key}"))
        .w_full()
        .max_h(280.)
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .fill(rune::color::hex("#080c13").unwrap())
        .padding(12.)
        .radius(6.)
        .child(
            text(value.to_owned())
                .font(TextStyle::new(12., 400.).family(rune::Family::Mono).lh(18.))
                .color(rune::color::hex("#edf1f8").unwrap())
                .selectable(true)
                .wrap_anywhere(),
        )
}

fn check_text(check: &Value, item: &Value, agent: &str) -> String {
    let (who, subject) = match field(check, "source") {
        "safety" => ("a Catalyst safety check", "A Catalyst safety check"),
        "local_constraints" => ("this chat’s rules", "This chat’s rules"),
        _ => ("your rules", "Your rules"),
    };
    let verdict = field(check, "verdict").to_lowercase();
    let paused = item["hold_outcome"].is_object();
    match verdict.as_str() {
        "block" | "deny" | "halt" => {
            let reached = !matches!(field(item, "status"), "conflicting" | "block_not_applied")
                && check["emitted"] == true
                && check["refused"] == true
                && check["write_state"] == "complete"
                && matches!(
                    field(check, "applied").to_lowercase().as_str(),
                    "block" | "deny" | "halt"
                );
            let (start, verb) = if verdict == "halt" {
                ("Stopped", "stopped")
            } else {
                ("Blocked", "blocked")
            };
            if !reached {
                format!(
                    "{subject} {verb} this, but we can’t confirm {agent} stopped. Check the result below."
                )
            } else if paused && verdict != "halt" && item["hold_outcome"]["source"] == "catalyst" {
                "Catalyst denied the original attempt.".into()
            } else if paused && verdict != "halt" && check["source"] == "personal_warn" {
                "Catalyst paused this so you could decide.".into()
            } else {
                format!("{start} by {who}. {agent} got the message, so this didn’t run.")
            }
        }
        "allow" => format!("Allowed by {who}."),
        "hold" | "require_approval" => {
            let purpose = if paused { "a decision" } else { "your approval" };
            format!("Held for {purpose} by {who}.")
        }
        "notify" | "constrain" | "remind" | "warn" => format!("Warning from {who}."),
        "not_checked" => format!("{subject} couldn’t decide on this one."),
        _ => "Catalyst made a decision this version of the app can’t show. Update Catalyst to see it.".into(),
    }
}

pub(crate) fn source<'a>(
    s: &'a Desktop,
    session: &str,
    stamp: &str,
    id: &str,
) -> Option<&'a Value> {
    let q = s.workspace.inspector.as_ref()?;
    if s.generation != q.generation
        || q.session != session
        || q.snapshot != stamp
        || q.activity != id
        || s.filters.session.as_deref() != Some(session)
        || s.docs.get("timeline")?["snapshot"] != stamp
        || s.workspace.creating()
        || s.workspace.goal
    {
        return None;
    }
    q.read(s, false)
}
fn save_panel(s: &Desktop, q: &Selection, p: Palette, k: &Kit) -> El {
    let mut panel = col()
        .w_full()
        .gap(8.)
        .role("region")
        .label("Save a copy")
        .key("evidence-panel")
        .child(el().w_full().h(1.).fill(p.border).mt(8.).mb(12.))
        .child(
            text("Save a copy")
                .font(TextStyle::new(14., 600.).mono().lh(20.))
                .role("heading")
                .color(p.foreground),
        );
    let note = |value: String| {
        text(value)
            .font(k.ty.small.lh(18.))
            .color(p.muted)
            .wrap_anywhere()
    };
    let capacity = crate::archive::storage(s);
    if let Some((used, budget)) = capacity {
        panel = panel.child(note(crate::settings::evidence::storage_note(used, budget)));
    }
    if let Some(error) = &s.archive.save_error {
        panel = panel.child(
            crate::shell::error_note(error.clone(), p, k)
                .w_full()
                .key("evidence-error"),
        );
    }
    if let Some(saved) = &s.archive.saved {
        let label = if saved["completeness"] == "complete" {
            "Saved locally."
        } else {
            "Saved with missing parts."
        };
        panel = panel.child(
            text(format!("{label} Find it in Settings › Privacy."))
                .font(k.ty.ui)
                .color(p.foreground)
                .role("status")
                .key("evidence-saved")
                .wrap(),
        );
        for part in array(&saved["missing_parts"]) {
            if let Some(value) = part.as_str() {
                panel = panel.child(note(value.into()));
            }
        }
    } else {
        let enabled = capacity.is_some()
            && !s.loading
            && s.scope == crate::startup::Route::Ready
            && (s.reader.is_none() || s.can_change())
            && !s.changes.busy(crate::archive::SAVE)
            && q.read(s, false).is_some();
        let target = q.clone();
        let save = crate::theme::secondary_button(k, "Save copy", |b| {
            b.disabled(!enabled).on_press(move |s: &mut Desktop| {
                crate::archive::preserve(s, &target.session, &target.snapshot, &target.activity)
            })
        });
        panel = panel.child(row().child(save.key("evidence-save")));
    }
    panel
}

fn divider(p: Palette) -> El {
    el().w_full().h(1.).fill(p.border).mt(8.).mb(8.)
}
fn section_title(caption: &str, p: Palette) -> El {
    text(caption.to_owned())
        .font(TextStyle::new(14., 600.).mono().lh(20.))
        .color(p.foreground)
        .role("heading")
}
fn status_line(item: &Value, agent: &str, p: Palette, k: &Kit) -> El {
    let (caption, tone) = match field(item, "status") {
        "ok" => {
            return row()
                .gap(8.)
                .items_center()
                .child(rune::icon(k.glyph.check, 16.).color(p.success.fg))
                .child(text("Allowed and succeeded").font(k.ty.ui).color(p.muted));
        }
        "failed" => ("Failed".to_owned(), p.danger),
        "blocked" => ("Catalyst stopped this".to_owned(), p.danger),
        "halted" => ("Catalyst stopped the turn".to_owned(), p.danger),
        "block_not_applied" => ("Block didn’t take effect".to_owned(), p.danger),
        "denied" => (format!("Denied by {agent}"), p.warning),
        "conflicting" => ("Checks disagreed".to_owned(), p.warning),
        "held" => ("Waiting for you".to_owned(), p.warning),
        "warning" => ("Warned".to_owned(), p.warning),
        "reminded" => ("Reminded".to_owned(), p.neutral),
        "not_checked" => ("Check inconclusive".to_owned(), p.neutral),
        "snapshotted" => ("Snapshot saved".to_owned(), p.info),
        "allowed" if item["hold_outcome"]["decision"]["actor"] == "developer" => {
            ("You allowed it once".to_owned(), p.success)
        }
        "allowed" => (
            "One retry allowed by the coding agent".to_owned(),
            p.success,
        ),
        _ => ("Unknown".to_owned(), p.warning),
    };
    row().child(
        row()
            .h(24.)
            .px(9.)
            .radius(12.)
            .items_center()
            .border(1., tone.border)
            .fill(tone.bg)
            .child(text(caption).font(k.ty.small_medium).color(tone.fg)),
    )
}

/// The window width from which details stand beside the conversation, and the
/// width from which the chat list still fits next to both.
const DOCKS: f32 = 1100.;
const DOCKS_WITH_LIST: f32 = 1400.;
const DOCK: f32 = 400.;

/// Whether the open action's details stand beside the conversation.
pub(crate) fn docked(s: &Desktop, width: f32) -> bool {
    width >= DOCKS && s.workspace.inspector.is_some() && reading::shown(s)
}
/// Whether an action's details are open over or beside the conversation.
pub(crate) fn shown(s: &Desktop) -> bool {
    s.workspace.inspector.is_some() && reading::shown(s)
}
/// Whether the chat list makes room for them.
pub(super) fn needs_room(s: &Desktop, width: f32) -> bool {
    width < DOCKS_WITH_LIST && docked(s, width)
}

/// The details beside the conversation, which stays usable next to them.
pub(crate) fn aside(s: &Desktop, p: Palette, k: &Kit, width: f32) -> Option<El> {
    if !docked(s, width) {
        return None;
    }
    let (name, head, body) = parts(s, p, k, dismiss)?;
    Some(
        col()
            .key("activity-detail-aside")
            .role("complementary")
            .label(name)
            .w(DOCK)
            .h_full()
            .fill(p.card)
            .border_sides([0., 0., 0., 1.], p.border)
            .border_layout()
            .child(head)
            .child(el().w_full().h(1.).fill(p.border))
            .child(body.grow(1.)),
    )
}
/// Closes the details beside the conversation and returns to their action.
pub(crate) fn dismiss(s: &mut Desktop, tx: &mut Tx) {
    if let Some(q) = &s.workspace.inspector {
        tx.focus_when_shown(format!("activity-{}", q.activity), true);
    }
    close(s)
}

pub(crate) fn overlay(s: &Desktop, p: Palette, k: &Kit, width: f32, layers: &mut Vec<El>) {
    if s.workspace.inspector.is_none() {
        // An opened row on the Timeline offers the same answers.
        if full_session(s) && !s.workspace.goal {
            occurrences::overlay(s, p, k, layers);
        }
        return;
    }
    if !docked(s, width) {
        let Some((name, head, body)) = parts(s, p, k, |s, _| close(s)) else {
            return;
        };
        layers.push(crate::shell::dialog_layer(
            col()
                .key("activity-detail-dialog")
                .role("dialog")
                .label(name)
                .modal(true, close)
                .w_full()
                .max_w(640.)
                .min_h(0.)
                .shrink()
                .radius(16.)
                .fill(p.card)
                .border(1., p.border)
                .border_layout()
                .shadow(8., 18., rune::Color::BLACK.alpha(0.1))
                .child(head)
                .child(el().w_full().h(1.).fill(p.border))
                .child(body),
            p,
        ));
    }
    occurrences::overlay(s, p, k, layers);
}

/// The name, the title row and the scrolling details of the open action.
fn parts(
    s: &Desktop,
    p: Palette,
    k: &Kit,
    close: fn(&mut Desktop, &mut Tx),
) -> Option<(String, El, El)> {
    let q = s.workspace.inspector.as_ref()?;
    if s.in_setup
        || s.nav.current() != crate::Section::Workspace
        || s.workspace.goal
        || s.workspace.creating()
        || s.generation != q.generation
        || s.filters.session.as_deref() != Some(q.session.as_str())
    {
        return None;
    }
    let list = s.docs.get("timeline").filter(|doc| {
        doc["schema_version"] == 1 && doc["snapshot"] == q.snapshot && !q.snapshot.is_empty()
    })?;
    let row = timeline_items(list, &q.session).and_then(|items| {
        items
            .iter()
            .chain(cut_entries(list))
            .chain(
                array(&list["groups"])
                    .iter()
                    .flat_map(|group| array(&group["entries"]))
                    .filter(|entry| entry["kind"] == "could_not_review"),
            )
            .find(|item| item["activity_id"] == q.activity)
    })?;
    let agent = agent(s, &q.session);
    let detail = q.read(s, q.bodies);
    let data = detail.or_else(|| if q.bodies { q.read(s, false) } else { None });
    let item = data.map_or(row, |doc| &doc["activity"]);
    let note = |value: &str| {
        text(value.to_owned())
            .font(TextStyle::new(12., 400.).lh(18.))
            .color(p.muted)
            .wrap_anywhere()
    };
    let at = if time(s, row).is_empty() {
        time(s, item)
    } else {
        time(s, row)
    };
    let mut body = col().w_full().gap(12.).px(24.).pt(24.).child(note(&at));
    if item["status"].is_string() {
        body = body.child(status_line(item, agent, p, k));
    }
    let checks = array(data.map_or(&item["governance"], |d| &d["checks"]));
    let content = data.map_or(&Value::Null, |d| &d["content"]);
    let sentence = |text: &str| {
        let text = text.trim();
        text.strip_suffix('.').unwrap_or(text).to_owned()
    };
    let recorded = sentence(field(item, "check_reason"));
    let reason = captured(&content["reason"])
        .map(sentence)
        .filter(|text| !text.is_empty())
        .unwrap_or_else(|| recorded.clone());
    let findings = array(&item["findings"]);
    let review = row["kind"] == "could_not_review";
    let goal = [&item["goal_check"], &row["goal_check"]]
        .into_iter()
        .find(|check| check.is_object());
    let denied = item["status"] == "denied";
    if !checks.is_empty() || !findings.is_empty() || denied || review || goal.is_some() {
        body = body
            .child(divider(p))
            .child(section_title("Catalyst checks", p));
        let line = |value: String| {
            text(value)
                .font(k.ty.ui)
                .color(p.foreground)
                .wrap_anywhere()
        };
        let mut seen = HashSet::new();
        for check in checks {
            let sentence = check_text(check, item, agent);
            if seen.insert(sentence.clone()) {
                body = body.child(line(sentence));
            }
        }
        if findings.iter().any(|f| f["tool_output"] == true) {
            body = body.child(line(timeline_view::OUTPUT_FINDING.into()));
        }
        if !findings.is_empty() {
            let mut triggers: Vec<String> = Vec::new();
            for trigger in findings.iter().map(timeline_log::trigger) {
                if !triggers.contains(&trigger) {
                    triggers.push(trigger);
                }
            }
            body = body.child(line(format!("Trigger {}", triggers.join(", "))));
        }
        let undecided = item["status"] == "not_checked";
        if undecided && !recorded.is_empty() && recorded != reason {
            body = body.child(line(field(item, "check_reason").into()));
        }
        if !denied
            && !reason.is_empty()
            && (undecided
                || item["status"] == "warning"
                || checks.iter().any(timeline_log::explained))
        {
            body = body.child(line(format!("Reason: {reason}.")));
        }
        if undecided && item["kind"] == "tool" {
            let allowed = if checks.iter().any(timeline_log::emitted_allow) {
                "Catalyst allowed this. "
            } else {
                ""
            };
            body = body.child(line(format!(
                "{allowed}{}",
                execution(item).unwrap_or_default()
            )));
        }
        if let Some(check) = goal {
            body = body.child(line(timeline_log::goal_check(check)).color(p.muted));
        }
        if denied {
            let why = if reason.is_empty() {
                String::new()
            } else {
                format!(" Reason: {reason}.")
            };
            body = body.child(line(format!(
                "Catalyst did not decide this one: {agent} refused it itself.{why}"
            )));
        }
        if review {
            let why = match field(row, "reason") {
                "" => String::new(),
                reason => format!(" because {}", checks::reason(reason, agent)),
            };
            body = body.child(line(format!("{}{why}.", title(row))));
        }
    }
    if item["hold_outcome"].is_object() {
        body = body
            .child(divider(p))
            .child(section_title("What happened after the pause", p))
            .child(timeline_view::hold_details(
                &item["hold_outcome"],
                false,
                p,
                k,
            ));
    }
    if let Some(doc) = data {
        body = occurrences::view(s, doc, p, k, body);
        body = fields(body, p, item, doc);
        if s.loading {
            body = body.child(note("Loading full content…"));
        } else if q.bodies && detail.is_none() {
            body = body.child(note("Full content is unavailable."));
        } else if !q.bodies
            && doc["representation_truncated"]
                .as_object()
                .is_some_and(|m| m.values().any(|v| v == true))
        {
            body = body.child(
                Button::new("Load full content")
                    .on_press(|s: &mut Desktop| {
                        if let Some(mut q) = s.workspace.inspector.clone() {
                            q.bodies = true;
                            select(s, q);
                        }
                    })
                    .build(k)
                    .key("activity-full")
                    .press_on_return(),
            );
        }
    } else {
        body = body.child(note(if s.loading {
            "Loading activity…"
        } else {
            "Only the timeline preview is available."
        }));
        if row["truncated"] == true
            && let Some(value) = row["text"].as_str()
        {
            body = body.child(snippet(p, "preview", value));
        } else if item["kind"] == "tool" {
            if let Some(value) = tool_input(item) {
                body = body.child(snippet(p, "input", value));
            } else {
                body = body.child(note(input_notice(item)));
            }
        }
    }
    if data.is_some() && !archived(list) {
        body = body.child(save_panel(s, q, p, k));
    }
    // A scroll area stops at its last child, so the room under it is a child.
    body = body.child(el().w_full().h(12.));
    let name = title(row);
    let head = rune::row()
        .w_full()
        .px(24.)
        .py(16.)
        .gap(12.)
        .items_center()
        .child(
            text(name.clone())
                .font(TextStyle::new(16., 600.).mono().lh(24.))
                .color(p.foreground)
                .role("heading")
                .grow(1.)
                .min_w(0.)
                .shrink()
                .wrap_anywhere(),
        )
        .child(
            rune_kit::IconButton::new(k.glyph.close)
                .variant(rune_kit::IconButtonVariant::Ghost)
                .control_size(rune_kit::ControlSize::Small)
                .label("Close detail")
                .on_press_tx(close)
                .build(k)
                .key("close")
                .press_on_return(),
        );
    let body = body
        .key("activity-detail-body")
        .min_h(0.)
        .shrink()
        .scroll(ScrollSpec {
            stick_bottom: false,
        });
    Some((name, head, body))
}

pub(super) fn formatted(raw: &str, command: bool) -> (String, Option<String>) {
    use recorded_json::Json;
    let Some(data) = Json::parse(raw) else {
        return (raw.to_owned(), None);
    };
    if matches!(data, Json::Leaf(_)) {
        return (raw.to_owned(), None);
    }
    let line = ["command", "cmd"]
        .into_iter()
        .filter(|_| command)
        .find_map(|key| Some((key, data.get(key)?.text()?.to_owned())));
    match (line, data) {
        (Some((key, line)), Json::Object(mut rest)) => {
            rest.retain(|(name, _)| name != key);
            let rest = (!rest.is_empty()).then(|| Json::Object(rest).pretty());
            (line, rest)
        }
        (_, data) => (data.pretty(), None),
    }
}

fn fields(mut body: El, p: Palette, item: &Value, doc: &Value) -> El {
    let content = &doc["content"];
    let note = |value: &str| {
        text(value.to_owned())
            .font(TextStyle::new(12., 400.).lh(18.))
            .color(p.muted)
            .wrap_anywhere()
    };
    let input = if item["kind"] != "tool" && content["input"].is_null() {
        "prompt"
    } else {
        "input"
    };
    let mut heading_shown = false;
    let disabled = "Not saved — turn on Save prompts and commands in Settings › Privacy";
    for (key, name) in [
        ("message", "Message"),
        (input, "Input"),
        ("output", "Output"),
    ] {
        let f = &content[key];
        let value = captured(f);
        let command = key == "input"
            && item["kind"] == "tool"
            && matches!(
                field(item, "tool"),
                "Bash" | "bash" | "shell" | "exec_command" | "local_shell"
            );
        if value.is_none() && !command && f["state"] != "capture_disabled" {
            continue;
        }
        if key != "message" && !heading_shown {
            body = body
                .child(divider(p))
                .child(section_title("Input and output", p));
            heading_shown = true;
        }
        body = if key == "message" {
            body.child(divider(p)).child(section_title(name, p))
        } else {
            body.child(
                text(name)
                    .font(TextStyle::new(14., 500.).lh(20.))
                    .color(p.muted)
                    .mb(-4.),
            )
        };
        if let Some(value) = value {
            let (main, extra) = formatted(value, command);
            body = body.child(snippet(p, key, &main));
            if let Some(extra) = extra {
                body = body.child(note("Other tool arguments")).child(snippet(
                    p,
                    "other-arguments",
                    &extra,
                ));
            }
            for (show, message) in [
                (f["redacted"] == true, "Secrets were removed before saving."),
                (
                    f["truncated"] == true,
                    "The source was truncated when recorded.",
                ),
                (
                    doc["representation_truncated"][key] == true,
                    "Preview shortened for display; the stored source may contain more.",
                ),
            ] {
                if show {
                    body = body.child(note(message));
                }
            }
        } else {
            body = body.child(note(if command {
                input_notice(item)
            } else {
                disabled
            }));
        }
    }
    body
}

#[cfg(test)]
mod reader_tests {
    use super::*;
    use crate::{Reader, Section, startup::Route};
    use serde_json::json;
    use std::sync::{Arc, Mutex, mpsc};

    #[test]
    fn closing_inspector_cancels_pending_read_without_losing_page_or_accepting_late_details() {
        let mut s = Desktop::default();
        s.nav.go(Section::Workspace);
        s.scope = Route::Restored;
        s.filters.session = Some("chat".into());
        let (wake, rx) = mpsc::sync_channel(1);
        let next = Arc::new(Mutex::new(None));
        s.reader = Some(Reader {
            wake,
            next: next.clone(),
        });
        let list = json!({"schema_version":1,"projection_version":2,"mode":"list","session_ref":"chat","snapshot":"view","items":[{"activity_id":"item"}],"archived":true,"backup_id":"archive"});
        s.docs.insert("timeline", list.clone());
        let q = Selection {
            session: "chat".into(),
            snapshot: "view".into(),
            activity: "item".into(),
            generation: s.generation,
            bodies: false,
        };
        select(&mut s, q);
        rx.try_recv().unwrap();
        let job = next.lock().unwrap().take().unwrap();
        assert_eq!(job.scope, Route::Restored);
        assert_eq!(
            job.queries[0].args,
            [
                "timeline",
                "--session-ref",
                "chat",
                "--snapshot",
                "view",
                "--activity-id",
                "item"
            ]
        );
        let mut doc = json!({"schema_version":1,"projection_version":2,"mode":"activity","session_ref":"chat","snapshot":"view","activity":{"activity_id":"item"},"checks":[],"content":{}});
        let response = |d: Value| Ok(crate::data::Documents::from([("timeline_activity", d)]));
        accept(&mut s, job.generation, response(doc.clone()));
        assert!(
            s.workspace
                .inspector
                .as_ref()
                .unwrap()
                .read(&s, false)
                .is_none()
        );
        doc["archived"] = true.into();
        doc["backup_id"] = "archive".into();
        let mut q = s.workspace.inspector.clone().unwrap();
        q.bodies = true;
        select(&mut s, q);
        let full = next.lock().unwrap().take().unwrap();
        assert_eq!(full.queries[0].args.last().unwrap(), "--bodies");
        close(&mut s);
        assert!(full.cancel.load(std::sync::atomic::Ordering::Acquire));
        accept(&mut s, full.generation, response(doc));
        assert!(s.workspace.inspector.is_none());
        assert_eq!(s.docs.len(), 1);
        assert_eq!(s.docs["timeline"], list);
    }

    /// One action open in a chat, in a window that can make changes.
    fn action_open(chat: &str, room: bool) -> Desktop {
        let mut s = Desktop::default();
        s.nav.go(Section::Workspace);
        s.scope = Route::Ready;
        s.loading = false;
        s.changes.script = Some(Default::default());
        s.filters.session = Some(chat.into());
        let (wake, _) = mpsc::sync_channel(1);
        let next = Arc::new(Mutex::new(None));
        s.reader = Some(Reader { wake, next });
        s.docs.insert(
            "timeline",
            json!({"schema_version":1,"projection_version":2,"mode":"list","session_ref":chat,"snapshot":"view"}),
        );
        s.docs.insert(
            "bounded_activity",
            json!({"schema_version":1,"projection_version":2,"mode":"activity","session_ref":chat,"snapshot":"view","activity":{"activity_id":"item"},"checks":[],"content":{}}),
        );
        s.workspace.inspector = Some(Selection {
            session: chat.into(),
            snapshot: "view".into(),
            activity: "item".into(),
            generation: s.generation,
            bodies: false,
        });
        if room {
            crate::archive::measure(&mut s, chat);
            s.seen(vec![Some(
                json!({"schema_version":1,"mode":"list","session_ref":chat,"used_bytes":0,"budget_bytes":1024,"items":[],"unavailable":[]}),
            )]);
        }
        s
    }

    #[test]
    fn a_copy_is_saved_for_the_open_action_and_only_believed_when_it_matches() {
        let chat = format!("sref1_{}", "a".repeat(64));
        let copy = json!({"schema_version":1,"mode":"preserve","session_ref":chat,"bundle":{
            "schema_version":1,"id":format!("ar1_{}_{:048x}", "a".repeat(64), 1),"session_ref":chat,
            "source_kind":"activity","source_id":"item","completeness":"complete",
            "saved_at":"2026-12-07T09:00:00Z","data":{},"missing_parts":[]}});
        let mut other = copy.clone();
        other["bundle"]["source_id"] = json!("another");
        let failure = crate::runtime::Failure::new("full", "There is no room left.");
        for (answer, error) in [
            (Ok(copy.clone()), None),
            (Ok(other), Some(crate::archive::MISMATCH)),
            (Err(failure), Some("There is no room left.")),
        ] {
            let mut s = action_open(&chat, true);
            crate::archive::preserve(&mut s, &chat, "view", "item");
            crate::archive::preserve(&mut s, &chat, "view", "item");
            let sent = &s.changes.script.as_ref().unwrap().sent;
            assert_eq!(sent.len(), 1, "one copy at a time");
            assert_eq!(sent[0].argv.join(" "), "evidence preserve --json");
            let input: Value = serde_json::from_str(sent[0].input.as_deref().unwrap()).unwrap();
            assert_eq!(
                input,
                json!({"session_ref":chat,"snapshot":"view","activity_id":"item"})
            );
            s.answer(answer);
            assert_eq!(s.archive.save_error.as_deref(), error);
            assert_eq!(s.archive.saved.is_some(), error.is_none());
        }
        // The room left was never read, or the action was closed meanwhile.
        let mut s = action_open(&chat, false);
        crate::archive::preserve(&mut s, &chat, "view", "item");
        assert!(s.changes.script.as_ref().unwrap().sent.is_empty());
        let mut s = action_open(&chat, true);
        crate::archive::preserve(&mut s, &chat, "view", "item");
        close(&mut s);
        s.answer(Ok(copy));
        assert!(s.archive.saved.is_none() && s.archive.save_error.is_none());
    }
}

#[cfg(test)]
mod action_tests {
    use super::*;
    #[test]
    fn opening_a_chat_editor_drops_private_content_and_cancels_inspector_loading() {
        let mut s = Desktop::default();
        s.nav.go(crate::Section::Workspace);
        s.filters.session = Some("chat".into());
        s.scope = crate::startup::Route::Ready;
        let (wake, _rx) = std::sync::mpsc::sync_channel(1);
        s.reader = Some(crate::Reader {
            wake,
            next: Default::default(),
        });
        s.docs.insert("session_detail",serde_json::json!({"schema_version":1,"session_id":"one","session_ref":"chat","goal":{"status":"active","text":"Review"},"constraints":[]}));
        s.docs
            .insert("bounded_activity", serde_json::json!({"content":{}}));
        s.workspace.inspector = Some(Selection {
            session: "chat".into(),
            snapshot: "snapshot".into(),
            activity: "row".into(),
            generation: s.generation,
            bodies: true,
        });
        s.loading = true;
        actions::command(&mut s, "session:add-rule");
        assert!(s.workspace.action.is_some());
        assert!(!s.loading);
        assert!(!s.docs.contains_key("bounded_activity"));
        assert!(s.cancel.load(std::sync::atomic::Ordering::Acquire));
    }
}
