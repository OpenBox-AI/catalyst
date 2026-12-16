package atr

import "sort"

// Coverage states describe candidate routes for one effective rule.
const (
	CoverageLive       = "live"
	CoverageScanOnly   = "scan_only"
	CoverageNotCovered = "not_covered"
	CoverageEngineGap  = "engine_gap"
)

const checkpointMCPToolCall = "mcp_tool_call"

// CoverageRow is one effective rule's candidate coverage.
type CoverageRow struct {
	RuleID      string   `json:"rule_id"`
	Status      string   `json:"status"`
	Checkpoints []string `json:"checkpoints"`
	Mode        string   `json:"mode"`
	Reason      string   `json:"reason,omitempty"`
}

// CoverageSummary counts the rows per state for the corpus shown.
type CoverageSummary struct {
	CorpusVersion string        `json:"corpus_version"`
	Effective     int           `json:"effective"`
	Live          int           `json:"live"`
	ScanOnly      int           `json:"scan_only"`
	NotCovered    int           `json:"not_covered"`
	EngineGap     int           `json:"engine_gap"`
	Rows          []CoverageRow `json:"rows"`
}

// CoverageMatrix describes checkpoints that can supply at least one of a
// rule's fields. Compound conditions and runtime evidence still govern matches.
func CoverageMatrix(c *Corpus) CoverageSummary {
	e := New(c, Options{})
	s := CoverageSummary{CorpusVersion: e.CorpusVersion()}
	const sample = "sample field"
	routes := []struct {
		checkpoint string
		event      Event
	}{
		{CheckpointAIRequest, Event{Type: EventLLMInput, Content: sample}},
		{CheckpointToolCall, Event{Type: EventToolCall, Content: sample,
			Fields: map[string]string{"tool_name": sample, "tool_input": sample}}},
		{checkpointMCPToolCall, Event{Type: EventMCPExchange, Content: sample,
			Fields: map[string]string{"tool_name": sample, "tool_input": sample}}},
		{CheckpointToolResult, Event{Type: EventToolResponse, Content: sample,
			Fields: map[string]string{"tool_name": sample, "tool_response": sample}}},
	}
	for _, r := range e.rules {
		if !e.evaluates(r, evalScope{}) {
			continue
		}
		s.Effective++
		row := CoverageRow{RuleID: r.ID, Status: CoverageNotCovered, Mode: "none", Checkpoints: []string{}}
		switch {
		case r.Method == "trace" || r.Method == "behavioral":
			row.Reason = "this evaluator does not receive " + r.Method + " evidence"
		case r.Method == "semantic" && !r.SemanticFallbackPattern:
			row.Reason = "semantic rule without a synchronous pattern fallback"
		case r.gap || r.EngineGap:
			row.Status, row.Reason = CoverageEngineGap, "a pattern is unavailable in this engine"
		default:
			for _, route := range routes {
				if e.admits(r.Rule, route.event) && coverageFields(r.Rule, route.event) {
					row.Checkpoints = append(row.Checkpoints, route.checkpoint)
				}
			}
			if len(row.Checkpoints) > 0 {
				row.Status, row.Mode = CoverageLive, "evaluate"
			} else if r.ScanTarget == "skill" || r.ScanTarget == "both" || !skillGateAlwaysRejects(r) {
				row.Status, row.Mode, row.Checkpoints = CoverageScanOnly, "scan", []string{CheckpointInventory}
			} else {
				row.Reason = "no checkpoint supplies the rule fields"
			}
		}
		switch row.Status {
		case CoverageLive:
			s.Live++
		case CoverageScanOnly:
			s.ScanOnly++
		case CoverageNotCovered:
			s.NotCovered++
		case CoverageEngineGap:
			s.EngineGap++
		}
		s.Rows = append(s.Rows, row)
	}
	sort.Slice(s.Rows, func(i, j int) bool { return s.Rows[i].RuleID < s.Rows[j].RuleID })
	return s
}

func coverageFields(r *Rule, event Event) bool {
	if r.Method == "signature" {
		return true
	}
	for _, condition := range r.Conditions {
		if condition.Field == "" || resolveField(condition.Field, event) != "" {
			return true
		}
	}
	return false
}
