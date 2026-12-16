//! The system's own authentication prompt (Touch ID, or the account password), shared by
//! the confirmation helper and the vault helper. The prompt is drawn by the system, outside
//! every terminal, so an agent running as the developer cannot answer it.

/// The prompt shows "<helper> is trying to <reason>": one printable line, 1 to 300 characters.
pub fn valid_reason(s: &str) -> bool {
    !s.trim().is_empty()
        && s.chars().count() <= 300
        && !s
            .chars()
            .any(|c| c.is_control() || matches!(c, '\u{2028}' | '\u{2029}'))
}

#[cfg(target_os = "macos")]
pub fn authenticate(reason: &str) -> u8 {
    use block2::RcBlock;
    use objc2::{
        class, msg_send,
        rc::Retained,
        runtime::{AnyObject, Bool},
    };
    use objc2_foundation::{NSError, NSString};
    use std::{ptr, sync::mpsc};
    #[link(name = "LocalAuthentication", kind = "framework")]
    extern "C" {}
    // LAPolicyDeviceOwnerAuthentication accepts biometry or the account password.
    const POLICY: isize = 2;
    let (tx, rx) = mpsc::sync_channel(1);
    let reply = RcBlock::new(move |success: Bool, error: *mut NSError| {
        let outcome = if success.as_bool() {
            0
        } else if error.is_null() {
            2
        } else {
            // LAErrorAuthenticationFailed, UserCancel, UserFallback, SystemCancel, AppCancel.
            match unsafe { (*error).code() } {
                -1 | -2 | -3 | -4 | -9 => 1,
                _ => 2,
            }
        };
        let _ = tx.send(outcome);
    });
    let context: Retained<AnyObject> = unsafe { msg_send![class!(LAContext), new] };
    let mut error: *mut NSError = ptr::null_mut();
    let available: Bool =
        unsafe { msg_send![&*context, canEvaluatePolicy: POLICY, error: &mut error] };
    if !available.as_bool() {
        return 2;
    }
    let reason = NSString::from_str(reason);
    let _: () = unsafe {
        msg_send![&*context, evaluatePolicy: POLICY, localizedReason: &*reason, reply: &*reply]
    };
    rx.recv().unwrap_or(2)
}

#[cfg(not(target_os = "macos"))]
pub fn authenticate(_: &str) -> u8 {
    2
}

#[test]
fn checks_the_reason_before_authenticating() {
    for invalid in [
        "",
        "   ",
        "two\nlines",
        "escape\u{1b}",
        "spoof\u{2028}heading",
        &"x".repeat(301),
    ] {
        assert!(!valid_reason(invalid));
    }
    assert!(valid_reason("change the protection mode"));
    assert!(valid_reason(&"x".repeat(300)));
}
