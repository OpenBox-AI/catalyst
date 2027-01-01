//! The review binds the exact inputs and dry-run response. Editing any input
//! invalidates both the check and the pending confirmation.
use super::*;
use serde_json::json;

pub(super) struct Draft {
    pub repo: String,
    pub text: TextEdit,
    pub paths: TextEdit,
    pub personal: bool,
    pub mode: usize,
    pub original: Option<Value>,
    pub full: bool,
    pub recheck: bool,
    pub selector: selector::Selector,
    pub expression: bool,
    pub corrections: Vec<Value>,
    pub review: Option<Review>,
    pub enforce: bool,
    pub scope_open: bool,
    pub size: crate::theme::EditorSize,
    pub softened: bool,
    pub error: Option<String>,
    /// How the saved rule is used, where its engine lets that be changed.
    pub setting: Option<setting::Setting>,
    pending: Option<Pending>,
}

pub(super) struct Review {
    pub compiled: Value,
    pub proposed: Value,
    pub input: Value,
    fingerprint: Value,
}
struct Pending {
    fingerprint: Value,
    /// The running command, so that cancelling the draft stops its check.
    key: String,
    /// When a recording answers. Zero until it is first looked at.
    #[cfg(any(test, feature = "fixture-preview"))]
    due: Option<f64>,
}

/// One command of a save, and what its answer is for.
struct Call {
    args: Vec<String>,
    input: Value,
    step: Step,
}
enum Step {
    /// Checks the words. The answer goes into the command after it.
    Check {
        body: Value,
    },
    /// Shows what saving would write, for the developer to confirm.
    Preview {
        compiled: Value,
        body: Value,
    },
    Save,
}
enum Next {
    Then(Call),
    Reviewed,
    Saved,
}

impl Draft {
    pub fn new(value: &str, repo: &str) -> Self {
        Self {
            repo: repo.into(),
            text: TextEdit::new(value),
            paths: TextEdit::default(),
            personal: true,
            mode: 1,
            original: None,
            full: false,
            recheck: false,
            selector: Default::default(),
            expression: false,
            corrections: vec![],
            review: None,
            enforce: true,
            scope_open: false,
            size: Default::default(),
            softened: false,
            error: None,
            setting: None,
            pending: None,
        }
    }
    /// Whether everything a check depends on is as it was saved.
    pub fn untouched(&self) -> bool {
        let Some(rule) = &self.original else {
            return false;
        };
        let saved = Self::edit(rule, &self.repo);
        !self.recheck
            && self.review.is_none()
            && !self.selector.transfer()
            && self.text.text == saved.text.text
            && self.paths.text == saved.paths.text
            && self.mode == saved.mode
            && self.selector.payload() == saved.selector.payload()
    }
    pub fn edit(rule: &Value, repo: &str) -> Self {
        let paths = list(&rule["trigger"]["paths"])
            .iter()
            .filter_map(Value::as_str)
            .collect::<Vec<_>>()
            .join(", ");
        Self {
            personal: rule["authority"] == "personal",
            mode: match val(rule, "on_violation") {
                "warn" => 0,
                "block" => 2,
                "approve" => 3,
                _ if response(rule) == "Block" => 2,
                _ => 1,
            },
            paths: TextEdit::new(paths),
            original: Some(rule.clone()),
            full: true,
            selector: selector::Selector::from_rule(rule),
            setting: setting::Setting::of(rule),
            ..Self::new(rule_text(rule), repo)
        }
    }
    pub fn busy(&self) -> bool {
        self.pending.is_some()
    }
    pub fn invalidate(&mut self) {
        self.review = None;
        self.error = None;
        self.pending = None;
        self.expression = false;
        self.softened = false;
    }
    pub fn valid(&self) -> bool {
        !self.text.text.trim().is_empty()
            && self
                .selector
                .invalid(&paths(&self.paths.text), self.mode)
                .is_none()
    }
    pub fn title(&self) -> &'static str {
        if self.recheck {
            "Recheck rule"
        } else if self.original.is_some() {
            "Edit rule"
        } else {
            "Add rule"
        }
    }
    pub fn judged(&self) -> bool {
        self.review
            .as_ref()
            .map(|r| r.compiled["method"] == "judged")
            .unwrap_or_else(|| {
                self.original.as_ref().is_some_and(|r| {
                    r["method"] == "judged"
                        && rule_text(r) == self.text.text
                        && paths(&self.paths.text)
                            == list(&r["trigger"]["paths"])
                                .iter()
                                .filter_map(Value::as_str)
                                .collect::<Vec<_>>()
                })
            })
    }
    fn fingerprint(&self) -> Value {
        json!([
            self.repo,
            self.text.text,
            self.paths.text,
            self.personal,
            self.mode,
            self.enforce,
            self.recheck,
            self.selector.payload(),
            self.corrections,
            self.original
        ])
    }
}

pub(super) fn paths(value: &str) -> Vec<&str> {
    value
        .split([',', '\n'])
        .map(str::trim)
        .filter(|v| !v.is_empty())
        .collect()
}
pub(super) fn active_mut(s: &mut Desktop) -> Option<&mut Draft> {
    let root = current(s)?.to_owned();
    s.rules.drafts.get_mut(&root)
}
pub(super) fn cancel(s: &mut Desktop) {
    if let Some(root) = current(s).map(str::to_owned)
        && let Some(draft) = s.rules.drafts.remove(&root)
        && let Some(pending) = draft.pending
    {
        s.changes.cancel(&pending.key);
    }
}
/// Stops the checks of drafts whose page is being left. The drafts stay.
pub(super) fn leave(s: &mut Desktop) {
    for draft in s.rules.drafts.values_mut() {
        if let Some(pending) = &draft.pending {
            s.changes.cancel(&pending.key);
        }
        draft.invalidate();
        draft.scope_open = false;
    }
}
/// Names the latest save, and with it the change that carries it out.
pub(super) fn key(s: &Desktop) -> String {
    format!("rule-draft-{}", s.rules.attempt)
}
pub(super) fn submit(s: &mut Desktop) {
    if !can_write(s) {
        return;
    }
    s.rules.attempt += 1;
    let key = key(s);
    let Some(d) = active_mut(s) else { return };
    if !d.valid() || d.busy() {
        return;
    }
    d.error = None;
    d.pending = Some(Pending {
        fingerprint: d.fingerprint(),
        key,
        #[cfg(any(test, feature = "fixture-preview"))]
        due: None,
    });
    if s.can_change() {
        start(s)
    }
}
/// Begins the save that was asked for, if the draft is still the same.
fn start(s: &mut Desktop) {
    let Some(root) = current(s).map(str::to_owned) else {
        return;
    };
    let allowed = can_write(s);
    let Some(d) = s.rules.drafts.get(&root) else {
        return;
    };
    let same = d
        .pending
        .as_ref()
        .is_some_and(|p| p.fingerprint == d.fingerprint());
    let first = if same && d.valid() && allowed {
        Some(d.begin(s))
    } else {
        None
    };
    let d = s.rules.drafts.get_mut(&root).expect("just found");
    match first {
        Some(Ok(call)) => drive(s, root, call),
        Some(Err(e)) => {
            d.pending = None;
            d.error = Some(e);
        }
        None => d.pending = None,
    }
}
fn drive(s: &mut Desktop, root: String, call: Call) {
    let Some(d) = s.rules.drafts.get(&root) else {
        return;
    };
    let Some(pending) = &d.pending else { return };
    let ticket = pending.fingerprint.clone();
    let key = pending.key.clone();
    let args: Vec<&str> = call.args.iter().map(String::as_str).collect();
    let step = call.step;
    actions::send(s, &key, &args, Some(call.input), move |s, reply| {
        let Some(d) = s.rules.drafts.get_mut(&root) else {
            return;
        };
        let waiting = d.pending.is_some();
        // A save that went through is done, even if its page was left.
        let saved = matches!(step, Step::Save) && reply.is_ok();
        if d.fingerprint() != ticket || !(waiting || saved) {
            return;
        }
        match reply.and_then(|doc| d.accept(step, doc)) {
            Err(e) => {
                d.pending = None;
                d.error = Some(e);
            }
            Ok(Next::Then(call)) => {
                // Accepting a check can soften Block to Ask.
                let now = d.fingerprint();
                if let Some(pending) = &mut d.pending {
                    pending.fingerprint = now;
                }
                drive(s, root, call);
            }
            Ok(Next::Reviewed) => {
                d.pending = None;
                if d.recheck
                    && let Some(rule) = d.original.clone()
                {
                    let repo = d.repo.clone();
                    s.rules.compilation_error = None;
                    s.rules.preview = Some((repo, rule));
                }
            }
            Ok(Next::Saved) => {
                if !d.full {
                    s.rules.softened = d.softened;
                }
                s.rules.drafts.remove(&root);
                actions::reread(s);
            }
        }
    });
}
pub(super) fn retry(s: &mut Desktop) {
    if let Some(d) = active_mut(s)
        && !d.busy()
    {
        d.invalidate();
        submit(s)
    }
}
pub(super) fn wrong(s: &mut Desktop, index: usize) {
    let Some(d) = active_mut(s) else { return };
    if d.busy() {
        return;
    }
    let Some(e) = d
        .review
        .as_ref()
        .and_then(|v| v.compiled["examples"].get(index))
    else {
        return;
    };
    let action = val(e, "action").to_owned();
    let verdict = e["got"].as_str().unwrap_or_else(|| val(e, "expect"));
    if action.is_empty() || !matches!(verdict, "block" | "allow") {
        return;
    }
    d.corrections.retain(|c| c["example"] != action);
    d.corrections
        .push(json!({"example":action,"expected":if verdict=="block"{"allow"}else{"block"}}));
    retry(s);
}

impl Draft {
    fn body(&self) -> Value {
        let mut body = json!({"text":self.text.text.trim()});
        let patterns = paths(&self.paths.text);
        if let Some(selector) = self.selector.payload() {
            body["scope"] = json!({"paths":patterns,"selector":selector});
        } else if !patterns.is_empty() {
            body["scope"] = json!({"paths":patterns});
        }
        if !self.corrections.is_empty() {
            body["feedback"] = json!(&self.corrections)
        }
        body
    }

    fn set(&self, input: Value, step: Step) -> Call {
        let mut args = actions::file_args(&self.repo, self.personal);
        if matches!(step, Step::Preview { .. }) {
            args.push("--dry-run");
        }
        Call {
            args: args.into_iter().map(str::to_owned).collect(),
            input,
            step,
        }
    }

    /// The first command: the check, or the save that was already reviewed.
    fn begin(&self, s: &Desktop) -> Result<Call, String> {
        if let Some(original) = &self.original
            && (!actions::selected(s, &self.repo, original)
                || self.personal != (original["authority"] == "personal"))
        {
            return Err("The rule changed. Open it again to review its current settings.".into());
        }
        if let Some(review) = &self.review {
            if review.fingerprint != self.fingerprint() {
                return Err("Check this rule again before confirming.".into());
            }
            return Ok(self.set(review.input.clone(), Step::Save));
        }
        let mut body = self.body();
        let mut compile = body.clone();
        let mut args = vec!["rules", "compile", "--repo", self.repo.as_str()];
        if let Some(rule) = &self.original {
            let mut reference = json!({"id":rule["label"]});
            if self.personal {
                reference["personal"] = true.into();
            }
            if self.recheck {
                reference["personal"] = self.personal.into();
                args.insert(2, "--progress");
                compile = json!({"rule":reference,"feedback":self.corrections});
            } else {
                compile["replaces"] = reference;
            }
            body["id"] = rule["label"].clone();
        }
        Ok(Call {
            args: args.into_iter().map(str::to_owned).collect(),
            input: compile,
            step: Step::Check { body },
        })
    }

    /// Takes one answer and says what follows it.
    fn accept(&mut self, step: Step, reply: Value) -> Result<Next, String> {
        let (compiled, mut body) = match step {
            Step::Save => return Ok(Next::Saved),
            Step::Preview { compiled, body } => {
                self.review = Some(Review {
                    compiled,
                    proposed: reply,
                    input: body,
                    fingerprint: self.fingerprint(),
                });
                return Ok(Next::Reviewed);
            }
            Step::Check { body } => (reply, body),
        };
        let method = val(&compiled, "method");
        if !matches!(method, "exact" | "judged") {
            return Err("This version of Catalyst can’t show this check.".into());
        }
        if self.recheck {
            let candidate = &compiled["candidate"];
            if candidate["id"] != body["id"]
                || candidate["rule"]["text"] != body["text"]
                || !candidate["expected_revision"].is_string()
            {
                return Err("Update Catalyst to restore rules.".into());
            }
            body = json!({"id":body["id"],"recompile":candidate});
        } else {
            let written = self.original.as_ref().map(|r| {
                r["on_violation_written"]
                    .as_str()
                    .unwrap_or_else(|| val(r, "on_violation"))
            });
            let changed = self
                .original
                .as_ref()
                .is_none_or(|v| Self::edit(v, &self.repo).mode != self.mode);
            if method == "judged" && self.mode == 2 && written != Some("block") && changed {
                self.mode = 1;
                self.softened = true;
            }
            if changed {
                body["on_violation"] =
                    json!(["warn", "acknowledge", "block", "approve"][self.mode]);
            }
            if self.full && self.original.is_none() && self.mode == 2 && self.enforce {
                body["status"] = "active".into();
            }
            let mut payload = json!({});
            for field in [
                "model",
                "method",
                "check",
                "explanation",
                "examples",
                "reason",
            ] {
                if let Some(v) = compiled.get(field) {
                    payload[field] = v.clone()
                }
            }
            body["compiled"] = payload;
        }
        if !self.full {
            return Ok(Next::Then(self.set(body, Step::Save)));
        }
        let step = Step::Preview {
            compiled,
            body: body.clone(),
        };
        Ok(Next::Then(self.set(body, step)))
    }
}

#[cfg(any(test, feature = "fixture-preview"))]
pub(super) fn resolve(s: &mut Desktop) {
    start(s)
}

#[cfg(any(test, feature = "fixture-preview"))]
pub(super) fn poll(s: &mut Desktop, now: f64, tx: &mut rune::Tx) -> bool {
    if s.nav.current() != Section::Rules || s.in_setup || s.closed || !simulated(s) {
        return false;
    }
    let Some(d) = active_mut(s) else { return false };
    let Some(job) = &mut d.pending else {
        return false;
    };
    let due = *job.due.get_or_insert(now + 0.24);
    if now < due {
        tx.wake_after(std::time::Duration::from_secs_f64(due - now));
        return false;
    }
    resolve(s);
    if active_mut(s).is_some_and(|d| d.review.is_some()) {
        tx.scroll_into_view("rule-check-card");
    }
    true
}
