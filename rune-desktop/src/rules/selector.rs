//! A connected-app selector is part of the rule scope. Keep a saved selector
//! enabled even when the editor is collapsed so an edit cannot broaden it.
use super::*;
use rune_kit::Switch;

const NAME_ERROR: &str = "Enter exact names up to 128 characters. Use letters, numbers, dots, hyphens or single underscores.";
const UNSUPPORTED: &str = "Catalyst can’t limit a rule to this action yet.";
const AMOUNT_ERROR: &str = "Enter an amount in pounds, for example 50.00.";
const FILES_ERROR: &str =
    "Payment rules don’t use files. Clear the files box so the rule can check payments.";
const ASK_ERROR: &str = "Payment rules can only use Ask.";

#[derive(Default, Clone)]
pub(super) struct Selector {
    open: bool,
    saved: bool,
    version: Option<u64>,
    server: TextEdit,
    operation: TextEdit,
    amount: TextEdit,
    last_amount: String,
}

fn decimal(text: &str) -> bool {
    let (whole, fraction) = text.split_once('.').unwrap_or((text, ""));
    fraction.len() <= 2
        && whole
            .bytes()
            .chain(fraction.bytes())
            .all(|b| b.is_ascii_digit())
}

// The wire format is a positive safe integer. Avoid rounding through floats.
fn pence(text: &str) -> Option<u64> {
    if !decimal(text) {
        return None;
    }
    let (whole, fraction) = text.split_once('.').unwrap_or((text, ""));
    let pounds = if whole.is_empty() {
        0
    } else {
        whole.parse::<u64>().ok()?
    };
    let coins = match fraction.len() {
        0 => 0,
        1 => fraction.parse::<u64>().ok()? * 10,
        _ => fraction.parse().ok()?,
    };
    let n = pounds.checked_mul(100)?.checked_add(coins)?;
    (1..=9_007_199_254_740_991).contains(&n).then_some(n)
}

impl Selector {
    pub(super) fn from_rule(rule: &Value) -> Self {
        let selector = &rule["trigger"]["selector"];
        if selector.is_null() {
            return Self::default();
        }
        let limit = &selector["review_above_pence"];
        let version = match selector["version"].as_u64() {
            Some(1) if selector.get("review_above_pence").is_none() => 1,
            Some(2) => 2,
            _ => 0,
        };
        let amount = limit
            .as_u64()
            .map(|n| {
                let mut value = format!("{}.{:02}", n / 100, n % 100);
                if value.ends_with('0') {
                    value.pop();
                }
                if value.ends_with(".0") {
                    value.truncate(value.len() - 2)
                }
                value
            })
            .unwrap_or_default();
        Self {
            open: true,
            saved: true,
            version: Some(version),
            server: TextEdit::new(val(selector, "server")),
            operation: TextEdit::new(val(selector, "operation")),
            amount: TextEdit::new(&amount),
            last_amount: amount,
        }
    }

    pub(super) fn transfer(&self) -> bool {
        self.version == Some(2)
    }

    pub(super) fn payload(&self) -> Option<Value> {
        let version = self.version?;
        let mut selector = serde_json::json!({"version":version,"server":self.server.text,"operation":self.operation.text});
        if self.transfer()
            && let Some(amount) = pence(&self.amount.text)
        {
            selector["review_above_pence"] = amount.into();
        }
        Some(selector)
    }

    pub(super) fn invalid(&self, paths: &[&str], mode: usize) -> Option<&'static str> {
        let version = self.version?;
        for name in [&self.server.text, &self.operation.text] {
            if !(1..=128).contains(&name.len())
                || name.contains("__")
                || !name
                    .bytes()
                    .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-'))
            {
                return Some(NAME_ERROR);
            }
        }
        if version == 1 {
            return None;
        }
        if !self.transfer() || self.operation.text != "transfer_funds" {
            return Some(UNSUPPORTED);
        }
        if pence(&self.amount.text).is_none() {
            return Some(AMOUNT_ERROR);
        }
        if !paths.is_empty() && paths != ["**"] {
            return Some(FILES_ERROR);
        }
        (mode != 1).then_some(ASK_ERROR)
    }
}

fn input(
    draft: &draft::Draft,
    k: &Kit,
    p: Palette,
    title: &str,
    key: &'static str,
    field: fn(&mut Selector) -> &mut TextEdit,
    current: &TextEdit,
) -> El {
    let repo = draft.repo.clone();
    let root = repo.clone();
    let read_only =
        draft.busy() || draft.recheck || (key == "rule-operation" && draft.selector.transfer());
    let control = TextInput::new(current)
        .label(title)
        .width(None)
        .height(36.)
        .read_only(read_only)
        .on_edit(move |s: &mut Desktop| {
            field(
                &mut s
                    .rules
                    .drafts
                    .get_mut(&repo)
                    .expect("active rule draft")
                    .selector,
            )
        })
        .on_change(move |s: &mut Desktop, _| {
            let Some(d) = s.rules.drafts.get_mut(&root) else {
                return;
            };
            if key == "rule-limit" {
                let selector = &mut d.selector;
                if !decimal(&selector.amount.text) {
                    selector.amount.replace_text(&selector.last_amount);
                    return;
                }
                selector.last_amount.clone_from(&selector.amount.text);
            }
            d.invalidate();
        })
        .build(&crate::theme::form_fields(k, p))
        .key(key)
        .w_full()
        .border(1., if current.focused { p.ring } else { p.input })
        .fill(crate::theme::control_on_card(k));
    col()
        .gap(6.)
        .child(
            text(title.to_owned())
                .font(k.ty.ui_medium)
                .color(p.foreground),
        )
        .child(control)
}

pub(super) fn view(_s: &Desktop, draft: &draft::Draft, p: Palette, k: &Kit) -> El {
    let selector = &draft.selector;
    let root = draft.repo.clone();
    let trigger = Button::new("Advanced")
        .variant(ButtonVariant::Ghost)
        .expanded(selector.open)
        .label_with(move |_, _| label("Advanced", 14., 500., p.primary))
        .on_press(move |s: &mut Desktop| {
            if let Some(d) = s.rules.drafts.get_mut(&root) {
                d.selector.open = !d.selector.open
            }
        })
        .build(k)
        .h(32.)
        .px(0.)
        .hover(rune::Color::TRANSPARENT)
        .key("rule-advanced");
    let view = col().w_full().child(row().child(trigger));
    if !selector.open {
        return view;
    }
    let locked = draft.busy() || draft.recheck;
    let repo = draft.repo.clone();
    let toggle = Switch::new(selector.version.is_some())
        .control_size(ControlSize::Small)
        .flat()
        .label("Limit to one connected app’s action")
        .hide_label()
        .disabled(locked || selector.saved)
        .on_toggle(move |s: &mut Desktop| {
            let Some(d) = s.rules.drafts.get_mut(&repo) else {
                return;
            };
            if d.busy() || d.recheck || d.selector.saved {
                return;
            }
            d.selector = Selector {
                open: true,
                version: d.selector.version.is_none().then_some(1),
                ..Selector::default()
            };
            d.invalidate();
        })
        .build(k)
        .key("rule-limit-action");
    let mut fields = col().w_full().gap(12.).child(
        row().items_center().gap(8.).child(toggle).child(
            text("Limit to one connected app’s action")
                .font(k.ty.ui)
                .color(p.foreground),
        ),
    );
    if selector.version.is_some() {
        fields = fields.child(
            row()
                .w_full()
                .gap(12.)
                .child(
                    input(
                        draft,
                        k,
                        p,
                        "Connected app",
                        "rule-server",
                        |s| &mut s.server,
                        &selector.server,
                    )
                    .w(0.)
                    .grow(1.)
                    .min_w(0.),
                )
                .child(
                    input(
                        draft,
                        k,
                        p,
                        "Action",
                        "rule-operation",
                        |s| &mut s.operation,
                        &selector.operation,
                    )
                    .w(0.)
                    .grow(1.)
                    .min_w(0.),
                ),
        );
        if selector.transfer() {
            let amount = input(
                draft,
                k,
                p,
                "Ask me for payments over (£)",
                "rule-limit",
                |s| &mut s.amount,
                &selector.amount,
            );
            let hint = "Once active, the rule pauses payments over this amount, payments to someone new, and any payment Catalyst can’t check properly.";
            fields = fields
                .child(amount.w_full())
                .child(label(hint, 14., 400., p.muted).wrap());
        }
        if let Some(error) = selector.invalid(&draft::paths(&draft.paths.text), draft.mode) {
            fields = fields.child(text(error).font(k.ty.small.lh(18.)).color(p.muted).wrap());
        }
    }
    view.child(fields)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn saved(value: Value) -> Selector {
        Selector::from_rule(&json!({"trigger":{"selector":value}}))
    }

    #[test]
    fn exact_names_and_versions_are_checked_before_compile() {
        assert_eq!(Selector::default().payload(), None);
        let value = json!({"version":1,"server":"office.tools-1","operation":"create_note"});
        let mut selector = saved(value.clone());
        assert_eq!(selector.payload(), Some(value));
        assert_eq!(selector.invalid(&["docs/**"], 2), None);
        for name in ["", "a__b", "a b", "unicodeé", "*", &"a".repeat(129)] {
            selector.server.replace_text(name);
            assert_eq!(selector.invalid(&[], 1), Some(NAME_ERROR));
        }
        assert_eq!(
            saved(json!({"version":3,"server":"a","operation":"b"})).invalid(&[], 1),
            Some(UNSUPPORTED)
        );
        assert_eq!(
            saved(json!({"version":1,"server":"a","operation":"b","review_above_pence":1}))
                .invalid(&[], 1),
            Some(UNSUPPORTED)
        );
    }

    #[test]
    fn payments_keep_exact_pence_and_require_ask_without_a_file_filter() {
        let value = json!({"version":2,"server":"payments","operation":"transfer_funds","review_above_pence":5010});
        let mut selector = saved(value.clone());
        assert!(selector.transfer());
        assert_eq!(selector.payload(), Some(value));
        assert_eq!(selector.invalid(&[], 1), None);
        assert_eq!(selector.invalid(&["**"], 1), None);
        assert_eq!(selector.invalid(&["docs/**"], 1), Some(FILES_ERROR));
        assert_eq!(selector.invalid(&[], 2), Some(ASK_ERROR));
        for (typed, expected) in [
            (".01", 1),
            ("1.", 100),
            ("0.29", 29),
            ("90071992547409.91", 9007199254740991_u64),
        ] {
            selector.amount.replace_text(typed);
            assert_eq!(selector.payload().unwrap()["review_above_pence"], expected);
        }
        for typed in ["", ".", "-1.00", "0", "1.234", "2e2", "90071992547409.92"] {
            selector.amount.replace_text(typed);
            assert_eq!(selector.invalid(&[], 1), Some(AMOUNT_ERROR));
        }
    }
}
