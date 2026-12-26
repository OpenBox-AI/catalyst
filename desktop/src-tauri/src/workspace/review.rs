//! Read-only, bounded working-tree observation. A snapshot is not evidence of
//! who wrote a file. Excluded or unstable content is never a restore source.
use super::context;
use same_file::Handle;
use sha2::{Digest, Sha256};
use std::{
    collections::{BTreeMap, BTreeSet},
    fs::File,
    io,
    path::Path,
};
use zeroize::Zeroize;

const ENTRIES: usize = 4096;
const READ_BYTES: usize = 16 * 1024 * 1024;
const FILE_BYTES: usize = 1024 * 1024;
const TEXT_BYTES: usize = 2 * 1024 * 1024;
const TEXT_FILE: usize = 64 * 1024;

#[derive(Clone, Default, PartialEq, Eq)]
pub(super) struct Snapshot {
    pub files: BTreeMap<String, FileState>,
    pub incomplete: bool,
    listed_root: bool,
    // Only eligible names that were observed but could not be fully inspected.
    // Never retain the names of sensitive exclusions.
    unknown: BTreeSet<String>,
}

impl Snapshot {
    pub fn missing_is_known(&self, path: &str) -> bool {
        if !self.listed_root
            || self.files.contains_key(path)
            || path.len() > 4096
            || path.split('/').count() > 64
            || path.split('/').any(excluded)
        {
            return false;
        }
        let mut prefix = path;
        loop {
            if self.unknown.contains(prefix) {
                return false;
            }
            let Some((parent, _)) = prefix.rsplit_once('/') else {
                return true;
            };
            prefix = parent;
        }
    }
}

#[derive(Clone, PartialEq, Eq)]
pub(super) struct FileState {
    pub hash: String,
    pub text: Option<String>,
    pub mode: u32,
}

impl Drop for FileState {
    fn drop(&mut self) {
        self.text.zeroize();
    }
}

fn excluded(name: &str) -> bool {
    !context::allowed(name)
        || matches!(
            name.to_ascii_lowercase().as_str(),
            "node_modules"
                | "vendor"
                | "target"
                | "dist"
                | "build"
                | "out"
                | "coverage"
                | "venv"
                | "__pycache__"
                | "pods"
                | "deriveddata"
                | "system volume information"
                | "desktop.ini"
                | "thumbs.db"
                | "token"
                | "tokens.json"
                | "token.json"
                | "cookies"
                | "cookies.sqlite"
                | "login data"
                | "wallet.dat"
        )
}

// Each directory is opened without following links. Enumerating a replacement
// directory by its string path after a separate check would leak outside names.
#[cfg(unix)]
fn list(
    root: &Path,
    identity: &Handle,
    relative: &str,
    remaining: &mut usize,
) -> io::Result<Vec<(String, Option<bool>)>> {
    use std::os::unix::{
        fs::{MetadataExt, OpenOptionsExt},
        io::{AsRawFd, FromRawFd, IntoRawFd},
    };
    let mut dir = File::options()
        .read(true)
        .custom_flags(libc::O_DIRECTORY | libc::O_NOFOLLOW)
        .open(root)?;
    if &Handle::from_file(dir.try_clone()?)? != identity {
        return Err(io::ErrorKind::InvalidData.into());
    }
    let device = dir.metadata()?.dev();
    for part in relative.split('/').filter(|s| !s.is_empty()) {
        let name = std::ffi::CString::new(part)?;
        // SAFETY: dir is live and name is one validated, terminated component.
        let fd = unsafe {
            libc::openat(
                dir.as_raw_fd(),
                name.as_ptr(),
                libc::O_RDONLY | libc::O_DIRECTORY | libc::O_NOFOLLOW | libc::O_CLOEXEC,
            )
        };
        if fd < 0 {
            return Err(io::Error::last_os_error());
        }
        // SAFETY: successful openat returned an owned descriptor.
        dir = unsafe { File::from_raw_fd(fd) };
        if dir.metadata()?.dev() != device {
            return Err(io::ErrorKind::InvalidData.into());
        }
    }
    let fd = dir.into_raw_fd();
    // SAFETY: ownership of fd transfers to the directory stream on success only.
    let ptr = unsafe { libc::fdopendir(fd) };
    if ptr.is_null() {
        let error = io::Error::last_os_error();
        // SAFETY: fdopendir failed so fd is still owned here.
        drop(unsafe { File::from_raw_fd(fd) });
        return Err(error);
    }
    struct Directory(*mut libc::DIR);
    impl Drop for Directory {
        fn drop(&mut self) {
            // SAFETY: this is the sole owner of the open stream.
            unsafe {
                libc::closedir(self.0);
            }
        }
    }
    let stream = Directory(ptr);
    let mut names = Vec::new();
    loop {
        // SAFETY: readdir owns the returned entry until the next call. Copy
        // its NUL-terminated name before advancing the stream.
        let entry = unsafe {
            #[cfg(target_os = "macos")]
            {
                *libc::__error() = 0;
            }
            #[cfg(target_os = "linux")]
            {
                *libc::__errno_location() = 0;
            }
            libc::readdir(stream.0)
        };
        if entry.is_null() {
            let error = io::Error::last_os_error();
            if error.raw_os_error() != Some(0) {
                return Err(error);
            }
            break;
        }
        // SAFETY: entry is a non-null directory record owned by stream.
        let (name, kind) = unsafe {
            (
                std::ffi::CStr::from_ptr((*entry).d_name.as_ptr()),
                (*entry).d_type,
            )
        };
        if matches!(name.to_bytes(), b"." | b"..") {
            continue;
        }
        if *remaining == 0 {
            return Err(io::ErrorKind::InvalidData.into());
        }
        *remaining -= 1;
        let name = name.to_str().unwrap_or_default();
        names.push((
            name.to_owned(),
            match kind {
                libc::DT_DIR => Some(true),
                libc::DT_REG => Some(false),
                _ => None,
            },
        ));
    }
    Ok(names)
}

#[cfg(windows)]
fn list(
    root: &Path,
    identity: &Handle,
    relative: &str,
    remaining: &mut usize,
) -> io::Result<Vec<(String, Option<bool>)>> {
    use std::os::windows::fs::{MetadataExt, OpenOptionsExt};
    use windows_sys::Win32::Storage::FileSystem::{
        FILE_ATTRIBUTE_REPARSE_POINT, FILE_FLAG_BACKUP_SEMANTICS, FILE_FLAG_OPEN_REPARSE_POINT,
        FILE_READ_ATTRIBUTES, FILE_SHARE_READ,
    };
    let mut target = root.to_owned();
    for part in relative.split('/').filter(|s| !s.is_empty()) {
        target.push(part);
    }
    let mut parents = Vec::new();
    let mut current = std::path::PathBuf::new();
    for part in target.components() {
        current.push(part);
        if matches!(part, std::path::Component::Prefix(_)) {
            continue;
        }
        let dir = File::options()
            .access_mode(FILE_READ_ATTRIBUTES)
            .share_mode(FILE_SHARE_READ)
            .custom_flags(FILE_FLAG_OPEN_REPARSE_POINT | FILE_FLAG_BACKUP_SEMANTICS)
            .open(&current)?;
        let meta = dir.metadata()?;
        if !meta.is_dir()
            || meta.file_attributes() & FILE_ATTRIBUTE_REPARSE_POINT != 0
            || (current == root && &Handle::from_file(dir.try_clone()?)? != identity)
        {
            return Err(io::ErrorKind::InvalidData.into());
        }
        parents.push(dir);
    }
    let mut names = Vec::new();
    for entry in std::fs::read_dir(target)? {
        if *remaining == 0 {
            return Err(io::ErrorKind::InvalidData.into());
        }
        *remaining -= 1;
        let entry = entry?;
        let meta = entry.metadata()?;
        let eligible = meta.file_attributes() & FILE_ATTRIBUTE_REPARSE_POINT == 0
            && (meta.is_dir() || meta.is_file());
        names.push((
            entry.file_name().into_string().unwrap_or_default(),
            eligible.then_some(meta.is_dir()),
        ));
    }
    Ok(names)
}

pub(super) fn capture(root: &Path) -> Snapshot {
    let failed = || Snapshot {
        incomplete: true,
        ..Default::default()
    };
    if !root.is_absolute() || root.parent().is_none() {
        return failed();
    }
    let Ok(identity) = Handle::from_path(root) else {
        return failed();
    };
    let mut result = Snapshot::default();
    let mut entries = ENTRIES;
    let mut budget = READ_BYTES;
    let mut text_budget = TEXT_BYTES;
    let mut pending = vec![String::new()];
    while let Some(dir) = pending.pop() {
        let Ok(mut names) = list(root, &identity, &dir, &mut entries) else {
            result.incomplete = true;
            result.unknown.insert(dir);
            continue;
        };
        if dir.is_empty() {
            result.listed_root = true;
        }
        names.sort_unstable();
        for (name, is_dir) in names {
            if name == ".git" && dir.is_empty() {
                continue;
            }
            if excluded(&name) {
                result.incomplete = true;
                continue;
            }
            let path = if dir.is_empty() {
                name
            } else {
                format!("{dir}/{name}")
            };
            if path.len() > 4096 || path.split('/').count() > 64 {
                result.incomplete = true;
                continue;
            }
            let Some(is_dir) = is_dir else {
                result.incomplete = true;
                result.unknown.insert(path);
                continue;
            };
            if is_dir {
                pending.push(path);
                continue;
            }
            let Ok((bytes, mode)) =
                context::read_bytes(root, &identity, &path, budget.min(FILE_BYTES), || {})
            else {
                result.incomplete = true;
                result.unknown.insert(path);
                continue;
            };
            budget -= bytes.len();
            let text = std::str::from_utf8(&bytes)
                .ok()
                .filter(|text| {
                    text.len() <= TEXT_FILE.min(text_budget)
                        && !text
                            .chars()
                            .any(|c| c.is_control() && !matches!(c, '\r' | '\n' | '\t'))
                })
                .map(str::to_owned);
            if let Some(value) = &text {
                text_budget -= value.len();
            } else {
                result.incomplete = true;
            }
            result.files.insert(
                path,
                FileState {
                    hash: format!("{:x}", Sha256::digest(bytes.as_slice())),
                    text,
                    mode,
                },
            );
        }
    }
    if Handle::from_path(root).ok() != Some(identity) {
        return failed();
    }
    result
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;

    #[test]
    fn captures_exact_bytes_and_relative_names_without_touching_metadata() {
        let dir = tempfile::tempdir().unwrap();
        let root = dir.path().canonicalize().unwrap();
        fs::create_dir(root.join("src")).unwrap();
        fs::create_dir(root.join(".git")).unwrap();
        fs::write(root.join(".git/index"), "unchanged").unwrap();
        fs::write(root.join("src/日本語.txt"), "one\r\n二\n").unwrap();
        fs::write(root.join("plain"), "abc").unwrap();
        let first = capture(&root);
        assert!(!first.incomplete);
        assert_eq!(first.files.len(), 2);
        assert_eq!(
            first.files["src/日本語.txt"].text.as_deref(),
            Some("one\r\n二\n")
        );
        assert_eq!(
            first.files["plain"].hash,
            "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
        );
        assert!(capture(&root) == first);
        assert_eq!(fs::read(root.join(".git/index")).unwrap(), b"unchanged");
        fs::write(root.join("plain"), [0, 255]).unwrap();
        let second = capture(&root);
        assert!(second.incomplete);
        assert!(second.files["plain"].text.is_none());
        assert_eq!(
            second.files["plain"].hash,
            "06eb7d6a69ee19e5fbdf749018d3d2abfa04bcbd1365db312eb86dc7169389b8"
        );
    }

    #[test]
    fn partial_capture_omits_excluded_content_and_bounds_preimages() {
        let dir = tempfile::tempdir().unwrap();
        let root = dir.path().canonicalize().unwrap();
        for name in [
            ".env",
            "secrets.json",
            "App.PEM",
            "credentials.txt",
            "token.json",
        ] {
            fs::write(root.join(name), "omitted").unwrap();
        }
        for name in ["node_modules", "target", "dist", "vendor", ".cache"] {
            fs::create_dir(root.join(name)).unwrap();
            fs::write(root.join(name).join("data"), "omitted").unwrap();
        }
        fs::write(root.join("exact"), vec![b'a'; TEXT_FILE]).unwrap();
        fs::write(root.join("large"), vec![b'a'; TEXT_FILE + 1]).unwrap();
        fs::write(root.join("oversized"), vec![b'a'; FILE_BYTES + 1]).unwrap();
        let state = capture(&root);
        assert!(state.incomplete);
        assert_eq!(state.files.len(), 2);
        assert_eq!(state.files["exact"].text.as_ref().unwrap().len(), TEXT_FILE);
        assert!(state.files["large"].text.is_none());
        assert!(state.missing_is_known("new.rs"));
        assert!(state.missing_is_known("new_folder/new.rs"));
        for name in [
            "oversized",
            "exact",
            "large",
            "target/data",
            ".env",
            "../other",
        ] {
            assert!(!state.missing_is_known(name));
        }
        assert!(!capture(&root.join("absent")).missing_is_known("new.rs"));
        let mut unavailable = state.clone();
        unavailable.unknown.insert("subtree".into());
        assert!(!unavailable.missing_is_known("subtree/child/new.rs"));
        assert!(unavailable.missing_is_known("sibling/new.rs"));
    }

    #[cfg(unix)]
    #[test]
    fn skips_linked_files_and_directories_and_observes_mode_only_changes() {
        use std::os::unix::fs::{symlink, PermissionsExt};
        let dir = tempfile::tempdir().unwrap();
        let outside = tempfile::tempdir().unwrap();
        let root = dir.path().canonicalize().unwrap();
        let target = outside.path().join("marker");
        fs::write(&target, "outside").unwrap();
        symlink(&target, root.join("file_link")).unwrap();
        symlink(outside.path(), root.join("dir_link")).unwrap();
        fs::hard_link(&target, root.join("alias")).unwrap();
        let file = root.join("local");
        fs::write(&file, "local").unwrap();
        fs::set_permissions(&file, fs::Permissions::from_mode(0o600)).unwrap();
        let before = capture(&root);
        assert!(before.incomplete);
        assert_eq!(before.files.len(), 1);
        assert!(!before.missing_is_known("file_link"));
        assert!(!before.missing_is_known("dir_link/marker"));
        assert!(!before.missing_is_known("alias"));
        assert!(before.missing_is_known("sibling"));
        fs::set_permissions(&file, fs::Permissions::from_mode(0o700)).unwrap();
        let after = capture(&root);
        assert_eq!(before.files["local"].hash, after.files["local"].hash);
        assert_eq!(before.files["local"].mode, 0o600);
        assert_eq!(after.files["local"].mode, 0o700);
    }
}
