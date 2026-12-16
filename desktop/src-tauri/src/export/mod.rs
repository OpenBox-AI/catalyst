//! Private staging and atomic publication for desktop backup files.

use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::time::SystemTime;

use same_file::Handle;

#[cfg(target_os = "macos")]
mod macos;
#[cfg(windows)]
mod windows;

pub(crate) const STAGE_PREFIX: &str = ".openbox-export-";

#[derive(Debug, PartialEq, Eq)]
pub enum ExportError {
    InvalidRequest,
    ProtectedDestination,
    ExportFailed,
}

#[derive(PartialEq, Eq)]
struct ExistingFile {
    handle: Handle,
    modified: SystemTime,
    len: u64,
}

impl ExistingFile {
    fn at(path: &Path) -> Result<Option<Self>, ExportError> {
        let listed = match fs::symlink_metadata(path) {
            Ok(listed) if listed.is_file() => listed,
            Ok(_) => return Err(ExportError::ProtectedDestination),
            Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(None),
            Err(_) => return Err(ExportError::ExportFailed),
        };
        let handle = Handle::from_path(path).map_err(|_| ExportError::ExportFailed)?;
        let opened = handle
            .as_file()
            .metadata()
            .map_err(|_| ExportError::ExportFailed)?;
        let modified = listed.modified().map_err(|_| ExportError::ExportFailed)?;
        if !opened.is_file()
            || opened.modified().ok() != Some(modified)
            || listed.len() != opened.len()
        {
            return Err(ExportError::ProtectedDestination);
        }
        Ok(Some(Self {
            handle,
            modified,
            len: listed.len(),
        }))
    }
}

pub(crate) struct Destination {
    pub(crate) path: PathBuf,
    parent: Handle,
    existing: Option<ExistingFile>,
}

impl Destination {
    pub(crate) fn new(picked: &Path, extension: &str) -> Result<Self, ExportError> {
        if !picked.is_absolute()
            || !picked
                .extension()
                .is_some_and(|suffix| suffix.eq_ignore_ascii_case(extension))
        {
            return Err(ExportError::InvalidRequest);
        }
        let filename = picked.file_name().ok_or(ExportError::InvalidRequest)?;
        // An alternate stream on Windows is part of an existing file.
        if cfg!(windows) && filename.to_string_lossy().contains(':') {
            return Err(ExportError::ProtectedDestination);
        }
        let parent = picked.parent().ok_or(ExportError::InvalidRequest)?;
        let parent = fs::canonicalize(parent).map_err(|_| ExportError::ExportFailed)?;
        let path = parent.join(filename);
        let parent = Handle::from_path(parent).map_err(|_| ExportError::ExportFailed)?;
        let existing = ExistingFile::at(&path)?;
        Ok(Self {
            path,
            parent,
            existing,
        })
    }

    fn parent_path(&self) -> &Path {
        self.path.parent().expect("validated destination parent")
    }

    fn check_parent(&self) -> Result<(), ExportError> {
        let current =
            Handle::from_path(self.parent_path()).map_err(|_| ExportError::ExportFailed)?;
        if current != self.parent {
            return Err(ExportError::ProtectedDestination);
        }
        Ok(())
    }

    pub(crate) fn stage(&self) -> Result<tempfile::TempDir, ExportError> {
        self.check_parent()?;
        private_stage_in(self.parent_path())
    }

    pub(crate) fn publish(&self, staged: &Path) -> Result<(), ExportError> {
        self.check_parent()?;
        if ExistingFile::at(&self.path)? != self.existing {
            return Err(ExportError::ProtectedDestination);
        }

        // The save panel confirms replacing an existing file. A new name must
        // still use a no-replace move if a file appears after the panel closes.
        let path =
            tempfile::TempPath::try_from_path(staged).map_err(|_| ExportError::ExportFailed)?;
        let result = if self.existing.is_some() {
            path.persist(&self.path)
        } else {
            path.persist_noclobber(&self.path)
        };
        result.map_err(|error| match error.error.kind() {
            io::ErrorKind::AlreadyExists => ExportError::ProtectedDestination,
            _ => ExportError::ExportFailed,
        })
    }
}

pub(crate) fn private_stage_in(parent: &Path) -> Result<tempfile::TempDir, ExportError> {
    let mut builder = tempfile::Builder::new();
    builder.prefix(STAGE_PREFIX);
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        builder.permissions(fs::Permissions::from_mode(0o700));
    }
    let stage = builder
        .tempdir_in(parent)
        .map_err(|_| ExportError::ExportFailed)?;
    #[cfg(target_os = "macos")]
    fs::File::open(stage.path())
        .and_then(|directory| macos::clear_acl(&directory))
        .map_err(|_| ExportError::ExportFailed)?;
    #[cfg(windows)]
    windows::owner_only(stage.path(), true).map_err(|_| ExportError::ExportFailed)?;
    Ok(stage)
}

pub(crate) fn prepare_output(staged: &Path) -> Result<(), ExportError> {
    let listed = fs::symlink_metadata(staged).map_err(|_| ExportError::ExportFailed)?;
    if !listed.is_file() || listed.len() == 0 {
        return Err(ExportError::ExportFailed);
    }
    let file = fs::OpenOptions::new()
        .write(true)
        .open(staged)
        .map_err(|_| ExportError::ExportFailed)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        file.set_permissions(fs::Permissions::from_mode(0o600))
            .map_err(|_| ExportError::ExportFailed)?;
    }
    #[cfg(target_os = "macos")]
    macos::clear_acl(&file).map_err(|_| ExportError::ExportFailed)?;
    #[cfg(windows)]
    windows::owner_only(staged, false).map_err(|_| ExportError::ExportFailed)?;
    file.sync_all().map_err(|_| ExportError::ExportFailed)
}

#[cfg(test)]
mod tests;
