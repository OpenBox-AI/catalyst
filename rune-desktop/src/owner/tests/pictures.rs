//! Draws one owner's page with sample data, to lay beside the desktop app's.
use super::*;

/// One agent's sharing settings, one of them kept by the organization.
fn sharing() -> Value {
    json!({"values":[{"key":"content_capture","value":false,"source":"default"},
        {"key":"telemetry","value":true,"source":"default"},
        {"key":"finops","value":true,"source":"managed","read_only":true,"reason":"your organization"}]})
}

/// The desktop app's own sample pages, with this app as their owner.
pub(super) fn pages() -> Window {
    pages_at((960., 680.), false)
}
pub(super) fn pages_at(size: (f32, f32), dark: bool) -> Window {
    let root = std::env::var_os("RUNE_SAMPLE_PAGES").unwrap();
    let mut sample = crate::fixtures::open(std::path::Path::new(&root)).unwrap();
    let mut w = Window::sized(size, dark, |s| {
        sample.owner = std::mem::take(&mut s.owner);
        sample.changes = std::mem::take(&mut s.changes);
        std::mem::swap(s, &mut sample);
        s.scope = Route::Ready;
        s.owner.startup = json!({"phase":"ready"});
        s.go(Section::Settings);
    });
    for _ in 0..4 {
        w.after(1.);
    }
    w.quiet();
    w
}

fn scene(all: &Value, name: &str) -> Window {
    // A question is drawn over the page that asks it.
    let scene = &all[match name {
        "Reasons" => "Administrator",
        "Removed" => "Uninstall",
        "Sent" => "Choose",
        name => name,
    }];
    let mut w = match scene["kind"].as_str().unwrap() {
        "setup" => {
            let mut w = choosing(scene["prerequisites"].clone());
            if let Some(state) = scene["setup"].as_object() {
                w.click("setup-next");
                w.click("setup-continue");
                let state = Value::Object(state.clone());
                let runs = ["running", "awaiting_browser", "rolling_back"];
                if runs.iter().any(|phase| state["phase"] == *phase) {
                    w.hear("openbox://setup", state);
                } else {
                    // It has ended, so nothing keeps the buttons waiting.
                    w.answer("finish_onboarding", Ok(state));
                    if w.asked().contains(&"setup_prerequisites".to_owned()) {
                        w.answer("setup_prerequisites", Ok(scene["prerequisites"].clone()));
                    }
                }
            }
            w
        }
        "startup" => Window::new(|s| {
            s.owner.startup = scene["startup"].clone();
            open(s);
            s.owner.busy.clear();
        }),
        "recovery" => {
            let mut w = Window::new(|s| {
                s.owner.startup = json!({"phase":"ready"});
                open(s)
            });
            w.answer("backup_status", Ok(json!({"recoveryRequired":true})));
            w
        }
        _ => pages(),
    };
    match name {
        "Accounts" => {
            let job = scene["downloads"][0].clone();
            w.hear("openbox://agent-download", job);
            w.click("agent-sign-in-codex");
            w.answer("prepare_cancellable_run", Ok(json!("one")));
            w.say("run_cancellable", scene["login"][0].clone());
        }
        "Approval" => w.click("setup-next"),
        "Offer" | "Fetching" | "Downloaded" => w.hear("openbox://update", scene["update"].clone()),
        "Export" => w.click("backup-export"),
        "Restore" => {
            w.click("backup-restore");
            w.click("transfer-next");
            w.answer("choose_backup", Ok(json!("selected")));
            w.type_in("transfer-secret", "sample words");
            w.click("transfer-next");
            w.answer("preview_backup", Ok(scene["preview"].clone()));
        }
        "Uninstall" | "Incomplete" => {
            w.rt.update(|s, _| removal::begin(s));
            w.settle();
            if name == "Incomplete" {
                w.click("removal-continue");
                for event in scene["removal"].as_array().unwrap() {
                    w.say("run_cli", event.clone());
                }
                let why = json!({"event":"error","code":"x","message":scene["why"]});
                w.ends("run_cli", why);
                w.answer("setup_status", Ok(json!({"phase":"idle"})));
            }
        }
        "Connection" => {
            w.rt.update(|s, _| connection::begin(s, "codex"));
            w.settle();
            w.click("connection-own");
            let begun = json!({"attempt":"a1","workspace":"/tmp/catalyst-check"});
            w.answer("launch_bundled_agent", Ok(begun));
        }
        "Organization" => {
            let shown = scene["status"].clone();
            w.rt.update(|s, _| {
                s.status = shown;
                organization::sign_in(s, "Acme", None)
            });
            w.answer("prepare_cancellable_run", Ok(json!("one")));
            w.ends("run_cancellable", json!({"event":"result","ok":true}));
            w.after(1.);
            while w.asked().contains(&"run_cli".to_owned()) {
                w.ends("run_cli", sharing());
            }
        }
        "Removed" => {
            w.rt.update(|s, _| s.owner.question = Some(explain::Question::Removed));
        }
        "Reasons" => {
            w.rt.update(|s, _| s.owner.question = Some(explain::Question::Administrator));
        }
        "Sent" => w.click("setup-sent"),
        _ => {}
    }
    w.after(1.);
    w
}

#[test]
#[ignore = "draws one sample page"]
fn picture() {
    let of = |name: &str| std::env::var(name).unwrap();
    let file = std::fs::read(of("RUNE_OWNER_SCENES")).unwrap();
    let all: Value = serde_json::from_slice(&file).unwrap();
    let mut state = scene(&all, &of("RUNE_CASE")).rt.state;
    // The scene spent its request for focus. This window makes its own.
    state.owner.focused = None;
    let args = [
        "--theme",
        &of("RUNE_THEME"),
        "--snap",
        &of("RUNE_PNG"),
        "--scale",
        "1",
        "--size",
        "960x680",
        "--settle",
    ]
    .map(str::to_owned);
    let mut spec = rune::AppSpec {
        poll: Some(crate::poll),
        ..rune::AppSpec::new("Catalyst", (960., 680.), Desktop::default, view)
    };
    crate::theme::configure_fonts(&mut spec);
    rune::App::new(spec)
        .font_smoothing(crate::font_smoothing())
        .args(args)
        .init(move || state)
        .try_run()
        .unwrap();
}
