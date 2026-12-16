package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// enforcementSink isolates a home whose enforcement sink is a fresh file and
// returns its path. Doctor reads the sink through the store under that home.
func enforcementSink(t *testing.T) string {
	t.Helper()
	isolateHome(t)
	path := filepath.Join(t.TempDir(), "enf.jsonl")
	t.Setenv(devconfig.EnvEnforcementFile, path)
	return path
}

// sinkTS is a record time inside the store's retention window, n seconds
// into a recent minute.
func sinkTS(n int) string {
	return time.Now().UTC().Add(-time.Hour).Truncate(time.Minute).Add(time.Duration(n) * time.Second).Format(time.RFC3339)
}

func writeEnforcementLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// breakStore puts a file where the store's folder goes, so it cannot open.
func breakStore(t *testing.T) {
	t.Helper()
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(devconfig.StoreDir(home)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(devconfig.StoreDir(home), []byte("not a folder"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestLastDecisionSummary_NoneRecorded: no sink -> "(none recorded)".
func TestLastDecisionSummary_NoneRecorded(t *testing.T) {
	enforcementSink(t)
	if got := lastDecisionSummary(); got != "(none recorded)" {
		t.Errorf("lastDecisionSummary() = %q, want %q", got, "(none recorded)")
	}
}

// A line that does not decode never reaches the store, so it is no decision;
// "(unreadable)" is kept for a store that cannot be read.
func TestLastDecisionSummary_Unreadable(t *testing.T) {
	path := enforcementSink(t)
	writeEnforcementLines(t, path, "{not json")
	if got := lastDecisionSummary(); got != "(none recorded)" {
		t.Errorf("corrupt line: lastDecisionSummary() = %q, want %q", got, "(none recorded)")
	}
	breakStore(t)
	if got := lastDecisionSummary(); got != "(unreadable)" {
		t.Errorf("unreadable store: lastDecisionSummary() = %q, want %q", got, "(unreadable)")
	}
}

// TestLastDecisionSummary_Golden pins the printed line (policy_id present /
// absent, both formats).
func TestLastDecisionSummary_Golden(t *testing.T) {
	path := enforcementSink(t)
	writeEnforcementLines(t, path,
		fmt.Sprintf(`{"session_id":"s1","verdict":"allow","ts":%q}`, sinkTS(0)),
		fmt.Sprintf(`{"session_id":"s2","verdict":"block","source":"evaluate","policy_id":"pol-9","ts":%q}`, sinkTS(1)),
	)
	want := "policy pol-9 (block via evaluate)"
	if got := lastDecisionSummary(); got != want {
		t.Errorf("lastDecisionSummary() = %q, want the golden %q", got, want)
	}

	writeEnforcementLines(t, path,
		fmt.Sprintf(`{"session_id":"s3","verdict":"halt","source":"session-halt","ts":%q}`, sinkTS(2)),
	)
	want2 := "halt via session-halt; NO policy decided this call"
	if got := lastDecisionSummary(); got != want2 {
		t.Errorf("lastDecisionSummary() (no policy_id) = %q, want the golden %q", got, want2)
	}
}

// The newest record wins however many come before it.
func TestLastDecisionSummary_ReadsTheNewestOfMany(t *testing.T) {
	path := enforcementSink(t)
	var sb strings.Builder
	for i := 0; i < 2000; i++ {
		sb.WriteString(fmt.Sprintf(`{"session_id":"noise","verdict":"allow","ts":%q}`, sinkTS(0)) + "\n")
	}
	sb.WriteString(fmt.Sprintf(`{"session_id":"last","verdict":"deny","source":"evaluate","policy_id":"final-pol","ts":%q}`, sinkTS(30)) + "\n")
	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	want := "policy final-pol (deny via evaluate)"
	if got := lastDecisionSummary(); got != want {
		t.Errorf("lastDecisionSummary() over a large sink = %q, want %q", got, want)
	}
}

// TestRecentConfigDenials_FiltersToolKind: only tool_kind=="config"
// lines are reported, most-recent policy/reason/timestamp surfaced, and a
// non-config sink (no config lines at all) reports none.
func TestRecentConfigDenials_FiltersToolKind(t *testing.T) {
	path := enforcementSink(t)
	writeEnforcementLines(t, path,
		fmt.Sprintf(`{"session_id":"s1","tool_kind":"shell","verdict":"block","applied_decision":"deny","ts":%q,"reason":"rm -rf blocked"}`, sinkTS(0)),
		fmt.Sprintf(`{"session_id":"s2","tool_kind":"config","verdict":"block","applied_decision":"block","policy_id":"cc-1","ts":%q,"reason":"unauthorized edit"}`, sinkTS(1)),
		fmt.Sprintf(`{"session_id":"s3","tool_kind":"prompt","verdict":"block","applied_decision":"block","ts":%q,"reason":"off scope"}`, sinkTS(2)),
		fmt.Sprintf(`{"session_id":"s4","tool_kind":"config","verdict":"halt","applied_decision":"halt","policy_id":"cc-2","ts":%q,"reason":"kill switch"}`, sinkTS(3)),
	)

	got, unreadable := recentConfigDenials(5)
	if unreadable {
		t.Fatal("a readable store must not report unreadable")
	}
	if len(got) != 2 {
		t.Fatalf("recentConfigDenials = %v, want exactly the 2 tool_kind==config lines", got)
	}
	joined := strings.Join(got, "\n")
	for _, want := range []string{"cc-1", "unauthorized edit", "cc-2", "kill switch"} {
		if !strings.Contains(joined, want) {
			t.Errorf("output missing %q: %q", want, joined)
		}
	}
	for _, mustNot := range []string{"rm -rf blocked", "off scope"} {
		if strings.Contains(joined, mustNot) {
			t.Errorf("output leaked a non-config record %q: %q", mustNot, joined)
		}
	}
	if !strings.HasPrefix(got[0], sinkTS(3)) {
		t.Errorf("most recent first: got %q first", got[0])
	}
}

// TestRecentConfigDenials_SkipsAllowedChanges: a config change the gate let
// proceed is recorded too (verdict ALLOW, no applied_decision), and must not
// be reported as a denial.
func TestRecentConfigDenials_SkipsAllowedChanges(t *testing.T) {
	path := enforcementSink(t)
	writeEnforcementLines(t, path,
		fmt.Sprintf(`{"session_id":"s1","tool_kind":"config","verdict":"block","applied_decision":"block","policy_id":"cc-1","ts":%q,"reason":"unauthorized edit"}`, sinkTS(1)),
		fmt.Sprintf(`{"session_id":"s2","tool_kind":"config","verdict":"ALLOW","would_block":false,"source":"evaluate","policy_id":"00000000-0000-0000-0000-000000000000","ts":%q}`, sinkTS(2)),
	)

	got, unreadable := recentConfigDenials(5)
	if unreadable {
		t.Fatal("a readable store must not report unreadable")
	}
	if len(got) != 1 || !strings.Contains(got[0], "cc-1") {
		t.Fatalf("recentConfigDenials = %v, want only the blocked change", got)
	}
}

// TestRecentConfigDenials_StopsAtN: with more than N config denials present,
// only the most recent N are returned.
func TestRecentConfigDenials_StopsAtN(t *testing.T) {
	path := enforcementSink(t)
	var lines []string
	for i := 1; i <= 8; i++ {
		lines = append(lines, fmt.Sprintf(`{"session_id":"s","tool_kind":"config","applied_decision":"block","policy_id":"p%d","ts":%q,"reason":"r%d"}`, i, sinkTS(i), i))
	}
	writeEnforcementLines(t, path, lines...)

	got, unreadable := recentConfigDenials(5)
	if unreadable {
		t.Fatal("unexpected unreadable")
	}
	if len(got) != 5 {
		t.Fatalf("recentConfigDenials(5) returned %d lines, want 5", len(got))
	}
	// Most recent (p8) must be present; the oldest (p1..p3) must not be.
	joined := strings.Join(got, "\n")
	if !strings.Contains(joined, "p8") {
		t.Errorf("missing the most recent denial p8: %q", joined)
	}
	for _, old := range []string{"p1", "p2", "p3"} {
		if strings.Contains(joined, old) {
			t.Errorf("stopped-at-N leaked an older-than-N denial %q: %q", old, joined)
		}
	}
}

// TestRecentConfigDenials_NoneRecorded: an absent sink, a sink with no
// config lines and a sink of corrupt lines all report zero denials,
// unreadable=false (the "none recorded" case).
func TestRecentConfigDenials_NoneRecorded(t *testing.T) {
	path := enforcementSink(t)
	got, unreadable := recentConfigDenials(5)
	if len(got) != 0 || unreadable {
		t.Errorf("absent sink: got=%v unreadable=%t, want none/false", got, unreadable)
	}

	writeEnforcementLines(t, path, fmt.Sprintf(`{"session_id":"s","tool_kind":"shell","verdict":"allow","ts":%q}`, sinkTS(0)))
	got2, unreadable2 := recentConfigDenials(5)
	if len(got2) != 0 || unreadable2 {
		t.Errorf("no config lines present: got=%v unreadable=%t, want none/false", got2, unreadable2)
	}

	writeEnforcementLines(t, path, "{not json at all", "{also not json")
	got3, unreadable3 := recentConfigDenials(5)
	if len(got3) != 0 || unreadable3 {
		t.Errorf("corrupt lines, which never reach the store: got=%v unreadable=%t, want none/false", got3, unreadable3)
	}
}

// TestRecentConfigDenials_Unreadable: a store that cannot be read reports
// unreadable=true, the "(unreadable)" case.
func TestRecentConfigDenials_Unreadable(t *testing.T) {
	path := enforcementSink(t)
	writeEnforcementLines(t, path, fmt.Sprintf(`{"session_id":"s","tool_kind":"config","applied_decision":"block","policy_id":"p","ts":%q}`, sinkTS(0)))
	breakStore(t)
	got, unreadable := recentConfigDenials(5)
	if len(got) != 0 || !unreadable {
		t.Errorf("unreadable store: got=%v unreadable=%t, want none/true", got, unreadable)
	}
}

// TestDoctorReaders_AgreeOnSameSink: both doctor readers see the SAME
// underlying record.
func TestDoctorReaders_AgreeOnSameSink(t *testing.T) {
	path := enforcementSink(t)
	writeEnforcementLines(t, path,
		fmt.Sprintf(`{"session_id":"s1","tool_kind":"config","verdict":"block","applied_decision":"block","source":"evaluate","policy_id":"agree-pol","ts":%q,"reason":"agree reason"}`, sinkTS(0)),
	)

	summary := lastDecisionSummary()
	if !strings.Contains(summary, "agree-pol") {
		t.Errorf("lastDecisionSummary() = %q, want it to see the same record", summary)
	}
	denials, unreadable := recentConfigDenials(5)
	if unreadable || len(denials) != 1 || !strings.Contains(denials[0], "agree-pol") {
		t.Errorf("recentConfigDenials = %v (unreadable=%t), want the same record", denials, unreadable)
	}
}
