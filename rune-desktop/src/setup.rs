//! Setup discovery is read-only. The signed installer and its rollback coordinator
//! must own the eventual transition from approval into activation.
pub(crate) mod accounts;
mod approval;
#[cfg(any(test, feature = "fixture-preview"))]
pub(crate) mod bundled;
pub(crate) mod bundled_row;
pub(crate) mod live;
mod progress;
#[cfg(any(test, feature = "fixture-preview"))]
mod simulation;
#[cfg(any(test, feature = "fixture-preview"))]
pub(crate) use simulation::poll;
#[cfg(test)]
pub(crate) mod journeys;

impl Desktop {
    fn is_preview_setup(&self) -> bool {
        #[cfg(any(test, feature = "fixture-preview"))]
        return self.in_setup
            && self.reader.is_none()
            && self.preview.as_ref().and_then(|p| p.wizard()).is_some();
        #[cfg(not(any(test, feature = "fixture-preview")))]
        false
    }
}
fn can_activate(s: &Desktop) -> bool {
    if live::active(s) {
        return live::can_activate(s);
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    return simulation::can_activate(s);
    #[cfg(not(any(test, feature = "fixture-preview")))]
    false
}
fn activate(s: &mut Desktop) {
    if live::active(s) {
        live::activate(s);
    } else {
        #[cfg(any(test, feature = "fixture-preview"))]
        simulation::activate(s)
    }
}

pub(super) fn dismiss(s: &mut Desktop) -> bool {
    if s.setup.why.take().is_some() {
        return true;
    }
    if std::mem::take(&mut s.setup.privacy) {
        true
    } else if s.setup.changes {
        s.setup.changes = false;
        true
    } else if s.setup.open {
        s.setup.open = false;
        true
    } else {
        false
    }
}
use crate::{
    Desktop,
    shell::{button, label},
    theme::Palette,
};
use rune::{El, ScrollSpec, col, el, row};
use rune_kit::{Button, ButtonVariant, Checkbox, ControlSize, Kit, Select, SelectAppearance, root};
use serde_json::Value;

const DEVICE: &str = if cfg!(windows) { "PC" } else { "Mac" };

#[derive(Default, PartialEq)]
enum Step {
    #[default]
    Agents,
    Approval,
    Declined,
    Rejected,
    #[cfg(any(test, feature = "fixture-preview"))]
    Signature,
    Running,
    Failed,
    Activated,
    /// An earlier setup has to be put back first.
    Recovery,
}

#[derive(Default)]
pub struct State {
    picked: Option<Vec<String>>,
    choice: Option<String>,
    open: bool,
    privacy: bool,
    changes: bool,
    help: bool,
    tried: bool,
    step: Step,
    admin_details: bool,
    admin_copied: bool,
    #[cfg(any(test, feature = "fixture-preview"))]
    run: Option<simulation::Run>,
    #[cfg(any(test, feature = "fixture-preview"))]
    agents: bundled::Agents,
    live: live::Run,
    code: Code,
    pub(crate) why: Option<String>,
    pub(crate) agent_details: Option<String>,
}

/// The code a sign-in may ask for, only until it is submitted.
struct Code {
    text: rune::TextEdit,
    sent: bool,
}
impl Default for Code {
    fn default() -> Self {
        Self {
            text: rune::TextEdit::default().secure(),
            sent: false,
        }
    }
}

fn name(id: &str) -> &str {
    match id {
        "claude-code" => "Claude Code",
        "codex" => "Codex",
        "muse" => "Muse Code",
        _ => id,
    }
}

pub(crate) fn model_name(id: &str) -> String {
    let mut words: Vec<String> = Vec::new();
    for part in id.split('-').filter(|p| !p.is_empty()) {
        if part.bytes().all(|c| c.is_ascii_digit()) {
            if part.len() == 8 {
                continue;
            }
            if let Some(last) = words.last_mut()
                && last.ends_with(|c: char| c.is_ascii_digit())
            {
                last.push('.');
                last.push_str(part);
                continue;
            }
        }
        let mut chars = part.chars();
        words.push(if part.eq_ignore_ascii_case("gpt") {
            "GPT".into()
        } else {
            format!("{}{}", chars.next().unwrap().to_uppercase(), chars.as_str())
        });
    }
    words.join(" ")
}

struct Model {
    id: String,
    label: String,
    provider: String,
}
#[derive(Default)]
struct Discovery<'a> {
    tools: &'a [Value],
    options: &'a [Value],
    selected: Vec<String>,
    pending: Vec<String>,
    models: Vec<Model>,
    choice: Option<usize>,
    blocked: Option<&'a str>,
    cloud: bool,
}
impl Discovery<'_> {
    fn model_gap(&self, tool: &Value) -> String {
        if tool["sign_in"] != "signed_in" {
            if pinned(tool) {
                return "finish the download and connect your account above.".into();
            }
            return format!(
                "sign in to {}, then choose Check again.",
                name(tool["provider"].as_str().unwrap_or_default())
            );
        }
        self.options
            .iter()
            .find(|o| o["provider"] == tool["provider"])
            .and_then(|o| o["reason"].as_str())
            .filter(|text| !text.is_empty())
            .unwrap_or("No models are available.")
            .to_owned()
    }
    fn current(&self) -> Option<&Model> {
        self.choice.and_then(|index| self.models.get(index))
    }
    fn ready(&self) -> bool {
        self.blocked.is_none()
            && self.pending.is_empty()
            && !self.selected.is_empty()
            && self.current().is_some()
    }
    fn ready_only(&self) -> Vec<String> {
        self.selected
            .iter()
            .filter(|id| !self.pending.contains(id))
            .cloned()
            .collect()
    }
}

fn pinned(tool: &Value) -> bool {
    matches!(
        tool["runtime_source"].as_str(),
        Some("bundled" | "external-verified")
    )
}
fn connected(tool: &Value) -> bool {
    tool["installed"] == true && tool["sign_in"] == "signed_in"
}

fn discovery(s: &Desktop) -> Option<Discovery<'_>> {
    let doc = s.docs.get("setup")?;
    let tools = doc["tools"].as_array()?;
    let options = doc["checker_options"]
        .as_array()
        .or_else(|| s.docs.get("options")?["checker_options"].as_array())?;
    let mut defaults = Vec::new();
    for tool in tools {
        let id = tool["provider"].as_str()?;
        if id.is_empty() {
            return None;
        }
        if tool["selected"] == true || connected(tool) {
            defaults.push(id.to_owned())
        }
    }
    let mut selected = s.setup.picked.clone().unwrap_or(defaults);
    selected.sort_by_key(|id| tools.iter().position(|t| t["provider"] == id.as_str()));
    let pending = selected
        .iter()
        .filter(|id| {
            !tools
                .iter()
                .any(|tool| tool["provider"] == id.as_str() && connected(tool))
        })
        .cloned()
        .collect();
    let mut models = Vec::new();
    let mut offered = options
        .iter()
        .filter(|o| {
            o["available"] == true && selected.iter().any(|id| o["provider"] == id.as_str())
        })
        .collect::<Vec<_>>();
    offered.sort_by_key(|o| o["provider"].as_str() != selected.first().map(String::as_str));
    for option in offered {
        let provider = option["provider"].as_str()?;
        for item in option["models"].as_array()? {
            let model = item["model"].as_str()?;
            if model.is_empty() {
                continue;
            }
            let suffix = if models.is_empty() {
                " (recommended)"
            } else {
                ""
            };
            models.push(Model {
                id: format!("{provider}:{model}"),
                label: format!("{} · {}{suffix}", model_name(model), name(provider)),
                provider: provider.into(),
            });
        }
    }
    let saved = &doc["default_model"];
    let choice = match &s.setup.choice {
        Some(id) => models.iter().position(|m| m.id == *id),
        None => models
            .iter()
            .position(|m| {
                saved["provider"] == m.provider
                    && saved["model"].as_str() == m.id.split_once(':').map(|(_, id)| id)
            })
            .or_else(|| (!models.is_empty()).then_some(0)),
    };
    let blocked = if doc["recovery_required"] == true {
        Some("A previous setup needs to finish restoring changes.")
    } else if let Some(reason) = doc.get("setup_blocked_reason") {
        Some(reason.as_str()?).filter(|r| !r.is_empty())
    } else {
        None
    };
    Some(Discovery {
        tools,
        options,
        selected,
        pending,
        models,
        choice,
        blocked,
        cloud: doc["mode"] == "cloud",
    })
}

fn advance(s: &mut Desktop) {
    if s.loading || s.error.is_some() {
        return;
    }
    let Some(d) = discovery(s) else { return };
    if !d.ready() {
        s.setup.tried = true;
        return;
    }
    if live::active(s) {
        return live::advance(s);
    }
    let bundled = d
        .tools
        .iter()
        .any(|t| d.current().is_some_and(|m| t["provider"] == m.provider) && pinned(t));
    #[cfg(any(test, feature = "fixture-preview"))]
    if bundled && bundled::active(s) && !d.cloud {
        return bundled::check(s);
    }
    if bundled || d.cloud {
        s.setup.tried = true;
        return;
    }
    s.setup.picked = Some(d.selected);
    s.setup.step = Step::Approval;
}

/// What is sent?, and where each part of it goes.
fn privacy(plan: &str, cloud: bool, sharing: bool, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    let mut rows = col()
        .w_full()
        .px(25.)
        .min_h(0.)
        .shrink()
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .role("region")
        .label("What is sent");
    for (key, title, about) in crate::disclosures::sent(plan, DEVICE, cloud, sharing) {
        rows = rows.child(el().h(1.).w_full().fill(p.border)).child(
            col()
                .key(key)
                .w_full()
                .py(12.)
                .child(progress::line(title, 14., 600., p.foreground))
                .child(progress::line(about, 14., 400., p.muted)),
        );
    }
    let close = |s: &mut Desktop| s.setup.privacy = false;
    let done = Button::new("Done")
        .variant(ButtonVariant::Contrast)
        .on_press(close)
        .build(k)
        .key("setup-sent-done")
        .autofocus()
        .press_on_return();
    layers.push(crate::shell::modal(
        "setup-sent",
        "What is sent?",
        640.,
        close,
        rows,
        row()
            .w_full()
            .px(25.)
            .pt(20.)
            .pb(25.)
            .justify_end()
            .child(done),
        p,
    ));
}

fn agent(tool: &Value, d: &Discovery, p: Palette, k: &Kit) -> El {
    let id = tool["provider"].as_str().unwrap_or_default().to_owned();
    let title = name(&id);
    let checked = d.selected.contains(&id);
    let (status, color) = if tool["installed"] != true {
        (format!("Not installed on this {DEVICE}"), p.muted)
    } else if connected(tool) {
        ("Signed in · Ready".into(), p.success.fg)
    } else if checked {
        (
            format!("Sign in to {title}, then come back here"),
            p.warning.fg,
        )
    } else if tool["sign_in"] == "signed_out" {
        ("Signed out".into(), p.warning.fg)
    } else {
        ("Can’t confirm sign-in".into(), p.warning.fg)
    };
    let version = tool["runtime_version"]
        .as_str()
        .filter(|_| tool["installed"] == true);
    let heading = bundled_row::heading(title, version, p, k);
    let key = format!("agent-{id}");
    let mark = crate::marks::mark(&id, k.dark);
    let mut checkbox = k.clone();
    checkbox.c.border_weak = p.input;
    checkbox.radius.sm = 4.;
    let check = Checkbox::new(checked)
        .icon(k.glyph.check)
        .label(format!("Use with {}", name(&id)))
        .hide_label()
        .on_toggle(move |s: &mut Desktop| {
            let Some(mut d) = discovery(s) else { return };
            if d.selected.contains(&id) {
                d.selected.retain(|item| item != &id)
            } else {
                d.selected.push(id.clone())
            }
            s.setup.picked = Some(d.selected);
            s.setup.open = false;
            s.setup.tried = false;
        })
        .build(&checkbox)
        .key(key);
    row()
        .w_full()
        .h(64.)
        .px(18.)
        .items_center()
        .gap(14.)
        .child(check.w(16.))
        .child(mark)
        .child(
            col().grow(1.).gap(2.).child(heading.h(20.)).child(
                row()
                    .items_center()
                    .gap(6.)
                    .child(el().size(6., 6.).radius(3.).fill(color))
                    .child(label(status, 12., 400., color).h(18.).wrap()),
            ),
        )
}

pub fn view(s: &Desktop, p: Palette, k: &Kit) -> El {
    let mut content = col().w_full().max_w(640.).gap(12.);
    let mut footer = row().w_full().max_w(640.).items_center().gap(12.).py(16.);
    // Putting an earlier setup back needs no agents, and has none to show yet.
    let found = if live::active(s) && s.setup.step == Step::Recovery {
        Some(discovery(s).unwrap_or_default())
    } else {
        discovery(s).filter(|_| !s.loading && s.error.is_none())
    };
    let Some(d) = found else {
        let mut pane = col().w_full().h_full().fill(p.background).center().gap(12.);
        if s.loading {
            return pane.child(label("Looking for your agents…", 14., 400., p.muted));
        }
        pane = pane
            .child(label(
                "Catalyst couldn’t check your agents.",
                14.,
                500.,
                p.foreground,
            ))
            .child(button(k, "Try again", Desktop::refresh));
        return pane.child(button(k, "Back", Desktop::exit_setup));
    };
    let stage = match s.setup.step {
        Step::Agents => 0,
        Step::Approval | Step::Declined | Step::Rejected => 1,
        Step::Activated => 3,
        _ => 2,
    };
    let mut progress = row()
        .gap(10.)
        .items_center()
        .role("list")
        .label("Setup progress");
    for (i, step) in ["Choose agents", "Allow checks", "Turn on"]
        .into_iter()
        .enumerate()
    {
        if i > 0 {
            progress = progress.child(
                el().w(56.)
                    .h(1.)
                    .fill(if i <= stage { p.primary } else { p.border })
                    .a11y_hidden(),
            );
        }
        let circle = el().size(24., 24.).center().radius(12.).a11y_hidden();
        let marker = if i < stage {
            circle
                .fill(p.primary)
                .child(rune::icon(k.glyph.check, 14.).color(p.primary_text))
        } else {
            let color = if i == stage { p.primary } else { p.muted };
            circle
                .border(
                    if i == stage { 2. } else { 1. },
                    if i == stage { color } else { p.input },
                )
                .child(
                    rune::text((i + 1).to_string())
                        .font(
                            rune::TextStyle::new(12., if i == stage { 600. } else { 400. })
                                .mono()
                                .lh(18.),
                        )
                        .color(color),
                )
        };
        progress = progress.child(
            row()
                .gap(8.)
                .items_center()
                .role("listitem")
                .child(marker)
                .child(label(
                    step,
                    14.,
                    if i == stage { 600. } else { 500. },
                    if i == stage {
                        p.foreground
                    } else if i < stage {
                        p.secondary_text
                    } else {
                        p.muted
                    },
                )),
        );
    }
    let header = row()
        .role("banner")
        .h(51.) // page adds the remaining point for the bottom border
        .w_full()
        .fill(p.background)
        .items_center()
        .px(24.)
        .child(el().grow(1.))
        .child(progress);
    let mut layers = Vec::new();
    let (title,lede): (String,String) = match s.setup.step {
        Step::Agents=>("Choose your agents".into(),"Compatible agents are preselected. You can change this later.".into()),
        Step::Approval=>("Allow background checks?".into(),if cfg!(windows){"Windows will ask you for administrator approval."}else{"macOS will ask you for administrator approval."}.into()),
        Step::Declined=>("Catalyst is still not activated".into(),format!("Turning it on needs your {DEVICE} password.")),
        Step::Rejected=>("Permission declined".into(),"Catalyst is still not activated. Ask an administrator to approve background checks when you’re ready.".into()),
        #[cfg(any(test, feature = "fixture-preview"))]
        Step::Signature=>("Setup couldn’t finish".into(),"Catalyst is still not activated.".into()),
        Step::Failed=>("Setup couldn’t finish".into(),"Catalyst is still not activated.".into()),
        Step::Activated=>("Catalyst is activated".into(),"It warns about risky actions and asks you when a decision is needed.".into()),
        Step::Recovery=>("Setup was interrupted".into(),"Catalyst will restore your last working settings.".into()),
        Step::Running if live::active(s)=>live::headline(s,&d),
        #[cfg(any(test, feature="fixture-preview"))]
        Step::Running=>{let (title,lede)=simulation::headline(s,&d);(title.into(),lede)}
        #[cfg(not(any(test, feature="fixture-preview")))]
        Step::Running=>Default::default()
    };
    content = content.gap(20.).child(
        col()
            .w_full()
            .gap(14.)
            .child(crate::branding::wordmark_at(76., p.foreground))
            .child(
                col()
                    .w_full()
                    .gap(6.)
                    .child(
                        rune::text(title)
                            .font(
                                rune::TextStyle::new(30., 600.)
                                    .mono()
                                    .lh(37.5)
                                    .tracking(-0.75),
                            )
                            .color(p.foreground)
                            .role("heading"),
                    )
                    .child(
                        rune::text(lede)
                            .font(rune::TextStyle::new(16., 400.).lh(24.))
                            .color(p.muted)
                            .wrap(),
                    ),
            ),
    );
    match s.setup.step {
        Step::Agents => {
            let invalid = s.setup.tried && !d.ready();
            let mut card = col()
                .key("setup-card")
                .padding(1.)
                .w_full()
                .radius(12.)
                .clip_rounded(12.)
                .fill(p.card)
                .border(1., if invalid { p.danger.fg } else { p.border });
            #[cfg(any(test, feature = "fixture-preview"))]
            let checking = live::checking(s) || bundled::checking(s);
            #[cfg(not(any(test, feature = "fixture-preview")))]
            let checking = live::checking(s);
            for tool in d.tools {
                let normal = || agent(tool, &d, p, k);
                let own_copy = live::active(s);
                #[cfg(any(test, feature = "fixture-preview"))]
                let own_copy = own_copy || bundled::active(s);
                let item = if own_copy && pinned(tool) {
                    bundled_row::row_view(tool, &d, s, p, k, &mut layers)
                } else {
                    normal()
                };
                card = card.child(item).child(el().h(1.).w_full().fill(p.border));
            }
            let labels = d
                .models
                .iter()
                .map(|m| m.label.as_str())
                .collect::<Vec<_>>();
            const NO_AGENT: &str = "Tick an agent to see its models";
            let shown = match d.current() {
                Some(m) => Some(m.label.as_str()),
                None if labels.is_empty() => Some(NO_AGENT),
                None => None,
            };
            // The box is as wide as what it says.
            let words = shown.unwrap_or("Choose a model");
            let width = crate::theme::fit_select(words, k);
            let picker = Select::new("setup-model", &labels)
                .label("Default model")
                .appearance(SelectAppearance::Field)
                .placeholder("Choose a model")
                .disabled(labels.is_empty() || checking)
                .invalid(invalid && d.current().is_none())
                .current(shown)
                .open(s.setup.open)
                .width(width)
                .menu_width(386.)
                .on_toggle(|s: &mut Desktop| s.setup.open = !s.setup.open)
                .on_close(|s: &mut Desktop| s.setup.open = false)
                .on_choose(|s: &mut Desktop, v, _| {
                    if let Some(d) = discovery(s)
                        && let Some(m) = d.models.iter().find(|m| m.label == v)
                    {
                        s.setup.choice = Some(m.id.clone());
                        s.setup.tried = false;
                    }
                    s.setup.open = false;
                })
                .build(&crate::theme::form_fields(k, p), &mut layers)
                .h(32.)
                .px(5.)
                .fill(if k.dark {
                    crate::theme::over_opaque(crate::theme::control_fill(k), p.sunken)
                } else {
                    p.sunken
                })
                .border(1., p.input);
            let plan = name(
                d.current()
                    .map(|m| m.provider.as_str())
                    .or_else(|| d.selected.first().map(String::as_str))
                    .unwrap_or("claude-code"),
            );
            let info = if d.cloud {
                "Your organization sees what your agents try to do and what Catalyst decided."
                    .into()
            } else {
                format!("Prompts, replies and commands are saved on this {DEVICE}, unencrypted.")
            };
            let mut models = col()
                .w_full()
                .fill(p.sunken)
                .px(18.)
                .py(12.)
                .gap(4.)
                .child(
                    row()
                        .w_full()
                        .items_center()
                        .child(label("AI check", 14., 600., p.foreground).grow(1.))
                        .child(picker),
                )
                .child(
                    // The link drops below a sentence that fills the line.
                    row()
                        .w_full()
                        .items_center()
                        .gaps(0., 4.)
                        .flex_wrap()
                        .child(
                            label(format!("Uses your {plan} plan. {info}"), 12., 400., p.muted)
                                .font(k.ty.small.lh(18.))
                                .shrink()
                                .wrap(),
                        )
                        .child(
                            row()
                                .role("button")
                                .label("What is sent?")
                                .key("setup-sent")
                                .h(18.)
                                .center()
                                .focusable(true)
                                .press_on_return()
                                .on_press(|s: &mut Desktop| s.setup.privacy = !s.setup.privacy)
                                .child(label("What is sent?", 12., 500., p.primary)),
                        ),
                );
            if s.setup.privacy {
                privacy(plan, d.cloud, live::sharing(s), p, k, &mut layers)
            }
            for tool in d.tools {
                let id = tool["provider"].as_str().unwrap_or_default();
                if !d.selected.iter().any(|chosen| chosen == id)
                    || d.models.iter().any(|m| m.provider == id)
                {
                    continue;
                }
                let mut gap = row()
                    .items_center()
                    .gap(4.)
                    .child(label(format!("{}:", name(id)), 12., 600., p.foreground))
                    .child(
                        label(d.model_gap(tool), 12., 400., p.muted)
                            .font(k.ty.small.lh(18.))
                            .grow(1.)
                            .min_w(0.)
                            .shrink()
                            .wrap(),
                    );
                if !pinned(tool) {
                    gap = gap.child(crate::theme::tinted_button(
                        k,
                        "Check again",
                        Some(p.muted),
                        |b| b.on_press(live::look_again),
                    ));
                }
                models = models.child(gap);
            }
            // The clip that rounds the last row would cut off a shadow of its own.
            content = content.child(
                col()
                    .w_full()
                    .radius(12.)
                    .shadow(1., 3., rune::Color::BLACK.alpha(0.09))
                    .child(card.child(models)),
            );
            #[cfg(any(test, feature = "fixture-preview"))]
            if s.setup.agents.rejected {
                content = content.child(
                    label(
                        "The model didn’t answer. Try again.",
                        14.,
                        400.,
                        p.danger.fg,
                    )
                    .role("alert"),
                );
            }
            if live::active(s) {
                content = content.children(live::check_note(s, p, k));
                if live::organization(s) {
                    content = content.child(live::organization_form(s, p, k))
                }
                content = content.children(crate::owner::removal::way_out(s, k));
            }
            let mut connection = None;
            if let Some(reason) = d.blocked {
                content = content
                    .child(label(reason, 14., 500., p.danger.fg).role("alert").wrap())
                    .child(button(k, "Check again", live::look_again));
            } else if !d.pending.is_empty() {
                let names = approval::names(&d.pending);
                let pronoun = if d.pending.len() == 1 { "it" } else { "them" };
                let mut hint = row()
                    .items_center()
                    .gaps(0., 8.)
                    .shrink()
                    .min_w(0.)
                    .flex_wrap()
                    .child(el().size(6., 6.).radius(3.).fill(p.warning.fg))
                    .child(
                        rune::text(format!("Finish connecting {names}, or deselect {pronoun}."))
                            .font(k.ty.ui)
                            .color(p.muted)
                            .wrap(),
                    );
                if !d.ready_only().is_empty() {
                    let title = "Continue with signed-in agents only";
                    hint = hint.child(
                        row()
                            .role("button")
                            .label(title)
                            .key("setup-ready-only")
                            .focusable(true)
                            .press_on_return()
                            .on_press(|s: &mut Desktop| {
                                if let Some(d) = discovery(s) {
                                    s.setup.picked = Some(d.ready_only());
                                    s.setup.open = false;
                                }
                            })
                            .child(
                                rune::text(title)
                                    .font(k.ty.ui_medium)
                                    .color(p.primary)
                                    .wrap(),
                            ),
                    );
                }
                connection = Some(hint);
            } else if !d.ready() {
                let hint = if invalid {
                    "Choose at least one agent and a model to turn on Catalyst."
                } else {
                    "Choose at least one agent and a model."
                };
                let ink = if invalid { p.danger.fg } else { p.muted };
                connection = Some(
                    row()
                        .gap(8.)
                        .items_center()
                        .child(el().size(6., 6.).radius(3.).fill(if invalid {
                            ink
                        } else {
                            p.warning.fg
                        }))
                        .child(label(hint, 14., 400., ink).wrap()),
                );
            } else if !live::organization_ready(s) {
                connection = Some(waiting_for("Enter your organization ID.", p));
            } else if live::looking(s) {
                connection = Some(waiting_for("Looking for your agents…", p));
            } else if s.setup.tried && !live::active(s) {
                content=content.child(label("Connecting an organization or verifying a bundled model requires the signed setup service. Nothing was changed.",14.,400.,p.warning.fg).wrap());
            }
            let back = Button::new("Back")
                .variant(ButtonVariant::Ghost)
                .on_press(Desktop::exit_setup)
                .build(k);
            let caption = if checking {
                "Checking the model…"
            } else {
                "Turn on Catalyst"
            };
            let blocked = checking
                || d.blocked.is_some()
                || !d.pending.is_empty()
                || !live::organization_ready(s);
            let next = Button::new(caption)
                .variant(ButtonVariant::Ghost)
                .label_with(move |font, _| {
                    let text = rune::text(caption).font(font).color(p.primary_text);
                    if checking {
                        row()
                            .items_center()
                            .gap(8.)
                            .child(crate::shell::spinner(16., p.primary_text))
                            .child(text)
                    } else {
                        text
                    }
                })
                .control_size(ControlSize::Large)
                .disabled(blocked)
                .on_press(advance)
                .build(k)
                .fill(p.primary)
                .key("setup-next");
            let next = if checking { next.px(16.) } else { next };
            let next = if checking {
                row()
                    .gap(8.)
                    .items_center()
                    .child(
                        crate::theme::secondary_button(k, "Cancel", |b| b.on_press(stop_check))
                            .h(40.)
                            .px(24.)
                            .key("setup-check-cancel"),
                    )
                    .child(next)
            } else {
                next
            };
            let back = if live::active(s) && s.scope == crate::startup::Route::Setup {
                // Nothing is behind the first page of a first setup.
                el()
            } else {
                back
            };
            footer = if s.is_preview_setup()
                || live::active(s) && s.scope == crate::startup::Route::Setup
            {
                let mut actions = footer.flex_wrap().gap(12.).justify_between();
                actions = actions.child(connection.unwrap_or_else(el));
                actions.child(row().grow(1.).justify_end().child(next))
            } else if let Some(hint) = connection {
                col()
                    .w_full()
                    .max_w(640.)
                    .py(16.)
                    .gap(12.)
                    .child(
                        row()
                            .w_full()
                            .gap(12.)
                            .items_center()
                            .child(back)
                            .child(hint),
                    )
                    .child(row().w_full().justify_end().child(next))
            } else {
                footer.child(back).child(el().grow(1.)).child(next)
            };
        }
        Step::Approval => {
            let answered = live::active(s) && live::answered(s);
            #[cfg(any(test, feature = "fixture-preview"))]
            let answered = answered || bundled::confirmed(s);
            if answered {
                content = content.child(bundled_row::ready(p, k))
            }
            (content, footer) = approval::approval(s, p, k, &d, content, footer);
            if s.setup.changes {
                approval::changes(&d, p, k, &mut layers)
            }
        }
        Step::Rejected | Step::Declined => {
            (content, footer) = approval::declined(s, p, k, &d, content, footer)
        }
        Step::Recovery => (content, footer) = live::recovery(s, p, k, content, footer),
        Step::Activated if live::active(s) => {
            (content, footer) = progress::activated(s, p, k, &d, content, footer)
        }
        Step::Running if live::active(s) => {
            (content, footer) = live::running(s, p, k, content, footer, &mut layers)
        }
        Step::Failed if live::active(s) => {
            (content, footer) = live::failed(s, p, k, content, footer)
        }
        #[cfg(any(test, feature = "fixture-preview"))]
        Step::Running | Step::Activated | Step::Signature | Step::Failed => {
            (content, footer) = simulation::view(s, p, k, &d, content, footer)
        }
        #[cfg(not(any(test, feature = "fixture-preview")))]
        _ => {}
    }
    root(page(header, content, footer, p), layers)
}

pub(crate) fn what_changes(agents: &str, p: Palette, k: &Kit) -> El {
    approval::what_changes(agents, p, k)
}

fn stop_check(s: &mut Desktop) {
    if live::active(s) {
        live::stop_check(s);
    } else {
        #[cfg(any(test, feature = "fixture-preview"))]
        bundled::cancel_check(s)
    }
}

fn waiting_for(hint: &str, p: Palette) -> El {
    row()
        .gap(8.)
        .items_center()
        .child(el().size(6., 6.).radius(3.).fill(p.warning.fg))
        .child(label(hint.to_owned(), 14., 400., p.muted).wrap())
}

pub(super) fn page(header: El, content: El, footer: El, p: Palette) -> El {
    let body = col()
        .w_full()
        .grow(1.)
        .shrink()
        .min_h(0.)
        .px(24.)
        .items_center()
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .py(24.)
        .child(el().grow(1.))
        .child(content)
        .child(el().grow(1.));
    col()
        .w_full()
        .h_full()
        .fill(p.card)
        .items_center()
        .child(header)
        .child(el().w_full().h(1.).fill(p.border))
        .child(body)
        .child(el().w_full().h(1.).fill(p.border))
        .child(footer.role("contentinfo"))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn model_gap_uses_discovery_reason_only_after_sign_in() {
        let mut s = Desktop::default();
        s.docs.insert("setup",serde_json::json!({"tools":[
            {"provider":"codex","installed":true,"sign_in":"signed_in"},
            {"provider":"muse","selected":true,"installed":true,"sign_in":"signed_out","runtime_source":"bundled"}
        ],"checker_options":[{"provider":"codex","available":false,"reason":"No models for this account."}]}));
        let d = discovery(&s).unwrap();
        assert_eq!(d.model_gap(&d.tools[0]), "No models for this account.");
        assert_eq!(
            d.model_gap(&d.tools[1]),
            "finish the download and connect your account above."
        );
        assert!(!d.ready());
        assert_eq!(d.ready_only(), ["codex"]);
    }

    #[test]
    fn declining_and_reconsidering_never_activates_a_service() {
        let mut s = Desktop::default();
        s.docs.insert("setup",serde_json::json!({"tools":[{"provider":"codex","installed":true,"sign_in":"signed_in"}],
            "checker_options":[{"provider":"codex","available":true,"models":[{"model":"gpt-5"}]}]}));
        advance(&mut s);
        assert!(s.setup.step == Step::Approval);
        let mut rt = rune::Runtime::new(
            s,
            |s, _| view(s, Palette::new(false), &crate::theme::kit(false)),
            (960., 680.),
            rune::Env::new(false, 1.),
        );
        rt.frame(0.);
        for key in [
            "setup-changes",
            "setup-changes-done",
            "setup-decline",
            "setup-decline-help",
            "setup-retry",
        ] {
            let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
            rt.pointer_down(x, y);
            rt.pointer_up(x, y);
            rt.frame(1. / 60.);
            rt.settle_all();
            rt.frame(0.);
        }
        assert!(rt.state.setup.step == Step::Approval);
        assert_eq!(rt.state.generation, 0);
    }
    #[test]
    fn model_names_match_setup_and_settings() {
        assert_eq!(
            model_name("claude-sonnet-5-5-20261224"),
            "Claude Sonnet 5.5"
        );
        assert_eq!(model_name("gpt-6-codex"), "GPT 6 Codex");
        assert_eq!(model_name("gpt-5.5-codex"), "GPT 5.5 Codex");
    }

    #[test]
    #[ignore = "requires browser platform exports from parity/export-fixtures.mjs"]
    fn browser_agent_choices_and_signed_out_recovery() {
        let dir = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
        for scenario in ["setup", "signed-out"] {
            let docs: Value = serde_json::from_slice(
                &std::fs::read(dir.join(format!("{scenario}.json"))).unwrap(),
            )
            .unwrap();
            let mut app = Desktop::default();
            app.docs.insert("setup", docs["setup"].clone());
            let initial = discovery(&app).unwrap();
            assert_eq!(initial.selected, ["claude-code", "codex"]);
            assert_eq!(
                initial.current().unwrap().label,
                "Claude Sonnet 5.5 · Claude Code (recommended)"
            );
            assert_eq!(initial.pending.is_empty(), scenario == "setup");
            let mut rt = rune::Runtime::new(
                app,
                |s, _| view(s, Palette::new(false), &crate::theme::kit(false)),
                (960., 680.),
                rune::Env::new(false, 1.),
            );
            rt.frame(0.);
            let top = rt.presented("setup-card").unwrap().0;
            assert_eq!(top[0], 160.);
            assert_eq!(top[2], 640.);
            assert_eq!(rt.presented("setup-next").unwrap().0[1], 624.);
            let expected = if scenario == "signed-out" {
                200.25
            } else {
                242.25
            };
            assert!((top[1] - expected).abs() < 0.5, "{scenario} card {top:?}");
            let click = |rt: &mut rune::Runtime<Desktop>, key: &str| {
                let (x, y) = rt
                    .find(key)
                    .unwrap_or_else(|| panic!("missing setup control {key}"));
                rt.pointer_down(x, y);
                rt.pointer_up(x, y);
                rt.frame(1. / 60.);
                rt.settle_all();
                rt.frame(0.);
            };
            if scenario == "signed-out" {
                click(&mut rt, "setup-next");
                assert!(rt.state.setup.step == Step::Agents);
                click(&mut rt, "setup-ready-only");
            } else {
                click(&mut rt, "agent-codex");
            }
            assert_eq!(discovery(&rt.state).unwrap().selected, ["claude-code"]);
            click(&mut rt, "setup-model-trigger");
            click(&mut rt, "option1");
            assert_eq!(
                rt.state.setup.choice.as_deref(),
                Some("claude-code:claude-opus-5-5")
            );
            click(&mut rt, "agent-muse");
            assert_eq!(discovery(&rt.state).unwrap().pending, ["muse"]);
            click(&mut rt, "agent-muse");
            click(&mut rt, "agent-claude-code");
            click(&mut rt, "setup-next");
            assert!(rt.state.setup.tried && rt.state.setup.step == Step::Agents);
            click(&mut rt, "agent-codex");
            assert!(discovery(&rt.state).unwrap().current().is_none());
        }
    }
}
