package main

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

// forceStatusHookScan makes the hook reads answer as they do while the
// store's hook index is still being backfilled: by walking the trace.
func forceStatusHookScan(t *testing.T) {
	t.Helper()
	prev := hookIndexReady
	hookIndexReady = func(*readindex.DB) (bool, error) { return false, nil }
	t.Cleanup(func() { hookIndexReady = prev })
}

// Whether a provider's hook ran since a time is answered from the hook index
// exactly as the trace walk answered it: any hook input of that provider,
// whatever its outcome, at or after the time.
func TestHookRanSinceMatchesTheTraceWalk(t *testing.T) {
	dir := t.TempDir()
	writeTrace(t, dir, "trace-2026-11-16.jsonl",
		statusTraceLine("2026-11-16T09:00:00Z", "codex", "hook.in", "ok")+
			statusTraceLine("2026-11-16T10:00:00Z", "codex", "hook.in", "parse_error")+
			statusTraceLine("2026-11-16T11:00:00Z", "codex", "model.call", "ok")+
			statusTraceLine("2026-11-16T11:30:00Z", "codex", "activity.observed", "received")+
			statusTraceLine("2026-11-16T12:00:00Z", "muse", "hook.in", "ok")+
			statusTraceLine("2026-11-16T12:30:00Z", "claude-code", "hook.in", "ok"))
	db := statusHistoryStore(t, dir)
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		provider, since string
		want            bool
	}{
		{"codex", "2026-11-16T08:00:00Z", true},
		{"codex", "2026-11-16T10:00:00Z", true}, // inclusive, and a failed parse is a run
		{"codex", "2026-11-16T10:00:01Z", false},
		{"muse", "2026-11-16T12:00:00Z", true},
		{"muse", "2026-11-16T12:00:01Z", false},
		{"claude-code", "2026-11-16T12:00:00Z", true},
	}
	for _, walk := range []bool{false, true} {
		if walk {
			forceStatusHookScan(t)
		}
		for _, tc := range cases {
			got, err := hookRanSince(db, tc.provider, at(tc.since))
			if err != nil || got != tc.want {
				t.Errorf("walk=%v %s since %s = %v, %v; want %v", walk, tc.provider, tc.since, got, err, tc.want)
			}
		}
	}
}

func sameStatusHistory(a, b statusHookHistory) bool {
	if len(a.Records) != len(b.Records) || len(a.Unknown) != len(b.Unknown) {
		return false
	}
	for p, ra := range a.Records {
		rb, ok := b.Records[p]
		if !ok || !ra.TS.Equal(rb.TS) {
			return false
		}
		ra.TS, rb.TS = time.Time{}, time.Time{}
		if ra != rb {
			return false
		}
	}
	for p := range a.Unknown {
		if !b.Unknown[p] {
			return false
		}
	}
	return true
}

// The observation index answers exactly what the trace walk it replaces
// answered, for every case that walk was written for: a provider never
// observed, settling at a registration, the newest of many observations,
// records written during the read, archived days and observations far
// behind model-call bodies.
func TestStatusHookIndexMatchesTheTraceWalk(t *testing.T) {
	registered := time.Date(2026, 11, 16, 11, 0, 0, 0, time.UTC)
	all := map[string]time.Time{"claude-code": {}, "codex": {}, "muse": {}}
	for _, tc := range []struct {
		name  string
		write func(t *testing.T, dir string)
		since map[string]time.Time
	}{
		{"busy day, muse never observed", func(t *testing.T, dir string) { writeBusyTrace(t, dir, "2026-11-16T11:00:00Z") }, all},
		{"settles past a registration", func(t *testing.T, dir string) { writeBusyTrace(t, dir, "2026-11-16T10:30:00Z") },
			map[string]time.Time{"claude-code": {}, "codex": registered, "muse": registered}},
		{"registration at the skew edge", func(t *testing.T, dir string) {
			writeTrace(t, dir, "trace-2026-11-16.jsonl", statusTraceLine("2026-11-16T10:59:00Z", "codex", "hook.in", "ok")+
				statusTraceLine("2026-11-16T10:58:59Z", "claude-code", "hook.in", "ok"))
		}, map[string]time.Time{"claude-code": registered, "codex": registered}},
		{"written during the read", func(t *testing.T, dir string) {
			writeTrace(t, dir, "trace-2026-11-16.jsonl", statusTraceLine("2026-11-16T23:59:00Z", "claude-code", "hook.in", "ok")+
				statusTraceLine("2026-11-17T00:00:01Z", "claude-code", "hook.in", "ok")+
				statusTraceLine("2026-11-17T00:00:02Z", "codex", "hook.in", "ok"))
		}, all},
		{"failures and errors are no observation", func(t *testing.T, dir string) {
			writeTrace(t, dir, "trace-2026-11-16.jsonl", statusTraceLine("2026-11-16T09:00:00Z", "codex", "hook.in", "ok")+
				statusTraceLine("2026-11-16T10:00:00Z", "codex", "hook.in", "parse_error")+
				`{"ts":"2026-11-16T10:30:00Z","pid":1,"proc":"hook","provider":"codex","session_id":"s","stage":"hook.in","outcome":"ok","err":"denied"}`+"\n"+
				statusTraceLine("2026-11-16T11:00:00Z", "codex", "model.call", "ok")+
				`{"ts":"2026-11-16T11:30:00Z","pid":1,"proc":"hook","provider":"claude-code","session_id":"s","session_ref":"sref1_abc","stage":"activity.observed","outcome":"received"}`+"\n")
		}, all},
		{"archived days", func(t *testing.T, dir string) {
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			_, _ = gz.Write([]byte(statusTraceLine("2026-11-14T09:00:00Z", "codex", "hook.in", "ok") + statusTraceLine("2026-11-14T10:00:00Z", "codex", "hook.in", "ok")))
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}
			writeTrace(t, dir, "trace-2026-11-14.jsonl.gz", buf.String())
			writeTrace(t, dir, "trace-2026-11-16.jsonl", statusTraceLine("2026-11-16T10:00:00Z", "claude-code", "hook.in", "ok"))
		}, all},
		{"empty trace", func(*testing.T, string) {}, all},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.write(t, dir)
			db := statusHistoryStore(t, dir)
			indexed := readStatusHookHistory(db, statusTestNow, tc.since)
			forceStatusHookScan(t)
			walked := readStatusHookHistory(db, statusTestNow, tc.since)
			if !sameStatusHistory(indexed, walked) {
				t.Fatalf("index = %+v\nwalk  = %+v", indexed, walked)
			}
			if len(indexed.Unknown) != 0 {
				t.Fatalf("unknown = %v on a complete store", indexed.Unknown)
			}
		})
	}
}

func writeTrace(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// With the index ready, status reads no trace row: a provider never observed
// is settled from the index however long the trace is, where the walk read
// the whole trace (and, past its budget, had to answer unknown).
func TestStatusHookHistoryReadsNoTraceRowWithTheIndex(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	b.WriteString(statusTraceLine("2026-11-16T10:00:00Z", "codex", "hook.in", "ok"))
	for range 2000 {
		b.WriteString(statusTraceLine("2026-11-16T11:00:00Z", "codex", "hook.in", "parse_error"))
	}
	writeTrace(t, dir, "trace-2026-11-16.jsonl", b.String())
	db := statusHistoryStore(t, dir)
	prev := statusHistoryBytes
	statusHistoryBytes = 1
	t.Cleanup(func() { statusHistoryBytes = prev })
	since := map[string]time.Time{"claude-code": {}, "codex": {}}
	got := readStatusHookHistory(db, statusTestNow, since)
	if len(got.Unknown) != 0 || got.Records["codex"].TS.Format(time.RFC3339) != "2026-11-16T10:00:00Z" {
		t.Fatalf("history = %+v", got)
	}
	if _, found := got.Records["claude-code"]; found {
		t.Fatalf("claude-code = %+v, want none", got.Records["claude-code"])
	}
	forceStatusHookScan(t)
	if got := readStatusHookHistory(db, statusTestNow, since); !got.Unknown["claude-code"] {
		t.Fatalf("the walk past its budget = %+v, want claude-code unknown", got)
	}
}

// While the index is backfilled, the walk that stands in for it is bounded in
// time: past it, every provider not yet settled is unknown, never absent.
func TestStatusHookWalkIsBoundedInTime(t *testing.T) {
	dir := t.TempDir()
	writeTrace(t, dir, "trace-2026-11-16.jsonl", statusTraceLine("2026-11-16T10:00:00Z", "codex", "hook.in", "ok"))
	db := statusHistoryStore(t, dir)
	forceStatusHookScan(t)
	prev := statusHistoryTime
	statusHistoryTime = -time.Second
	t.Cleanup(func() { statusHistoryTime = prev })
	got := readStatusHookHistory(db, statusTestNow, map[string]time.Time{"claude-code": {}, "codex": {}})
	if !got.Unknown["claude-code"] || !got.Unknown["codex"] || len(got.Records) != 0 {
		t.Fatalf("history past the walk's time = %+v", got)
	}
	statusHistoryTime = prev
	if got := readStatusHookHistory(db, statusTestNow, map[string]time.Time{"codex": {}}); got.Unknown["codex"] || got.Records["codex"].TS.IsZero() {
		t.Fatalf("history within the walk's time = %+v", got)
	}
}

// A store whose trace ingest is incomplete cannot say a provider was never
// observed, from the index either.
func TestStatusHookIndexNeedsACompleteTrace(t *testing.T) {
	dir := t.TempDir()
	writeTrace(t, dir, "trace-2026-11-16.jsonl", statusTraceLine("2026-11-16T10:00:00Z", "codex", "hook.in", "ok"))
	home := t.TempDir()
	db, err := readindex.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Ingest(readindex.Sources{TraceDir: dir}, statusTestNow); err != nil {
		t.Fatal(err)
	}
	db.Close()
	// A handle that has not ingested and loaded no readiness claims nothing
	// about a provider it found no observation for.
	db, err = readindex.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	got := readStatusHookHistory(db, statusTestNow, map[string]time.Time{"claude-code": {}, "codex": {}})
	if !got.Unknown["claude-code"] || got.Unknown["codex"] || got.Records["codex"].TS.IsZero() {
		t.Fatalf("history = %+v", got)
	}
}
