//! Sending feedback: where it goes, the pictures that go with it, and an area
//! of the screen the developer chose. A guest may send it as well.
use super::{BAD_IMAGE, Draft, Loaded, Picture};
use crate::Desktop;
use base64::Engine as _;
use image::{DynamicImage, ImageFormat, codecs::jpeg::JpegEncoder};
use rune::Tx;
use rune_owner::Signal;
use serde_json::{Value, json};
use std::{io::Cursor, sync::Arc};

/// A PNG or JPEG up to this size goes as it is. Others are drawn again.
const KEEP: usize = 1_500_000;
const SIDE: u32 = 2000;
/// A picture of this window larger than this is sent as a JPEG.
const LARGE: usize = 3_000_000;
const SHORTCUT: &str = "mod+shift+f";

type Taken = Result<Option<String>, String>;
type Then<T> = Box<dyn FnOnce(&mut Desktop, T, &mut Tx) + Send>;

pub(crate) trait Service {
    fn enabled(&self) -> bool;
    /// Watches the shortcut in the whole system.
    fn register(&self);
    fn may_capture(&self) -> bool;
    fn taken(&self) -> Option<String>;
    fn capture(&self, done: Then<Taken>);
    fn send(&self, feedback: Value, done: Then<Result<(), String>>);
}

pub(crate) struct Native {
    service: rune_owner::Feedback,
    handle: rune::AppHandle<Desktop>,
}
impl Native {
    pub(crate) fn new(handle: rune::AppHandle<Desktop>) -> Option<Self> {
        let window = handle.clone();
        let signal = move |what: Signal| match what {
            Signal::Command(id) => window.update(move |s, tx| {
                crate::app_menu::show(s);
                crate::app_menu::dispatch(s, &id, tx)
            }),
            Signal::Shortcut(_, press) => {
                let keys = SHORTCUT.parse().expect("a valid shortcut");
                // One that is taken stays with its owner. The button and the
                // menu still work.
                if let Err(why) = window.register_shortcut(keys, move |_, _| press()) {
                    eprintln!("Could not watch the feedback shortcut: {why:?}");
                }
            }
            _ => {}
        };
        let service = rune_owner::Feedback::new(crate::owner::embedding(Box::new(signal))?);
        Some(Self { service, handle })
    }
}
impl Service for Native {
    fn enabled(&self) -> bool {
        self.service.enabled()
    }
    fn register(&self) {
        self.service.register()
    }
    fn may_capture(&self) -> bool {
        self.service.may_capture()
    }
    fn taken(&self) -> Option<String> {
        self.service.taken()
    }
    fn capture(&self, done: Then<Taken>) {
        let handle = self.handle.clone();
        self.service.capture(move |taken| {
            handle.update(move |s, tx| done(s, taken, tx));
        });
    }
    fn send(&self, feedback: Value, done: Then<Result<(), String>>) {
        let handle = self.handle.clone();
        self.service.send(feedback, move |reply| {
            handle.update(move |s, tx| done(s, reply.map(|_| ()), tx));
        });
    }
}

/// Offers feedback once the window has a profile to say something about. Two
/// apps cannot share the shortcut, so a guest leaves it to the Catalyst app.
pub(crate) fn offer(s: &mut Desktop) {
    let Some(service) = &s.feedback.service else {
        return;
    };
    s.feedback.enabled = service.enabled();
    if s.feedback.enabled && !s.guest && !std::mem::replace(&mut s.feedback.watched, true) {
        service.register()
    }
}

fn url(mime: &str, bytes: &[u8]) -> String {
    let data = base64::engine::general_purpose::STANDARD.encode(bytes);
    format!("data:image/{mime};base64,{data}")
}
fn jpeg(picture: &DynamicImage, quality: u8) -> Option<String> {
    // Whatever shows through is white, as on paper.
    let (picture, mut out) = (picture.to_rgba8(), Vec::new());
    let paper = image::RgbImage::from_fn(picture.width(), picture.height(), |x, y| {
        let [r, g, b, a] = picture.get_pixel(x, y).0;
        let over = |c: u8| ((u32::from(c) * u32::from(a) + 255 * (255 - u32::from(a))) / 255) as u8;
        image::Rgb([over(r), over(g), over(b)])
    });
    let coder = JpegEncoder::new_with_quality(&mut out, quality);
    paper.write_with_encoder(coder).ok()?;
    Some(url("jpeg", &out))
}
/// A chosen picture as it is sent.
pub(super) fn encode(bytes: &[u8]) -> Result<String, &'static str> {
    let png = bytes.starts_with(b"\x89PNG");
    if (png || bytes.starts_with(&[255, 216, 255])) && bytes.len() <= KEEP {
        return Ok(url(if png { "png" } else { "jpeg" }, bytes));
    }
    let picture = image::load_from_memory(bytes).map_err(|_| BAD_IMAGE)?;
    let picture = if picture.width().max(picture.height()) > SIDE {
        picture.resize(SIDE, SIDE, image::imageops::FilterType::Triangle)
    } else {
        picture
    };
    jpeg(&picture, 85).ok_or(BAD_IMAGE)
}
/// A picture of this window, which needs no permission from the system.
fn window(pixels: &rune::Pixels) -> Option<String> {
    let (width, height, bytes) = pixels.to_rgba()?;
    let picture = DynamicImage::ImageRgba8(image::RgbaImage::from_raw(width, height, bytes)?);
    let mut png = Cursor::new(Vec::new());
    picture.write_to(&mut png, ImageFormat::Png).ok()?;
    let png = url("png", png.get_ref());
    if png.len() <= LARGE {
        return Some(png);
    }
    jpeg(&picture, 90)
}

/// The area the system captured, shown before it is sent.
fn captured(url: String) -> Loaded {
    let data = url.strip_prefix("data:image/png;base64,");
    let bytes = base64::engine::general_purpose::STANDARD
        .decode(data.ok_or(BAD_IMAGE)?)
        .map_err(|_| BAD_IMAGE)?;
    let cache = rune::ImageCache::new(Arc::new(|| {}));
    let image = cache.load_scaled(bytes, 430., 2.);
    image.wait().map_err(|_| BAD_IMAGE)?;
    Ok(Picture { image, url })
}
pub(super) fn keep_capture(d: &mut Draft, url: String) {
    match captured(url) {
        Ok(picture) => {
            d.capture = Some(picture);
            d.omit_screenshot = true;
            d.done = false;
        }
        Err(why) => d.fail(why),
    }
}

/// What the shortcut captured before it opened the form.
pub(super) fn opened(s: &mut Desktop) {
    let Some(service) = &s.feedback.service else {
        return;
    };
    let (taken, allowed) = (service.taken(), service.may_capture());
    if let Some(d) = &mut s.feedback.draft {
        d.may_capture = allowed;
        if let Some(url) = taken {
            keep_capture(d, url)
        }
    }
}

/// Capture an area…, and Retake.
pub(super) fn capture(s: &mut Desktop) {
    let (Some(service), Some(d)) = (&s.feedback.service, &mut s.feedback.draft) else {
        return;
    };
    if d.capturing || d.sending {
        return;
    }
    d.capturing = true;
    d.error = None;
    let ticket = d.serial;
    service.capture(Box::new(move |s, taken, _| {
        let draft = s.feedback.draft.as_mut();
        let Some(d) = draft.filter(|d| d.serial == ticket) else {
            return;
        };
        d.capturing = false;
        match taken {
            Ok(Some(url)) => keep_capture(d, url),
            // Escape keeps what there was.
            Ok(None) => {}
            Err(why) if why == "not_allowed" => d.may_capture = false,
            Err(why) => d.error = Some(why),
        }
    }));
}

pub(super) fn submit(s: &mut Desktop, tx: &mut Tx) {
    let Some(d) = &mut s.feedback.draft else {
        return;
    };
    d.sending = true;
    d.error = None;
    if d.omit_screenshot || d.capture.is_some() || d.images.len() >= super::LIMIT {
        return deliver(s, None);
    }
    let ticket = d.serial;
    tx.capture_subtree("window", move |s: &mut Desktop, pixels, _| {
        let draft = s.feedback.draft.as_mut();
        let Some(d) = draft.filter(|d| d.serial == ticket) else {
            return;
        };
        match pixels.ok().as_ref().and_then(window) {
            Some(picture) => deliver(s, Some(picture)),
            None => {
                d.sending = false;
                d.fail("Catalyst couldn’t take a screenshot of this window. Turn off the screenshot to send without one.");
            }
        }
    });
}

fn deliver(s: &mut Desktop, picture: Option<String>) {
    let mode = s.status["mode"].as_str().map(str::to_owned);
    let (Some(service), Some(d)) = (&s.feedback.service, &s.feedback.draft) else {
        return;
    };
    let kinds = ["broke", "confusing", "idea", "other"];
    let email = d.email.text.trim();
    let mut images: Vec<&str> = d.capture.iter().map(|c| c.url.as_str()).collect();
    images.extend(d.images.iter().map(|picture| picture.url.as_str()));
    images.extend(picture.as_deref());
    let feedback = json!({"message":d.message.text,"mode":mode,
        "email":(!email.is_empty()).then_some(email),
        "kind":d.kind.and_then(|i| kinds.get(i)),
        "images":(!images.is_empty()).then_some(images),
        "include_versions":!d.omit_versions});
    let ticket = d.serial;
    service.send(
        feedback,
        Box::new(move |s, reply, tx| {
            if reply.is_ok() {
                s.track("feedback_sent", json!({}))
            }
            let draft = s.feedback.draft.as_mut();
            let Some(d) = draft.filter(|d| d.serial == ticket) else {
                return;
            };
            d.sending = false;
            match reply {
                Ok(()) => {
                    d.done = true;
                    d.images.clear();
                    d.capture = None;
                    tx.focus_when_shown("feedback-done", true);
                }
                Err(why) => d.error = Some(why),
            }
        }),
    );
}

#[cfg(test)]
mod tests;
