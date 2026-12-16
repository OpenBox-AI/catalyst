use std::io::{self, Read};
use std::process::ExitCode;

const DECLINED: u8 = 2;
fn message(mut input: impl Read) -> Option<String> {
    let mut text = String::new();
    input.by_ref().take(65537).read_to_string(&mut text).ok()?;
    let (provider, detail) = text.split_once('\n')?;
    if text.len() > 65536 || provider.trim().is_empty() || detail.trim().is_empty() {
        return None;
    }
    Some(text.trim_end().to_owned())
}

#[cfg(target_os = "macos")]
mod panel {
    use objc2::{
        define_class, msg_send, rc::Retained, runtime::ProtocolObject, sel, DefinedClass,
        MainThreadOnly,
    };
    use objc2_app_kit::{
        NSAlert, NSApplication, NSApplicationActivationPolicy, NSApplicationDelegate,
        NSApplicationTerminateReply, NSButton, NSEvent,
    };
    use objc2_core_graphics::{CGEvent, CGEventField, CGEventSourceStateID};
    use objc2_foundation::{
        ns_string, MainThreadMarker, NSObject, NSObjectProtocol, NSPoint, NSRect, NSSize, NSString,
    };
    use std::{cell::Cell, process};

    define_class!(
        #[unsafe(super(NSButton))]
        #[thread_kind = MainThreadOnly]
        #[ivars = Cell<bool>]
        struct AllowButton;
        impl AllowButton {
            #[unsafe(method(acceptsFirstMouse:))]
            fn first_mouse(&self, _: Option<&NSEvent>) -> bool { true }

            #[unsafe(method(mouseDown:))]
            fn mouse_down(&self, event: &NSEvent) {
                let Some(window) = self.window() else { return };
                if event.window(self.mtm()).as_deref() != Some(&*window) { return; }
                let Some(source) = event.CGEvent() else { return };
                let pid = CGEvent::integer_value_field(Some(&source), CGEventField::EventSourceUnixProcessID);
                let state = CGEvent::integer_value_field(Some(&source), CGEventField::EventSourceStateID);
                if pid != 0 || state != i64::from(CGEventSourceStateID::HIDSystemState.0) { return; }
                // NSButton tracks release inside the control before sending its action.
                self.ivars().set(true);
                let _: () = unsafe { msg_send![super(self), mouseDown: event] };
                self.ivars().set(false);
            }
            #[unsafe(method(allowOnce:))]
            fn allow(&self, _: &NSObject) {
                if self.ivars().get() { process::exit(42); }
            }
        }
    );
    define_class!(
        #[unsafe(super(NSObject))]
        #[thread_kind = MainThreadOnly]
        struct Delegate;
        unsafe impl NSObjectProtocol for Delegate {}
        unsafe impl NSApplicationDelegate for Delegate {
            #[unsafe(method(applicationShouldTerminate:))]
            fn terminate(&self, _: &NSApplication) -> NSApplicationTerminateReply {
                process::exit(2)
            }
        }
    );
    pub fn show(text: &str) {
        let Some(mtm) = MainThreadMarker::new() else {
            return;
        };
        let app = NSApplication::sharedApplication(mtm);
        let delegate: Retained<Delegate> = unsafe { msg_send![Delegate::alloc(mtm), init] };
        app.setDelegate(Some(ProtocolObject::from_ref(&*delegate)));
        app.setActivationPolicy(NSApplicationActivationPolicy::Accessory);
        let panel = NSAlert::new(mtm);
        panel.setMessageText(ns_string!("Allow this edit once?"));
        panel.setInformativeText(&NSString::from_str(text));
        panel
            .addButtonWithTitle(ns_string!("Keep Blocked"))
            .setKeyEquivalent(ns_string!("\x1b"));
        let frame = NSRect::new(NSPoint::new(0., 0.), NSSize::new(122., 32.));
        let button: Retained<AllowButton> = unsafe {
            msg_send![super(AllowButton::alloc(mtm).set_ivars(Cell::new(false))), initWithFrame: frame]
        };
        button.setTitle(ns_string!("Allow Once"));
        unsafe {
            button.setTarget(Some(&button));
            button.setAction(Some(sel!(allowOnce:)));
            panel.setAccessoryView(Some(&button));
        }
        panel.window().center();
        #[allow(deprecated)]
        app.activateIgnoringOtherApps(true);
        panel.runModal();
    }
}
fn main() -> ExitCode {
    if let Some(text) = message(io::stdin().lock()) {
        #[cfg(target_os = "macos")]
        panel::show(&text);
        #[cfg(not(target_os = "macos"))]
        let _ = text;
    }
    ExitCode::from(DECLINED)
}
#[test]
fn requires_bounded_action_on_pipe() {
    for s in ["", "source", "\naction", "source\n", &"a".repeat(65537)] {
        assert!(message(s.as_bytes()).is_none());
    }
    assert_eq!(
        message(&b"Claude Code\nEdit login.go\n"[..]).as_deref(),
        Some("Claude Code\nEdit login.go")
    );
}
