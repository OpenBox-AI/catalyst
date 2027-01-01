//! A recording stays local. Only the chosen stills enter the draft.
use super::*;
use rune_kit::TextInput;

const BAD_TIME: &str = "Enter a time within the recording using up to two decimal places.";
const DUPLICATE: &str = "That time is already shown. Select the frame below.";

pub(super) struct Still {
    at: u32,
    item: Item,
    selected: bool,
}
pub(super) struct Picker {
    path: PathBuf,
    duration: f64,
    time: TextEdit,
    frames: Vec<Still>,
    alive: Arc<()>,
}

pub(super) fn recording(path: &Path) -> bool {
    path.extension().and_then(|e| e.to_str()).is_some_and(|e| {
        matches!(
            e.to_ascii_lowercase().as_str(),
            "mp4" | "mov" | "m4v" | "webm" | "avi" | "mkv" | "mpeg" | "mpg" | "ogv"
        )
    })
}
fn still(path: &Path, at: u32) -> Result<Still> {
    let seconds = f64::from(at) / 100.;
    let name = format!("{} at {seconds:.2}s.jpg", eligible(path)?);
    if name.len() > 256 {
        return Err("Files can’t be empty, and names must be shorter.");
    }
    let item = media::capture(video::frame(path, seconds)?, name, 26000)?;
    Ok(Still {
        at,
        item,
        selected: true,
    })
}
pub(super) fn begin(a: &mut Selection, path: PathBuf, tx: &mut Tx) {
    let alive = Arc::new(());
    let token = Arc::downgrade(&alive);
    a.picker = Some(Picker {
        path: path.clone(),
        duration: 0.,
        time: TextEdit::new(""),
        frames: Vec::new(),
        alive,
    });
    a.start_stream(tx, move |send| {
        let length = video::duration(&path)?;
        let emit = |frame| {
            send.send(Ok(SelectionResult::Suggested(length, frame)))
                .map_err(|_| FAILED)
        };
        emit(None)?;
        let mut last = None;
        for fraction in [0.1, 0.5, 0.9] {
            if token.upgrade().is_none() {
                return Err(FAILED);
            }
            let at = (length * fraction * 100.).floor() as u32;
            if last == Some(at) {
                continue;
            }
            last = Some(at);
            emit(Some(still(&path, at)?))?;
        }
        Ok(SelectionResult::Frames(length, Vec::new()))
    })
}
pub(super) fn suggested(a: &mut Selection, duration: f64, frame: Option<Still>) {
    if let Some(picker) = a.picker.as_mut() {
        picker.duration = duration;
        picker.frames.extend(frame);
    }
}
pub(super) fn receive(a: &mut Selection, duration: f64, frames: Vec<Still>) {
    if let Some(picker) = a.picker.as_mut() {
        picker.duration = duration;
        let manual = !frames.is_empty();
        picker.frames.extend(frames);
        picker.frames.sort_by_key(|f| f.at);
        if manual {
            picker.time = TextEdit::new("");
        }
    }
}
fn parse_time(text: &str, duration: f64) -> Result<u32> {
    let seconds = text.trim().parse::<f64>().map_err(|_| BAD_TIME)?;
    let at = (seconds * 100.).round();
    if !seconds.is_finite() || seconds < 0. || seconds >= duration || at / 100. != seconds {
        return Err(BAD_TIME);
    }
    Ok(at as u32)
}
fn preview(s: &mut Desktop, tx: &mut Tx) {
    let a = &mut s.workspace.draft.attachments;
    let Some(picker) = &a.picker else { return };
    if a.pending.is_some() || picker.frames.len() >= 8 {
        return;
    }
    let length = picker.duration;
    let at = match parse_time(&picker.time.text, length) {
        Ok(at) => at,
        Err(e) => {
            a.error = Some(e);
            return;
        }
    };
    if picker.frames.iter().any(|f| f.at == at) {
        a.error = Some(DUPLICATE);
        return;
    }
    let path = picker.path.clone();
    let token = Arc::downgrade(&picker.alive);
    a.start(tx, move || {
        if token.upgrade().is_none() {
            return Err(FAILED);
        }
        Ok(SelectionResult::Frames(length, vec![still(&path, at)?]))
    });
}
fn cancel(s: &mut Desktop, tx: &mut Tx) {
    let a = &mut s.workspace.draft.attachments;
    a.picker = None;
    a.pending = None;
    a.error = None;
    tx.focus_when_shown("new-chat-message", true);
}
fn add(s: &mut Desktop, tx: &mut Tx) {
    let draft = &mut s.workspace.draft;
    let a = &mut draft.attachments;
    if a.pending.is_some() {
        return;
    }
    let Some(picker) = a.picker.take() else {
        return;
    };
    let items: Vec<_> = picker
        .frames
        .into_iter()
        .filter(|f| f.selected)
        .map(|f| f.item)
        .collect();
    a.error = a
        .finish(SelectionResult::Items(items), &draft.text.text)
        .err();
    tx.focus_when_shown("new-chat-message", true);
}
pub(crate) fn video_dialog(s: &Desktop, p: Palette, k: &Kit) -> Option<El> {
    let draft = &s.workspace.draft;
    let a = &draft.attachments;
    let picker = a.picker.as_ref()?;
    if !draft.active || s.in_setup || s.closed {
        return None;
    }
    let busy = a.pending.is_some();
    let name = eligible(&picker.path).ok()?;
    let chosen: Vec<_> = picker
        .frames
        .iter()
        .filter(|f| f.selected)
        .map(|f| &f.item)
        .collect();
    let invalid = validate(&chosen, "").err();
    let title = "Choose video frames";
    let close = row()
        .key("close-video")
        .role("button")
        .label("Close")
        .focusable(true)
        .press_on_return()
        .on_press_tx(cancel)
        .size(24., 24.)
        .center()
        .radius(4.)
        .hover_fill(p.hover)
        .focus_ring(2., 0., p.ring)
        .child(label("×", 20., 400., p.muted));
    let header = row()
        .w_full()
        .items_center()
        .child(
            text(title)
                .font(TextStyle::new(18., 600.).family(rune::Family::Mono).lh(20.))
                .color(p.foreground)
                .role("heading")
                .grow(1.),
        )
        .child(close);
    let mut content=col().w_full().padding(25.).gap(16.)
        .child(col().w_full().gap(6.).child(header)
        .child(text("Previewed on this device. When you send your message, your coding agent receives only the selected images with the filename and timestamps. The recording, its audio and everything between the frames aren’t sent.").font(TextStyle::new(14.,400.).lh(20.)).color(p.muted).wrap()))
        .child(label(if picker.duration>0.{format!("{name} · {:.2} s",picker.duration)}else{name.to_string()},14.,500.,p.foreground).wrap_anywhere());
    if picker.duration > 0. {
        let time = TextInput::new(&picker.time)
            .label("Time in seconds")
            .width(None)
            .on_edit(|s: &mut Desktop| {
                &mut s
                    .workspace
                    .draft
                    .attachments
                    .picker
                    .as_mut()
                    .expect("frame picker")
                    .time
            })
            .on_change(|s: &mut Desktop, _| s.workspace.draft.attachments.error = None)
            .on_submit(preview)
            .build(k)
            .w_full()
            .h(36.)
            .fill(crate::theme::control_on_card(k))
            .border(1., p.input)
            .radius(8.)
            .key("frame-time");
        content = content.child(
            row()
                .w_full()
                .gap(8.)
                .items_end()
                .child(
                    col()
                        .grow(1.)
                        .min_w(0.)
                        .gap(2.)
                        .child(label("Time in seconds", 14., 500., p.foreground))
                        .child(time),
                )
                .child(
                    Button::new("Preview frame")
                        .variant(ButtonVariant::Outline)
                        .disabled(busy || picker.frames.len() >= 8 || picker.time.text.is_empty())
                        .on_press_tx(preview)
                        .build(k)
                        .fill(crate::theme::control_on_card(k))
                        .border(1., p.input)
                        .key("preview-frame")
                        .press_on_return(),
                ),
        );
        let mut grid = row()
            .w_full()
            .gap(8.)
            .flex_wrap()
            .role("group")
            .label("Frames in time order");
        for frame in &picker.frames {
            let at = frame.at;
            let time = format!("{:.2} s", f64::from(at) / 100.);
            let entry = col()
                .w(169.)
                .padding(5.)
                .gap(4.)
                .items_center()
                .radius(8.)
                .fill(if frame.selected {
                    p.control_hover
                } else {
                    p.card
                })
                .border(1., if frame.selected { p.primary } else { p.border })
                .role("button")
                .label(format!("Frame at {time}"))
                .key(format!("select-frame-{at}"))
                .focusable(true)
                .press_on_return()
                .checked(frame.selected)
                .focus_ring(2., 0., p.ring)
                .on_press(move |s: &mut Desktop| {
                    if let Some(picker) = &mut s.workspace.draft.attachments.picker
                        && let Some(f) = picker.frames.iter_mut().find(|f| f.at == at)
                    {
                        f.selected = !f.selected;
                    }
                })
                .child(
                    el().size(159., 90.)
                        .fill(p.sunken)
                        .radius(4.)
                        .pixels_fit(frame.item.preview.as_ref().unwrap(), rune::SurfaceFit::Fit),
                )
                .child(label(
                    if frame.selected {
                        format!("✓ {time}")
                    } else {
                        time.clone()
                    },
                    14.,
                    500.,
                    p.foreground,
                ));
            let remove = Button::new("Remove")
                .variant(ButtonVariant::Ghost)
                .on_press(move |s: &mut Desktop| {
                    if let Some(picker) = &mut s.workspace.draft.attachments.picker {
                        picker.frames.retain(|f| f.at != at)
                    }
                })
                .build(k)
                .h(32.)
                .label(format!("Remove frame at {time}"))
                .key(format!("remove-frame-{at}"))
                .press_on_return();
            grid = grid.child(col().items_center().child(entry).child(remove))
        }
        content = content.child(grid);
    }
    let status = if busy {
        "Preparing local previews…".to_owned()
    } else if picker.frames.len() == 8 {
        "Remove a preview to choose another time.".to_owned()
    } else {
        format!(
            "{} {} selected",
            chosen.len(),
            if chosen.len() == 1 { "frame" } else { "frames" }
        )
    };
    content = content.child(label(status, 14., 400., p.muted).role("status"));
    if let Some(error) = a.error.or(invalid) {
        content = content.child(label(error, 14., 400., p.error_ink).role("alert").wrap())
    }
    content = content.child(
        row()
            .w_full()
            .justify_end()
            .gap(8.)
            .child(
                Button::new("Cancel")
                    .variant(ButtonVariant::Outline)
                    .on_press_tx(cancel)
                    .build(k)
                    .fill(crate::theme::control_on_card(k))
                    .border(1., p.input)
                    .key("cancel-video")
                    .press_on_return(),
            )
            .child(
                Button::new("Add to draft")
                    .variant(ButtonVariant::Contrast)
                    .disabled(busy || chosen.is_empty() || invalid.is_some())
                    .on_press_tx(add)
                    .build(k)
                    .key("add-frames")
                    .press_on_return(),
            ),
    );
    let panel = col()
        .w(576.)
        .min_h(0.)
        .shrink()
        .radius(14.)
        .border(1., p.border)
        .fill(p.card)
        .role("dialog")
        .label(title)
        .key("video-picker")
        .modal_tx(true, cancel)
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .child(content);
    Some(
        col()
            .absolute(0., 0.)
            .w_full()
            .h_full()
            .center()
            .fill(p.scrim)
            .py(24.)
            .child(panel),
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn timestamps_are_in_range_and_precise_to_hundredths() {
        for invalid in ["", "-1", "NaN", "inf", "1.999", "2.00"] {
            assert!(parse_time(invalid, 2.).is_err())
        }
        assert_eq!(parse_time("0.29", 2.), Ok(29));
    }
}
