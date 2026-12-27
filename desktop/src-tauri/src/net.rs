//! The app's own requests (usage analytics, feedback): where each one goes,
//! and the HTTP client that sends it.

use std::time::Duration;

use tauri::AppHandle;

/// The address in `config.endpoint`, or `override_url` (an environment
/// variable pointing at a local test server). https only, except plain http
/// to this Mac.
pub fn endpoint(
    config: Option<&serde_json::Value>,
    override_url: Option<String>,
) -> Option<tauri::Url> {
    let raw = override_url.or_else(|| config?.get("endpoint")?.as_str().map(str::to_owned))?;
    let url = tauri::Url::parse(raw.trim()).ok()?;
    let local = matches!(url.host_str(), Some("127.0.0.1" | "localhost"));
    (url.scheme() == "https" || (url.scheme() == "http" && local)).then_some(url)
}

/// `plugins.<name>.endpoint` in `tauri.conf.json`, or in a debug build the
/// variable `env`.
pub fn configured(app: &AppHandle, name: &str, env: &str) -> Option<tauri::Url> {
    endpoint(
        app.config().plugins.0.get(name),
        override_url(cfg!(debug_assertions), std::env::var(env).ok()),
    )
}

/// The variable's value in a debug build only. In a release, whatever sets the
/// app's environment could otherwise send feedback and analytics elsewhere.
fn override_url(debug_build: bool, value: Option<String>) -> Option<String> {
    value.filter(|_| debug_build)
}

pub fn client(timeout: Duration) -> reqwest::Result<reqwest::Client> {
    let _ = rustls::crypto::ring::default_provider().install_default();
    reqwest::Client::builder()
        .user_agent(concat!("OpenBox-Desktop/", env!("CARGO_PKG_VERSION")))
        .timeout(timeout)
        .build()
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn only_https_or_this_mac_is_an_endpoint() {
        assert_eq!(endpoint(None, None), None);
        assert_eq!(endpoint(Some(&json!({"endpoint": ""})), None), None);
        assert_eq!(
            endpoint(
                Some(&json!({"endpoint": "http://collector.example/e"})),
                None
            ),
            None,
            "plain http off this Mac"
        );
        assert!(endpoint(
            Some(&json!({"endpoint": "https://collector.example/e"})),
            None
        )
        .is_some());
        assert!(
            endpoint(None, Some("http://127.0.0.1:8801/e".into())).is_some(),
            "a tester's local server"
        );
    }

    #[test]
    fn a_release_build_ignores_the_environment() {
        let shipped = json!({"endpoint": "https://collector.example/e"});
        let elsewhere = || Some("https://elsewhere.example/e".to_owned());
        let host = |debug_build| {
            endpoint(Some(&shipped), override_url(debug_build, elsewhere()))
                .and_then(|u| u.host_str().map(str::to_owned))
        };
        assert_eq!(host(true).as_deref(), Some("elsewhere.example"));
        assert_eq!(host(false).as_deref(), Some("collector.example"));
        assert_eq!(endpoint(None, override_url(false, elsewhere())), None);
    }
}
