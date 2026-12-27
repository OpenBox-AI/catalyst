//! Installs the CLI bundled in the app to the one stable path hooks record
//! (`~/.local/bin/openbox`, the same path as install.sh), and the signed confirmation
//! helper beside it on macOS. Hooks use the stable path. Desktop commands
//! requiring a matching bundle are selected by [`requires_bundled_cli`].

use std::fmt;
use std::fs;
use std::io::{self, Read};
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::time::{Duration, Instant};

use semver::Version;
use serde::Serialize;

pub const CLI_NAME: &str = if cfg!(windows) {
    "openbox.exe"
} else {
    "openbox"
};
pub const CONFIRM_NAME: &str = "openbox-confirm";
pub const LANE_NAME: &str = "openbox-lane.exe";

const BINARY_BACKUP: &str = ".openbox-desktop-binary-backup";
const BINARY_NAMES: [&str; 3] = [CONFIRM_NAME, LANE_NAME, CLI_NAME];

/// How long `openbox version --json` may take before the copy counts as unreadable.
const PROBE_TIMEOUT: Duration = Duration::from_secs(10);

#[derive(Debug)]
pub enum InstallError {
    NoHome,
    BundledMissing(PathBuf),
    BundledUnreadable(PathBuf),
    ProtectionCompatibility,
    Io {
        action: &'static str,
        path: PathBuf,
        source: io::Error,
    },
}

impl fmt::Display for InstallError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            InstallError::NoHome => write!(f, "cannot find your home folder (HOME is not set)"),
            InstallError::BundledMissing(p) => {
                write!(f, "this app has no bundled Catalyst CLI at {}", p.display())
            }
            InstallError::BundledUnreadable(p) => write!(
                f,
                "the bundled Catalyst CLI at {} did not report its version",
                p.display()
            ),
            InstallError::ProtectionCompatibility => write!(f,
                "Catalyst kept its CLI and confirmation helper: this replacement cannot prove session-protection compatibility. Use a build that supports session protection; incompatible downgrades are not supported, even when no presets are currently active."),
            InstallError::Io {
                action,
                path,
                source,
            } => write!(f, "{action} {}: {source}", path.display()),
        }
    }
}

impl std::error::Error for InstallError {}

pub fn home_dir() -> Option<PathBuf> {
    let var = if cfg!(windows) { "USERPROFILE" } else { "HOME" };
    std::env::var_os(var)
        .filter(|v| !v.is_empty())
        .map(PathBuf::from)
}

/// The OpenBox home as the CLI resolves it: `OPENBOX_HOME` when it is an
/// absolute path, else `~/.openbox`; None for a relative `OPENBOX_HOME`, which
/// the CLI refuses.
pub fn openbox_home(openbox_home: Option<String>, home: Option<PathBuf>) -> Option<PathBuf> {
    match openbox_home.filter(|p| !p.is_empty()) {
        Some(p) if Path::new(&p).is_absolute() => Some(PathBuf::from(p)),
        Some(_) => None,
        None => Some(home?.join(".openbox")),
    }
}

pub fn stable_dir(home: &Path) -> PathBuf {
    home.join(".local").join("bin")
}

/// The CLI installed for the user's command line.
pub fn cli_path() -> Result<PathBuf, InstallError> {
    Ok(stable_dir(&home_dir().ok_or(InstallError::NoHome)?).join(CLI_NAME))
}

/// What `openbox version --json` said about one copy of the CLI.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Probed {
    Missing,
    Unparseable,
    Version(Version, u64),
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Reason {
    Missing,
    Older,
    Unparseable,
    DevBuild,
    DesktopApproval,
    SessionProtection,
    LocalStoreCompatibility,
    BundledProviderRuntime,
    BundledBinaryIdentity,
    Forced,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(tag = "action", content = "reason", rename_all = "snake_case")]
pub enum Decision {
    Install(Reason),
    Current,
    /// The installed CLI is newer; it is kept until the developer confirms a replace.
    InstalledNewer,
}

/// A development build of the app always installs its CLI.
pub fn is_dev(v: &Version) -> bool {
    v.pre.as_str().split('.').any(|p| p == "dev")
}

pub fn parse_version(stdout: &str) -> Option<Version> {
    let line = stdout.lines().find(|l| !l.trim().is_empty())?;
    let doc: serde_json::Value = serde_json::from_str(line).ok()?;
    let raw = doc.get("version")?.as_str()?;
    Version::parse(raw.trim().trim_start_matches('v')).ok()
}

/// Absent capability in a valid legacy version document means version zero.
/// Unknown/future evidence cannot authorize replacement or helper repair.
pub(crate) fn protection_version(stdout: &str) -> Option<u64> {
    let doc: serde_json::Value = serde_json::from_str(stdout.trim()).ok()?;
    if doc.get("schema_version")?.as_u64()? != 1 || parse_version(stdout).is_none() {
        return None;
    }
    match doc.get("session_protection_version") {
        None => Some(0),
        Some(value) => match value.as_u64()? {
            0 => Some(0),
            1 => Some(1),
            _ => None,
        },
    }
}

pub fn decide(bundled: &Version, installed: &Probed) -> Decision {
    if is_dev(bundled) {
        return Decision::Install(Reason::DevBuild);
    }
    match installed {
        Probed::Missing => Decision::Install(Reason::Missing),
        Probed::Unparseable => Decision::Install(Reason::Unparseable),
        Probed::Version(v, _) => match v.cmp_precedence(bundled) {
            std::cmp::Ordering::Less => Decision::Install(Reason::Older),
            std::cmp::Ordering::Equal => Decision::Current,
            std::cmp::Ordering::Greater => Decision::InstalledNewer,
        },
    }
}

/// Runs `<bin> version --json` with a timeout.
pub fn probe_version(bin: &Path) -> Probed {
    match probe_version_document(bin) {
        Ok(out) => match (parse_version(&out), protection_version(&out)) {
            (Some(version), Some(protection)) => Probed::Version(version, protection),
            _ => Probed::Unparseable,
        },
        Err(reason) => reason,
    }
}

pub(crate) fn probe_version_document(bin: &Path) -> Result<String, Probed> {
    if !bin.exists() {
        return Err(Probed::Missing);
    }
    let mut command = crate::no_console::command(bin);
    // A retained Mac CLI may still trace version queries. Its metadata probe
    // must not recreate the user's trace after uninstall, even for that binary.
    #[cfg(target_os = "macos")]
    command.env("OPENBOX_TRACE_DIR", "/dev/null");
    let mut child = match command
        .args(["version", "--json"])
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .spawn()
    {
        Ok(c) => c,
        Err(e) if e.kind() == io::ErrorKind::NotFound => return Err(Probed::Missing),
        Err(_) => return Err(Probed::Unparseable),
    };
    let start = Instant::now();
    loop {
        match child.try_wait() {
            Ok(Some(status)) if status.success() => break,
            Ok(Some(_)) | Err(_) => return Err(Probed::Unparseable),
            Ok(None) if start.elapsed() > PROBE_TIMEOUT => {
                let _ = child.kill();
                let _ = child.wait();
                return Err(Probed::Unparseable);
            }
            Ok(None) => std::thread::sleep(Duration::from_millis(20)),
        }
    }
    let mut out = String::new();
    if let Some(mut stdout) = child.stdout.take() {
        if io::Read::read_to_string(&mut stdout, &mut out).is_err() {
            return Err(Probed::Unparseable);
        }
    }
    Ok(out)
}

fn io_err<'a>(action: &'static str, path: &'a Path) -> impl FnOnce(io::Error) -> InstallError + 'a {
    move |source| InstallError::Io {
        action,
        path: path.to_path_buf(),
        source,
    }
}

/// Copies `src` into `dir/name` through a temp file in the same directory and
/// a rename, so a hook never runs a half-written binary.
pub fn replace_binary(src: &Path, dir: &Path, name: &str) -> Result<PathBuf, InstallError> {
    fs::create_dir_all(dir).map_err(io_err("create", dir))?;
    let dest = dir.join(name);
    let tmp = dir.join(format!(".{name}.new.{}", std::process::id()));
    let result = (|| {
        fs::copy(src, &tmp).map_err(io_err("copy to", &tmp))?;
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            fs::set_permissions(&tmp, fs::Permissions::from_mode(0o755))
                .map_err(io_err("chmod", &tmp))?;
        }
        #[cfg(windows)]
        if name == LANE_NAME {
            // Task Scheduler can report the same executable path after its
            // file was replaced. Give the new lane image a fresh write time
            // so the supervisor can compare it with the process start time.
            fs::OpenOptions::new()
                .write(true)
                .open(&tmp)
                .and_then(|file| file.set_modified(std::time::SystemTime::now()))
                .map_err(io_err("stamp lane runtime", &tmp))?;
        }
        swap_binary(&tmp, &dest, dir, name)
    })();
    if result.is_err() {
        let _ = fs::remove_file(&tmp);
    }
    result.map(|_| dest)
}

pub(crate) fn same_binary(first: &Path, second: &Path) -> io::Result<bool> {
    let mut first = fs::File::open(first)?;
    let mut second = fs::File::open(second)?;
    let length = first.metadata()?.len();
    if length != second.metadata()?.len() {
        return Ok(false);
    }
    let mut remaining = length;
    let mut first_chunk = [0; 64 * 1024];
    let mut second_chunk = [0; 64 * 1024];
    while remaining > 0 {
        let len = remaining.min(first_chunk.len() as u64) as usize;
        first.read_exact(&mut first_chunk[..len])?;
        second.read_exact(&mut second_chunk[..len])?;
        if first_chunk[..len] != second_chunk[..len] {
            return Ok(false);
        }
        remaining -= len as u64;
    }
    Ok(first.metadata()?.len() == length && second.metadata()?.len() == length)
}

fn swap_binary(src: &Path, dest: &Path, _dir: &Path, _name: &str) -> Result<(), InstallError> {
    #[cfg(windows)]
    return running::swap(src, dest, _dir, _name);
    #[cfg(not(windows))]
    fs::rename(src, dest).map_err(io_err("replace", dest))
}

/// Windows refuses to overwrite an executable while it runs, and the lane
/// services, hooks and workers run the installed CLI, so a plain rename onto
/// it fails with "Access is denied". A running executable can still be
/// renamed: the old copy moves aside, the new one takes its name, and the old
/// copy is deleted once nothing runs it (now, or on a later replace).
/// Built for tests everywhere; elsewhere a rename replaces a running binary.
#[cfg(any(windows, test))]
mod running {
    use super::{fs, io, io_err, Duration, InstallError, Instant, Path};

    fn move_aside(live: &Path, aside: &Path) -> io::Result<()> {
        let deadline = Instant::now() + Duration::from_secs(3);
        loop {
            match fs::rename(live, aside) {
                // A probe or another reader may briefly deny delete sharing.
                // Wait only while the installed path is still untouched.
                Err(error) if error.raw_os_error() == Some(32) && Instant::now() < deadline => {
                    std::thread::sleep(Duration::from_millis(50));
                }
                result => return result,
            }
        }
    }

    pub fn swap(tmp: &Path, dest: &Path, dir: &Path, name: &str) -> Result<(), InstallError> {
        sweep(dir, name);
        let old = aside_path(dir, name).map_err(io_err("allocate set-aside path", dest))?;
        let moved = match move_aside(dest, &old) {
            Ok(()) => true,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => false,
            Err(e) => return Err(io_err("move aside", dest)(e)),
        };
        if let Err(e) = fs::rename(tmp, dest) {
            if moved {
                let _ = fs::rename(&old, dest);
            }
            return Err(io_err("replace", dest)(e));
        }
        if moved {
            let _ = fs::remove_file(&old);
        }
        Ok(())
    }

    #[cfg(windows)]
    pub fn retire(dest: &Path, dir: &Path, name: &str) -> std::io::Result<()> {
        sweep(dir, name);
        let old = aside_path(dir, name)?;
        move_aside(dest, &old)?;
        let _ = fs::remove_file(old);
        Ok(())
    }

    fn aside_path(dir: &Path, name: &str) -> std::io::Result<std::path::PathBuf> {
        // Rollback may need to set aside another image while Windows still
        // holds the one moved during installation.
        let temporary = tempfile::Builder::new()
            .prefix(&format!(".{name}.old."))
            .tempfile_in(dir)?
            .into_temp_path();
        let path = temporary.to_path_buf();
        temporary.close()?;
        Ok(path)
    }

    /// Deletes earlier set-aside copies of `name`; one still running stays
    /// until a later replace or remove.
    pub fn sweep(dir: &Path, name: &str) {
        let prefix = format!(".{name}.old.");
        let Ok(entries) = fs::read_dir(dir) else {
            return;
        };
        for entry in entries.flatten() {
            if entry.file_name().to_string_lossy().starts_with(&prefix) {
                let _ = fs::remove_file(entry.path());
            }
        }
    }
}

/// Where the app's own copies live, and the home they install into.
pub struct Paths {
    pub home: PathBuf,
    pub bundled_cli: PathBuf,
    /// The signed confirmation helper on macOS.
    pub bundled_confirm: Option<PathBuf>,
    /// GUI-subsystem Go runtime for Windows scheduled lanes.
    pub bundled_lane: Option<PathBuf>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Report {
    pub decision: Decision,
    pub bundled_version: String,
    /// The installed version before this run, if it reported one.
    pub installed_version: Option<String>,
    pub cli_path: PathBuf,
    pub replaced: bool,
    pub confirm_installed: bool,
    #[serde(skip)]
    lane_installed: bool,
}

/// Installs the bundled CLI when the stable copy is missing, older,
/// unreadable, or the app is a dev build; `force` replaces a newer copy after
/// the developer confirmed it.
fn supports_desktop_approval(bin: &Path) -> bool {
    probe_version_document(bin)
        .ok()
        .and_then(|out| serde_json::from_str::<serde_json::Value>(out.trim()).ok())
        .and_then(|doc| doc["desktop_approval"].as_bool())
        .unwrap_or(false)
}

fn provider_runtime_manifest(bin: &Path) -> Option<String> {
    let raw = probe_version_document(bin).ok()?;
    let doc: serde_json::Value = serde_json::from_str(raw.trim()).ok()?;
    if doc["schema_version"] != 1 {
        return None;
    }
    let digest = doc["provider_runtime_manifest_sha256"].as_str()?;
    (digest.len() == 64 && digest.bytes().all(|b| b.is_ascii_hexdigit() && !b.is_ascii_uppercase()))
        .then(|| digest.to_owned())
}

fn assert_provider_runtime_compatible(paths: &Paths) -> Result<(), String> {
    let expected = provider_runtime_manifest(&paths.bundled_cli)
        .ok_or("This Catalyst app has no compatible bundled runtime manifest.")?;
    let stable = stable_dir(&paths.home).join(CLI_NAME);
    if provider_runtime_manifest(&stable).as_deref() != Some(expected.as_str()) {
        return Err("Update the Catalyst command-line helper to use bundled agents.".into());
    }
    Ok(())
}

pub(crate) async fn require_provider_runtime_compatible(app: &tauri::AppHandle) -> Result<(), String> {
    let paths = app_paths(app)?;
    tauri::async_runtime::spawn_blocking(move || assert_provider_runtime_compatible(&paths))
        .await.map_err(|e| e.to_string())?
}

pub fn ensure(
    paths: &Paths,
    probe: &dyn Fn(&Path) -> Probed,
    force: bool,
) -> Result<Report, InstallError> {
    ensure_with_reason(paths, probe, force.then_some(Reason::Forced), None, false)
}

pub(crate) fn ensure_with_reason(
    paths: &Paths,
    probe: &dyn Fn(&Path) -> Probed,
    reason: Option<Reason>,
    // Recheck the version evidence immediately before replacing either executable.
    expected: Option<(&Probed, &Probed)>,
    keep_backup: bool,
) -> Result<Report, InstallError> {
    if !paths.bundled_cli.exists() {
        return Err(InstallError::BundledMissing(paths.bundled_cli.clone()));
    }
    recover_binaries(paths)?;
    let bundled_probe = probe(&paths.bundled_cli);
    let (bundled, bundled_protection) = match bundled_probe.clone() {
        Probed::Version(v, protection) => (v, protection),
        _ => return Err(InstallError::BundledUnreadable(paths.bundled_cli.clone())),
    };
    let dir = stable_dir(&paths.home);
    let dest = dir.join(CLI_NAME);
    let installed = match fs::symlink_metadata(&dest) {
        Ok(_) => match probe(&dest) {
            Probed::Missing => Probed::Unparseable,
            evidence => evidence,
        },
        Err(error) if error.kind() == io::ErrorKind::NotFound => Probed::Missing,
        Err(_) => Probed::Unparseable,
    };
    if expected.is_some_and(|(bundle, stable)| bundle != &bundled_probe || stable != &installed) {
        return Err(InstallError::ProtectionCompatibility);
    }
    let runtime_manifest = provider_runtime_manifest(&paths.bundled_cli);
    let mut decision = if let Some(reason) = reason {
        Decision::Install(reason)
    } else if runtime_manifest.is_some()
        && matches!(&installed, Probed::Version(v, _) if v.cmp_precedence(&bundled).is_gt())
    {
        Decision::InstalledNewer
    } else {
        decide(&bundled, &installed)
    };
    if decision == Decision::Current
        && bundled_protection == 1
        && matches!(installed, Probed::Version(_, 0))
    {
        decision = Decision::Install(Reason::SessionProtection);
    }
    if cfg!(target_os = "macos")
        && decision == Decision::Current
        && supports_desktop_approval(&paths.bundled_cli)
        && !supports_desktop_approval(&dest)
    {
        decision = Decision::Install(Reason::DesktopApproval);
    }
    if decision == Decision::Current {
        if let Some(expected) = runtime_manifest {
            if provider_runtime_manifest(&dest).as_deref() != Some(expected.as_str()) {
                decision = Decision::Install(Reason::BundledProviderRuntime);
            } else if !matches_source(&paths.bundled_cli, &dest)? {
                decision = Decision::Install(Reason::BundledBinaryIdentity);
            }
        }
    }

    // A zero-active snapshot is not permission to downgrade: a new preset
    // can be created between that read and replacement. Keep the capable
    // enforcement floor without introducing an installer/state lock protocol.
    if decision != Decision::InstalledNewer
        && (installed == Probed::Unparseable
            || (bundled_protection == 0 && matches!(installed, Probed::Version(_, 1))))
    {
        return Err(InstallError::ProtectionCompatibility);
    }
    let replaced = matches!(decision, Decision::Install(_));
    let mut updates = if decision == Decision::InstalledNewer {
        Vec::new()
    } else {
        companion_updates(paths, &dir, replaced)?
    };
    let confirm_installed = updates.iter().any(|(_, name)| *name == CONFIRM_NAME);
    let lane_installed = updates.iter().any(|(_, name)| *name == LANE_NAME);
    if replaced {
        updates.push((&paths.bundled_cli, CLI_NAME));
    }
    replace_binaries(&dir, &updates, keep_backup)?;
    Ok(Report {
        decision,
        bundled_version: bundled.to_string(),
        installed_version: match installed {
            Probed::Version(v, _) => Some(v.to_string()),
            _ => None,
        },
        cli_path: dest,
        replaced,
        confirm_installed,
        lane_installed,
    })
}

fn matches_source(source: &Path, dest: &Path) -> Result<bool, InstallError> {
    match fs::metadata(dest) {
        Ok(metadata) if metadata.is_file() => {
            same_binary(source, dest).map_err(io_err("verify", dest))
        }
        Ok(_) => Err(io_err("inspect", dest)(io::Error::other(
            "expected a binary file",
        ))),
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(false),
        Err(error) => Err(io_err("inspect", dest)(error)),
    }
}

fn companion_updates<'a>(
    paths: &'a Paths,
    dir: &Path,
    replace: bool,
) -> Result<Vec<(&'a Path, &'static str)>, InstallError> {
    let mut updates = Vec::new();
    for (source, name) in [
        (paths.bundled_confirm.as_deref(), CONFIRM_NAME),
        (paths.bundled_lane.as_deref(), LANE_NAME),
    ] {
        let Some(source) = source else { continue };
        if !source.is_file() {
            return Err(InstallError::BundledMissing(source.to_owned()));
        }
        if replace || !matches_source(source, &dir.join(name))? {
            updates.push((source, name));
        }
    }
    Ok(updates)
}

pub(crate) fn companions_current(paths: &Paths) -> Result<bool, InstallError> {
    Ok(companion_updates(paths, &stable_dir(&paths.home), false)?.is_empty())
}

pub(crate) fn repair_companions(paths: &Paths, keep_backup: bool) -> Result<(), InstallError> {
    let dir = stable_dir(&paths.home);
    let updates = companion_updates(paths, &dir, false)?;
    replace_binaries(&dir, &updates, keep_backup)
}

pub(crate) fn recover_binaries(paths: &Paths) -> Result<(), InstallError> {
    rollback_binaries(&stable_dir(&paths.home))
}

pub(crate) fn commit_binaries(paths: &Paths) -> Result<(), InstallError> {
    let dir = stable_dir(&paths.home);
    let backup = dir.join(BINARY_BACKUP);
    if metadata(&backup)?.is_some() {
        finish_binary_backup(&dir, &backup)?;
    }
    Ok(())
}

fn metadata(path: &Path) -> Result<Option<fs::Metadata>, InstallError> {
    match fs::symlink_metadata(path) {
        Ok(metadata) => Ok(Some(metadata)),
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(None),
        Err(error) => Err(io_err("inspect", path)(error)),
    }
}

fn clone_binary(source: &Path, dest: &Path, metadata: &fs::Metadata) -> Result<(), InstallError> {
    if metadata.is_symlink() {
        let target = fs::read_link(source).map_err(io_err("read link", source))?;
        #[cfg(unix)]
        let symlink = std::os::unix::fs::symlink(&target, dest);
        #[cfg(windows)]
        let symlink = std::os::windows::fs::symlink_file(&target, dest);
        return symlink.map_err(io_err("copy link", source));
    }
    if !metadata.is_file() {
        return Err(io_err("back up", source)(io::Error::other(
            "expected a binary file",
        )));
    }
    #[cfg(unix)]
    if fs::hard_link(source, dest).is_ok() {
        return Ok(());
    }
    fs::copy(source, dest).map_err(io_err("back up", source))?;
    Ok(())
}

fn prepare_binary_backup(dir: &Path, updates: &[(&Path, &str)]) -> Result<(), InstallError> {
    fs::create_dir_all(dir).map_err(io_err("create", dir))?;
    let staging = tempfile::tempdir_in(dir).map_err(io_err("prepare backup", dir))?;
    let backup = staging.path().join("backup");
    for &(_, name) in updates {
        let entry = backup.join(name);
        fs::create_dir_all(&entry).map_err(io_err("prepare backup", &entry))?;
        let live = dir.join(name);
        // The presence of the directory records that this name is in the batch.
        // An empty directory records that the live file was originally absent.
        if let Some(metadata) = metadata(&live)? {
            clone_binary(&live, &entry.join("previous"), &metadata)?;
        }
    }
    let journal = dir.join(BINARY_BACKUP);
    if metadata(&journal)?.is_some() {
        return Err(io_err("prepare backup", &journal)(io::Error::other(
            "a previous binary replacement requires recovery",
        )));
    }
    fs::rename(backup, &journal).map_err(io_err("commit backup", &journal))
}

fn finish_binary_backup(dir: &Path, backup: &Path) -> Result<(), InstallError> {
    let retired = tempfile::tempdir_in(dir).map_err(io_err("finish backup", dir))?;
    // Remove the whole recovery record atomically before deleting its contents.
    fs::rename(backup, retired.path().join("backup")).map_err(io_err("finish backup", backup))
}

fn rollback_binaries(dir: &Path) -> Result<(), InstallError> {
    let backup = dir.join(BINARY_BACKUP);
    let Some(backup_metadata) = metadata(&backup)? else {
        return Ok(());
    };
    if !backup_metadata.is_dir() {
        return Err(io_err("read backup", &backup)(io::Error::other(
            "expected a backup directory",
        )));
    }
    let staging = tempfile::tempdir_in(dir).map_err(io_err("stage rollback", dir))?;
    let mut failure = None;
    for name in BINARY_NAMES.into_iter().rev() {
        if let Err(error) = restore_binary(dir, &backup, staging.path(), name) {
            failure.get_or_insert(error);
        }
    }
    if let Some(error) = failure {
        return Err(error);
    }
    finish_binary_backup(dir, &backup)
}

fn restore_binary(
    dir: &Path,
    backup: &Path,
    staging: &Path,
    name: &str,
) -> Result<(), InstallError> {
    let entry = backup.join(name);
    let Some(entry_metadata) = metadata(&entry)? else {
        return Ok(());
    };
    if !entry_metadata.is_dir() {
        return Err(io_err("read backup", &entry)(io::Error::other(
            "expected a backup entry",
        )));
    }
    let live = dir.join(name);
    let live_metadata = metadata(&live)?;
    if live_metadata
        .as_ref()
        .is_some_and(|m| !m.is_file() && !m.is_symlink())
    {
        return Err(io_err("roll back", &live)(io::Error::other(
            "expected a binary file",
        )));
    }
    let saved = entry.join("previous");
    match metadata(&saved)? {
        Some(saved_metadata) => {
            if let Some(live_metadata) = live_metadata {
                let unchanged = if saved_metadata.is_symlink() && live_metadata.is_symlink() {
                    fs::read_link(&saved).map_err(io_err("read backup link", &saved))?
                        == fs::read_link(&live).map_err(io_err("read live link", &live))?
                } else {
                    saved_metadata.is_file()
                        && live_metadata.is_file()
                        && matches_source(&saved, &live)?
                };
                if unchanged {
                    return Ok(());
                }
            }
            let candidate = staging.join(name);
            clone_binary(&saved, &candidate, &saved_metadata)?;
            swap_binary(&candidate, &live, dir, name)?;
        }
        None if live_metadata.is_some() => {
            #[cfg(windows)]
            running::retire(&live, dir, name).map_err(io_err("roll back", &live))?;
            #[cfg(not(windows))]
            fs::remove_file(&live).map_err(io_err("roll back", &live))?;
        }
        None => {}
    }
    Ok(())
}

fn replace_binaries(
    dir: &Path,
    updates: &[(&Path, &str)],
    keep_backup: bool,
) -> Result<(), InstallError> {
    if updates.is_empty() {
        return Ok(());
    }
    prepare_binary_backup(dir, updates)?;
    let result = (|| {
        for &(source, name) in updates {
            replace_binary(source, dir, name)?;
        }
        for &(source, name) in updates {
            let installed = dir.join(name);
            if !matches_source(source, &installed)? {
                return Err(io_err("verify", &installed)(io::Error::other(
                    "installed bytes differ from the package",
                )));
            }
        }
        // Startup verifies the running services before releasing this backup.
        if !keep_backup {
            finish_binary_backup(dir, &dir.join(BINARY_BACKUP))?;
        }
        Ok(())
    })();
    if let Err(error) = result {
        if let Err(rollback) = rollback_binaries(dir) {
            return Err(io_err("recover prior Catalyst binaries", dir)(
                io::Error::other(format!("{error}. Rollback needs a retry: {rollback}")),
            ));
        }
        return Err(error);
    }
    Ok(())
}

// ---- app glue: install on launch, report to the UI, replace on request

/// The last install outcome, for a window opened after launch.
#[derive(Debug, Clone, Default, Serialize)]
pub struct InstallView {
    pub report: Option<Report>,
    pub error: Option<String>,
    /// Installer cleanup or tool restarts that failed on launch.
    pub reinit_errors: Vec<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub provider_runtime_update: Option<&'static str>,
}

#[derive(Default)]
pub struct InstallState(pub std::sync::Mutex<Option<InstallView>>);

pub const INSTALL_EVENT: &str = "openbox://install";

pub(crate) async fn observe_provider_runtime_update(app: &tauri::AppHandle) -> Result<bool, String> {
    use tauri::{Emitter, Manager};
    let paths = app_paths(app)?;
    let update = tauri::async_runtime::spawn_blocking(move || {
        if assert_provider_runtime_compatible(&paths).is_ok() {
            return None;
        }
        let stable = stable_dir(&paths.home).join(CLI_NAME);
        match (probe_version(&paths.bundled_cli), probe_version(&stable)) {
            (Probed::Version(bundled, _), Probed::Version(installed, _))
                if installed.cmp_precedence(&bundled).is_gt() =>
            {
                Some("newer_installed")
            }
            _ => Some("required"),
        }
    })
    .await
    .map_err(|e| e.to_string())?;
    let state = app.state::<InstallState>();
    let mut guard = state.0.lock().unwrap_or_else(|p| p.into_inner());
    if guard.as_ref().and_then(|view| view.provider_runtime_update) != update {
        let view = guard.get_or_insert_with(InstallView::default);
        view.provider_runtime_update = update;
        let view = view.clone();
        drop(guard);
        let _ = app.emit(INSTALL_EVENT, view);
    }
    Ok(update.is_none())
}

pub(crate) fn app_paths(app: &tauri::AppHandle) -> Result<Paths, String> {
    use tauri::Manager;
    let home = home_dir().ok_or_else(|| InstallError::NoHome.to_string())?;
    let exe = std::env::current_exe().map_err(|e| format!("cannot locate the app: {e}"))?;
    let dir = exe.parent().ok_or("cannot locate the app folder")?;
    // Tauri places externalBin beside the app binary, without the target triple.
    let bundled_cli = dir.join(CLI_NAME);
    let bundled_confirm = if cfg!(target_os = "macos") {
        Some(
            app.path()
                .resource_dir()
                .map_err(|e| format!("cannot locate bundled confirmation: {e}"))?
                .join(CONFIRM_NAME),
        )
    } else {
        None
    };
    Ok(Paths {
        home,
        bundled_cli,
        bundled_confirm,
        bundled_lane: cfg!(windows).then(|| dir.join(LANE_NAME)),
    })
}

/// Runs one allow-listed command and returns its first stdout line and exit code.
pub(crate) async fn run_quiet(
    runner: &crate::cli::Runner,
    program: &Path,
    args: &[String],
) -> Result<(Option<String>, Option<i32>, String), String> {
    let cmd = crate::argv::validate(args).map_err(|e| e.to_string())?;
    let mut first = None;
    let exit = runner
        .run(program, &cmd, None, |line| {
            if first.is_none() {
                first = Some(line);
            }
        })
        .await
        .map_err(|e| e.to_string())?;
    Ok((first, exit.code, exit.stderr))
}

/// Run startup cleanup through the same validated, serialized machine command as the desktop.
#[cfg(target_os = "macos")]
async fn migrate_legacy_lms(runner: &crate::cli::Runner, program: &Path) -> Result<(), String> {
    let (_, code, stderr) = run_quiet(runner, program, &["lms".into(), "migrate".into()])
        .await
        .map_err(|e| format!("openbox lms migrate: {e}"))?;
    match code {
        Some(0) => Ok(()),
        code => Err(format!(
            "openbox lms migrate exited with {}: {}",
            code.map_or_else(|| "a signal".into(), |n| n.to_string()),
            stderr.trim()
        )),
    }
}

/// Installs the bundled CLI if needed and reconciles existing background services.
pub async fn install_and_report(
    app: tauri::AppHandle,
    runner: std::sync::Arc<crate::cli::Runner>,
    force: bool,
) -> InstallView {
    use tauri::{Emitter, Manager};
    let mut view = InstallView::default();
    let outcome = match app_paths(&app) {
        Ok(paths) => {
            tauri::async_runtime::spawn_blocking(move || ensure(&paths, &probe_version, force))
                .await
                .map_err(|e| e.to_string())
                .and_then(|r| r.map_err(|e| e.to_string()))
        }
        Err(e) => Err(e),
    };
    match outcome {
        Err(e) => view.error = Some(e),
        Ok(report) => {
            let program = report.cli_path.clone();
            let replaced = report.replaced || report.lane_installed;
            let keeps_newer = report.decision == Decision::InstalledNewer;
            if replaced {
                crate::approval::stop(&app).await;
            }
            crate::approval::start(&app);
            #[cfg(target_os = "macos")]
            if !keeps_newer {
                if let Err(err) = migrate_legacy_lms(&runner, &program).await {
                    view.reinit_errors.push(err);
                }
            }
            view.report = Some(report);
            if !keeps_newer {
                if let Err(error) = reconcile_lanes(&app, &runner, &program).await {
                    view.reinit_errors.push(error);
                }
            }
        }
    }
    if let Some(state) = app.try_state::<InstallState>() {
        *state.0.lock().unwrap_or_else(|p| p.into_inner()) = Some(view.clone());
    }
    let _ = app.emit(INSTALL_EVENT, view.clone());
    view
}

async fn reconcile_lanes(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    program: &Path,
) -> Result<(), String> {
    if crate::setup::lanes_need_reconcile(app, runner, program).await? {
        repair_lanes(app, runner, program).await?;
    }
    Ok(())
}

pub(crate) async fn repair_lanes(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    program: &Path,
) -> Result<(), String> {
    crate::setup::restart_lanes(app, runner, program).await?;
    verify_lanes(app, runner, program).await
}

pub(crate) async fn verify_lanes(
    app: &tauri::AppHandle,
    runner: &crate::cli::Runner,
    program: &Path,
) -> Result<(), String> {
    if crate::setup::lanes_need_reconcile(app, runner, program).await? {
        return Err(
            "Could not verify Catalyst background services after updating. Try again.".into(),
        );
    }
    Ok(())
}

/// The app may treat cleanup as complete only when every governed surface is
/// absent and no administrator step is pending.
#[cfg(any(target_os = "macos", test))]
fn removable(status: &serde_json::Value) -> Result<(), String> {
    if status.get("admin_pending").and_then(|v| v.as_bool()) != Some(false) {
        return Err("an administrator step is still pending".into());
    }
    let tools = status
        .get("tools")
        .and_then(|t| t.as_array())
        .ok_or("status lists no tools")?;
    if let Some(t) = tools
        .iter()
        .find(|t| t.get("governed").and_then(|v| v.as_bool()) != Some(false))
    {
        return Err(format!(
            "{} is still governed or has incomplete status",
            t.get("provider")
                .and_then(|p| p.as_str())
                .unwrap_or("a tool")
        ));
    }
    let lanes = status
        .get("lanes")
        .and_then(|v| v.as_array())
        .ok_or("status lists no lanes")?;
    if !lanes.is_empty() {
        return Err("an Catalyst lane is still configured".into());
    }
    if status
        .get("relay")
        .and_then(|v| v.get("active"))
        .and_then(|v| v.as_bool())
        != Some(false)
    {
        return Err("the relay is still active or has incomplete status".into());
    }
    Ok(())
}

/// Keep a usable Mac CLI for onboarding. Remove an unreadable one only after checking cleanup.
#[cfg(target_os = "macos")]
pub(crate) async fn remove_unusable_after_cleanup(app: &tauri::AppHandle) -> Result<(), String> {
    use tauri::Manager;
    let paths = app_paths(app)?;
    let stable = stable_dir(&paths.home).join(CLI_NAME);
    if matches!(probe_version(&stable), Probed::Version(_, _)) {
        return Ok(());
    }
    let runner = app.state::<std::sync::Arc<crate::cli::Runner>>();
    let program = select_program(&paths, true, &probe_version)?;
    let (line, code, stderr) = run_quiet(&runner, &program, &["status".into()]).await?;
    if code != Some(0) {
        return Err(format!("Could not verify cleanup: {}", stderr.trim()));
    }
    let status = serde_json::from_str(line.as_deref().unwrap_or(""))
        .map_err(|e| format!("Invalid cleanup status: {e}"))?;
    remove_unusable_from_status(&paths, &status, &probe_version)
}

#[cfg(any(target_os = "macos", test))]
fn remove_unusable_from_status(
    paths: &Paths,
    status: &serde_json::Value,
    probe: &dyn Fn(&Path) -> Probed,
) -> Result<(), String> {
    let dir = stable_dir(&paths.home);
    if matches!(probe(&dir.join(CLI_NAME)), Probed::Version(_, _)) {
        return Ok(());
    }
    removable(status).map_err(|e| format!("Kept the existing runtime because {e}"))?;
    for name in [CLI_NAME, CONFIRM_NAME] {
        match fs::remove_file(dir.join(name)) {
            Ok(()) => {}
            Err(e) if e.kind() == io::ErrorKind::NotFound => {}
            Err(e) => {
                return Err(format!(
                    "Remove unusable runtime {}: {e}",
                    dir.join(name).display()
                ))
            }
        }
    }
    Ok(())
}

#[tauri::command]
pub fn install_status(state: tauri::State<'_, InstallState>) -> Option<InstallView> {
    state.0.lock().unwrap_or_else(|p| p.into_inner()).clone()
}

/// "Use this app's version": replaces a newer installed CLI after the
/// developer confirmed it in the UI.
#[tauri::command]
pub async fn use_bundled_cli(
    app: tauri::AppHandle,
    runner: tauri::State<'_, std::sync::Arc<crate::cli::Runner>>,
) -> Result<InstallView, String> {
    if !crate::setup::ready(&app) || crate::setup::active(&app) {
        return Err("Finish or recover setup before replacing the command-line tool".into());
    }
    let _workflow = crate::setup::exclusive_operation(&app)?;
    crate::setup::ensure_transfer_ready(&app)?;
    crate::startup_upgrade::check_replacement(&app).await?;
    let view = install_and_report(app, runner.inner().clone(), true).await;
    match &view.error {
        Some(e) => Err(e.clone()),
        None => Ok(view),
    }
}

#[tauri::command]
pub async fn update_provider_cli(
    app: tauri::AppHandle,
    runner: tauri::State<'_, std::sync::Arc<crate::cli::Runner>>,
) -> Result<InstallView, String> {
    if !crate::setup::ready(&app) || crate::setup::active(&app) {
        return Err("Finish or recover setup before updating the command-line helper.".into());
    }
    let _workflow = crate::setup::exclusive_operation(&app)?;
    crate::setup::ensure_transfer_ready(&app)?;
    crate::setup::ensure_cleanup_ready(&app).await?;
    crate::startup_upgrade::check_replacement(&app).await?;
    let view = install_and_report(app.clone(), runner.inner().clone(), false).await;
    if view.report.as_ref().is_some_and(|report| report.decision == Decision::InstalledNewer) {
        let _ = observe_provider_runtime_update(&app).await;
        return Err("A newer command-line helper is installed. Use a matching or newer Catalyst app.".into());
    }
    if let Some(error) = &view.error {
        return Err(error.clone());
    }
    require_provider_runtime_compatible(&app).await?;
    Ok(view)
}

/// Refuse unsupported replacement before opening a setup journal. `ensure`
/// repeats the compatibility check immediately before copying either binary.
pub(crate) fn check_setup_install(paths: &Paths) -> Result<(), String> {
    let (bundled, capability) = match probe_version(&paths.bundled_cli) {
        Probed::Version(v, c) => (v, c),
        _ => return Err(InstallError::BundledUnreadable(paths.bundled_cli.clone()).to_string()),
    };
    for helper in [&paths.bundled_confirm, &paths.bundled_lane]
        .into_iter()
        .flatten()
    {
        if !helper.is_file() {
            return Err(InstallError::BundledMissing(helper.clone()).to_string());
        }
    }
    let stable = stable_dir(&paths.home).join(CLI_NAME);
    let installed = match fs::symlink_metadata(&stable) {
        Ok(_) => match probe_version(&stable) {
            Probed::Missing => Probed::Unparseable,
            p => p,
        },
        Err(e) if e.kind() == io::ErrorKind::NotFound => Probed::Missing,
        Err(_) => Probed::Unparseable,
    };
    if decide(&bundled, &installed) == Decision::InstalledNewer
        || (provider_runtime_manifest(&paths.bundled_cli).is_some()
            && matches!(&installed, Probed::Version(v, _) if v.cmp_precedence(&bundled).is_gt()))
    {
        return Err("The installed CLI is newer than this app. Use a matching or newer app to set up safely.".into());
    }
    if installed == Probed::Unparseable
        || (capability == 0 && matches!(installed, Probed::Version(_, 1)))
    {
        return Err(InstallError::ProtectionCompatibility.to_string());
    }
    Ok(())
}

/// macOS hook installs need the companion resources in the application bundle.
/// Windows elevation and approval-service requests need the signed CLI under Program Files.
pub(crate) fn program_for(
    app: &tauri::AppHandle,
    argv: &[String],
    recovery: bool,
) -> Result<PathBuf, String> {
    select_program_for(&app_paths(app)?, argv, recovery, &probe_version)
}

fn select_program_for(
    paths: &Paths,
    argv: &[String],
    recovery: bool,
    probe: &dyn Fn(&Path) -> Probed,
) -> Result<PathBuf, String> {
    if requires_bundled_cli(argv) {
        return Ok(paths.bundled_cli.clone());
    }
    let program = select_program(paths, recovery, probe)?;
    // Use the packaged resources only for their matching engine. Desktop may
    // have kept a newer installed CLI until the developer chooses to replace it.
    if cfg!(target_os = "macos")
        && argv.first().is_some_and(|verb| verb == "init")
        && program != paths.bundled_cli
        && same_binary(&program, &paths.bundled_cli).map_err(|err| err.to_string())?
    {
        return Ok(paths.bundled_cli.clone());
    }
    Ok(program)
}

pub(crate) fn requires_bundled_cli(argv: &[String]) -> bool {
    // The macOS vault authenticates its caller. The relay controls and the
    // notification poller need the same VPN preflight and status contract,
    // even when a separate hook engine is retained during an upgrade.
    (cfg!(windows) && windows_bundled_command(argv))
        || (cfg!(target_os = "macos") && macos_bundled_command(argv))
}

fn macos_bundled_command(argv: &[String]) -> bool {
    match argv.first().map(String::as_str) {
        Some("vault" | "relay") => true,
        Some("status") => argv.iter().any(|arg| arg == "--summary"),
        _ => false,
    }
}

// The Windows service checks the calling process image for readiness, consent,
// signing and protected settings generations. Verification with its published
// public key alone does not require a service call.
fn windows_bundled_command(argv: &[String]) -> bool {
    let word = |i: usize| argv.get(i).map_or("", String::as_str);
    matches!(
        (word(0), word(1), word(2)),
        ("init" | "uninstall" | "doctor" | "status" | "protection-lifecycle", _, _)
            | ("config", "get" | "set", _)
            | ("safety", "show" | "set" | "preset" | "report", _)
            | ("checks", "wrong", _)
            | ("rules", "set" | "mode" | "confirm-real", _)
            | ("session", "ack" | "answer", _)
            | ("session", "drift", "allow-once")
            | ("session", "goal", "set" | "release")
            | ("session", "constraint" | "protection", "remove")
            | ("vault", "answer", _)
            // Runaway protection takes the developer's answer only from this program.
            | ("resources", "config" | "incident", _)
    )
}

// After partial removal no agent may be configured, so startup skips the
// installed CLI upgrade. Use the app's cleanup code for both uninstall and
// its administrator readback, even for a same-version rebuild. Respect a
// newer installed helper just as startup does.
pub(crate) fn uninstall_program(
    paths: &Paths,
    probe: &dyn Fn(&Path) -> Probed,
) -> Result<PathBuf, String> {
    let stable = stable_dir(&paths.home).join(CLI_NAME);
    let Probed::Version(bundled, 1) = probe(&paths.bundled_cli) else {
        return Err("Use a current Catalyst app to finish removal.".into());
    };
    if matches!(probe(&stable), Probed::Version(installed, _) if installed.cmp_precedence(&bundled).is_gt())
    {
        return Ok(stable);
    }
    Ok(paths.bundled_cli.clone())
}

fn select_program(
    paths: &Paths,
    recovery: bool,
    probe: &dyn Fn(&Path) -> Probed,
) -> Result<PathBuf, String> {
    let stable = stable_dir(&paths.home).join(CLI_NAME);
    if matches!(probe(&stable), Probed::Version(_, _)) {
        return Ok(stable);
    }
    if !recovery {
        return Err(
            "The installed Catalyst CLI is unavailable. Finish setup or uninstall to recover."
                .into(),
        );
    }
    match probe(&paths.bundled_cli) {
        Probed::Version(_, 1) => Ok(paths.bundled_cli.clone()),
        _ => Err("This app's bundled CLI cannot safely recover this installation; use a current Catalyst app.".into()),
    }
}

#[cfg(test)]
mod tests {
    #[test]
    fn macos_relay_and_background_summary_share_the_bundled_engine() {
        for (words, bundled) in [
            (&["relay", "enable"][..], true),
            (&["relay", "disable"], true),
            (&["status", "--summary"], true),
            (&["status"], false),
            (&["today"], false),
        ] {
            let args: Vec<String> = words.iter().map(|s| s.to_string()).collect();
            let cmd = crate::argv::validate(&args).unwrap();
            assert_eq!(super::macos_bundled_command(&cmd.argv), bundled, "{words:?}");
        }
    }

    use super::*;
    use serde_json::json;
    use std::collections::HashMap;

    fn ver(s: &str) -> Version {
        Version::parse(s).unwrap()
    }

    struct Fixture {
        home: tempfile::TempDir,
        app: tempfile::TempDir,
    }

    impl Fixture {
        fn new() -> Self {
            let f = Fixture {
                home: tempfile::tempdir().unwrap(),
                app: tempfile::tempdir().unwrap(),
            };
            fs::write(f.app.path().join("openbox"), b"bundled-cli").unwrap();
            fs::write(f.app.path().join(CONFIRM_NAME), b"bundled-confirm").unwrap();
            f
        }

        fn paths(&self, lms: bool) -> Paths {
            Paths {
                home: self.home.path().to_path_buf(),
                bundled_cli: self.app.path().join("openbox"),
                bundled_confirm: lms.then(|| self.app.path().join(CONFIRM_NAME)),
                bundled_lane: None,
            }
        }

        fn dest(&self) -> PathBuf {
            stable_dir(self.home.path()).join(CLI_NAME)
        }

        fn install_existing(&self, body: &[u8]) {
            fs::create_dir_all(stable_dir(self.home.path())).unwrap();
            fs::write(self.dest(), body).unwrap();
        }

        /// A probe that answers by file content, the way `version --json` would.
        fn probe(&self, by_content: &[(&'static [u8], Probed)]) -> impl Fn(&Path) -> Probed {
            let table: HashMap<Vec<u8>, Probed> = by_content
                .iter()
                .map(|(k, v)| (k.to_vec(), v.clone()))
                .collect();
            move |p: &Path| match fs::read(p) {
                Ok(body) => table.get(&body).cloned().unwrap_or(Probed::Unparseable),
                Err(_) => Probed::Missing,
            }
        }
    }

    fn run(f: &Fixture, bundled: &str, installed: Option<Probed>, force: bool) -> Report {
        if installed.is_some() {
            f.install_existing(b"installed-cli");
        }
        let mut table: Vec<(&'static [u8], Probed)> =
            vec![(b"bundled-cli", Probed::Version(ver(bundled), 0))];
        if let Some(p) = installed {
            table.push((b"installed-cli", p));
        }
        ensure(&f.paths(false), &f.probe(&table), force).unwrap()
    }

    #[test]
    fn failed_cli_copy_restores_the_previous_companion() {
        let dir = tempfile::tempdir().unwrap();
        let previous = dir.path().join(CONFIRM_NAME);
        let candidate = dir.path().join("candidate");
        let missing = dir.path().join("missing");
        fs::write(&previous, b"previous companion").unwrap();
        fs::write(&candidate, b"new companion").unwrap();
        assert!(
            replace_binaries(
                dir.path(),
                &[(&candidate, CONFIRM_NAME), (&missing, CLI_NAME)],
                false,
            )
            .is_err()
        );
        assert_eq!(fs::read(previous).unwrap(), b"previous companion");
        assert!(!dir.path().join(CLI_NAME).exists());
        assert!(!dir.path().join(BINARY_BACKUP).exists());
    }

    #[test]
    fn interrupted_batch_retains_backups_until_rollback_can_finish() {
        let f = Fixture::new();
        let paths = f.paths(true);
        let dir = stable_dir(&paths.home);
        f.install_existing(b"previous cli");
        let candidate = paths.bundled_confirm.as_deref().unwrap();
        let updates = [
            (candidate, CONFIRM_NAME),
            (paths.bundled_cli.as_path(), CLI_NAME),
        ];
        prepare_binary_backup(&dir, &updates).unwrap();
        replace_binary(candidate, &dir, CONFIRM_NAME).unwrap();
        // An interruption before moving the new CLI in leaves no live image.
        fs::remove_file(f.dest()).unwrap();
        fs::create_dir(f.dest()).unwrap();
        assert!(recover_binaries(&paths).is_err());
        assert!(dir.join(BINARY_BACKUP).is_dir());
        assert!(!dir.join(CONFIRM_NAME).exists());
        fs::remove_dir(f.dest()).unwrap();
        recover_binaries(&paths).unwrap();
        assert_eq!(fs::read(f.dest()).unwrap(), b"previous cli");
        assert!(!dir.join(BINARY_BACKUP).exists());

        replace_binaries(&dir, &updates, false).unwrap();
        assert!(same_binary(&paths.bundled_cli, &f.dest()).unwrap());
        assert!(companions_current(&paths).unwrap());
        recover_binaries(&paths).unwrap();
        assert!(same_binary(&paths.bundled_cli, &f.dest()).unwrap());
        assert!(companions_current(&paths).unwrap());
    }

    #[test]
    fn startup_keeps_previous_image_until_services_are_verified() {
        let f = Fixture::new();
        let paths = f.paths(false);
        let dir = stable_dir(&paths.home);
        f.install_existing(b"previous cli");
        let updates = [(paths.bundled_cli.as_path(), CLI_NAME)];

        replace_binaries(&dir, &updates, true).unwrap();
        assert!(same_binary(&paths.bundled_cli, &f.dest()).unwrap());
        assert!(dir.join(BINARY_BACKUP).exists());
        recover_binaries(&paths).unwrap();
        assert_eq!(fs::read(f.dest()).unwrap(), b"previous cli");

        replace_binaries(&dir, &updates, true).unwrap();
        commit_binaries(&paths).unwrap();
        recover_binaries(&paths).unwrap();
        assert!(same_binary(&paths.bundled_cli, &f.dest()).unwrap());
        assert!(!dir.join(BINARY_BACKUP).exists());
    }

    #[test]
    fn cleanup_uses_capable_bundle_without_installing_missing_or_broken_cli() {
        let f = Fixture::new();
        let paths = f.paths(false);
        let probe = f.probe(&[(b"bundled-cli", Probed::Version(ver("1.0.0"), 1))]);
        assert_eq!(
            select_program(&paths, true, &probe).unwrap(),
            paths.bundled_cli
        );
        assert!(!f.dest().exists());
        assert!(select_program(&paths, false, &probe).is_err());
        f.install_existing(b"broken");
        assert_eq!(
            select_program(&paths, true, &probe).unwrap(),
            paths.bundled_cli
        );
        assert_eq!(fs::read(f.dest()).unwrap(), b"broken");
    }

    #[test]
    fn removal_uses_the_bundled_fix_without_replacing_the_installed_cli() {
        let f = Fixture::new();
        let paths = f.paths(false);
        let probe = f.probe(&[
            (b"bundled-cli", Probed::Version(ver("1.0.0"), 1)),
            (b"prior-build", Probed::Version(ver("1.0.0"), 1)),
            (b"newer-cli", Probed::Version(ver("2.0.0"), 1)),
        ]);
        f.install_existing(b"prior-build");
        assert_eq!(
            uninstall_program(&paths, &probe).unwrap(),
            paths.bundled_cli
        );
        assert_eq!(fs::read(f.dest()).unwrap(), b"prior-build");
        f.install_existing(b"newer-cli");
        assert_eq!(uninstall_program(&paths, &probe).unwrap(), f.dest());
    }

    #[test]
    fn desktop_hook_commands_use_the_cli_with_the_required_companions() {
        let f = Fixture::new();
        let paths = f.paths(false);
        f.install_existing(b"bundled-cli");
        let probe = f.probe(&[
            (b"bundled-cli", Probed::Version(ver("1.0.0"), 1)),
            (b"newer-cli", Probed::Version(ver("2.0.0"), 1)),
        ]);
        let argv = |words: &[&str]| words.iter().map(|w| w.to_string()).collect::<Vec<_>>();
        for (args, bundled) in [
            (
                argv(&["init", "--provider", "claude-code"]),
                cfg!(any(target_os = "macos", windows)),
            ),
            (argv(&["uninstall"]), cfg!(windows)),
            (argv(&["vault", "status", "--json"]), cfg!(target_os = "macos")),
            (argv(&["version", "--json"]), false),
            (argv(&["status", "--json"]), cfg!(windows)),
        ] {
            let program = select_program_for(&paths, &args, true, &probe).unwrap();
            let expected = if bundled {
                &paths.bundled_cli
            } else {
                &f.dest()
            };
            assert_eq!(program, *expected);
        }

        f.install_existing(b"newer-cli");
        if cfg!(target_os = "macos") {
            let init = argv(&["init", "--provider", "claude-code"]);
            assert_eq!(
                select_program_for(&paths, &init, true, &probe).unwrap(),
                f.dest()
            );
        }
    }

    #[test]
    fn windows_approval_commands_use_the_packaged_cli() {
        let f = Fixture::new();
        let paths = f.paths(false);
        f.install_existing(b"newer-cli");
        let probe = f.probe(&[(b"newer-cli", Probed::Version(ver("2.0.0"), 1))]);
        let session = format!("sref1_{}", "a".repeat(64));
        for (words, approval) in [
            (vec!["doctor"], true),
            (vec!["status", "--summary"], true),
            (vec!["session", "answer", "Q-1", "continue"], true),
            (vec!["session", "ack", "C-1", "exception", "fixture"], true),
            (
                vec![
                    "session", "drift", "allow-once", "--session-ref", &session,
                    "--goal-revision", "1", "D-1234567890ABCDEF",
                ],
                true,
            ),
            (vec!["config", "get"], true),
            (vec!["rules", "set"], true),
            (vec!["safety", "show"], true),
            (vec!["resources", "incident", "ra07", "allow"], true),
            (vec!["resources", "config", "--runaway-stop=false"], true),
            (vec!["resources", "status"], false),
            (vec!["session", "list"], false),
            (vec!["timeline", "--session-ref", &session], false),
            (vec!["finops", "summary", "--query-stdin"], false),
        ] {
            let args = words.iter().map(|s| s.to_string()).collect::<Vec<_>>();
            let cmd = crate::argv::validate(&args).unwrap();
            assert_eq!(windows_bundled_command(&cmd.argv), approval, "{words:?}");
            let program = select_program_for(&paths, &cmd.argv, false, &probe).unwrap();
            let expected = if (cfg!(windows) && approval)
                || (cfg!(target_os = "macos") && words == ["status", "--summary"])
            {
                paths.bundled_cli.clone()
            } else {
                f.dest()
            };
            assert_eq!(program, expected, "{words:?}");
        }
    }

    #[test]
    fn cleanup_refuses_bundle_without_protection_support() {
        let f = Fixture::new();
        let paths = f.paths(false);
        let probe = f.probe(&[(b"bundled-cli", Probed::Version(ver("1.0.0"), 0))]);
        assert!(select_program(&paths, true, &probe).is_err());
        assert!(!f.dest().exists());
    }

    #[test]
    fn verified_cleanup_of_broken_runtime_allows_a_fresh_install() {
        let f = Fixture::new();
        f.install_existing(b"broken");
        let paths = f.paths(false);
        let probe = f.probe(&[(b"bundled-cli", Probed::Version(ver("1.0.0"), 1))]);
        let clean = json!({"admin_pending":false,"tools":[],"lanes":[],"relay":{"active":false}});
        assert!(ensure(&paths, &probe, false).is_err());
        remove_unusable_from_status(&paths, &clean, &probe).unwrap();
        assert!(ensure(&paths, &probe, false).unwrap().replaced);
        assert_eq!(fs::read(f.dest()).unwrap(), b"bundled-cli");
        // A healthy retained runtime is never removed by this recovery step.
        remove_unusable_from_status(&paths, &clean, &probe).unwrap();
        assert!(f.dest().exists());
    }

    #[test]
    fn broken_runtime_is_kept_until_governance_cleanup_is_proven() {
        let f = Fixture::new();
        f.install_existing(b"broken");
        let paths = f.paths(false);
        assert!(remove_unusable_from_status(&paths, &json!({}), &|_| Probed::Unparseable).is_err());
        assert_eq!(fs::read(f.dest()).unwrap(), b"broken");
    }

    #[test]
    fn retained_cli_can_return_to_onboarding_when_cleanup_is_complete() {
        // Desktop keeps its CLI after cleanup so onboarding can immediately run
        // setup again. Installed products are safe once none is governed and no
        // persistent OpenBox lane remains.
        let clean = json!({
            "admin_pending": false,
            "tools": [
                {"provider": "claude-code", "installed": true, "governed": false},
                {"provider": "codex", "installed": true, "governed": false},
                {"provider": "muse", "installed": true, "governed": false}
            ],
            "lanes": [],
            "relay": {"active": false}
        });
        assert!(
            removable(&clean).is_ok(),
            "installed but ungoverned products must not block onboarding"
        );
    }

    #[test]
    fn cleanup_waits_for_every_governed_surface_to_be_removed() {
        let unfinished = [
            (
                "governed tool",
                json!({
                    "admin_pending": false,
                    "tools": [{"provider": "codex", "installed": true, "governed": true}],
                    "lanes": [],
                    "relay": {"active": false}
                }),
            ),
            (
                "lane",
                json!({
                    "admin_pending": false,
                    "tools": [{"provider": "codex", "installed": true, "governed": false}],
                    "lanes": [{"lane": "telemetry", "addr": "127.0.0.1:4318", "up": false}],
                    "relay": {"active": false}
                }),
            ),
            (
                "active relay",
                json!({
                    "admin_pending": false,
                    "tools": [{"provider": "codex", "installed": true, "governed": false}],
                    "lanes": [],
                    "relay": {"active": true}
                }),
            ),
            (
                "administrator cleanup",
                json!({
                    "admin_pending": true,
                    "tools": [{"provider": "codex", "installed": true, "governed": false}],
                    "lanes": [],
                    "relay": {"active": false}
                }),
            ),
        ];

        for (surface, status) in unfinished {
            assert!(
                removable(&status).is_err(),
                "cleanup completed while {surface} remained"
            );
        }
    }

    #[test]
    fn cleanup_requires_complete_status_evidence_before_onboarding() {
        let incomplete = [
            (
                "admin_pending",
                json!({"tools": [], "lanes": [], "relay": {"active": false}}),
            ),
            (
                "tools",
                json!({"admin_pending": false, "lanes": [], "relay": {"active": false}}),
            ),
            (
                "tool.governed",
                json!({
                    "admin_pending": false,
                    "tools": [{"provider": "codex", "installed": true}],
                    "lanes": [],
                    "relay": {"active": false}
                }),
            ),
            (
                "lanes",
                json!({
                    "admin_pending": false,
                    "tools": [],
                    "relay": {"active": false}
                }),
            ),
            (
                "relay",
                json!({"admin_pending": false, "tools": [], "lanes": []}),
            ),
            (
                "relay.active",
                json!({"admin_pending": false, "tools": [], "lanes": [], "relay": {}}),
            ),
        ];

        for (field, status) in incomplete {
            assert!(
                removable(&status).is_err(),
                "missing {field} is not proof cleanup completed"
            );
        }
    }

    #[test]
    fn lane_companion_installs_repairs_and_preserves_newer_runtime() {
        let f = Fixture::new();
        let mut paths = f.paths(false);
        let source = f.app.path().join(LANE_NAME);
        fs::write(&source, b"gui-runtime").unwrap();
        paths.bundled_lane = Some(source);
        let probe = f.probe(&[
            (b"bundled-cli", Probed::Version(ver("1.0.0"), 1)),
            (b"newer-cli", Probed::Version(ver("2.0.0"), 1)),
        ]);
        let lane = stable_dir(&paths.home).join(LANE_NAME);
        assert!(ensure(&paths, &probe, false).unwrap().replaced);
        assert_eq!(fs::read(&lane).unwrap(), b"gui-runtime");
        for existing in [None, Some(b"broken".as_slice())] {
            fs::remove_file(&lane).unwrap();
            if let Some(body) = existing {
                fs::write(&lane, body).unwrap();
            }
            let repaired = ensure(&paths, &probe, false).unwrap();
            assert_eq!(repaired.decision, Decision::Current);
            assert!(!repaired.replaced);
            assert!(
                repaired.lane_installed,
                "repair must restart governed lanes"
            );
            assert_eq!(fs::read(&lane).unwrap(), b"gui-runtime");
        }
        f.install_existing(b"newer-cli");
        fs::write(&lane, b"newer-gui-runtime").unwrap();
        assert_eq!(
            ensure(&paths, &probe, false).unwrap().decision,
            Decision::InstalledNewer
        );
        assert_eq!(fs::read(&lane).unwrap(), b"newer-gui-runtime");
    }

    #[test]
    fn missing_bundled_lane_fails_before_installing_any_runtime() {
        let f = Fixture::new();
        let mut paths = f.paths(true);
        paths.bundled_lane = Some(f.app.path().join(LANE_NAME));
        let probe = f.probe(&[(b"bundled-cli", Probed::Version(ver("1.0.0"), 1))]);
        assert!(matches!(
            ensure(&paths, &probe, false),
            Err(InstallError::BundledMissing(_))
        ));
        assert!(!stable_dir(&paths.home).exists());
    }

    #[test]
    fn windows_bundle_includes_console_cli_and_gui_lane_companion() {
        let config: serde_json::Value =
            serde_json::from_str(include_str!("../tauri.windows.conf.json")).unwrap();
        assert_eq!(
            config["bundle"]["externalBin"],
            json!(["binaries/openbox", "binaries/openbox-lane"])
        );
    }

    #[test]
    fn missing_installs() {
        let f = Fixture::new();
        let r = run(&f, "1.2.0", None, false);
        assert_eq!(r.decision, Decision::Install(Reason::Missing));
        assert!(r.replaced);
        assert_eq!(fs::read(f.dest()).unwrap(), b"bundled-cli");
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            assert_eq!(
                fs::metadata(f.dest()).unwrap().permissions().mode() & 0o777,
                0o755
            );
        }
    }

    #[test]
    fn older_is_replaced() {
        let f = Fixture::new();
        let r = run(&f, "1.2.0", Some(Probed::Version(ver("1.1.9"), 0)), false);
        assert_eq!(r.decision, Decision::Install(Reason::Older));
        assert_eq!(r.installed_version.as_deref(), Some("1.1.9"));
        assert_eq!(fs::read(f.dest()).unwrap(), b"bundled-cli");
    }

    #[test]
    fn same_is_kept() {
        let f = Fixture::new();
        let r = run(&f, "1.2.0", Some(Probed::Version(ver("1.2.0"), 0)), false);
        assert_eq!(r.decision, Decision::Current);
        assert!(!r.replaced);
        assert_eq!(fs::read(f.dest()).unwrap(), b"installed-cli");
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn same_version_cli_without_desktop_approval_is_upgraded() {
        use std::os::unix::fs::PermissionsExt;

        let f = Fixture::new();
        let paths = f.paths(false);
        let bundled = "#!/bin/sh\necho '{\"schema_version\":1,\"version\":\"1.2.0\",\"desktop_approval\":true}'\n";
        let installed = "#!/bin/sh\necho '{\"schema_version\":1,\"version\":\"1.2.0\"}'\n";
        fs::write(&paths.bundled_cli, bundled).unwrap();
        f.install_existing(installed.as_bytes());
        for path in [&paths.bundled_cli, &f.dest()] {
            fs::set_permissions(path, fs::Permissions::from_mode(0o755)).unwrap();
        }

        let result = ensure(&paths, &probe_version, false).unwrap();
        assert_eq!(result.decision, Decision::Install(Reason::DesktopApproval));
        assert!(supports_desktop_approval(&f.dest()));
    }

    #[test]
    fn newer_is_kept_until_forced() {
        let f = Fixture::new();
        let r = run(&f, "1.2.0", Some(Probed::Version(ver("1.3.0"), 0)), false);
        assert_eq!(r.decision, Decision::InstalledNewer);
        assert_eq!(fs::read(f.dest()).unwrap(), b"installed-cli");

        let r = run(&f, "1.2.0", Some(Probed::Version(ver("1.3.0"), 0)), true);
        assert_eq!(r.decision, Decision::Install(Reason::Forced));
        assert_eq!(fs::read(f.dest()).unwrap(), b"bundled-cli");
    }

    #[test]
    fn unparseable_installed_capability_refuses_replacement() {
        let f = Fixture::new();
        f.install_existing(b"installed-cli");
        let probe = f.probe(&[(b"bundled-cli", Probed::Version(ver("1.2.0"), 0))]);
        assert!(matches!(
            ensure(&f.paths(false), &probe, false),
            Err(InstallError::ProtectionCompatibility)
        ));
        assert_eq!(fs::read(f.dest()).unwrap(), b"installed-cli");
    }

    #[test]
    fn dev_build_always_installs() {
        let f = Fixture::new();
        let r = run(
            &f,
            "0.0.0-dev",
            Some(Probed::Version(ver("9.9.9"), 0)),
            false,
        );
        assert_eq!(r.decision, Decision::Install(Reason::DevBuild));
        assert_eq!(fs::read(f.dest()).unwrap(), b"bundled-cli");
        assert!(!is_dev(&ver("1.0.0-rc.1")));
        assert!(is_dev(&ver("0.1.0-dev")));
    }

    #[test]
    fn prerelease_orders_below_its_release() {
        assert_eq!(
            decide(&ver("1.2.0"), &Probed::Version(ver("1.2.0-rc.1"), 0)),
            Decision::Install(Reason::Older)
        );
        assert_eq!(
            decide(&ver("1.2.0+abc"), &Probed::Version(ver("1.2.0+def"), 0)),
            Decision::Current
        );
    }

    #[test]
    fn unreadable_bundled_cli_is_an_error() {
        let f = Fixture::new();
        let probe = f.probe(&[]);
        assert!(matches!(
            ensure(&f.paths(false), &probe, false),
            Err(InstallError::BundledUnreadable(_))
        ));
        fs::remove_file(f.app.path().join("openbox")).unwrap();
        assert!(matches!(
            ensure(&f.paths(false), &probe, false),
            Err(InstallError::BundledMissing(_))
        ));
    }

    #[test]
    fn confirmation_helper_follows_the_cli() {
        let f = Fixture::new();
        let lms = stable_dir(f.home.path()).join(CONFIRM_NAME);
        let probe = f.probe(&[
            (b"bundled-cli", Probed::Version(ver("1.2.0"), 0)),
            (b"installed-cli", Probed::Version(ver("1.2.0"), 0)),
        ]);

        // Current CLI and no helper yet: the helper is filled in.
        f.install_existing(b"installed-cli");
        let r = ensure(&f.paths(true), &probe, false).unwrap();
        assert!(!r.replaced && r.confirm_installed);
        assert_eq!(fs::read(&lms).unwrap(), b"bundled-confirm");

        // Repair a stale helper beside the current CLI, including an interrupted upgrade.
        fs::write(&lms, b"old-lms").unwrap();
        let r = ensure(&f.paths(true), &probe, false).unwrap();
        assert!(r.confirm_installed);
        assert_eq!(fs::read(&lms).unwrap(), b"bundled-confirm");

        // A replaced CLI brings its helper.
        let r = ensure(&f.paths(true), &probe, true).unwrap();
        assert!(r.replaced && r.confirm_installed);
        assert_eq!(fs::read(&lms).unwrap(), b"bundled-confirm");

        // Platforms without the helper never install it.
        let f2 = Fixture::new();
        let r = ensure(
            &f2.paths(false),
            &f2.probe(&[(b"bundled-cli", Probed::Version(ver("1.2.0"), 0))]),
            false,
        )
        .unwrap();
        assert!(!r.confirm_installed);
        assert!(!stable_dir(f2.home.path()).join(CONFIRM_NAME).exists());
    }

    #[test]
    fn replace_leaves_no_temp_file() {
        let f = Fixture::new();
        run(&f, "1.2.0", None, false);
        let names: Vec<_> = fs::read_dir(stable_dir(f.home.path()))
            .unwrap()
            .map(|e| e.unwrap().file_name())
            .collect();
        assert_eq!(names, vec![std::ffi::OsString::from(CLI_NAME)]);
    }

    fn names_in(dir: &Path) -> Vec<String> {
        let mut names: Vec<_> = fs::read_dir(dir)
            .unwrap()
            .map(|e| e.unwrap().file_name().to_string_lossy().into_owned())
            .collect();
        names.sort();
        names
    }

    #[cfg(windows)]
    fn hold_without_delete_sharing(path: &Path) -> fs::File {
        use std::os::windows::fs::OpenOptionsExt;
        use windows_sys::Win32::Storage::FileSystem::{FILE_SHARE_READ, FILE_SHARE_WRITE};
        fs::OpenOptions::new()
            .read(true)
            .share_mode(FILE_SHARE_READ | FILE_SHARE_WRITE)
            .open(path)
            .unwrap()
    }

    #[cfg(windows)]
    #[test]
    fn windows_swap_waits_for_a_transient_sharing_violation() {
        let dir = tempfile::tempdir().unwrap();
        let dest = dir.path().join(CLI_NAME);
        let tmp = dir.path().join(".new");
        fs::write(&dest, b"installed").unwrap();
        fs::write(&tmp, b"upgrade").unwrap();
        let held = hold_without_delete_sharing(&dest);
        let release = std::thread::spawn(move || {
            std::thread::sleep(Duration::from_millis(150));
            drop(held);
        });
        let result = running::swap(&tmp, &dest, dir.path(), CLI_NAME);
        release.join().unwrap();
        result.unwrap();
        assert_eq!(fs::read(&dest).unwrap(), b"upgrade");
        assert_eq!(names_in(dir.path()), vec![CLI_NAME]);
    }

    #[cfg(windows)]
    #[test]
    fn windows_swap_retains_the_locked_cli_and_rolls_back_its_companion() {
        let dir = tempfile::tempdir().unwrap();
        let package = tempfile::tempdir().unwrap();
        let cli = dir.path().join(CLI_NAME);
        let lane = dir.path().join(LANE_NAME);
        fs::write(&cli, b"installed CLI").unwrap();
        fs::write(&lane, b"installed lane").unwrap();
        let incoming_cli = package.path().join(CLI_NAME);
        let incoming_lane = package.path().join(LANE_NAME);
        fs::write(&incoming_cli, b"new CLI").unwrap();
        fs::write(&incoming_lane, b"new lane").unwrap();
        let _held = hold_without_delete_sharing(&cli);
        let error = replace_binaries(
            dir.path(),
            &[(&incoming_lane, LANE_NAME), (&incoming_cli, CLI_NAME)],
            false,
        )
        .unwrap_err();
        assert!(matches!(
            error,
            InstallError::Io { action: "move aside", source, .. }
                if source.raw_os_error() == Some(32)
        ));
        assert_eq!(fs::read(cli).unwrap(), b"installed CLI");
        assert_eq!(fs::read(lane).unwrap(), b"installed lane");
        assert_eq!(names_in(dir.path()), vec![LANE_NAME, CLI_NAME]);
    }

    #[test]
    fn windows_swap_moves_the_running_copy_aside_and_sweeps_old_ones() {
        let dir = tempfile::tempdir().unwrap();
        let (dest, tmp) = (dir.path().join("openbox.exe"), dir.path().join(".new"));
        fs::write(&dest, b"old").unwrap();
        fs::write(dir.path().join(".openbox.exe.old.1"), b"older").unwrap();
        fs::write(&tmp, b"new").unwrap();
        running::swap(&tmp, &dest, dir.path(), "openbox.exe").unwrap();
        assert_eq!(fs::read(&dest).unwrap(), b"new");
        assert_eq!(names_in(dir.path()), vec!["openbox.exe"]);
    }

    #[test]
    fn windows_swap_installs_when_nothing_is_there() {
        let dir = tempfile::tempdir().unwrap();
        let (dest, tmp) = (dir.path().join("openbox.exe"), dir.path().join(".new"));
        fs::write(&tmp, b"new").unwrap();
        running::swap(&tmp, &dest, dir.path(), "openbox.exe").unwrap();
        assert_eq!(fs::read(&dest).unwrap(), b"new");
    }

    #[test]
    fn windows_swap_restores_the_old_copy_when_the_new_one_cannot_move_in() {
        let dir = tempfile::tempdir().unwrap();
        let dest = dir.path().join("openbox.exe");
        fs::write(&dest, b"old").unwrap();
        let missing = dir.path().join(".new");
        let err = running::swap(&missing, &dest, dir.path(), "openbox.exe").unwrap_err();
        assert!(err.to_string().starts_with("replace "), "{err}");
        assert_eq!(fs::read(&dest).unwrap(), b"old");
        assert_eq!(names_in(dir.path()), vec!["openbox.exe"]);
    }

    #[test]
    fn parse_version_reads_the_version_document() {
        assert_eq!(
            parse_version("{\"schema_version\":1,\"version\":\"1.4.2\",\"os\":\"darwin\"}\n"),
            Some(ver("1.4.2"))
        );
        assert_eq!(
            parse_version("{\"schema_version\":1,\"version\":\"v1.4.2\"}"),
            Some(ver("1.4.2"))
        );
        assert_eq!(parse_version("openbox 1.4.2"), None);
        assert_eq!(parse_version("{\"version\":\"main\"}"), None);
        assert_eq!(parse_version(""), None);
    }

    #[test]
    fn protection_capability_requires_known_versioned_evidence() {
        for (document, expected) in [
            (r#"{"schema_version":1,"version":"1.2.0"}"#, Some(0)),
            (
                r#"{"schema_version":1,"version":"1.2.0","session_protection_version":1}"#,
                Some(1),
            ),
            (
                r#"{"schema_version":1,"version":"1.2.0","session_protection_version":2}"#,
                None,
            ),
            (
                r#"{"schema_version":1,"version":"1.2.0","session_protection_version":"1"}"#,
                None,
            ),
            (
                r#"{"schema_version":1,"version":"1.2.0","session_protection_version":null}"#,
                None,
            ),
            (r#"{"version":"1.2.0"}"#, None),
            ("not json", None),
        ] {
            assert_eq!(protection_version(document), expected, "{document}");
        }
    }

    #[cfg(unix)]
    fn executable_version(path: &Path, document: &str) {
        use std::os::unix::fs::PermissionsExt;
        fs::write(path, format!("#!/bin/sh\n[ \"$1 $2\" = 'version --json' ] || exit 2\nprintf '%s\\n' '{document}'\n")).unwrap();
        fs::set_permissions(path, fs::Permissions::from_mode(0o755)).unwrap();
    }

    #[cfg(unix)]
    #[test]
    fn protection_downgrade_and_unknown_refuse_before_cli_or_helper_changes() {
        for (installed, incoming, force) in [
            (
                r#"{"schema_version":1,"version":"2.0.0","session_protection_version":1}"#,
                r#"{"schema_version":1,"version":"1.0.0"}"#,
                true,
            ),
            // The helper repair path must not bypass the fence at equal semver.
            (
                r#"{"schema_version":1,"version":"1.0.0","session_protection_version":1}"#,
                r#"{"schema_version":1,"version":"1.0.0"}"#,
                false,
            ),
            (
                r#"{"schema_version":1,"version":"2.0.0","session_protection_version":2}"#,
                r#"{"schema_version":1,"version":"1.0.0","session_protection_version":1}"#,
                true,
            ),
            (
                "broken",
                r#"{"schema_version":1,"version":"1.0.0","session_protection_version":1}"#,
                true,
            ),
            (
                r#"{"schema_version":1,"version":"2.0.0","session_protection_version":null}"#,
                r#"{"schema_version":1,"version":"1.0.0","session_protection_version":1}"#,
                true,
            ),
        ] {
            let f = Fixture::new();
            f.install_existing(b"placeholder");
            let paths = f.paths(true);
            executable_version(&f.dest(), installed);
            executable_version(&paths.bundled_cli, incoming);
            let helper = stable_dir(&paths.home).join(CONFIRM_NAME);
            fs::write(&helper, b"installed-helper").unwrap();
            let before = fs::read(f.dest()).unwrap();
            assert!(
                ensure(&paths, &probe_version, force).is_err(),
                "accepted {installed} -> {incoming}"
            );
            assert_eq!(fs::read(f.dest()).unwrap(), before);
            assert_eq!(fs::read(helper).unwrap(), b"installed-helper");
        }
    }

    #[cfg(unix)]
    #[test]
    fn same_version_protection_upgrade_replaces_legacy_cli() {
        let f = Fixture::new();
        f.install_existing(b"placeholder");
        let paths = f.paths(true);
        executable_version(&f.dest(), r#"{"schema_version":1,"version":"1.0.0"}"#);
        executable_version(
            &paths.bundled_cli,
            r#"{"schema_version":1,"version":"1.0.0","session_protection_version":1}"#,
        );
        let report = ensure(&paths, &probe_version, false).unwrap();
        assert!(report.replaced && report.confirm_installed);
    }

    #[cfg(unix)]
    #[test]
    fn provider_runtime_upgrade_checks_the_manifest_and_keeps_newer_cli() {
        let f = Fixture::new();
        f.install_existing(b"placeholder");
        let paths = f.paths(false);
        let installed = f.dest();
        let bundled = |version: &str| {
            json!({"schema_version":1,"version":version,"session_protection_version":1,
                "provider_runtime_manifest_sha256":"a".repeat(64)}).to_string()
        };
        executable_version(&paths.bundled_cli, &bundled("1.0.0"));
        executable_version(&installed, r#"{"schema_version":1,"version":"1.0.0","session_protection_version":1}"#);
        assert!(assert_provider_runtime_compatible(&paths).is_err());
        let report = ensure(&paths, &probe_version, false).unwrap();
        assert_eq!(report.decision, Decision::Install(Reason::BundledProviderRuntime));
        assert!(assert_provider_runtime_compatible(&paths).is_ok());

        executable_version(&paths.bundled_cli, &bundled("1.0.0-dev"));
        executable_version(&installed, r#"{"schema_version":1,"version":"1.1.0","session_protection_version":1}"#);
        let before = fs::read(&installed).unwrap();
        assert_eq!(ensure(&paths, &probe_version, false).unwrap().decision, Decision::InstalledNewer);
        assert_eq!(fs::read(&installed).unwrap(), before);
    }

    #[cfg(unix)]
    #[test]
    fn packaged_helper_repair_replaces_equal_version_and_manifest_with_different_bytes() {
        use std::io::Write;

        let f = Fixture::new();
        f.install_existing(b"placeholder");
        let paths = f.paths(false);
        let installed = f.dest();
        let version = json!({
            "schema_version": 1,
            "version": "1.0.0",
            "session_protection_version": 1,
            "provider_runtime_manifest_sha256": "a".repeat(64)
        });
        executable_version(&paths.bundled_cli, &version.to_string());
        executable_version(&installed, &version.to_string());
        writeln!(
            fs::OpenOptions::new()
                .append(true)
                .open(&installed)
                .unwrap(),
            "# previous packaging"
        )
        .unwrap();
        assert!(assert_provider_runtime_compatible(&paths).is_ok());

        let report = ensure(&paths, &probe_version, false).unwrap();
        assert_eq!(
            report.decision,
            Decision::Install(Reason::BundledBinaryIdentity)
        );
        assert!(same_binary(&paths.bundled_cli, &installed).unwrap());

        let retry = ensure(&paths, &probe_version, false).unwrap();
        assert_eq!(retry.decision, Decision::Current);
        assert!(!retry.replaced);
    }

    #[cfg(unix)]
    #[test]
    fn compatible_replacement_keeps_the_protection_enforcement_floor() {
        let f = Fixture::new();
        f.install_existing(b"placeholder");
        let paths = f.paths(true);
        executable_version(
            &f.dest(),
            r#"{"schema_version":1,"version":"2.0.0","session_protection_version":1}"#,
        );
        executable_version(
            &paths.bundled_cli,
            r#"{"schema_version":1,"version":"1.0.0","session_protection_version":1}"#,
        );
        let report = ensure(&paths, &probe_version, true).unwrap();
        assert!(report.replaced && report.confirm_installed);
        assert!(matches!(probe_version(&f.dest()), Probed::Version(_, 1)));
    }

    #[cfg(unix)]
    #[test]
    fn probe_version_runs_the_binary() {
        use std::os::unix::fs::PermissionsExt;
        let dir = tempfile::tempdir().unwrap();
        let bin = dir.path().join("openbox");
        fs::write(&bin, "#!/bin/sh\n[ \"$1 $2\" = \"version --json\" ] || exit 2\necho '{\"schema_version\":1,\"version\":\"2.0.1\"}'\n").unwrap();
        fs::set_permissions(&bin, fs::Permissions::from_mode(0o755)).unwrap();
        assert_eq!(probe_version(&bin), Probed::Version(ver("2.0.1"), 0));

        fs::write(&bin, "#!/bin/sh\nexit 1\n").unwrap();
        assert_eq!(probe_version(&bin), Probed::Unparseable);
        assert_eq!(probe_version(&dir.path().join("absent")), Probed::Missing);
    }

    #[cfg(target_os = "macos")]
    #[test]
    fn an_installed_cli_cannot_recreate_the_trace_during_a_version_probe() {
        use std::os::unix::fs::PermissionsExt;
        let dir = tempfile::tempdir().unwrap();
        let bin = dir.path().join("openbox");
        // Simulate a retained CLI that traces metadata. Keep every possible
        // write inside the fixture, even if the parent has a trace override.
        fs::write(
            &bin,
            r#"#!/bin/sh
test "$1 $2" = 'version --json' || exit 2
if test "$OPENBOX_TRACE_DIR" != /dev/null; then touch "$0.trace"; fi
echo '{"schema_version":1,"version":"2.0.1"}'
"#,
        )
        .unwrap();
        fs::set_permissions(&bin, fs::Permissions::from_mode(0o755)).unwrap();
        assert_eq!(probe_version(&bin), Probed::Version(ver("2.0.1"), 0));
        assert!(!dir.path().join("openbox.trace").exists());
    }

    #[cfg(target_os = "macos")]
    #[tokio::test]
    async fn installer_runs_exact_migration_and_reports_a_cli_failure() {
        use std::os::unix::fs::PermissionsExt;
        let dir = tempfile::tempdir().unwrap();
        let bin = dir.path().join("openbox");
        let runner = crate::cli::Runner::new();
        fs::write(
            &bin,
            "#!/bin/sh\n[ \"$#\" = 3 ] && [ \"$1\" = lms ] && [ \"$2\" = migrate ] && [ \"$3\" = --json ]\n",
        )
        .unwrap();
        fs::set_permissions(&bin, fs::Permissions::from_mode(0o755)).unwrap();
        migrate_legacy_lms(&runner, &bin).await.unwrap();

        fs::write(
            &bin,
            "#!/bin/sh\necho 'helper verification failed' >&2\nexit 7\n",
        )
        .unwrap();
        let error = migrate_legacy_lms(&runner, &bin).await.unwrap_err();
        assert!(
            error.contains("7") && error.contains("helper verification failed"),
            "{error}"
        );
    }

    /// The macOS bundle carries the signed confirmation helper at the Resources path app_paths reads.
    #[test]
    fn the_macos_bundle_carries_the_model_helper() {
        let conf: serde_json::Value =
            serde_json::from_str(include_str!("../tauri.macos.conf.json"))
                .expect("tauri.macos.conf.json");
        let resources = &conf["bundle"]["resources"];
        let target = resources
            .as_object()
            .and_then(|m| m.values().find(|v| v.as_str() == Some(CONFIRM_NAME)));
        assert!(
            target.is_some(),
            "no resource installs as {CONFIRM_NAME}: {resources}"
        );
    }
}

#[cfg(test)]
#[path = "packaged_upgrade_test.rs"]
mod packaged_upgrade;
