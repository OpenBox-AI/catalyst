package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

func TestAlignmentReviewParity(t *testing.T) {
	home := todayHome(t)
	c := parityClocks(t)[0]
	pinClocks(t, c)
	now := c.now
	scope := sessionstate.Scope{Provider: "claude-code", AgentID: "agent-1", Checkout: "/work/repo", SessionID: "sess-1"}
	const question = "D-1111111111111111"
	receipt := constraints.DriftReceipt{QuestionID: question, Form: constraints.DriftAckOnce, At: now.Add(-time.Minute), GoalRevision: 1}
	state, err := json.Marshal(map[string]any{"schema_version": sessionstate.SchemaVersion, "scope": scope, "updated_at": now,
		"state": constraints.State{SessionID: scope.SessionID, Drift: constraints.Drift{Receipts: []constraints.DriftReceipt{receipt}}}})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := constraints.SessionsDir(scope.Provider)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, scope.Key()+".json"), state, 0o600); err != nil {
		t.Fatal(err)
	}
	entry := func(id, outcome, q string, age time.Duration) {
		t.Helper()
		err := intervention.Append(home, intervention.Entry{ID: id, At: now.Add(-age), SessionID: scope.SessionID,
			Provider: scope.Provider, Cause: "drift", Outcome: outcome, QuestionID: q, GoalRevision: 1})
		if err != nil {
			t.Fatal(err)
		}
	}
	entry("block", intervention.Blocked, question, 2*time.Minute)
	entry("block", intervention.Blocked, question, 90*time.Second)
	entry("warn", intervention.Notify, "", 3*time.Minute)
	entry("retry", intervention.Retry, question, 30*time.Second)
	entry("last-week", intervention.Blocked, "", 6*24*time.Hour)
	entry("expired", intervention.Blocked, "", 8*24*time.Hour)

	today := []string{"today", "--json"}
	review := []string{"review", "--json", "--since", "30d"}
	sessions := []string{"session", "list", "--json"}
	_ = testStore(t, home, now)
	for _, args := range [][]string{today, review} {
		view := parityRun(t, c, append(append([]string(nil), args...), "--no-ingest"))
		if !strings.Contains(strings.ReplaceAll(view, " ", ""), `"resolved":1`) {
			t.Fatalf("no-ingest read lost the receipt projection: %s", view)
		}
	}
	if entries, err := intervention.Read(home, intervention.WindowStart(now, devconfig.RetentionWindow()), now, devconfig.RetentionWindow()); err != nil || len(entries) != 4 {
		t.Fatalf("no-ingest read wrote alignment history: %+v, %v", entries, err)
	}
	wants := []string{parityRun(t, c, today), parityRun(t, c, review), parityRun(t, c, sessions)}
	for i, checks := range [][]string{
		{`"blocked":1`, `"notified":1`, `"resolved":1`, `"retried":1`, `"recovery_ms":60000`},
		{`"blocked":2`, `"resolved":1`, intervention.WindowStart(now, devconfig.RetentionWindow()).Format(time.RFC3339)},
		{`"recent_blocks":1`},
	} {
		compact := strings.ReplaceAll(strings.ReplaceAll(wants[i], " ", ""), "\n", "")
		for _, check := range checks {
			if !strings.Contains(compact, check) {
				t.Fatalf("missing %q in %s", check, wants[i])
			}
		}
		if strings.Contains(compact, "action_key") || strings.Contains(compact, "expired") {
			t.Fatalf("view contains private or expired metadata: %s", wants[i])
		}
	}
	entries, err := intervention.Read(home, intervention.WindowStart(now, devconfig.RetentionWindow()), now, devconfig.RetentionWindow())
	if err != nil || len(entries) != 5 {
		t.Fatalf("expected one recovered receipt and no duplicate: %+v, %v", entries, err)
	}
	// The recovered receipt is in the store now; reading again projects
	// nothing twice and prints the same.
	for i, args := range [][]string{today, review, sessions} {
		if got := parityRun(t, c, args); got != wants[i] {
			t.Fatalf("%v differed on a second read\nwant %s\ngot %s", args, wants[i], got)
		}
	}
	if entries, err := intervention.Read(home, intervention.WindowStart(now, devconfig.RetentionWindow()), now, devconfig.RetentionWindow()); err != nil || len(entries) != 5 {
		t.Fatalf("a second read projected the receipt again: %+v, %v", entries, err)
	}
}

func TestAlignmentHistoryFollowsRetention(t *testing.T) {
	home := todayHome(t)
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	old := intervention.Entry{ID: "ten-days", At: now.Add(-10 * 24 * time.Hour), SessionID: "sess-1",
		Provider: "claude-code", Cause: "drift", Outcome: intervention.Blocked, GoalRevision: 1}
	if err := intervention.Append(home, old); err != nil {
		t.Fatal(err)
	}
	if err := devconfig.SetRetentionDays(30); err != nil {
		t.Fatal(err)
	}
	db := testStore(t, home, now)
	if history, gap := readAlignment(now, db); gap || len(history) != 1 || history[0].ID != old.ID {
		t.Fatalf("30-day window: %+v (gap %t), want the 10-day-old entry", history, gap)
	}
	if err := devconfig.SetRetentionDays(devconfig.DefaultRetentionDays); err != nil {
		t.Fatal(err)
	}
	if history, gap := readAlignment(now, db); gap || len(history) != 0 {
		t.Fatalf("default window: %+v (gap %t), want the 10-day-old entry expired", history, gap)
	}
}

// A store whose last ingest did not read every alignment file cannot say
// which entries exist, so the history is a gap and nothing is projected.
func TestAlignmentGapProjectsNothing(t *testing.T) {
	home := todayHome(t)
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	db, err := readindex.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	history, gap := reconcileAlignment(home, now, db)
	if !gap || len(history) != 0 {
		t.Fatalf("never-ingested store: %+v (gap %t), want a gap", history, gap)
	}
	if _, err := os.Stat(intervention.Dir(home)); !os.IsNotExist(err) {
		t.Fatalf("a gap projected entries into the alignment history: %v", err)
	}
}
