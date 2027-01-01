use super::*;
use std::sync::Mutex;

type Sent = (Value, Then<Result<(), String>>);

#[derive(Default)]
struct Asked {
    registered: Mutex<u32>,
    taken: Mutex<Option<String>>,
    captures: Mutex<Vec<Then<Taken>>>,
    sent: Mutex<Vec<Sent>>,
}
impl Service for Arc<Asked> {
    fn enabled(&self) -> bool {
        true
    }
    fn register(&self) {
        *self.registered.lock().unwrap() += 1
    }
    fn may_capture(&self) -> bool {
        true
    }
    fn taken(&self) -> Option<String> {
        self.taken.lock().unwrap().take()
    }
    fn capture(&self, done: Then<Taken>) {
        self.captures.lock().unwrap().push(done)
    }
    fn send(&self, feedback: Value, done: Then<Result<(), String>>) {
        self.sent.lock().unwrap().push((feedback, done))
    }
}

fn picture() -> String {
    url(
        "png",
        include_bytes!("../../../../desktop/src-tauri/icons/32x32.png"),
    )
}
fn window_with(guest: bool) -> (rune::Runtime<Desktop>, Arc<Asked>) {
    let asked = Arc::new(Asked::default());
    let mut s = Desktop::default();
    s.scope = crate::startup::Route::Ready;
    s.guest = guest;
    s.feedback.service = Some(Box::new(asked.clone()));
    offer(&mut s);
    offer(&mut s);
    let mut rt = rune::Runtime::new(s, crate::view, (960., 900.), rune::Env::new(false, 1.));
    rt.frame(0.);
    (rt, asked)
}
fn settle(rt: &mut rune::Runtime<Desktop>) {
    rt.frame(1. / 60.);
    rt.settle_all();
    rt.frame(0.);
}
fn click(rt: &mut rune::Runtime<Desktop>, key: &str) {
    let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    settle(rt);
}

#[test]
fn only_the_owner_watches_the_shortcut_and_a_guest_keeps_the_button() {
    for guest in [false, true] {
        let (rt, asked) = window_with(guest);
        assert_eq!(*asked.registered.lock().unwrap(), u32::from(!guest));
        assert!(rt.find("nav-feedback").is_some());
    }
}

#[test]
fn an_area_is_shown_replaced_and_sent_instead_of_the_window() {
    let (mut rt, asked) = window_with(true);
    let host = Arc::new(crate::owner::tests::Scripted::default());
    rt.state.owner = crate::owner::State::with(host.clone());
    *asked.taken.lock().unwrap() = Some(picture());
    rt.update(super::super::open);
    settle(&mut rt);
    assert!(rt.find("feedback-capture").is_some());
    click(&mut rt, "feedback-retake");
    let done = asked.captures.lock().unwrap().pop().unwrap();
    rt.update(|s, tx| done(s, Err("not_allowed".into()), tx));
    settle(&mut rt);
    assert!(rt.find("feedback-capture").is_some(), "the first one stays");
    click(&mut rt, "feedback-message");
    rt.paste("It broke".to_owned());
    settle(&mut rt);
    click(&mut rt, "feedback-send");
    let (sent, done) = asked.sent.lock().unwrap().pop().unwrap();
    assert_eq!(sent["message"], "It broke");
    assert_eq!(sent["images"], json!([picture()]));
    assert!(sent["email"].is_null() && sent["kind"].is_null());
    rt.update(|s, tx| done(s, Err("Try again.".into()), tx));
    settle(&mut rt);
    let d = rt.state.feedback.draft.as_ref().unwrap();
    assert!(!d.done && d.error.as_deref() == Some("Try again.") && d.capture.is_some());
    assert!(host.usage.lock().unwrap().is_empty());
    click(&mut rt, "feedback-send");
    let (_, done) = asked.sent.lock().unwrap().pop().unwrap();
    rt.update(|s, tx| done(s, Ok(()), tx));
    settle(&mut rt);
    assert!(rt.find("feedback-another").is_some());
    let sent = json!({"name":"feedback_sent","props":{}});
    assert_eq!(*host.usage.lock().unwrap(), [sent]);
}

#[test]
fn an_answer_for_a_closed_form_changes_nothing() {
    let (mut rt, asked) = window_with(false);
    rt.update(super::super::open);
    settle(&mut rt);
    rt.update(|s, _| capture(s));
    let done = asked.captures.lock().unwrap().pop().unwrap();
    rt.update(|s, tx| {
        super::super::close(s);
        super::super::open(s, tx);
        done(s, Ok(Some(picture())), tx);
        assert!(s.feedback.draft.as_ref().unwrap().capture.is_none());
    });
}

#[test]
fn a_large_or_odd_picture_is_redrawn_small_enough_to_send() {
    let kept = include_bytes!("../../../../desktop/src-tauri/icons/32x32.png");
    assert_eq!(encode(kept).unwrap(), picture());
    let wide = DynamicImage::new_rgba8(3000, 10);
    let mut webp = Cursor::new(Vec::new());
    wide.write_to(&mut webp, ImageFormat::WebP).unwrap();
    let sent = encode(webp.get_ref()).unwrap();
    let data = sent.strip_prefix("data:image/jpeg;base64,").unwrap();
    let data = base64::engine::general_purpose::STANDARD
        .decode(data)
        .unwrap();
    let small = image::load_from_memory(&data).unwrap().to_rgb8();
    assert_eq!(small.width(), SIDE);
    assert!(
        small.get_pixel(5, 3).0.iter().all(|c| *c > 250),
        "clear is white"
    );
    assert!(encode(b"not a picture").is_err());
}
