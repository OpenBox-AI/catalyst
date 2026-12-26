//! Bounded local comparisons. Neither timing nor a provider tool result proves
//! exclusive authorship, so no filesystem mutation is exposed by this module.
use super::{project::Projects, review, review_git, token, wire::*};
use std::{
    collections::{BTreeSet, VecDeque},
    sync::{Arc, Mutex},
};

pub(super) struct Point {
    disk: review::Snapshot,
    git: review_git::GitState,
}

impl Point {
    fn matches(&self, other: &Self) -> bool {
        self.disk == other.disk && self.git == other.git
    }
}
#[derive(Clone)]
pub(super) struct Source {
    pub projects: Arc<Mutex<Projects>>,
    pub project: String,
}
impl Source {
    pub async fn capture(&self) -> Result<Arc<Point>, Reason> {
        let source = self.clone();
        tokio::task::spawn_blocking(move || {
            let resolve = || {
                source
                    .projects
                    .lock()
                    .map_err(|_| Reason::Closed)?
                    .resolve(crate::tray::MAIN_WINDOW, &source.project)
                    .map_err(|_| Reason::ProjectChanged)
            };
            let root = resolve()?;
            let git = review_git::capture(&root);
            let disk = review::capture(&root);
            if resolve()? != root {
                return Err(Reason::ProjectChanged);
            }
            Ok(Arc::new(Point { disk, git }))
        })
        .await
        .map_err(|_| Reason::Unavailable)?
    }
}

struct Turn {
    id: String,
    before: Arc<Point>,
    after: Option<Arc<Point>>,
}
struct View {
    version: String,
    turn: Option<String>,
    current: Arc<Point>,
    changes: Vec<ReviewedChange>,
}
pub(super) struct Book {
    initial: Arc<Point>,
    turns: VecDeque<Turn>,
    last: Option<View>,
}
impl Book {
    pub fn new(initial: Arc<Point>) -> Self {
        Self {
            initial,
            turns: VecDeque::new(),
            last: None,
        }
    }
    pub fn begin(&mut self, id: String, before: Arc<Point>) {
        self.last = None;
        if self.turns.len() == 4 {
            self.turns.pop_front();
        }
        self.turns.push_back(Turn {
            id,
            before,
            after: None,
        });
    }
    pub fn finish(&mut self, id: &str, after: Arc<Point>) {
        if let Some(t) = self.turns.iter_mut().find(|t| t.id == id) {
            t.after = Some(after)
        }
    }
    pub fn review(&mut self, turn: Option<String>, current: Arc<Point>) -> Result<Reply, Reason> {
        let (before, after) = if let Some(id) = &turn {
            let t = self
                .turns
                .iter()
                .find(|t| &t.id == id)
                .ok_or(Reason::Stale)?;
            (&t.before, t.after.as_ref().ok_or(Reason::Busy)?)
        } else {
            (&self.initial, &current)
        };
        let drift = !self.initial.git.same_repository(&current.git)
            || !before.git.same_repository(&current.git)
            || !after.matches(&current)
            || self
                .last
                .as_ref()
                .is_some_and(|v| v.turn == turn && !v.current.matches(&current));
        let (changes, limited) = compare(before, after);
        let incomplete = limited
            || before.disk.incomplete
            || after.disk.incomplete
            || before.git.incomplete
            || after.git.incomplete;
        let version = token();
        let mut git = if before.git.summary == after.git.summary {
            before.git.summary.clone()
        } else {
            format!("{} → {}", before.git.summary, after.git.summary)
        };
        if before.git.same_repository(&after.git) && !before.git.same_index(&after.git) {
            git.push_str(" · Staged contents changed");
        }
        self.last = Some(View {
            version: version.clone(),
            turn,
            current,
            changes: changes.clone(),
        });
        Ok(Reply::Review {
            version,
            git,
            drift,
            incomplete,
            changes,
        })
    }
    pub fn revision(&self, a: &Action, current: &Point) -> Result<String, Reason> {
        let Action::RequestRevision {
            version,
            turn,
            path,
            line,
            side,
            text,
            ..
        } = a
        else {
            return Err(Reason::Invalid);
        };
        let v = self
            .last
            .as_ref()
            .filter(|v| v.version == *version && v.turn == *turn && v.current.matches(current))
            .ok_or(Reason::Stale)?;
        if !self.initial.git.same_repository(&current.git)
            || turn.as_ref().is_some_and(|id| {
                !self
                    .turns
                    .iter()
                    .any(|t| &t.id == id && t.after.as_ref().is_some_and(|p| p.matches(current)))
            })
        {
            return Err(Reason::Stale);
        }
        let item = v
            .changes
            .iter()
            .find(|c| c.path == *path)
            .ok_or(Reason::Stale)?;
        if item.status == "uncertain" {
            return Err(Reason::Stale);
        }
        let content = match side.as_str() {
            "before" => &item.before,
            "after" => &item.after,
            _ => return Err(Reason::Invalid),
        };
        if *line == 0
            || content.as_ref().is_none_or(|s| *line > s.lines().count())
            || text.trim().is_empty()
            || text.len() > 4000
        {
            return Err(Reason::Invalid);
        }
        #[derive(serde::Serialize)]
        struct Location<'a> {
            path: &'a str,
            side: &'a str,
            line: usize,
            version: &'a str,
        }
        let location = serde_json::to_string(&Location {
            path,
            side,
            line: *line,
            version,
        })
        .map_err(|_| Reason::Invalid)?;
        Ok(format!("{location}\n{text}"))
    }
}

fn compare(before: &Point, after: &Point) -> (Vec<ReviewedChange>, bool) {
    let old = &before.disk.files;
    let new = &after.disk.files;
    let paths: BTreeSet<_> = old.keys().chain(new.keys()).collect();
    let mut changes = vec![];
    let mut limited = false;
    let mut budget = 512 * 1024;
    for path in paths {
        let a = old.get(path);
        let b = new.get(path);
        if matches!((a,b),(Some(x),Some(y)) if x.hash==y.hash && x.mode==y.mode) {
            continue;
        }
        if changes.len() >= 256 {
            limited = true;
            break;
        }
        let status = match (a, b) {
            (None, _) if !before.disk.missing_is_known(path) => "uncertain",
            (_, None) if !after.disk.missing_is_known(path) => "uncertain",
            (None, _) => "created",
            (_, None) => "deleted",
            (Some(x), Some(y)) if x.hash == y.hash => "mode only",
            (Some(x), Some(y)) if x.text.is_none() || y.text.is_none() => {
                "binary or preview unavailable"
            }
            _ => "modified",
        };
        let mut copy = |s: Option<&review::FileState>| {
            let text = s?.text.as_ref()?;
            if text.len() > budget {
                limited = true;
                return None;
            }
            budget -= text.len();
            Some(text.clone())
        };
        changes.push(ReviewedChange {
            path: path.clone(),
            previous_path: None,
            status: status.into(),
            before: copy(a),
            after: copy(b),
            dirty: before.git.dirty.contains(path),
            untracked: before.git.untracked.contains(path),
        });
    }
    // Only pair unique identical content. Git and filesystem renames have no
    // durable operation identity, so this remains a comparison hint.
    let mut paired = BTreeSet::new();
    for i in 0..changes.len() {
        let path = &changes[i].path;
        if changes[i].status != "created" {
            continue;
        }
        let hash = &new[path].hash;
        let mut candidates = old.iter().filter(|(_, s)| s.hash == *hash);
        let Some((from, _)) = candidates.next() else {
            continue;
        };
        if candidates.next().is_some()
            || new.contains_key(from)
            || new.values().filter(|s| s.hash == *hash).count() != 1
        {
            continue;
        }
        if let Some(j) = changes
            .iter()
            .position(|c| &c.path == from && c.status == "deleted")
        {
            let mut item = changes[j].clone();
            item.previous_path = Some(from.clone());
            item.path = path.clone();
            item.after = changes[i].after.take();
            item.status = "renamed".into();
            changes[i] = item;
            paired.insert(from.clone());
        }
    }
    changes.retain(|c| !paired.contains(&c.path));
    (changes, limited)
}
