//! Where an agent's own copy and account stand. On a computer this app looks
//! after that comes from the host, and in the preview from a recording.
use super::*;

#[derive(Clone, Default, Debug, PartialEq)]
pub(crate) enum Phase {
    #[default]
    Idle,
    Downloading(u8),
    /// A stopped download that has not ended yet, and how far it had come.
    Stopping(u8),
    SigningIn,
    DownloadFailed(String),
    SignInFailed(String),
    SignInCancelled,
}

pub(crate) fn login_key(id: &str) -> String {
    format!("login-{id}")
}

pub(crate) fn phase(s: &Desktop, id: &str) -> Phase {
    if !s.owner.connected() {
        #[cfg(any(test, feature = "fixture-preview"))]
        return bundled::phase(s, id);
        #[cfg(not(any(test, feature = "fixture-preview")))]
        return Phase::Idle;
    }
    if let Some(job) = s.owner.downloads.get(id) {
        let number = |name: &str| job[name].as_f64().unwrap_or_default();
        let done = (number("received") * 100. / number("total").max(1.)).min(100.) as u8;
        match job["phase"].as_str() {
            Some("downloading") => return Phase::Downloading(done),
            Some("cancelling") => return Phase::Stopping(done),
            Some("failed") => {
                let why = job["error"].as_str().unwrap_or("Try again.");
                return Phase::DownloadFailed(why.into());
            }
            _ => {}
        }
    }
    if s.owner.busy(&format!("download-{id}")) {
        return Phase::Downloading(0);
    }
    if let Some(why) = s.owner.error(&format!("download-{id}")) {
        return Phase::DownloadFailed(why.into());
    }
    let key = login_key(id);
    match s.owner.run(&key) {
        Some(run) if run.busy => Phase::SigningIn,
        Some(run) if run.stopped() => Phase::SignInCancelled,
        Some(run) => run.error.clone().map_or(Phase::Idle, Phase::SignInFailed),
        None => Phase::Idle,
    }
}

/// The page a sign-in waits on, and the code to compare there.
pub(crate) fn prompt(s: &Desktop, id: &str) -> Option<(String, Option<String>)> {
    if !s.owner.connected() {
        #[cfg(any(test, feature = "fixture-preview"))]
        return Some(bundled::prompt(id));
        #[cfg(not(any(test, feature = "fixture-preview")))]
        return None;
    }
    let events = &s.owner.run(&login_key(id))?.events;
    let step = events
        .iter()
        .rfind(|e| e["event"] == "device_code" || e["event"] == "open_url")?;
    let device = step["event"] == "device_code";
    let url = &step[if device { "verification_uri" } else { "url" }];
    let code = device.then(|| step["user_code"].as_str().unwrap_or_default().to_owned());
    Some((url.as_str().unwrap_or_default().to_owned(), code))
}

/// Claude may show a code to bring back here, on a page of its own.
pub(crate) fn wants_code(s: &Desktop, id: &str) -> Option<String> {
    if id != "claude-code" || !s.owner.connected() {
        return None;
    }
    let run = s.owner.run(&login_key(id)).filter(|run| run.busy)?;
    let asked = run.events.iter().rfind(|e| e["event"] == "paste_code")?;
    Some(asked["url"].as_str().unwrap_or_default().to_owned())
}

pub(crate) fn download(s: &mut Desktop, id: &str) {
    s.owner.downloads.remove(id);
    let provider = id.to_owned();
    s.own(
        format!("download-{id}"),
        "start_runtime_download",
        serde_json::json!({"provider":id}),
        move |s, reply| {
            // An event that came first already said more.
            if let Ok(job) = reply {
                s.owner.downloads.entry(provider).or_insert(job.clone());
            }
        },
    );
}

pub(crate) fn cancel(s: &mut Desktop, id: &str) {
    if !s.owner.connected() {
        #[cfg(any(test, feature = "fixture-preview"))]
        bundled::cancel(s, id);
        return;
    }
    match phase(s, id) {
        Phase::Downloading(_) => s.own(
            format!("download-stop-{id}"),
            "cancel_runtime_download",
            serde_json::json!({"provider":id}),
            |_, _| {},
        ),
        Phase::SigningIn => {
            s.setup.code = Default::default();
            s.stop_run(&login_key(id))
        }
        _ => {}
    }
}

pub(crate) fn sign_in(s: &mut Desktop, id: &str) {
    if !s.owner.connected() {
        #[cfg(any(test, feature = "fixture-preview"))]
        bundled::sign_in(s, id);
        return;
    }
    s.setup.agent_details = None;
    s.setup.code = Default::default();
    let own_copy = !s.in_setup
        || s.docs.get("setup").is_some_and(|doc| {
            let tools = doc["tools"].as_array().into_iter().flatten();
            tools.into_iter().any(|t| t["provider"] == id && pinned(t))
        });
    let mut args = vec!["lms", "login", "--provider", id];
    if own_copy {
        args.push("--require-bundled")
    }
    let provider = id.to_owned();
    s.own_cli(&login_key(id), &args, None, move |s, answer| {
        s.setup.code = Default::default();
        if answer.is_err() {
            return;
        }
        if s.in_setup {
            if s.setup.picked.as_ref().is_some_and(Vec::is_empty) {
                s.setup.picked = Some(vec![provider])
            }
            live::look_again(s)
        } else if s.can_change() {
            s.reload()
        }
    });
}

pub(super) fn toggle(s: &mut Desktop, id: &str) {
    if !s.owner.connected() {
        #[cfg(any(test, feature = "fixture-preview"))]
        bundled::toggle(s, id);
        return;
    }
    let Some(mut d) = discovery(s) else { return };
    let missing = d
        .tools
        .iter()
        .any(|t| t["provider"] == id && t["installed"] != true);
    let checked = !d.selected.iter().any(|v| v == id);
    if checked {
        d.selected.push(id.to_owned())
    } else {
        d.selected.retain(|v| v != id)
    }
    s.setup.picked = Some(d.selected);
    s.setup.open = false;
    s.setup.tried = false;
    live::forget_check(s);
    let working = matches!(phase(s, id), Phase::Downloading(_) | Phase::Stopping(_));
    if checked && missing && !working {
        download(s, id)
    }
}
