package systemscan

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSystemScanDomainContractManifest(t *testing.T) {
	for _, tc := range []struct {
		kind ArtifactKind
		want EvaluatorKind
	}{
		{HookCommand, ToolCall}, {MCPLaunchCommand, ToolCall}, {Skill, InventorySkill},
		{Instruction, AIRequestInput}, {MCPToolDefinition, ToolDefinition}, {"unknown", ""},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			if got := tc.kind.evaluator(); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
	t.Run("defaults", func(t *testing.T) {
		want := Limits{100, 2000, 5000, 4 << 20, 16 << 20, 64 << 10, 64 << 20, 1000, 1000, 16 << 20, 30 * time.Second, 2 * time.Second}
		if got := DefaultLimits(); got != want || !got.valid() {
			t.Fatalf("invalid defaults: %+v", got)
		}
	})
	t.Run("private artifact", func(t *testing.T) {
		raw, err := json.Marshal(artifact{content: "PRIVATE_SENTINEL"})
		if err != nil || strings.Contains(string(raw), "PRIVATE_SENTINEL") {
			t.Fatalf("private bytes escaped: %s (%v)", raw, err)
		}
	})
	t.Run("outcome", func(t *testing.T) {
		for _, tc := range []struct {
			skips, truncated, unavailable, omitted, strings int
			want                                            string
		}{
			{0, 0, 0, 0, 0, "complete"}, {1, 0, 0, 0, 0, "partial"}, {0, 1, 0, 0, 0, "partial"},
			{0, 0, 1, 0, 0, "partial"}, {0, 0, 0, 1, 0, "partial"}, {0, 0, 0, 0, 1, "partial"},
		} {
			r := Result{Summary: Summary{Skipped: tc.skips, Truncated: tc.truncated, Unavailable: tc.unavailable, FindingsOmitted: tc.omitted, StringsTruncated: tc.strings}}
			r.setOutcome()
			if r.Outcome != tc.want {
				t.Fatalf("%+v: %s", tc, r.Outcome)
			}
		}
	})
}

func TestSeveritySummarySurvivesDetailOmissionAndRejectsUnknownValues(t *testing.T) {
	empty := Result{}
	if err := empty.ensureSeveritySummary(); err != nil || empty.Summary.SeverityCounts == nil || empty.Summary.MaxSeverity != "" {
		t.Fatalf("empty severity summary = %+v, %v", empty.Summary, err)
	}
	r := Result{}
	for _, severity := range []Severity{Low, High, Medium, High} {
		if !r.recordSeverity(severity) {
			t.Fatalf("known severity %q rejected", severity)
		}
	}
	if r.Summary.MaxSeverity != High || r.Summary.SeverityCounts[High] != 2 || r.Summary.SeverityCounts[Low] != 1 {
		t.Fatalf("severity summary = %+v", r.Summary)
	}
	r.Findings = []Finding{{Severity: Low}}
	r.Summary.Findings = 4
	r.Summary.FindingsOmitted = 3
	if r.Summary.MaxSeverity != High {
		t.Fatalf("omitting the high detail changed max severity: %+v", r.Summary)
	}
	for _, unknown := range []Severity{"", "urgent", "HIGH"} {
		if r.recordSeverity(unknown) {
			t.Fatalf("unknown severity %q was accepted", unknown)
		}
	}
	if r.Summary.UnknownSeverities != 3 {
		t.Fatalf("unknown severity was accepted: %+v", r.Summary)
	}
	r.setOutcome()
	if r.Outcome != "partial" {
		t.Fatalf("unknown severity did not mark the report partial: %+v", r)
	}

	badKey := Result{Summary: Summary{Findings: 1, SeverityCounts: map[Severity]int{"urgent": 1}, MaxSeverity: High}}
	if err := badKey.ensureSeveritySummary(); err == nil {
		t.Fatal("unknown summary severity key accepted")
	}
	badMax := Result{Summary: Summary{Findings: 1, SeverityCounts: map[Severity]int{High: 1}, MaxSeverity: Low}}
	if err := badMax.ensureSeveritySummary(); err == nil {
		t.Fatal("inconsistent maximum severity accepted")
	}
}
