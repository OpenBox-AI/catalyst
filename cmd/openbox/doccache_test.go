package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// docCacheWorld is a home with two sessions, timeline evidence for one of
// them, and FinOps usage the desktop's FinOps screen has already read in
// zone.
type docCacheWorld struct {
	home, traceDir, zone string
	now                  time.Time
	refs                 []string // newest first, as `session list` prints them
}

func newDocCacheWorld(t *testing.T, now time.Time) *docCacheWorld {
	t.Helper()
	// These fixtures assert document contents and invalidation, not how many
	// documents a timed pass can finish. Budget yielding is tested in readindex.
	previousBudget := timelineDocBudget
	timelineDocBudget = 0
	t.Cleanup(func() { timelineDocBudget = previousBudget })
	isolateHome(t)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	w := &docCacheWorld{home: home, traceDir: filepath.Join(home, "trace"), zone: "UTC", now: now.UTC()}
	t.Setenv("OPENBOX_TRACE_DIR", w.traceDir)
	if err := os.MkdirAll(w.traceDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: w.traceDir}))
	prevNow := sessionNow
	sessionNow = func() time.Time { return w.now }
	t.Cleanup(func() { sessionNow = prevNow })

	// The committed store includes checkout paths. Keep host paths out of it.
	for _, sid := range []string{"doc-older", "doc-newer"} {
		seedDemoGoal(t, constraints.Scope{
			Provider: "claude-code", AgentID: "unregistered", SessionID: sid,
			Checkout: filepath.Join(filepath.VolumeName(home)+string(filepath.Separator), "example", sid),
		})
	}
	_, out := docCacheCLI(t, "", "session", "list", "--json")
	var list struct {
		Sessions []struct {
			SessionRef string `json:"session_ref"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &list); err != nil || len(list.Sessions) != 2 {
		t.Fatalf("session list: %s %v", out, err)
	}
	for _, s := range list.Sessions {
		w.refs = append(w.refs, s.SessionRef)
	}
	w.activity(t, w.refs[0], "call-1", w.now.Add(-time.Minute))

	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Ensure(); err != nil {
		t.Fatal(err)
	}
	w.usage(t, store, "unit-1")
	// The desktop's FinOps screen asked once: the projection is in its zone.
	if code, out := docCacheCLI(t, w.finopsQuery(), "finops", "summary", "--json", "--query-stdin"); code != exitOK {
		t.Fatalf("finops summary: %s", out)
	}
	return w
}

// activity appends one tool call for ref to today's trace.
func (w *docCacheWorld) activity(t *testing.T, ref, call string, at time.Time) {
	t.Helper()
	r := trace.ActivityRecord("tool", "hook", at)
	r.TS = r.OccurredAt
	r.Provider, r.SessionRef, r.SessionID = "claude-code", ref, "native-"+ref[6:14]
	r.HookInvocationID = call
	r.Correlation = &trace.Correlation{ToolCallID: call}
	r.Activity.Tool, r.Activity.Execution = "Bash", "succeeded"
	field := trace.CaptureField(`{"command":"go test ./..."}`, true, true)
	r.Activity.Content = map[string]trace.ContentAvailability{"input": field.Availability()}
	r.Detail = map[string]any{"content": map[string]trace.ContentField{"input": field}}
	line, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(w.traceDir, at.Format(time.DateOnly)+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
}

func (w *docCacheWorld) usage(t *testing.T, store *finops.Store, id string) {
	t.Helper()
	status, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Record(finops.Observation{ID: id, Epoch: status.Epoch, Provider: "claude-code", Project: "doc-project", SessionID: "doc-session",
		SourceID: "native", CanonicalID: id, Lane: "hook", Granularity: "call", Model: "unpriced-test-model", Purpose: "coding",
		SourceTime: w.now, ObservedAt: w.now, Raw: finops.Tokens{Input: finops.Ptr(8), Output: finops.Ptr(2), CacheRead: finops.Ptr(0), CacheWrite: finops.Ptr(0)},
		CacheSemantics: "separate", Evidence: "fixture metadata"}); err != nil {
		t.Fatal(err)
	}
}

// finopsQuery is the summary query the desktop's FinOps screen opens with:
// today in its zone, grouped by work type, nothing filtered.
func (w *docCacheWorld) finopsQuery() string {
	loc, _ := time.LoadLocation(w.zone)
	y, m, d := w.now.In(loc).Date()
	iso := func(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
	return fmt.Sprintf(`{"start":%q,"end":%q,"timezone":%q,"provider":"","work_type":"","project":"","model":"","group_by":"work_type","sort":"cost"}`,
		iso(time.Date(y, m, d, 0, 0, 0, 0, loc)), iso(time.Date(y, m, d+1, 0, 0, 0, 0, loc)), w.zone)
}

// refresh is `openbox index refresh` followed by the rebuild it runs.
func (w *docCacheWorld) refresh(t *testing.T) readindex.DocStats {
	t.Helper()
	src := indexSources(w.home)
	src.Heartbeat = true
	db, _, _, err := readindex.OpenForRead(w.home, src, w.now, readindex.ForceIngest)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := rebuildDocCache(db, w.home, w.now)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func docCacheCLI(t *testing.T, stdin string, args ...string) (int, []byte) {
	t.Helper()
	a, out, errb := testApp(nil)
	a.getenv = os.Getenv
	a.stdin = strings.NewReader(stdin)
	code := a.run(args)
	if errb.Len() > 0 && code != exitOK {
		t.Logf("%v: %s", args, errb)
	}
	return code, out.Bytes()
}

// cliArgs is the argv the desktop's CLI read runs for a cached document's
// key, and its stdin.
func cliArgs(key string) ([]string, string) {
	parts := strings.Split(key, "\x00")
	stdin := ""
	if i := slices.Index(parts, "--query-stdin"); i >= 0 && i+1 < len(parts) {
		stdin, parts = parts[i+1], parts[:i+1]
	}
	verb, rest := parts[:1], parts[1:]
	if parts[0] == "session" || parts[0] == "finops" {
		verb, rest = parts[:2], parts[2:]
	}
	args := append(slices.Clone(verb), "--json")
	// The desktop passes --no-ingest to every verb that reads the store.
	if parts[0] != "finops" {
		args = append(args, "--no-ingest")
	}
	return append(args, rest...), stdin
}

// viewDocs reads every document through v1_doc on a read-only connection
// and decodes it as the ADR tells a direct reader to.
func viewDocs(t *testing.T, path string) map[[2]string][]byte {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := sql.Open("sqlite", devconfig.SQLiteFileURI(abs)+"?mode=ro&_pragma=query_only(ON)")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var contract string
	if err := s.QueryRow(`SELECT value FROM meta WHERE key='read_contract'`).Scan(&contract); err != nil || contract != "1" {
		t.Fatalf("read_contract %q: %v", contract, err)
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	rows, err := s.Query(`SELECT kind, key, json FROM v1_doc`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[[2]string][]byte{}
	for rows.Next() {
		var kind, key string
		var blob []byte
		if err := rows.Scan(&kind, &key, &blob); err != nil {
			t.Fatal(err)
		}
		if len(blob) == 0 || blob[0] != 1 {
			t.Fatalf("%s %q: codec %v", kind, key, blob[:min(1, len(blob))])
		}
		doc, err := dec.DecodeAll(blob[1:], nil)
		if err != nil {
			t.Fatal(err)
		}
		out[[2]string{kind, key}] = doc
	}
	return out
}

func TestDocCacheDocumentsAreTheCLIOutput(t *testing.T) {
	w := newDocCacheWorld(t, time.Now())
	if st := w.refresh(t); st.Built == 0 {
		t.Fatalf("nothing built: %+v", st)
	}
	docs := viewDocs(t, readindex.Path(w.home))
	timelineKey := "timeline\x00--session-ref\x00" + w.refs[0] + "\x00--from-end"
	finopsKey := "finops\x00summary\x00--query-stdin\x00" + canonicalJSON(t, w.finopsQuery())
	want := map[[2]string]bool{
		{docKindSessionList, "session\x00list"}:                                               true,
		{docKindSessionList, "session\x00list\x00--all"}:                                      true,
		{docKindSessionList, "session\x00list\x00--workspace-view\x00all\x00--all"}:           true,
		{docKindSessionList, "session\x00list\x00--state\x00needs-you"}:                       true,
		{docKindSessionList, "session\x00list\x00--state\x00on-track"}:                        true,
		{docKindSessionList, "session\x00list\x00--state\x00released"}:                        true,
		{docKindTimelineList, timelineKey}:                                                    true,
		{docKindTimelineList, "timeline\x00--session-ref\x00" + w.refs[1] + "\x00--from-end"}: true,
		{docKindFinopsSummary, finopsKey}:                                                     true,
	}
	for k := range docs {
		if !want[k] {
			t.Errorf("unexpected document %s %q", k[0], k[1])
		}
	}
	for k := range want {
		doc, ok := docs[k]
		if !ok {
			t.Errorf("missing document %s %q", k[0], k[1])
			continue
		}
		args, stdin := cliArgs(k[1])
		code, out := docCacheCLI(t, stdin, args...)
		if code != exitOK {
			t.Fatalf("%v: exit %d %s", args, code, out)
		}
		if !bytes.Equal(doc, out) {
			t.Errorf("%v: cached document differs from the CLI's output\ncached: %s\ncli:    %s", args, doc, out)
		}
	}
	var timeline struct {
		Items []any `json:"items"`
	}
	if err := json.Unmarshal(docs[[2]string{docKindTimelineList, timelineKey}], &timeline); err != nil || len(timeline.Items) == 0 {
		t.Fatalf("the timeline document shows no activity: %v", err)
	}
}

func canonicalJSON(t *testing.T, raw string) string {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func storedDoc(t *testing.T, home, kind, key string) readindex.StoredDoc {
	t.Helper()
	db, err := readindex.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, doc, ok, err := db.Doc(kind, key)
	if err != nil || !ok {
		t.Fatalf("%s %q: ok=%v %v", kind, key, ok, err)
	}
	return doc
}

func TestDocCacheRebuildsOnlyWhatChanged(t *testing.T) {
	// Seconds into a minute, so the steps below stay inside it.
	w := newDocCacheWorld(t, time.Now().Truncate(time.Minute).Add(10*time.Second))
	first := w.refresh(t)
	if first.Built != 9 {
		t.Fatalf("first pass: %+v", first)
	}
	if st := w.refresh(t); st.Built != 0 || st.Updated != 0 || st.Deleted != 0 || st.Kept != 9 {
		t.Fatalf("nothing changed, yet: %+v", st)
	}

	// New evidence in the newest session: its timeline moves; the other
	// session's timeline is proven current without a rebuild, and so are the
	// session lists, where only a time moved; FinOps did not change.
	newest := "timeline\x00--session-ref\x00" + w.refs[0] + "\x00--from-end"
	older := "timeline\x00--session-ref\x00" + w.refs[1] + "\x00--from-end"
	before := storedDoc(t, w.home, docKindTimelineList, older)
	w.activity(t, w.refs[0], "call-2", w.now)
	w.now = w.now.Add(time.Second)
	st := w.refresh(t)
	if st.Built != 1 || st.Updated != 7 || st.Kept != 1 {
		t.Fatalf("after new evidence: %+v", st)
	}
	after := storedDoc(t, w.home, docKindTimelineList, older)
	if !after.BuiltAt.Equal(before.BuiltAt) || after.Inputs == before.Inputs {
		t.Fatalf("unchanged timeline: before %+v after %+v", before, after)
	}
	if storedDoc(t, w.home, docKindTimelineList, newest).BuiltAt.Equal(before.BuiltAt) {
		t.Fatal("the session with new evidence kept its old timeline")
	}

	// New usage: only the FinOps summary moves.
	store, err := finops.Open(w.home)
	if err != nil {
		t.Fatal(err)
	}
	w.usage(t, store, "unit-2")
	store.Close()
	w.now = w.now.Add(time.Second)
	if st := w.refresh(t); st.Built != 1 || st.Kept != 8 {
		t.Fatalf("after new usage: %+v", st)
	}

	// A minute later the session lists are rebuilt: their recent-block
	// counts look back from now.
	w.now = w.now.Add(time.Minute)
	if st := w.refresh(t); st.Built != 6 || st.Kept != 3 {
		t.Fatalf("a minute later: %+v", st)
	}
}

// A working agent moves its session's time with every action. The lists are
// written for that at most once in sessionListLag, and at once for anything
// else they say.
func TestSessionListsAreNotRewrittenForEveryAction(t *testing.T) {
	w := newDocCacheWorld(t, time.Now().Truncate(time.Minute).Add(10*time.Second))
	w.refresh(t)
	key := docKey(allActivityArgs...)
	first := storedDoc(t, w.home, docKindSessionList, key)
	writes, last := 0, first.BuiltAt
	for i := range 15 { // thirty seconds of passes
		w.now = w.now.Add(2 * time.Second)
		w.activity(t, w.refs[0], fmt.Sprintf("call-%d", i+2), w.now)
		w.refresh(t)
		doc := storedDoc(t, w.home, docKindSessionList, key)
		if !doc.CheckedAt.Equal(w.now) {
			t.Fatalf("pass %d did not serve the list", i)
		}
		if age := w.now.Sub(doc.BuiltAt); age >= sessionListLag {
			t.Fatalf("pass %d serves a list from %s ago", i, age)
		}
		if !doc.BuiltAt.Equal(last) {
			writes, last = writes+1, doc.BuiltAt
		}
	}
	if writes != 3 {
		t.Errorf("the list was written %d times in 30 seconds", writes)
	}

	stored := map[string]readindex.StoredDoc{key: storedDoc(t, w.home, docKindSessionList, key)}
	db, err := readindex.Open(w.home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	plan := func(change func(*sessionListEntry)) readindex.DocPlan {
		r := &docCacheRun{db: db, home: w.home, now: w.now, a: &app{getenv: os.Getenv, stdout: io.Discard, stderr: io.Discard}}
		entries, err := r.sessionEntries("all")
		if err != nil {
			t.Fatal(err)
		}
		change(&entries[0])
		was := stored[key]
		was.Inputs = strings.Replace(was.Inputs, `"history":"`, `"history":"older`, 1)
		plans, err := r.planSessionLists(map[string]readindex.StoredDoc{key: was})
		if err != nil {
			t.Fatal(err)
		}
		return plans[len(plans)-1]
	}
	if !plan(func(e *sessionListEntry) { e.UpdatedAt = w.now }).Verify() {
		t.Error("a newer time alone wrote the list")
	}
	for name, change := range map[string]func(*sessionListEntry){
		"question": func(e *sessionListEntry) { e.PendingQuestion = !e.PendingQuestion },
		"block":    func(e *sessionListEntry) { e.RecentBlocks++ },
		"goal":     func(e *sessionListEntry) { e.Goal.Text += " and more" },
		"session":  func(e *sessionListEntry) { e.SessionRef += "x" },
	} {
		if plan(change).Verify() {
			t.Errorf("a changed %s waited", name)
		}
	}
}

func TestDocCacheSkipsFinopsTheDesktopHasNotRead(t *testing.T) {
	w := newDocCacheWorld(t, time.Now())
	// A projection last built for the terminal's "Local" zone is one the
	// desktop never asks for; building in it would only rebuild it.
	store, err := finops.Open(w.home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Summary(finops.Query{Timezone: "Local"}); err != nil {
		t.Fatal(err)
	}
	store.Close()
	w.refresh(t)
	for k := range viewDocs(t, readindex.Path(w.home)) {
		if k[0] == docKindFinopsSummary {
			t.Fatalf("built a FinOps document for a zone the desktop does not use: %q", k[1])
		}
	}
}

func TestDocCacheWithoutAHeartbeatBuildsNothing(t *testing.T) {
	w := newDocCacheWorld(t, time.Now())
	db, _, _, err := readindex.OpenForRead(w.home, indexSources(w.home), w.now, readindex.ForceIngest)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := rebuildDocCache(db, w.home, w.now)
	if err != nil || st != (readindex.DocStats{}) {
		t.Fatalf("%+v %v", st, err)
	}
}

// The fixtures under testdata/doccache are what the desktop's direct reader
// is tested against: a store holding every document kind and, per document,
// the bytes the CLI printed for it. OPENBOX_UPDATE_DOCCACHE_FIXTURES=1
// regenerates them; otherwise the committed store must still decode to the
// committed bytes.
func TestDocCacheFixtures(t *testing.T) {
	dir, err := filepath.Abs(filepath.Join("testdata", "doccache"))
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("OPENBOX_UPDATE_DOCCACHE_FIXTURES") == "1" {
		writeDocCacheFixtures(t, dir)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest docCacheManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.ReadContract != "1" || len(manifest.Documents) != 9 {
		t.Fatalf("manifest: %+v", manifest)
	}
	docs := viewDocs(t, filepath.Join(dir, manifest.Store))
	kinds := map[string]bool{}
	for _, d := range manifest.Documents {
		want, err := os.ReadFile(filepath.Join(dir, d.File))
		if err != nil {
			t.Fatal(err)
		}
		if got := docs[[2]string{d.Kind, d.Key}]; !bytes.Equal(got, want) {
			t.Errorf("%s: store holds %q", d.File, got)
		}
		kinds[d.Kind] = true
	}
	if len(kinds) != 3 || len(docs) != len(manifest.Documents) {
		t.Fatalf("kinds %v, %d documents in the store", kinds, len(docs))
	}
}

type docCacheManifest struct {
	ReadContract string `json:"read_contract"`
	Store        string `json:"store"`
	Documents    []struct {
		Kind    string `json:"kind"`
		Key     string `json:"key"`
		Version int    `json:"version"`
		File    string `json:"file"`
		// Args and Stdin are the CLI read the document stands for.
		Args  []string `json:"args"`
		Stdin string   `json:"stdin,omitempty"`
	} `json:"documents"`
}

func writeDocCacheFixtures(t *testing.T, dir string) {
	t.Helper()
	w := newDocCacheWorld(t, time.Now())
	w.refresh(t)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(dir, "openbox.db")
	src, err := sql.Open("sqlite", "file:"+readindex.Path(w.home))
	if err != nil {
		t.Fatal(err)
	}
	// One self-contained file: VACUUM INTO folds in the write-ahead log.
	if _, err := src.Exec(`VACUUM INTO ?`, store); err != nil {
		t.Fatal(err)
	}
	src.Close()
	manifest := docCacheManifest{ReadContract: "1", Store: "openbox.db"}
	type key struct{ kind, key string }
	var keys []key
	for k := range viewDocs(t, store) {
		keys = append(keys, key{k[0], k[1]})
	}
	slices.SortFunc(keys, func(a, b key) int { return strings.Compare(a.kind+"\x01"+a.key, b.kind+"\x01"+b.key) })
	docs := viewDocs(t, store)
	names := map[string]int{}
	for _, k := range keys {
		names[k.kind]++
		file := fmt.Sprintf("%s-%d.json", k.kind, names[k.kind])
		if err := os.WriteFile(filepath.Join(dir, file), docs[[2]string{k.kind, k.key}], 0o644); err != nil {
			t.Fatal(err)
		}
		args, stdin := cliArgs(k.key)
		manifest.Documents = append(manifest.Documents, struct {
			Kind    string   `json:"kind"`
			Key     string   `json:"key"`
			Version int      `json:"version"`
			File    string   `json:"file"`
			Args    []string `json:"args"`
			Stdin   string   `json:"stdin,omitempty"`
		}{k.kind, k.key, docKindVersion(k.kind), file, args, stdin})
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestDocCacheRebuildCost measures a pass on a busier home: thirty
// sessions, the ten listed ones with 500 tool calls each, and 300 measured
// model calls. Run it with OPENBOX_DOCCACHE_BENCH=1 -v.
func TestDocCacheRebuildCost(t *testing.T) {
	if os.Getenv("OPENBOX_DOCCACHE_BENCH") != "1" {
		t.Skip("set OPENBOX_DOCCACHE_BENCH=1 to measure")
	}
	w := newDocCacheWorld(t, time.Now().Truncate(time.Minute).Add(5*time.Second))
	for i := range 28 {
		seedDemoSession(t, fmt.Sprintf("bench-%02d", i))
	}
	_, out := docCacheCLI(t, "", "session", "list", "--json")
	var list struct {
		Sessions []struct {
			SessionRef string `json:"session_ref"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &list); err != nil || len(list.Sessions) != 10 {
		t.Fatalf("session list: %v", err)
	}
	for _, s := range list.Sessions {
		for i := range 500 {
			w.activity(t, s.SessionRef, fmt.Sprintf("bench-call-%d", i), w.now.Add(-time.Duration(500-i)*time.Second))
		}
	}
	store, err := finops.Open(w.home)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		w.usage(t, store, fmt.Sprintf("bench-unit-%d", i))
	}
	src := indexSources(w.home)
	src.Heartbeat = true
	// The rebuild alone, after the ingest it follows.
	timed := func(name string) {
		db, _, _, err := readindex.OpenForRead(w.home, src, w.now, readindex.ForceIngest)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		start := time.Now()
		st, err := rebuildDocCache(db, w.home, w.now)
		t.Logf("%-28s %8s  %+v %v", name, time.Since(start).Round(time.Microsecond), st, err)
	}
	timed("cold (every doc)")
	timed("nothing changed")
	w.activity(t, list.Sessions[0].SessionRef, "bench-new", w.now)
	w.now = w.now.Add(time.Second)
	timed("one new tool call")
	w.usage(t, store, "bench-new-unit")
	w.now = w.now.Add(time.Second)
	timed("one new model call")
	store.Close()
	timed("nothing changed again")
	w.activity(t, "sref1_"+strings.Repeat("0", 64), "bench-elsewhere", w.now)
	w.now = w.now.Add(time.Second)
	timed("a call in an unlisted session")
}

// A timeline document whose build ran out of a read budget stays unbuildable
// while its store only grew: under one CLI, cache and trace epoch a session's
// rows are only added to, and every budget counts what they hold. A trace
// deletion (a new epoch) or another CLI can shrink or change it, and earns a
// new attempt.
func TestTimelineDocumentOverBudgetWaitsForAShrinkingChange(t *testing.T) {
	w := newDocCacheWorld(t, time.Now().Truncate(time.Minute).Add(10*time.Second))
	w.refresh(t)
	db, err := readindex.Open(w.home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := &docCacheRun{a: &app{stdout: io.Discard, stderr: io.Discard, getenv: os.Getenv}, db: db, home: w.home, now: w.now}
	plans, err := r.planTimelines(nil)
	if err != nil || len(plans) == 0 {
		t.Fatalf("plans = %d, %v", len(plans), err)
	}
	now, err := db.TimelineBoundary()
	if err != nil {
		t.Fatal(err)
	}
	inputs := func(cli string, b readindex.Boundary) string { return docInputs(timelineInputs{CLI: cli, Boundary: b}) }
	older := now
	older.Watermark--
	newEpoch := now
	newEpoch.Epoch++
	otherCache := now
	otherCache.CacheID = "00000000-0000-0000-0000-000000000000"
	for _, tc := range []struct {
		name, failed string
		want         bool
	}{
		{"same inputs", inputs(version, now), true},
		{"fewer rows then", inputs(version, older), true},
		{"a trace deletion since", inputs(version, newEpoch), false},
		{"another cache", inputs(version, otherCache), false},
		{"another CLI", inputs(version+"-other", now), false},
		{"unreadable", "{", false},
	} {
		for _, p := range plans {
			if p.Unbuildable == nil {
				t.Fatalf("%s: a timeline plan without Unbuildable", p.Key)
			}
			if got := p.Unbuildable(tc.failed); got != tc.want {
				t.Fatalf("%s: Unbuildable = %v, want %v", tc.name, got, tc.want)
			}
		}
	}
}

// A pass can overlap an ingest after it has planned and built documents. The
// direct reader must fall back until another pass checks the newer evidence.
func TestDocCacheMixedPassOvertakenByIngest(t *testing.T) {
	lag := sessionListLag
	sessionListLag = 0
	t.Cleanup(func() { sessionListLag = lag })
	w := newDocCacheWorld(t, time.Now().UTC().Truncate(time.Second))
	w.refresh(t)
	path := readindex.Path(w.home)
	initial := viewDocs(t, path)
	if len(initial) != 9 {
		t.Fatalf("initial documents = %d", len(initial))
	}
	cli := func(key string, extra ...string) []byte {
		t.Helper()
		args, stdin := cliArgs(key)
		args = append(args, extra...)
		code, out := docCacheCLI(t, stdin, args...)
		if code != exitOK {
			t.Fatalf("%v: exit %d: %s", args, code, out)
		}
		return out
	}
	for id, cached := range initial {
		if !bytes.Equal(cached, cli(id[1])) {
			t.Fatalf("before pass: %q differs from CLI", id)
		}
	}
	db, err := readindex.Open(w.home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := &docCacheRun{db: db, home: w.home, now: w.now, a: &app{getenv: os.Getenv, stdout: io.Discard, stderr: io.Discard}}
	defer r.close()
	lists := readindex.DocBuilder{Kind: docKindSessionList, Plan: func(stored map[string]readindex.StoredDoc) ([]readindex.DocPlan, error) {
		plans, err := r.planSessionLists(stored)
		if err != nil {
			return nil, err
		}
		// Keep list 0, rebuild list 1, fail list 2, exhaust the read
		// budget for list 3 and remove the others.
		for i := 1; i <= 3; i++ {
			plans[i].Inputs, plans[i].Verify = "new", nil
		}
		plans[2].Build = func() ([]byte, error) { return nil, errors.New("fixture build failed") }
		plans[3].Build = func() ([]byte, error) { return nil, &timeline.Error{Code: "query_budget_exceeded"} }
		return plans[:4], nil
	}}
	timelines := readindex.DocBuilder{Kind: docKindTimelineList, Budget: time.Millisecond, Plan: func(stored map[string]readindex.StoredDoc) ([]readindex.DocPlan, error) {
		plans, err := r.planTimelines(stored)
		if err != nil {
			return nil, err
		}
		// Verifying the first timeline spends the budget, so the
		// second timeline with changed inputs waits for a later pass.
		for i := range plans {
			plans[i].Inputs = "new"
		}
		plans[0].Verify = func() bool {
			time.Sleep(2 * time.Millisecond)
			return true
		}
		return plans, nil
	}}
	changedTimeline := docKey("timeline", "--session-ref", w.refs[0], "--from-end")
	oldTimeline := initial[[2]string{docKindTimelineList, changedTimeline}]
	assertFallback := func() {
		t.Helper()
		if docs := viewDocs(t, path); len(docs) != 0 {
			t.Fatalf("overtaken pass exposed %d documents", len(docs))
		}
		for id := range initial {
			out := cli(id[1])
			if id[1] == changedTimeline && bytes.Equal(out, oldTimeline) {
				t.Fatal("CLI fallback still shows the pre-ingest timeline")
			}
		}
	}
	ingest := readindex.DocBuilder{Kind: "fixture", Plan: func(map[string]readindex.StoredDoc) ([]readindex.DocPlan, error) {
		w.activity(t, w.refs[0], "overlap", w.now)
		src := indexSources(w.home)
		src.Heartbeat = true
		if ran, err := db.Ingest(src, w.now.Add(time.Second)); !ran || err != nil {
			t.Fatalf("overlapping ingest: ran=%v err=%v", ran, err)
		}
		assertFallback()
		return nil, nil
	}}
	st, err := db.RefreshDocs([]readindex.DocBuilder{lists, timelines, ingest}, w.now)
	if err == nil || st != (readindex.DocStats{Built: 1, Kept: 1, Updated: 1, Deferred: 1, Deleted: 4}) {
		t.Fatalf("mixed pass: %+v, %v", st, err)
	}
	assertFallback()
	w.now = w.now.Add(time.Second)
	w.refresh(t)
	recovered := viewDocs(t, path)
	if len(recovered) != len(initial) {
		t.Fatalf("recovery returned %d of %d documents", len(recovered), len(initial))
	}
	for id := range initial {
		cached := recovered[id]
		current := cli(id[1])
		if id[0] != docKindTimelineList {
			if !bytes.Equal(cached, current) {
				t.Fatalf("recovered document %q differs from CLI", id)
			}
			continue
		}
		var got, fresh map[string]json.RawMessage
		if err := json.Unmarshal(cached, &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(current, &fresh); err != nil {
			t.Fatal(err)
		}
		var snapshot string
		if err := json.Unmarshal(got["snapshot"], &snapshot); err != nil {
			t.Fatal(err)
		}
		if frozen := cli(id[1], "--snapshot", snapshot); !bytes.Equal(cached, frozen) {
			t.Fatalf("cached timeline %q differs from the CLI at its own snapshot", id)
		}
		if id[1] == changedTimeline {
			var prev, updated struct{ Items []json.RawMessage }
			if json.Unmarshal(oldTimeline, &prev) != nil || json.Unmarshal(cached, &updated) != nil || len(updated.Items) != len(prev.Items)+1 {
				t.Fatal("recovered timeline did not include the new tool call")
			}
		}
		if id[1] != changedTimeline && (!bytes.Equal(cached, initial[id]) || bytes.Equal(got["snapshot"], fresh["snapshot"])) {
			t.Fatal("unaffected timeline must keep its older, still-valid snapshot")
		}
		ref := strings.Split(id[1], "\x00")[2]
		check := cli(docKey("timeline", "--session-ref", ref), "--check-snapshot", snapshot)
		var status struct {
			Valid          bool
			HasNewEvidence bool `json:"has_new_evidence"`
		}
		if err := json.Unmarshal(check, &status); err != nil || !status.Valid || status.HasNewEvidence {
			t.Fatalf("snapshot check for %q: %s, %v", ref, check, err)
		}
		// Both timelines in this fixture fit on one page, so the only
		// permitted difference is the snapshot watermark itself.
		delete(got, "snapshot")
		delete(fresh, "snapshot")
		if !reflect.DeepEqual(got, fresh) {
			t.Fatalf("recovered timeline %q differs beyond its snapshot: cached=%s cli=%s", id, cached, current)
		}
	}
}
