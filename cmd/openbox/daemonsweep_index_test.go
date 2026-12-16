package main

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

func TestIngestTickOnlyIngests(t *testing.T) {
	home := todayHome(t)
	traceDir := t.TempDir()
	t.Setenv("OPENBOX_TRACE_DIR", traceDir)
	todaySeed(t, home, todaySeedFinding{ref: "sess-1", rule: "dangerous_commands/curl-pipe-shell", category: "excessive-autonomy",
		severity: "high", outcome: "blocked", tool: "Bash", at: todayNow.Add(-time.Minute)})
	// A day far past retention: the trace sweep would delete it.
	old := filepath.Join(traceDir, "trace-2020-01-01.jsonl")
	if err := os.WriteFile(old, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hourly := 0
	prev := housekeeping
	housekeeping = func(*log.Logger, time.Time) { hourly++ }
	t.Cleanup(func() { housekeeping = prev })

	g := &indexIngester{logger: log.New(io.Discard, "", 0)}
	defer g.close()
	g.tick(todayNow)
	g.tick(todayNow.Add(indexIngestInterval))

	if hourly != 0 {
		t.Fatalf("the ingest tick ran the hourly housekeeping %d times", hourly)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("the ingest tick swept the trace: %v", err)
	}
	db, err := readindex.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if at, ok := db.Heartbeat(); !ok || !at.Equal(todayNow.Add(indexIngestInterval)) {
		t.Fatalf("heartbeat = %v %v", at, ok)
	}
	if rows, err := db.FindingsSince(time.Time{}); err != nil || len(rows) != 1 {
		t.Fatalf("indexed findings = %d %v", len(rows), err)
	}
}

// writeClosedSegment writes one enforcement record into the sink's segment for
// day and dates the file two hours before now, so it is idle.
func writeClosedSegment(t *testing.T, day, now time.Time, n int) string {
	t.Helper()
	p, err := hookflow.SegmentPath(hookflow.DefaultEnforcementPath(), day)
	if err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"ts":%q,"verdict":"BLOCK","session_id":"s","policy_id":"p%d"}`, day.UTC().Format(time.RFC3339Nano), n)
	if err := hookflow.AppendJSONL(p, []byte(line)); err != nil {
		t.Fatal(err)
	}
	idle := now.Add(-2 * time.Hour)
	if err := os.Chtimes(p, idle, idle); err != nil {
		t.Fatal(err)
	}
	return p
}

// The daemon's tick deletes the journals the store has fully ingested, at
// most once a minute, and logs one line per pass that deleted any: its log
// is traced, so a line per tick would grow the trace.
func TestIngestTickRetiresIngestedJournalsAtMostOncePerMinute(t *testing.T) {
	home := todayHome(t)
	t.Setenv("OPENBOX_TRACE_DIR", t.TempDir())
	first := writeClosedSegment(t, todayNow.AddDate(0, 0, -1), todayNow, 1)
	var logs bytes.Buffer
	g := &indexIngester{logger: log.New(&logs, "", 0)}
	defer g.close()
	deletions := func() int { return strings.Count(logs.String(), "deleted") }

	g.tick(todayNow)
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Fatalf("an ingested, idle segment of a past day survived the tick: %v", err)
	}
	if deletions() != 1 {
		t.Fatalf("log after the first pass:\n%s", logs.String())
	}

	second := writeClosedSegment(t, todayNow.AddDate(0, 0, -2), todayNow, 2)
	g.tick(todayNow.Add(indexIngestInterval))
	if _, err := os.Stat(second); err != nil {
		t.Fatalf("journals were retired again within a minute: %v", err)
	}
	g.tick(todayNow.Add(indexIngestInterval * 2))
	if deletions() != 1 {
		t.Fatalf("a tick that deleted nothing logged:\n%s", logs.String())
	}
	g.tick(todayNow.Add(time.Minute + indexIngestInterval))
	if _, err := os.Stat(second); !os.IsNotExist(err) {
		t.Fatalf("the next pass a minute on left the segment: %v", err)
	}
	if deletions() != 2 {
		t.Fatalf("log after the second pass:\n%s", logs.String())
	}

	// The rows stay: the store is the record.
	db, err := readindex.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if lines, err := db.EnforcementLinesSince(time.Time{}); err != nil || len(lines) != 2 {
		t.Fatalf("stored enforcement records = %d, %v", len(lines), err)
	}
}

// One source the pass cannot read (a corrupt trace file) does not starve the
// rest of the tick: the pass still wrote the heartbeat, so the journals it
// ingested are retired and the desktop's documents rebuilt, and the store
// stays open rather than being reopened every tick. The error is logged once.
func TestIngestTickRetiresAndRebuildsDespiteASourceError(t *testing.T) {
	home := todayHome(t)
	traceDir := t.TempDir()
	t.Setenv("OPENBOX_TRACE_DIR", traceDir)
	if err := os.WriteFile(filepath.Join(traceDir, "trace-2020-01-01.jsonl.gz"), []byte("not gzip"), 0o600); err != nil {
		t.Fatal(err)
	}
	seg := writeClosedSegment(t, todayNow.AddDate(0, 0, -1), todayNow, 1)
	var logs bytes.Buffer
	g := &indexIngester{logger: log.New(&logs, "", 0)}
	defer g.close()
	g.tick(todayNow)
	if _, err := os.Stat(seg); !os.IsNotExist(err) {
		t.Fatalf("a source error kept the ingested segment from being retired: %v", err)
	}
	opened := g.db
	if opened == nil {
		t.Fatal("a source error closed the store")
	}
	g.tick(todayNow.Add(indexIngestInterval))
	if g.db != opened {
		t.Fatal("a source error reopened the store")
	}
	if n := strings.Count(logs.String(), "trace-2020-01-01"); n != 1 {
		t.Fatalf("the source error was logged %d times:\n%s", n, logs.String())
	}
	db, err := readindex.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, _, ok, err := db.Doc(docKindSessionList, docKey(sessionListDocs[0].args...)); err != nil || !ok {
		t.Fatalf("a source error kept the documents from being built: ok=%v err=%v", ok, err)
	}
}

// The daemon's tick keeps the desktop's cached documents current.
func TestIngestTickBuildsDesktopDocuments(t *testing.T) {
	home := todayHome(t)
	t.Setenv("OPENBOX_TRACE_DIR", t.TempDir())
	g := &indexIngester{logger: log.New(io.Discard, "", 0)}
	defer g.close()
	g.tick(todayNow)

	db, err := readindex.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, _, ok, err := db.Doc(docKindSessionList, docKey(sessionListDocs[0].args...)); err != nil || !ok {
		t.Fatalf("no cached session list after a tick: ok=%v err=%v", ok, err)
	}
}

func TestSweepOnceRunsHousekeeping(t *testing.T) {
	todayHome(t)
	t.Setenv("OPENBOX_TRACE_DIR", t.TempDir())
	hourly := 0
	prev := housekeeping
	housekeeping = func(*log.Logger, time.Time) { hourly++ }
	t.Cleanup(func() { housekeeping = prev })
	sweepOnce(log.New(io.Discard, "", 0), todayNow)
	if hourly != 1 {
		t.Fatalf("the hourly sweep ran housekeeping %d times", hourly)
	}
}

func TestSweepOnceIngests(t *testing.T) {
	home := todayHome(t)
	t.Setenv("OPENBOX_TRACE_DIR", t.TempDir())
	var fs []todaySeedFinding
	for i := range 10 {
		fs = append(fs, todaySeedFinding{ref: "sess-1", rule: "dangerous_commands/curl-pipe-shell", category: "excessive-autonomy",
			severity: "high", outcome: "blocked", tool: "Bash", at: todayNow.Add(-time.Duration(i+1) * time.Minute)})
	}
	todaySeed(t, home, fs...)

	sweepOnce(log.New(io.Discard, "", 0), todayNow)

	db, err := readindex.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if !db.IngestedOnce() {
		t.Fatal("the sweep tick did not complete an ingest")
	}
	rows, err := db.FindingsSince(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 10 {
		t.Fatalf("indexed findings = %d, want 10", len(rows))
	}
}
