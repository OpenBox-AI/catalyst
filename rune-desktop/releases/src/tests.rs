use super::*;
use serde_json::json;
use std::{
    io::{Read, Write},
    net::TcpListener,
    sync::Mutex,
};

/// A key made for these tests, and its signature of `release` for 0.5.0.
const KEY: &str = "dW50cnVzdGVkIGNvbW1lbnQ6IG1pbmlzaWduIHB1YmxpYyBrZXk6IDMyRjAyMEZEQjcyRTE0N0QKUldSOUZDNjMvU0R3TXVxeUx0RWxrTTQ3OVN0NDhQQ25yK1FITUlxaHZCQ1pORS94L1BpMjFnUXcK";
const SIGNATURE: &str = "dW50cnVzdGVkIGNvbW1lbnQ6IHNpZ25hdHVyZSBmcm9tIHRhdXJpIHNlY3JldCBrZXkKUlVSOUZDNjMvU0R3TW11ZURvUit1VldBMzRZcXVDVUxTaG0ybHlDZ3pnYmlqa2w0eTBLS1pYVHFZK0c4ZzZWQ2F5eGRoUDQ5cFdydHVSODBseWlxVk1CbzZuRlRIZFY3NlFZPQp0cnVzdGVkIGNvbW1lbnQ6IHRpbWVzdGFtcDoxNzk4NjE2Nzg0CWZpbGU6YS5iaW4JdmVyc2lvbjowLjUuMApNZ25kdzhMY0h5UGMzWXRJZzB3Z3dNOHpzQXZTbWV4Q1BiYlY5Tko2OCs5NkFmdGMxdFlIYkJzR1FzWjBXNktEYVIvZ1RCS0ttenl5RzQySkVURnlDZz09Cg==";

fn releases() -> Releases {
    Releases::new(&json!({"pubkey":KEY})).unwrap()
}

/// Answers each address with its body until the test ends.
fn serve(pages: Vec<(&'static str, Vec<u8>)>) -> String {
    let server = TcpListener::bind("127.0.0.1:0").unwrap();
    let address = format!("http://{}", server.local_addr().unwrap());
    std::thread::spawn(move || {
        for stream in server.incoming() {
            let mut stream = stream.unwrap();
            let mut asked = [0; 2048];
            let n = stream.read(&mut asked).unwrap();
            let asked = String::from_utf8_lossy(&asked[..n]).into_owned();
            let path = asked.split(' ').nth(1).unwrap_or_default();
            let page = pages.iter().find(|page| page.0 == path);
            let (status, body) = page.map_or(("404 Not Found", &[][..]), |p| ("200 OK", &p.1));
            let head = format!(
                "HTTP/1.1 {status}\r\nContent-Length: {}\r\nConnection: close\r\n\r\n",
                body.len()
            );
            let _ = stream.write_all(head.as_bytes());
            let _ = stream.write_all(body);
        }
    });
    address
}
fn feed(version: &str, url: &str) -> Vec<u8> {
    let platforms = json!({PLATFORM:{"url":url,"signature":SIGNATURE}});
    json!({"version":version,"platforms":platforms})
        .to_string()
        .into()
}

#[test]
fn a_release_is_found_fetched_and_verified() {
    let files = serve(vec![("/app", b"release".to_vec())]);
    let feeds = serve(vec![(
        "/latest.json",
        feed("0.5.0", &format!("{files}/app")),
    )]);
    let releases = releases();
    let found = releases.latest(vec![format!("{feeds}/latest.json")]);
    assert_eq!(found, Ok(Some("0.5.0".into())));
    let heard = Mutex::new((0, None));
    let bytes = releases.download("0.5.0", &|n, total| {
        let mut heard = heard.lock().unwrap();
        *heard = (heard.0 + n, total);
    });
    assert_eq!(bytes.as_deref(), Ok(&b"release"[..]));
    assert_eq!(*heard.lock().unwrap(), (7, Some(7)));
    releases.verify(b"release").unwrap();
    assert!(releases.verify(b"releasf").is_err());
    assert!(releases.download("0.6.0", &|_, _| {}).is_err());
}

#[test]
fn a_feed_cannot_pass_off_another_version_or_another_file() {
    for (version, body) in [("0.6.0", &b"release"[..]), ("0.5.0", b"another")] {
        let files = serve(vec![("/app", body.to_vec())]);
        let feeds = serve(vec![("/f", feed(version, &format!("{files}/app")))]);
        let releases = releases();
        releases.latest(vec![format!("{feeds}/f")]).unwrap();
        assert!(releases.download(version, &|_, _| {}).is_err(), "{version}");
        assert!(releases.install(body).is_err(), "{version}");
    }
}

#[test]
fn a_feed_without_this_platform_or_an_answer_offers_nothing() {
    let feeds = serve(vec![(
        "/other",
        json!({"version":"9.0.0","platforms":{}}).to_string().into(),
    )]);
    let releases = releases();
    assert_eq!(releases.latest(vec![format!("{feeds}/other")]), Ok(None));
    assert!(releases.latest(vec![format!("{feeds}/missing")]).is_err());
    assert!(releases.verify(b"release").is_err());
    // The next address is asked when the first one does not answer.
    let good = serve(vec![("/f", feed("0.5.0", "https://example.invalid/a"))]);
    let found = releases.latest(vec![format!("{feeds}/missing"), format!("{good}/f")]);
    assert_eq!(found, Ok(Some("0.5.0".into())));
}

#[test]
fn nothing_is_read_over_a_plain_connection() {
    assert!(allowed("http://github.com/feed").is_err());
    assert!(allowed("file:///etc/hosts").is_err());
    assert!(allowed("https://github.com/feed").is_ok());
}

#[test]
fn without_a_key_there_are_no_releases() {
    for updater in [
        json!(null),
        json!({}),
        json!({"pubkey":""}),
        json!({"pubkey":"nonsense"}),
    ] {
        assert!(Releases::new(&updater).is_none(), "{updater}");
    }
}
