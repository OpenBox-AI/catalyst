use rune_argv::workspace::{LocalAttachment, Project, Reason};
use std::{fs, path::Path};

#[test]
fn reference_is_bound_to_selection_and_rechecked_before_send() {
    let dir = tempfile::tempdir().unwrap();
    let file = dir.path().join("notes.txt");
    fs::write(&file, "omit\nchosen\r\nlast\nomit").unwrap();
    let project = Project::open(dir.path()).unwrap();
    let item = project
        .prepare_reference("notes.txt", Some(2), Some(3))
        .unwrap();
    assert_eq!(
        serde_json::to_value(&item).unwrap(),
        serde_json::json!({
            "name": "@notes.txt:2-3", "mime": "text/plain", "data": "chosen\r\nlast\n"
        })
    );
    let plain = LocalAttachment::prepare("paste".into(), "text/plain", "external".into()).unwrap();
    project
        .clone()
        .validate_attachments(&[&item, &plain])
        .unwrap();
    assert_eq!(
        project.validate_attachments(&[&plain; 9]),
        Err(Reason::Invalid)
    );
    let other = tempfile::tempdir().unwrap();
    fs::copy(&file, other.path().join("notes.txt")).unwrap();
    assert_eq!(
        Project::open(other.path())
            .unwrap()
            .validate_attachments(&[&item]),
        Err(Reason::ProjectChanged)
    );
    fs::write(&file, "omit\nedited\r\nlast\nomit").unwrap();
    assert_eq!(
        project.validate_attachments(&[&item]),
        Err(Reason::ProjectChanged)
    );
}

#[test]
fn rejects_implicit_roots_sensitive_files_and_invalid_ranges_without_disclosure() {
    assert!(Project::open(Path::new(".")).is_err());
    let dir = tempfile::tempdir().unwrap();
    let project = Project::open(dir.path()).unwrap();
    for name in [".env", "credentials.txt", "auth.json", "private.pem"] {
        fs::write(dir.path().join(name), "not for display").unwrap();
        assert_eq!(
            project.read_context(name, None, None).unwrap_err(),
            Reason::Invalid
        );
    }
    let file = dir.path().join("note");
    fs::write(&file, "not for display").unwrap();
    assert!(Project::open(&file).is_err());
    for (start, end) in [
        (None, Some(1)),
        (Some(0), None),
        (Some(2), Some(1)),
        (Some(1), Some(2)),
    ] {
        assert_eq!(
            project.read_context("note", start, end).unwrap_err(),
            Reason::Invalid
        );
    }
    assert!(project.read_context("../note", None, None).is_err());
    assert!(
        LocalAttachment::prepare("@note".into(), "text/plain", "not for display".into()).is_none()
    );
}

#[test]
fn identical_replacement_directory_does_not_inherit_access() {
    let dir = tempfile::tempdir().unwrap();
    let root = dir.path().join("project");
    fs::create_dir(&root).unwrap();
    fs::write(root.join("note"), "same").unwrap();
    let project = Project::open(&root).unwrap();
    let item = project.prepare_reference("note", None, None).unwrap();
    fs::rename(&root, dir.path().join("old")).unwrap();
    fs::create_dir(&root).unwrap();
    fs::write(root.join("note"), "same").unwrap();
    assert_eq!(
        project.read_context("note", None, None).unwrap_err(),
        Reason::ProjectChanged
    );
    assert_eq!(
        project.validate_attachments(&[&item]),
        Err(Reason::ProjectChanged)
    );
}

fn link_directory(parent: &Path, name: &str, target: &str) {
    #[cfg(unix)]
    std::os::unix::fs::symlink(target, parent.join(name)).unwrap();
    // Junctions exercise the reparse-point check without developer-mode privileges.
    #[cfg(windows)]
    assert!(
        std::process::Command::new("cmd.exe")
            .current_dir(parent)
            .args(["/d", "/c", "mklink", "/J", name, target])
            .status()
            .unwrap()
            .success()
    );
}

#[test]
fn rejects_linked_files_and_retargeted_project_aliases() {
    let dir = tempfile::tempdir().unwrap();
    let root = dir.path().join("project");
    let alias = dir.path().join("alias");
    fs::create_dir(&root).unwrap();
    fs::create_dir(dir.path().join("other")).unwrap();
    link_directory(dir.path(), "alias", "project");
    fs::write(dir.path().join("other/note"), "not for display").unwrap();
    link_directory(&root, "linked", "../other");
    fs::write(root.join("note"), "chosen").unwrap();
    let project = Project::open(&alias).unwrap();
    assert!(project.read_context("linked/note", None, None).is_err());
    let item = project.prepare_reference("note", Some(1), None).unwrap();
    assert_eq!(item.name(), "@note:1");
    #[cfg(unix)]
    fs::remove_file(&alias).unwrap();
    #[cfg(windows)]
    fs::remove_dir(&alias).unwrap();
    link_directory(dir.path(), "alias", "other");
    assert_eq!(
        project.validate_attachments(&[&item]),
        Err(Reason::ProjectChanged)
    );
}
