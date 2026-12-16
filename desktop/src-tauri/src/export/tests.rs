use super::*;
use std::fs;

const STAGED_NAME: &str = "backup";

fn selected(path: &Path) -> Destination {
    Destination::new(path, "zip").unwrap()
}

#[test]
fn validates_extensions_and_stages_privately_on_the_destination_volume() {
    let dir = tempfile::tempdir().unwrap();
    let target = dir.path().join("Kết quả phiên.ZIP");
    assert!(Destination::new(&target.with_extension("txt"), "zip").is_err());
    assert!(Destination::new(Path::new("relative.zip"), "zip").is_err());
    let selected = selected(&target);
    let staging = selected.stage().unwrap();
    assert_eq!(staging.path().parent(), selected.path.parent());
    assert!(!staging.path().join(STAGED_NAME).exists());
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        assert_eq!(
            staging.path().metadata().unwrap().permissions().mode() & 0o777,
            0o700
        );
    }
}

#[test]
fn replaced_exports_preserve_the_old_file_until_publication() {
    let dir = tempfile::tempdir().unwrap();
    let target = dir.path().join("actual.zip");
    fs::write(&target, b"old").unwrap();
    let selected = selected(&target);

    let failed_stage = selected.stage().unwrap();
    fs::write(failed_stage.path().join(STAGED_NAME), b"unpublished").unwrap();
    drop(failed_stage);
    assert_eq!(fs::read(&target).unwrap(), b"old");
    assert_eq!(fs::read_dir(dir.path()).unwrap().count(), 1);

    let stage = selected.stage().unwrap();
    let source = stage.path().join(STAGED_NAME);
    fs::write(&source, b"new").unwrap();
    prepare_output(&source).unwrap();
    selected.publish(&source).unwrap();
    drop(stage);
    assert_eq!(fs::read(&target).unwrap(), b"new");
    assert_eq!(fs::read_dir(dir.path()).unwrap().count(), 1);
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        assert_eq!(
            target.metadata().unwrap().permissions().mode() & 0o777,
            0o600
        );
    }
}

#[test]
fn publication_preserves_a_destination_created_or_replaced_after_selection() {
    for replace in [false, true] {
        let dir = tempfile::tempdir().unwrap();
        let target = dir.path().join("saved.zip");
        if replace {
            fs::write(&target, b"old").unwrap();
        }
        let selected = selected(&target);
        let stage = selected.stage().unwrap();
        let source = stage.path().join(STAGED_NAME);
        fs::write(&source, b"new").unwrap();
        let incoming = dir.path().join("incoming.zip");
        fs::write(&incoming, b"arrived meanwhile").unwrap();
        fs::rename(incoming, &target).unwrap();

        assert!(selected.publish(&source).is_err());
        assert_eq!(fs::read(&target).unwrap(), b"arrived meanwhile");
        drop(stage);
        assert_eq!(fs::read_dir(dir.path()).unwrap().count(), 1);
    }
}

#[cfg(unix)]
#[test]
fn destination_rejects_symlinks() {
    use std::os::unix::fs::symlink;
    let dir = tempfile::tempdir().unwrap();
    let target = dir.path().join("save.zip");
    let actual = dir.path().join("protected.zip");
    fs::write(&actual, b"protected").unwrap();
    symlink(&actual, &target).unwrap();
    assert_eq!(
        Destination::new(&target, "zip").err(),
        Some(ExportError::ProtectedDestination)
    );
    assert_eq!(fs::read(&actual).unwrap(), b"protected");
}

#[cfg(target_os = "macos")]
#[test]
fn staging_drops_macos_access_inherited_from_a_shared_destination_folder() {
    use std::process::Command;
    let root = tempfile::tempdir().unwrap();
    let status = Command::new("/bin/chmod")
        .args([
            "+a",
            "everyone allow readattr,read,readsecurity,directory_inherit,file_inherit",
        ])
        .arg(root.path())
        .status()
        .unwrap();
    assert!(status.success());

    let has_acl = |path: &Path| {
        let output = Command::new("/bin/ls")
            .args(["-led"])
            .arg(path)
            .output()
            .unwrap();
        assert!(output.status.success());
        String::from_utf8(output.stdout)
            .unwrap()
            .contains("everyone inherited allow")
    };
    let control = tempfile::tempdir_in(root.path()).unwrap();
    assert!(has_acl(control.path()));

    let destination = selected(&root.path().join("safe.zip"));
    let stage = destination.stage().unwrap();
    assert!(!has_acl(stage.path()));
}
