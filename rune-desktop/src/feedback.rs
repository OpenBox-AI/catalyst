//! Send feedback. A build with nowhere to send it shows no button. The
//! preview shows the form, and nothing leaves its window.
use crate::{Desktop, shell::label, theme};
use rune::{El, TextEdit, Tx, col, el, row, text};
use rune_kit::{Button, ButtonVariant, Checkbox, TextArea, TextInput};
use std::{
    borrow::Cow,
    io::Read,
    path::PathBuf,
    sync::{Arc, mpsc},
    time::Duration,
};

pub(crate) mod delivery;

const LIMIT: usize = 5;
const MAX_BYTES: u64 = 16 * 1024 * 1024;
const BAD_IMAGE: &str = "Catalyst couldn’t read one of the images.";
type Loaded = Result<Picture, &'static str>;

/// A picture as it is shown, and as it is sent.
struct Picture {
    image: rune::Image,
    url: String,
}

#[derive(Default)]
pub struct State {
    pub enabled: bool,
    pub(crate) service: Option<Box<dyn delivery::Service>>,
    /// The shortcut is watched in the whole system.
    watched: bool,
    serial: u64,
    draft: Option<Draft>,
}

#[derive(Default)]
struct Draft {
    message: TextEdit,
    email: TextEdit,
    kind: Option<usize>,
    omit_screenshot: bool,
    omit_versions: bool,
    images: Vec<Picture>,
    /// The area that was selected. It goes instead of this window.
    capture: Option<Picture>,
    capturing: bool,
    may_capture: bool,
    sending: bool,
    /// Tells a late answer from one for this form.
    serial: u64,
    ticket: Option<Arc<()>>,
    pending: Option<mpsc::Receiver<Vec<Loaded>>>,
    error: Option<String>,
    done: bool,
}
impl Draft {
    fn fail(&mut self, why: &str) {
        self.error = Some(why.into())
    }
}

impl State {
    pub fn visible(&self) -> bool {
        self.draft.is_some()
    }
    pub fn clear(&mut self) {
        self.draft = None
    }
}

pub fn shortcut(windows: bool) -> &'static str {
    if windows { "Ctrl+Shift+F" } else { "⇧⌘F" }
}
pub fn open(s: &mut Desktop, tx: &mut Tx) {
    if !s.feedback.enabled
        || (s.reader.is_some() && s.feedback.service.is_none())
        || s.in_setup
        || s.task_editor.editing()
        || s.workspace.action.is_some()
    {
        return;
    }
    s.help = false;
    s.menu.about = false;
    if s.feedback.draft.is_none() {
        s.feedback.serial += 1;
        s.feedback.draft = Some(Draft {
            serial: s.feedback.serial,
            ..Default::default()
        });
    }
    delivery::opened(s);
    tx.focus_when_shown("feedback-message", true);
}
fn close(s: &mut Desktop) {
    s.feedback.clear()
}
fn submit(s: &mut Desktop, tx: &mut Tx) {
    if let Some(d) = s.feedback.draft.as_mut()
        && !d.done
        && d.pending.is_none()
        && !d.sending
        && !d.message.text.trim().is_empty()
    {
        if s.feedback.service.is_some() {
            return delivery::submit(s, tx);
        }
        d.done = true;
        d.images.clear();
        d.ticket = None;
        tx.focus_when_shown("feedback-done", true);
    }
}
pub fn key(s: &mut Desktop, e: &rune::KeyEvent, tx: &mut Tx) -> bool {
    if !s.feedback.enabled {
        return false;
    }
    if e.mods.shift && matches!(e.key, rune::Key::Command('f' | 'F')) {
        open(s, tx);
        return true;
    }
    if !s.feedback.visible() {
        return false;
    }
    match e.key {
        rune::Key::Enter if e.mods.cmd || e.mods.ctrl => {
            submit(s, tx);
            true
        }
        rune::Key::Command('q' | 'w') => false,
        rune::Key::Command('v' | 'x' | 'c' | 'a' | 'z') => false,
        rune::Key::Escape | rune::Key::Command(_) => true,
        _ => false,
    }
}
fn limit(edit: &mut TextEdit) {
    if edit.text.len() <= 5000 {
        return;
    }
    let mut units = 0;
    for (i, c) in edit.text.char_indices() {
        units += c.len_utf16();
        if units > 5000 {
            *edit = TextEdit::new(edit.text[..i].to_string());
            return;
        }
    }
}
fn supported_image(path: &std::path::Path) -> bool {
    path.extension()
        .and_then(|ext| ext.to_str())
        .is_some_and(|ext| {
            matches!(
                ext.to_ascii_lowercase().as_str(),
                "png" | "jpg" | "jpeg" | "gif" | "webp"
            )
        })
}

fn read_image(path: PathBuf) -> Result<Vec<u8>, &'static str> {
    if !supported_image(&path) {
        return Err("Only PNG, JPEG, GIF or WebP images can be attached.");
    }
    let metadata = std::fs::symlink_metadata(&path).map_err(|_| BAD_IMAGE)?;
    if !metadata.is_file() || metadata.len() > MAX_BYTES {
        return Err(BAD_IMAGE);
    }
    let mut options = std::fs::OpenOptions::new();
    options.read(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        options.custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK);
    }
    #[cfg(windows)]
    {
        use std::os::windows::fs::{MetadataExt, OpenOptionsExt};
        if metadata.file_attributes() & 0x400 != 0 {
            return Err(BAD_IMAGE);
        }
        options.custom_flags(0x00200000);
    }
    let file = options.open(path).map_err(|_| BAD_IMAGE)?;
    if !file.metadata().is_ok_and(|m| m.is_file()) {
        return Err(BAD_IMAGE);
    }
    let mut data = Vec::new();
    file.take(MAX_BYTES + 1)
        .read_to_end(&mut data)
        .map_err(|_| BAD_IMAGE)?;
    Ok(data)
}

enum Source {
    File(PathBuf),
    Clipboard(rune::ClipboardImage),
}

fn image(source: Source, cache: &rune::ImageCache) -> Loaded {
    let data = match source {
        Source::File(path) => Cow::Owned(read_image(path)?),
        Source::Clipboard(ref image) => Cow::Borrowed(image.png()),
    };
    if data.len() as u64 > MAX_BYTES {
        return Err(BAD_IMAGE);
    }
    if !(data.starts_with(b"\x89PNG\r\n\x1a\n")
        || data.starts_with(&[255, 216, 255])
        || data.starts_with(b"GIF87a")
        || data.starts_with(b"GIF89a")
        || (data.starts_with(b"RIFF") && data.get(8..12) == Some(b"WEBP")))
    {
        return Err("Only PNG, JPEG, GIF or WebP images can be attached.");
    }
    let image = cache.load_scaled_with_limits(
        data.as_ref(),
        64.,
        2.,
        rune::ImageLimits::new().with_max_pixels(16_777_216),
    );
    image.wait().map_err(|_| BAD_IMAGE)?;
    let url = delivery::encode(data.as_ref())?;
    Ok(Picture { image, url })
}
fn attach(s: &mut Desktop, paths: Vec<PathBuf>, tx: &mut Tx) {
    attach_images(s, paths.into_iter().map(Source::File), tx);
}

fn paste(s: &mut Desktop, content: &rune::ClipboardContent, tx: &mut Tx) -> bool {
    if let Some(image) = content.image() {
        attach_images(s, std::iter::once(Source::Clipboard(image.clone())), tx);
    } else {
        let paths: Vec<_> = content
            .files()
            .iter()
            .filter(|path| supported_image(path))
            .take(LIMIT + 1)
            .cloned()
            .collect();
        if paths.is_empty() {
            return false;
        }
        attach(s, paths, tx);
    }
    // Let the editor insert accompanying text, including its normal selection and undo behavior.
    content.text().is_empty()
}

fn attach_images(
    s: &mut Desktop,
    sources: impl ExactSizeIterator<Item = Source> + Send + 'static,
    tx: &mut Tx,
) {
    let Some(d) = s.feedback.draft.as_mut() else {
        return;
    };
    if d.pending.is_some() || d.done || d.ticket.is_some() {
        return;
    }
    let taken = d.images.len() + usize::from(d.capture.is_some());
    let room = LIMIT.saturating_sub(taken);
    d.error = (sources.len() > room).then(|| "You can attach up to 5 images.".to_owned());
    if room == 0 || sources.len() == 0 {
        return;
    }
    let (send, receive) = mpsc::sync_channel(1);
    d.pending = Some(receive);
    std::thread::spawn(move || {
        let cache = rune::ImageCache::new(Arc::new(|| {}));
        let items = sources
            .take(room)
            .map(|source| image(source, &cache))
            .collect();
        let _ = send.send(items);
    });
    tx.wake_after(Duration::from_millis(16));
}
pub fn poll(s: &mut Desktop, tx: &mut Tx) -> bool {
    let Some(d) = s.feedback.draft.as_mut() else {
        return false;
    };
    let Some(receiver) = &d.pending else {
        return false;
    };
    match receiver.try_recv() {
        Ok(results) => {
            for result in results {
                match result {
                    Ok(image) => d.images.push(image),
                    Err(e) => d.fail(e),
                }
            }
        }
        Err(mpsc::TryRecvError::Empty) => {
            tx.wake_after(Duration::from_millis(16));
            return false;
        }
        Err(_) => d.fail(BAD_IMAGE),
    }
    d.pending = None;
    true
}
fn pick(s: &mut Desktop, tx: &mut Tx) {
    let Some(d) = s.feedback.draft.as_mut() else {
        return;
    };
    let token = Arc::new(());
    d.ticket = Some(token.clone());
    tx.open_files(
        rune::FileDialogOptions {
            title: "Choose images".into(),
            ..rune::FileDialogOptions::new().add_to_recent(false)
        },
        move |s: &mut Desktop, result, tx| {
            let Some(d) = s.feedback.draft.as_mut() else {
                return;
            };
            if !d.ticket.as_ref().is_some_and(|t| Arc::ptr_eq(t, &token)) {
                return;
            }
            d.ticket = None;
            match result {
                Ok(Some(paths)) => attach(s, paths, tx),
                Err(_) => d.fail(BAD_IMAGE),
                _ => {}
            }
        },
    );
}

pub fn sidebar(s: &Desktop, p: theme::Palette, rail: bool) -> El {
    static CHAT: rune::Icon = rune::Icon::svg(
        "message-square",
        include_str!("../assets/message-square.svg"),
    );
    let mut button = row()
        .key("nav-feedback")
        .role("button")
        .label("Send feedback")
        .h(32.)
        .items_center()
        .gap(8.)
        .px(8.)
        .radius(8.)
        .hover_fill(p.hover)
        .focusable(true)
        .press_on_return()
        .on_press_tx(open)
        .child(rune::icon(&CHAT, 16.).color(p.secondary_text).a11y_hidden());
    if rail {
        button = button
            .w(32.)
            .help(format!("Send feedback {}", shortcut(s.windows)));
    } else {
        button = button
            .w_full()
            .child(
                label("Send feedback", 14., 400., p.secondary_text)
                    .grow(1.)
                    .min_w(0.)
                    .truncate(),
            )
            .child(label(shortcut(s.windows), 12., 400., p.muted))
    }
    row().w_full().center().child(button)
}

/// The area that was selected, before anything is sent.
fn capture_view(area: &Picture, d: &Draft, p: theme::Palette, k: &rune_kit::Kit) -> El {
    let busy = d.sending || d.capturing;
    let retake = theme::secondary_button(k, "Retake", |b| {
        b.disabled(busy).on_press(delivery::capture)
    });
    let remove = crate::shell::quiet_button(k, "Remove", |b| {
        b.disabled(busy).on_press(|s: &mut Desktop| {
            if let Some(d) = &mut s.feedback.draft {
                d.capture = None;
                d.omit_screenshot = true;
            }
        })
    });
    let note = "Only the area you selected is sent.";
    col()
        .w_full()
        .gap(8.)
        .child(
            el().w_full()
                .h(192.)
                .radius(8.)
                .border(1., p.border)
                .fill(p.sunken)
                .role("image")
                .label("Your capture")
                .key("feedback-capture")
                .pixels_fit(area.image.pixels(), rune::SurfaceFit::Fit),
        )
        .child(
            row()
                .w_full()
                .gap(8.)
                .items_center()
                .child(label(note, 12., 400., p.muted).grow(1.).shrink().wrap())
                .child(retake.key("feedback-retake"))
                .child(remove.key("feedback-remove-capture")),
        )
}

pub fn overlay(s: &Desktop, dark: bool) -> Option<El> {
    let d = s.feedback.draft.as_ref()?;
    let p = theme::Palette::new(dark);
    let mut k = theme::kit(dark);
    k.ty.small_medium = k.ty.ui_medium;
    k.c.text_faint = p.muted;
    let mut body = col().w_full().padding(25.).gap(16.).child(
        text("Send feedback")
            .font(rune::TextStyle::new(18., 600.).mono().lh(28.))
            .role("heading")
            .color(p.foreground),
    );
    let mut footer = row().w_full().gap(8.).justify_end().pt(4.);
    if d.done {
        body = body.child(
            label(
                if s.feedback.service.is_some() {
                    "Thanks. We read every piece of feedback."
                } else {
                    "Desktop only: the feedback was not sent."
                },
                14.,
                400.,
                p.foreground,
            )
            .wrap()
            .role("status")
            .key("feedback-simulated"),
        );
        if s.feedback.service.is_some() && !s.windows {
            let words = "Press ⇧⌘F any time you spot something else.";
            body = body.child(label(words, 14., 400., p.muted).wrap());
        }
        footer = footer
            .child(
                Button::new("Send another")
                    .on_press_tx(|s: &mut Desktop, tx| {
                        if let Some(old) = s.feedback.draft.take() {
                            s.feedback.draft = Some(Draft {
                                email: old.email,
                                omit_versions: old.omit_versions,
                                may_capture: old.may_capture,
                                serial: old.serial,
                                ..Default::default()
                            });
                            tx.focus_when_shown("feedback-message", true);
                        }
                    })
                    .build(&k)
                    .key("feedback-another")
                    .press_on_return(),
            )
            .child(
                Button::new("Done")
                    .variant(ButtonVariant::Contrast)
                    .on_press(close)
                    .build(&k)
                    .key("feedback-done")
                    .autofocus(),
            );
    } else {
        let mut fields = theme::form_fields(&k, p);
        fields.metrics.text_area = Some(rune_kit::TextAreaMetrics {
            style: k.ty.ui,
            padding: 8.,
        });
        let mut ticks = k.clone();
        ticks.radius.sm = 4.;
        ticks.c.border_weak = p.input;
        let message = TextArea::new(&d.message)
            .label("Feedback")
            .placeholder("What happened, and what did you expect?")
            .width(None)
            .rows(5)
            .max_height(64.)
            .on_edit(|s: &mut Desktop| &mut s.feedback.draft.as_mut().unwrap().message)
            .on_input_paste(paste)
            .on_change(|s: &mut Desktop, _| {
                if let Some(d) = &mut s.feedback.draft {
                    limit(&mut d.message)
                }
            })
            .build(&fields)
            .fill(fields.c.bg_base)
            .key("feedback-message")
            .autofocus()
            .w_full()
            .h(64.)
            .px(13.)
            .py(9.)
            .border(1., p.input);
        let kinds = row().child(crate::shell::segmented(
            "feedback-kind",
            "Kind of feedback",
            &[
                ("Something broke", None),
                ("Confusing", None),
                ("Idea", None),
                ("Other", None),
            ],
            d.kind,
            p,
            &k,
            |s, i| {
                if let Some(d) = &mut s.feedback.draft {
                    d.kind = Some(i)
                }
            },
        ));
        let room = d.images.len() + usize::from(d.capture.is_some()) < LIMIT;
        if let Some(area) = &d.capture {
            body = body.child(capture_view(area, d, p, &k));
        }
        body = body
            .child(message)
            .child(
                text("It goes straight to the team. Never include passwords or project contents.")
                    .font(k.ty.ui)
                    .color(p.muted)
                    .wrap(),
            )
            .child(kinds);
        if d.capture.is_none() {
            let tick = Checkbox::new(!d.omit_screenshot && room)
                .icon(k.glyph.check)
                .label("Include a screenshot of this window")
                .disabled(!room)
                .on_toggle(|s: &mut Desktop| {
                    if let Some(d) = &mut s.feedback.draft {
                        d.omit_screenshot = !d.omit_screenshot
                    }
                })
                .build(&ticks)
                .gap(8.)
                .h(20.)
                .key("feedback-screenshot");
            let mut line = row().gap(16.).items_center().flex_wrap().child(tick);
            if s.feedback.service.is_some() && !s.windows && d.may_capture {
                let button = crate::shell::quiet_button(&k, "Capture an area…", |b| {
                    b.disabled(d.sending || d.capturing || !room)
                        .on_press(delivery::capture)
                });
                line = line.child(button.key("feedback-area"));
            }
            body = body.child(line);
        }
        if !s.windows && !d.may_capture {
            body=body.child(text("To capture other apps with ⇧⌘F, allow Catalyst in System Settings › Privacy & Security › Screen Recording.").font(k.ty.small).color(p.muted).wrap());
        }
        let mut files = col().w_full().gap(8.);
        if !d.images.is_empty() {
            let mut list = row()
                .gap(8.)
                .flex_wrap()
                .role("list")
                .label("Attached images");
            for (i, img) in d.images.iter().enumerate() {
                list = list.child(
                    el().size(64., 64.)
                        .key(format!("feedback-thumbnail-{i}"))
                        .role("listitem")
                        .padding(1.)
                        .radius(8.)
                        .border(1., p.border)
                        .fill(p.sunken)
                        .child(
                            el().size(62., 62.)
                                .role("image")
                                .label(format!("Attached image {}", i + 1))
                                .radius(7.)
                                .pixels_fit(img.image.pixels(), rune::SurfaceFit::Fit),
                        )
                        .child(
                            row()
                                .absolute(35., 5.)
                                .size(24., 24.)
                                .radius(12.)
                                .fill(p.sunken)
                                .hover_fill(p.control_hover)
                                .focus_ring(2., 0., p.ring)
                                .center()
                                .role("button")
                                .label(format!("Remove image {}", i + 1))
                                .key(format!("remove-image-{i}"))
                                .focusable(true)
                                .press_on_return()
                                .on_press(move |s: &mut Desktop| {
                                    if let Some(d) = &mut s.feedback.draft
                                        && i < d.images.len()
                                    {
                                        d.images.remove(i);
                                    }
                                })
                                .child(
                                    rune::icon(&rune_kit::glyphs::CLOSE, 14.)
                                        .color(p.muted)
                                        .a11y_hidden(),
                                ),
                        ),
                );
            }
            files = files.child(list)
        }
        body = body
            .child(
                files.child(
                    row().child(
                        theme::secondary_button(&k, "Attach image…", |b| {
                            b.disabled(!room || d.pending.is_some() || d.ticket.is_some())
                                .on_press_tx(pick)
                        })
                        .key("feedback-attach"),
                    ),
                ),
            )
            .child(
                Checkbox::new(!d.omit_versions)
                    .icon(k.glyph.check)
                    .label(if s.windows {
                        "Include Catalyst version"
                    } else {
                        "Include Catalyst and macOS versions"
                    })
                    .on_toggle(|s: &mut Desktop| {
                        if let Some(d) = &mut s.feedback.draft {
                            d.omit_versions = !d.omit_versions
                        }
                    })
                    .build(&ticks)
                    .gap(8.)
                    .h(20.)
                    .key("feedback-versions"),
            )
            .child(
                col()
                    .w_full()
                    .gap(6.)
                    .child(label("Email (optional)", 14., 500., p.foreground).h(20.))
                    .child(
                        TextInput::new(&d.email)
                            .label("Email (optional)")
                            .placeholder("So we can reply")
                            .width(None)
                            .height(36.)
                            .on_edit(|s: &mut Desktop| {
                                &mut s.feedback.draft.as_mut().unwrap().email
                            })
                            .build(&fields)
                            .fill(fields.c.bg_base)
                            .w_full()
                            .border(1., p.input)
                            .key("feedback-email"),
                    ),
            );
        if let Some(error) = d.error.clone() {
            body = body.child(label(error, 14., 400., p.danger.fg).role("alert").wrap())
        }
        footer = footer
            .child(
                theme::secondary_button(&k, "Cancel", |b| b.disabled(d.sending).on_press(close))
                    .press_on_return()
                    .size(81., 36.)
                    .key("feedback-cancel"),
            )
            .child(
                Button::new(if d.sending { "Sending…" } else { "Send" })
                    .variant(ButtonVariant::Contrast)
                    .disabled(d.message.text.trim().is_empty() || d.pending.is_some() || d.sending)
                    .on_press_tx(submit)
                    .build(&k)
                    .key("feedback-send")
                    .press_on_return()
                    .size(if d.sending { 98. } else { 66. }, 36.)
                    .help(if s.feedback.service.is_none() {
                        "Preview only. Nothing is sent."
                    } else if s.windows {
                        "Ctrl+Enter"
                    } else {
                        "⌘↩"
                    }),
            );
    }
    let panel = col()
        .key("feedback-dialog")
        .role("dialog")
        .label("Send feedback")
        .modal_trap()
        .focus_return("nav-feedback")
        .w_full()
        .max_w(480.)
        .min_h(0.)
        .shrink()
        .radius(16.)
        .fill(p.card)
        .border(1., p.border)
        .scroll(rune::ScrollSpec {
            stick_bottom: false,
        })
        .on_drop_files(|s: &mut Desktop, paths, tx| attach(s, paths.to_owned(), tx))
        .child(body.child(footer));
    Some(crate::shell::dialog_layer(panel, p))
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn message_limit_counts_utf16_without_cutting_emoji() {
        let mut value = TextEdit::new(format!("{}😀", "a".repeat(4999)));
        limit(&mut value);
        assert_eq!(value.text.len(), 4999);
        let mut full = TextEdit::new("😀".repeat(2501));
        limit(&mut full);
        assert_eq!(full.text.chars().count(), 2500);
    }
    fn wait_for_images(rt: &mut rune::Runtime<Desktop>) {
        let deadline = std::time::Instant::now() + std::time::Duration::from_secs(5);
        while rt.state.feedback.draft.as_ref().unwrap().pending.is_some() {
            assert!(std::time::Instant::now() < deadline);
            rt.update(|s, tx| {
                poll(s, tx);
            });
            std::thread::yield_now();
        }
        rt.frame(0.);
        rt.settle_all();
        rt.frame(0.);
    }

    #[test]
    fn message_paste_attaches_images_and_keeps_plain_text() {
        let png = include_bytes!("../../desktop/src-tauri/icons/128x128.png");
        let image = rune::ClipboardImage::from_png(png.as_slice()).unwrap();
        let mut s = Desktop::default();
        s.feedback.enabled = true;
        let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
        rt.update(open);
        rt.frame(0.);
        rt.paste_content(rune::ClipboardContent::new("copied words").with_image(image.clone()));
        rt.frame(0.);
        wait_for_images(&mut rt);
        let d = rt.state.feedback.draft.as_ref().unwrap();
        assert_eq!(d.message.text, "copied words");
        assert_eq!(d.images.len(), 1);
        assert!(rt.find("remove-image-0").is_some());
        let [_, top, w, h] = rt.presented("feedback-thumbnail-0").unwrap().0;
        assert_eq!([w, h], [64., 64.]);
        assert_eq!(rt.presented("feedback-attach").unwrap().0[1] - top - h, 8.);

        let file = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("../desktop/src-tauri/icons/128x128.png");
        rt.paste_content(
            rune::ClipboardContent::new("")
                .with_image(image)
                .with_files([file.clone()]),
        );
        rt.frame(0.);
        wait_for_images(&mut rt);
        let d = rt.state.feedback.draft.as_ref().unwrap();
        assert_eq!(d.message.text, "copied words");
        assert_eq!(d.images.len(), 2);

        rt.paste_content(
            rune::ClipboardContent::new("").with_files([file.with_file_name("icon.icns"), file]),
        );
        rt.frame(0.);
        wait_for_images(&mut rt);
        let d = rt.state.feedback.draft.as_ref().unwrap();
        assert_eq!(d.images.len(), 3);
        assert_eq!(d.error, None);
    }

    #[test]
    fn only_selected_raster_images_are_decoded_and_cancel_drops_results() {
        let png = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("../desktop/src-tauri/icons/32x32.png");
        let cache = rune::ImageCache::new(Arc::new(|| {}));
        assert!(image(Source::File(png.clone()), &cache).is_ok());
        assert!(image(Source::File(png.with_file_name("icon.icns")), &cache).is_err());
        let mut s = Desktop::default();
        s.feedback.enabled = true;
        let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
        rt.update(open);
        rt.frame(0.);
        rt.update(|s, tx| attach(s, vec![png.clone(); 6], tx));
        wait_for_images(&mut rt);
        let d = rt.state.feedback.draft.as_ref().unwrap();
        assert_eq!(d.images.len(), 5);
        assert_eq!(d.error.as_deref(), Some("You can attach up to 5 images."));
        let (x, y) = rt.find("remove-image-0").unwrap();
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
        assert_eq!(rt.state.feedback.draft.as_ref().unwrap().images.len(), 4);
        rt.update(|s, tx| {
            attach(s, vec![png], tx);
            close(s);
            open(s, tx);
        });
        rt.frame(0.);
        let d = rt.state.feedback.draft.as_ref().unwrap();
        assert!(d.images.is_empty() && d.pending.is_none());
    }
}
