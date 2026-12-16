package readindex

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// syntheticTraceDay writes one realistic day of trace: many small hook
// records and fewer model-call records whose request bodies resend the same
// system prompt and a growing conversation, as an agent's model calls do.
func syntheticTraceDay(r *rand.Rand, day time.Time, hooks, calls int) []byte {
	words := strings.Fields(`the a function return error file path value config session tool call model request response
		token stream user assistant system prompt context read write edit test build run check commit branch diff
		import package struct interface method string int bool nil err if else for range go defer select case`)
	text := func(n int) string {
		var b strings.Builder
		for b.Len() < n {
			b.WriteString(words[r.Intn(len(words))])
			if r.Intn(12) == 0 {
				b.WriteString(".\n")
			} else {
				b.WriteByte(' ')
			}
		}
		return b.String()
	}
	system := text(24 << 10)
	var out bytes.Buffer
	emit := func(rec map[string]any) {
		b, _ := json.Marshal(rec)
		out.Write(b)
		out.WriteByte('\n')
	}
	var conversation []map[string]string
	at := day
	step := 24 * time.Hour / time.Duration(hooks+calls+1)
	for i := 0; i < hooks+calls; i++ {
		at = at.Add(step)
		session := fmt.Sprintf("session-%d", i%7)
		if i%((hooks+calls)/calls) != 0 {
			// A hook invocation writes about six rows, each an activity record
			// of its session: its tool call's input and its decision with a
			// reason are captured, the rest are its bookkeeping.
			stage := []string{"hook.in", "activity.observed", "activity.governance", "hook.out", "spool.append", "deliver.result"}[i%6]
			tool := []string{"Bash", "Edit", "Read"}[(i/6)%3]
			activity := map[string]any{"version": 1, "kind": "tool", "source": "hook", "tool": tool, "labels": map[string]string{"hook": "PreToolUse"}}
			rec := map[string]any{
				"ts": at.Format(time.RFC3339Nano), "pid": 4000 + r.Intn(50), "proc": "openbox-hook", "provider": "claude-code",
				"session_id": fmt.Sprintf("session-%d", (i/6)%7), "session_ref": fmt.Sprintf("sref1_%064x", (i/6)%7), "hook_invocation_id": fmt.Sprintf("inv-%d", i/6),
				"run_id": fmt.Sprintf("run-%d", i%11), "event_id": fmt.Sprintf("%016x", r.Uint64()), "stage": stage, "outcome": "ok",
				"dur_ms": r.Float64() * 40, "activity": activity,
				"detail": map[string]any{"tool": tool, "command": "go test ./" + text(60), "cwd": "/Users/dev/work/repo", "bytes": r.Intn(9000)},
			}
			captured := func(name, value string) {
				field := trace.CaptureField(value, true, true)
				activity["content_availability"] = map[string]trace.ContentAvailability{name: field.Availability()}
				rec["detail"] = map[string]any{"content": map[string]trace.ContentField{name: field}}
			}
			switch stage {
			case "activity.observed":
				input, _ := json.Marshal(map[string]string{"file_path": fmt.Sprintf("/Users/dev/work/repo/internal/pkg%d/file%d.go", r.Intn(40), r.Intn(20)), "command": "go test ./" + text(60+r.Intn(400))})
				activity["execution"] = "not_observed"
				captured("input", string(input))
			case "activity.governance":
				activity["governance"] = map[string]any{"verdict": []string{"allow", "allow", "block"}[r.Intn(3)], "source": "local_constraints", "applied": "allow"}
				captured("reason", text(40+r.Intn(160)))
			}
			emit(rec)
			continue
		}
		conversation = append(conversation, map[string]string{"role": "user", "content": text(400 + r.Intn(1200))})
		if len(conversation) > 60 {
			conversation = conversation[len(conversation)-60:]
		}
		req, _ := json.Marshal(map[string]any{"model": "claude", "system": system, "messages": conversation, "max_tokens": 8192})
		resp := text(1000 + r.Intn(6000))
		conversation = append(conversation, map[string]string{"role": "assistant", "content": resp})
		emit(map[string]any{
			"ts": at.Format(time.RFC3339Nano), "pid": 900, "proc": "openbox-relay", "provider": "claude-code",
			"session_id": session, "lane": "proxy", "request_id": fmt.Sprintf("req-%016x", r.Uint64()), "stage": "relay",
			"detail": map[string]any{"request_body": string(req), "response_body": resp, "status": 200},
		})
	}
	return out.Bytes()
}

// The store must hold a day of trace in no more than twice that day's gzipped
// JSONL size. The synthetic day's words and bodies compress far better than
// real history, so this guards the codec against a regression only:
// TestStoreSizeOnARealCopy (size_real_test.go) measures real data.
func TestStoreSizePerTraceDay(t *testing.T) {
	f, jsonl, gz, stored := storeSyntheticDay(t)
	ratio := float64(stored) / float64(gz.Len())
	t.Logf("trace day: jsonl=%d gzip=%d store=%d store/gzip=%.2f bodies=%d rows=%d",
		len(jsonl), gz.Len(), stored, ratio, count(t, f.db, `SELECT COUNT(*) FROM bodies`), count(t, f.db, `SELECT COUNT(*) FROM trace`))
	if os.Getenv("OPENBOX_SIZE_REPORT") != "" {
		fmt.Printf("store bytes per trace day: jsonl=%d gzip=%d store=%d ratio=%.2f\n", len(jsonl), gz.Len(), stored, ratio)
	}
	if ratio > 2 {
		t.Fatalf("store holds a trace day in %.2f× its gzip size, over the 2× target", ratio)
	}
}

// storeSyntheticDay ingests one synthetic trace day into a new store and
// returns it with the day's JSONL, its gzip and the bytes the day added.
func storeSyntheticDay(t *testing.T) (*fixture, []byte, *bytes.Buffer, int64) {
	t.Helper()
	hooks, calls := 3000, 120
	if testing.Short() {
		hooks, calls = 600, 30
	}
	day := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	jsonl := syntheticTraceDay(rand.New(rand.NewSource(7)), day, hooks, calls)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(jsonl)
	zw.Close()

	f := newFixture(t)
	checkpoint := func() int64 {
		mustExec(t, f.db, `PRAGMA wal_checkpoint(TRUNCATE)`)
		n, err := StoreBytes(f.home)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	f.ingest(t)
	empty := checkpoint()
	// Written as the trace writer splits a large day, in parts. The pass may
	// take as long as it needs (the race detector slows it far past one
	// pass's budget): this measures size, not how passes share the work.
	withTraceChunks(t, traceChunkBytes, time.Hour)
	lines := bytes.SplitAfter(jsonl, []byte{'\n'})
	const parts = 6
	for p := range parts {
		name := "trace-" + day.Format(time.DateOnly) + ".jsonl"
		if p > 0 {
			name = fmt.Sprintf("trace-%s.p%03d.jsonl", day.Format(time.DateOnly), p)
		}
		appendFile(t, filepath.Join(f.src.TraceDir, name), string(bytes.Join(lines[p*len(lines)/parts:(p+1)*len(lines)/parts], nil)))
	}
	// Short mode's day is below the default training threshold; both sizes
	// train the dictionaries in the ingest that stores the day.
	withDictTraining(t, 500, dictSampleRows)
	if _, err := f.db.Ingest(f.src, day.Add(23*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM codec_dicts`); n == 0 {
		t.Fatal("a day of trace trained no dictionary")
	}
	// Measured once every row is re-encoded, as later passes leave it.
	for {
		done, err := f.db.recode(time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if done {
			break
		}
	}
	// Re-encoding frees pages; retention's incremental vacuum returns them.
	mustExec(t, f.db, `PRAGMA incremental_vacuum`)
	return f, jsonl, &gz, checkpoint() - empty
}

// The search index (its trigram index, and the narrow rows it indexes) must
// stay under a fifth of the store a day of trace takes.
func TestSearchIndexSizePerTraceDay(t *testing.T) {
	f, _, _, stored := storeSyntheticDay(t)
	pages := func(where string) int64 {
		var n int64
		if err := f.db.sql.QueryRow(`SELECT COALESCE(SUM(pgsize), 0) FROM dbstat WHERE ` + where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	fts := pages(`name LIKE 'trace\_search\_fts%' ESCAPE '\'`)
	rows := pages(`name = 'trace_search' OR (name LIKE 'trace\_search\_%' ESCAPE '\' AND name NOT LIKE 'trace\_search\_fts%' ESCAPE '\')`)
	indexed := count(t, f.db, `SELECT COUNT(*) FROM trace_search`)
	if indexed == 0 {
		t.Fatal("the synthetic day indexed nothing to search")
	}
	share, total := float64(fts)/float64(stored), float64(fts+rows)/float64(stored)
	t.Logf("search: store=%d fts=%d (%.1f%%) search rows=%d (%.1f%% with fts) indexed=%d of %d trace rows",
		stored, fts, 100*share, rows, 100*total, indexed, count(t, f.db, `SELECT COUNT(*) FROM trace`))
	if os.Getenv("OPENBOX_SIZE_REPORT") != "" {
		fmt.Printf("search index per trace day: store=%d fts=%d fts_share=%.3f with_rows=%.3f\n", stored, fts, share, total)
	}
	if share >= 0.20 {
		t.Fatalf("the trigram index takes %.1f%% of the store, over the 20%% target", 100*share)
	}
}
