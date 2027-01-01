use super::{Value, field, num, timestamp};

pub(super) fn relative(v: &Value, now: i64) -> String {
    let Some(at) = timestamp(v) else {
        return "unknown".into();
    };
    let m = (at - now + 30_000).div_euclid(60_000);
    let n = m.abs();
    if n == 0 {
        return "just now".into();
    }
    let hours = (n + 30) / 60;
    let span = if n < 120 {
        format!("{n} min")
    } else if hours < 48 {
        format!("{hours} h")
    } else {
        format!("{} days", (hours + 12) / 24)
    };
    if m > 0 {
        format!("in {span}")
    } else {
        format!("{span} ago")
    }
}

pub(super) fn remaining(v: &Value, now: i64) -> String {
    let Some(at) = timestamp(v) else {
        return "Unknown".into();
    };
    let n = ((at - now + 59_999) / 60_000).max(0);
    match (n / 60, n % 60) {
        (0, m) => format!("{m} min left"),
        (h, 0) => format!("{h} h left"),
        (h, m) => format!("{h} h {m} min left"),
    }
}

pub(super) fn compatible(d: &Value) -> bool {
    d["inventory_version"] == 1
        && timestamp(&d["scanned_at"]).is_some()
        && d["incomplete"].is_boolean()
}
pub(super) fn trash_actions(d: &Value, item: &Value) -> Vec<&'static str> {
    if d["supported"] != true || !compatible(d) {
        return vec![];
    }
    let mut labels = vec!["Restore…"];
    if d["incomplete"] == false && item["restore_only"] != true {
        labels.push("Remove permanently…");
    }
    labels
}

pub(super) fn via(v: &Value) -> &str {
    match field(v, "via") {
        "scratch" => "This chat’s temporary folder",
        "shell" => "Made by a command",
        "write" => "Written by the agent",
        "mktemp" => "Temporary file",
        other => other,
    }
}

fn names(v: &Value) -> Vec<&str> {
    v.as_array()
        .into_iter()
        .flatten()
        .filter_map(Value::as_str)
        .collect()
}

// URL user-info, query and fragment may include credentials and are never
// part of the public Vault account description.
fn public_url(url: &str) -> &str {
    let base = url.split(['?', '#']).next().unwrap_or_default();
    let Some((scheme, rest)) = base.split_once("://") else {
        return "";
    };
    if !matches!(scheme, "https" | "http")
        || rest.contains(['@', '\\'])
        || rest.chars().any(char::is_control)
    {
        return "";
    }
    base
}

pub(super) fn summary(a: &Value) -> String {
    let scopes = names(&a["scopes"]);
    match field(a, "kind") {
        "github" => {
            let perms = a["permissions"]
                .as_object()
                .into_iter()
                .flat_map(|map| map.iter())
                .filter_map(|(p, l)| Some(format!("{p}:{}", l.as_str()?)))
                .collect::<Vec<_>>()
                .join(", ");
            let repos = names(&a["repos"]).join(", ");
            format!(
                "{} · {}",
                if perms.is_empty() {
                    "any permission the app has"
                } else {
                    &perms
                },
                if repos.is_empty() {
                    "all repositories"
                } else {
                    &repos
                }
            )
        }
        "apikey" => {
            let url = public_url(field(a, "api_url"));
            if scopes.contains(&"read") && !scopes.contains(&"full") {
                format!("{url} · read only")
            } else {
                url.into()
            }
        }
        "aws" => scopes
            .into_iter()
            .filter_map(|arn| arn.rsplit('/').next())
            .collect::<Vec<_>>()
            .join(", "),
        "password" => [field(a, "username"), public_url(field(a, "url"))]
            .into_iter()
            .filter(|s| !s.is_empty())
            .collect::<Vec<_>>()
            .join(" · "),
        _ => String::new(),
    }
}
pub(super) fn permission(ask: &Value, account: &Value) -> String {
    let scope = field(ask, "scope");
    match field(ask, "kind") {
        "github" => {
            let repos = names(&ask["repos"]).join(", ");
            format!(
                "{scope} on {}",
                if repos.is_empty() {
                    "every repository the app can reach"
                } else {
                    &repos
                }
            )
        }
        "apikey" => {
            let url = public_url(field(account, "api_url"));
            format!(
                "{} of {}",
                if scope == "read" {
                    "Read-only use"
                } else {
                    "Full use"
                },
                if url.is_empty() { "the API" } else { url }
            )
        }
        "aws" => format!("Whatever the role {scope} allows"),
        "password" => "Sign-in with the saved login".into(),
        _ => "Unknown".into(),
    }
}
pub(super) fn expiry(ask: &Value) -> String {
    let Some(n) = ask["minutes"].as_u64() else {
        return "Unknown".into();
    };
    let mut text = match field(ask, "kind") {
        "github" => format!(
            "Catalyst asks GitHub to cancel the key after {n} min. If GitHub doesn’t, it stops working within an hour."
        ),
        "aws" => format!("AWS ends the session {n} min after you allow it."),
        "password" => format!(
            "Catalyst stops handing out the login after {n} min, but the password keeps working until you change it."
        ),
        "apikey" => format!("Proxy access ends {n} min after you allow it."),
        _ => "Unknown".into(),
    };
    let requested = num(ask, "requested_minutes");
    if requested > 0 && requested != n {
        let limit = if requested < n {
            "gives at least"
        } else {
            "allows at most"
        };
        text += &format!(" The agent asked for {requested} min. This account {limit} {n}.");
    }
    text
}
pub(super) fn delivery(ask: &Value) -> String {
    let mut detail = match field(ask, "kind") {
        "apikey" => "Catalyst passes the key on for the agent, so the agent never sees it.",
        "github" => "A temporary GitHub key, given to the command only.",
        "aws" => "Temporary AWS access, given to the command only.",
        "password" => "The username and password, given to the command only.",
        _ => "Unknown",
    }
    .to_owned();
    if ask["reveal"] == true {
        detail += " The agent also asked to see it, so it may end up in the agent’s chat history.";
    }
    detail
}
