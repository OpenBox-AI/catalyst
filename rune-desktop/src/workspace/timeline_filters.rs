//! What the Timeline shows: the segments above the log, the numbers of the
//! decision summary, and the header's filters and search. The CLI narrows the
//! log itself. Search text goes through standard input only.
use super::timeline_log::{Counts, Narrow};
use super::timeline_view::Rows;
use super::{Desktop, Palette};
use rune::{El, TextEdit, TextStyle, Tx, col, row, text};
use rune_kit::{Kit, Select, SelectAppearance};
use serde_json::Value;

const MAX_QUERY_BYTES: usize = 256;
const SEARCH_DELAY: f64 = 0.25;

#[derive(Default, Clone, Copy, Debug, PartialEq, Eq)]
enum View {
    #[default]
    All,
    Attention,
    Blocked,
    Failed,
    Changes,
    Asked,
    Corrected,
    Stopped,
    Technical,
}

const SEGMENTS: [(View, &str); 5] = [
    (View::All, "All"),
    (View::Attention, "Needs a look"),
    (View::Blocked, "Blocked"),
    (View::Failed, "Failed"),
    (View::Changes, "Changed files"),
];

/// Each number of the decision summary, the view behind it and its meaning.
const NUMBERS: [(View, &str, &str, &str); 3] = [
    (
        View::Asked,
        "questions",
        "Questions asked",
        "Questions are the ones Catalyst asked you about a held action.",
    ),
    (
        View::Corrected,
        "corrected",
        "Corrected without you",
        "Corrected means the agent went on another way and you were not asked.",
    ),
    (
        View::Stopped,
        "stopped",
        "Actions stopped",
        "Stopped actions were held and have not run.",
    ),
];

struct Filter {
    name: &'static str,
    flag: &'static str,
    options: &'static [(&'static str, &'static str)],
}

const FILTERS: [Filter; 5] = [
    Filter {
        name: "Kind",
        flag: "--kind",
        options: &[
            ("", "All kinds"),
            ("prompt", "Prompt"),
            ("tool", "Tool"),
            ("model", "Model call"),
            ("goal", "Goal"),
            ("review", "Review"),
            ("lifecycle", "Chat event"),
            ("observation", "Observation"),
        ],
    },
    Filter {
        name: "Catalyst decision",
        flag: "--verdict",
        options: &[
            ("", "All decisions"),
            ("allow", "Allowed"),
            ("warn", "Warned"),
            ("block", "Blocked"),
            ("hold", "Waiting for you"),
            ("halt", "Halted"),
            ("unknown", "Unknown"),
        ],
    },
    Filter {
        name: "Result",
        flag: "--result",
        options: &[
            ("", "All results"),
            ("succeeded", "Succeeded"),
            ("failed", "Failed"),
            ("cancelled", "Cancelled"),
            ("unreported", "Unknown"),
            ("not_observed", "Didn’t see the result"),
            ("prevented", "Didn’t run"),
        ],
    },
    Filter {
        name: "Record",
        flag: "--evidence-state",
        options: &[
            ("", "All records"),
            ("complete", "Full"),
            ("partial", "Partial"),
            ("unknown", "Unknown"),
        ],
    },
    Filter {
        name: "Seen by",
        flag: "--source",
        options: &[
            ("", "Everyone"),
            ("hook", "Agent"),
            ("model", "AI check"),
            ("inference", "Catalyst’s guess"),
            ("openbox", "Catalyst"),
        ],
    },
];
/// How the CLI files Catalyst's own stops and skipped reviews. A turn lists
/// them under any filter, so the log shows them only when these values match.
const REVIEW_RECORD: [&str; FILTERS.len()] = ["review", "unknown", "", "", "openbox"];

#[derive(Default)]
pub(crate) struct State {
    view: View,
    choices: [usize; FILTERS.len()],
    search: TextEdit,
    /// The search the log was read with. Typing applies after a short pause.
    query: String,
    due: Option<f64>,
    searching: bool,
    drawer: bool,
    pending: Option<u64>,
    /// Counts and numbers cover the whole log. They stay while it is narrowed.
    counts: Option<(String, Counts)>,
    numbers: Option<(String, Value)>,
    pub(super) rows: Rows,
}

impl State {
    pub(super) fn query(&self) -> &str {
        if self.conversation() { &self.query } else { "" }
    }
    pub(super) fn too_long(&self) -> bool {
        self.conversation() && self.search.text.len() > MAX_QUERY_BYTES
    }
    /// Filters and search apply to the conversation, not to the other views.
    pub(super) fn conversation(&self) -> bool {
        matches!(self.view, View::All | View::Attention)
    }
    pub(super) fn technical(&self) -> bool {
        self.view == View::Technical
    }

    pub(crate) fn request(&self) -> (Vec<String>, Option<String>) {
        let dedicated = match self.view {
            View::All | View::Attention => None,
            View::Technical => return (Vec::new(), None),
            View::Changes => Some(("--kind", "tool")),
            View::Blocked => Some(("--verdict", "block")),
            View::Failed => Some(("--result", "failed")),
            View::Asked => Some(("--outcome", "asked")),
            View::Corrected => Some(("--outcome", "corrected")),
            View::Stopped => Some(("--outcome", "stopped")),
        };
        if let Some((flag, value)) = dedicated {
            return (vec![flag.into(), value.into()], None);
        }
        let mut args = Vec::new();
        if self.view == View::Attention {
            args.push("--attention".into());
        }
        for (filter, index) in FILTERS.iter().zip(self.choices) {
            if index != 0 {
                args.extend([filter.flag.into(), filter.options[index].0.into()]);
            }
        }
        let input = (!self.query.is_empty()).then(|| {
            args.push("--query-stdin".into());
            serde_json::json!({ "query": self.query }).to_string()
        });
        (args, input)
    }

    fn filtered(&self) -> bool {
        self.conversation() && self.choices.iter().any(|i| *i != 0)
    }
    pub(super) fn clearable(&self) -> bool {
        self.filtered()
    }

    pub(super) fn narrow(&self) -> Narrow {
        match self.view {
            View::Changes => Narrow::Changes,
            View::Asked | View::Corrected | View::Stopped => Narrow::Decisions,
            View::Blocked | View::Failed => Narrow::Filtered { reviews: false },
            _ if self.filtered() => Narrow::Filtered {
                reviews: FILTERS
                    .iter()
                    .zip(self.choices)
                    .zip(REVIEW_RECORD)
                    .all(|((f, i), record)| i == 0 || f.options[i].0 == record),
            },
            View::Attention => Narrow::Attention,
            _ if !self.query.is_empty() => Narrow::Search,
            _ => Narrow::None,
        }
    }
    /// Names one way of reading the log, so a new one starts at its newest turn.
    pub(super) fn stamp(&self) -> String {
        format!("{:?}{:?}{}", self.view, self.choices, self.query())
    }

    pub(super) fn empty_message(&self) -> &'static str {
        match self.view {
            View::Blocked => "No confirmed Catalyst blocks in the activity loaded so far.",
            View::Failed => "Nothing failed in the activity loaded so far.",
            View::Changes => "The agent changed no files in the activity loaded so far.",
            View::Asked => "No question to you is recorded here.",
            View::Corrected => "No corrected problem is recorded here.",
            View::Stopped => "No stopped action is recorded here.",
            _ if self.filtered() => "No activities match these filters.",
            View::Attention => "Nothing in this view needs attention.",
            _ if !self.query.is_empty() => "No activities match this search.",
            _ => "Nothing new yet.",
        }
    }
}

/// The full log's own document, when that is what the page shows.
fn whole<'a>(s: &'a Desktop, id: &str) -> Option<&'a Value> {
    let f = &s.workspace.timeline_filters;
    s.docs.get("timeline").filter(|doc| {
        f.narrow() == Narrow::None && !f.technical() && super::timeline_items(doc, id).is_some()
    })
}
fn counted(s: &Desktop, id: &str) -> Option<Counts> {
    whole(s, id)
        .map(|doc| super::timeline_view::counts(s, id, doc))
        .or_else(|| {
            let (owner, counts) = s.workspace.timeline_filters.counts.as_ref()?;
            (owner == id).then_some(*counts)
        })
}
fn numbers<'a>(s: &'a Desktop, id: &str) -> Option<&'a Value> {
    s.docs
        .get("timeline")
        .filter(|doc| super::timeline_items(doc, id).is_some())
        .map(|doc| &doc["session"]["decisions"])
        .or_else(|| {
            let (owner, value) = s.workspace.timeline_filters.numbers.as_ref()?;
            (owner == id).then_some(value)
        })
        .filter(|value| value.is_object())
}

// Replacing the activity page must not unmount the search editor.
fn refresh(s: &mut Desktop) {
    if s.in_setup
        || s.nav.current() != crate::Section::Workspace
        || !matches!(
            s.scope,
            crate::startup::Route::Ready | crate::startup::Route::Restored
        )
    {
        return;
    }
    let Some(id) = s.filters.session.clone() else {
        return;
    };
    super::inspector::close(s);
    s.cancel.store(true, std::sync::atomic::Ordering::Release);
    s.generation += 1;
    super::preparing_history(s);
    let mut queries = vec![crate::data::request(
        "timeline",
        &["timeline", "--session-ref", &id, "--from-end"],
    )];
    super::filter_queries(s, &mut queries);
    s.workspace.activity = None;
    s.workspace.timeline_reads.newer = false;
    s.workspace.timeline_filters.pending = Some(s.generation);
    s.docs.remove("timeline");
    s.shown.asks(&queries[0]);
    // What is read behind the page still belongs to the old filters.
    s.background.interrupt();
    s.carry_over();
    s.loading = true;
    #[cfg(any(test, feature = "fixture-preview"))]
    if let Some(preview) = &s.preview {
        let result = preview.read_page(s, queries, None);
        s.accept(s.generation, result);
        return;
    }
    s.submit(queries, Default::default(), s.scope);
}

#[cfg(test)]
pub(crate) fn filter_for_test(s: &mut Desktop) {
    choose(s, View::Blocked);
}

/// Changes what is shown, keeping the whole log's counts for the segments.
fn change(s: &mut Desktop, edit: impl FnOnce(&mut State)) {
    if let Some(id) = s.filters.session.clone() {
        let counts = counted(s, &id);
        let shown = numbers(s, &id).cloned();
        let f = &mut s.workspace.timeline_filters;
        f.counts = counts.map(|counts| (id.clone(), counts));
        f.numbers = shown.map(|value| (id, value));
    }
    let f = &mut s.workspace.timeline_filters;
    let before = f.request();
    let technical = f.technical();
    edit(f);
    f.rows = Rows::default();
    // The technical log reads the open snapshot, so the page stays as it is.
    if f.request() != before || (technical && !f.technical()) {
        refresh(s);
    }
}
fn choose(s: &mut Desktop, view: View) {
    if s.workspace.timeline_filters.view != view {
        change(s, |f| f.view = view);
    }
}
pub(super) fn clear(s: &mut Desktop) {
    change(s, |f| f.choices = [0; FILTERS.len()]);
}
pub(super) fn show_newer(s: &mut Desktop) {
    s.workspace.timeline_filters.rows = Rows::default();
    refresh(s);
}

fn typed(s: &mut Desktop, tx: &mut Tx) {
    let f = &mut s.workspace.timeline_filters;
    if f.search.text.len() > MAX_QUERY_BYTES || f.search.text == f.query {
        f.due = None;
    } else if f.search.text.is_empty() {
        f.due = None;
        change(s, |f| f.query.clear());
    } else {
        f.due = Some(tx.clock() + SEARCH_DELAY);
        tx.wake_after(std::time::Duration::from_secs_f64(SEARCH_DELAY));
    }
}
/// Applies a search once typing pauses.
pub(crate) fn poll(s: &mut Desktop, tx: &mut Tx) -> bool {
    let Some(due) = s.workspace.timeline_filters.due else {
        return false;
    };
    let left = due - tx.clock();
    if left > 0. {
        tx.wake_after(std::time::Duration::from_secs_f64(left));
        return false;
    }
    s.workspace.timeline_filters.due = None;
    change(s, |f| f.query.clone_from(&f.search.text));
    true
}

pub(super) fn reading(s: &Desktop) -> bool {
    s.workspace.timeline_filters.pending.is_some()
}
pub(super) fn merge(
    s: &mut Desktop,
    generation: u64,
    result: Result<crate::data::Documents, String>,
) -> Result<crate::data::Documents, String> {
    if s.workspace.timeline_filters.pending.take() != Some(generation) {
        return result;
    }
    let mut docs = std::mem::take(&mut s.docs);
    if let Ok(mut page) = result
        && let Some(doc) = page.remove("timeline")
    {
        docs.insert("timeline", doc);
    }
    Ok(docs)
}

pub(super) fn segments(s: &Desktop, id: &str, p: Palette, k: &Kit) -> El {
    let view = s.workspace.timeline_filters.view;
    let counts = counted(s, id);
    let options = SEGMENTS.map(|(each, name)| {
        let count = counts.map(|c| match each {
            View::Attention => c.attention,
            View::Blocked => c.blocked,
            View::Failed => c.failed,
            View::Changes => c.changes,
            _ => c.all,
        });
        (name, count)
    });
    let track = crate::shell::segmented(
        "timeline-show",
        "Show",
        &options,
        SEGMENTS.iter().position(|segment| segment.0 == view),
        p,
        k,
        |s, i| choose(s, SEGMENTS[i].0),
    );
    row().w_full().flex_wrap().items_center().child(track)
}

/// Shows the events, or the records they were made from.
pub(super) fn show_log(s: &mut Desktop, log: bool) {
    if log != s.workspace.timeline_filters.technical() {
        choose(s, if log { View::Technical } else { View::All });
    }
}

/// What Catalyst did about the chat's actions. A number that was not recorded
/// is left out. It is never shown as 0.
pub(super) fn decisions(s: &Desktop, id: &str, p: Palette, k: &Kit) -> Option<El> {
    let doc = numbers(s, id)?;
    let view = s.workspace.timeline_filters.view;
    let shown: Vec<_> = NUMBERS
        .iter()
        .filter_map(|n| Some((n, doc[n.1].as_u64()?)))
        .collect();
    if shown.is_empty() {
        return None;
    }
    let private = doc["private"] == true;
    let mut line = row().w_full().flex_wrap().items_center().gap(8.);
    let mut note = String::new();
    for ((opens, _, name, means), n) in &shown {
        let opens = *opens;
        let words = |weight, ink| {
            row()
                .gap(4.)
                .child(
                    text(*name)
                        .font(TextStyle::new(14., weight).lh(20.))
                        .color(ink),
                )
                .child(
                    text(n.to_string())
                        .font(TextStyle::new(14., 600.).lh(20.))
                        .color(ink),
                )
        };
        // Nothing opens behind a 0. A private chat shows its counts only.
        line = line.child(if private || *n == 0 {
            words(400., p.muted).px(8.)
        } else {
            let on = view == opens;
            let mut button = row()
                .key(format!("timeline-number-{name}"))
                .role("button")
                .label(format!("{name} {n}"))
                .checked(on)
                .focusable(true)
                .press_on_return()
                .focus_ring(2., 0., p.ring)
                .hover_fill(p.control_hover)
                .on_press(move |s: &mut Desktop| choose(s, if on { View::All } else { opens }))
                .h(32.)
                .px(12.)
                .items_center()
                .radius(k.radius.md)
                .child(words(500., p.foreground));
            if on {
                button = button
                    .border(1., p.input)
                    .fill(crate::theme::control_fill(k));
            }
            button
        });
        note.push_str(means);
        note.push(' ');
    }
    if shown.len() > 1 && shown.iter().any(|(n, _)| n.0 == View::Stopped) {
        note.push_str("One action can be in more than one number. ");
    }
    if private {
        note.push_str("Some of this session is private, so only the counts are shown.");
    }
    Some(
        col()
            .key("decision-summary")
            .role("group")
            .label("Catalyst decisions in this session")
            .w_full()
            .gap(4.)
            .child(line)
            .child(
                text(note.trim_end().to_owned())
                    .font(TextStyle::new(12., 400.).lh(18.))
                    .color(p.muted)
                    .wrap(),
            ),
    )
}

/// Filters and search for the header, while the conversation is shown.
pub(crate) fn toolbar(s: &Desktop, p: Palette, k: &Kit, width: f32) -> Vec<El> {
    let f = &s.workspace.timeline_filters;
    if !super::full_session(s) || s.workspace.goal || s.workspace.receipts.open || !f.conversation()
    {
        return Vec::new();
    }
    let on = f.choices.iter().filter(|i| **i != 0).count();
    let filters = crate::shell::filters_button(k, p, on, width < 900., |s| {
        s.workspace.menu = None;
        s.workspace.timeline_filters.drawer = true
    })
    .key("timeline-filters");
    let search = crate::shell::Search {
        edit: &f.search,
        label: "Search this chat",
        focused: f.searching,
        window: width,
        on_edit: |s| &mut s.workspace.timeline_filters.search,
        on_change: typed,
        on_focus: |s, within| s.workspace.timeline_filters.searching = within,
    }
    .build(k, p)
    .key("timeline-search");
    vec![filters, search]
}

fn picker(s: &Desktop, k: &Kit, layers: &mut Vec<El>, i: usize) -> El {
    let filter = &FILTERS[i];
    let index = s.workspace.timeline_filters.choices[i];
    let labels: Vec<_> = filter.options.iter().map(|option| option.1).collect();
    let name = filter.name;
    let select = Select::new(name, &labels)
        .appearance(SelectAppearance::Field)
        .label(name)
        .current(Some(labels[index]))
        .fill()
        .open(s.workspace.menu == Some(name))
        .on_toggle(move |s: &mut Desktop| {
            s.workspace.menu = (s.workspace.menu != Some(name)).then_some(name)
        })
        .on_close(|s: &mut Desktop| s.workspace.menu = None)
        .on_choose(move |s: &mut Desktop, choice, _| {
            s.workspace.menu = None;
            if let Some(next) = filter.options.iter().position(|x| x.1 == choice)
                && next != index
            {
                change(s, |f| f.choices[i] = next);
            }
        });
    crate::theme::form_select(select.build(k, layers), k)
}

fn close_drawer(s: &mut Desktop) {
    s.workspace.menu = None;
    s.workspace.timeline_filters.drawer = false;
}
pub(crate) fn drawer(s: &Desktop, p: Palette, k: &Kit, layers: &mut Vec<El>) {
    let f = &s.workspace.timeline_filters;
    if !f.drawer || !f.conversation() || s.workspace.goal || !super::full_session(s) {
        return;
    }
    let mut popups = Vec::new();
    let mut fields = col();
    for (i, filter) in FILTERS.iter().enumerate() {
        let input = picker(s, k, &mut popups, i);
        fields = fields.child(crate::shell::form_field(filter.name, input, p, k));
    }
    layers.push(crate::shell::drawer(
        "Filters",
        "timeline-filters-panel",
        fields,
        crate::shell::filters_foot(k, "timeline-filters", f.filtered(), clear, close_drawer),
        close_drawer,
        p,
        k,
    ));
    layers.extend(popups);
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn searched(text: &str) -> State {
        State {
            search: TextEdit::new(text),
            query: text.into(),
            ..Default::default()
        }
    }

    #[test]
    fn every_filter_keeps_cli_order_and_search_is_stdin_only() {
        let mut f = State {
            view: View::Attention,
            choices: [2, 3, 2, 2, 4],
            ..searched(" Déjà vu ")
        };
        let (args, input) = f.request();
        assert_eq!(
            args,
            [
                "--attention",
                "--kind",
                "tool",
                "--verdict",
                "block",
                "--result",
                "failed",
                "--evidence-state",
                "partial",
                "--source",
                "openbox",
                "--query-stdin"
            ]
        );
        assert_eq!(input, Some(json!({"query":" Déjà vu "}).to_string()));
        f.choices = [0; 5];
        assert_eq!(f.request().0, ["--attention", "--query-stdin"]);
    }

    #[test]
    fn switching_views_keeps_conversation_settings_out_of_dedicated_reads() {
        let mut f = State {
            choices: [1, 0, 0, 0, 0],
            ..searched("hello")
        };
        for (view, flag, value) in [
            (View::Changes, "--kind", "tool"),
            (View::Blocked, "--verdict", "block"),
            (View::Failed, "--result", "failed"),
            (View::Asked, "--outcome", "asked"),
            (View::Corrected, "--outcome", "corrected"),
            (View::Stopped, "--outcome", "stopped"),
        ] {
            f.view = view;
            assert_eq!(f.request(), (vec![flag.into(), value.into()], None));
        }
        f.view = View::Technical;
        assert_eq!(f.request(), (vec![], None));
        f.view = View::All;
        assert_eq!(f.request().0, ["--kind", "prompt", "--query-stdin"]);
    }

    #[test]
    fn stops_show_under_filters_only_when_their_own_record_matches() {
        let narrow = |view, choices| {
            State {
                view,
                choices,
                ..Default::default()
            }
            .narrow()
        };
        let reviews = Narrow::Filtered { reviews: true };
        let without = Narrow::Filtered { reviews: false };
        assert_eq!(narrow(View::All, [0; 5]), Narrow::None);
        assert_eq!(narrow(View::Attention, [0; 5]), Narrow::Attention);
        assert_eq!(narrow(View::All, [5, 6, 0, 0, 4]), reviews);
        assert_eq!(narrow(View::Attention, [5, 0, 0, 0, 0]), reviews);
        assert_eq!(narrow(View::All, [2, 0, 0, 0, 0]), without);
        assert_eq!(narrow(View::All, [0, 0, 1, 0, 0]), without);
        assert_eq!(narrow(View::Blocked, [5, 6, 0, 0, 4]), without);
        assert_eq!(searched("x").narrow(), Narrow::Search);
    }

    fn open_chat() -> Desktop {
        let mut s = Desktop::default();
        s.nav.go(crate::Section::Workspace);
        s.filters.session = Some("active".into());
        s.scope = crate::startup::Route::Ready;
        s.workspace.open_timeline(None);
        s.docs.insert("sessions", json!({"page":{"number":1,"pages":1,"as_of":"now"},"sessions":[{"session_ref":"active","tool":"codex","project_root":"/code"}]}));
        s
    }

    #[test]
    fn a_long_search_keeps_the_last_valid_read_and_clearing_applies_at_once() {
        let mut s = open_chat();
        let mut tx = Tx::default();
        let search = |s: &mut Desktop, text: String, tx: &mut Tx| {
            s.workspace.timeline_filters.search = TextEdit::new(&text);
            typed(s, tx);
        };
        search(&mut s, "é".repeat(128), &mut tx);
        let f = &mut s.workspace.timeline_filters;
        assert!(f.query.is_empty() && !f.too_long());
        f.due = Some(0.);
        assert!(poll(&mut s, &mut tx));
        let valid = s.workspace.timeline_filters.request();
        assert!(valid.1.is_some());
        search(&mut s, "é".repeat(128) + "a", &mut tx);
        assert!(s.workspace.timeline_filters.too_long());
        assert!(!poll(&mut s, &mut tx));
        assert_eq!(s.workspace.timeline_filters.request(), valid);
        search(&mut s, String::new(), &mut tx);
        assert_eq!(s.workspace.timeline_filters.request(), (vec![], None));
    }

    #[test]
    fn filtering_keeps_the_chat_and_search_mounted_while_the_new_page_loads() {
        let mut s = open_chat();
        s.workspace.timeline_filters.search = TextEdit::new("private query");
        s.workspace.timeline_filters.due = Some(0.);
        assert!(poll(&mut s, &mut Tx::default()));
        assert!(s.docs.contains_key("sessions"));
        assert_eq!(s.workspace.timeline_filters.query(), "private query");
        let mut queries = crate::data::scoped(crate::Section::Workspace, &s.filters, s.scope);
        crate::workspace::filter_queries(&s, &mut queries);
        let q = queries.iter().find(|q| q.name == "timeline").unwrap();
        assert!(!q.args.join(" ").contains("private query"));
        assert_eq!(q.input.as_deref(), Some(r#"{"query":"private query"}"#));
    }

    #[test]
    fn counts_and_numbers_of_the_whole_log_stay_while_it_is_narrowed() {
        let mut s = open_chat();
        s.docs.insert("timeline", json!({
            "schema_version":1,"mode":"list","projection_version":2,"session_ref":"active","snapshot":"one",
            "session":{"decisions":{"stopped":2}},"items":[],
            "groups":[{"kind":"turn","summary":{"actions":7,"blocked":3,"failed":1}}],
        }));
        choose(&mut s, View::Blocked);
        assert!(!s.docs.contains_key("timeline"));
        assert_eq!(counted(&s, "active").unwrap().all, 7);
        assert_eq!(numbers(&s, "active").unwrap()["stopped"], 2);
        assert!(counted(&s, "other").is_none());
        choose(&mut s, View::Failed);
        assert_eq!(counted(&s, "active").unwrap().blocked, 3);
    }

    #[test]
    fn the_technical_log_keeps_the_counts_of_the_log_it_was_opened_from() {
        let mut s = open_chat();
        let page = |actions: u64| {
            json!({
                "schema_version":1,"mode":"list","projection_version":2,"session_ref":"active",
                "snapshot":"one","items":[],
                "groups":[{"kind":"turn","summary":{"actions":actions}}],
            })
        };
        s.docs.insert("timeline", page(5));
        choose(&mut s, View::Technical);
        // A new read brings only the newest page.
        s.docs.insert("timeline", page(3));
        assert_eq!(counted(&s, "active").unwrap().all, 5);
    }

    #[test]
    fn the_technical_log_keeps_the_open_snapshot() {
        let mut s = open_chat();
        let doc = json!({"schema_version":1,"mode":"list","projection_version":2,"session_ref":"active","snapshot":"one","items":[],"groups":[]});
        s.docs.insert("timeline", doc.clone());
        choose(&mut s, View::Technical);
        assert_eq!(s.docs["timeline"], doc);
        assert!(!s.loading);
        choose(&mut s, View::All);
        assert!(!s.docs.contains_key("timeline"));
    }
}

#[cfg(test)]
mod replay {
    use super::super::{field, history_pages, reference};
    use super::*;
    #[test]
    #[ignore = "requires browser timeline filter captures"]
    fn search_keeps_focus_across_a_recorded_query_and_clear() {
        let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
        let mut s = crate::fixtures::open(&root).unwrap();
        s.go(crate::Section::Workspace);
        let id = s.docs["sessions"]["sessions"][0]["session_ref"]
            .as_str()
            .unwrap()
            .to_owned();
        s.filters.session = Some(id.clone());
        s.workspace.open_timeline(None);
        s.refresh();
        let full = s.docs["timeline"].clone();
        let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
        rt.frame(0.);
        rt.update(|_, tx| tx.focus("timeline-search", true));
        rt.frame(0.);
        for c in ["r", "e", "a", "d"] {
            rt.ime(rune::Ime::Commit(c.into()));
            rt.frame(1. / 60.);
            assert!(rt.presented("timeline-search").is_some());
            assert_eq!(rt.state.docs["timeline"]["session_ref"], id);
        }
        assert_eq!(rt.state.workspace.timeline_filters.query(), "");
        rt.update(|s, tx| {
            s.workspace.timeline_filters.due = Some(0.);
            assert!(poll(s, tx));
        });
        rt.frame(0.);
        assert_eq!(rt.state.workspace.timeline_filters.query(), "read");
        assert_ne!(rt.state.docs["timeline"], full);
        rt.update(|s, tx| {
            s.workspace.timeline_filters.search = TextEdit::default();
            typed(s, tx);
        });
        rt.frame(0.);
        assert_eq!(
            field(&rt.state.docs["timeline"], "snapshot"),
            field(&full, "snapshot")
        );
        assert_eq!(reference(&rt.state.docs["timeline"]), id);
        assert!(
            history_pages::previous(&full).is_none() || rt.presented("timeline-search").is_some()
        );
    }
}
