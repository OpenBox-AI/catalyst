//! openbox-vault: the only reader and writer of the OpenBox vault's secrets in the macOS
//! Keychain. Every operation first asks the developer through the system's own prompt (Touch
//! ID, or the account password), whose text says what is about to happen. The secret is a
//! generic password item under the service `ai.openbox.vault`, named after the account; the
//! Keychain lists this helper as the item's trusted application, so another program asking for
//! it gets the Keychain's own prompt instead of the secret.
//!
//!   openbox-vault read   --account NAME --reason LINE   the item's data on stdout
//!   openbox-vault store  --account NAME --reason LINE   the item's data from stdin
//!   openbox-vault delete --account NAME --reason LINE
//!   openbox-vault confirm --account NAME --reason LINE  the prompt alone, for a Team Vault
//!                                                       account whose secret stays with the
//!                                                       platform (the Keychain is not read)
//!
//! The data is opaque here: the openbox CLI writes and reads the account's settings and its
//! secret as one JSON object. Exit codes: 0 done, 1 not confirmed, 2 the prompt or the Keychain
//! is unavailable, 3 no such item, 64 usage.

use std::io::{self, Read, Write};
use std::process::ExitCode;

mod auth;

const SERVICE: &str = "ai.openbox.vault";
const MAX_DATA: usize = 1 << 20;

const UNAVAILABLE: u8 = 2;
const NOT_FOUND: u8 = 3;
const USAGE: u8 = 64;

#[derive(Debug, PartialEq)]
enum Op {
    Read,
    Store,
    Delete,
    Confirm,
}

#[derive(Debug, PartialEq)]
struct Args {
    op: Op,
    account: String,
    reason: String,
}

/// An account name as the vault accepts it: lowercase letters, digits, dot, dash or
/// underscore, 1 to 48, starting with a letter or digit.
fn valid_account(s: &str) -> bool {
    let b = s.as_bytes();
    !b.is_empty()
        && b.len() <= 48
        && (b[0].is_ascii_lowercase() || b[0].is_ascii_digit())
        && b.iter().all(|&c| {
            c.is_ascii_lowercase() || c.is_ascii_digit() || matches!(c, b'.' | b'_' | b'-')
        })
}

fn parse(args: &[String]) -> Option<Args> {
    let (op, rest) = args.split_first()?;
    let op = match op.as_str() {
        "read" => Op::Read,
        "store" => Op::Store,
        "delete" => Op::Delete,
        "confirm" => Op::Confirm,
        _ => return None,
    };
    let (mut account, mut reason) = (None, None);
    let mut it = rest.iter();
    while let Some(flag) = it.next() {
        let value = it.next()?;
        let slot = match flag.as_str() {
            "--account" => &mut account,
            "--reason" => &mut reason,
            _ => return None,
        };
        if slot.replace(value.clone()).is_some() {
            return None;
        }
    }
    let (account, reason) = (account?, reason?);
    if !valid_account(&account) || !auth::valid_reason(&reason) {
        return None;
    }
    Some(Args {
        op,
        account,
        reason,
    })
}

/// The service the items are kept under. A debug build may use a test service (named
/// `ai.openbox.vault.test.*`) so a test never touches the developer's own items; a release
/// build always uses the vault's.
fn service() -> String {
    #[cfg(debug_assertions)]
    if let Ok(s) = std::env::var("OPENBOX_VAULT_TEST_SERVICE") {
        if s.starts_with("ai.openbox.vault.test.") && s.len() <= 100 {
            return s;
        }
    }
    SERVICE.to_owned()
}

/// Asks the developer. A debug build lets a test skip the prompt, which no person can answer
/// in an automated run; a release build always asks.
fn confirm(reason: &str) -> u8 {
    #[cfg(debug_assertions)]
    if std::env::var("OPENBOX_VAULT_TEST_NO_AUTH").as_deref() == Ok("1") {
        eprintln!("openbox-vault: debug build, test service: the prompt was skipped");
        return 0;
    }
    auth::authenticate(reason)
}

fn run(args: Args) -> u8 {
    let service = service();
    let stdin_data = if args.op == Op::Store {
        let mut data = Vec::new();
        if io::stdin()
            .lock()
            .take(MAX_DATA as u64 + 1)
            .read_to_end(&mut data)
            .is_err()
            || data.is_empty()
            || data.len() > MAX_DATA
        {
            eprintln!("openbox-vault: expected 1 byte to 1 MiB on stdin");
            return USAGE;
        }
        Some(data)
    } else {
        None
    };
    let answer = confirm(&args.reason);
    if answer != 0 {
        return answer;
    }
    match args.op {
        Op::Confirm => 0,
        Op::Read => match keychain::read(&service, &args.account) {
            Ok(Some(data)) => {
                let mut out = io::stdout().lock();
                if out.write_all(&data).and_then(|_| out.flush()).is_err() {
                    return UNAVAILABLE;
                }
                0
            }
            Ok(None) => NOT_FOUND,
            Err(e) => {
                eprintln!("openbox-vault: {e}");
                UNAVAILABLE
            }
        },
        Op::Store => {
            match keychain::store(&service, &args.account, &stdin_data.unwrap_or_default()) {
                Ok(()) => 0,
                Err(e) => {
                    eprintln!("openbox-vault: {e}");
                    UNAVAILABLE
                }
            }
        }
        Op::Delete => match keychain::delete(&service, &args.account) {
            Ok(true) => 0,
            Ok(false) => NOT_FOUND,
            Err(e) => {
                eprintln!("openbox-vault: {e}");
                UNAVAILABLE
            }
        },
    }
}

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    match parse(&args) {
        Some(a) => ExitCode::from(run(a)),
        None => {
            eprintln!(
                "Usage: openbox-vault read|store|delete --account NAME --reason LINE \
                 (NAME: a vault account name; LINE: 1 to 300 printable characters)"
            );
            ExitCode::from(USAGE)
        }
    }
}

/// The Keychain, through the Security framework's item functions. Plain C calls: the helper
/// carries no Objective-C for this part.
#[cfg(target_os = "macos")]
mod keychain {
    use std::ffi::c_void;
    use std::ptr;

    type CFTypeRef = *const c_void;
    type CFIndex = isize;
    type OSStatus = i32;

    #[repr(C)]
    struct Callbacks([u8; 0]);

    #[link(name = "CoreFoundation", kind = "framework")]
    extern "C" {
        static kCFTypeDictionaryKeyCallBacks: Callbacks;
        static kCFTypeDictionaryValueCallBacks: Callbacks;
        static kCFBooleanTrue: CFTypeRef;
        fn CFDictionaryCreate(
            alloc: CFTypeRef,
            keys: *const CFTypeRef,
            values: *const CFTypeRef,
            n: CFIndex,
            kcb: *const Callbacks,
            vcb: *const Callbacks,
        ) -> CFTypeRef;
        fn CFStringCreateWithBytes(
            alloc: CFTypeRef,
            bytes: *const u8,
            n: CFIndex,
            encoding: u32,
            external: u8,
        ) -> CFTypeRef;
        fn CFDataCreate(alloc: CFTypeRef, bytes: *const u8, n: CFIndex) -> CFTypeRef;
        fn CFDataGetLength(d: CFTypeRef) -> CFIndex;
        fn CFDataGetBytePtr(d: CFTypeRef) -> *const u8;
        fn CFRelease(o: CFTypeRef);
    }

    #[link(name = "Security", kind = "framework")]
    extern "C" {
        static kSecClass: CFTypeRef;
        static kSecClassGenericPassword: CFTypeRef;
        static kSecAttrService: CFTypeRef;
        static kSecAttrAccount: CFTypeRef;
        static kSecAttrLabel: CFTypeRef;
        static kSecValueData: CFTypeRef;
        static kSecReturnData: CFTypeRef;
        fn SecItemCopyMatching(query: CFTypeRef, result: *mut CFTypeRef) -> OSStatus;
        fn SecItemAdd(attrs: CFTypeRef, result: *mut CFTypeRef) -> OSStatus;
        fn SecItemUpdate(query: CFTypeRef, attrs: CFTypeRef) -> OSStatus;
        fn SecItemDelete(query: CFTypeRef) -> OSStatus;
    }

    const UTF8: u32 = 0x0800_0100;
    const ERR_ITEM_NOT_FOUND: OSStatus = -25300;
    const ERR_DUPLICATE_ITEM: OSStatus = -25299;

    /// An owned Core Foundation object, released when dropped.
    struct Owned(CFTypeRef);
    impl Drop for Owned {
        fn drop(&mut self) {
            if !self.0.is_null() {
                unsafe { CFRelease(self.0) }
            }
        }
    }

    fn string(s: &str) -> Owned {
        Owned(unsafe {
            CFStringCreateWithBytes(ptr::null(), s.as_ptr(), s.len() as CFIndex, UTF8, 0)
        })
    }

    fn data(b: &[u8]) -> Owned {
        Owned(unsafe { CFDataCreate(ptr::null(), b.as_ptr(), b.len() as CFIndex) })
    }

    fn dict(pairs: &[(CFTypeRef, CFTypeRef)]) -> Owned {
        let keys: Vec<CFTypeRef> = pairs.iter().map(|p| p.0).collect();
        let values: Vec<CFTypeRef> = pairs.iter().map(|p| p.1).collect();
        Owned(unsafe {
            CFDictionaryCreate(
                ptr::null(),
                keys.as_ptr(),
                values.as_ptr(),
                pairs.len() as CFIndex,
                &kCFTypeDictionaryKeyCallBacks,
                &kCFTypeDictionaryValueCallBacks,
            )
        })
    }

    fn status(what: &str, s: OSStatus) -> String {
        format!("the Keychain refused to {what} the item (OSStatus {s})")
    }

    pub fn read(service: &str, account: &str) -> Result<Option<Vec<u8>>, String> {
        let (svc, acct) = (string(service), string(account));
        let query = unsafe {
            dict(&[
                (kSecClass, kSecClassGenericPassword),
                (kSecAttrService, svc.0),
                (kSecAttrAccount, acct.0),
                (kSecReturnData, kCFBooleanTrue),
            ])
        };
        let mut out: CFTypeRef = ptr::null();
        let s = unsafe { SecItemCopyMatching(query.0, &mut out) };
        let out = Owned(out);
        match s {
            0 if !out.0.is_null() => {
                let n = unsafe { CFDataGetLength(out.0) } as usize;
                let p = unsafe { CFDataGetBytePtr(out.0) };
                Ok(Some(unsafe { std::slice::from_raw_parts(p, n) }.to_vec()))
            }
            ERR_ITEM_NOT_FOUND => Ok(None),
            s => Err(status("read", s)),
        }
    }

    pub fn store(service: &str, account: &str, value: &[u8]) -> Result<(), String> {
        let (svc, acct, val) = (string(service), string(account), data(value));
        let label = string(&format!("OpenBox vault: {account}"));
        let add = unsafe {
            dict(&[
                (kSecClass, kSecClassGenericPassword),
                (kSecAttrService, svc.0),
                (kSecAttrAccount, acct.0),
                (kSecAttrLabel, label.0),
                (kSecValueData, val.0),
            ])
        };
        let s = unsafe { SecItemAdd(add.0, ptr::null_mut()) };
        if s == 0 {
            return Ok(());
        }
        if s != ERR_DUPLICATE_ITEM {
            return Err(status("add", s));
        }
        let query = unsafe {
            dict(&[
                (kSecClass, kSecClassGenericPassword),
                (kSecAttrService, svc.0),
                (kSecAttrAccount, acct.0),
            ])
        };
        let change = unsafe { dict(&[(kSecValueData, val.0)]) };
        match unsafe { SecItemUpdate(query.0, change.0) } {
            0 => Ok(()),
            s => Err(status("update", s)),
        }
    }

    pub fn delete(service: &str, account: &str) -> Result<bool, String> {
        let (svc, acct) = (string(service), string(account));
        let query = unsafe {
            dict(&[
                (kSecClass, kSecClassGenericPassword),
                (kSecAttrService, svc.0),
                (kSecAttrAccount, acct.0),
            ])
        };
        match unsafe { SecItemDelete(query.0) } {
            0 => Ok(true),
            ERR_ITEM_NOT_FOUND => Ok(false),
            s => Err(status("delete", s)),
        }
    }
}

#[cfg(not(target_os = "macos"))]
mod keychain {
    const NONE: &str = "the vault's Keychain is macOS only";
    pub fn read(_: &str, _: &str) -> Result<Option<Vec<u8>>, String> {
        Err(NONE.into())
    }
    pub fn store(_: &str, _: &str, _: &[u8]) -> Result<(), String> {
        Err(NONE.into())
    }
    pub fn delete(_: &str, _: &str) -> Result<bool, String> {
        Err(NONE.into())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn args(s: &[&str]) -> Vec<String> {
        s.iter().map(|a| a.to_string()).collect()
    }

    #[test]
    fn parses_only_well_formed_operations() {
        assert_eq!(
            parse(&args(&[
                "read",
                "--account",
                "openai",
                "--reason",
                "give Claude Code the OpenAI key"
            ])),
            Some(Args {
                op: Op::Read,
                account: "openai".into(),
                reason: "give Claude Code the OpenAI key".into()
            })
        );
        assert!(parse(&args(&[
            "store",
            "--reason",
            "save it",
            "--account",
            "gh-app.1"
        ]))
        .is_some());
        assert_eq!(
            parse(&args(&[
                "confirm",
                "--account",
                "team.openai",
                "--reason",
                "give Codex the team's OpenAI key"
            ]))
            .map(|a| a.op),
            Some(Op::Confirm)
        );
        for bad in [
            &["read"][..],
            &["list", "--account", "a", "--reason", "r"],
            &["read", "--account", "a"],
            &["read", "--account", "a", "--reason", "r", "--account", "b"],
            &["read", "--account", "Upper", "--reason", "r"],
            &["read", "--account", "../x", "--reason", "r"],
            &["read", "--account", "-a", "--reason", "r"],
            &["read", "--account", "a", "--reason", "two\nlines"],
            &["read", "--account", "a", "--reason", ""],
            &["read", "--account", "a", "--reason", "r", "--service", "x"],
            &["read", "--account", "a", "--reason"],
        ] {
            assert!(parse(&args(bad)).is_none(), "{bad:?}");
        }
        assert!(!valid_account(&"a".repeat(49)));
        assert!(valid_account(&"a".repeat(48)));
    }

    // A release build never takes the service from the environment.
    #[test]
    fn service_defaults_to_the_vault() {
        if std::env::var("OPENBOX_VAULT_TEST_SERVICE").is_err() {
            assert_eq!(service(), SERVICE);
        }
    }

    /// Writes, reads and deletes an item under a test service on the real Keychain of the Mac
    /// it runs on. Ignored by default: run with
    /// `OPENBOX_VAULT_TEST_SERVICE=ai.openbox.vault.test.<name> cargo test -- --ignored`.
    #[cfg(target_os = "macos")]
    #[test]
    #[ignore]
    fn keychain_round_trip_under_a_test_service() {
        let svc = std::env::var("OPENBOX_VAULT_TEST_SERVICE").expect("set a test service");
        assert!(svc.starts_with("ai.openbox.vault.test."));
        let acct = "roundtrip";
        let _ = keychain::delete(&svc, acct);
        assert_eq!(keychain::read(&svc, acct).unwrap(), None);
        keychain::store(&svc, acct, b"{\"material\":{\"key\":\"first\"}}").unwrap();
        keychain::store(&svc, acct, b"{\"material\":{\"key\":\"second\"}}").unwrap();
        assert_eq!(
            keychain::read(&svc, acct).unwrap().as_deref(),
            Some(&b"{\"material\":{\"key\":\"second\"}}"[..])
        );
        assert!(keychain::delete(&svc, acct).unwrap());
        assert_eq!(keychain::read(&svc, acct).unwrap(), None);
    }
}
