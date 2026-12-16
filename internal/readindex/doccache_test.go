package readindex

import (
	"bytes"
	"database/sql"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// docSource is a test builder: one document per key, rebuilt from inputs.
type docSource struct {
	kind   string
	docs   map[string]string // key -> inputs
	body   func(key string) []byte
	fail   map[string]bool
	cur    map[string]bool
	builds []string
}

func (s *docSource) builder() DocBuilder {
	return DocBuilder{Kind: s.kind, Plan: func(map[string]StoredDoc) ([]DocPlan, error) {
		var out []DocPlan
		for _, key := range slices.Sorted(maps.Keys(s.docs)) {
			out = append(out, DocPlan{Key: key, Version: 1, Inputs: s.docs[key], Verify: func() bool { return s.cur[key] }, Build: func() ([]byte, error) {
				s.builds = append(s.builds, key)
				if s.fail[key] {
					return nil, errors.New("build failed")
				}
				return s.body(key), nil
			}})
		}
		return out, nil
	}}
}

func heartbeat(t *testing.T, db *DB, at time.Time) {
	t.Helper()
	mustExec(t, db, `INSERT OR REPLACE INTO meta(key,value) VALUES('ingest_heartbeat_at',?)`, strconv.FormatInt(at.UnixNano(), 10))
}

// readOnly opens the store as the desktop does: read-only, query_only.
func readOnly(t *testing.T, home string) *sql.DB {
	t.Helper()
	s, err := sql.Open("sqlite", devconfig.SQLiteFileURI(Path(home))+"?mode=ro&_pragma=query_only(ON)&_pragma=busy_timeout(50)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// viewDoc reads one document through v1_doc and decodes it as the ADR says:
// codec byte 1, then one zstd frame.
func viewDoc(t *testing.T, s *sql.DB, kind, key string) ([]byte, bool) {
	t.Helper()
	var blob []byte
	err := s.QueryRow(`SELECT json FROM v1_doc WHERE kind=? AND key=?`, kind, key).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(blob) == 0 || blob[0] != 1 {
		t.Fatalf("codec byte = %v", blob[:min(1, len(blob))])
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	out, err := dec.DecodeAll(blob[1:], nil)
	if err != nil {
		t.Fatal(err)
	}
	return out, true
}

func TestDocCacheStoresTheBuiltBytesAndSkipsUnchangedInputs(t *testing.T) {
	f := newFixture(t)
	heartbeat(t, f.db, testNow)
	body := func(key string) []byte {
		return []byte(`{"key":"` + key + `","pad":"` + strings.Repeat("x", 4000) + "\"}\n")
	}
	src := &docSource{kind: "k", docs: map[string]string{"a": `{"n":1}`, "b": `{"n":1}`}, body: body}
	st, err := f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow)
	if err != nil || st.Built != 2 {
		t.Fatalf("first pass: %+v %v", st, err)
	}
	ro := readOnly(t, f.home)
	for _, key := range []string{"a", "b"} {
		got, ok := viewDoc(t, ro, "k", key)
		if !ok || !bytes.Equal(got, body(key)) {
			t.Fatalf("%s: %q", key, got)
		}
	}
	var stored int
	if err := ro.QueryRow(`SELECT length(json) FROM v1_doc WHERE kind='k' AND key='a'`).Scan(&stored); err != nil || stored >= len(body("a")) {
		t.Fatalf("stored %d bytes for a %d-byte document: %v", stored, len(body("a")), err)
	}

	src.builds = nil
	st, err = f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow.Add(time.Second))
	if err != nil || st.Built != 0 || st.Kept != 2 || len(src.builds) != 0 {
		t.Fatalf("unchanged inputs rebuilt: %+v %v %v", st, src.builds, err)
	}

	src.docs["b"] = `{"n":2}`
	st, err = f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow.Add(2*time.Second))
	if err != nil || st.Built != 1 || !slices.Equal(src.builds, []string{"b"}) {
		t.Fatalf("changed inputs: %+v %v %v", st, src.builds, err)
	}
	var inputs string
	var built int64
	if err := ro.QueryRow(`SELECT inputs, built_at FROM v1_doc WHERE kind='k' AND key='b'`).Scan(&inputs, &built); err != nil || inputs != `{"n":2}` || built != testNow.Add(2*time.Second).UnixNano() {
		t.Fatalf("row b: %q %d %v", inputs, built, err)
	}
}

func TestDocCacheVerifiedDocumentKeepsItsBytes(t *testing.T) {
	f := newFixture(t)
	heartbeat(t, f.db, testNow)
	src := &docSource{kind: "k", docs: map[string]string{"a": `{"w":1}`}, body: func(string) []byte { return []byte("{}\n") }}
	if _, err := f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow); err != nil {
		t.Fatal(err)
	}
	heartbeat(t, f.db, testNow.Add(time.Second))
	src.builds, src.docs["a"], src.cur = nil, `{"w":2}`, map[string]bool{"a": true}
	st, err := f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow.Add(time.Second))
	if err != nil || st.Updated != 1 || len(src.builds) != 0 {
		t.Fatalf("%+v %v %v", st, src.builds, err)
	}
	_, doc, ok, err := f.db.Doc("k", "a")
	if err != nil || !ok || doc.Inputs != `{"w":2}` || !doc.BuiltAt.Equal(testNow) || !doc.CheckedAt.Equal(testNow.Add(time.Second)) {
		t.Fatalf("%+v %v %v", doc, ok, err)
	}
	// A document that fails verification is rebuilt.
	src.docs["a"], src.cur = `{"w":3}`, nil
	if st, err := f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow.Add(2*time.Second)); err != nil || st.Built != 1 {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestDocCacheBudgetDefersTheRestUnserved(t *testing.T) {
	f := newFixture(t)
	heartbeat(t, f.db, testNow)
	src := &docSource{kind: "k", docs: map[string]string{"a": `{"n":1}`, "b": `{"n":1}`}, body: func(string) []byte { return []byte("{}\n") }}
	if _, err := f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow); err != nil {
		t.Fatal(err)
	}
	heartbeat(t, f.db, testNow.Add(time.Second))
	src.docs["a"], src.docs["b"] = `{"n":2}`, `{"n":2}`
	src.body = func(string) []byte { time.Sleep(20 * time.Millisecond); return []byte("{}\n") }
	b := src.builder()
	b.Budget = time.Millisecond
	st, err := f.db.RefreshDocs([]DocBuilder{b}, testNow.Add(time.Second))
	if err != nil || st.Built != 1 || st.Deferred != 1 {
		t.Fatalf("%+v %v", st, err)
	}
	ro := readOnly(t, f.home)
	if _, ok := viewDoc(t, ro, "k", "a"); !ok {
		t.Fatal("the rebuilt document is not served")
	}
	if _, ok := viewDoc(t, ro, "k", "b"); ok {
		t.Fatal("a deferred document with old inputs is served")
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM doc_cache WHERE key='b'`); n != 1 {
		t.Fatal("a deferred document was dropped")
	}
	st, err = f.db.RefreshDocs([]DocBuilder{b}, testNow.Add(time.Second))
	if err != nil || st.Built != 1 || st.Kept != 1 {
		t.Fatalf("the next pass: %+v %v", st, err)
	}
}

func TestDocCacheDropsFailedAndUnplannedDocuments(t *testing.T) {
	f := newFixture(t)
	heartbeat(t, f.db, testNow)
	src := &docSource{kind: "k", docs: map[string]string{"a": `{}`, "b": `{}`}, body: func(string) []byte { return []byte("{}\n") }}
	if _, err := f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow); err != nil {
		t.Fatal(err)
	}
	delete(src.docs, "a")
	src.docs["b"], src.fail = `{"changed":true}`, map[string]bool{"b": true}
	st, err := f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow.Add(time.Second))
	if err == nil || st.Deleted != 2 {
		t.Fatalf("%+v %v", st, err)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM doc_cache`); n != 0 {
		t.Fatalf("%d documents left; a failed or unplanned document must not be served", n)
	}

	broken := DocBuilder{Kind: "k", Plan: func(map[string]StoredDoc) ([]DocPlan, error) { return nil, errors.New("plan failed") }}
	src.fail = nil
	if _, err := f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.RefreshDocs([]DocBuilder{broken}, testNow.Add(3*time.Second)); err == nil {
		t.Fatal("a failed plan was not reported")
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM doc_cache WHERE kind='k'`); n != 0 {
		t.Fatalf("a kind whose plan failed kept %d documents", n)
	}
}

func TestDocCacheServesOnlyDocumentsCurrentAtTheHeartbeat(t *testing.T) {
	f := newFixture(t)
	src := &docSource{kind: "k", docs: map[string]string{"a": `{}`}, body: func(string) []byte { return []byte("{}\n") }}
	// No ingest has written a heartbeat: nothing can be vouched for.
	if st, err := f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow); err != nil || st.Built != 0 {
		t.Fatalf("%+v %v", st, err)
	}
	heartbeat(t, f.db, testNow)
	if _, err := f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	ro := readOnly(t, f.home)
	if _, ok := viewDoc(t, ro, "k", "a"); !ok {
		t.Fatal("a document current at the heartbeat is not served")
	}
	var beat int64
	if err := ro.QueryRow(`SELECT heartbeat_at FROM v1_state`).Scan(&beat); err != nil || beat != testNow.UnixNano() {
		t.Fatalf("heartbeat_at %d %v", beat, err)
	}
	// An ingest after the pass hides every document until the next pass.
	heartbeat(t, f.db, testNow.Add(2*time.Second))
	if _, ok := viewDoc(t, ro, "k", "a"); ok {
		t.Fatal("a document older than the heartbeat is served")
	}
	if st, err := f.db.RefreshDocs([]DocBuilder{src.builder()}, testNow.Add(2*time.Second)); err != nil || st.Kept != 1 || st.Built != 0 {
		t.Fatalf("%+v %v", st, err)
	}
	if _, ok := viewDoc(t, ro, "k", "a"); !ok {
		t.Fatal("a document found current again is not served")
	}
	// No heartbeat at all: nothing is served.
	mustExec(t, f.db, `DELETE FROM meta WHERE key='ingest_heartbeat_at'`)
	if _, ok := viewDoc(t, ro, "k", "a"); ok {
		t.Fatal("served without a heartbeat")
	}
}

func TestReadContractViewsAndVersion(t *testing.T) {
	f := newFixture(t)
	ro := readOnly(t, f.home)
	var contract string
	if err := ro.QueryRow(`SELECT value FROM meta WHERE key='read_contract'`).Scan(&contract); err != nil || contract != "1" {
		t.Fatalf("read_contract = %q %v", contract, err)
	}
	for view, want := range map[string][]string{
		"v1_doc":         {"kind", "key", "version", "built_at", "inputs", "json"},
		"v1_state":       {"read_contract", "heartbeat_at", "cache_id", "epoch", "watermark"},
		"v1_search_text": {"row", "text"},
		"v1_search":      {"row", "action", "session_ref", "ts_ns", "kind", "tool", "verdict", "result", "search_text", "file_key", "offset", "line_sha256", "provider"},
	} {
		var kind string
		if err := ro.QueryRow(`SELECT type FROM sqlite_master WHERE name=?`, view).Scan(&kind); err != nil || kind != "view" {
			t.Fatalf("%s: %q %v", view, kind, err)
		}
		rows, err := ro.Query(`SELECT name FROM pragma_table_info(?)`, view)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			got = append(got, name)
		}
		rows.Close()
		if !slices.Equal(got, want) {
			t.Fatalf("%s columns = %v, want %v", view, got, want)
		}
	}
	if _, err := ro.Exec(`INSERT INTO meta(key,value) VALUES('x','y')`); err == nil {
		t.Fatal("a read-only connection wrote the store")
	}
}

// The history mark never repeats: a findings file replaced by one with the
// same number of lines (same row count, rowids reused) still moves it, and a
// pass that changes nothing leaves it as it was.
func TestHistoryMarkMovesWhenAFindingsFileIsReplacedBySameCount(t *testing.T) {
	f := newFixture(t)
	at := testNow.Add(-time.Hour)
	appendN(t, f.storeDir, "s1", 0, 3, at)
	f.ingest(t)
	mark := func() string {
		t.Helper()
		m, err := f.db.HistoryMark()
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	before := mark()
	removeFile(t, filepath.Join(f.src.FindingsDir, "s1.jsonl"))
	appendN(t, f.storeDir, "s1", 100, 3, at)
	f.ingest(t)
	if n := count(t, f.db, `SELECT COUNT(*) FROM findings`); n != 3 {
		t.Fatalf("findings rows = %d, want the 3 of the new file", n)
	}
	after := mark()
	if after == before {
		t.Fatalf("history mark %q did not move when the findings were replaced", after)
	}
	f.ingest(t)
	if again := mark(); again != after {
		t.Fatalf("history mark moved from %q to %q on a pass that changed nothing", after, again)
	}
}

func TestUpgradeFromTwelveBacksUpAndKeepsEveryRow(t *testing.T) {
	f := searchFixture(t, searchAction{ref: searchRefA, invocation: "kept", tool: "Bash", at: testNow.Add(-time.Hour), input: `{"command":"kept-row"}`, verdict: "block", reason: "kept reason"})
	tables := []string{"trace", "trace_search", "trace_bodies", "bodies", "findings", "enforcements", "sessions", "cursors", "alignment", "rollup_rules", "meta"}
	before := map[string]int{}
	for _, table := range tables {
		before[table] = count(t, f.db, `SELECT COUNT(*) FROM `+table)
	}
	if before["trace"] == 0 || before["trace_search"] == 0 {
		t.Fatalf("fixture holds no rows: %v", before)
	}
	// The store as version 12 left it: no document cache, no read contract.
	for _, q := range []string{`DROP VIEW v1_doc`, `DROP VIEW v1_search`, `DROP VIEW v1_state`, `DROP VIEW v1_search_text`, `DROP TABLE doc_cache`, `DELETE FROM meta WHERE key='read_contract'`, `UPDATE meta SET value='12' WHERE key='schema_version'`} {
		mustExec(t, f.db, q)
	}
	before["meta"]--
	f.db.Close()
	db, err := Open(f.home)
	if err != nil {
		t.Fatal(err)
	}
	f.db = db
	t.Cleanup(func() { db.Close() })
	backups, _ := filepath.Glob(Path(f.home) + ".bak-*")
	if len(backups) != 1 {
		t.Fatalf("backups = %v", backups)
	}
	bak, err := sql.Open("sqlite", "file:"+backups[0]+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer bak.Close()
	var v string
	if err := bak.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v); err != nil || v != "12" {
		t.Fatalf("backup version %q %v", v, err)
	}
	for _, table := range tables {
		want := before[table]
		if table == "meta" {
			want += 2 // read_contract, and the hook index backfill marker
		}
		if got := count(t, f.db, `SELECT COUNT(*) FROM `+table); got != want {
			t.Errorf("%s: %d rows after the upgrade, %d before", table, got, want)
		}
	}
	if v := timelineMeta(t, f.db, "schema_version"); v != strconv.Itoa(schemaVersion) {
		t.Fatalf("schema_version = %q", v)
	}
	if v := timelineMeta(t, f.db, "read_contract"); v != "1" {
		t.Fatalf("read_contract = %q", v)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM v1_search`); n != before["trace_search"] {
		t.Fatalf("v1_search rows = %d", n)
	}
}
