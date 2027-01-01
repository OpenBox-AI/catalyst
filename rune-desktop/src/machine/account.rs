//! Adding or editing one Vault account. A secret lives only in this form. It
//! is sent once, on the command's input, and dropped with the form. It is never
//! an argument, and never kept or shown again.
use super::*;
use rune::{ScrollSpec, TextEdit};
use rune_kit::{Checkbox, Select, SelectAppearance, TextArea, TextInput};
use serde_json::{Map, json};
use std::collections::BTreeMap;

#[cfg(test)]
#[path = "account_tests.rs"]
mod account_tests;

const CHANGE: &str = "vault-account";
const SHOWN_SERVICES: usize = 6;
const KINDS: [(&str, &str, &str, &str); 4] = [
    (
        "apikey",
        "API key",
        "OpenAI, Anthropic or another online service",
        "key-round",
    ),
    (
        "github",
        "GitHub App",
        "Scoped to the repositories you pick",
        "git-branch",
    ),
    ("aws", "AWS", "Short-lived credentials for a role", "cloud"),
    ("password", "Login", "A username and password", "user"),
];

/// A secret field: its key, its label, and whether it may stay empty.
type Secret = (&'static str, &'static str, bool);
fn material(kind: &str) -> &'static [Secret] {
    match kind {
        "github" => &[("private_key", "Private key (PEM)", false)],
        "aws" => &[
            ("access_key_id", "Access key ID", false),
            ("secret_access_key", "Secret access key", false),
            ("session_token", "Session token", true),
        ],
        "password" => &[("password", "Password", false)],
        _ => &[("key", "API key", false)],
    }
}

pub(super) struct Form {
    /// The account being edited, if it is not a new one.
    editing: Option<String>,
    taken: Vec<String>,
    kind: &'static str,
    fields: BTreeMap<&'static str, TextEdit>,
    secrets: BTreeMap<&'static str, TextEdit>,
    raw_key: bool,
    read_only: bool,
    templates: Vec<Value>,
    template: String,
    services: bool,
    advanced: bool,
}

fn joined(v: &Value, by: &str) -> String {
    let words = v.as_array().map(Vec::as_slice).unwrap_or_default();
    let words: Vec<&str> = words.iter().filter_map(Value::as_str).collect();
    words.join(by)
}
fn split(words: &str) -> Vec<&str> {
    words
        .split(|c: char| c.is_whitespace() || c == ',')
        .filter(|w| !w.is_empty())
        .collect()
}

impl Form {
    fn new(account: Option<&Value>, taken: Vec<String>) -> Self {
        let none = Value::Null;
        let a = account.unwrap_or(&none);
        let known = |id: &str| KINDS.iter().find(|kind| kind.0 == id).map(|kind| kind.0);
        let kind = known(field(a, "kind")).unwrap_or("apikey");
        let scopes = joined(&a["scopes"], "\n");
        let max = a["max_minutes"].as_u64().filter(|n| *n > 0);
        let permissions = a["permissions"].as_object().map(|all| {
            let pairs: Vec<String> = all
                .iter()
                .map(|(name, level)| format!("{name}:{}", level.as_str().unwrap_or_default()))
                .collect();
            pairs.join(", ")
        });
        let mut fields: BTreeMap<&'static str, TextEdit> = [
            "name",
            "note",
            "api_url",
            "key_env",
            "base_env",
            "header",
            "prefix",
            "app_id",
            "installation_id",
            "region",
            "external_id",
            "username",
            "url",
        ]
        .into_iter()
        .map(|key| (key, TextEdit::new(field(a, key))))
        .collect();
        for (key, words) in [
            (
                "max_minutes",
                max.map(|n| n.to_string()).unwrap_or_default(),
            ),
            ("repos", joined(&a["repos"], ", ")),
            ("permissions", permissions.unwrap_or_default()),
            (
                "roles",
                if kind == "aws" {
                    scopes.clone()
                } else {
                    String::new()
                },
            ),
        ] {
            fields.insert(key, TextEdit::new(words));
        }
        let mut form = Self {
            editing: account.map(|a| field(a, "name").to_owned()),
            taken,
            kind,
            read_only: kind == "apikey"
                && !scopes.is_empty()
                && !scopes.split('\n').any(|scope| scope == "full"),
            raw_key: a["raw_key"] == true,
            fields,
            secrets: BTreeMap::new(),
            templates: Vec::new(),
            template: String::new(),
            services: false,
            advanced: false,
        };
        form.empty_secrets();
        form.advanced = form.editing.is_some()
            && (!form.words("note").is_empty()
                || !form.words("max_minutes").is_empty()
                || kind == "github" && !form.words("permissions").is_empty());
        form
    }
    fn empty_secrets(&mut self) {
        self.secrets = material(self.kind)
            .iter()
            .map(|(key, _, _)| (*key, TextEdit::default().secure()))
            .collect();
    }
    fn words(&self, key: &str) -> &str {
        self.fields.get(key).map_or("", |edit| edit.text.trim())
    }
    fn set(&mut self, key: &'static str, words: &str) {
        self.fields.insert(key, TextEdit::new(words));
    }
    fn choose_kind(&mut self, kind: &'static str) {
        if self.kind != kind {
            self.kind = kind;
            self.empty_secrets();
        }
    }
    /// Fills the form for a known service, or empties it for any other API.
    fn choose_service(&mut self, id: &str) {
        self.services = false;
        self.template = id.to_owned();
        let chosen = self.templates.iter().find(|t| t["id"] == id).cloned();
        let t = chosen.unwrap_or(Value::Null);
        for key in ["api_url", "key_env", "base_env", "header", "prefix"] {
            self.set(key, field(&t, key));
        }
        self.raw_key = t["raw_key"] == true;
        if !t.is_null() && self.words("name").is_empty() {
            self.set("name", id);
        }
    }
    fn name_taken(&self) -> bool {
        self.editing.is_none() && self.taken.iter().any(|name| name == self.words("name"))
    }
    fn ready(&self) -> bool {
        let name = self.words("name");
        let first = |b: u8| b.is_ascii_lowercase() || b.is_ascii_digit();
        let named = (1..=48).contains(&name.len())
            && name.bytes().next().is_some_and(first)
            && name.bytes().all(|b| first(b) || b"._-".contains(&b));
        let kind = match self.kind {
            "apikey" => self.words("api_url").starts_with("https://"),
            "github" => {
                !self.words("app_id").is_empty() && !self.words("installation_id").is_empty()
            }
            "aws" => !split(self.words("roles")).is_empty(),
            _ => true,
        };
        let secrets = material(self.kind)
            .iter()
            .all(|(key, _, optional)| *optional || !self.secrets[key].text.trim().is_empty());
        named && !self.name_taken() && kind && secrets
    }
    /// The account to save: only its own kind's fields, empty ones left out.
    fn account(&self) -> Value {
        let mut a = Map::new();
        a.insert("name".into(), self.words("name").into());
        a.insert("kind".into(), self.kind.into());
        let mut put = |keys: &[&'static str]| {
            for key in keys {
                if !self.words(key).is_empty() {
                    a.insert((*key).into(), self.words(key).into());
                }
            }
        };
        put(&["note"]);
        match self.kind {
            "apikey" => put(&["api_url", "key_env", "base_env", "header"]),
            "github" => put(&["app_id", "installation_id"]),
            "aws" => put(&["region", "external_id"]),
            _ => put(&["username", "url"]),
        }
        let max = self.words("max_minutes").parse::<u64>().unwrap_or(0);
        if max > 0 {
            a.insert("max_minutes".into(), max.into());
        }
        match self.kind {
            "apikey" => {
                // A prefix may end in a space, so it is sent as typed.
                let prefix = &self.fields["prefix"].text;
                if !prefix.is_empty() {
                    a.insert("prefix".into(), prefix.clone().into());
                }
                if self.raw_key {
                    a.insert("raw_key".into(), true.into());
                }
                let scopes = if self.read_only {
                    json!(["read"])
                } else {
                    json!(["full", "read"])
                };
                a.insert("scopes".into(), scopes);
            }
            "github" => {
                let repos = split(self.words("repos"));
                if !repos.is_empty() {
                    a.insert("repos".into(), json!(repos));
                }
                let permissions: Map<String, Value> = split(self.words("permissions"))
                    .into_iter()
                    .filter_map(|pair| pair.split_once(':'))
                    .map(|(name, level)| (name.trim().to_owned(), level.trim().into()))
                    .collect();
                if !permissions.is_empty() {
                    a.insert("permissions".into(), permissions.into());
                }
            }
            "aws" => {
                a.insert("scopes".into(), json!(split(self.words("roles"))));
            }
            _ => {
                a.insert("scopes".into(), json!(["use"]));
            }
        }
        a.into()
    }
}

/// Opens the form. `name` is an account to edit, or none for a new one.
pub(super) fn open(s: &mut Desktop, name: Option<&str>) {
    if !s.can_change() || s.guest || s.machine.form.is_some() || s.changes.busy(CHANGE) {
        return;
    }
    let Some(doc) = s.docs.get("vault").filter(|doc| doc["via_app"] == true) else {
        return;
    };
    let accounts = list(&doc["accounts"]);
    let own: Vec<&Value> = accounts.into_iter().filter(|a| !team_account(a)).collect();
    let account = match name {
        Some(name) => match own.iter().find(|a| a["name"] == name) {
            Some(account) => Some(*account),
            None => return,
        },
        None => None,
    };
    let taken = own.iter().map(|a| field(a, "name").to_owned()).collect();
    let form = Form::new(account, taken);
    s.machine.more = None;
    s.machine.form = Some(form);
    let templates = crate::data::request("templates", &["vault", "templates"]);
    s.look(vec![templates], |s, docs| {
        if let (Some(form), Some(Some(doc))) = (&mut s.machine.form, docs.into_iter().next()) {
            form.templates = list(&doc["templates"]).into_iter().cloned().collect();
        }
    });
}
fn close(s: &mut Desktop) {
    if !s.changes.busy(CHANGE) {
        s.machine.form = None
    }
}
fn save(s: &mut Desktop) {
    let Some(form) = s.machine.form.as_ref().filter(|form| form.ready()) else {
        return;
    };
    let secrets: Map<String, Value> = form
        .secrets
        .iter()
        .filter(|(_, edit)| !edit.text.trim().is_empty())
        .map(|(key, edit)| ((*key).to_owned(), edit.text.as_str().into()))
        .collect();
    let input = json!({"account": form.account(), "material": secrets});
    let args = ["vault", "account", "save"];
    s.change(CHANGE, &args, Some(input), |s, answer| match answer {
        Ok(doc) if doc["account"]["name"].is_string() => {
            s.machine.form = None;
            if s.nav.current() == Section::Vault {
                s.reload()
            }
        }
        Ok(_) => s
            .changes
            .distrust(CHANGE, "Couldn’t save the account. Try again."),
        Err(_) => {}
    });
}

struct Draw<'a> {
    p: Palette,
    k: &'a Kit,
    form: &'a Form,
    busy: bool,
}
impl Draw<'_> {
    fn hint(&self, words: &str) -> El {
        text(words.to_owned())
            .font(TextStyle::new(12., 400.).lh(18.))
            .color(self.p.muted)
            .wrap()
    }
    fn named(&self, title: &str, hint: &str, input: El) -> El {
        let mut out = col()
            .w_full()
            .gap(6.)
            .child(
                text(title.to_owned())
                    .font(TextStyle::new(14., 500.).lh(19.25))
                    .color(self.p.foreground),
            )
            .child(input);
        if !hint.is_empty() {
            out = out.child(
                text(hint.to_owned())
                    .font(self.k.ty.ui.lh(21.))
                    .color(self.p.muted)
                    .wrap(),
            )
        }
        out
    }
    fn input(&self, key: &'static str, title: &str, hint: &str, shown: &str, mono: bool) -> El {
        let style = if mono {
            self.k.ty.ui.mono()
        } else {
            self.k.ty.ui
        };
        let input = TextInput::new(&self.form.fields[key])
            .label(title)
            .text_style(style)
            .placeholder(shown)
            .width(None)
            .height(36.)
            .read_only(self.busy)
            .on_edit(move |s: &mut Desktop| edit(s, |form| form.fields.get_mut(key)))
            .build(&crate::theme::form_fields(self.k, self.p))
            .border(1., self.p.input)
            .w_full()
            .key(format!("account-{key}"));
        self.named(title, hint, input)
    }
    fn secret(&self, (key, title, optional): Secret) -> El {
        let hint = if self.form.editing.is_some() {
            "Enter the secret again to save changes. It replaces the saved one."
        } else {
            ""
        };
        let title = if optional {
            format!("{title} (optional)")
        } else {
            title.to_owned()
        };
        let value = &self.form.secrets[key];
        let fields = crate::theme::form_fields(self.k, self.p);
        let input = if key == "private_key" {
            TextArea::new(value)
                .secure()
                .label(&*title)
                .width(None)
                .rows(4)
                .read_only(self.busy)
                .on_edit(move |s: &mut Desktop| edit(s, |form| form.secrets.get_mut(key)))
                .build(&fields)
        } else {
            TextInput::new(value)
                .secure()
                .label(&*title)
                .width(None)
                .height(36.)
                .read_only(self.busy)
                .on_edit(move |s: &mut Desktop| edit(s, |form| form.secrets.get_mut(key)))
                .build(&fields)
        };
        let input = input
            .border(1., self.p.input)
            .w_full()
            .key(format!("account-secret-{key}"));
        self.named(&title, hint, input)
    }
    fn pair(&self, a: El, b: El) -> El {
        row()
            .w_full()
            .gap(16.)
            .items_start()
            .child(a.w(0.).grow(1.))
            .child(b.w(0.).grow(1.))
    }
    fn kinds(&self) -> El {
        let mut rows = col()
            .w_full()
            .gap(8.)
            .role("radiogroup")
            .label("Kind")
            .focus_group();
        for pair in KINDS.chunks(2) {
            let mut line = row().w_full().gap(8.);
            for &(id, name, about, icon) in pair {
                let on = self.form.kind == id;
                let ink = if on { self.p.primary } else { self.p.border };
                line = line.child(
                    row()
                        .key(format!("account-kind-{id}"))
                        .role("radio")
                        .label(name)
                        .checked(on)
                        .focusable(!self.busy)
                        .focus_selected(on)
                        .press_on_return()
                        .focus_ring(2., 0., self.p.ring)
                        .disabled(self.busy)
                        .w(0.)
                        .grow(1.)
                        .gap(12.)
                        .items_start()
                        .px(13.)
                        .py(11.)
                        .radius(10.)
                        .border(if on { 2. } else { 1. }, ink)
                        .fill(if on { self.p.tint_brand } else { self.p.card })
                        .on_press(move |s: &mut Desktop| {
                            if let Some(form) = &mut s.machine.form {
                                form.choose_kind(id)
                            }
                        })
                        .child(
                            crate::branding::lucide(
                                icon,
                                18.,
                                if on {
                                    self.p.primary
                                } else {
                                    self.p.secondary_text
                                },
                            )
                            .mt(2.),
                        )
                        .child(
                            col()
                                .grow(1.)
                                .shrink()
                                .min_w(0.)
                                .child(
                                    text(name)
                                        .font(TextStyle::new(14., 600.).lh(20.))
                                        .color(self.p.foreground),
                                )
                                .child(self.hint(about)),
                        ),
                );
            }
            rows = rows.child(line)
        }
        self.named("What kind of account?", "", rows)
    }
    fn services(&self, layers: &mut Vec<El>) -> El {
        let form = self.form;
        let all: Vec<(&str, &str)> = form
            .templates
            .iter()
            .map(|t| (field(t, "id"), field(t, "name")))
            .collect();
        let (shown, rest) = all.split_at(all.len().min(SHOWN_SERVICES));
        let mut head = row().w_full().items_center().gap(12.).child(
            text("Service")
                .font(TextStyle::new(14., 500.).lh(20.))
                .color(self.p.foreground)
                .grow(1.),
        );
        if !rest.is_empty() {
            let names: Vec<&str> = rest.iter().map(|(_, name)| *name).collect();
            let known: Vec<(String, String)> = rest
                .iter()
                .map(|(id, name)| ((*id).to_owned(), (*name).to_owned()))
                .collect();
            let words = format!("More services ({})", rest.len());
            let width = crate::theme::fit_select(&words, self.k);
            let select = Select::new("account-services", &names)
                .appearance(SelectAppearance::Field)
                .label("More services")
                .placeholder(words)
                .width(width)
                .current(None)
                .disabled(self.busy)
                .open(form.services)
                .on_toggle(|s: &mut Desktop| {
                    if let Some(form) = &mut s.machine.form {
                        form.services = !form.services
                    }
                })
                .on_close(|s: &mut Desktop| {
                    if let Some(form) = &mut s.machine.form {
                        form.services = false
                    }
                })
                .on_choose(move |s: &mut Desktop, name, _| {
                    if let Some(form) = &mut s.machine.form
                        && let Some((id, _)) = known.iter().find(|(_, known)| known == name)
                    {
                        form.choose_service(id)
                    }
                })
                .build(&crate::theme::form_fields(self.k, self.p), layers);
            head = head.child(crate::theme::form_select(select, self.k).pr(5.).w(width));
        }
        // A service picked from the menu joins the others, so it stays in sight.
        let picked = rest.iter().find(|(id, _)| *id == form.template);
        let mut pills = row()
            .w_full()
            .flex_wrap()
            .gap(8.)
            .role("radiogroup")
            .label("Service")
            .focus_group();
        for (id, name) in shown.iter().chain(picked).chain(&[("", "Other API…")]) {
            let on = form.template == *id;
            let target = (*id).to_owned();
            let weight = if on { 600. } else { 400. };
            pills = pills.child(
                row()
                    .key(format!("account-service-{id}"))
                    .role("radio")
                    .label(*name)
                    .checked(on)
                    .focusable(!self.busy)
                    .focus_selected(on)
                    .press_on_return()
                    .focus_ring(2., 0., self.p.ring)
                    .disabled(self.busy)
                    .h(32.)
                    .px(14.)
                    .items_center()
                    .radius(16.)
                    .border(1., if on { self.p.primary } else { self.p.border })
                    .fill(if on { self.p.tint_brand } else { self.p.card })
                    .on_press(move |s: &mut Desktop| {
                        if let Some(form) = &mut s.machine.form {
                            form.choose_service(&target)
                        }
                    })
                    .child(
                        text((*name).to_owned())
                            .font(TextStyle::new(14., weight).lh(20.))
                            .color(if on {
                                self.p.primary
                            } else {
                                self.p.secondary_text
                            }),
                    ),
            );
        }
        let note = form
            .templates
            .iter()
            .find(|t| t["id"] == form.template.as_str())
            .map(|t| field(t, "note"))
            .filter(|note| !note.is_empty());
        col()
            .w_full()
            .gap(8.)
            .child(head)
            .child(pills)
            .children(note.map(|note| self.hint(note)))
    }
}
/// The open form's field. It is only edited while the form is shown.
fn edit(s: &mut Desktop, pick: impl FnOnce(&mut Form) -> Option<&mut TextEdit>) -> &mut TextEdit {
    let form = s.machine.form.as_mut().expect("the form is open");
    pick(form).expect("a field of this form")
}

pub(super) fn drawer(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let form = s.machine.form.as_ref()?;
    let busy = s.changes.busy(CHANGE);
    let d = Draw { p, k, form, busy };
    let mut layers = Vec::new();
    let new = form.editing.is_none();
    let title = match &form.editing {
        Some(name) => format!("Edit {name}"),
        None => "Add an account".to_owned(),
    };
    let mut body = col()
        .key("account-body")
        .w_full()
        .grow(1.)
        .shrink()
        .min_h(0.)
        .px(24.)
        .py(16.)
        .gap(16.)
        .scroll(ScrollSpec {
            stick_bottom: false,
        });
    if new {
        body = body.child(d.kinds());
        if form.kind == "apikey" && !form.templates.is_empty() {
            body = body.child(d.services(&mut layers))
        }
        body = body.child(d.input(
            "name",
            "Name",
            "What agents ask for: lowercase letters, digits, dot, dash or underscore.",
            "openai",
            true,
        ));
        if form.name_taken() {
            body = body.child(
                d.hint("An account with this name already exists. Edit it instead.")
                    .role("alert"),
            )
        }
    }
    body = match form.kind {
        "apikey" if form.template.is_empty() || !new => body.child(d.input(
            "api_url",
            "API address",
            "Requests go here through Catalyst's local proxy, which adds the key.",
            "https://api.example.com/v1",
            true,
        )),
        "apikey" => body.child(d.hint(&format!(
            "Requests go to {} through Catalyst's local proxy, which adds the key.",
            form.words("api_url")
        ))),
        "github" => body
            .child(d.pair(
                d.input("app_id", "App ID", "", "", true),
                d.input("installation_id", "Installation ID", "", "", true),
            ))
            .child(d.input(
                "repos",
                "Repositories",
                "Comma-separated. Leave empty for every repository the app is installed on.",
                "owner/repo",
                true,
            )),
        "aws" => {
            let roles = TextArea::new(&form.fields["roles"])
                .label("Roles agents may assume")
                .width(None)
                .rows(3)
                .read_only(busy)
                .on_edit(|s: &mut Desktop| edit(s, |form| form.fields.get_mut("roles")))
                .build(&crate::theme::form_fields(k, p))
                .border(1., p.input)
                .w_full()
                .key("account-roles");
            body.child(d.named(
                "Roles agents may assume",
                "One AWS role ARN per line. Each approval gives short-lived access to one role.",
                roles,
            ))
            .child(d.pair(
                d.input("region", "Region", "", "us-east-1", true),
                d.input(
                    "external_id",
                    "External ID",
                    "Only if the role requires one.",
                    "",
                    true,
                ),
            ))
        }
        _ => body.child(d.pair(
            d.input("username", "Username", "", "", false),
            d.input("url", "Sign-in address", "", "", false),
        )),
    };
    for secret in material(form.kind) {
        body = body.child(d.secret(*secret))
    }
    if form.kind == "apikey" {
        let check = Checkbox::new(form.read_only)
            .icon(k.glyph.check)
            .label("Read only")
            .hide_label()
            .disabled(busy)
            .on_toggle(|s: &mut Desktop| {
                if let Some(form) = &mut s.machine.form {
                    form.read_only = !form.read_only
                }
            })
            .build(&crate::theme::checks(k, p))
            .w(16.)
            .key("account-read-only");
        body = body.child(
            row()
                .w_full()
                .items_center()
                .gap(12.)
                .px(15.)
                .py(13.)
                .radius(10.)
                .border(1., p.border)
                .child(check)
                .child(
                    col()
                        .child(
                            text("Read only")
                                .font(TextStyle::new(14., 500.).lh(20.))
                                .color(p.foreground),
                        )
                        .child(d.hint("Agents can read with it, never change anything.")),
                ),
        );
    }
    body = body.child(
        row().child(
            crate::shell::disclosure("Advanced", form.advanced, p, k, |s| {
                if let Some(form) = &mut s.machine.form {
                    form.advanced = !form.advanced
                }
            })
            .key("account-advanced"),
        ),
    );
    if form.advanced {
        match form.kind {
            "github" => {
                body = body.child(d.input(
                    "permissions",
                    "Most an agent may ask for",
                    "Such as contents:write, pull_requests:write. Leave empty for whatever the app has.",
                    "",
                    true,
                ))
            }
            "apikey" => {
                body = body.child(d.pair(
                    d.input(
                        "key_env",
                        "Key variable",
                        "Where the agent's tool looks for its key.",
                        "OPENBOX_VAULT_API_KEY",
                        true,
                    ),
                    d.input(
                        "base_env",
                        "Address variable",
                        "",
                        "OPENBOX_VAULT_API_BASE",
                        true,
                    ),
                ))
            }
            _ => {}
        }
        body = body
            .child(d.input(
                "note",
                "Note for agents",
                "Shown when an agent lists the accounts it may ask for.",
                "",
                false,
            ))
            .child(d.input(
                "max_minutes",
                "Longest access, in minutes",
                "Default 60. Up to 720 (12 hours).",
                "60",
                false,
            ));
    }
    if let Some(failure) = s.changes.error(CHANGE) {
        body = body.child(
            col()
                .w_full()
                .role("alert")
                .radius(12.)
                .px(17.)
                .py(13.)
                .gap(2.)
                .fill(p.error_surface)
                .child(crate::pages::alert_title("Couldn’t save the account", p).color(p.danger.fg))
                .child(
                    text(crate::changes::in_app_words(failure.text()))
                        .font(k.ty.ui.lh(20.))
                        .color(p.danger.fg)
                        .wrap_anywhere(),
                ),
        )
    }
    let line = || el().w_full().h(1.).fill(p.border);
    let panel = col()
        .key("account-panel")
        .role("dialog")
        .label(title.clone())
        .modal(true, close)
        .w_full()
        .max_w(560.)
        .h_full()
        .fill(p.card)
        .child(
            row()
                .w_full()
                .items_start()
                .gap(12.)
                .px(24.)
                .py(16.)
                .child(
                    col()
                        .grow(1.)
                        .shrink()
                        .min_w(0.)
                        .gap(4.)
                        .child(
                            text(title)
                                .font(TextStyle::new(18., 600.).mono().lh(28.))
                                .color(p.foreground)
                                .role("heading")
                                .wrap_anywhere(),
                        )
                        .child(
                            text("Agents ask for it by name. They never see the secret.")
                                .font(k.ty.ui)
                                .color(p.muted)
                                .wrap(),
                        ),
                )
                .child(
                    rune_kit::IconButton::new(crate::branding::lucide_icon("x"))
                        .variant(rune_kit::IconButtonVariant::Ghost)
                        .label("Close")
                        .disabled(busy)
                        .on_press(close)
                        .build(k)
                        .key("account-close"),
                ),
        )
        .child(line())
        .child(body)
        .child(line())
        .child(
            row()
                .w_full()
                .items_center()
                .gap(8.)
                .px(24.)
                .py(16.)
                .child(crate::branding::lucide("lock", 14., p.muted))
                .child(
                    d.hint("Saved in the Keychain on this Mac")
                        .grow(1.)
                        .shrink()
                        .min_w(0.),
                )
                .child(
                    crate::theme::dialog_button(k, "Cancel", |b| b.disabled(busy).on_press(close))
                        .key("account-cancel"),
                )
                .child(
                    Button::new(if new { "Add account…" } else { "Save…" })
                        .variant(ButtonVariant::Contrast)
                        .disabled(busy || !form.ready())
                        .on_press(save)
                        .build(k)
                        .h(36.)
                        .px(16.)
                        .key("account-save")
                        .press_on_return(),
                ),
        );
    let page = col()
        .absolute(0., 0.)
        .w_full()
        .h_full()
        .items_end()
        .fill(p.scrim)
        .child(panel);
    // The menus lie over the drawer, and both over the whole window.
    Some(
        el().absolute(0., 0.)
            .w_full()
            .h_full()
            .child(page)
            .children(layers),
    )
}
