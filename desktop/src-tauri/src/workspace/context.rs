//! Handle-bound project reads shared by explicit references and local review.
//! No shell or Git filters run while resolving a reference.
use super::Reason;
use same_file::Handle;
use std::{fs::File, io::Read, path::Path};

const LIMIT: usize = 64 * 1024;

/// Why a project path didn't open. Only `present` tells a path that names no
/// file from the rest; a read reports it like any other changed project.
enum Fault {
    Missing,
    Refused(Reason),
}

impl From<Reason> for Fault {
    fn from(reason: Reason) -> Self {
        Self::Refused(reason)
    }
}

impl From<Fault> for Reason {
    fn from(fault: Fault) -> Self {
        match fault {
            Fault::Missing => Self::ProjectChanged,
            Fault::Refused(reason) => reason,
        }
    }
}

pub(super) fn allowed(part: &str) -> bool {
    if part.starts_with('.') || !portable(part) {
        return false;
    }
    let name = part.to_lowercase();
    let stem = name.split('.').next().unwrap_or_default().trim_end();
    !matches!(
        stem,
        "id_rsa" | "id_ed25519" | "id_dsa" | "id_ecdsa" | "netrc" | "auth"
    ) && ![
        "credential",
        "secret",
        "password",
        "private_key",
        "private-key",
        "access_token",
        "api_key",
        "apikey",
    ]
    .iter()
    .any(|marker| name.contains(*marker))
        && !name.split('.').any(|ext| {
            matches!(
                ext,
                "env"
                    | "pem"
                    | "key"
                    | "p12"
                    | "pfx"
                    | "kdbx"
                    | "jks"
                    | "keystore"
                    | "keychain"
                    | "keychain-db"
            )
        })
}

fn portable(part: &str) -> bool {
    // Apply the same portable path policy even on case-sensitive filesystems.
    // Reject alternate data streams, Windows short aliases and device names.
    if part.is_empty()
        || part.ends_with(['.', ' '])
        || part.contains([':', '\\', '~', '*', '?', '"', '<', '>', '|'])
        || part.chars().any(char::is_control)
    {
        return false;
    }
    let name = part.to_lowercase();
    let stem = name.split('.').next().unwrap_or_default().trim_end();
    !matches!(stem, "aux" | "con" | "prn" | "nul" | "conin$" | "conout$")
        && !["com", "lpt"].iter().any(|prefix| {
            stem.strip_prefix(*prefix).is_some_and(|suffix| {
                suffix.chars().count() == 1 && suffix.chars().all(char::is_numeric)
            })
        })
}

#[cfg(unix)]
fn open(root: &Path, path: &str) -> Result<(Handle, Handle), Fault> {
    use std::os::unix::{
        fs::{MetadataExt, OpenOptionsExt},
        io::{AsRawFd, FromRawFd},
    };
    let root_file = File::options()
        .read(true)
        .custom_flags(libc::O_DIRECTORY | libc::O_NOFOLLOW)
        .open(root)
        .map_err(|_| Reason::ProjectChanged)?;
    let root_handle = Handle::from_file(root_file).map_err(|_| Reason::ProjectChanged)?;
    let mut parent = root_handle
        .as_file()
        .try_clone()
        .map_err(|_| Reason::Unavailable)?;
    let device = parent.metadata().map_err(|_| Reason::ProjectChanged)?.dev();
    let mut parts = path.split('/').peekable();
    while let Some(part) = parts.next() {
        let name = std::ffi::CString::new(part).map_err(|_| Reason::Invalid)?;
        let mut flags =
            libc::O_RDONLY | libc::O_NOFOLLOW | libc::O_NONBLOCK | libc::O_CLOEXEC | libc::O_NOCTTY;
        if parts.peek().is_some() {
            flags |= libc::O_DIRECTORY;
        }
        // SAFETY: parent stays open, name is a single validated NUL-terminated
        // component, and openat does not create files or require a mode.
        let fd = unsafe { libc::openat(parent.as_raw_fd(), name.as_ptr(), flags) };
        if fd < 0 {
            // A link on the way reports ENOTDIR or ELOOP, never ENOENT.
            return Err(match std::io::Error::last_os_error().raw_os_error() {
                Some(libc::ENOENT | libc::ENAMETOOLONG) => Fault::Missing,
                _ => Reason::ProjectChanged.into(),
            });
        }
        // SAFETY: successful openat returned a new descriptor owned here.
        parent = unsafe { File::from_raw_fd(fd) };
        let meta = parent.metadata().map_err(|_| Reason::ProjectChanged)?;
        if meta.dev() != device {
            return Err(Reason::Invalid.into());
        }
        if parts.peek().is_none() {
            if meta.is_dir() {
                return Err(Fault::Missing);
            }
            if !meta.is_file() || meta.nlink() != 1 {
                return Err(Reason::Invalid.into());
            }
        }
    }
    Ok((
        root_handle,
        Handle::from_file(parent).map_err(|_| Reason::ProjectChanged)?,
    ))
}

#[cfg(windows)]
fn open(root: &Path, path: &str) -> Result<(Handle, Handle), Fault> {
    use std::os::windows::{
        fs::{MetadataExt, OpenOptionsExt},
        io::AsRawHandle,
    };
    use std::path::{Component, Prefix};
    use windows_sys::Win32::Storage::FileSystem::{
        GetFileInformationByHandle, BY_HANDLE_FILE_INFORMATION, FILE_ATTRIBUTE_REPARSE_POINT,
        FILE_FLAG_BACKUP_SEMANTICS, FILE_FLAG_OPEN_REPARSE_POINT, FILE_READ_ATTRIBUTES,
        FILE_SHARE_READ,
    };
    if !matches!(root.components().next(),Some(Component::Prefix(p)) if matches!(p.kind(),Prefix::Disk(_) | Prefix::VerbatimDisk(_)))
    {
        return Err(Reason::Invalid.into());
    }
    // Hold each directory without write/delete sharing while opening descendants.
    // OPEN_REPARSE_POINT applies only to the last component of each open.
    let mut parents = Vec::new();
    let mut current = std::path::PathBuf::new();
    let mut root_handle = None;
    // Explicit pushes also handle verbatim Windows canonical paths.
    let mut target = root.to_owned();
    for part in path.split('/') {
        target.push(part);
    }
    for part in target.components() {
        current.push(part);
        if matches!(part, Component::Prefix(_)) {
            continue;
        }
        let leaf = current == target;
        let mut options = File::options();
        if leaf {
            options.read(true);
        } else {
            options.access_mode(FILE_READ_ATTRIBUTES);
        }
        let file = options
            .share_mode(FILE_SHARE_READ)
            .custom_flags(FILE_FLAG_OPEN_REPARSE_POINT | FILE_FLAG_BACKUP_SEMANTICS)
            .open(&current)
            .map_err(|e| {
                if e.kind() == std::io::ErrorKind::NotFound && root_handle.is_some() {
                    Fault::Missing
                } else {
                    Reason::ProjectChanged.into()
                }
            })?;
        let meta = file.metadata().map_err(|_| Reason::ProjectChanged)?;
        if meta.file_attributes() & FILE_ATTRIBUTE_REPARSE_POINT != 0 || (!leaf && !meta.is_dir()) {
            return Err(Reason::Invalid.into());
        }
        if leaf {
            if meta.is_dir() {
                return Err(Fault::Missing);
            }
            let mut info = BY_HANDLE_FILE_INFORMATION::default();
            // SAFETY: file owns a live handle and info is writable for this call.
            if !meta.is_file()
                || unsafe { GetFileInformationByHandle(file.as_raw_handle(), &mut info) } == 0
                || info.nNumberOfLinks != 1
            {
                return Err(Reason::Invalid.into());
            }
            return Ok((
                root_handle.ok_or(Reason::ProjectChanged)?,
                Handle::from_file(file).map_err(|_| Reason::ProjectChanged)?,
            ));
        }
        if current == root {
            root_handle = Some(Handle::from_file(file).map_err(|_| Reason::ProjectChanged)?);
        } else {
            parents.push(file);
        }
    }
    Err(Reason::Invalid.into())
}

/// Whether a word written after `@` names a file in the project. Nothing is read
/// and no link is followed. What can't be told counts as a file, so the developer
/// still chooses; a folder has nothing to preview and counts as none.
pub(super) fn present(root: &Path, path: &str) -> bool {
    if path.contains('\0') {
        return false;
    }
    let inside = match Path::new(path).strip_prefix(root) {
        Ok(rest) => rest.to_str().unwrap_or(path),
        // An absolute path elsewhere, or an import alias such as @/components.
        Err(_) if path.starts_with('/') => return false,
        Err(_) => path,
    };
    let parts: Vec<&str> = inside
        .split('/')
        .filter(|part| !matches!(*part, "" | "."))
        .collect();
    if parts.is_empty() {
        return false;
    }
    if path.len() > 4096 || parts.len() > 64 || parts.contains(&"..") {
        return true;
    }
    // Windows opens devices, streams and short names by spelling alone.
    #[cfg(windows)]
    {
        if parts
            .iter()
            .any(|part| part.contains(['*', '?', '"', '<', '>', '|']))
        {
            return false;
        }
        if !parts.iter().all(|part| portable(part)) {
            return true;
        }
    }
    match open(root, &parts.join("/")) {
        Ok(_) => true,
        Err(Fault::Missing) => false,
        Err(Fault::Refused(_)) => true,
    }
}

pub(super) fn read(
    root: &Path,
    identity: &Handle,
    path: &str,
    start: Option<usize>,
    end: Option<usize>,
) -> Result<String, Reason> {
    snapshot(root, identity, path, start, end, || {})
}

pub(super) fn read_bytes(
    root: &Path,
    identity: &Handle,
    path: &str,
    limit: usize,
    after_open: impl FnOnce(),
) -> Result<(zeroize::Zeroizing<Vec<u8>>, u32), Reason> {
    if !root.is_absolute()
        || path.len() > 4096
        || path.split('/').count() > 64
        || !path.split('/').all(allowed)
    {
        return Err(Reason::Invalid);
    }
    let handles = open(root, path)?;
    if &handles.0 != identity {
        return Err(Reason::ProjectChanged);
    }
    let file = handles.1.as_file();
    let version = |file: &File| {
        let meta = file.metadata().map_err(|_| Reason::ProjectChanged)?;
        let modified = meta.modified().map_err(|_| Reason::ProjectChanged)?;
        #[cfg(unix)]
        {
            use std::os::unix::fs::MetadataExt;
            Ok::<_, Reason>((
                meta.len(),
                meta.mode() & 0o7777,
                modified,
                meta.ctime(),
                meta.ctime_nsec(),
            ))
        }
        #[cfg(windows)]
        Ok::<_, Reason>((
            meta.len(),
            u32::from(meta.permissions().readonly()),
            modified,
        ))
    };
    let before = version(file)?;
    if before.0 > limit as u64 {
        return Err(Reason::Invalid);
    }
    after_open();
    let mut bytes = zeroize::Zeroizing::new(Vec::with_capacity(before.0 as usize + 1));
    file.take(before.0 + 1)
        .read_to_end(&mut bytes)
        .map_err(|_| Reason::Invalid)?;
    if bytes.len() as u64 != before.0 || open(root, path)? != handles || version(file)? != before {
        return Err(Reason::ProjectChanged);
    }
    Ok((bytes, before.1))
}

fn snapshot(
    root: &Path,
    identity: &Handle,
    path: &str,
    start: Option<usize>,
    end: Option<usize>,
    after_open: impl FnOnce(),
) -> Result<String, Reason> {
    let range = match (start, end) {
        (None, None) => None,
        (Some(first), last)
            if first > 0 && last.unwrap_or(first) >= first && last.unwrap_or(first) <= LIMIT =>
        {
            Some((first, last.unwrap_or(first)))
        }
        _ => return Err(Reason::Invalid),
    };
    let (bytes, _) = read_bytes(root, identity, path, LIMIT, after_open)?;
    let text = std::str::from_utf8(&bytes).map_err(|_| Reason::Invalid)?;
    if text
        .chars()
        .any(|c| c.is_control() && !matches!(c, '\t' | '\r' | '\n'))
    {
        return Err(Reason::Invalid);
    }
    let Some((first, last)) = range else {
        return Ok(text.to_owned());
    };
    let mut result = String::new();
    for (index, line) in text.split_inclusive('\n').enumerate() {
        if index + 1 >= first {
            result.push_str(line);
        }
        if index + 1 == last {
            return Ok(result);
        }
    }
    Err(Reason::Invalid)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;

    #[test]
    fn exact_ranges_preserve_line_endings_and_exclude_neighbors() {
        let dir = tempfile::tempdir().unwrap();
        let root = dir.path().canonicalize().unwrap();
        let id = Handle::from_path(&root).unwrap();
        fs::create_dir(root.join("src")).unwrap();
        let name = "src/日本語.txt";
        let contents = "decoy\r\nselected\r\nline 3\nother";
        fs::write(root.join(name), contents).unwrap();
        let select = |a, b| read(&root, &id, name, a, b);
        assert_eq!(select(None, None).unwrap(), contents);
        assert_eq!(select(Some(2), None).unwrap(), "selected\r\n");
        assert_eq!(select(Some(2), Some(3)).unwrap(), "selected\r\nline 3\n");
        assert_eq!(select(Some(4), Some(4)).unwrap(), "other");
        for (start, end) in [
            (None, Some(1)),
            (Some(0), None),
            (Some(3), Some(2)),
            (Some(1), Some(5)),
            (Some(usize::MAX), None),
        ] {
            assert!(select(start, end).is_err());
        }
    }

    #[test]
    fn rejects_unsafe_paths_and_non_text_or_oversized_input() {
        for part in [
            "",
            ".",
            "..",
            ".env",
            "foo.env.local",
            "app.PEM",
            "auth.json",
            "id_ed25519",
            "credentials.json",
            "secret",
            "a:b",
            "C:",
            "NUL.txt",
            "com2",
            "PRN ",
            "a\\b",
            "folder.",
            "foo~1",
            "*.md",
        ] {
            assert!(!allowed(part), "{part}");
        }
        let dir = tempfile::tempdir().unwrap();
        let root = dir.path().canonicalize().unwrap();
        let id = Handle::from_path(&root).unwrap();
        let f = root.join("data");
        let selected = || read(&root, &id, "data", None, None);
        for size in [LIMIT - 1, LIMIT, LIMIT + 1] {
            fs::write(&f, vec![b'a'; size]).unwrap();
            assert_eq!(selected().is_ok(), size <= LIMIT);
        }
        for bytes in [&[0_u8][..], &[0xff], &[0x1b]] {
            fs::write(&f, bytes).unwrap();
            assert!(selected().is_err());
        }
        fs::write(&f, "file").unwrap();
        fs::hard_link(&f, root.join("alias")).unwrap();
        assert!(selected().is_err());
    }

    #[test]
    fn only_a_word_that_names_a_project_file_is_present() {
        let dir = tempfile::tempdir().unwrap();
        let outside = tempfile::tempdir().unwrap();
        fs::write(outside.path().join("data"), "sentinel").unwrap();
        let root = dir.path().canonicalize().unwrap();
        fs::create_dir_all(root.join("src/media")).unwrap();
        for file in ["README.md", ".env", "src/main.rs"] {
            fs::write(root.join(file), "x").unwrap();
        }
        for word in [
            "types/node",
            "Injectable",
            "Injectable()",
            "media",
            "tanstack/react-query",
            "dana",
            "/components/ui/button",
            "/etc/passwd",
            "secrets-team",
            "src",
            "src/media",
            "src/other.rs",
            ".github",
            ".",
        ] {
            assert!(!present(&root, word), "{word}");
        }
        // A private file can't be previewed, but sending its name still takes a choice.
        let absolute = root.join("README.md");
        for file in [
            "README.md",
            "./README.md",
            ".env",
            "src/main.rs",
            absolute.to_str().unwrap(),
            "../README.md",
        ] {
            assert!(present(&root, file), "{file}");
        }
        #[cfg(unix)]
        {
            std::os::unix::fs::symlink(outside.path(), root.join("linked")).unwrap();
            std::os::unix::fs::symlink(outside.path().join("data"), root.join("link")).unwrap();
            // The answer is the same whether or not the file outside exists.
            for path in ["linked/data", "linked/missing", "link"] {
                assert!(present(&root, path), "{path}");
            }
        }
        // A project that is gone can't show that a word names nothing.
        drop(dir);
        assert!(present(&root, "types/node"));
    }

    #[test]
    fn replacement_project_is_not_the_selected_directory() {
        let dir = tempfile::tempdir().unwrap();
        let root = dir.path().canonicalize().unwrap();
        let other = tempfile::tempdir().unwrap();
        let id = Handle::from_path(other.path()).unwrap();
        fs::write(root.join("data"), "outside").unwrap();
        assert!(read(&root, &id, "data", None, None).is_err());
    }

    #[test]
    fn a_writer_cannot_change_the_snapshot_between_open_and_read() {
        let dir = tempfile::tempdir().unwrap();
        let root = dir.path().canonicalize().unwrap();
        let id = Handle::from_path(&root).unwrap();
        let file = root.join("selected");
        fs::write(&file, "old").unwrap();
        let result = snapshot(&root, &id, "selected", None, None, || {
            let write = fs::write(&file, "replacement");
            #[cfg(unix)]
            write.unwrap();
            #[cfg(windows)]
            assert!(write.is_err());
        });
        #[cfg(unix)]
        assert!(result.is_err());
        #[cfg(windows)]
        assert_eq!(result.unwrap(), "old");
    }

    #[cfg(unix)]
    #[test]
    fn swapped_leaf_or_parent_link_cannot_redirect_an_open_snapshot() {
        for parent in [false, true] {
            let dir = tempfile::tempdir().unwrap();
            let outside = tempfile::tempdir().unwrap();
            let root = dir.path().canonicalize().unwrap();
            let id = Handle::from_path(&root).unwrap();
            fs::create_dir(root.join("dir")).unwrap();
            fs::write(root.join("dir/data"), "selected").unwrap();
            fs::write(outside.path().join("data"), "sentinel").unwrap();
            let result = snapshot(&root, &id, "dir/data", None, None, || {
                let (original, redirect) = if parent {
                    (root.join("dir"), outside.path().to_owned())
                } else {
                    (root.join("dir/data"), outside.path().join("data"))
                };
                fs::rename(&original, root.join("moved")).unwrap();
                std::os::unix::fs::symlink(redirect, original).unwrap();
            });
            assert!(result.is_err());
            assert!(read(&root, &id, "dir/data", None, None).is_err());
        }
    }

    #[cfg(windows)]
    #[test]
    fn junction_cannot_redirect_a_selection() {
        let dir = tempfile::tempdir().unwrap();
        let root = dir.path().canonicalize().unwrap();
        let outside = tempfile::tempdir().unwrap();
        fs::write(outside.path().join("data"), "sentinel").unwrap();
        let id = Handle::from_path(&root).unwrap();
        assert!(std::process::Command::new("cmd.exe")
            .current_dir(dir.path())
            .args(["/d", "/c", "mklink", "/J", "alias"])
            .arg(outside.path())
            .status()
            .unwrap()
            .success());
        assert!(read(&root, &id, "alias/data", None, None).is_err());
    }
}
