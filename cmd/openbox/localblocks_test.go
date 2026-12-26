package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Every list that says how much was blocked says the same number: an action
// Catalyst refused counts once, whether or not a safety finding or the goal
// history names it too, and a warned, unfinished or handled call never counts.
func TestCatalystBlocksAreCountedOnceEverywhere(t *testing.T) {
	home := todayHome(t)
	todayBusyDay(t, home) // two rule blocks and one blocked safety finding
	statusSeams(t)
	traceDir := t.TempDir()
	t.Setenv(trace.EnvDir, traceDir)
	at := statusNow().UTC().Add(-time.Hour)
	ref := "sref1_" + strings.Repeat("a", 64)

	var log bytes.Buffer
	refuse := func(invocation, source, writeState string, at time.Time) {
		t.Helper()
		r := trace.ActivityRecord("tool", "hook", at)
		r.TS, r.Stage, r.Provider, r.SessionID, r.SessionRef = at, "activity.governance", "claude-code", "sess-1", ref
		r.HookInvocationID, r.Activity.Tool, r.Activity.Execution = invocation, "Bash", "prevented"
		r.Activity.Governance = &trace.GovernanceEvidence{Verdict: "deny", Source: source, Applied: "deny",
			Emitted: true, Refused: true, WriteState: writeState}
		if err := json.NewEncoder(&log).Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	refuse("inv-rule", "local_constraints", "complete", at)
	refuse("inv-rule", "local_constraints", "complete", at) // a second row of one action
	refuse("inv-ask", "catalyst", "complete", at.Add(time.Minute))
	refuse("inv-goal", "local_constraints", "complete", at.Add(2*time.Minute))
	refuse("inv-finding", "catalyst", "complete", at.Add(3*time.Minute))
	refuse("inv-torn", "catalyst", "partial", at.Add(4*time.Minute))
	refuse("inv-core", "core", "complete", at.Add(5*time.Minute)) // also in the enforcement sink
	refuse("inv-old", "catalyst", "complete", at.AddDate(0, 0, -2))
	if err := os.WriteFile(filepath.Join(traceDir, "trace-blocks.jsonl"), log.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	recs := todaySeed(t, home, todaySeedFinding{ref: "sess-1", rule: "dangerous_commands/curl-pipe-shell", category: "excessive-autonomy",
		severity: "high", outcome: "blocked", tool: "Bash", at: at.Add(3 * time.Minute), invocation: "inv-finding"})
	if len(recs) != 1 {
		t.Fatalf("seeded %d findings", len(recs))
	}
	if err := intervention.Append(home, intervention.Entry{ID: "goal-block", At: at.Add(2 * time.Minute), SessionID: "sess-1", SessionRef: ref,
		Provider: "claude-code", Cause: "drift", Outcome: intervention.Blocked, GoalRevision: 1, InvocationID: "inv-goal"}); err != nil {
		t.Fatal(err)
	}

	db := testStore(t, home, statusNow())
	// 3 from the busy day, the finding, and the rule, ask and goal refusals.
	const want = 7
	v, err := buildToday(home, statusNow(), db, pageReq{Number: 1, AsOf: statusNow()}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if v.BlockedPage.Total != want {
		t.Errorf("today lists %d blocks, want %d: %+v", v.BlockedPage.Total, want, v.Blocked)
	}
	if got := statusDoc(t)["counts"].(map[string]any)["blocked_today"]; got != float64(want) {
		t.Errorf("status blocked_today = %v, want %d", got, want)
	}
	bySession, err := blocksBySession(at.Add(-12*time.Hour), statusNow(), db)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for session, n := range bySession {
		if session != "sess-old" {
			total += n
		}
	}
	if total != want {
		t.Errorf("sessions count %d blocks, want %d: %v", total, want, bySession)
	}
	blocks, err := db.LocalBlocks(at.Add(-time.Hour), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	history, _ := readAlignment(statusNow(), db)
	_, summary := groupActivity(withLocalBlocks(history, blocks), nil, at.Add(-time.Hour), statusNow(), "")
	if summary.Blocked != 4 { // the four Catalyst refusals, the goal one once
		t.Errorf("activity blocked = %d, want 4", summary.Blocked)
	}
}
