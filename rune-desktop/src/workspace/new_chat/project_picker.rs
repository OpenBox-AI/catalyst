use super::*;
use rune_argv::workspace::Project;
use std::{
    sync::{Arc, mpsc},
    time::Duration,
};

const OPEN_ERROR: &str = "Couldn’t open the folder. Please try again.";
const DIALOG_ERROR: &str = "Couldn’t open the folder chooser.";

struct Pending {
    previous: Option<String>,
    result: mpsc::Receiver<Option<(String, Project)>>,
}

#[derive(Default)]
pub(super) struct Picker {
    #[cfg(any(test, feature = "fixture-preview"))]
    prompt: Option<TextEdit>,
    pub(super) picked: Vec<String>,
    dialog: Option<Arc<()>>,
    pending: Option<Pending>,
    bound: Option<(String, Project)>,
    pub(super) error: Option<&'static str>,
}

impl Picker {
    pub(super) fn cancel(&mut self) {
        #[cfg(any(test, feature = "fixture-preview"))]
        {
            self.prompt = None;
        }
        self.dialog = None;
        self.pending = None;
        self.bound = None;
        self.error = None;
    }
}

pub(super) struct OptionRow<'a> {
    pub path: &'a str,
    pub key: String,
}

impl Draft {
    pub(super) fn project_options<'a>(
        &'a self,
        rows: &[&'a Value],
        prefix: &str,
    ) -> Vec<OptionRow<'a>> {
        let selected = self.project.as_deref();
        let mut options: Vec<_> = choices(rows, selected)
            .into_iter()
            .map(|c| OptionRow {
                path: c.path,
                key: format!("{prefix}{}", c.reference),
            })
            .collect();
        for (i, path) in self.project_picker.picked.iter().enumerate() {
            if (options.len() < MAX_PROJECTS || selected == Some(path.as_str()))
                && !options.iter().any(|c| c.path == path)
            {
                options.push(OptionRow {
                    path,
                    key: format!("picked-{i}"),
                });
            }
        }
        options
    }

    #[cfg(test)]
    pub(in crate::workspace) fn pick_for_test(&mut self, path: String) {
        self.accept_folder(path, None);
    }
    /// A folder chosen in the system's own window, as the host has to see it.
    pub(in crate::workspace) fn picked_folder(&self, path: &str) -> Option<std::path::PathBuf> {
        let picked = &self.project_picker.picked;
        picked.iter().any(|p| p == path).then(|| path.into())
    }
    pub(super) fn select_project(&mut self, path: String) {
        self.project = Some(path);
        self.changing = false;
        self.project_picker.cancel();
    }
    fn accept_folder(&mut self, path: String, project: Option<Project>) {
        if !self.project_picker.picked.contains(&path) {
            self.project_picker.picked.push(path.clone());
        }
        self.select_project(path.clone());
        self.project_picker.bound = project.map(|handle| (path, handle));
    }
}

fn active(s: &Desktop) -> bool {
    !s.closed
        && !s.in_setup
        && s.nav.current() == crate::Section::Workspace
        && (s.workspace.draft.active || super::super::first_chat_visible(s))
        && (s.reader.is_none() || s.scope == crate::startup::Route::Ready)
}

pub(crate) fn poll(s: &mut Desktop, tx: &mut Tx) -> bool {
    let picker = &s.workspace.draft.project_picker;
    if picker.pending.is_none() && picker.bound.is_none() {
        return false;
    }
    let live = s.reader.is_some() && active(s);
    let draft = &mut s.workspace.draft;
    let picker = &mut draft.project_picker;
    if !live {
        picker.bound = None;
        picker.pending = None;
        return false;
    }
    if picker
        .bound
        .as_ref()
        .is_some_and(|(path, _)| Some(path) != draft.project.as_ref())
    {
        picker.bound = None;
    }
    let Some(pending) = &picker.pending else {
        return false;
    };
    if pending.previous != draft.project {
        picker.pending = None;
        return false;
    }
    match pending.result.try_recv() {
        Err(mpsc::TryRecvError::Empty) => {
            tx.wake_after(Duration::from_millis(16));
            return false;
        }
        Ok(Some((path, project))) => draft.accept_folder(path, Some(project)),
        _ => {
            picker.pending = None;
            picker.error = Some(OPEN_ERROR);
        }
    }
    true
}

pub(super) fn choose(s: &mut Desktop, tx: &mut Tx) {
    if !active(s) {
        return;
    }
    #[cfg(any(test, feature = "fixture-preview"))]
    if let Some(folder) = simulation(s) {
        let edit = TextEdit::new(folder);
        s.workspace.menu = None;
        s.workspace.draft.project_picker.prompt = Some(edit);
        return;
    }
    let live = s.reader.is_some();
    let previous = s.workspace.draft.project.clone();
    s.workspace.menu = None;
    let picker = &mut s.workspace.draft.project_picker;
    if picker.dialog.is_some() {
        return;
    }
    picker.pending = None;
    let ticket = Arc::new(());
    picker.dialog = Some(ticket.clone());
    picker.error = None;
    tx.open_folder(
        rune::FileDialogOptions {
            title: "Choose a project folder".into(),
            ..rune::FileDialogOptions::new().add_to_recent(false)
        },
        move |s: &mut Desktop, result, tx| {
            let valid =
                active(s) && live == s.reader.is_some() && previous == s.workspace.draft.project;
            let draft = &mut s.workspace.draft;
            let picker = &mut draft.project_picker;
            if !picker
                .dialog
                .as_ref()
                .is_some_and(|t| Arc::ptr_eq(t, &ticket))
            {
                return;
            }
            picker.dialog = None;
            if !valid {
                return;
            }
            match result {
                Ok(Some(path)) => {
                    let Some(display) = path.to_str().filter(|p| !p.is_empty()).map(str::to_owned)
                    else {
                        picker.error = Some(OPEN_ERROR);
                        return;
                    };
                    if !live {
                        draft.accept_folder(display, None);
                        return;
                    }
                    let (send, result) = mpsc::sync_channel(1);
                    if std::thread::Builder::new()
                        .spawn(move || {
                            let _ = send
                                .send(Project::open(&path).ok().map(|project| (display, project)));
                        })
                        .is_err()
                    {
                        picker.error = Some(OPEN_ERROR);
                        return;
                    }
                    picker.pending = Some(Pending { previous, result });
                    tx.wake_after(Duration::from_millis(16));
                }
                Ok(None) => {}
                Err(_) => picker.error = Some(DIALOG_ERROR),
            }
        },
    );
}

#[cfg(any(test, feature = "fixture-preview"))]
pub(super) fn simulation(s: &Desktop) -> Option<&str> {
    if s.reader.is_some() || !active(s) {
        return None;
    }
    s.preview.as_ref()?.simulated_folder()
}

#[cfg(any(test, feature = "fixture-preview"))]
pub(super) fn prompt(s: &Desktop, k: &Kit, layers: &mut Vec<El>) {
    let Some(edit) = s.workspace.draft.project_picker.prompt.as_ref() else {
        return;
    };
    let close = |s: &mut Desktop| s.workspace.draft.project_picker.prompt = None;
    let accept = |s: &mut Desktop| {
        if simulation(s).is_none() {
            return;
        }
        let draft = &mut s.workspace.draft;
        if let Some(edit) = draft.project_picker.prompt.take() {
            let path = edit.text.trim();
            if !path.is_empty() {
                draft.accept_folder(path.into(), None)
            }
        }
    };
    let input = rune_kit::TextInput::new(edit)
        .label("Simulated project folder")
        .on_edit(|s: &mut Desktop| {
            s.workspace
                .draft
                .project_picker
                .prompt
                .as_mut()
                .expect("open project prompt")
        })
        .on_key(move |s: &mut Desktop, e, _| {
            if e.key == Key::Enter {
                accept(s);
                true
            } else {
                false
            }
        })
        .build(k)
        .key("simulated-folder-name")
        .w_full()
        .autofocus();
    rune_kit::Dialog::new("simulated-folder", "Simulated project folder")
        .open(true)
        .width(440.)
        .fit()
        .close_button(false)
        .on_close(close)
        .child(
            col().w_full().px(24.).pb(24.).gap(16.).child(input).child(
                row()
                    .w_full()
                    .gap(8.)
                    .justify_end()
                    .child(
                        Button::new("Cancel")
                            .on_press(close)
                            .build(k)
                            .key("simulated-folder-cancel"),
                    )
                    .child(
                        Button::new("OK")
                            .variant(ButtonVariant::Contrast)
                            .on_press(accept)
                            .build(k)
                            .key("simulated-folder-ok"),
                    ),
            ),
        )
        .build(k, layers);
}

#[cfg(test)]
mod tests {
    use super::super::*;
    use serde_json::json;

    fn runtime(first: bool) -> rune::Runtime<Desktop> {
        let mut s = Desktop::default();
        if first {
            start_from_overview(&mut s, "codex");
        } else {
            s.nav.go(crate::Section::Workspace);
        }
        s.loading = false;
        s.docs.insert(
            "sessions",
            json!({"page":{"number":1,"as_of":"now","pages":1},
            "sessions":[{"session_ref":"one","project_root":"/record/api","tool":"codex"}]}),
        );
        if !first {
            begin(&mut s);
        }
        let mut rt = rune::Runtime::new(s, crate::view, (1280., 960.), rune::Env::new(false, 1.));
        rt.frame(0.);
        rt
    }

    fn press(rt: &mut rune::Runtime<Desktop>, key: &str) {
        rt.settle_all();
        rt.frame(0.);
        let (x, y) = rt.find(key).unwrap_or_else(|| panic!("missing {key}"));
        rt.pointer_down(x, y);
        rt.pointer_up(x, y);
        rt.frame(1. / 60.);
    }

    fn cli() -> rune::Runtime<Desktop> {
        let mut rt = runtime(false);
        rt.state.scope = crate::startup::Route::Ready;
        rt.state.reader = Some(crate::Reader {
            next: Default::default(),
            wake: std::sync::mpsc::sync_channel(1).0,
        });
        rt
    }

    fn pick(rt: &mut rune::Runtime<Desktop>, path: &std::path::Path) {
        press(rt, "draft-project-trigger");
        press(rt, "choose-project-folder");
        rt.resolve_file_dialog(Some(path.to_owned())).unwrap();
        rt.frame(0.);
    }

    fn finish(rt: &mut rune::Runtime<Desktop>) {
        let deadline = std::time::Instant::now() + std::time::Duration::from_secs(5);
        while rt.state.workspace.draft.project_picker.pending.is_some() {
            assert!(std::time::Instant::now() < deadline);
            rt.update(|s, tx| {
                super::poll(s, tx);
            });
            std::thread::yield_now();
        }
    }

    #[test]
    fn empty_workspace_accepts_an_explicit_native_choice_without_starting_a_draft() {
        let root = tempfile::tempdir().unwrap();
        let mut rt = cli();
        rt.update(|s, _| {
            s.workspace.draft = Draft::default();
            s.docs.insert(
                "sessions",
                json!({"page":{"number":1,"as_of":"now","pages":1}, "sessions":[]}),
            );
        });
        press(&mut rt, "choose-project-folder");
        rt.resolve_file_dialog(Some(root.path().to_owned()))
            .unwrap();
        rt.frame(0.);
        finish(&mut rt);
        assert!(rt.state.workspace.draft.project_picker.bound.is_some());
        assert!(!rt.state.workspace.draft.active);
        assert_eq!(rt.state.generation, 0);
    }

    #[test]
    fn invalid_native_choice_never_replaces_the_displayed_project() {
        let root = tempfile::tempdir().unwrap();
        let mut rt = cli();
        let previous = rt.state.workspace.draft.project.clone();
        pick(&mut rt, &root.path().join("missing"));
        finish(&mut rt);
        assert_eq!(
            rt.state.workspace.draft.project_picker.error,
            Some(super::OPEN_ERROR)
        );
        assert_eq!(rt.state.workspace.draft.project, previous);
    }

    #[test]
    fn only_native_choices_bind_a_project_and_recorded_reselection_revokes_it() {
        let root = tempfile::tempdir().unwrap();
        let path = root.path().join("My projects");
        std::fs::create_dir(&path).unwrap();
        let mut rt = cli();
        pick(&mut rt, &path);
        finish(&mut rt);
        let draft = &mut rt.state.workspace.draft;
        assert_eq!(draft.project.as_deref(), path.to_str());
        let (display, handle) = draft.project_picker.bound.as_ref().unwrap();
        assert_eq!(display, path.to_str().unwrap());
        handle.validate_attachments(&[]).unwrap();
        std::fs::rename(&path, root.path().join("old")).unwrap();
        std::fs::create_dir(&path).unwrap();
        assert!(handle.validate_attachments(&[]).is_err());
        draft.select_project(display.clone());
        assert!(draft.project_picker.bound.is_none());
        assert!(draft.project_picker.pending.is_none());
    }

    #[test]
    fn stale_native_result_cannot_override_a_new_selection_or_profile() {
        let root = tempfile::tempdir().unwrap();
        let mut rt = cli();
        pick(&mut rt, root.path());
        assert!(rt.state.workspace.draft.project_picker.pending.is_some());
        rt.state.workspace.draft.select_project("/another".into());
        assert!(rt.state.workspace.draft.project_picker.pending.is_none());
        pick(&mut rt, root.path());
        rt.state.scope = crate::startup::Route::Restored;
        finish(&mut rt);
        assert!(rt.state.workspace.draft.project_picker.bound.is_none());
        assert_eq!(
            rt.state.workspace.draft.project.as_deref(),
            Some("/another")
        );
    }

    #[test]
    fn menu_keeps_exact_picked_path_on_cancel_and_switches_between_same_named_projects() {
        let mut rt = runtime(false);
        let path = r"C:\My projects\api";
        for result in [Some(path), None, Some(path)] {
            press(&mut rt, "draft-project-trigger");
            press(&mut rt, "choose-project-folder");
            assert_eq!(rt.file_dialog().unwrap().0, rune::FileDialogKind::Folder);
            rt.resolve_file_dialog(result.map(Into::into)).unwrap();
            rt.frame(0.);
            assert_eq!(rt.state.workspace.draft.project.as_deref(), Some(path));
            assert!(rt.state.workspace.menu.is_none());
            assert!(rt.state.workspace.draft.project_picker.pending.is_none());
            assert!(rt.state.workspace.draft.project_picker.bound.is_none());
        }
        press(&mut rt, "draft-project-trigger");
        press(&mut rt, "recent-one");
        assert_eq!(
            rt.state.workspace.draft.project.as_deref(),
            Some("/record/api")
        );
        press(&mut rt, "draft-project-trigger");
        assert_eq!(rt.state.workspace.draft.project_picker.picked, [path]);
        press(&mut rt, "picked-0");
        assert_eq!(rt.state.workspace.draft.project.as_deref(), Some(path));
        press(&mut rt, "draft-back");
        press(&mut rt, "new-chat");
        assert_eq!(rt.state.workspace.draft.project.as_deref(), Some(path));
        assert_eq!(rt.state.generation, 0);
    }

    #[test]
    fn first_chat_picker_keeps_message_and_ignores_a_late_answer_after_leaving() {
        let mut rt = runtime(true);
        press(&mut rt, "choose-project-folder");
        rt.resolve_file_dialog(Some("/new/api".into())).unwrap();
        rt.frame(0.);
        press(&mut rt, "first-change");
        press(&mut rt, "choose-project-folder");
        rt.update(|s, _| s.workspace.leave_section());
        rt.resolve_file_dialog(Some("/late".into())).unwrap();
        rt.frame(0.);
        assert_eq!(
            rt.state.workspace.draft.project.as_deref(),
            Some("/new/api")
        );
        assert_eq!(rt.state.workspace.draft.text.text, SUGGESTIONS[0]);
        assert_eq!(rt.state.workspace.draft.provider(), "codex");
        assert_eq!(rt.state.generation, 1);
    }
}
