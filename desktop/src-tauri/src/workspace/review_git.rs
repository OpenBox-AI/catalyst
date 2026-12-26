//! Never run status under project configuration. Even a read-only comparison
//! can run a configured clean filter when a tracked file changes.
use sha2::{Digest, Sha256};
use std::{
    collections::BTreeSet,
    fs,
    io::Read,
    path::{Path, PathBuf},
    process::{Command, Stdio},
    thread,
    time::{Duration, Instant},
};

const LIMIT: usize = 4 * 1024 * 1024;

#[derive(Clone, PartialEq, Eq)]
pub(super) struct GitState {
    pub summary: String,
    pub dirty: BTreeSet<String>,
    pub untracked: BTreeSet<String>,
    pub incomplete: bool,
    identity: Option<[u8; 32]>,
    index: Option<[u8; 32]>,
    non_git: bool,
}

impl GitState {
    pub(super) fn same_repository(&self, other: &Self) -> bool {
        // The caller separately verifies root identity. A confirmed absence
        // of Git is stable, whereas two failed probes prove nothing.
        (self.non_git && other.non_git)
            || (self.identity.is_some() && self.identity == other.identity)
    }

    pub fn same_index(&self, other: &Self) -> bool {
        (self.non_git && other.non_git) || (self.index.is_some() && self.index == other.index)
    }

    fn unavailable(summary: &str) -> Self {
        Self {
            summary: summary.into(),
            dirty: BTreeSet::new(),
            untracked: BTreeSet::new(),
            incomplete: true,
            identity: None,
            index: None,
            non_git: false,
        }
    }
}

pub(super) fn capture(root: &Path) -> GitState {
    if root
        .ancestors()
        .all(|dir| matches!(dir.join(".git").try_exists(), Ok(false)))
    {
        return GitState {
            non_git: true,
            ..GitState::unavailable("Non-Git folder")
        };
    }
    inspect(root).unwrap_or_else(|| GitState::unavailable("Git metadata unavailable or over limit"))
}

#[cfg(unix)]
fn executable() -> Option<PathBuf> {
    Some(PathBuf::from("/usr/bin/git"))
}

#[cfg(windows)]
fn executable() -> Option<PathBuf> {
    ["ProgramW6432", "ProgramFiles", "ProgramFiles(x86)"]
        .into_iter()
        .filter_map(std::env::var_os)
        .map(|dir| PathBuf::from(dir).join("Git/cmd/git.exe"))
        .find(|path| path.is_absolute() && path.is_file())
}

fn git(root: &Path) -> Option<Command> {
    let mut cmd = crate::no_console::command(executable()?);
    cmd.current_dir(root).env_clear();
    #[cfg(windows)]
    cmd.envs([("SystemRoot", std::env::var_os("SystemRoot")?)]);
    cmd.envs([
        ("GIT_CONFIG_NOSYSTEM", "1"),
        (
            "GIT_CONFIG_GLOBAL",
            if cfg!(windows) { "NUL" } else { "/dev/null" },
        ),
        ("GIT_ATTR_NOSYSTEM", "1"),
        ("GIT_NO_LAZY_FETCH", "1"),
        ("GIT_ALLOW_PROTOCOL", ""),
        ("GIT_TERMINAL_PROMPT", "0"),
    ])
    .args([
        "--no-optional-locks",
        "--no-replace-objects",
        "-c",
        "core.fsmonitor=false",
    ])
    .stdin(Stdio::null())
    .stderr(Stdio::null())
    .stdout(Stdio::piped());
    Some(cmd)
}

// One deadline for all plumbing commands. Drain concurrently to avoid blocking
// a child on a full pipe, then always reap the process.
fn read(cmd: &mut Command, until: Instant, allow_missing: bool) -> Option<Vec<u8>> {
    if Instant::now() >= until {
        return None;
    }
    let mut child = cmd.spawn().ok()?;
    let pipe = child.stdout.take()?;
    let reader = thread::spawn(move || {
        let mut bytes = Vec::new();
        pipe.take(LIMIT as u64 + 1).read_to_end(&mut bytes).ok()?;
        (bytes.len() <= LIMIT).then_some(bytes)
    });
    let status = loop {
        match child.try_wait() {
            Ok(Some(status)) => break Some(status),
            Ok(None) if Instant::now() < until => thread::sleep(Duration::from_millis(2)),
            _ => {
                let _ = child.kill();
                let _ = child.wait();
                break None;
            }
        }
    };
    let bytes = reader.join().ok()??;
    let status = status?;
    (status.success() || (allow_missing && status.code() == Some(1))).then_some(bytes)
}

fn inspect(root: &Path) -> Option<GitState> {
    let until = Instant::now() + Duration::from_secs(3);
    let paths = read(
        git(root)?.args([
            "rev-parse",
            "--path-format=absolute",
            "--git-path",
            "index",
            "--git-path",
            "objects",
            "--show-prefix",
            "--show-object-format",
            "--verify",
            "--quiet",
            "HEAD",
        ]),
        until,
        true,
    )?;
    let mut lines = std::str::from_utf8(&paths).ok()?.lines();
    let index = Path::new(lines.next()?);
    let objects = Path::new(lines.next()?);
    if !index.is_absolute()
        || !objects.is_absolute()
        || !lines.next()?.is_empty()
        || lines.next()? != "sha1"
    {
        return None;
    }
    let head = lines.next();
    if lines.next().is_some()
        || head.is_some_and(|s| s.len() != 40 || !s.bytes().all(|b| b.is_ascii_hexdigit()))
    {
        return None;
    }
    let branch = read(
        git(root)?.args(["symbolic-ref", "--quiet", "HEAD"]),
        until,
        true,
    )?;
    if head.is_none() && branch.is_empty() {
        return None;
    }
    let settings = read(git(root)?.args(["config", "--name-only", "--get-regexp",
        r"^(filter\.|core\.(autocrlf|attributesfile|excludesfile|sparsecheckout)|extensions\.worktreeconfig)"]), until, true)?;

    // The private directory contains only an object ID or an unborn
    // placeholder. Neither worktree bytes nor the index are copied.
    let scratch = tempfile::tempdir().ok()?;
    fs::create_dir(scratch.path().join("refs")).ok()?;
    fs::write(
        scratch.path().join("HEAD"),
        format!("{}\n", head.unwrap_or("ref: refs/heads/unborn")),
    )
    .ok()?;
    let isolated = |args: &[&str]| {
        read(
            git(root)?
                .envs([
                    ("GIT_DIR", scratch.path()),
                    ("GIT_INDEX_FILE", index),
                    ("GIT_OBJECT_DIRECTORY", objects),
                    ("GIT_WORK_TREE", root),
                ])
                .args(args),
            until,
            false,
        )
    };
    let staged = isolated(&["ls-files", "--stage", "-v", "-z"])?;
    let status = isolated(&[
        "status",
        "--porcelain=v1",
        "-z",
        "--no-renames",
        "--untracked-files=all",
        "--ignore-submodules=all",
    ])?;
    let mut state = GitState::unavailable("");
    state.identity = Some(
        Sha256::new()
            .chain_update(&paths)
            .chain_update([0])
            .chain_update(&branch)
            .finalize()
            .into(),
    );
    state.index = Some(Sha256::digest(&staged).into());
    state.incomplete = !settings.is_empty()
        || staged.split(|&b| b == 0).any(|record| {
            !record.is_empty() && (!record.starts_with(b"H ") || record.starts_with(b"H 160000 "))
        });
    let mut staged_count = 0;
    let mut unstaged_count = 0;
    for row in status.split(|&b| b == 0).filter(|row| !row.is_empty()) {
        if row.len() < 4 || row[2] != b' ' {
            return None;
        }
        let Ok(name) = std::str::from_utf8(&row[3..]) else {
            state.incomplete = true;
            continue;
        };
        if row.starts_with(b"?? ") {
            state.untracked.insert(name.to_owned());
        } else {
            staged_count += usize::from(row[0] != b' ');
            unstaged_count += usize::from(row[1] != b' ');
            state.dirty.insert(name.to_owned());
        }
    }
    state.summary = format!(
        "Git · {staged_count} staged · {unstaged_count} unstaged · {} untracked",
        state.untracked.len()
    );
    if state.incomplete {
        state.summary.push_str(" · partial coverage");
    }
    Some(state)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn run(root: &Path, args: &[&str]) {
        let output = git(root)
            .unwrap()
            .args([
                "-c",
                "user.name=Test",
                "-c",
                "user.email=test@example.invalid",
            ])
            .args(args)
            .stderr(Stdio::piped())
            .output()
            .unwrap();
        assert!(
            output.status.success(),
            "{args:?}: {}",
            String::from_utf8_lossy(&output.stderr)
        );
    }

    fn project() -> tempfile::TempDir {
        let dir = tempfile::tempdir().unwrap();
        let root = dir.path();
        run(root, &["init", "--template=", "-b", "main"]);
        fs::write(root.join("tracked file.txt"), "original").unwrap();
        run(root, &["add", "--", "tracked file.txt"]);
        run(root, &["commit", "-m", "start"]);
        dir
    }

    #[test]
    fn non_git_folder_is_stable_until_a_repository_appears() {
        let folder = tempfile::tempdir().unwrap();
        let state = capture(folder.path());
        assert_eq!(state.summary, "Non-Git folder");
        assert!(state.incomplete);
        assert!(state.same_repository(&capture(folder.path())));
        let failed = GitState::unavailable("Git unavailable");
        assert!(!state.same_repository(&failed));
        assert!(!failed.same_repository(&failed));
        assert!(!failed.same_index(&failed));
        assert!(state.same_index(&capture(folder.path())));
        run(folder.path(), &["init", "--template=", "-b", "main"]);
        let unborn = capture(folder.path());
        assert!(!state.same_repository(&unborn));
        assert!(
            unborn.same_repository(&capture(folder.path())),
            "{}",
            unborn.summary
        );
    }

    #[test]
    fn separates_staged_unstaged_and_untracked_without_refreshing_the_index() {
        let dir = project();
        let root = dir.path();
        let clean = capture(root);
        assert!(!clean.incomplete, "{}", clean.summary);
        fs::write(root.join("tracked file.txt"), "staged").unwrap();
        run(root, &["add", "--", "tracked file.txt"]);
        let staged = capture(root);
        assert!(staged.same_repository(&clean));
        assert!(!staged.same_index(&clean));
        fs::write(root.join("tracked file.txt"), "restaged").unwrap();
        run(root, &["add", "--", "tracked file.txt"]);
        let restaged = capture(root);
        assert_eq!(restaged.summary, staged.summary);
        assert_eq!(restaged.dirty, staged.dirty);
        assert!(restaged.same_repository(&staged));
        assert!(!restaged.same_index(&staged));
        assert!(restaged != staged);
        let index = root.join(".git/index");
        let before = fs::read(&index).unwrap();
        fs::write(root.join("tracked file.txt"), "worktree version").unwrap();
        fs::write(root.join("new file.txt"), "local").unwrap();
        let changed = capture(root);
        assert!(restaged.same_repository(&changed));
        assert!(restaged.same_index(&changed));
        assert_eq!(changed.summary, "Git · 1 staged · 1 unstaged · 1 untracked");
        assert_eq!(changed.dirty, BTreeSet::from(["tracked file.txt".into()]));
        assert_eq!(changed.untracked, BTreeSet::from(["new file.txt".into()]));
        assert_eq!(fs::read(&index).unwrap(), before);
    }

    #[test]
    fn branch_drift_at_the_same_commit_and_new_commits_change_identity() {
        let dir = project();
        let root = dir.path();
        let initial = capture(root);
        run(root, &["switch", "-c", "private-branch"]);
        let moved = capture(root);
        assert!(!initial.same_repository(&moved));
        assert!(initial.same_index(&moved));
        assert!(!moved.summary.contains("private-branch"));
        run(root, &["commit", "--allow-empty", "-m", "next"]);
        assert!(!moved.same_repository(&capture(root)));
    }

    #[test]
    fn comparison_does_not_run_filters_or_fsmonitor() {
        let dir = project();
        let root = dir.path();
        fs::write(root.join(".gitattributes"), "*.txt filter=probe\n").unwrap();
        fs::write(root.join("tracked file.txt"), "different").unwrap();
        run(
            root,
            &["config", "filter.probe.clean", "echo touched > filter-ran"],
        );
        run(
            root,
            &["config", "core.fsmonitor", "echo touched > monitor-ran"],
        );
        let state = capture(root);
        assert!(state.incomplete);
        assert!(
            state.dirty.contains("tracked file.txt"),
            "{}",
            state.summary
        );
        assert!(!root.join("filter-ran").exists());
        assert!(!root.join("monitor-ran").exists());
    }
}
