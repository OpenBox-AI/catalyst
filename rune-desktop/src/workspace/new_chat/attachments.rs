use super::*;
use rune_argv::workspace::LocalAttachment;
mod folder;
mod frames;
pub(crate) use frames::video_dialog;
mod media;
mod video;
use std::{
    fs::{self, OpenOptions},
    io::Read,
    path::{Path, PathBuf},
    sync::{
        Arc,
        mpsc::{self, Receiver, TryRecvError},
    },
    time::Duration,
};

const LIMIT: usize = 65536;
const UNREADABLE: &str = "Choose a regular UTF-8 text file up to 64 KiB.";
const EXCLUDED: &str = "Hidden, sensitive or empty files can’t be attached.";
const REFERENCE: &str = "Couldn’t verify that project file or line range. Check the path.";
const LARGE: &str = "The message is too large. Remove an attachment or select a smaller area.";
const FAILED: &str = "Couldn’t open this selection. Please try again.";
type Result<T> = std::result::Result<T, &'static str>;

#[derive(serde::Serialize)]
#[serde(transparent)]
struct Item {
    payload: LocalAttachment,
    #[serde(skip)]
    expanded: bool,
    #[serde(skip)]
    preview: Option<rune::Pixels>,
}

enum SelectionResult {
    Items(Vec<Item>),
    Frames(f64, Vec<frames::Still>),
    Suggested(f64, Option<frames::Still>),
    Folder(Vec<PathBuf>, usize),
}

#[derive(Default)]
pub(super) struct Selection {
    items: Vec<Item>,
    picker: Option<frames::Picker>,
    literal: bool,
    error: Option<&'static str>,
    folder: Option<(Vec<PathBuf>, usize)>,
    folder_root: Option<PathBuf>,
    dialog: Option<Arc<()>>,
    pending: Option<Receiver<Result<SelectionResult>>>,
    /// A linked file the chat's host is reading.
    reading: Option<Arc<()>>,
}
#[cfg(test)]
impl crate::workspace::State {
    pub(crate) fn staged_attachments(&self) -> serde_json::Value {
        serde_json::to_value(&self.draft.attachments.items).unwrap()
    }
    pub(crate) fn preparing_attachments(&self) -> bool {
        self.draft.attachments.pending.is_some()
    }
}
impl Draft {
    pub(in crate::workspace) fn reset_literal(&mut self) {
        self.attachments.literal = false;
    }
    pub(in crate::workspace) fn reference(&self) -> Option<&str> {
        if self.attachments.literal {
            return None;
        }
        self.text
            .text
            .split(|c: char| c == '\u{feff}' || (c.is_whitespace() && c != '\u{85}'))
            .find(|word| mention(word))
    }
    pub(in crate::workspace) fn preparing(&self) -> bool {
        let a = &self.attachments;
        a.pending.is_some()
            || a.reading.is_some()
            || a.dialog.is_some()
            || a.picker.is_some()
            || a.folder.is_some()
    }
    pub fn cancel_selection(&mut self) {
        self.project_picker.cancel();
        let a = &mut self.attachments;
        a.dialog = None;
        a.pending = None;
        a.reading = None;
        a.picker = None;
        a.folder = None;
        a.folder_root = None;
        a.error = None;
        for item in &mut a.items {
            item.expanded = false;
        }
    }
    pub(super) fn empty(&self) -> bool {
        self.text.text.is_empty() && self.attachments.items.is_empty()
    }
}

fn eligible(path: &Path) -> Result<&str> {
    let name = path.file_name().and_then(|s| s.to_str()).ok_or(EXCLUDED)?;
    let n = name.to_ascii_lowercase();
    if name.len() > 256
        || name.chars().any(char::is_control)
        || n.starts_with(['.', '@'])
        || matches!(
            n.as_str(),
            "node_modules" | "target" | "dist" | "build" | "credentials"
        )
        || ["id_rsa", "id_ed25519", "credentials."]
            .iter()
            .any(|prefix| n.starts_with(prefix))
        || [".pem", ".key", ".p12", ".pfx", ".keystore"]
            .iter()
            .any(|ext| n.ends_with(ext))
    {
        return Err(EXCLUDED);
    }
    Ok(name)
}

fn regular(path: &Path) -> Result<()> {
    regular_limit(path, LIMIT as u64)
}
fn regular_limit(path: &Path, limit: u64) -> Result<()> {
    let metadata = fs::symlink_metadata(path).map_err(|_| UNREADABLE)?;
    #[cfg(windows)]
    {
        use std::os::windows::fs::MetadataExt;
        if metadata.file_attributes() & 0x402 != 0 {
            return Err(EXCLUDED);
        }
    }
    if !metadata.is_file() || metadata.len() > limit {
        return Err(UNREADABLE);
    }
    if metadata.len() == 0 {
        return Err(EXCLUDED);
    }
    Ok(())
}

fn read(path: PathBuf) -> Result<Item> {
    let name = eligible(&path)?.to_owned();
    read_named(path, name)
}

fn read_named(path: PathBuf, name: String) -> Result<Item> {
    let format = media::image_type(&path)?;
    let limit = if format.is_some() {
        media::IMAGE_LIMIT
    } else {
        LIMIT as u64
    };
    regular_limit(&path, limit)?;
    let mut options = OpenOptions::new();
    options.read(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        options.custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK);
    }
    #[cfg(windows)]
    {
        use std::os::windows::fs::OpenOptionsExt;
        options.custom_flags(0x00200000); // FILE_FLAG_OPEN_REPARSE_POINT
    }
    let file = options.open(path).map_err(|_| UNREADABLE)?;
    if !file.metadata().map_err(|_| UNREADABLE)?.is_file() {
        return Err(UNREADABLE);
    }
    if let Some(format) = format {
        let mut bytes = Vec::new();
        file.take(limit + 1)
            .read_to_end(&mut bytes)
            .map_err(|_| FAILED)?;
        if bytes.len() as u64 > limit {
            return Err("File too large. Select a shorter clip, smaller image or text excerpt.");
        }
        return media::decode(bytes, format, name);
    }
    let mut data = String::new();
    file.take(LIMIT as u64 + 1)
        .read_to_string(&mut data)
        .map_err(|_| UNREADABLE)?;
    if data.len() > LIMIT || data.contains('\0') || data.trim().is_empty() {
        return Err(UNREADABLE);
    }
    Ok(Item {
        payload: LocalAttachment::prepare(name, "text/plain", data).ok_or(EXCLUDED)?,
        expanded: false,
        preview: None,
    })
}

fn validate(all: &[&Item], message: &str) -> Result<()> {
    if all.len() > 8 {
        return Err("Attach up to eight items at a time.");
    }
    if message.len() > LIMIT {
        return Err("Shorten the message to 64 KiB or less.");
    }
    if all.iter().map(|i| i.payload.payload_size()).sum::<usize>() > 88 * 1024
        || serde_json::to_vec(&serde_json::json!({"attachments":all,"text":message}))
            .map_err(|_| FAILED)?
            .len()
            > 127 * 1024
    {
        return Err(LARGE);
    }
    Ok(())
}
impl Selection {
    fn start(
        &mut self,
        tx: &mut Tx,
        task: impl FnOnce() -> Result<SelectionResult> + Send + 'static,
    ) {
        self.start_stream(tx, move |_| task());
    }
    fn start_stream(
        &mut self,
        tx: &mut Tx,
        task: impl FnOnce(&mpsc::SyncSender<Result<SelectionResult>>) -> Result<SelectionResult>
        + Send
        + 'static,
    ) {
        let (send, recv) = mpsc::sync_channel(1);
        self.folder = None;
        self.error = None;
        if std::thread::Builder::new()
            .spawn(move || {
                let _ = send.send(task(&send));
            })
            .is_err()
        {
            self.error = Some(FAILED);
            return;
        }
        self.pending = Some(recv);
        tx.wake_after(Duration::from_millis(16));
    }
    fn load(&mut self, paths: Vec<PathBuf>, tx: &mut Tx) {
        if paths.len() > 8 - self.items.len() {
            self.error = Some("Choose up to eight items per message.");
            return;
        }
        if paths.iter().any(|path| frames::recording(path)) {
            if paths.len() != 1 || eligible(&paths[0]).is_err() {
                self.error = Some("Choose a single recording up to 256 MiB.");
                return;
            }
            frames::begin(self, paths.into_iter().next().unwrap(), tx);
            return;
        }
        self.start(tx, move || {
            paths
                .into_iter()
                .map(read)
                .collect::<Result<_>>()
                .map(SelectionResult::Items)
        });
    }
    fn finish(&mut self, result: SelectionResult, message: &str) -> Result<()> {
        match result {
            SelectionResult::Suggested(duration, frame) => frames::suggested(self, duration, frame),
            SelectionResult::Frames(duration, frames) => frames::receive(self, duration, frames),
            SelectionResult::Folder(paths, skipped) => self.folder = Some((paths, skipped)),
            SelectionResult::Items(add) => {
                let all: Vec<_> = self.items.iter().chain(&add).collect();
                validate(&all, message)?;
                self.items.extend(add);
            }
        }
        Ok(())
    }
}

pub fn poll_attachments(s: &mut Desktop, tx: &mut Tx) -> bool {
    let draft = &mut s.workspace.draft;
    let a = &mut draft.attachments;
    let Some(recv) = &a.pending else {
        return false;
    };
    let result = match recv.try_recv() {
        Err(TryRecvError::Empty) => {
            tx.wake_after(Duration::from_millis(16));
            return false;
        }
        Err(TryRecvError::Disconnected) => Err(FAILED),
        Ok(result) => result,
    };
    if matches!(&result, Ok(SelectionResult::Suggested(..))) {
        tx.wake_after(Duration::from_millis(16));
    } else {
        a.pending = None;
    }
    a.error = result.and_then(|r| a.finish(r, &draft.text.text)).err();
    true
}

pub(super) fn drop_files(s: &mut Desktop, paths: &[PathBuf], tx: &mut Tx) {
    let draft = &mut s.workspace.draft;
    if !draft.preparing() && !paths.is_empty() {
        draft.attachments.load(paths.to_vec(), tx)
    }
}

// A copied file may also carry a preview bitmap and a fallback path string.
// Stage only the file list when present. Ordinary text goes to the editor.
pub(super) fn paste(s: &mut Desktop, content: &rune::ClipboardContent, tx: &mut Tx) -> bool {
    if !content.files().is_empty() {
        drop_files(s, content.files(), tx);
        return true;
    }
    let Some(image) = content.image() else {
        return false;
    };
    if s.workspace.draft.preparing() {
        return true;
    }
    let a = &mut s.workspace.draft.attachments;
    if a.items.len() >= 8 {
        a.error = Some("Choose up to eight items per message.");
    } else if image.png().len() as u64 > media::IMAGE_LIMIT {
        a.error = Some("File too large. Select a shorter clip, smaller image or text excerpt.");
    } else {
        let image = image.clone();
        a.start(tx, move || {
            let item = media::decode(
                image.png().to_vec(),
                image::ImageFormat::Png,
                "image.png".into(),
            )?;
            Ok(SelectionResult::Items(vec![item]))
        });
    }
    true
}
fn choose(s: &mut Desktop, tx: &mut Tx, folder: bool) {
    if s.workspace.draft.preparing() {
        return;
    }
    let a = &mut s.workspace.draft.attachments;
    let ticket = Arc::new(());
    a.dialog = Some(ticket.clone());
    a.error = None;
    let options = rune::FileDialogOptions {
        title: if folder {
            "Select files from folder"
        } else {
            "Attach files"
        }
        .into(),
        ..rune::FileDialogOptions::new().add_to_recent(false)
    };
    let answer = move |s: &mut Desktop, result: rune::FileDialogFilesResult, tx: &mut Tx| {
        let a = &mut s.workspace.draft.attachments;
        if !a.dialog.as_ref().is_some_and(|t| Arc::ptr_eq(t, &ticket)) {
            return;
        }
        a.dialog = None;
        match result {
            Ok(Some(mut paths)) if folder => {
                if let Some(path) = paths.pop() {
                    a.folder_root = Some(path.clone());
                    a.start(tx, move || folder::list(path));
                }
            }
            Ok(Some(paths)) => a.load(paths, tx),
            Ok(None) => {}
            Err(_) => a.error = Some(FAILED),
        }
    };
    if folder {
        tx.open_folder(options, move |s: &mut Desktop, result, tx| {
            answer(s, result.map(|p| p.map(|path| vec![path])), tx)
        });
    } else {
        tx.open_files(options, answer);
    }
}

pub(super) fn picker(draft: &Draft, p: Palette, folder: bool) -> El {
    let (key, name, icon) = if folder {
        (
            "draft-folder",
            "Select files from folder",
            crate::branding::lucide_icon("folder"),
        )
    } else {
        ("draft-attach", "Attach files", &ATTACH)
    };
    let busy = draft.preparing();
    trigger(p)
        .px(0.)
        .size(32., 32.)
        .center()
        .key(key)
        .role("button")
        .label(name)
        .help(name)
        .focusable(!busy)
        .press_on_return()
        .disabled(busy)
        .opacity(if busy { 0.55 } else { 1. })
        .on_press_tx(move |s: &mut Desktop, tx| choose(s, tx, folder))
        .child(rune::icon(icon, 16.).color(p.muted).a11y_hidden())
}

fn mention(word: &str) -> bool {
    let Some(rest) = word.strip_prefix('@') else {
        return false;
    };
    let (name, range) = rest
        .split_once(':')
        .map_or((rest, None), |(n, r)| (n, Some(r)));
    let digits = |s: &str| !s.is_empty() && s.bytes().all(|b| b.is_ascii_digit());
    !name.is_empty()
        && !name.contains('@')
        && range.is_none_or(|r| match r.split_once('-') {
            Some((start, end)) => digits(start) && digits(end),
            None => digits(r),
        })
}

fn chips(a: &Selection, sent: Option<usize>, p: Palette) -> El {
    let prefix = sent.map_or_else(|| "draft".to_owned(), |index| format!("turn-files-{index}"));
    let mut chips = row().w_full().items_start().flex_wrap().gap(8.);
    for (i, item) in a.items.iter().enumerate() {
        let mut review = bar(
            format!("{prefix}-review-{i}"),
            item.payload.name().to_owned(),
            p,
            move |s| {
                let draft = &mut s.workspace.draft;
                let draft = if let Some(index) = sent {
                    let Some(sent) = conversation::sent_mut(s, index) else {
                        return;
                    };
                    sent
                } else {
                    draft
                };
                if let Some(item) = draft.attachments.items.get_mut(i) {
                    item.expanded = !item.expanded;
                }
            },
        )
        .expanded(item.expanded)
        .px(12.)
        .h(if item.preview.is_some() { 38. } else { 28. })
        .gap(8.)
        .min_w(0.)
        .shrink()
        .child(crate::branding::lucide("chevron-down", 14., p.foreground));
        if let Some(image) = &item.preview {
            review = review.child(
                el().key(format!("{prefix}-thumbnail-{i}"))
                    .size(36., 36.)
                    .mr(4.)
                    .radius(4.)
                    .pixels_fit(image, rune::SurfaceFit::Fit)
                    .a11y_hidden(),
            )
        }
        let review = review.child(
            label(item.payload.name().to_owned(), 14., 500., p.foreground)
                .shrink()
                .min_w(0.)
                .truncate(),
        );
        let remove = bar(
            format!("draft-remove-{i}"),
            format!("Remove {}", item.payload.name()),
            p,
            move |s| {
                let a = &mut s.workspace.draft.attachments;
                if i < a.items.len() {
                    a.items.remove(i);
                    a.error = None;
                }
            },
        )
        .size(32., 32.)
        .center()
        .child(crate::branding::lucide("x", 16., p.foreground));
        let mut detail = col().min_w(0.).shrink().items_start().child(review);
        if item.expanded
            && let Some(image) = &item.preview
        {
            detail = detail.child(
                el().key(format!("{prefix}-image-{i}"))
                    .w((image.size().0 as f32).min(400.))
                    .h((image.size().1 as f32).min(160.))
                    .role("image")
                    .label(item.payload.name().to_owned())
                    .pixels_fit(image, rune::SurfaceFit::Fit),
            );
        } else if item.expanded {
            detail = detail.child(
                col()
                    .key(format!("{prefix}-contents-{i}"))
                    .max_w(400.)
                    .max_h(160.)
                    .padding(8.)
                    .radius(6.)
                    .fill(p.sunken)
                    .scroll(ScrollSpec {
                        stick_bottom: false,
                    })
                    .child(
                        text(item.payload.data().to_owned())
                            .font(TextStyle::new(12., 400.).family(rune::Family::Mono).lh(18.))
                            .color(p.foreground)
                            .w_full()
                            .wrap_anywhere(),
                    ),
            );
        }
        chips = chips.child(
            row()
                .items_start()
                .min_w(0.)
                .shrink()
                .gap(4.)
                .padding(4.)
                .radius(8.)
                .border(1., p.border)
                .fill(p.card)
                .child(detail)
                .child(
                    if sent.is_none()
                        && a.pending.is_none()
                        && a.folder.is_none()
                        && a.picker.is_none()
                    {
                        remove
                    } else {
                        el()
                    },
                ),
        );
    }
    chips
}
impl Draft {
    /// The files as they are sent.
    pub(in crate::workspace) fn payloads(&self) -> Vec<crate::workspace::live::store::Attachment> {
        let items = self.attachments.items.iter();
        items
            .map(|i| crate::workspace::live::store::Attachment {
                name: i.payload.name().into(),
                mime: i.payload.mime().into(),
                data: i.payload.data().into(),
            })
            .collect()
    }
    pub(in crate::workspace) fn literal(&self) -> bool {
        self.attachments.literal
    }
    #[cfg(test)]
    pub(in crate::workspace) fn stage_text(&mut self, name: &str, data: &str) {
        self.attachments.items.push(Item {
            payload: LocalAttachment::prepare(name.into(), "text/plain", data.into()).unwrap(),
            expanded: false,
            preview: None,
        });
    }
    /// The files of a message that was already sent, to look at again.
    pub(in crate::workspace) fn received(
        files: &[crate::workspace::live::store::Attachment],
    ) -> Self {
        let mut draft = Self::default();
        draft.attachments.items = files
            .iter()
            .filter_map(|f| {
                let mime = if f.mime == "image/jpeg" {
                    "image/jpeg"
                } else {
                    "text/plain"
                };
                Some(Item {
                    payload: LocalAttachment::prepare(f.name.clone(), mime, f.data.clone())?,
                    expanded: false,
                    preview: (mime == "image/jpeg")
                        .then(|| media::picture(&f.data))
                        .flatten(),
                })
            })
            .collect();
        draft
    }
    /// Reads a linked project file into the message, through the chat's host.
    fn attach_reference(&mut self, token: &str, data: Option<String>) {
        let a = &mut self.attachments;
        a.reading = None;
        let item = data
            .and_then(|data| LocalAttachment::prepare(token.to_owned(), "text/plain", data))
            .map(|payload| Item {
                payload,
                expanded: false,
                preview: None,
            });
        let Some(item) = item else {
            a.error = Some(REFERENCE);
            return;
        };
        let all: Vec<_> = a.items.iter().chain([&item]).collect();
        if let Err(problem) = validate(&all, &self.text.text) {
            a.error = Some(problem);
            return;
        }
        a.error = None;
        a.items.push(item);
        let text = self.text.text.replacen(token, " ", 1).trim().to_owned();
        self.text = TextEdit::new(&text);
        self.selection = None;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    pub(in crate::workspace) fn ready_message(&self) -> bool {
        self.reference().is_none() && self.valid_message()
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    pub(in crate::workspace) fn valid_message(&self) -> bool {
        let a = &self.attachments;
        !self.preparing()
            && (!self.text.text.trim().is_empty() || !a.items.is_empty())
            && validate(&a.items.iter().collect::<Vec<_>>(), &self.text.text).is_ok()
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    pub(in crate::workspace) fn has_files(&self) -> bool {
        !self.attachments.items.is_empty()
    }
    pub(in crate::workspace) fn file_names(&self) -> Vec<String> {
        self.attachments
            .items
            .iter()
            .map(|v| v.payload.name().to_owned())
            .collect()
    }
    pub(in crate::workspace) fn take_message(&mut self) -> Draft {
        let mut attachments = std::mem::take(&mut self.attachments);
        for item in &mut attachments.items {
            item.expanded = false;
        }
        Draft {
            text: std::mem::take(&mut self.text),
            selection: self.selection.take(),
            attachments,
            ..Default::default()
        }
    }
    pub(in crate::workspace) fn sent_files(&self, index: usize, p: Palette) -> El {
        col()
            .max_h(224.)
            .scroll(ScrollSpec {
                stick_bottom: false,
            })
            .child(chips(&self.attachments, Some(index), p))
    }
}
/// "@src/main.rs:3-9" names a file and the lines wanted from it.
fn target(token: &str) -> (String, Option<u64>, Option<u64>) {
    let word = token.trim_start_matches('@');
    let (path, range) = word.split_once(':').unwrap_or((word, ""));
    let (start, end) = range.split_once('-').unwrap_or((range, ""));
    (path.to_owned(), start.parse().ok(), end.parse().ok())
}
fn read_reference(s: &mut Desktop) -> bool {
    if s.workspace.draft.preparing() {
        return true;
    }
    let Some(token) = s.workspace.draft.reference().map(str::to_owned) else {
        return true;
    };
    let ticket = Arc::new(());
    let (path, start, end) = target(&token);
    let mine = ticket.clone();
    let asked = conversation::connected::read_file(s, &path, start, end, move |s, data| {
        let draft = &mut s.workspace.draft;
        let waiting = draft.attachments.reading.as_ref();
        if waiting.is_some_and(|r| Arc::ptr_eq(r, &mine)) {
            draft.attach_reference(&token, data)
        }
    });
    if asked {
        let a = &mut s.workspace.draft.attachments;
        a.error = None;
        a.reading = Some(ticket);
    }
    asked
}
pub(super) fn preview(draft: &Draft, p: Palette, k: &Kit, reply: bool) -> El {
    let a = &draft.attachments;
    let reference = draft.reference();
    if a.items.is_empty()
        && reference.is_none()
        && a.error.is_none()
        && a.pending.is_none()
        && a.folder.is_none()
    {
        return el();
    }
    let mut body = col().w_full().padding(8.).gap(4.);
    let note = |value: &str| {
        text(value.to_owned())
            .font(TextStyle::new(12., 400.).lh(18.))
            .color(p.muted)
            .wrap()
    };
    if !a.items.is_empty() {
        let items = col()
            .key("draft-attachments")
            .max_h(224.)
            .scroll(ScrollSpec {
                stick_bottom: false,
            })
            .w_full()
            .gap(4.)
            .child(note(&format!(
                "Sharing with {}. Images are sent as smaller previews.",
                draft.name()
            )));
        let chips = chips(a, None, p);
        body = body.child(items.child(chips));
    }
    if let Some(token) = reference {
        let busy = draft.preparing();
        if reply {
            let preview = Button::new(format!("Preview {token}"))
                .variant(ButtonVariant::Outline)
                .disabled(busy);
            let preview = preview.on_press(|s: &mut Desktop| {
                if !read_reference(s) {
                    #[cfg(any(test, feature = "fixture-preview"))]
                    if let Some(reason) = conversation::context_failure(s) {
                        s.workspace.draft.attachments.error = Some(reason);
                    }
                }
            });
            let preview = preview
                .build(k)
                .key("draft-preview-reference")
                .press_on_return()
                .h(32.)
                .px(13.)
                .fill(crate::theme::control_on_card(k))
                .border(1., if k.dark { p.input } else { p.border })
                .min_w(0.)
                .shrink();
            body = body.child(row().w_full().child(preview));
        } else {
            body = body.child(
                text("Start the chat to check linked files before sending.")
                    .font(TextStyle::new(12., 400.).lh(18.))
                    .color(p.foreground)
                    .wrap(),
            );
        }
        body = body.child(
            row().w_full().child(
                Button::new("Keep @ mentions as text")
                    .variant(ButtonVariant::Ghost)
                    .disabled(busy)
                    .on_press(|s: &mut Desktop| s.workspace.draft.attachments.literal = true)
                    .build(k)
                    .key("draft-literal-references")
                    .press_on_return()
                    .h(32.)
                    .px(12.),
            ),
        );
    }
    if a.pending.is_some() && a.picker.is_none() {
        body = body.child(
            note("Preparing files…")
                .role("status")
                .key("draft-preparing"),
        );
    }
    if let Some((paths, skipped)) = &a.folder {
        let noun = if *skipped == 1 { "entry" } else { "entries" };
        body=body.child(note(&format!("{skipped} {noun} left out (hidden, private, empty, too large, or over the 100-file limit).")));
        if !paths.is_empty() {
            let mut list =
                col()
                    .key("draft-folder-files")
                    .max_h(176.)
                    .w_full()
                    .scroll(ScrollSpec {
                        stick_bottom: false,
                    });
            for (i, path) in paths.iter().enumerate() {
                let Some(name) = a
                    .folder_root
                    .as_ref()
                    .and_then(|root| folder::label(path, root))
                else {
                    continue;
                };
                list = list.child(
                    trigger(p)
                        .key(format!("draft-file-{i}"))
                        .w_full()
                        .role("button")
                        .focusable(true)
                        .press_on_return()
                        .label(name.to_owned())
                        .on_press_tx(move |s: &mut Desktop, tx| {
                            let a = &mut s.workspace.draft.attachments;
                            if let Some(path) = a
                                .folder
                                .as_ref()
                                .and_then(|(paths, _)| paths.get(i))
                                .cloned()
                            {
                                let Some(root) = a.folder_root.take() else {
                                    return;
                                };
                                if a.items.len() >= 8 {
                                    a.error = Some("Choose up to eight items per message.");
                                    return;
                                }
                                a.start(tx, move || {
                                    let name = folder::relative(&path, &root).ok_or(EXCLUDED)?;
                                    if name.len() > 256 {
                                        return Err(EXCLUDED);
                                    }
                                    let item = read_named(path, name)?;
                                    Ok(SelectionResult::Items(vec![item]))
                                });
                            }
                        })
                        .child(
                            label(name.to_owned(), 13., 500., p.foreground)
                                .min_w(0.)
                                .shrink()
                                .truncate(),
                        ),
                );
            }
            body = body.child(list);
        }
    }
    if a.folder.is_some() || (a.pending.is_some() && a.picker.is_none()) {
        body = body.child(
            bar(
                "draft-cancel-selection".into(),
                "Cancel selection",
                p,
                |s| s.workspace.draft.cancel_selection(),
            )
            .h(30.)
            .px(8.)
            .child(note("Cancel selection")),
        );
    }
    if let Some(error) = a.error.filter(|_| a.picker.is_none()) {
        body = body.child(
            text(error)
                .font(TextStyle::new(12., 400.).lh(18.))
                .color(p.error_ink)
                .wrap()
                .key("draft-attachment-error")
                .role("alert"),
        );
    }
    body
}
