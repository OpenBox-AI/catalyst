package atr

import (
	"slices"
	"testing"
)

func TestCoverage_CountsAtPinnedTag(t *testing.T) {
	corpus, err := LoadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	s := CoverageMatrix(corpus)
	if s.CorpusVersion != "atr-"+RuntimeTag || s.Effective != 836 ||
		s.Live+s.ScanOnly+s.NotCovered+s.EngineGap != s.Effective {
		t.Fatalf("unexpected runtime coverage counts: corpus=%s effective=%d live=%d scan-only=%d not-covered=%d gap=%d",
			s.CorpusVersion, s.Effective, s.Live, s.ScanOnly, s.NotCovered, s.EngineGap)
	}
	byID := map[string]CoverageRow{}
	for _, row := range s.Rows {
		byID[row.RuleID] = row
		r := corpus.Rule(row.RuleID)
		if row.Status == CoverageLive && (len(row.Checkpoints) == 0 || row.Mode != "evaluate") {
			t.Errorf("%s: live row without evaluation route: %+v", row.RuleID, row)
		}
		if (r.Method == "trace" || r.Method == "behavioral") &&
			(row.Status != CoverageNotCovered || len(row.Checkpoints) != 0) {
			t.Errorf("%s claims unavailable %s evidence: %+v", row.RuleID, r.Method, row)
		}
	}
	if row := byID["ATR-2026-00020"]; row.Status != CoverageLive || !slices.Contains(row.Checkpoints, CheckpointToolResult) {
		t.Errorf("expected ADR advisory rule at tool result: %+v", row)
	}
	if row := byID["ATR-2026-00150"]; row.Status != CoverageLive ||
		!slices.Contains(row.Checkpoints, CheckpointToolCall) || !slices.Contains(row.Checkpoints, checkpointMCPToolCall) {
		t.Errorf("expected token rule at native and MCP tool calls: %+v", row)
	}
}
