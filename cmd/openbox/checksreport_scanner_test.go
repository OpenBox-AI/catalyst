package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestChecksReportScannerCoverage(t *testing.T) {
	home := todayHome(t)
	dir := t.TempDir()
	t.Setenv(trace.EnvDir, dir)
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir, Proc: "hook", Now: func() time.Time {
		return todayNow.Add(-time.Hour)
	}}))

	ref := strings.Repeat("a", 32)
	pending := strings.Repeat("b", 32)
	orphan := strings.Repeat("c", 32)
	emit := func(session, id, claim, version, checkpoint, admission, state string) {
		detail := map[string]any{
			"occurrence_id": id, "check": "safety", "rule": "openbox.scanner.coverage",
			"checkpoint": checkpoint, "rule_version": version, "coverage_ref": claim,
			"admission": admission, "coverage_state": state,
		}
		if checkpoint == "post_tool" {
			detail["coverage"] = "pending"
		}
		trace.Emit(trace.Record{Provider: "codex", SessionID: session, Stage: constraints.StageCheckOccurrence, Detail: detail})
	}
	settle := func(session, claim, version, state string) {
		emit(session, claim, claim, version, "scanner_settlement", "", state)
	}
	settle("fixture-first", ref, "rules-a", "completed")
	settle("fixture-first", ref, "rules-a", "completed")
	emit("fixture-first", "hook-1", ref, "rules-a", "post_tool", "queued", "pending")
	emit("fixture-first", "hook-1", ref, "rules-a", "post_tool", "queued", "pending")
	emit("fixture-first", "hook-2", ref, "rules-a", "post_tool", "duplicate", "pending")
	emit("fixture-first", "hook-3", pending, "rules-a", "post_tool", "queued", "pending")
	emit("fixture-second", "hook-4", ref, "rules-a", "post_tool", "queued", "pending")
	emit("fixture-first", "hook-5", ref, "rules-b", "post_tool", "queued", "pending")
	emit("fixture-first", "hook-6", "", "", "post_tool", "", "")
	emit("fixture-first", "hook-7", "", "", "post_tool", "unavailable", "unavailable")
	settle("fixture-first", orphan, "rules-a", "failed")
	emit("fixture-first", "hook-8", ref, "rules-c", "post_tool", "queued", "pending")
	settle("fixture-first", ref, "rules-c", "partial")
	emit("fixture-first", "hook-9", ref, "rules-d", "post_tool", "queued", "pending")
	settle("fixture-first", ref, "rules-d", "failed")
	emit("fixture-first", "hook-10", ref, "rules-e", "post_tool", "queued", "pending")
	settle("fixture-first", ref, "rules-e", "failed")
	settle("fixture-first", ref, "rules-e", "completed")
	code, out, errOut := checksRun(t, home, "--json")
	if code != exitOK {
		t.Fatalf("report exit %d: %s", code, errOut)
	}

	var got struct {
		Scanner *struct {
			HookObservations        int            `json:"hook_observations"`
			LegacyPendingUnresolved int            `json:"legacy_pending_unresolved"`
			ReferencedClaims        int            `json:"referenced_claims"`
			Unlinked                int            `json:"unlinked_settlements"`
			Admissions              map[string]int `json:"admissions"`
			Outcomes                map[string]int `json:"outcomes"`
		} `json:"scanner_coverage"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.Scanner == nil {
		t.Fatal("missing scanner coverage report")
	}
	s := got.Scanner
	if s.HookObservations != 10 || s.LegacyPendingUnresolved != 1 || s.ReferencedClaims != 7 || s.Unlinked != 1 ||
		s.Admissions["queued"] != 7 || s.Admissions["duplicate"] != 1 || s.Admissions["unavailable"] != 1 ||

		s.Outcomes["complete"] != 1 || s.Outcomes["unresolved"] != 4 ||
		s.Outcomes["incomplete"] != 1 || s.Outcomes["failed"] != 1 {
		t.Fatalf("unexpected scanner coverage: %+v", s)
	}
	code, out, errOut = checksRun(t, home)
	if code != exitOK || !strings.Contains(out, "Scanner coverage") || !strings.Contains(out, "1 complete") {
		t.Fatalf("text exit %d, stdout=%q stderr=%q", code, out, errOut)
	}
}
