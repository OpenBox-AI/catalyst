package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

func pinIndexNow(t *testing.T, at time.Time) {
	t.Helper()
	prev := indexNow
	indexNow = func() time.Time { return at }
	t.Cleanup(func() { indexNow = prev })
}

func decodeDocument(t *testing.T, out string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("not one JSON document: %v\n%s", err, out)
	}
	return doc
}

func TestIndexRefreshIngestsAndWritesTheHeartbeat(t *testing.T) {
	home := todayHome(t)
	t.Setenv("OPENBOX_TRACE_DIR", t.TempDir())
	todaySeed(t, home, todaySeedFinding{ref: "sess-1", rule: "dangerous_commands/curl-pipe-shell", category: "excessive-autonomy",
		severity: "high", outcome: "blocked", tool: "Bash", at: todayNow.Add(-time.Minute)})
	pinIndexNow(t, todayNow)

	a, out, errb := testApp(nil)
	if code := a.dispatch([]string{"index", "refresh", "--json"}); code != exitOK {
		t.Fatalf("index refresh = %d: %s", code, errb)
	}
	doc := decodeDocument(t, out.String())
	if doc["ran"] != true {
		t.Fatalf("refresh did not run: %v", doc)
	}
	if at, _ := doc["heartbeat_at"].(string); at != todayNow.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("heartbeat_at = %v, want %v", doc["heartbeat_at"], todayNow)
	}
	if _, ok := doc["took_ms"].(float64); !ok {
		t.Fatalf("took_ms missing: %v", doc)
	}
}

// A machine with no daemon retires its journals through `index refresh`.
func TestIndexRefreshRetiresIngestedJournals(t *testing.T) {
	todayHome(t)
	t.Setenv("OPENBOX_TRACE_DIR", t.TempDir())
	pinIndexNow(t, todayNow)
	seg := writeClosedSegment(t, todayNow.AddDate(0, 0, -1), todayNow, 1)
	current := writeClosedSegment(t, todayNow, todayNow, 2)

	a, out, errb := testApp(nil)
	if code := a.dispatch([]string{"index", "refresh", "--json"}); code != exitOK {
		t.Fatalf("index refresh = %d: %s", code, errb)
	}
	doc := decodeDocument(t, out.String())
	if doc["retired_journals"] != float64(1) {
		t.Fatalf("retired_journals = %v, want 1: %v", doc["retired_journals"], doc)
	}
	if _, err := os.Stat(seg); !os.IsNotExist(err) {
		t.Fatalf("the ingested past segment survived: %v", err)
	}
	if _, err := os.Stat(current); err != nil {
		t.Fatalf("today's segment, still being appended, was deleted: %v", err)
	}
}

// A source the refresh cannot read is reported, not fatal: the pass wrote
// the heartbeat, so the refresh still retires journals and succeeds.
func TestIndexRefreshSucceedsDespiteASourceError(t *testing.T) {
	todayHome(t)
	traceDir := t.TempDir()
	t.Setenv("OPENBOX_TRACE_DIR", traceDir)
	pinIndexNow(t, todayNow)
	if err := os.WriteFile(filepath.Join(traceDir, "trace-2020-01-01.jsonl.gz"), []byte("not gzip"), 0o600); err != nil {
		t.Fatal(err)
	}
	seg := writeClosedSegment(t, todayNow.AddDate(0, 0, -1), todayNow, 1)

	a, out, errb := testApp(nil)
	if code := a.dispatch([]string{"index", "refresh", "--json"}); code != exitOK {
		t.Fatalf("index refresh = %d: %s", code, errb)
	}
	doc := decodeDocument(t, out.String())
	if doc["ran"] != true || doc["retired_journals"] != float64(1) || doc["heartbeat_at"] == nil {
		t.Fatalf("refresh with one unreadable source: %v", doc)
	}
	if _, err := os.Stat(seg); !os.IsNotExist(err) {
		t.Fatalf("the ingested past segment survived: %v", err)
	}
	if !strings.Contains(errb.String(), "trace-2020-01-01") {
		t.Fatalf("the unreadable source was not reported: %q", errb.String())
	}
}

// A machine with no daemon gets the desktop's cached documents from
// `index refresh`.
func TestIndexRefreshBuildsDesktopDocuments(t *testing.T) {
	home := todayHome(t)
	t.Setenv("OPENBOX_TRACE_DIR", t.TempDir())
	pinIndexNow(t, todayNow)
	a, _, errb := testApp(nil)
	if code := a.dispatch([]string{"index", "refresh", "--json"}); code != exitOK {
		t.Fatalf("index refresh = %d: %s", code, errb)
	}
	db, err := readindex.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, _, ok, err := db.Doc(docKindSessionList, docKey(sessionListDocs[0].args...)); err != nil || !ok {
		t.Fatalf("no cached session list after a refresh: ok=%v err=%v", ok, err)
	}
}

func TestIndexRefreshRejectsArguments(t *testing.T) {
	todayHome(t)
	for _, args := range [][]string{{"index"}, {"index", "refresh"}, {"index", "refresh", "--json", "extra"}, {"index", "rebuild", "--json"}} {
		a, _, _ := testApp(nil)
		if code := a.dispatch(args); code == exitOK {
			t.Fatalf("%v succeeded", args)
		}
	}
}

func TestNoIngestReadReportsAStaleIndex(t *testing.T) {
	home := todayHome(t)
	t.Setenv("OPENBOX_TRACE_DIR", t.TempDir())
	todaySeed(t, home, todaySeedFinding{ref: "sess-1", rule: "dangerous_commands/curl-pipe-shell", category: "excessive-autonomy",
		severity: "high", outcome: "blocked", tool: "Bash", at: todayNow.Add(-time.Minute)})
	pinIndexNow(t, todayNow)

	code, out, errb := todayRun(t, "--json", "--no-ingest")
	if code != exitOK {
		t.Fatalf("today = %d: %s", code, errb)
	}
	index, _ := decodeDocument(t, out)["index"].(map[string]any)
	if index["stale"] != true {
		t.Fatalf("a never-ingested index read without ingest is not reported stale: %s", out)
	}
	if _, ok := index["as_of"]; ok {
		t.Fatalf("as_of on an index that never ingested: %s", out)
	}

	a, _, errb2 := testApp(nil)
	if code := a.dispatch([]string{"index", "refresh", "--json"}); code != exitOK {
		t.Fatalf("index refresh = %d: %s", code, errb2)
	}
	code, out, errb = todayRun(t, "--json", "--no-ingest")
	if code != exitOK {
		t.Fatalf("today = %d: %s", code, errb)
	}
	doc := decodeDocument(t, out)
	if _, ok := doc["index"]; ok {
		t.Fatalf("a fresh index is reported: %s", out)
	}
	if blocked, _ := doc["blocked"].([]any); len(blocked) != 1 {
		t.Fatalf("today after refresh: %s", out)
	}

	earlier := todayNow.Add(-time.Hour)
	pinIndexNow(t, earlier)
	a, _, errb2 = testApp(nil)
	if code := a.dispatch([]string{"index", "refresh", "--json"}); code != exitOK {
		t.Fatalf("index refresh = %d: %s", code, errb2)
	}
	code, out, _ = todayRun(t, "--json", "--no-ingest")
	if code != exitOK {
		t.Fatal(out)
	}
	index, _ = decodeDocument(t, out)["index"].(map[string]any)
	if index["stale"] != true || index["as_of"] != earlier.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("an old heartbeat is not reported with its time: %s", out)
	}
}
