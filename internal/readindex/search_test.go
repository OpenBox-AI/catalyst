package readindex

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

var (
	searchRefA = "sref1_" + strings.Repeat("a", 64)
	searchRefB = "sref1_" + strings.Repeat("b", 64)
)

// searchAction is one hook invocation's rows as the tests write them.
type searchAction struct {
	ref, invocation, kind, tool string
	at                          time.Time
	// input is captured tool input; quoteOff records it with capture off.
	input    string
	quoteOff bool
	// field names the content field input is recorded under (default input).
	field   string
	hook    string
	reason  string // captured governance reason, on its own row
	verdict string // governance verdict, on the reason's row
	result  string // execution on the input row
}

func (s searchAction) lines(t *testing.T) string {
	t.Helper()
	base := func() trace.Record {
		kind := s.kind
		if kind == "" {
			kind = "tool"
		}
		r := trace.ActivityRecord(kind, "hook", s.at)
		r.TS, r.Provider, r.SessionRef, r.SessionID, r.HookInvocationID = s.at, "claude-code", s.ref, "native-"+s.ref[6:10], s.invocation
		r.Activity.Tool = s.tool
		if s.hook != "" {
			r.Activity.Labels = map[string]string{trace.LabelHook: s.hook}
		}
		return r
	}
	var out strings.Builder
	write := func(r trace.Record) {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(b)
		out.WriteByte('\n')
	}
	main := base()
	main.Activity.Execution = s.result
	if s.input != "" {
		name := s.field
		if name == "" {
			name = "input"
		}
		field := trace.CaptureField(s.input, true, !s.quoteOff)
		main.Activity.Content = map[string]trace.ContentAvailability{name: field.Availability()}
		main.Detail = map[string]any{"content": map[string]trace.ContentField{name: field}}
	}
	write(main)
	if s.verdict != "" || s.reason != "" {
		gov := base()
		gov.Stage = "activity.governance"
		if s.verdict != "" {
			gov.Activity.Governance = &trace.GovernanceEvidence{Verdict: s.verdict, Source: "local_constraints", Applied: s.verdict}
		}
		if s.reason != "" {
			field := trace.CaptureField(s.reason, true, true)
			gov.Activity.Content = map[string]trace.ContentAvailability{"reason": field.Availability()}
			gov.Detail = map[string]any{"content": map[string]trace.ContentField{"reason": field}}
		}
		write(gov)
	}
	return out.String()
}

func writeSearchActions(t *testing.T, f *fixture, file string, actions ...searchAction) {
	t.Helper()
	var b strings.Builder
	for _, a := range actions {
		b.WriteString(a.lines(t))
	}
	appendFile(t, filepath.Join(f.src.TraceDir, file), b.String())
}

func search(t *testing.T, f *fixture, q HistoryQuery) SearchResult {
	t.Helper()
	res, err := f.db.Search(context.Background(), q)
	if err != nil {
		t.Fatalf("search %+v: %v", q, err)
	}
	return res
}

func hitInvocations(t *testing.T, f *fixture, res SearchResult) []string {
	t.Helper()
	var out []string
	for _, h := range res.Hits {
		out = append(out, invocationOf(t, f, h))
	}
	return out
}

// invocationOf names a hit by the invocation its first evidence row carries.
func invocationOf(t *testing.T, f *fixture, h SearchHit) string {
	t.Helper()
	if len(h.EvidenceIDs) == 0 {
		t.Fatalf("hit without evidence: %+v", h)
	}
	rows, err := f.db.sql.Query(`SELECT file_key, offset, line_sha256, line FROM trace WHERE session_ref=?`, h.SessionRef)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		id   string
		blob []byte
	}
	var all []row
	for rows.Next() {
		var key, digest string
		var off int64
		var blob []byte
		if err := rows.Scan(&key, &off, &digest, &blob); err != nil {
			t.Fatal(err)
		}
		all = append(all, row{evidenceIdentity(h.SessionRef, key, off, digest), blob})
	}
	rows.Close()
	for _, r := range all {
		if r.id != h.EvidenceIDs[0] {
			continue
		}
		line, err := decodeStored(context.Background(), f.db.sql, r.blob)
		if err != nil {
			t.Fatal(err)
		}
		var rec trace.Record
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatal(err)
		}
		return rec.HookInvocationID
	}
	t.Fatalf("evidence %s not found", h.EvidenceIDs[0])
	return ""
}

func searchFixture(t *testing.T, actions ...searchAction) *fixture {
	t.Helper()
	f := newFixture(t)
	writeSearchActions(t, f, "trace-2026-11-11.jsonl", actions...)
	f.ingest(t)
	return f
}

// A driver upgrade that drops FTS5 or its trigram tokenizer must fail here,
// not in a developer's search box.
func TestSearchFTS5TrigramTableIsCreated(t *testing.T) {
	f := newFixture(t)
	var ddl string
	if err := f.db.sql.QueryRow(`SELECT sql FROM sqlite_master WHERE name='trace_search_fts'`).Scan(&ddl); err != nil {
		t.Fatalf("the store has no search index: %v", err)
	}
	if !strings.Contains(ddl, "trigram") {
		t.Fatalf("search index is not trigram: %s", ddl)
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE VIRTUAL TABLE t USING fts5(x, tokenize='trigram', detail=none)`); err != nil {
		t.Fatalf("driver cannot create an FTS5 trigram table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO t(x) VALUES('/Users/Dev/Repo/Internal/Loader.go'), ('unrelated')`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM t WHERE x LIKE '%internal/load%'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("case-insensitive path substring: n=%d err=%v", n, err)
	}
}

func TestSearchFindsSubstringInPathAndCapturedQuote(t *testing.T) {
	at := testNow.Add(-time.Hour)
	f := searchFixture(t,
		searchAction{ref: searchRefA, invocation: "edit", tool: "Edit", at: at,
			input: `{"file_path":"/repo/internal/Config/loader.go","old_string":"alpha beta gamma"}`},
		searchAction{ref: searchRefA, invocation: "other", tool: "Bash", at: at.Add(time.Minute), input: `{"command":"ls"}`},
	)
	res := search(t, f, HistoryQuery{Text: "config/LOADER"})
	if len(res.Hits) != 1 || res.Hits[0].Path != "/repo/internal/Config/loader.go" || res.Hits[0].Tool != "Edit" {
		t.Fatalf("path search: %+v", res.Hits)
	}
	res = search(t, f, HistoryQuery{Text: "beta gam"})
	if len(res.Hits) != 1 || !strings.Contains(res.Hits[0].Quote, "alpha beta gamma") {
		t.Fatalf("quote search: %+v", res.Hits)
	}
	if res := search(t, f, HistoryQuery{Text: "nowhere-to-be-found"}); len(res.Hits) != 0 {
		t.Fatalf("absent text matched: %+v", res.Hits)
	}
	if h := res.Hits[0]; h.SessionRef != searchRefA || h.Provider != "claude-code" || !h.RecordedAt.Equal(at) || len(h.EvidenceIDs) != 1 || h.Result != "unreported" {
		t.Fatalf("hit fields: %+v", h)
	}
}

// The text the timeline shows as the agent's or the developer's own words is
// searchable when captured, as the session's search box matched it before.
func TestSearchFindsCapturedConversationText(t *testing.T) {
	at := testNow.Add(-time.Hour)
	f := searchFixture(t,
		searchAction{ref: searchRefA, invocation: "msg", kind: "observation", hook: "MessageDisplay", at: at,
			field: trace.ContentMessage, input: "I refactored the retry loop in the uploader"},
		searchAction{ref: searchRefA, invocation: "ask", kind: "review", at: at.Add(time.Minute),
			field: trace.ContentQuestion, input: "Should the cache survive a restart?"},
		searchAction{ref: searchRefA, invocation: "hidden", kind: "observation", hook: "MessageDisplay", at: at.Add(2 * time.Minute),
			field: trace.ContentMessage, input: "private musings", quoteOff: true},
	)
	if res := search(t, f, HistoryQuery{Text: "retry loop"}); len(res.Hits) != 1 || !strings.Contains(res.Hits[0].Quote, "retry loop") {
		t.Fatalf("message search: %+v", res.Hits)
	}
	if res := search(t, f, HistoryQuery{Text: "survive a restart"}); len(res.Hits) != 1 {
		t.Fatalf("question search: %+v", res.Hits)
	}
	if res := search(t, f, HistoryQuery{Text: "musings"}); len(res.Hits) != 0 {
		t.Fatalf("an uncaptured message was searchable: %+v", res.Hits)
	}
}

func TestSearchFindsNothingInAQuoteRecordedWithCaptureOff(t *testing.T) {
	f := searchFixture(t, searchAction{ref: searchRefA, invocation: "off", tool: "Bash", at: testNow.Add(-time.Hour),
		input: `{"command":"cat private-notes.txt"}`, quoteOff: true})
	if res := search(t, f, HistoryQuery{Text: "private-notes"}); len(res.Hits) != 0 {
		t.Fatalf("an uncaptured quote was searchable: %+v", res.Hits)
	}
	// The row itself is indexed: its structural facts still match.
	res := search(t, f, HistoryQuery{Text: "bash"})
	if len(res.Hits) != 1 || res.Hits[0].Quote != "" {
		t.Fatalf("structural search: %+v", res.Hits)
	}
	var text string
	if err := f.db.sql.QueryRow(`SELECT search_text FROM trace_search`).Scan(&text); err != nil || strings.Contains(text, "private") {
		t.Fatalf("stored search text %q (%v)", text, err)
	}
}

// The sessions list's search finds a session by any of its stored actions,
// with the same substring rules as Search, including an action's later rows.
func TestSessionsMatchingTextNamesEachSessionWithAMatchingAction(t *testing.T) {
	at := testNow.Add(-time.Hour)
	f := searchFixture(t,
		searchAction{ref: searchRefA, invocation: "edit", tool: "Edit", at: at, input: `{"file_path":"/repo/internal/Config/loader.go"}`},
		searchAction{ref: searchRefA, invocation: "again", tool: "Edit", at: at.Add(time.Minute), input: `{"file_path":"/repo/Config/loader_test.go"}`},
		searchAction{ref: searchRefB, invocation: "blocked", tool: "Bash", at: at.Add(2 * time.Minute), input: `{"command":"ls"}`,
			verdict: "block", reason: "touches the deploy secrets"},
		searchAction{ref: searchRefB, invocation: "off", tool: "Bash", at: at.Add(3 * time.Minute), input: `{"command":"cat hidden-notes"}`, quoteOff: true},
	)
	for text, want := range map[string][]string{
		"config/LOADER":  {searchRefA},
		"deploy secrets": {searchRefB}, // on the action's governance row, not its first
		"Bash":           {searchRefB},
		"/repo/":         {searchRefA},
		"g/":             {searchRefA}, // under a trigram: the LIKE fallback
		"hidden-notes":   nil,          // recorded with capture off
		"absent text":    nil,
		"":               nil,
	} {
		got, err := f.db.SessionsMatchingText(context.Background(), text)
		if err != nil {
			t.Fatalf("text %q: %v", text, err)
		}
		var refs []string
		for ref := range got {
			refs = append(refs, ref)
		}
		slices.Sort(refs)
		if !slices.Equal(refs, want) {
			t.Fatalf("text %q: sessions %v, want %v", text, refs, want)
		}
	}
	if _, err := f.db.SessionsMatchingText(context.Background(), strings.Repeat("x", MaxSearchTextBytes+1)); TimelineErrorCode(err) != "invalid_query" {
		t.Fatalf("over-long text: %v", err)
	}
}

func TestSearchShortTextUsesLikeFallback(t *testing.T) {
	f := searchFixture(t,
		searchAction{ref: searchRefA, invocation: "one", tool: "Bash", at: testNow.Add(-2 * time.Hour), input: `{"command":"echo Qz"}`},
		searchAction{ref: searchRefA, invocation: "two", tool: "Bash", at: testNow.Add(-time.Hour), input: `{"command":"echo 100%_done"}`},
	)
	for text, want := range map[string]int{"qz": 1, "Q": 1, "%": 1, "_": 1, "e": 2, "%_": 1, "zz": 0} {
		if res := search(t, f, HistoryQuery{Text: text}); len(res.Hits) != want {
			t.Fatalf("text %q: %d hits, want %d", text, len(res.Hits), want)
		}
	}
	// Wildcards in a longer text are literal too.
	if res := search(t, f, HistoryQuery{Text: "0%_d"}); len(res.Hits) != 1 {
		t.Fatalf("literal wildcard text: %+v", res.Hits)
	}
	if res := search(t, f, HistoryQuery{Text: "1_0"}); len(res.Hits) != 0 {
		t.Fatalf("underscore matched as a wildcard: %+v", res.Hits)
	}
}

func TestSearchDoesNotFindARedactedSecretByItsOriginalText(t *testing.T) {
	r := decision.NewRedactor()
	trace.SetRedactor(func(s string) string { out, _, _ := r.RedactText(s); return out })
	t.Cleanup(func() { trace.SetRedactor(nil) })
	secret := "AKIA" + "QX7RT2ZK4LMNPW3H"
	input := fmt.Sprintf(`{"command":"export AWS_ACCESS_KEY_ID=%s && deploy-widget"}`, secret)
	if out, _, _ := r.RedactText(input); strings.Contains(out, secret) {
		t.Fatal("fixture secret is not one the redactor recognises")
	}
	f := searchFixture(t, searchAction{ref: searchRefA, invocation: "secret", tool: "Bash", at: testNow.Add(-time.Hour), input: input})
	if res := search(t, f, HistoryQuery{Text: "deploy-widget"}); len(res.Hits) != 1 {
		t.Fatalf("the row's other text was not indexed: %+v", res.Hits)
	}
	for _, text := range []string{secret, secret[4:12], "QX"} {
		if res := search(t, f, HistoryQuery{Text: text}); len(res.Hits) != 0 {
			t.Fatalf("secret text %q found: %+v", text, res.Hits)
		}
	}
}

func TestSearchFiltersCombineAcrossAndWithinFields(t *testing.T) {
	at := testNow.Add(-6 * time.Hour)
	f := searchFixture(t,
		searchAction{ref: searchRefA, invocation: "a-edit-block", tool: "Edit", at: at, input: `{"file_path":"/repo/a.go"}`, verdict: "block", reason: "outside the goal", result: "not_observed"},
		searchAction{ref: searchRefA, invocation: "a-edit-allow", tool: "Edit", at: at.Add(time.Hour), input: `{"file_path":"/repo/b.go"}`, verdict: "allow", result: "succeeded"},
		searchAction{ref: searchRefA, invocation: "a-bash-fail", tool: "Bash", at: at.Add(2 * time.Hour), input: `{"command":"go test ./repo/..."}`, result: "failed"},
		searchAction{ref: searchRefB, invocation: "b-edit-hold", tool: "Edit", at: at.Add(3 * time.Hour), input: `{"file_path":"/repo/c.go"}`, verdict: "ask"},
		searchAction{ref: searchRefB, invocation: "b-prompt", kind: "prompt", at: at.Add(4 * time.Hour)},
	)
	cases := []struct {
		name string
		q    HistoryQuery
		want []string // newest first
	}{
		{"all", HistoryQuery{}, []string{"b-prompt", "b-edit-hold", "a-bash-fail", "a-edit-allow", "a-edit-block"}},
		{"one tool", HistoryQuery{Tools: []string{"Edit"}}, []string{"b-edit-hold", "a-edit-allow", "a-edit-block"}},
		{"tool or tool", HistoryQuery{Tools: []string{"Bash", "Edit"}}, []string{"b-edit-hold", "a-bash-fail", "a-edit-allow", "a-edit-block"}},
		{"tool and verdict", HistoryQuery{Tools: []string{"Edit"}, Verdicts: []string{"block", "hold"}}, []string{"b-edit-hold", "a-edit-block"}},
		{"verdict on another row than the text", HistoryQuery{Text: "/repo/a.go", Verdicts: []string{"block"}}, []string{"a-edit-block"}},
		{"text and wrong verdict", HistoryQuery{Text: "/repo/a.go", Verdicts: []string{"allow"}}, nil},
		{"unknown verdict", HistoryQuery{Verdicts: []string{"unknown"}}, []string{"b-prompt", "a-bash-fail"}},
		{"kind", HistoryQuery{Kinds: []string{"prompt"}}, []string{"b-prompt"}},
		{"result", HistoryQuery{Results: []string{"failed", "succeeded"}}, []string{"a-bash-fail", "a-edit-allow"}},
		{"unreported result", HistoryQuery{Results: []string{"unreported"}}, []string{"b-prompt", "b-edit-hold"}},
		{"not observed", HistoryQuery{Results: []string{"not_observed"}}, []string{"a-edit-block"}},
		{"session", HistoryQuery{SessionRef: searchRefB}, []string{"b-prompt", "b-edit-hold"}},
		{"session and tool", HistoryQuery{SessionRef: searchRefA, Tools: []string{"Edit"}}, []string{"a-edit-allow", "a-edit-block"}},
		{"time range", HistoryQuery{From: at.Add(time.Hour).Format(time.RFC3339), To: at.Add(3 * time.Hour).Format(time.RFC3339)}, []string{"a-bash-fail", "a-edit-allow"}},
		{"text in reason", HistoryQuery{Text: "outside the goal"}, []string{"a-edit-block"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := hitInvocations(t, f, search(t, f, c.q))
			if !slices.Equal(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
	res := search(t, f, HistoryQuery{Text: "/repo/a.go"})
	h := res.Hits[0]
	if !slices.Equal(h.Verdicts, []string{"block"}) || h.Result != "not_observed" || len(h.EvidenceIDs) != 2 || !slices.Equal(h.Kinds, []string{"tool"}) {
		t.Fatalf("an action's rows were not merged: %+v", h)
	}
}

func TestSearchPagingIsStableUnderConcurrentIngest(t *testing.T) {
	base := testNow.Add(-10 * time.Hour)
	var actions []searchAction
	for i := range 30 {
		actions = append(actions, searchAction{ref: searchRefA, invocation: fmt.Sprintf("old-%02d", i), tool: "Bash",
			at: base.Add(time.Duration(i%10) * time.Minute), input: fmt.Sprintf(`{"command":"make target-%02d"}`, i)})
	}
	f := searchFixture(t, actions...)
	q := HistoryQuery{Text: "make", Limit: 7}
	first := search(t, f, q)
	if len(first.Hits) != 7 || first.Page.NextCursor == "" {
		t.Fatalf("first page: %+v", first.Page)
	}
	seen := map[string]bool{}
	for _, h := range first.Hits {
		seen[invocationOf(t, f, h)] = true
	}
	// Ingest runs while the remaining pages are read: newer and older
	// actions, and a whole new file.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 5 {
			writeSearchActions(t, f, "trace-2026-11-11.jsonl",
				searchAction{ref: searchRefA, invocation: fmt.Sprintf("new-%d", i), tool: "Bash", at: base.Add(time.Duration(i) * time.Minute), input: `{"command":"make late"}`})
			writeSearchActions(t, f, fmt.Sprintf("trace-extra-%d.jsonl", i),
				searchAction{ref: searchRefA, invocation: fmt.Sprintf("extra-%d", i), tool: "Bash", at: testNow, input: `{"command":"make later"}`})
			if _, err := f.db.Ingest(f.src, testNow); err != nil {
				t.Error(err)
			}
		}
	}()
	cursor := first.Page.NextCursor
	for cursor != "" {
		page := search(t, f, HistoryQuery{Text: "make", Limit: 7, Cursor: cursor})
		for _, h := range page.Hits {
			id := invocationOf(t, f, h)
			if seen[id] {
				t.Fatalf("%s returned twice", id)
			}
			seen[id] = true
		}
		cursor = page.Page.NextCursor
	}
	wg.Wait()
	if len(seen) != 30 {
		t.Fatalf("pages returned %d actions, want the 30 in the snapshot", len(seen))
	}
	for id := range seen {
		if !strings.HasPrefix(id, "old-") {
			t.Fatalf("a row ingested after the first page appeared: %s", id)
		}
	}
	if fresh := search(t, f, HistoryQuery{Text: "make", Limit: 100}); len(fresh.Hits) != 40 {
		t.Fatalf("a new query sees %d actions, want 40", len(fresh.Hits))
	}
}

func TestSearchCursorExpiresAfterADestructiveChange(t *testing.T) {
	f := searchFixture(t,
		searchAction{ref: searchRefA, invocation: "one", tool: "Bash", at: testNow.Add(-time.Hour)},
		searchAction{ref: searchRefA, invocation: "two", tool: "Bash", at: testNow.Add(-2 * time.Hour)},
	)
	page := search(t, f, HistoryQuery{Limit: 1})
	if page.Page.NextCursor == "" {
		t.Fatal("no cursor")
	}
	rewritten := searchAction{ref: searchRefA, invocation: "three", tool: "Bash", at: testNow}.lines(t) +
		searchAction{ref: searchRefA, invocation: "four", tool: "Bash", at: testNow.Add(-time.Minute)}.lines(t)
	if err := os.WriteFile(filepath.Join(f.src.TraceDir, "trace-2026-11-11.jsonl"), []byte(rewritten), 0o600); err != nil {
		t.Fatal(err)
	}
	f.ingest(t)
	if _, err := f.db.Search(context.Background(), HistoryQuery{Limit: 1, Cursor: page.Page.NextCursor}); TimelineErrorCode(err) != "snapshot_expired" {
		t.Fatalf("cursor after a cleared file: %v", err)
	}
	// A cursor names its query: another query cannot continue it.
	page = search(t, f, HistoryQuery{Limit: 1, Tools: []string{"Bash"}})
	if page.Page.NextCursor == "" {
		t.Fatal("no cursor after the rewrite")
	}
	if _, err := f.db.Search(context.Background(), HistoryQuery{Limit: 1, Cursor: page.Page.NextCursor}); TimelineErrorCode(err) != "invalid_query" {
		t.Fatalf("cursor reused by another query: %v", err)
	}
	next := search(t, f, HistoryQuery{Limit: 1, Tools: []string{"Bash"}, Cursor: page.Page.NextCursor})
	if len(next.Hits) != 1 || next.Page.NextCursor != "" {
		t.Fatalf("second page: %+v", next)
	}
}

func searchIntegrity(t *testing.T, f *fixture) {
	t.Helper()
	mustExec(t, f.db, `INSERT INTO trace_search_fts(trace_search_fts, rank) VALUES('integrity-check', 1)`)
	if n := count(t, f.db, `SELECT COUNT(*) FROM trace_search s WHERE NOT EXISTS (SELECT 1 FROM trace t WHERE t.rowid=s.trace_rowid)`); n != 0 {
		t.Fatalf("%d search rows outlived their trace row", n)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM (SELECT action FROM trace_search GROUP BY action HAVING SUM(session_ref <> '') != 1)`); n != 0 {
		t.Fatalf("%d actions without exactly one anchor", n)
	}
}

func TestSearchRowsFollowTheirTraceRows(t *testing.T) {
	old := testNow.AddDate(0, 0, -9)
	f := newFixture(t)
	writeSearchActions(t, f, "trace-old.jsonl",
		searchAction{ref: searchRefA, invocation: "aged", tool: "Bash", at: old, input: `{"command":"aged-out-text"}`, reason: "aged reason", verdict: "block"})
	writeSearchActions(t, f, "trace-2026-11-11.jsonl",
		searchAction{ref: searchRefA, invocation: "kept", tool: "Bash", at: testNow.Add(-time.Hour), input: `{"command":"kept-text"}`, reason: "kept reason", verdict: "allow"})
	if _, err := f.db.Ingest(f.src, old); err != nil {
		t.Fatal(err)
	}
	if res := search(t, f, HistoryQuery{Text: "aged-out"}); len(res.Hits) != 1 {
		t.Fatalf("before retention: %+v", res.Hits)
	}
	searchIntegrity(t, f)
	f.ingest(t)
	if res := search(t, f, HistoryQuery{Text: "aged"}); len(res.Hits) != 0 {
		t.Fatalf("pruned text still searchable: %+v", res.Hits)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM trace_search WHERE ts_ns < ?`, UTCDay(testNow).AddDate(0, 0, -6).UnixNano()); n != 0 {
		t.Fatalf("%d search rows outside the window", n)
	}
	searchIntegrity(t, f)
	// A rewritten file replaces its rows' text.
	if err := os.WriteFile(filepath.Join(f.src.TraceDir, "trace-2026-11-11.jsonl"),
		[]byte(searchAction{ref: searchRefA, invocation: "kept", tool: "Bash", at: testNow.Add(-time.Hour), input: `{"command":"replacement-text"}`}.lines(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	f.ingest(t)
	if res := search(t, f, HistoryQuery{Text: "kept-text"}); len(res.Hits) != 0 {
		t.Fatalf("cleared text still searchable: %+v", res.Hits)
	}
	if res := search(t, f, HistoryQuery{Text: "replacement"}); len(res.Hits) != 1 || len(res.Hits[0].EvidenceIDs) != 1 {
		t.Fatalf("replacement: %+v", res.Hits)
	}
	searchIntegrity(t, f)
}

func TestSearchAnchorMovesWhenAnActionLosesItsFirstRow(t *testing.T) {
	// One invocation's rows straddle the retention boundary: the action keeps
	// its later row and stays searchable by it alone.
	start := UTCDay(testNow).AddDate(0, 0, -6)
	f := newFixture(t)
	early := searchAction{ref: searchRefA, invocation: "straddle", tool: "Bash", at: start.Add(-time.Minute), input: `{"command":"early-half"}`}
	late := searchAction{ref: searchRefA, invocation: "straddle", tool: "Bash", at: start.Add(time.Minute), input: `{"command":"late-half"}`}
	writeSearchActions(t, f, "trace-x.jsonl", early, late)
	if _, err := f.db.Ingest(f.src, start.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if res := search(t, f, HistoryQuery{}); len(res.Hits) != 1 || len(res.Hits[0].EvidenceIDs) != 2 {
		t.Fatalf("before: %+v", res.Hits)
	}
	f.ingest(t)
	res := search(t, f, HistoryQuery{Text: "half"})
	if len(res.Hits) != 1 || len(res.Hits[0].EvidenceIDs) != 1 || !strings.Contains(res.Hits[0].Quote, "late-half") || !res.Hits[0].RecordedAt.Equal(late.at) {
		t.Fatalf("after: %+v", res.Hits)
	}
	searchIntegrity(t, f)
}

func TestSearchUpgradeKeepsTraceAndIndexesIt(t *testing.T) {
	f := searchFixture(t, searchAction{ref: searchRefA, invocation: "kept", tool: "Bash", at: testNow.Add(-time.Hour),
		input: `{"command":"needle-first ` + strings.Repeat("long ", 1200) + `"}`})
	rows := count(t, f.db, `SELECT COUNT(*) FROM trace`)
	if count(t, f.db, `SELECT COUNT(*) FROM trace_bodies`) == 0 {
		t.Fatal("fixture should store a body apart from its row")
	}
	// The store as the previous version left it: trace rows, no search index.
	for _, q := range []string{`DROP TRIGGER trace_search_unlink`, `DROP TABLE trace_search_fts`, `DROP TABLE trace_search`, `UPDATE meta SET value='11' WHERE key='schema_version'`} {
		mustExec(t, f.db, q)
	}
	f.db.Close()
	db, err := Open(f.home)
	if err != nil {
		t.Fatal(err)
	}
	f.db = db
	t.Cleanup(func() { db.Close() })
	if got := count(t, f.db, `SELECT COUNT(*) FROM trace`); got != rows {
		t.Fatalf("upgrade dropped trace rows: %d of %d", got, rows)
	}
	matches, _ := filepath.Glob(Path(f.home) + ".bak-*")
	if len(matches) == 0 {
		t.Fatal("no backup before the upgrade")
	}
	if res := search(t, f, HistoryQuery{Text: "needle-first"}); len(res.Hits) != 1 {
		t.Fatalf("upgraded store: %+v", res.Hits)
	}
	searchIntegrity(t, f)
}

func TestHistoryQueryRejectsInvalidDocuments(t *testing.T) {
	for _, raw := range []string{
		``, `[]`, `null`, ` null`, `{} {}`, `{"query":"x"}`, `{"text":1}`, `{"text":"` + strings.Repeat("x", 257) + `"}`,
		`{"tools":["bad tool"]}`, `{"kinds":["file"]}`, `{"verdicts":["deny"]}`, `{"results":["done"]}`,
		`{"session_ref":"sref1_x"}`, `{"from":"yesterday"}`, `{"from":"2026-11-11T00:00:00Z","to":"2026-11-10T00:00:00Z"}`,
		`{"limit":0}`, `{"limit":101}`, `{"cursor":"%%%"}`, "{\"text\":\"\xff\"}", `{"tools":[` + strings.Repeat(`"Bash",`, 32) + `"Bash"]}`,
	} {
		if _, err := DecodeHistoryQuery([]byte(raw)); TimelineErrorCode(err) != "invalid_query" {
			t.Errorf("%q: %v", raw, err)
		}
	}
	q, err := DecodeHistoryQuery([]byte(`{"text":"  a\tb  ","tools":["Edit","Bash","Edit"],"verdicts":["hold","block"],"from":"2026-11-11T07:00:00+07:00","limit":5}`))
	if err != nil {
		t.Fatal(err)
	}
	if q.Text != "a b" || !slices.Equal(q.Tools, []string{"Bash", "Edit"}) || !slices.Equal(q.Verdicts, []string{"block", "hold"}) || q.From != "2026-11-11T00:00:00Z" || q.Limit != 5 {
		t.Fatalf("normalized: %+v", q)
	}
	if q, err := DecodeHistoryQuery([]byte(`{}`)); err != nil || q.Limit != DefaultSearchLimit {
		t.Fatalf("empty document: %+v %v", q, err)
	}
}

func TestSearchIndexesOnlyListedActivityRows(t *testing.T) {
	f := newFixture(t)
	hidden := trace.ActivityRecord("model", "model", testNow.Add(-time.Hour))
	hidden.TS, hidden.Provider, hidden.SessionRef, hidden.Lane = testNow.Add(-time.Hour), "claude-code", searchRefA, "otel"
	unscoped := trace.ActivityRecord("tool", "hook", testNow.Add(-time.Hour))
	unscoped.TS, unscoped.Provider = testNow.Add(-time.Hour), "claude-code"
	unscoped.Activity.Tool = "Bash"
	var b strings.Builder
	for _, r := range []trace.Record{hidden, unscoped} {
		line, _ := json.Marshal(r)
		b.Write(line)
		b.WriteByte('\n')
	}
	b.WriteString(traceLine(testNow.Add(-time.Hour), "native", "hook.in") + "\n")
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-11-11.jsonl"), b.String())
	f.ingest(t)
	if n := count(t, f.db, `SELECT COUNT(*) FROM trace_search`); n != 0 {
		t.Fatalf("%d rows indexed that no timeline list shows", n)
	}
}

func TestSearchUpgradeClassifiesCatalystHistory(t *testing.T) {
	f := newFixture(t)
	for _, quiet := range []bool{true, false} {
		r := trace.ActivityRecord("tool", "hook", testNow)
		r.TS, r.Stage, r.Outcome, r.Provider, r.SessionRef, r.HookInvocationID = testNow, trace.StagePerCall, "catalyst", "codex", searchRefA, fmt.Sprint("inv-", quiet)
		r.Detail = map[string]any{"considered": []map[string]any{{"source": "goal", "result": "advisory", "quiet": quiet}}}
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		appendFile(t, filepath.Join(f.src.TraceDir, "trace-catalyst.jsonl"), string(raw)+"\n")
	}
	f.ingest(t)
	check := func() {
		t.Helper()
		if got := search(t, f, HistoryQuery{Verdicts: []string{"warn"}}); len(got.Hits) != 1 {
			t.Fatalf("warn hits: %+v", got.Hits)
		}
	}
	check()
	mustExec(t, f.db, `UPDATE trace_search SET verdict=''`)
	mustExec(t, f.db, `UPDATE meta SET value='16' WHERE key='schema_version'`)
	f.db.Close()
	db, err := Open(f.home)
	if err != nil {
		t.Fatal(err)
	}
	f.db = db
	t.Cleanup(func() { db.Close() })
	check()
	searchIntegrity(t, f)
}

func TestSearchUpgradeKeepsQuietSecurityFindingsOutOfWarnings(t *testing.T) {
	f := newFixture(t)
	for _, quiet := range []bool{true, false} {
		r := trace.ActivityRecord("tool", "hook", testNow)
		r.TS, r.Stage, r.Outcome, r.Provider, r.SessionRef, r.HookInvocationID = testNow, trace.StagePerCall, "catalyst", "codex", searchRefA, fmt.Sprint("security-", quiet)
		r.Detail = map[string]any{"considered": []map[string]any{{"source": "security", "method": "jev", "result": "advisory", "kind": "finding", "quiet": quiet}}}
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		appendFile(t, filepath.Join(f.src.TraceDir, "trace-catalyst.jsonl"), string(raw)+"\n")
	}
	f.ingest(t)
	check := func() {
		t.Helper()
		got := hitInvocations(t, f, search(t, f, HistoryQuery{Verdicts: []string{"warn"}}))
		if !slices.Equal(got, []string{"security-false"}) {
			t.Fatalf("warn search returned %v", got)
		}
	}
	check()
	oldIdentity := timelineMeta(t, f.db, "timeline_cache_id")
	mustExec(t, f.db, `UPDATE trace_search SET verdict='warn'`)
	mustExec(t, f.db, `UPDATE meta SET value='17' WHERE key='schema_version'`)
	f.db.Close()
	db, err := Open(f.home)
	if err != nil {
		t.Fatal(err)
	}
	f.db = db
	t.Cleanup(func() { db.Close() })
	check()
	if timelineMeta(t, f.db, "timeline_cache_id") == oldIdentity {
		t.Fatal("stale timeline snapshot survived the search upgrade")
	}
	searchIntegrity(t, f)
}

func TestClaudeFailureHistoryUpgrade(t *testing.T) {
	f := newFixture(t)
	for i, step := range []struct{ call, hook, result, output string }{
		{"retry", "PostToolUseFailure", "failed", "Exit code 1"},
		{"retry", "PostToolUse", "succeeded", "Error: Exit code 1"},
		{"independent", "PostToolUse", "succeeded", "Error: Exit code 1"},
	} {
		r := trace.ActivityRecord("tool", "hook", testNow)
		r.TS = testNow.Add(time.Duration(i) * time.Second)
		r.Provider, r.SessionRef, r.Stage, r.EventType = "claude-code", searchRefA, "activity.local", "ToolResult"
		r.Correlation = &trace.Correlation{ToolCallID: step.call, ThreadID: "thread"}
		r.HookInvocationID = fmt.Sprintf("inv-%d", i)
		r.Activity.Tool, r.Activity.Execution = "Bash", step.result
		r.Activity.Labels = map[string]string{trace.LabelHook: step.hook}
		field := trace.CaptureField(step.output, true, true)
		r.Activity.Content = map[string]trace.ContentAvailability{"output": field.Availability()}
		r.Detail = map[string]any{"content": map[string]trace.ContentField{"output": field}}
		line, _ := json.Marshal(r)
		appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-06-01.jsonl"), string(line)+"\n")
	}
	f.ingest(t)
	old, err := f.db.ReadSnapshot(context.Background(), searchRefA, "")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate the previous release's persisted classification and list cache.
	mustExec(t, f.db, `UPDATE trace_search SET result=CASE WHEN ts_ns=(SELECT MIN(ts_ns) FROM trace_search) THEN 'failed' ELSE 'succeeded' END`)
	mustExec(t, f.db, `INSERT INTO doc_cache(kind,key,version,built_at,checked_at,inputs,json) VALUES('timeline_list','old',2,0,0,'','{}')`)
	mustExec(t, f.db, `UPDATE meta SET value='18' WHERE key='schema_version'`)
	// Every v18 search row and its FTS entry already exist. An index rebuild
	// would take a foreground upgrade lock across the entire retained history.
	mustExec(t, f.db, `CREATE TRIGGER keep_v18_search BEFORE DELETE ON trace_search BEGIN SELECT RAISE(ABORT,'unnecessary full search rebuild'); END`)
	f.db.Close()
	f.db, err = Open(f.home)
	if err != nil {
		t.Fatal(err)
	}
	defer f.db.Close()
	success := hitInvocations(t, f, search(t, f, HistoryQuery{Results: []string{"succeeded"}}))
	if !slices.Equal(success, []string{"inv-2"}) {
		t.Fatalf("succeeded search: %v", success)
	}
	failed := hitInvocations(t, f, search(t, f, HistoryQuery{Results: []string{"failed"}}))
	if !slices.Contains(failed, "inv-0") || !slices.Contains(failed, "inv-1") {
		t.Fatalf("failed search: %v", failed)
	}
	if _, err = f.db.ReadSnapshot(context.Background(), searchRefA, old.Encoded); err == nil {
		t.Fatal("obsolete snapshot reopened")
	}
	var docs int
	if err = f.db.sql.QueryRow(`SELECT COUNT(*) FROM doc_cache WHERE kind='timeline_list'`).Scan(&docs); err != nil || docs != 0 {
		t.Fatalf("stale documents: %d, error %v", docs, err)
	}
	searchIntegrity(t, f)
}
