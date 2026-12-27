//! "Send Feedback": the developer's message and up to five images (picked,
//! pasted, dropped or a capture of the app window), sent when they press Send to
//! `plugins.feedback.endpoint` in `tauri.conf.json` (`OPENBOX_FEEDBACK_URL`
//! overrides it in a debug build, for a local test server). The endpoint is a Google Apps Script
//! web app (`feedback/apps-script.gs`) that adds a row to a sheet and keeps
//! the images in Drive. With no endpoint the menu item is not shown.

use std::time::Duration;

use serde::{Deserialize, Serialize};
use tauri::AppHandle;

const MAX_MESSAGE_CHARS: usize = 5000;
const MAX_EMAIL_CHARS: usize = 200;
const MAX_IMAGES: usize = 5;
/// Base64 bytes of one image, about 3 MB of image.
const MAX_IMAGE: usize = 4 * 1024 * 1024;
/// Base64 bytes of all images together.
const MAX_IMAGES_TOTAL: usize = 12 * 1024 * 1024;

/// What the feedback window sends.
#[derive(Debug, Deserialize)]
pub struct Feedback {
    message: String,
    email: Option<String>,
    /// `data:image/jpeg;base64,…` or `data:image/png;base64,…` URLs.
    images: Option<Vec<String>>,
    /// `openbox status`'s mode, for context.
    mode: Option<String>,
    /// What kind of feedback it is: `broke`, `confusing`, `idea` or `other`.
    kind: Option<String>,
    /// Whether the OpenBox and macOS versions go with it; on unless turned off.
    include_versions: Option<bool>,
}

/// The kinds the form offers; anything else is sent as none.
const KINDS: [&str; 4] = ["broke", "confusing", "idea", "other"];

#[derive(Debug, PartialEq, Serialize)]
pub struct Image {
    mime: String,
    data: String,
}

/// The one JSON document the endpoint receives.
#[derive(Debug, PartialEq, Serialize)]
pub struct Payload {
    schema_version: u8,
    message: String,
    email: Option<String>,
    app_version: String,
    os_version: String,
    mode: Option<String>,
    kind: Option<String>,
    images: Vec<Image>,
}

/// Checks what the window sent and adds the app's own context.
pub fn payload(f: Feedback, app_version: &str, os_version: &str) -> Result<Payload, String> {
    let message = f.message.trim().to_owned();
    if message.is_empty() {
        return Err("Write a message first.".into());
    }
    if message.chars().count() > MAX_MESSAGE_CHARS {
        return Err(format!(
            "Keep the message under {MAX_MESSAGE_CHARS} characters."
        ));
    }
    let email = f
        .email
        .map(|e| e.trim().to_owned())
        .filter(|e| !e.is_empty());
    if let Some(e) = &email {
        let (user, domain) = e.split_once('@').unwrap_or_default();
        if e.chars().count() > MAX_EMAIL_CHARS
            || user.is_empty()
            || !domain.contains('.')
            || e.contains(char::is_whitespace)
        {
            return Err("That email address doesn't look right.".into());
        }
    }
    let urls = f.images.unwrap_or_default();
    if urls.len() > MAX_IMAGES {
        return Err(format!("Attach at most {MAX_IMAGES} images."));
    }
    let images = urls
        .iter()
        .map(|url| image(url))
        .collect::<Result<Vec<_>, _>>()?;
    if images.iter().map(|i| i.data.len()).sum::<usize>() > MAX_IMAGES_TOTAL {
        return Err("The images are too large to send together. Remove one and try again.".into());
    }
    let mode = f.mode.filter(|m| {
        !m.is_empty() && m.len() <= 20 && m.bytes().all(|b| b.is_ascii_lowercase() || b == b'_')
    });
    let kind = f.kind.filter(|k| KINDS.contains(&k.as_str()));
    // Without the versions, the sheet's columns stay and are left empty.
    let versions = f.include_versions.unwrap_or(true);
    Ok(Payload {
        schema_version: 1,
        message,
        email,
        app_version: if versions { app_version.to_owned() } else { String::new() },
        os_version: if versions { os_version.to_owned() } else { String::new() },
        mode,
        kind,
        images,
    })
}

fn image(url: &str) -> Result<Image, String> {
    let bad = || "One of the images could not be attached.".to_string();
    let (mime, data) = ["image/jpeg", "image/png"]
        .iter()
        .find_map(|m| {
            url.strip_prefix(&format!("data:{m};base64,"))
                .map(|d| (*m, d))
        })
        .ok_or_else(bad)?;
    if data.is_empty()
        || !data
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'+' | b'/' | b'='))
    {
        return Err(bad());
    }
    if data.len() > MAX_IMAGE {
        return Err("One of the images is too large to send.".into());
    }
    Ok(Image {
        mime: mime.into(),
        data: data.into(),
    })
}

/// The macOS version, such as `15.4.1`; empty elsewhere.
#[cfg(not(target_os = "macos"))]
fn os_version() -> String {
    String::new()
}

/// The macOS version, such as `15.4.1`; empty elsewhere.
#[cfg(target_os = "macos")]
fn os_version() -> String {
    std::process::Command::new("/usr/bin/sw_vers")
        .arg("-productVersion")
        .output()
        .ok()
        .and_then(|o| String::from_utf8(o.stdout).ok())
        .map(|v| v.trim().to_owned())
        .unwrap_or_default()
}

fn endpoint(app: &AppHandle) -> Option<tauri::Url> {
    crate::net::configured(app, "feedback", "OPENBOX_FEEDBACK_URL")
}

#[tauri::command]
pub fn feedback_enabled(app: AppHandle) -> bool {
    endpoint(&app).is_some()
}

/// The endpoint's answer: `{"ok":true}`, or `{"ok":false,"error":"…"}`.
#[derive(Deserialize)]
struct Reply {
    ok: bool,
    error: Option<String>,
}

#[tauri::command]
pub async fn feedback_send(app: AppHandle, feedback: Feedback) -> Result<(), String> {
    let url = endpoint(&app).ok_or("Feedback is not set up in this version of Catalyst.")?;
    let body = payload(
        feedback,
        &app.package_info().version.to_string(),
        &os_version(),
    )?;
    let offline =
        "Catalyst couldn't send your feedback. Check your internet connection and try again.";
    let client = crate::net::client(Duration::from_secs(60)).map_err(|_| offline)?;
    // An Apps Script web app answers through a redirect, which the client follows.
    let response = client.post(url).json(&body).send().await.map_err(|e| {
        eprintln!("openbox-desktop: feedback not sent: {e}");
        offline
    })?;
    let status = response.status();
    let reply: Option<Reply> = response.json().await.ok();
    match reply {
        Some(Reply { ok: true, .. }) if status.is_success() => Ok(()),
        Some(Reply { error: Some(e), .. }) => Err(format!("Your feedback was not saved: {e}")),
        _ => Err(format!("Your feedback was not saved (the feedback service answered {status}). Try again later.")),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn feedback(message: &str, email: Option<&str>, images: &[&str]) -> Feedback {
        Feedback {
            message: message.into(),
            email: email.map(Into::into),
            images: Some(images.iter().map(|s| s.to_string()).collect()),
            mode: Some("standalone".into()),
            kind: None,
            include_versions: None,
        }
    }

    #[test]
    fn sends_a_known_kind_and_drops_an_unknown_one() {
        let mut f = feedback("It broke", None, &[]);
        f.kind = Some("broke".into());
        assert_eq!(payload(f, "1.0.0", "15.4").unwrap().kind.as_deref(), Some("broke"));
        let mut f = feedback("It broke", None, &[]);
        f.kind = Some("<script>".into());
        assert_eq!(payload(f, "1.0.0", "15.4").unwrap().kind, None);
    }

    #[test]
    fn leaves_the_versions_out_when_asked() {
        let mut f = feedback("Hello", None, &[]);
        f.include_versions = Some(false);
        let p = payload(f, "1.0.0", "15.4").unwrap();
        assert_eq!((p.app_version.as_str(), p.os_version.as_str()), ("", ""));
        let p = payload(feedback("Hello", None, &[]), "1.0.0", "15.4").unwrap();
        assert_eq!((p.app_version.as_str(), p.os_version.as_str()), ("1.0.0", "15.4"));
    }

    #[test]
    fn sends_the_message_with_the_app_context() {
        let p = payload(
            feedback(
                "  The Rules page is great  ",
                Some(" dev@example.com "),
                &[],
            ),
            "0.3.0",
            "15.4",
        )
        .unwrap();
        assert_eq!(
            p,
            Payload {
                schema_version: 1,
                message: "The Rules page is great".into(),
                email: Some("dev@example.com".into()),
                app_version: "0.3.0".into(),
                os_version: "15.4".into(),
                mode: Some("standalone".into()),
                kind: None,
                images: vec![],
            }
        );
        assert_eq!(
            payload(feedback("hi", Some("   "), &[]), "1", "1")
                .unwrap()
                .email,
            None,
            "a blank email is no email"
        );
    }

    #[test]
    fn refuses_an_empty_or_oversized_message_and_a_bad_email() {
        assert!(payload(feedback("   ", None, &[]), "1", "1").is_err());
        assert!(payload(
            feedback(&"x".repeat(MAX_MESSAGE_CHARS + 1), None, &[]),
            "1",
            "1"
        )
        .is_err());
        assert!(
            payload(
                feedback(&"é".repeat(MAX_MESSAGE_CHARS), None, &[]),
                "1",
                "1"
            )
            .is_ok(),
            "counted in characters"
        );
        for email in ["dev", "@example.com", "dev@localhost", "dev @example.com"] {
            assert!(
                payload(feedback("hi", Some(email), &[]), "1", "1").is_err(),
                "{email}"
            );
        }
    }

    #[test]
    fn takes_up_to_five_jpeg_or_png_data_urls_of_bounded_size() {
        let jpeg = "data:image/jpeg;base64,/9j/4AAQ+=";
        let p = payload(
            feedback("hi", None, &[jpeg, "data:image/png;base64,iVBORw=="]),
            "1",
            "1",
        )
        .unwrap();
        assert_eq!(
            p.images,
            vec![
                Image {
                    mime: "image/jpeg".into(),
                    data: "/9j/4AAQ+=".into()
                },
                Image {
                    mime: "image/png".into(),
                    data: "iVBORw==".into()
                },
            ]
        );
        for url in [
            "data:image/svg+xml;base64,PHN2Zz4=",
            "data:image/png;base64,",
            "data:image/png;base64,abc<script>",
            "https://example.com/a.png",
        ] {
            assert!(
                payload(feedback("hi", None, &[jpeg, url]), "1", "1").is_err(),
                "{url}"
            );
        }
        assert!(
            payload(feedback("hi", None, &[jpeg; MAX_IMAGES + 1]), "1", "1").is_err(),
            "too many"
        );
        let big = format!("data:image/png;base64,{}", "A".repeat(MAX_IMAGE + 1));
        assert!(
            payload(feedback("hi", None, &[&big]), "1", "1").is_err(),
            "one too large"
        );
        let large = format!("data:image/png;base64,{}", "A".repeat(MAX_IMAGE));
        let four = [large.as_str(); 4];
        assert!(
            payload(feedback("hi", None, &four), "1", "1").is_err(),
            "too large together"
        );
    }

    #[test]
    fn keeps_the_mode_only_when_it_is_a_plain_word() {
        let mut f = feedback("hi", None, &[]);
        f.mode = Some("Standalone <b>".into());
        assert_eq!(payload(f, "1", "1").unwrap().mode, None);
    }
}
