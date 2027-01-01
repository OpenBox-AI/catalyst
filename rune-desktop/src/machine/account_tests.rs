use super::*;
use crate::{runtime::Failure, startup::Route};

const TEMPLATES: &str =
    include_str!("../../../desktop/src/cli/__fixtures__/vault__templates.json.golden");
const SAVED: &str = include_str!("../../../desktop/src/cli/__fixtures__/vault__saved.json.golden");

fn page() -> Desktop {
    let mut s = Desktop::default();
    s.go(Section::Vault);
    s.scope = Route::Ready;
    s.loading = false;
    s.changes.script = Some(Default::default());
    s.docs.insert(
        "vault",
        json!({"schema_version":1,"via_app":true,"grants":[],"approvals":[],"accounts":[
            {"name":"openai","kind":"apikey","scopes":["read"],"api_url":"https://api.openai.com/v1",
             "prefix":"Key ","note":"Billing"},
            {"name":"team.shared","kind":"apikey","team":{"id":"t1"}}]}),
    );
    s
}
fn form(s: &mut Desktop) -> &mut Form {
    s.machine.form.as_mut().unwrap()
}
fn put_secret(s: &mut Desktop, key: &str, words: &str) {
    let edit = form(s).secrets.get_mut(key).unwrap();
    *edit = TextEdit::new(words).secure();
}
fn input(s: &Desktop) -> Value {
    let change = s.changes.script.as_ref().unwrap().sent.last().unwrap();
    assert_eq!(change.argv.join(" "), "vault account save --json");
    serde_json::from_str(change.input.as_deref().unwrap()).unwrap()
}
fn count(s: &Desktop) -> usize {
    s.changes.script.as_ref().unwrap().sent.len()
}

#[test]
fn a_known_service_fills_the_form_and_the_secret_goes_only_on_the_input() {
    let mut s = page();
    open(&mut s, None);
    s.seen(vec![Some(serde_json::from_str(TEMPLATES).unwrap())]);
    form(&mut s).choose_service("anthropic");
    assert_eq!(form(&mut s).words("name"), "anthropic");
    save(&mut s);
    assert_eq!(count(&s), 0, "the key is missing");
    put_secret(&mut s, "key", "synthetic-key");
    save(&mut s);
    save(&mut s);
    assert_eq!(count(&s), 1);
    let sent = input(&s);
    assert_eq!(sent["material"], json!({"key":"synthetic-key"}));
    assert_eq!(sent["account"]["header"], "x-api-key");
    assert_eq!(sent["account"]["scopes"], json!(["full", "read"]));
    close(&mut s);
    assert!(s.machine.form.is_some(), "it waits for the answer");
    s.answer(Ok(serde_json::from_str(SAVED).unwrap()));
    assert!(s.machine.form.is_none(), "the secret goes with the form");
}

#[test]
fn a_refused_account_stays_open_to_try_again() {
    let mut s = page();
    open(&mut s, None);
    form(&mut s).choose_kind("password");
    form(&mut s).set("name", "intranet");
    put_secret(&mut s, "password", "synthetic");
    save(&mut s);
    s.answer(Err(Failure::new("not_confirmed", "Nothing was changed")));
    assert!(s.machine.form.is_some());
    assert_eq!(
        s.changes.error(CHANGE).unwrap().text(),
        "Nothing was changed"
    );
    let sent = input(&s);
    assert_eq!(
        sent["account"],
        json!({"name":"intranet","kind":"password","scopes":["use"]})
    );
}

#[test]
fn editing_keeps_what_was_saved_and_asks_for_the_secret_again() {
    let mut s = page();
    open(&mut s, Some("team.shared"));
    assert!(s.machine.form.is_none(), "the organization owns that one");
    open(&mut s, Some("openai"));
    assert!(form(&mut s).read_only && form(&mut s).advanced);
    assert!(!form(&mut s).ready());
    put_secret(&mut s, "key", "synthetic-key");
    save(&mut s);
    assert_eq!(
        input(&s)["account"],
        json!({"name":"openai","kind":"apikey","note":"Billing","scopes":["read"],
            "api_url":"https://api.openai.com/v1","prefix":"Key "})
    );
}

#[test]
fn each_kind_sends_only_its_own_fields() {
    let mut s = page();
    open(&mut s, None);
    form(&mut s).set("name", "deploy");
    form(&mut s).set("api_url", "https://api.example.com");
    put_secret(&mut s, "key", "synthetic");
    form(&mut s).choose_kind("github");
    assert!(form(&mut s).secrets["private_key"].text.is_empty());
    form(&mut s).set("app_id", "1");
    form(&mut s).set("installation_id", "2");
    form(&mut s).set("repos", "a/b, c/d");
    form(&mut s).set("permissions", "contents:write");
    form(&mut s).set("max_minutes", "30");
    put_secret(&mut s, "private_key", "synthetic");
    save(&mut s);
    let sent = input(&s);
    assert_eq!(sent["material"], json!({"private_key":"synthetic"}));
    assert_eq!(
        sent["account"],
        json!({"name":"deploy","kind":"github","app_id":"1","installation_id":"2","max_minutes":30,
            "repos":["a/b","c/d"],"permissions":{"contents":"write"}})
    );
}

#[test]
fn a_name_must_be_free_and_plain() {
    let mut s = page();
    open(&mut s, None);
    form(&mut s).set("api_url", "https://api.example.com");
    put_secret(&mut s, "key", "synthetic");
    for (name, ready) in [
        ("new.one", true),
        ("openai", false),
        ("Has Spaces", false),
        ("-dash", false),
        ("", false),
    ] {
        form(&mut s).set("name", name);
        assert_eq!(form(&mut s).ready(), ready, "{name}");
    }
    form(&mut s).set("name", "new.one");
    form(&mut s).set("api_url", "http://api.example.com");
    assert!(!form(&mut s).ready(), "the key never goes over plain HTTP");
}
