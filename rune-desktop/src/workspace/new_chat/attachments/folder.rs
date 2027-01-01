use super::{FAILED, Result, SelectionResult, eligible, regular};
use std::{
    collections::BTreeSet,
    fs,
    path::{Component, Path, PathBuf},
};

fn redirected(meta: &fs::Metadata) -> bool {
    #[cfg(windows)]
    {
        use std::os::windows::fs::MetadataExt;
        if meta.file_attributes() & 0x402 != 0 {
            return true; // Hidden or reparse point.
        }
    }
    meta.is_symlink()
}

// Check from the filesystem root down, before accessing any child.
fn safe_dir(dir: &Path) -> bool {
    if !dir.is_absolute() || dir.components().any(|part| part == Component::ParentDir) {
        return false;
    }
    let mut path = PathBuf::new();
    for part in dir.components() {
        path.push(part);
        if matches!(part, Component::Normal(_))
            && !fs::symlink_metadata(&path).is_ok_and(|m| m.is_dir() && !redirected(&m))
        {
            return false;
        }
    }
    true
}

// Rendering must not access the filesystem.
pub(super) fn label(path: &Path, root: &Path) -> Option<String> {
    let mut name = eligible(root).ok()?.to_owned();
    let tail = path.strip_prefix(root).ok()?;
    if tail.as_os_str().is_empty() || name.contains('\\') {
        return None;
    }
    for part in tail.components() {
        let Component::Normal(component) = part else {
            return None;
        };
        let value = eligible(Path::new(component)).ok()?;
        if value.contains('\\') {
            return None;
        }
        name.push('/');
        name.push_str(value);
    }
    Some(name)
}

pub(super) fn relative(path: &Path, root: &Path) -> Option<String> {
    let name = label(path, root)?;
    if !safe_dir(path.parent()?) {
        return None;
    }
    regular(path).ok()?;
    Some(name)
}

// Only inspect metadata. Each excluded subtree counts as one skipped entry:
// never descend into private or generated directories to count their contents.
pub(super) fn list(dir: PathBuf) -> Result<SelectionResult> {
    if eligible(&dir)?.contains('\\') || !safe_dir(&dir) {
        return Err(FAILED);
    }
    let mut pending = vec![dir];
    let mut paths = BTreeSet::new();
    let mut skipped = 0;
    while let Some(parent) = pending.pop() {
        if !safe_dir(&parent) {
            return Err(FAILED);
        }
        for entry in fs::read_dir(parent).map_err(|_| FAILED)? {
            let Ok(entry) = entry else {
                skipped += 1;
                continue;
            };
            let path = entry.path();
            if !eligible(&path).is_ok_and(|name| !name.contains('\\')) {
                skipped += 1;
                continue;
            }
            let Ok(meta) = entry.metadata() else {
                skipped += 1;
                continue;
            };
            if redirected(&meta) {
                skipped += 1;
            } else if meta.is_dir() {
                pending.push(path);
            } else if regular(&path).is_ok() {
                paths.insert(path);
                if paths.len() > 100 {
                    paths.pop_last();
                    skipped += 1;
                }
            } else {
                skipped += 1;
            }
        }
    }
    Ok(SelectionResult::Folder(
        paths.into_iter().collect(),
        skipped,
    ))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::time::{SystemTime, UNIX_EPOCH};

    struct Scratch(PathBuf);

    impl Scratch {
        fn new() -> Self {
            let id = SystemTime::now()
                .duration_since(UNIX_EPOCH)
                .unwrap()
                .as_nanos();
            let base = std::env::temp_dir()
                .canonicalize()
                .unwrap()
                .join(format!("rune-folder-{}-{id}", std::process::id()));
            fs::create_dir(&base).unwrap();
            Self(base)
        }
    }

    impl Drop for Scratch {
        fn drop(&mut self) {
            let _ = fs::remove_dir_all(&self.0);
        }
    }

    #[test]
    fn lists_nested_metadata_and_counts_excluded_trees_once() {
        let tmp = Scratch::new();
        let root = tmp.0.join("project");
        fs::create_dir_all(root.join("src")).unwrap();
        fs::create_dir_all(root.join(".private")).unwrap();
        let item = root.join("src/example.dat");
        fs::write(&item, [0xff; 65536]).unwrap();
        for name in [
            ".private/a",
            ".private/b",
            "src/key.pem",
            "credentials.json",
        ] {
            fs::write(root.join(name), b"x").unwrap();
        }
        fs::write(root.join("empty"), []).unwrap();
        fs::write(root.join("large"), [0; 65537]).unwrap();
        let SelectionResult::Folder(paths, skipped) = list(root.clone()).unwrap() else {
            panic!("expected folder choices");
        };
        assert_eq!(paths.as_slice(), std::slice::from_ref(&item));
        assert_eq!(skipped, 5);
        assert_eq!(
            relative(&item, &root).as_deref(),
            Some("project/src/example.dat")
        );
        assert!(relative(&root.join(".private/a"), &root).is_none());
        assert!(relative(&tmp.0.join("outside"), &root).is_none());
        assert!(relative(&root.join("../project/src/example.dat"), &root).is_none());
    }

    #[test]
    fn counts_all_overflow_files() {
        let tmp = Scratch::new();
        for n in 0..103 {
            fs::write(tmp.0.join(format!("{n:03}")), b"x").unwrap();
        }
        let SelectionResult::Folder(paths, skipped) = list(tmp.0.clone()).unwrap() else {
            panic!("expected folder choices");
        };
        assert_eq!((paths.len(), skipped), (100, 3));
        assert!(paths.is_sorted());
        assert_eq!(paths.last(), Some(&tmp.0.join("099")));
    }

    #[cfg(unix)]
    #[test]
    fn rejects_redirected_parent_even_after_listing() {
        use std::os::unix::fs::symlink;
        let tmp = Scratch::new();
        let root = tmp.0.join("project");
        let sub = root.join("src");
        fs::create_dir_all(&sub).unwrap();
        fs::write(sub.join("file"), b"x").unwrap();
        let SelectionResult::Folder(paths, _) = list(root.clone()).unwrap() else {
            panic!("expected folder choices");
        };
        let outside = tmp.0.join("elsewhere");
        fs::rename(&sub, &outside).unwrap();
        symlink(&outside, &sub).unwrap();
        assert!(relative(&paths[0], &root).is_none());
        assert!(list(sub).is_err());
        assert!(matches!(list(root), Ok(SelectionResult::Folder(paths, 1)) if paths.is_empty()));
    }
}
