use std::net::Ipv4Addr;

use tauri::{AppHandle, Url};
use tauri_plugin_opener::OpenerExt;

fn loopback_login_url(raw: &str) -> Option<Url> {
    if !raw.starts_with("http://")
        || raw.contains(|c: char| c.is_whitespace() || c.is_control() || c == '\\')
    {
        return None;
    }
    let url = Url::parse(raw).ok()?;
    if !url.username().is_empty() || url.password().is_some() {
        return None;
    }
    let host = url.host_str()?;
    let local = matches!(host, "localhost" | "[::1]")
        || host.parse::<Ipv4Addr>().is_ok_and(|ip| ip.is_loopback());
    local.then_some(url)
}

#[tauri::command]
pub fn open_dev_login_url(app: AppHandle, url: String) -> Result<(), String> {
    let url = loopback_login_url(&url).ok_or("Development sign-in requires a loopback HTTP URL")?;
    app.opener()
        .open_url(url.as_str(), None::<&str>)
        .map_err(|err| err.to_string())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn opens_only_local_http_login_urls_without_credentials() {
        for host in ["localhost", "127.0.0.2", "[::1]"] {
            let url = format!("http://{host}:8280/realms/openbox/device?code=example");
            assert_eq!(loopback_login_url(&url).unwrap().as_str(), url);
        }
        for url in [
            "https://localhost/device",
            "http://localhost.example/device",
            "http://192.0.2.1/device",
            "http://user@localhost/device",
            "http://user:pass@localhost/device",
            "http://local\nhost/device",
            "http://localhost\\device",
            "file:///device",
        ] {
            assert!(loopback_login_url(url).is_none(), "{url:?}");
        }
    }
}
