package readindex

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The index keeps what a hold records about itself, so the numbers and the
// records behind them are the same after ingestion.
func TestTimelineCountsDecisionsFromTheIndex(t *testing.T) {
	f := newFixture(t)
	digest := strings.Repeat("a", 32)
	row := func(stage, call string, offset time.Duration) trace.Record {
		r := decisionTestRow(stage, "PreToolUse", timelineTestScope, "thread", call, "inv-"+call, testNow.Add(offset))
		r.Activity.Tool, r.Correlation.TurnID = "Bash", "turn"
		return r
	}
	check := row(trace.StagePerCall, "call-held", 0)
	check.Outcome, check.Detail = "catalyst", map[string]any{"verdict": "DENY", "action_digest": digest}
	check.Activity.Hold = &trace.HoldEvidence{Action: digest}
	hold := row("activity.governance", "call-held", time.Second)
	hold.Activity.Governance = &trace.GovernanceEvidence{Source: "catalyst", Verdict: "deny", Applied: "deny", Emitted: true, Refused: true, WriteState: "complete"}
	hold.Activity.Execution = "prevented"
	hold.Activity.Hold = &trace.HoldEvidence{Action: digest, Asked: trace.AskedDeveloper}
	other := row("activity.governance", "call-other", time.Minute)
	other.Activity.Governance = &trace.GovernanceEvidence{Source: "catalyst", Verdict: "allow", WriteState: "not_rendered"}
	appendDecisionRows(t, filepath.Join(f.src.TraceDir, "trace-decisions.jsonl"), check, hold, other)
	f.ingest(t)
	for outcome, want := range map[string]int{"": 2, timeline.OutcomeAsked: 1, timeline.OutcomeStopped: 1, timeline.OutcomeCorrected: 0} {
		_, got, err := f.db.ReadTimeline(t.Context(), f.src.TraceDir, timelineTestScope, "", timeline.Filters{Outcome: outcome}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		d := got.Session.Decisions
		if d == nil || d.Questions == nil || *d.Questions != 1 || d.Stopped == nil || *d.Stopped != 1 || d.Corrected != nil {
			t.Fatalf("%q: decisions = %+v", outcome, d)
		}
		if len(got.Items) != want {
			t.Errorf("%q: %d records, want %d", outcome, len(got.Items), want)
		}
	}
}
