//! Reads what the window shows, away from the window.
//!
//! Opening a page is one read, and the newest wins. Reading again what is
//! already on screen has its own worker: it never sets the page back to
//! loading, never waits for a page and never holds one up.
use crate::{
    Desktop, Section, costs,
    data::{self, Documents, Page, Query},
    guarded_read,
    recovery::guarded_parts,
    runtime,
    startup::Route,
    workspace,
};
use std::{
    collections::BTreeSet,
    sync::{
        Arc, Mutex,
        atomic::{AtomicBool, Ordering},
        mpsc,
    },
    thread::JoinHandle,
    time::{Duration, Instant},
};

/// Hands a result to the window.
pub(crate) type Post = Arc<dyn Fn(Box<dyn FnOnce(&mut Desktop) + Send>) + Send + Sync>;

pub(crate) struct Job {
    pub(crate) generation: u64,
    pub(crate) queries: Vec<Query>,
    pub(crate) rules: Option<data::Filters>,
    /// What the page already knows and the rest of it depends on.
    pub(crate) known: Documents,
    pub(crate) scope: Route,
    pub(crate) cancel: Arc<AtomicBool>,
}

// Keep at most one outstanding read plus the most recent pending selection.
pub(crate) struct Reader {
    pub(crate) next: Arc<Mutex<Option<Job>>>,
    pub(crate) wake: mpsc::SyncSender<()>,
}

impl Reader {
    pub(crate) fn start(post: Post, index: Arc<Index>) -> (Self, JoinHandle<()>) {
        let (wake, rx) = mpsc::sync_channel(1);
        let next = Arc::new(Mutex::new(None::<Job>));
        let slot = next.clone();
        let worker = std::thread::spawn(move || {
            while rx.recv().is_ok() {
                let job = slot.lock().unwrap().take();
                if let Some(job) = job {
                    open(job, &post, &index)
                }
            }
        });
        (Self { next, wake }, worker)
    }
}

/// Which screen a read belongs to when it is not a whole page.
type Accept = fn(&mut Desktop, u64, Result<Documents, String>);
fn part_of_a_page(queries: &[Query]) -> Option<Accept> {
    if workspace::receipts::is_request(queries) {
        return Some(workspace::receipts::accept);
    }
    let [only] = queries else { return None };
    match only.name {
        "session_cost" => Some(workspace::governance::accept_cost),
        "timeline_activity" => Some(workspace::inspector::accept),
        _ => None,
    }
}

fn open(job: Job, post: &Post, index: &Arc<Index>) {
    let Job {
        generation,
        queries,
        rules,
        known,
        scope,
        cancel,
    } = job;
    let began = Instant::now();
    let old = AtomicBool::new(false);
    let beside = part_of_a_page(&queries);
    let mut page = Page {
        queries,
        rules,
        known,
        scope,
    };
    let probe = || runtime::probe(&cancel);
    // A page shows what it has. Everything else is one answer.
    let checked = if beside.is_some() || scope == Route::Unknown {
        guarded_read(scope, probe, || {
            data::load(page, &cancel, &old, &mut |_| {})
        })
    } else {
        guarded_parts(
            scope,
            probe,
            &cancel,
            Duration::ZERO,
            |part| {
                let lists = data::last_lists(&page);
                if !lists.is_empty() {
                    // What follows from a list, as rules do, need not wait.
                    page.known.extend(lists.clone());
                    part(lists);
                }
                data::load(page, &cancel, &old, part)
            },
            |docs| post(Box::new(move |s| s.accept_part(generation, docs))),
        )
    };
    let (probe, result) = match checked {
        Err(route) => {
            // It is ignored when the window has moved on.
            return post(Box::new(move |s| s.block_profile(generation, route)));
        }
        Ok(_) if cancel.load(Ordering::Acquire) => return,
        Ok(pair) => pair,
    };
    if let Some(accept) = beside {
        return post(Box::new(move |s| accept(s, generation, result)));
    }
    if scope == Route::Unknown {
        return post(Box::new(move |s| {
            s.accept_discovery(generation, probe, result)
        }));
    }
    let ready = scope == Route::Ready;
    let old = old.load(Ordering::Acquire);
    let stale = ready && (old || result.as_ref().is_ok_and(data::stale));
    let tasks = result
        .as_ref()
        .ok()
        .filter(|docs| ready && !docs.contains_key("task_total"))
        .and_then(|docs| docs.get("items"))
        .map(|doc| doc["data"].clone());
    post(Box::new(move |s| s.accept(generation, result)));
    if stale {
        index.refresh(post, began.elapsed());
    }
    // Reporting the table never waits for per-task Git lookups.
    if let Some(data) = tasks
        && let Some(sequence) = data["sequence"].as_u64()
        && let Some(count) = data::commit_count(&data, &cancel)
        && runtime::probe(&cancel).ok() == Some(probe)
    {
        post(Box::new(move |s| {
            s.accept_commits(generation, sequence, count)
        }));
    }
}

#[derive(Default)]
pub(crate) struct RefreshGate(Option<Instant>);
impl RefreshGate {
    /// A refresh that could not help would otherwise loop on the reads it
    /// starts, so the next one waits as long as the CLI calls an index fresh.
    /// After a read that took long it waits longer, as that read does.
    pub(crate) fn due(&self, now: Instant, took: Duration) -> bool {
        let wait = Duration::from_secs(10).max(took.mul_f64(REST));
        self.0
            .is_none_or(|then| now.saturating_duration_since(then) >= wait)
    }
    pub(crate) fn finished(&mut self, now: Instant) {
        self.0 = Some(now)
    }
}

/// Brings the index of recorded activity up to date when a read found it old.
/// It runs beside every read, and one at a time.
#[derive(Default)]
pub(crate) struct Index {
    running: AtomicBool,
    gate: Mutex<RefreshGate>,
    cancel: Mutex<Arc<AtomicBool>>,
    worker: Mutex<Option<JoinHandle<()>>>,
}
impl Index {
    fn refresh(self: &Arc<Self>, post: &Post, took: Duration) {
        let cancel = Arc::new(AtomicBool::new(false));
        {
            // Stopping sees either no refresh or this one's own signal.
            let mut current = self.cancel.lock().unwrap();
            if !self.gate.lock().unwrap().due(Instant::now(), took)
                || self.running.swap(true, Ordering::AcqRel)
            {
                return;
            }
            *current = cancel.clone();
        }
        let (index, post) = (self.clone(), post.clone());
        let mut worker = self.worker.lock().unwrap();
        *worker = Some(std::thread::spawn(move || {
            let done = runtime::probe(&cancel).is_ok_and(|probe| probe.permits(Route::Ready))
                && runtime::refresh_index(&cancel).is_ok();
            // One that was stopped may start again as soon as it is needed.
            if !cancel.load(Ordering::Acquire) {
                index.gate.lock().unwrap().finished(Instant::now());
            }
            index.running.store(false, Ordering::Release);
            if done {
                post(Box::new(Desktop::index_refreshed));
            }
        }));
    }
    /// Ends what still runs. Call after the window loop ended.
    pub(crate) fn finish(&self) {
        self.stop();
        runtime::flight::finish();
        runtime::watch::finish();
        let worker = self.worker.lock().unwrap().take();
        if let Some(worker) = worker {
            let _ = worker.join();
        }
    }
    fn stop(&self) {
        self.cancel.lock().unwrap().store(true, Ordering::Release);
    }
}

/// What a read in the background asks for.
pub(crate) struct Reread {
    /// The page it was asked for.
    page: u64,
    pub(crate) queries: Vec<Query>,
    scope: Route,
    cancel: Arc<AtomicBool>,
}

/// Reading again what is already on screen, one read at a time.
#[derive(Default)]
pub(crate) struct Background {
    pub(crate) port: Option<mpsc::Sender<Reread>>,
    pub(crate) index: Arc<Index>,
    cancel: Arc<AtomicBool>,
    pub(crate) running: bool,
    /// Which page the lane reads for. Reads beside a page do not change it.
    page: u64,
    /// What is being read now.
    reading: Vec<&'static str>,
    /// Documents asked for while a read ran.
    wanted: BTreeSet<&'static str>,
    /// When the section on screen, and what changes slowly, is due again.
    next: Option<f64>,
    minute: Option<f64>,
    began: Option<Instant>,
    /// How long the last read lets the computer rest, in seconds.
    rest: f64,
}

/// A read that took long is not repeated at once: it rests this much longer
/// than it worked.
const REST: f64 = 3.;
/// What is read again together is checked and shown together.
const TOGETHER: Duration = Duration::from_millis(300);
/// How long documents that change on their own stay on screen.
const MINUTE: f64 = 60.;
/// The sidebar's own documents, whatever page is open.
const SIDEBAR: [(&str, &str, &[&str]); 2] = [
    ("health", "status", &["status", "--summary"]),
    ("badge", "attention", &["attention"]),
];

/// The documents a section asks for again and again, and how often.
fn paced(s: &Desktop) -> Option<(f64, &'static [&'static str])> {
    Some(match s.nav.current() {
        // A request waits for an answer here, so it has to appear soon.
        Section::Vault => (5., &["vault"]),
        Section::Resources => (10., &["resources"]),
        Section::Workspace if workspace::full_session(s) => return None,
        Section::Workspace => (5., &["sessions", "peers"]),
        _ => return None,
    })
}
fn live(q: &Query) -> bool {
    matches!(
        q.name,
        "status"
            | "today"
            | "sessions"
            | "recent"
            | "waiting"
            | "on_track"
            | "attention"
            | "attention_other"
            | "attention_chat"
            | "session_detail"
            | "hooks"
    ) && !q.args.iter().any(|a| a == "--as-of")
}

/// Whose rules and records this computer keeps, as its status tells.
fn plan(status: &serde_json::Value) -> serde_json::Value {
    let tools = status["tools"].as_array().into_iter().flatten();
    let tools: Vec<_> = tools
        .map(|t| serde_json::json!([t["provider"], t["mode"], t["selected"]]))
        .collect();
    serde_json::json!([status["mode"], tools])
}

impl Background {
    pub(crate) fn start(post: Post, index: Arc<Index>) -> (Self, JoinHandle<()>) {
        let (port, jobs) = mpsc::channel::<Reread>();
        let shared = index.clone();
        let worker = std::thread::spawn(move || {
            for job in jobs {
                again(job, &post, &shared)
            }
        });
        let lane = Self {
            port: Some(port),
            index,
            ..Self::default()
        };
        (lane, worker)
    }
    /// The page went away. What is being read for it is not needed, but the
    /// sidebar stays.
    pub(crate) fn leave(&mut self) {
        self.interrupt();
        self.wanted
            .retain(|name| SIDEBAR.iter().any(|(side, ..)| side == name));
        self.next = None;
    }
    /// Starts over with what is being read, because the page asks differently.
    pub(crate) fn interrupt(&mut self) {
        self.cancel.store(true, Ordering::Release);
        self.page += 1;
        self.wanted.extend(self.reading.drain(..));
    }
    /// Whether a document is being read behind the page, or soon will be.
    pub(crate) fn reads(&self, name: &str) -> bool {
        self.reading.contains(&name) || self.wanted.contains(name)
    }
    /// Nothing may touch the data any more.
    pub(crate) fn stop(&mut self) {
        self.leave();
        self.wanted.clear();
        self.index.stop();
    }
}

fn again(job: Reread, post: &Post, index: &Arc<Index>) {
    let Reread {
        page: asked,
        queries,
        scope,
        cancel,
    } = job;
    let began = Instant::now();
    let old = AtomicBool::new(false);
    let page = Page {
        queries,
        rules: None,
        known: Documents::new(),
        scope,
    };
    let checked = guarded_parts(
        scope,
        || runtime::probe(&cancel),
        &cancel,
        TOGETHER,
        |part| data::load(page, &cancel, &old, part),
        |docs| post(Box::new(move |s| s.accept_again(asked, docs))),
    );
    let mut stale = old.load(Ordering::Acquire);
    match checked {
        Err(route) => post(Box::new(move |s| {
            if asked == s.background.page {
                s.block_profile(s.generation, route)
            }
        })),
        // What could not be read again stays as it is on screen.
        Ok((_, result)) => stale |= result.as_ref().is_ok_and(data::stale),
    }
    post(Box::new(Desktop::read_again));
    if stale && scope == Route::Ready && !cancel.load(Ordering::Acquire) {
        index.refresh(post, began.elapsed());
    }
}

impl Desktop {
    fn settled(&self) -> bool {
        !self.closed && !self.in_setup && matches!(self.scope, Route::Ready | Route::Restored)
    }
    /// What the page on screen consists of.
    fn page_queries(&self) -> Vec<Query> {
        let mut filters = self.filters.clone();
        filters.timeline_cursor = None;
        filters.timeline_snapshot = None;
        let mut queries = data::scoped(self.nav.current(), &filters, self.scope);
        workspace::filter_queries(self, &mut queries);
        // Older activity was added above the first page, which stays.
        queries.retain(|q| {
            q.name != "timeline"
                || workspace::first_history_page(self) && !workspace::joining_history(self)
        });
        queries
    }
    /// Reads these documents again behind what is shown.
    pub(crate) fn again(&mut self, names: impl IntoIterator<Item = &'static str>) {
        self.background.wanted.extend(names);
        self.start_again();
    }
    fn again_where(&mut self, keep: impl Fn(&Query) -> bool) {
        let page = self.page_queries();
        self.again(page.iter().filter(|q| keep(q)).map(|q| q.name));
    }
    /// The same, with what the sidebar shows whatever page is open.
    fn again_beside(&mut self, keep: impl Fn(&Query) -> bool) {
        let sidebar = SIDEBAR.map(|(name, ..)| name);
        self.background.wanted.extend(sidebar);
        self.again_where(keep);
    }
    /// Reads the whole page again behind what is shown.
    pub(crate) fn page_again(&mut self) {
        self.again_where(|_| true);
    }
    fn start_again(&mut self) {
        if self.background.running || self.background.wanted.is_empty() || !self.settled() {
            return;
        }
        let Some(port) = self.background.port.clone() else {
            self.background.wanted.clear();
            return;
        };
        let wanted = std::mem::take(&mut self.background.wanted);
        let mut queries = self.page_queries();
        for (name, _, args) in SIDEBAR {
            // The page can hold the same document under its own name.
            if wanted.contains(name)
                && !queries
                    .iter()
                    .any(|q| q.args == args && wanted.contains(q.name))
            {
                queries.push(data::request(name, args));
            }
        }
        queries.retain(|q| wanted.contains(q.name));
        let reading = queries.iter().map(|q| q.name).collect();
        if queries.is_empty() {
            return self.start_again();
        }
        self.background.cancel = Arc::new(AtomicBool::new(false));
        self.background.reading = reading;
        self.background.began = Some(Instant::now());
        self.background.running = port
            .send(Reread {
                page: self.background.page,
                queries,
                scope: self.scope,
                cancel: self.background.cancel.clone(),
            })
            .is_ok();
    }
    /// The worker is free again. The next wait begins now.
    fn read_again(&mut self) {
        let read = std::mem::take(&mut self.background.reading);
        self.background.running = false;
        self.background.next = None;
        let took = self
            .background
            .began
            .take()
            .map_or(0., |t| t.elapsed().as_secs_f64());
        self.background.rest = took * REST;
        // What was shown from before and could not be read is not shown on.
        let failed = self.shown.left_unread(&read);
        if !failed.is_empty() && self.settled() {
            for name in failed {
                self.docs.remove(name);
            }
            self.refresh();
        }
        self.start_again();
    }
    /// The window came back, so what changes on its own is read again.
    pub(crate) fn in_front(&mut self) {
        if !self.settled() || self.loading {
            return;
        }
        self.background.minute = None;
        self.again_beside(|q| live(q) || matches!(q.name, "doctor" | "vault"));
    }
    fn index_refreshed(&mut self) {
        if self.scope == Route::Ready && self.settled() {
            self.again_beside(data::reads_index);
        }
    }
}

/// Asks again for what is due. The window never waits for the answer.
pub(crate) fn poll(s: &mut Desktop, now: f64, tx: &mut rune::Tx) {
    if s.reader.is_none() || !s.settled() || !tx.window_visible() {
        s.background.next = None;
        s.background.minute = None;
        return;
    }
    let quiet = s.loading || s.error.is_some() || s.help;
    let minute = *s.background.minute.get_or_insert(now + MINUTE);
    let mut wake = minute;
    if now >= minute {
        s.background.minute = Some(now + MINUTE);
        wake = now + MINUTE;
        if !quiet {
            let own = paced(s).map_or(&[][..], |(_, names)| names);
            s.again_beside(|q| live(q) && !own.contains(&q.name));
        }
    }
    if let Some((seconds, names)) = paced(s).filter(|_| !s.background.running) {
        let seconds = seconds.max(s.background.rest);
        let next = *s.background.next.get_or_insert(now + seconds);
        if now >= next {
            s.background.next = Some(now + seconds);
            if !quiet {
                s.again(names.iter().copied());
            }
        }
        wake = wake.min(s.background.next.unwrap_or(now + seconds));
    }
    tx.wake_after(Duration::from_secs_f64((wake - now).max(0.02)));
}

impl Desktop {
    /// Opens what the section and its filters ask for now. A document that
    /// answers the same question stays on screen until it was read again.
    pub(crate) fn refresh(&mut self) {
        self.read_page(false)
    }
    /// Reads the page again without blanking it first.
    pub(crate) fn reload(&mut self) {
        self.read_page(true)
    }
    fn read_page(&mut self, keep: bool) {
        self.task_editor.dismiss();
        if workspace::receipts::refresh_if_open(self) {
            return;
        }
        workspace::governance::cancel_cost(self);
        workspace::inspector::close(self);
        self.generation += 1;
        let older_history = workspace::preparing_history(self);
        self.cancel.store(true, Ordering::Release);
        self.background.leave();
        let discovering = !matches!(self.scope, Route::Ready | Route::Restored);
        let mut queries = if self.in_setup || discovering {
            data::setup_queries()
        } else {
            data::scoped(self.nav.current(), &self.filters, self.scope)
        };
        workspace::filter_queries(self, &mut queries);
        let section = self.nav.current();
        let summary = if section == Section::Costs && !self.in_setup {
            costs::prepare(self, &mut queries)
        } else {
            costs::leave(self);
            None
        };
        let (shown, old);
        if older_history {
            (shown, old) = (Vec::new(), self.shown.all_unread());
        } else {
            self.workspace.action = None;
            self.workspace.status_help = None;
            (shown, old) = self.keep(keep, discovering, &queries);
        }
        self.error = None;
        self.loading = true;
        #[cfg(any(test, feature = "fixture-preview"))]
        if let Some(preview) = self.preview.clone() {
            let result = preview.read_page(self, queries, summary);
            self.accept(self.generation, result);
            return;
        }
        queries.retain(|q| !shown.contains(&q.name));
        self.asked = queries.iter().map(|q| q.name).collect();
        self.arrived.clear();
        let mut known: Documents = summary.map(|doc| ("summary", doc)).into_iter().collect();
        if section == Section::Rules {
            // The rules of a project follow from these.
            for name in ["status", "sessions"] {
                if let Some(doc) = shown.contains(&name).then(|| &self.docs[name]) {
                    known.insert(name, doc.clone());
                }
            }
        }
        // The rules of a project follow, whatever else is on screen.
        if queries.is_empty() && section != Section::Rules {
            self.accept(self.generation, Ok(Documents::new()));
        } else {
            let scope = if discovering {
                Route::Unknown
            } else {
                self.scope
            };
            self.submit(queries, known, scope);
        }
        self.again(old);
    }
    pub(crate) fn submit(&mut self, queries: Vec<Query>, known: Documents, scope: Route) {
        let Some(reader) = &self.reader else { return };
        self.cancel = Arc::new(AtomicBool::new(false));
        let accept = part_of_a_page(&queries).unwrap_or(Desktop::accept);
        let job = Job {
            generation: self.generation,
            rules: (!self.in_setup && self.nav.current() == Section::Rules)
                .then(|| self.filters.clone()),
            queries,
            known,
            scope,
            cancel: self.cancel.clone(),
        };
        *reader.next.lock().unwrap() = Some(job);
        if let Err(mpsc::TrySendError::Disconnected(_)) = reader.wake.try_send(()) {
            accept(self, self.generation, Err("worker_stopped".into()));
        }
    }
    pub(crate) fn accept_commits(&mut self, generation: u64, sequence: u64, count: u64) {
        if generation == self.generation
            && self
                .docs
                .get("items")
                .is_some_and(|doc| doc["data"]["sequence"] == sequence)
        {
            self.docs.insert("commits", count.into());
        }
    }
    /// Some documents of a page that is still being read.
    fn accept_part(&mut self, generation: u64, docs: Documents) {
        // An older page of a timeline is joined to what is shown as a whole.
        if generation == self.generation && self.loading && !workspace::joining_history(self) {
            // The whole list came too, not only what was cut from it.
            self.arrived.extend(docs.keys().copied());
            let shown = self.show(docs);
            self.arrived.extend(shown);
        }
    }
    /// Documents that were read again behind the page.
    fn accept_again(&mut self, page: u64, docs: Documents) {
        if page != self.background.page || !self.settled() {
            return;
        }
        self.show(docs);
        self.follow_project();
    }
    /// Without a choice, Rules shows the project of the newest chat.
    fn follow_project(&mut self) {
        if self.reader.is_some()
            && self.nav.current() == Section::Rules
            && !self.loading
            && crate::rules::moved(self)
        {
            self.docs.remove("rules");
            self.docs.remove("hooks");
            self.refresh();
        }
    }
    /// Another read takes the place of a page that is not complete. What the
    /// page still lacks is read behind it.
    pub(crate) fn carry_over(&mut self) {
        self.arrived.clear();
        let asked = std::mem::take(&mut self.asked);
        let missing = asked
            .into_iter()
            .filter(|name| !self.docs.contains_key(name));
        let missing: Vec<_> = missing.collect();
        self.again(missing);
    }
    fn show(&mut self, mut docs: Documents) -> Vec<&'static str> {
        // The window can have left the chat without another read.
        docs.retain(|name, doc| {
            !matches!(*name, "timeline" | "session_detail") || workspace::describes(self, name, doc)
        });
        // The pages that show these begin with what the sidebar just read.
        if let Some(status) = docs.remove("health") {
            self.shown.learn("status", SIDEBAR[0].2, &status);
            self.status = status;
        }
        if let Some(waiting) = docs.remove("badge") {
            self.shown.learn("attention", SIDEBAR[1].2, &waiting);
            self.badge = waiting["total_items"].as_u64();
        }
        let shown = self.take_in(docs);
        data::settle(&mut self.docs);
        self.notice();
        shown
    }
    /// What the rest of the window learns from the documents of a page.
    fn notice(&mut self) {
        if !self.filters.resolved
            && self.filters.provider.is_none()
            && !self.shown.unread("attention")
            && let Some(doc) = self.docs.get("attention")
        {
            self.badge = doc["total_items"].as_u64();
        }
        if !self.shown.unread("status")
            && let Some(status) = self.docs.get("status").cloned()
        {
            let plan = std::mem::replace(&mut self.plan, plan(&status));
            self.status = status;
            if !plan.is_null() && plan != self.plan {
                // Another plan or another agent decides now, so nothing from
                // before holds.
                self.shown.forget();
                self.docs.retain(|name, _| *name == "status");
                self.refresh();
            }
        }
        crate::tray::refresh(self);
        let scan = self.docs.get("scan");
        if let Some(report) = scan.filter(|v| crate::agents::valid("scan", v)) {
            self.last_scan = Some(report.clone());
        }
    }
    pub(crate) fn accept(&mut self, generation: u64, result: Result<Documents, String>) {
        if generation != self.generation {
            return;
        }
        self.loading = false;
        crate::owner::release(self);
        let asked = std::mem::take(&mut self.asked);
        let arrived = std::mem::take(&mut self.arrived);
        let joined = workspace::joining_history(self);
        let mut docs = match workspace::accept_history(self, result) {
            Ok(docs) => docs,
            Err(error) => {
                if !crate::history::start_over(self, &error) {
                    self.error = Some(error);
                }
                return;
            }
        };
        if self.scope == Route::Restored
            && let Some(setup) = &self.discovery
        {
            docs.entry("setup").or_insert_with(|| setup.clone());
        }
        if self.nav.current() == Section::Agents
            && self.filters.state.is_none()
            && self.scope == Route::Ready
            && let Some(scan) = &self.last_scan
        {
            docs.entry("scan").or_insert_with(|| scan.clone());
        }
        // What was shown on the way stays. By now it can be newer than this.
        for name in &arrived {
            docs.remove(name);
        }
        // What the page can do without and did not get is not shown as it was.
        for name in asked.into_iter().filter(|name| !arrived.contains(name)) {
            self.docs.remove(name);
        }
        if docs.contains_key("items") {
            // The commits belonged to the list before this one.
            self.docs.remove("commits");
        }
        if joined {
            // Only the timeline is new. The rest is what the page had.
            self.docs.append(&mut docs);
            workspace::ask_shorter(self);
        } else {
            self.take_in(docs);
        }
        if self.nav.current() == Section::Rules {
            for name in self.shown.left_unread(&["rules", "hooks"]) {
                self.docs.remove(name);
            }
        }
        data::settle(&mut self.docs);
        self.notice();
        if self.nav.current() == Section::Workspace {
            workspace::governance::after_refresh(self);
        }
        if self.nav.current() == Section::Rules && !self.in_setup {
            self.follow_project();
            if !self.loading {
                crate::rules::loaded(self)
            }
        }
    }
}

#[cfg(test)]
#[path = "background_read_tests.rs"]
mod tests;
