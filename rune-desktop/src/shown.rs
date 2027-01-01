//! What is on screen, what it answers, and what was on screen before.
//!
//! A page that was seen before starts with what it showed then and reads it
//! again behind that. Until it was, the page knows that it is not certain:
//! nothing is decided on it. A change of the setup or of the plan drops all
//! of it.
use crate::{
    Desktop, Section,
    data::{self, Documents, Query, lists},
    runtime::stored,
};
use serde_json::{Value, json};
use std::{
    collections::BTreeSet,
    time::{Duration, Instant},
};

/// Documents that are shown again before they were read again. Those of one
/// chat, of a check that runs, and figures that belong together are not here.
const REMEMBERED: [&str; 25] = [
    "status",
    "today",
    "model",
    "summary",
    "attention",
    "attention_other",
    "attention_chat",
    "deciding",
    "activity",
    "checks",
    "rules",
    "hooks",
    "safety",
    "rule_review",
    "doctor",
    "schema",
    "options",
    "config",
    "storage",
    "peers",
    "vault",
    "resources",
    "review",
    lists::WHOLE,
    "setup",
];
/// How many documents are kept, the latest used.
const KEPT: usize = 60;
/// What was read this recently is not read again because a page opened.
const JUST_READ: Duration = Duration::from_secs(2);
/// A list this old says that it is being updated.
const OLD: Duration = Duration::from_secs(60);

struct Kept {
    question: String,
    doc: Value,
    at: Instant,
    /// The changes this window had made when it was read.
    changes: u64,
}

/// What a page asked for, so the next read knows what it may keep.
#[derive(Default)]
pub(crate) struct Shown {
    section: Section,
    project: (Option<String>, Option<String>),
    queries: Vec<Query>,
    kept: Vec<Kept>,
    /// The figures Costs showed last, with what they answer.
    figures: Option<(String, Documents)>,
    /// Documents on screen that were not read since the page opened.
    unread: BTreeSet<&'static str>,
}

/// What a query asks, whenever it asks. A first page is of now, and says so
/// with the time.
fn question(q: &Query) -> String {
    let paged = q.args.iter().any(|a| a == "--page");
    let mut words = Vec::new();
    let mut args = q.args.iter();
    while let Some(word) = args.next() {
        if word == "--as-of" && !paged {
            args.next();
            continue;
        }
        words.push(word.as_str());
    }
    format!("{}\n{}", words.join("\0"), q.input.as_deref().unwrap_or(""))
}
fn paged(q: &Query) -> bool {
    q.args
        .iter()
        .any(|a| a == "--page" || a == "--history-snapshot" || a == "--cursor")
}

impl Shown {
    /// The page asks for one of its documents in another way from now on.
    pub(crate) fn asks(&mut self, query: &Query) {
        for old in self.queries.iter_mut().filter(|q| q.name == query.name) {
            *old = query.clone();
        }
    }
    /// What still has to be read again.
    pub(crate) fn all_unread(&self) -> Vec<&'static str> {
        self.unread.iter().copied().collect()
    }
    pub(crate) fn settled(&self) -> bool {
        self.unread.is_empty()
    }
    /// Whether a document is from before and may have changed since.
    pub(crate) fn unread(&self, name: &str) -> bool {
        self.unread.contains(name)
    }
    /// Those of these that were to be read again and were not.
    pub(crate) fn left_unread(&mut self, names: &[&'static str]) -> Vec<&'static str> {
        let left: Vec<_> = names.iter().copied().filter(|n| self.unread(n)).collect();
        for name in &left {
            self.unread.remove(name);
            let of = self.queries.iter().filter(|q| q.name == *name);
            let of = of.map(|q| question(&lists::whole(q).unwrap_or_else(|| q.clone())));
            for question in of.collect::<Vec<_>>() {
                self.kept.retain(|k| k.question != question);
            }
        }
        left
    }
    /// Nothing from before may be shown any more.
    pub(crate) fn forget(&mut self) {
        self.kept.clear();
        self.figures = None;
    }
    /// Costs is left. Its figures belong together, so they are kept together.
    pub(crate) fn leave_figures(&mut self, docs: &Documents) {
        if self.section == Section::Costs && docs.contains_key("items") {
            self.figures = Some((figures(&self.queries), docs.clone()));
        }
    }
    pub(crate) fn figures(&self, queries: &[Query]) -> Option<Documents> {
        let (asked, docs) = self.figures.as_ref()?;
        (*asked == figures(queries)).then(|| docs.clone())
    }
    fn put(&mut self, q: &Query, doc: &Value) {
        if !REMEMBERED.contains(&q.name) || paged(q) {
            return;
        }
        let question = question(q);
        self.kept.retain(|k| k.question != question);
        if self.kept.len() == KEPT {
            self.kept.remove(0);
        }
        self.kept.push(Kept {
            question,
            doc: doc.clone(),
            at: Instant::now(),
            changes: stored::changes(),
        });
    }
    /// A document that was read for another part of the window.
    pub(crate) fn learn(&mut self, name: &'static str, args: &[&str], doc: &Value) {
        self.put(&data::request(name, args), doc);
    }
    fn find(&self, q: &Query) -> Option<&Kept> {
        let question = question(q);
        self.kept.iter().find(|k| k.question == question)
    }
}
impl Kept {
    /// Whether opening a page need not read it again.
    fn fresh(&self) -> bool {
        self.doc[stored::LAST_KNOWN] != true
            && self.at.elapsed() < JUST_READ
            && self.changes == stored::changes()
    }
}

fn figures(queries: &[Query]) -> String {
    let all: Vec<_> = queries.iter().map(question).collect();
    all.join("\n")
}

/// The search in a query for chats.
fn searched(q: &Query) -> Option<String> {
    let input: Value = serde_json::from_str(q.input.as_deref()?).ok()?;
    Some(input["query"].as_str()?.to_owned())
}

impl Desktop {
    /// The whole list a query for chats is cut from, if it was read.
    fn whole_list(&self, q: &Query) -> Option<&Kept> {
        self.shown.find(&lists::whole(q)?)
    }
    /// Whether any session was recorded, also one that no view of chats holds.
    pub(crate) fn has_activity(&self) -> bool {
        let all = data::session_list("sessions", "all", &[]);
        let rows = self.whole_list(&all).map(|w| &w.doc["sessions"]);
        rows.and_then(|rows| rows.as_array())
            .is_some_and(|rows| !rows.is_empty())
    }
    /// Puts what a list of chats says on screen for each query that asks it.
    /// Returns the documents it filled.
    fn cut_lists(&mut self) -> Vec<&'static str> {
        let mut filled = Vec::new();
        for q in self.shown.queries.clone() {
            let Some(whole) = self.whole_list(&q) else {
                continue;
            };
            let Some(mut part) = lists::part(&whole.doc, &q) else {
                continue;
            };
            if whole.at.elapsed() > OLD {
                part[stored::LAST_KNOWN] = true.into();
            }
            if q.name == "sessions" && self.nav.current() == Section::Workspace {
                let before = lists::before(&whole.doc, &q);
                crate::workspace::pages_before(self, before);
            }
            self.docs.insert(q.name, part);
            filled.push(q.name);
        }
        filled
    }
    /// Shows the page the filters ask for now from the list that is here.
    pub(crate) fn relist(&mut self) -> bool {
        if self.reader.is_none() || self.nav.current() != Section::Workspace {
            return false;
        }
        let asked = data::scoped(self.nav.current(), &self.filters, self.scope);
        let Some(q) = asked.into_iter().find(|q| q.name == "sessions") else {
            return false;
        };
        if self.whole_list(&q).is_none() {
            return false;
        }
        self.shown.asks(&q);
        self.cut_lists().contains(&"sessions")
    }
    /// What the page on screen consists of, with the rules of its project.
    fn answered_by(&self, name: &str) -> Option<Query> {
        if matches!(name, "rules" | "hooks") && self.nav.current() == Section::Rules {
            let rules = data::project_rules(&self.filters, self.scope, &self.docs).ok()?;
            return rules.into_iter().find(|q| q.name == name);
        }
        self.shown.queries.iter().find(|q| q.name == name).cloned()
    }
    /// Takes documents that were just read. Returns what they put on screen.
    pub(crate) fn take_in(&mut self, docs: Documents) -> Vec<&'static str> {
        let mut filled = Vec::new();
        for (name, doc) in docs {
            if name == lists::WHOLE {
                let words = doc["args"].as_array().into_iter().flatten();
                let q = Query {
                    name,
                    args: words.filter_map(|w| Some(w.as_str()?.into())).collect(),
                    input: doc["input"].as_str().map(str::to_owned),
                };
                self.shown.put(&q, &doc["list"]);
                filled.extend(self.cut_lists());
                continue;
            }
            self.docs.insert(name, doc);
            if let Some(q) = self.answered_by(name) {
                self.shown.put(&q, &self.docs[name]);
            }
            filled.push(name);
        }
        for name in &filled {
            self.shown.unread.remove(name);
        }
        filled
    }
    /// Drops what the new page does not show, and fills in what was shown
    /// before. Returns what is on screen, and of that what has to be read
    /// again behind it.
    pub(crate) fn keep(
        &mut self,
        all: bool,
        discovering: bool,
        queries: &[Query],
    ) -> (Vec<&'static str>, Vec<&'static str>) {
        let section = self.nav.current();
        let now = Shown {
            section,
            project: (self.filters.repo.clone(), self.filters.provider.clone()),
            queries: queries.to_vec(),
            kept: std::mem::take(&mut self.shown.kept),
            figures: self.shown.figures.take(),
            unread: BTreeSet::new(),
        };
        let mut before = std::mem::replace(&mut self.shown, now);
        let live = self.reader.is_some() && !discovering && !self.in_setup;
        if !live || section == Section::Costs {
            // Costs keeps its own figures, and a recording answers at once.
            if !all {
                self.docs.clear();
            }
            return Default::default();
        }
        let asks = |page: &Shown, name: &str| {
            let q = page.queries.iter().find(|q| q.name == name);
            q.map(question)
        };
        let same = before.section == section
            && before.project == self.shown.project
            && before.queries.len() == queries.len()
            && queries
                .iter()
                .all(|q| asks(&before, q.name) == Some(question(q)));
        if all || same {
            self.shown.unread = std::mem::take(&mut before.unread);
            // Nothing on the page waits for a list it has.
            let lists: Vec<_> = queries
                .iter()
                .filter(|q| lists::whole(q).is_some() && self.docs.contains_key(q.name))
                .map(|q| q.name)
                .collect();
            return (lists.clone(), lists);
        }
        let shown = &self.shown;
        self.docs.retain(|name, _| {
            let asked = asks(&before, name);
            asked.is_some() && asked == asks(shown, name)
        });
        self.cut_lists();
        for q in queries {
            if !self.docs.contains_key(q.name)
                && let Some(kept) = self.shown.find(q)
            {
                self.docs.insert(q.name, kept.doc.clone());
            }
        }
        let mut on_screen: Vec<_> = self.docs.keys().copied().collect();
        if section == Section::Rules {
            // They are read with the page. Until then the last ones show.
            for name in ["rules", "hooks"] {
                if let Some(q) = self.answered_by(name)
                    && let Some(kept) = self.shown.find(&q)
                {
                    self.docs.insert(name, kept.doc.clone());
                    self.shown.unread.insert(name);
                }
            }
        }
        self.begin_search(queries);
        let again: Vec<_> = on_screen
            .iter()
            .copied()
            .filter(|name| {
                let q = queries.iter().find(|q| q.name == *name);
                let kept = q.and_then(|q| self.whole_list(q).or_else(|| self.shown.find(q)));
                !kept.is_some_and(Kept::fresh)
            })
            .collect();
        self.shown.unread.extend(again.iter().copied());
        on_screen.sort_unstable();
        (on_screen, again)
    }
    /// A search shows at once what the list here says about it. The CLI also
    /// looks at what was done in each chat, and its answer replaces this.
    fn begin_search(&mut self, queries: &[Query]) {
        let Some(q) = queries
            .iter()
            .find(|q| q.name == "sessions" && q.input.is_some())
        else {
            return;
        };
        let Some(words) = searched(q).filter(|_| !self.docs.contains_key("sessions")) else {
            return;
        };
        let plain = Query {
            input: None,
            args: q
                .args
                .iter()
                .filter(|a| *a != "--query-stdin")
                .cloned()
                .collect(),
            ..q.clone()
        };
        let Some(list) = self.whole_list(&plain) else {
            return;
        };
        if let Some(mut found) = lists::part(&lists::matching(&list.doc, &words), &plain) {
            found[stored::LAST_KNOWN] = json!(true);
            self.docs.insert("sessions", found);
        }
    }
}
