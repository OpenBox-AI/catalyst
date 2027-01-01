//! Security Check belongs to the window. Leaving Agents must not cancel the
//! request or attach its result to another page's query set.
use super::*;
use crate::startup::Route;
use rune::Tx;
use std::{
    collections::HashSet,
    sync::{
        Arc,
        atomic::{AtomicBool, Ordering},
    },
    thread::JoinHandle,
    time::Duration,
};

pub(crate) mod findings;
mod report;
use findings::groups;
#[cfg(test)]
mod tests;

#[derive(Default, Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Mode {
    #[default]
    Standard,
    Deep,
    Model,
}
impl Mode {
    fn args(self) -> &'static [&'static str] {
        match self {
            Self::Standard => &["scan"],
            Self::Deep => &["scan", "--with-semgrep"],
            Self::Model => &["scan", "--with-checker"],
        }
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    fn label(self) -> &'static str {
        match self {
            Self::Standard => "standard",
            Self::Deep => "deep",
            Self::Model => "model",
        }
    }
}
#[derive(Clone, Copy, Debug)]
enum Failure {
    Failed,
    Unavailable,
    Mismatch,
}
type Outcome = Result<Value, Failure>;
struct Native {
    cancel: Arc<AtomicBool>,
    worker: Option<JoinHandle<Result<Outcome, Route>>>,
}
impl Drop for Native {
    fn drop(&mut self) {
        self.cancel.store(true, Ordering::Release);
        if let Some(worker) = self.worker.take() {
            let _ = worker.join();
        }
    }
}

enum Pending {
    Native(Native),
    #[cfg(any(test, feature = "fixture-preview"))]
    Recording {
        due: Option<f64>,
        result: Outcome,
    },
}
#[derive(Default)]
pub(crate) struct State {
    mode: Mode,
    pending: Option<Pending>,
    failure: Option<Failure>,
    stale: bool,
    reviewed: HashSet<String>,
    serial: u64,
}
impl State {
    /// Ends a check whose answer cannot be used, and says that it did.
    pub(crate) fn stop(&mut self) {
        if self.pending.take().is_some() {
            self.failure = Some(Failure::Failed)
        }
    }
    pub(crate) fn running(&self) -> bool {
        self.pending.is_some()
    }
    pub(crate) fn failed(&self) -> bool {
        self.failure.is_some()
    }
    fn stale(&self) -> bool {
        self.stale
    }
}

fn classify(code: &str) -> Failure {
    match code {
        "invalid_scan" | "invalid_response" => Failure::Mismatch,
        "upgrade_required" | "unsupported_platform" | "unsupported" => Failure::Unavailable,
        _ => Failure::Failed,
    }
}

#[cfg(any(test, feature = "fixture-preview"))]
fn recorded(tape: &Value, mode: Mode) -> Outcome {
    let mut rows = list(&tape["scans"])
        .iter()
        .filter(|v| v["mode"] == mode.label() && v["args"] == serde_json::json!(mode.args()));
    let run = rows.next().ok_or(Failure::Unavailable)?;
    if rows.next().is_some() {
        return Err(Failure::Mismatch);
    }
    let reply = &run["result"];
    match word(&reply["kind"]) {
        "document" if valid("scan", &reply["body"]) => Ok(reply["body"].clone()),
        "document" => Err(Failure::Mismatch),
        "error" => Err(classify(word(&reply["code"]))),
        _ => Err(Failure::Failed),
    }
}

fn begin(s: &Desktop, mode: Mode) -> Result<Pending, Failure> {
    #[cfg(any(test, feature = "fixture-preview"))]
    if let Some(tape) = &s.preview {
        if s.reader.is_some() {
            return Err(Failure::Unavailable);
        }
        return Ok(Pending::Recording {
            due: None,
            result: recorded(&tape.security, mode),
        });
    }
    if s.reader.is_none() {
        return Err(Failure::Unavailable);
    }
    let cancel = Arc::new(AtomicBool::new(false));
    let signal = cancel.clone();
    let worker = std::thread::Builder::new()
        .name("security-check".into())
        .spawn(move || {
            let (_, docs) = crate::guarded_read(
                Route::Ready,
                || crate::runtime::probe(&signal),
                || {
                    let page = crate::data::Page {
                        queries: vec![request("scan", mode.args())],
                        rules: None,
                        known: Default::default(),
                        scope: Route::Ready,
                    };
                    let old = AtomicBool::new(false);
                    crate::data::load(page, &signal, &old, &mut |_| {})
                },
            )?;
            Ok(docs
                .map_err(|e| classify(&e))
                .and_then(|mut docs| docs.remove("scan").ok_or(Failure::Mismatch)))
        })
        .map_err(|_| Failure::Failed)?;
    Ok(Pending::Native(Native {
        cancel,
        worker: Some(worker),
    }))
}

pub(crate) fn start(s: &mut Desktop, mode: Mode) {
    if s.closed
        || s.in_setup
        || s.scope != Route::Ready
        || s.nav.current() != Section::Agents
        || s.scan.running()
    {
        return;
    }
    s.scan.mode = mode;
    s.scan.serial = s.scan.serial.wrapping_add(1);
    s.scan.reviewed.clear();
    s.agents.copies.clear();
    s.scan.failure = None;
    match begin(s, mode) {
        Ok(job) => s.scan.pending = Some(job),
        Err(error) => accept(s, Err(error)),
    }
}

fn older(next: &Value, current: &Value) -> bool {
    if let (Some(a), Some(b)) = (next["run"].as_u64(), current["run"].as_u64()) {
        return a < b;
    }
    let stamp = |doc: &Value| chrono::DateTime::parse_from_rfc3339(word(&doc["scanned_at"])).ok();
    stamp(next).zip(stamp(current)).is_some_and(|(a, b)| a < b)
}

fn accept(s: &mut Desktop, result: Outcome) {
    if s.closed || s.scope != Route::Ready {
        return;
    }
    match result {
        Err(error) => {
            s.scan.failure = Some(error);
            s.scan.stale = s.last_scan.is_some();
        }
        Ok(report) if !valid("scan", &report) => {
            s.scan.failure = Some(Failure::Mismatch);
            s.scan.stale = s.last_scan.is_some();
        }
        Ok(report) => {
            s.track("protection_scan_completed", serde_json::json!({}));
            if s.last_scan.as_ref().is_some_and(|old| older(&report, old)) {
                return;
            }
            s.scan.failure = None;
            s.scan.stale = false;
            if !s.in_setup && s.nav.current() == Section::Agents && s.filters.state.is_none() {
                s.docs.insert("scan", report.clone());
            }
            s.last_scan = Some(report);
        }
    }
}

pub(crate) fn poll(s: &mut Desktop, _now: f64, tx: &mut Tx) -> bool {
    if s.closed || s.scope != Route::Ready {
        s.scan.pending = None;
        return false;
    }
    let Some(pending) = s.scan.pending.as_mut() else {
        return false;
    };
    let result = match pending {
        Pending::Native(job) => {
            if !job.worker.as_ref().is_some_and(JoinHandle::is_finished) {
                tx.wake_after(Duration::from_millis(60));
                return false;
            }
            match job.worker.take().unwrap().join() {
                Ok(Ok(result)) => result,
                Ok(Err(route)) => {
                    s.block_profile(s.generation, route);
                    return true;
                }
                Err(_) => Err(Failure::Failed),
            }
        }
        #[cfg(any(test, feature = "fixture-preview"))]
        Pending::Recording { due, result } => {
            let deadline = *due.get_or_insert(_now + 0.12);
            if _now < deadline {
                tx.wake_after(Duration::from_secs_f64(deadline - _now));
                return false;
            }
            std::mem::replace(result, Err(Failure::Failed))
        }
    };
    s.scan.pending = None;
    accept(s, result);
    true
}

fn mark(s: &mut Desktop, key: &str) {
    if s.scope != Route::Ready
        || s.nav.current() != Section::Agents
        || s.in_setup
        || s.scan.running()
        || s.scan.stale()
    {
        return;
    }
    if s.last_scan
        .as_ref()
        .is_some_and(|doc| groups(list(&doc["findings"])).iter().any(|g| g.key == key))
    {
        s.scan.reviewed.insert(key.to_owned());
    }
}

fn heading(title: &str, p: Palette) -> El {
    text(title.to_owned())
        .font(TextStyle::new(14., 500.).lh(20.))
        .color(p.muted)
        .role("heading")
        .wrap()
}
fn note(message: &str, p: Palette) -> El {
    text(message.to_owned())
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(p.muted)
        .wrap()
}
fn paragraph(message: &str, p: Palette) -> El {
    text(message.to_owned())
        .font(TextStyle::new(14., 400.).lh(20.))
        .color(p.foreground)
        .wrap()
}
fn human(s: &str) -> String {
    let value = s
        .split(['-', '_', '.', '/'])
        .filter(|word| !word.is_empty())
        .collect::<Vec<_>>()
        .join(" ");
    let mut chars = value.trim().chars();
    chars
        .next()
        .map(|c| format!("{}{}", c.to_uppercase(), chars.as_str()))
        .unwrap_or_default()
}
fn gap_summary(doc: &Value) -> String {
    let totals = &doc["summary"];
    let mut labels = Vec::new();
    for (v, noun, verb) in [
        (&totals["skipped"], "item", "skipped"),
        (&totals["unavailable"], "item", "unavailable"),
        (&totals["truncated"], "item", "only partly checked"),
        (&totals["findings_omitted"], "finding detail", "left out"),
        (&totals["skips_omitted"], "skipped item detail", "left out"),
        (&doc["scope"]["roots_omitted"], "project folder", "left out"),
    ] {
        let n = count(v);
        if n != 0 {
            labels.push(format!(
                "{n} {noun}{} {verb}",
                if n == 1 { "" } else { "s" }
            ))
        }
    }
    if doc["scope"]["regexp2_exhausted"] == true {
        labels.push("pattern matching reached its time limit".into())
    }
    labels.join(" · ")
}

fn expanded(s: &Desktop, key: &str) -> bool {
    s.agents.disclosures.contains(key)
}
fn disclosure(s: &Desktop, key: &str, caption: &str, p: Palette, k: &Kit) -> El {
    let open = expanded(s, key);
    let id = key.to_owned();
    crate::shell::disclosure(caption, open, p, k, move |s| {
        if !s.agents.disclosures.remove(&id) {
            s.agents.disclosures.insert(id.clone());
        }
    })
    .key(key.to_owned())
}

fn run_button(s: &Desktop, k: &Kit, caption: &str, key: &str, mode: Mode) -> El {
    let disabled = s.scan.running() || s.scope != Route::Ready;
    let working = caption == "Checking…";
    let button = crate::theme::secondary_button(k, caption, |b| {
        let b = b
            .disabled(disabled)
            .on_press(move |s: &mut Desktop| start(s, mode));
        if working {
            b.label_with(|font, ink| crate::shell::busy_label("Checking…", font, ink))
        } else {
            b
        }
    });
    let button = if working { button.px(10.) } else { button };
    button.key(key.to_owned())
}

pub(super) fn view(s: &Desktop, p: Palette, k: &Kit, device: &str, width: f32) -> El {
    let scan = document(s, "scan");
    let busy = s.scan.running();
    let scanned = !scan.is_null();
    let action_name = if busy {
        "Checking…"
    } else if scanned {
        "Retry Security Check"
    } else {
        "Run Security Check"
    };
    let mut checks = card(
        p,
        "Security Check",
        Some(run_button(s, k, action_name, "scan-start", Mode::Standard)),
    )
    .key("security-check");
    for (name, desc, kinds) in [
        (
            "Agent settings",
            "Permissions and automatic commands",
            &["hook-command"][..],
        ),
        (
            "Instructions and skills",
            "Directions that could lead your agent off task",
            &["instruction", "skill"][..],
        ),
        (
            "Connected tools",
            "Unexpected commands or requests for access",
            &["mcp-launch-command", "mcp-tool-definition"][..],
        ),
    ] {
        let state = if busy {
            "Checking".into()
        } else if !scanned && s.scan.failure.is_some() {
            "Not checked".into()
        } else {
            area(scan, kinds)
        };
        checks = checks.child(item(p, name, desc, None, pill(p, &state)));
    }
    let mut notes = col().px(24.).pt(12.).pb(16.).gap(8.).w_full();
    if let Some(err) = s.scan.failure {
        notes=notes.child(note(if matches!(err,Failure::Unavailable|Failure::Mismatch){"This version of Catalyst can’t run this check here. Update Catalyst, then try again."}else{"The check didn’t finish. Try again."},p).role("alert"));
    }
    if scan["scope"]["coverage"] == "partial" {
        notes = notes.child(note(
            &format!("Check incomplete: {}.", gap_summary(scan)),
            p,
        ));
    }
    if scanned {
        notes = notes.child(note(
            &format!(
                "Last checked {}.",
                crate::history::time(s, word(&scan["scanned_at"]), true)
            ),
            p,
        ));
    }
    notes=notes.child(note(&format!("Checks agent settings, instructions and connected tools on this {device}. It is not a full code or malware audit."),p));
    let mut panel = col()
        .w_full()
        .gap(16.)
        .role("region")
        .label("Security Check results")
        .child(checks.child(line(p)).child(notes));
    if let Some(error) = s.scan.failure {
        let message = if matches!(error, Failure::Mismatch) {
            "Something in Catalyst is out of date. Update Catalyst and try again."
        } else {
            "Security Check couldn’t finish. Try again."
        };
        panel = panel.child(crate::shell::error_note(message, p, k).w_full());
    }
    if !list(&scan["findings"]).is_empty() {
        panel = panel.child(findings::view(s, scan, p, k))
    }
    let caption = if scanned {
        "Full report and deeper checks"
    } else {
        "Deeper checks"
    };
    panel = panel.child(
        row().mb(if s.agents.deeper { -16. } else { 0. }).child(
            Button::new(caption)
                .expanded(s.agents.deeper)
                .variant(ButtonVariant::Ghost)
                .label_with(move |_, _| {
                    text(caption)
                        .font(TextStyle::new(14., 500.).lh(20.))
                        .color(p.primary)
                })
                .on_press(|s: &mut Desktop| s.agents.deeper = !s.agents.deeper)
                .build(k)
                .px(0.)
                .h(32.)
                .hover(rune::Color::TRANSPARENT)
                .key("deeper"),
        ),
    );
    if s.agents.deeper {
        if scanned {
            panel = report::view(s, scan, p, k, device, panel, width)
        }
        panel=panel.child(card(p,"Deeper checks",None).key("scan-advanced")
        .child(top_item(p,"Deep Security Check",&format!("Also checks your code for known risky patterns. This runs on your {device}."),run_button(s,k,"Run deep Security Check","scan-deep",Mode::Deep)))
        .child(top_item(p,"Model review","Sends up to eight short snippets per agent, with passwords and keys hidden, to your checker model for a second opinion. That model may run online.",run_button(s,k,"Check with model review","scan-model",Mode::Model))));
    }
    panel
}
