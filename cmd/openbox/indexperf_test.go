package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// perfHistory writes sessions x perSession findings and enforcements lines,
// spread evenly over [from, to). tag keeps refs and fingerprints distinct
// between calls.
func perfHistory(t *testing.T, home, tag string, sessions, perSession, enforcements int, from, to time.Time) {
	t.Helper()
	span := to.Sub(from)
	total := sessions * perSession
	n := 0
	for s := range sessions {
		ref := fmt.Sprintf("perf-%s-%03d", tag, s)
		recs := make([]store.Record, 0, perSession)
		for i := range perSession {
			at := from.Add(span * time.Duration(n) / time.Duration(total))
			n++
			sum := sha256.Sum256([]byte(fmt.Sprintf("%s-%d", ref, i)))
			fp := hex.EncodeToString(sum[:])
			req := fp[:16]
			rule := "dangerous_commands/curl-pipe-shell"
			outcome := "blocked"
			if i%3 == 1 {
				outcome = "allowed_once"
			}
			recs = append(recs, store.Record{V: store.RecordVersion, TS: at, SessionRef: ref, Provider: "claude-code",
				RequestID: req, DedupeKey: store.DedupeKey(ref, rule, fp), Safety: map[string]any{
					"finding_id": store.FindingID(ref, "hook", rule, fp, req), "rule_id": rule,
					"corpus_version": "builtin-1", "category": "excessive-autonomy", "severity": "high",
					"checkpoint": "tool_call", "mode": "enforce", "outcome": outcome, "truncated": false,
					"source": "hook", "fingerprint": fp, "tool": "Bash"}})
		}
		if err := store.AppendAll(store.Dir(home), ref, recs); err != nil {
			t.Fatal(err)
		}
	}
	var b strings.Builder
	for i := range enforcements {
		at := from.Add(span * time.Duration(i) / time.Duration(enforcements))
		fmt.Fprintf(&b, `{"session_id":"perf-%s","tool_kind":"Write","verdict":"BLOCK","ts":%q,"findings":[{"finding_id":"pf-%s-%d","label":"no-backend","result":"violation","path":"a.ts"}]}`+"\n",
			tag, at.Format(time.RFC3339Nano), tag, i)
	}
	f, err := os.OpenFile(hookflow.DefaultEnforcementPath(), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(b.String()); err != nil {
		t.Fatal(err)
	}
}

// fastestStatus runs status --json runs times and returns the fastest run.
// The workload is the same every run, so the minimum is the sturdiest
// estimate: at ~30 ms a median of a few runs varies more than the 20% the
// flatness check allows.
func fastestStatus(t *testing.T, runs int) time.Duration {
	t.Helper()
	var ds []time.Duration
	for range runs {
		a, _, errb := testApp(nil)
		start := time.Now()
		if code := a.run([]string{"status", "--json"}); code != exitOK {
			t.Fatalf("status: exit %d; stderr=%s", code, errb)
		}
		ds = append(ds, time.Since(start))
	}
	return slices.Min(ds)
}

// TestIndexStatusStaysFlat shows status stays fast with a large history and
// does not slow down as history outside its 24 h window grows. Slow to seed,
// so it runs only with OPENBOX_PERF=1.
func TestIndexStatusStaysFlat(t *testing.T) {
	if os.Getenv("OPENBOX_PERF") != "1" {
		t.Skip("set OPENBOX_PERF=1 to run the timing test")
	}
	home := todayHome(t)
	t.Setenv(trace.EnvDir, filepath.Join(t.TempDir(), "trace"))
	statusSeams(t)
	day := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)

	perfHistory(t, home, "a", 200, 500, 20000, day, day.Add(18*time.Hour))
	fastestStatus(t, 1) // ingests
	m1 := fastestStatus(t, 15)

	perfHistory(t, home, "b", 200, 500, 20000, day.AddDate(0, 0, -6), day.AddDate(0, 0, -2))
	fastestStatus(t, 1) // ingests the older history
	m2 := fastestStatus(t, 15)

	t.Logf("m1=%v m2=%v", m1, m2)
	if m1 > 150*time.Millisecond {
		t.Errorf("warm status took %v with 100 000 findings, want under 150ms", m1)
	}
	if m2 > m1*12/10 {
		t.Errorf("status slowed from %v to %v as history outside its window grew, want under 20%%", m1, m2)
	}
}
