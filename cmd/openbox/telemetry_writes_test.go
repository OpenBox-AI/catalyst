package main

import (
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

// Run a single scenario in a fresh test process. The process sampler is optional
// and OS-specific. WAL mode pins a snapshot to prevent WAL reuse while counting
// the committed frames. Physical measurements use normal SQLite checkpoints.
func TestTelemetryWriteWorkload(t *testing.T) {
	unitsText := os.Getenv("OPENBOX_WRITE_UNITS")
	if unitsText == "" {
		t.Skip("set OPENBOX_WRITE_UNITS to opt in")
	}
	size, err := strconv.Atoi(unitsText)
	if err != nil || size < 2 {
		t.Fatalf("invalid unit count %q", unitsText)
	}
	scenario, path := os.Getenv("OPENBOX_WRITE_SCENARIO"), os.Getenv("OPENBOX_WRITE_PATH")
	mode := os.Getenv("OPENBOX_WRITE_MODE")
	count := mode == "rows"
	if mode != "physical" && mode != "wal" && !count {
		t.Fatalf("unknown measurement mode %q", mode)
	}
	fixed, err := time.Parse(time.RFC3339, os.Getenv("OPENBOX_WRITE_AT"))
	if err != nil {
		t.Fatal(err)
	}
	var w *docCacheWorld
	seedSource, seedDest := os.Getenv("OPENBOX_WRITE_SEED"), os.Getenv("OPENBOX_WRITE_SAVE_SEED")
	var seedHash string
	if seedSource != "" {
		w, seedHash = restoreTelemetrySeed(t, seedSource, fixed)
	} else if seedDest != "" {
		w = newDocCacheWorld(t, fixed)
	} else {
		t.Fatal("supply a synthetic OPENBOX_WRITE_SEED or a new OPENBOX_WRITE_SAVE_SEED directory")
	}
	store, err := finops.Open(w.home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	status, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	observation := func(i int) finops.Observation {
		id := fmt.Sprintf("fixture-%08d", i)
		return finops.Observation{ID: id, Epoch: status.Epoch, Provider: []string{"claude-code", "codex", "muse"}[i%3], Project: "doc-project", SessionID: "doc-session", SourceID: "native", CanonicalID: id, Lane: "otel", Granularity: "call", Model: "fixture-model", Purpose: "coding", SourceTime: fixed, ObservedAt: fixed, Raw: finops.Tokens{Input: finops.Ptr(8), Output: finops.Ptr(2), CacheRead: finops.Ptr(0), CacheWrite: finops.Ptr(0)}, CacheSemantics: "separate", Evidence: "synthetic"}
	}
	if seedDest != "" {
		if seedSource != "" {
			t.Fatal("seed generation and verification are separate invocations")
		}
		for i, rev := 1, uint64(0); i < size; rev++ {
			batch := make([]finops.Observation, 0, 64)
			for i < size && len(batch) < cap(batch) {
				batch = append(batch, observation(i))
				i++
			}
			if err := store.UpdateSource(finops.SourceUpdate{Key: "fixture", Epoch: status.Epoch, ExpectedRevision: rev, Cursor: json.RawMessage("0"), Observations: batch}); err != nil {
				t.Fatal(err)
			}
		}

		writeTelemetrySeed(t, w.home, seedDest)
		return
	}
	db, err := sql.Open("sqlite", readindex.Path(w.home))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tick := &indexIngester{logger: log.New(io.Discard, "", 0)}
	defer tick.close()
	daemon := func() {
		tick.tick(w.now)
		if tick.db == nil || tick.lastErr != "" || tick.lastDocErr != "" || tick.lastRetireErr != "" {
			t.Fatalf("tick: %q %q %q", tick.lastErr, tick.lastDocErr, tick.lastRetireErr)
		}
		beat, ok := tick.db.Heartbeat()
		if !ok || !beat.Equal(w.now) {
			t.Fatalf("heartbeat %v want %v", beat, w.now)
		}
	}
	unitCount := func() int {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM finops_units").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	sample := func() map[string]int64 {
		out := map[string]int64{}
		if helper := os.Getenv("OPENBOX_WRITE_SAMPLE"); helper != "" {
			raw, err := exec.Command(helper, strconv.Itoa(os.Getpid())).Output()
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(raw, &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	if path == "cache" {
		if _, err := store.Summary(finops.Query{Timezone: "Local"}); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	daemon()
	cold := time.Since(start)
	wantDocs := 8
	if path == "cache" {
		wantDocs = 7
	}
	var visible int
	if err := db.QueryRow("SELECT count(*) FROM v1_doc").Scan(&visible); err != nil || visible != wantDocs {
		t.Fatalf("warm visible documents %d, want %d: %v", visible, wantDocs, err)
	}
	if n := unitCount(); n != size {
		t.Fatalf("warm units %d want %d", n, size)
	}
	steps := 1
	switch scenario {
	case "idle":
		steps = 60
	case "single":
		steps = 100
	case "burst", "global":
	default:
		t.Fatalf("unknown scenario %s", scenario)
	}
	if v := os.Getenv("OPENBOX_WRITE_STEPS"); v != "" {
		steps, err = strconv.Atoi(v)
		if err != nil || steps < 1 {
			t.Fatalf("invalid steps %q", v)
		}
	}
	execSQL := func(q string) {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	tables := []string{"finops_units", "finops_checkpoint", "finops_meta", "finops_project_labels", "finops_authority", "finops_settings", "finops_rates",
		"meta", "doc_cache", "doc_failures", "cursors", "retired_sources", "trace", "trace_search",
		"trace_bodies", "bodies", "sessions", "findings", "enforcements", "advisories"}
	attach := func(table string) {
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			q := fmt.Sprintf("CREATE TRIGGER audit_%s_%s AFTER %s ON %s BEGIN UPDATE write_counts SET n=n+1 WHERE k='%s.%s'; END", table, op, op, table, table, op)
			execSQL(q)
		}
	}
	if count {
		execSQL("CREATE TABLE write_counts(k TEXT PRIMARY KEY,n INTEGER NOT NULL)")
		for _, table := range tables {
			for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
				execSQL(fmt.Sprintf("INSERT INTO write_counts VALUES('%s.%s',0)", table, op))
			}
			attach(table)
		}
	}
	checkpoint := func(mode string) (int, int) {
		var busy, frames, done int
		if err := db.QueryRow("PRAGMA wal_checkpoint("+mode+")").Scan(&busy, &frames, &done); err != nil || busy != 0 {
			t.Fatalf("checkpoint %s: busy=%d %v", mode, busy, err)
		}
		return frames, done
	}
	checkpoint("TRUNCATE")
	var pin *sql.Tx
	if mode == "wal" {
		pin, err = db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer pin.Rollback()
		var dummy int
		if err := pin.QueryRow("SELECT count(*) FROM meta").Scan(&dummy); err != nil {
			t.Fatal(err)
		}
	}
	zone := "UTC"
	if scenario == "global" && path != "cache" {
		// Either side of noon, choose an offset that changes every source day.
		zone = "Etc/GMT-14"
		if fixed.UTC().Hour() < 12 {
			zone = "Etc/GMT+12"
		}
	}
	before := sample()
	durations := make([]int64, 0, steps)
	added, rebuilds, impliedInserts := 0, 0, 0
	built, kept, stale, beats := 0, 0, 0, 0
	for i := 0; i < steps; i++ {
		w.now = w.now.Add(indexIngestInterval)
		n := 0
		switch scenario {
		case "single":
			n = 1
		case "burst":
			n = 100
		}
		at := time.Now()
		if scenario == "global" && path == "daemon" {
			if _, err := store.Summary(finops.Query{Timezone: zone}); err != nil {
				t.Fatal(err)
			}
		}
		for j := 0; j < n; j++ {
			if err := store.Record(observation(size + added)); err != nil {
				t.Fatal(err)
			}
			added++
		}
		switch path {
		case "daemon":
			daemon()
		case "projection":
			_, err = store.Summary(finops.Query{Timezone: zone})
		case "cache":
			// Local is the non-desktop projection zone, so this pass skips FinOps.
			if scenario == "global" {
				w.now = w.now.AddDate(0, 0, 1)
			}
			daemon()
		default:
			t.Fatalf("unknown path %s", path)
		}
		if err != nil {
			t.Fatal(err)
		}
		durations = append(durations, time.Since(at).Microseconds())
		if count {
			if path != "projection" {
				var b, k, d int
				if err := db.QueryRow("SELECT count(*) FILTER(WHERE built_at=?), count(*) FILTER(WHERE built_at<>?), (SELECT count(*) FROM doc_cache)-(SELECT count(*) FROM v1_doc) FROM v1_doc", w.now.UnixNano(), w.now.UnixNano()).Scan(&b, &k, &d); err != nil {
					t.Fatal(err)
				}
				built += b
				kept += k
				stale += d
				beats++
			}
			var survived int
			if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='audit_finops_units_INSERT'").Scan(&survived); err != nil {
				t.Fatal(err)
			}
			if survived == 0 {
				rebuilds++
				impliedInserts += unitCount()
				attach("finops_units")
			}
		}
	}
	after := sample()
	var frames, commits, page int
	if pin != nil {
		frames, _ = checkpoint("PASSIVE")
		if err := db.QueryRow("PRAGMA page_size").Scan(&page); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(readindex.Path(w.home) + "-wal")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		var header [8]byte
		for i := 0; i < frames; i++ {
			if _, err := f.ReadAt(header[:], int64(32+i*(24+page))); err != nil {
				t.Fatal(err)
			}
			if binary.BigEndian.Uint32(header[4:]) != 0 {
				commits++
			}
		}
		if err := pin.Rollback(); err != nil {
			t.Fatal(err)
		}
	}
	checkpoint("TRUNCATE")
	end := sample()
	counts := map[string]int{}
	if count {
		rows, err := db.Query("SELECT k,n FROM write_counts WHERE n>0")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			var n int
			if err := rows.Scan(&k, &n); err != nil {
				t.Fatal(err)
			}
			counts[k] = n
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	if path == "cache" {
		if _, err := store.Summary(finops.Query{Timezone: "UTC"}); err != nil {
			t.Fatal(err)
		}
	}
	if n := unitCount(); n != size+added {
		t.Fatalf("end units=%d want=%d", n, size+added)
	}
	if scenario == "global" && path != "cache" {
		var moved int
		if err := db.QueryRow("SELECT count(*) FROM finops_units WHERE day<>?", fixed.UTC().Format(time.DateOnly)).Scan(&moved); err != nil || moved != size {
			t.Fatalf("global change moved %d/%d units to a different day: %v", moved, size, err)
		}
	}
	slices.Sort(durations)
	result := map[string]any{"seed_sha256": seedHash, "units": size, "path": path, "scenario": scenario, "steps": steps, "mode": mode, "cold_us": cold.Microseconds(), "p50_us": durations[(steps-1)/2], "p95_us": durations[(steps*95-1)/100]}
	if scenario == "global" {
		result["global_timezone"] = zone
	}
	if count {
		result["audited_tables"] = tables
		result["mutations"] = counts
		result["drops"] = rebuilds
		result["recreated_unit_inserts"] = impliedInserts
		result["built_docs"] = built
		result["kept_visible_docs"] = kept
		result["stale_docs"] = stale
		result["heartbeats"] = beats
	}
	if mode == "wal" {
		result["wal_frames"] = frames
		result["page_bytes"] = page
		result["wal_commits"] = commits
	}
	if mode == "physical" && len(before) > 0 {
		result["write_bytes"] = after["disk_bytes"] - before["disk_bytes"]
		result["checkpoint_bytes"] = end["disk_bytes"] - after["disk_bytes"]
		result["cpu_ns"] = after["cpu_ns"] - before["cpu_ns"]
		result["peak_bytes"] = after["peak_bytes"]
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("TELEMETRY %s", raw)
}
