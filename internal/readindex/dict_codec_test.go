package readindex

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// dictSamples is a set of trace lines shaped like real hook records.
func dictSamples(n int) [][]byte {
	day := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	lines := bytes.Split(bytes.TrimSpace(syntheticTraceDay(rand.New(rand.NewSource(3)), day, n, 2)), []byte{'\n'})
	return lines
}

// forgetDict drops a dictionary from the process registry, as a process that
// never read it would be.
func forgetDict(id uint32) {
	dictRegistry.mu.Lock()
	defer dictRegistry.mu.Unlock()
	delete(dictRegistry.m, id)
}

// Decoding a row with a dictionary must cost no more than decoding it plain:
// readers decode every row they return.
func BenchmarkDecodeTraceLine(b *testing.B) {
	d := trainedDict(b)
	lines := dictSamples(400)
	for _, c := range []struct {
		name   string
		encode func([]byte) []byte
	}{
		{"plain", encodeLine},
		{"dictionary", func(l []byte) []byte { return d.encode(codecZstdDict, l) }},
	} {
		blobs := make([][]byte, len(lines))
		for i, l := range lines {
			blobs[i] = c.encode(l)
		}
		b.Run(c.name, func(b *testing.B) {
			for i := 0; b.Loop(); i++ {
				if _, err := decodeStored(context.Background(), nil, blobs[i%len(blobs)]); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func trainedDict(t testing.TB) *codecDict {
	t.Helper()
	data, err := trainDict(dictSamples(600))
	if err != nil {
		t.Fatal(err)
	}
	d, err := registerDict(data)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDictCodecRoundTripsLinesAndSkeletons(t *testing.T) {
	d := trainedDict(t)
	var plain, dict int
	for _, line := range append(dictSamples(200), []byte(`{}`), []byte{}, bytes.Repeat([]byte(`{"k":"v"},`), 10_000)) {
		blob := d.encode(codecZstdDict, line)
		if blob[0] != codecZstdDict {
			t.Fatalf("codec byte = %d", blob[0])
		}
		got, err := decodeStored(context.Background(), nil, blob)
		if err != nil || !bytes.Equal(got, line) {
			t.Fatalf("round trip changed %q: %v", line, err)
		}
		plain += len(encodeLine(line))
		dict += len(blob)
	}
	if dict >= plain*3/4 {
		t.Fatalf("a dictionary stores the lines in %d bytes, plain zstd in %d", dict, plain)
	}

	body := bigString("dict")
	line := []byte(`{"stage":"relay","req":` + body + `,"n":1}`)
	skel, refs, _ := splitBodies(line)
	blob := d.encode(codecZstdDictBodies, packSkeleton(skel, refs))
	if !hasBodies(blob) {
		t.Fatal("a dictionary skeleton must read as a line with bodies")
	}
	got, err := traceSkeleton(context.Background(), nil, blob)
	if err != nil || !bytes.Equal(got, skel) {
		t.Fatalf("skeleton = %q, %v", got, err)
	}
}

// A dictionary's id is derived from its content and checked on every load,
// so two stores in one process can never decode with each other's
// dictionaries, and a damaged one is refused.
func TestDictIDIsDerivedFromItsContent(t *testing.T) {
	data, err := trainDict(dictSamples(600))
	if err != nil {
		t.Fatal(err)
	}
	id, err := dictID(data)
	if err != nil {
		t.Fatal(err)
	}
	if id < 1<<15 || id >= 1<<31 {
		t.Fatalf("id %d is in a range zstd reserves", id)
	}
	content := bytes.Clone(data)
	content[len(content)-1] ^= 0xff
	if _, err := registerDict(content); err == nil {
		t.Fatal("a dictionary whose content changed must be refused")
	}
	header := bytes.Clone(data)
	binary.LittleEndian.PutUint32(header[4:], id+1)
	if _, err := registerDict(header); err == nil {
		t.Fatal("a dictionary whose id changed must be refused")
	}
	if _, err := registerDict([]byte("not a dictionary")); err == nil {
		t.Fatal("garbage must be refused")
	}
}

// A frame naming a dictionary this process has not read loads it from the
// store it was read from; without one it is a corrupt row, never a panic.
func TestDictFrameLoadsItsDictionaryFromTheStore(t *testing.T) {
	f := newFixture(t)
	d := trainedDict(t)
	line := dictSamples(5)[1]
	blob := d.encode(codecZstdDict, line)
	forgetDict(d.id)
	if _, err := decodeStored(context.Background(), nil, blob); !errors.Is(err, errCorruptLine) {
		t.Fatalf("no store: err = %v, want a corrupt line", err)
	}
	if _, err := decodeStored(context.Background(), f.db.sql, blob); !errors.Is(err, errCorruptLine) {
		t.Fatalf("a store without it: err = %v, want a corrupt line", err)
	}
	mustExec(t, f.db, `INSERT INTO codec_dicts(id, kind, data) VALUES(?, 'trace', ?)`, d.id, d.data)
	got, err := decodeStored(context.Background(), f.db.sql, blob)
	if err != nil || !bytes.Equal(got, line) {
		t.Fatalf("loaded from the store: %q, %v", got, err)
	}
	for _, cut := range []int{1, 2, 6, len(blob) / 2} {
		if _, err := decodeStored(context.Background(), f.db.sql, blob[:cut]); err == nil {
			t.Fatalf("a frame cut at %d decoded", cut)
		}
	}
}

// dictHistory writes trace rows of every shape the readers handle: hook
// records, timeline activity, searchable actions and lines with long bodies.
func dictHistory(t *testing.T, f *fixture) {
	t.Helper()
	day := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-11-10.jsonl"), string(syntheticTraceDay(rand.New(rand.NewSource(9)), day, 240, 12)))
	var b strings.Builder
	for i := range 20 {
		b.WriteString(timelineLine(t, timelineTestScope, fmt.Sprintf("inv-%d", i), fmt.Sprintf("body %d %s", i, strings.Repeat("x", i*40))))
	}
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-a.jsonl"), b.String())
	writeSearchActions(t, f, "trace-2026-11-11.jsonl",
		searchAction{ref: searchRefA, invocation: "s-1", kind: "tool", tool: "Bash", at: testNow.Add(-time.Hour), input: "go test ./internal/readindex/..."},
		searchAction{ref: searchRefB, invocation: "s-2", kind: "tool", tool: "Edit", at: testNow.Add(-time.Minute), input: "dictionary main.go", reason: "fine", verdict: "allow"},
	)
}

// readsOf is what the readers return from f's store, to compare one store
// before and after its rows are re-encoded.
func readsOf(t *testing.T, f *fixture) string {
	t.Helper()
	var out strings.Builder
	lines, err := f.db.TraceLines("", time.Time{}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		out.Write(l)
		out.WriteByte('\n')
	}
	page, total, err := f.db.TracePage("", TraceQuery{ID: "session-1", AsOf: testNow.Add(24 * time.Hour)}, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(&out, "page %d %d\n", len(page), total)
	if err := f.db.EachTrace(TraceScan{Headers: true, Until: testNow.Add(24 * time.Hour)}, func(line []byte) bool {
		out.Write(line)
		out.WriteByte('\n')
		return true
	}); err != nil {
		t.Fatal(err)
	}
	s, err := f.db.ReadSnapshot(context.Background(), timelineTestScope, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range s.Rows {
		routing, err := json.Marshal(r.routing)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "evidence %s %s %s\n", r.EvidenceID, r.Digest, routing)
	}
	fmt.Fprintf(&out, "search %v\n", hitInvocations(t, f, search(t, f, HistoryQuery{Text: "main.go"})))
	h, ok := newestHook(t, f.db, "claude-code", time.Time{}, testNow.Add(24*time.Hour))
	fmt.Fprintf(&out, "hook %+v %v\n", h, ok)
	return out.String()
}

func withDictTraining(t *testing.T, rows, sample int) {
	t.Helper()
	prevRows, prevSample := dictTrainRows, dictSampleRows
	dictTrainRows, dictSampleRows = rows, sample
	t.Cleanup(func() { dictTrainRows, dictSampleRows = prevRows, prevSample })
}

func codecCounts(t *testing.T, f *fixture) map[string]int {
	t.Helper()
	out := map[string]int{}
	if err := scanRows(f.db.sql, `SELECT substr(line, 1, 1), substr(routing, 1, 1) FROM trace`, func(r *sql.Rows) error {
		var line, routing []byte
		if err := r.Scan(&line, &routing); err != nil {
			return err
		}
		out["line"+strconv.Itoa(int(line[0]))]++
		if routing[0] == '{' {
			out["routing{"]++
		} else {
			out["routing"+strconv.Itoa(int(routing[0]))]++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// Once the store holds enough trace rows, an ingest trains a dictionary for
// trace lines and one for routing, and every row is re-encoded with them in
// later passes. Every reader returns exactly what it returned before.
func TestIngestTrainsDictionariesAndRecodesEveryRow(t *testing.T) {
	f := newFixture(t)
	withDictTraining(t, 1<<30, 400)
	dictHistory(t, f)
	f.ingest(t)
	before := readsOf(t, f)
	if n := count(t, f.db, `SELECT COUNT(*) FROM codec_dicts`); n != 0 {
		t.Fatalf("dictionaries = %d below the training threshold", n)
	}
	if c := codecCounts(t, f); c["line2"] == 0 {
		t.Fatalf("the history needs rows with bodies: %v", c)
	}

	withDictTraining(t, 100, 400)
	f.ingest(t)
	if n := count(t, f.db, `SELECT COUNT(*) FROM codec_dicts WHERE kind IN ('trace', 'routing')`); n != 2 {
		t.Fatalf("dictionaries = %d after training, want trace and routing", n)
	}
	for range 50 {
		if _, pending, err := recodeNext(f.db.sql); err != nil || !pending {
			break
		}
		f.ingest(t)
	}
	if _, pending, err := recodeNext(f.db.sql); err != nil || pending {
		t.Fatalf("recode still pending: %v", err)
	}
	c := codecCounts(t, f)
	if c["line1"]+c["line2"] != 0 || c["line3"] == 0 || c["line4"] == 0 || c["routing3"] == 0 {
		t.Fatalf("codecs after the recode = %v", c)
	}
	if after := readsOf(t, f); after != before {
		t.Fatalf("reads changed after the recode:\nbefore:\n%s\nafter:\n%s", before, after)
	}

	// A process that never saw the dictionaries reads them from the store.
	var ids []uint32
	if err := scanRows(f.db.sql, `SELECT id FROM codec_dicts`, func(r *sql.Rows) error {
		var id uint32
		ids = append(ids, id)
		return r.Scan(&ids[len(ids)-1])
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		forgetDict(id)
	}
	if after := readsOf(t, f); after != before {
		t.Fatal("reads changed in a process that loaded the dictionaries from the store")
	}

	// Rows ingested once the dictionaries exist are written with them.
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-a.jsonl"), timelineLine(t, timelineTestScope, "late", "late body"))
	f.ingest(t)
	if c := codecCounts(t, f); c["line1"]+c["line2"] != 0 {
		t.Fatalf("a new row was written without the dictionary: %v", c)
	}
}

// The re-encode runs in bounded passes: a pass past its deadline still
// re-encodes one batch, and the marker moves down until none is left.
func TestRecodeRunsInBoundedPasses(t *testing.T) {
	f := newFixture(t)
	withDictTraining(t, 1<<30, 400)
	dictHistory(t, f)
	f.ingest(t)
	before := readsOf(t, f)
	withDictTraining(t, 100, 400)
	if err := f.db.trainDicts(); err != nil {
		t.Fatal(err)
	}
	if _, pending, err := recodeNext(f.db.sql); err != nil || !pending {
		t.Fatalf("training must leave the recode pending: %v", err)
	}
	prev := recodeBatch
	recodeBatch = 40
	t.Cleanup(func() { recodeBatch = prev })
	passes := 0
	for {
		done, err := f.db.recode(time.Now().Add(-time.Second))
		if err != nil {
			t.Fatal(err)
		}
		passes++
		if done {
			break
		}
		if passes > 1000 {
			t.Fatal("the recode never finished")
		}
	}
	if rows := count(t, f.db, `SELECT COUNT(*) FROM trace`); passes < rows/recodeBatch {
		t.Fatalf("passes = %d for %d rows, want one batch per pass", passes, rows)
	}
	if after := readsOf(t, f); after != before {
		t.Fatal("reads changed after a bounded recode")
	}
}

// Training is not retried on every pass when one kind cannot be trained:
// routing that is all "{}" builds no dictionary, and the trace one still
// does.
func TestUntrainableRoutingIsNotRetriedEveryPass(t *testing.T) {
	f := newFixture(t)
	withDictTraining(t, 50, 200)
	var b strings.Builder
	for i := range 200 {
		fmt.Fprintf(&b, `{"ts":"2026-11-11T11:%02d:%02dZ","proc":"openbox","stage":"relay","detail":{"n":%d,"text":"plain row without routing %d"}}`+"\n", i/60, i%60, i, i*7)
	}
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-11-11.jsonl"), b.String())
	f.ingest(t)
	if n := count(t, f.db, `SELECT COUNT(*) FROM codec_dicts WHERE kind='trace'`); n != 1 {
		t.Fatalf("trace dictionaries = %d", n)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM codec_dicts WHERE kind='routing'`); n != 0 {
		t.Fatalf("routing dictionaries = %d from routing with nothing to learn", n)
	}
	retry := timelineMeta(t, f.db, "codec_dict_routing_retry")
	f.ingest(t)
	if got := timelineMeta(t, f.db, "codec_dict_routing_retry"); got != retry {
		t.Fatalf("retry marker moved from %s to %s without new rows", retry, got)
	}
}

// Upgrading a store from the version before the dictionaries keeps every
// row, adds the dictionary table and narrows the id indexes.
func TestUpgradeAddsDictionariesKeepingRows(t *testing.T) {
	f := newFixture(t)
	withDictTraining(t, 1<<30, 400)
	dictHistory(t, f)
	f.ingest(t)
	before := readsOf(t, f)
	mustExec(t, f.db, `DROP TABLE codec_dicts`)
	mustExec(t, f.db, `DROP INDEX trace_run`)
	mustExec(t, f.db, `CREATE INDEX trace_run ON trace(run_id, ts_ns)`)
	mustExec(t, f.db, `DROP INDEX trace_session`)
	mustExec(t, f.db, `CREATE INDEX trace_session ON trace(session_id, ts_ns)`)
	mustExec(t, f.db, `UPDATE meta SET value=? WHERE key='schema_version'`, strconv.Itoa(codecDictUpgradeFrom))
	rows := count(t, f.db, `SELECT COUNT(*) FROM trace`)
	f.db.Close()
	db, err := Open(f.home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f.db = db
	if baks, _ := filepath.Glob(Path(f.home) + ".bak-*"); len(baks) != 1 {
		t.Fatalf("backups = %v, want one", baks)
	}
	if v := timelineMeta(t, db, "schema_version"); v != strconv.Itoa(schemaVersion) {
		t.Fatalf("schema_version = %s", v)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM trace`); n != rows {
		t.Fatalf("trace rows = %d, want %d", n, rows)
	}
	for _, name := range []string{"trace_run", "trace_session"} {
		var sql string
		if err := db.sql.QueryRow(`SELECT sql FROM sqlite_master WHERE name=?`, name).Scan(&sql); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(sql, "WHERE") {
			t.Fatalf("%s is not narrowed after the upgrade: %s", name, sql)
		}
	}
	f.ingest(t)
	if after := readsOf(t, f); after != before {
		t.Fatalf("reads changed across the upgrade:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// A session or run page reads the id indexes, never the whole trace.
func TestTraceIDQueriesUseTheirIndexes(t *testing.T) {
	f := newFixture(t)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`SELECT line FROM trace` + traceIDWhere + ` AND ts_ns <= ?`, []any{"s", "s", 1}},
		{`SELECT COUNT(*) FROM trace` + traceIDWhere + ` AND ts_ns <= ?`, []any{"s", "s", 1}},
	} {
		var plan strings.Builder
		if err := scanRows(f.db.sql, `EXPLAIN QUERY PLAN `+q.sql, func(r *sql.Rows) error {
			var id, parent, unused int
			var detail string
			if err := r.Scan(&id, &parent, &unused, &detail); err != nil {
				return err
			}
			plan.WriteString(detail + "\n")
			return nil
		}, q.args...); err != nil {
			t.Fatal(err)
		}
		p := plan.String()
		if !strings.Contains(p, "trace_session") || !strings.Contains(p, "trace_run") || strings.Contains(p, "SCAN trace\n") {
			t.Fatalf("plan for %s:\n%s", q.sql, p)
		}
	}
}
