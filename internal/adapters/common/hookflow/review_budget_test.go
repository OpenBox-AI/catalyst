package hookflow

import (
	"fmt"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// bigReviewState has a goal far over the render budget and 30 flagged files
// with long paths.
func bigReviewState() constraints.State {
	s := constraints.State{}
	constraints.SetGoal(&s, strings.Repeat("goal \"words\" ", 2000))
	for i := range 30 {
		s.Run.Flagged = append(s.Run.Flagged, constraints.FlaggedChange{Path: fmt.Sprintf("src/%s/f%02d.ts", strings.Repeat("d", 190), i),
			Kind: constraints.SignalOutsideArea, Reason: strings.Repeat("r", 300)})
	}
	return s
}

// A smaller budget drops the goal block's tail first, then flagged lines
// (counted in the closing line), and always keeps the instruction whole.
func TestReviewSummaryWithinASmallBudgetKeepsTheInstruction(t *testing.T) {
	for _, budget := range []int{7000, 3000, 900} {
		got := reviewSummaryWithin(bigReviewState(), budget)
		if len(got) > budget || !strings.HasSuffix(got, "\n"+ReviewInstruction) {
			t.Fatalf("budget %d: %d bytes, instruction kept %t:\n%s", budget, len(got), strings.HasSuffix(got, ReviewInstruction), got)
		}
		if !strings.Contains(got, reviewHeading) || !strings.Contains(got, "more flagged changes.") {
			t.Fatalf("budget %d: heading or count missing:\n%s", budget, got)
		}
	}
	if got := reviewSummaryWithin(bigReviewState(), 7000); strings.Count(got, "\n- ") == 0 {
		t.Fatalf("a 7000-byte budget kept no flagged line:\n%s", got)
	}
}

// With a line cap, the written Stop line (JSON and newline) stays under it,
// however much escaping the text needs, and still ends with the
// instruction.
func TestStopReviewLineStaysUnderTheCap(t *testing.T) {
	_, scope := driftSession(t, "review-cap", devconfig.LocalActionBlock)
	big := bigReviewState()
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		constraints.SetGoal(s, big.EffectiveGoal().Text)
		s.Run.Flagged = big.Run.Flagged
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const limit = 8 << 10
	wrote, out := stopEvent(t, StopEvent{Scope: scope, Hook: "Stop", MaxLineBytes: limit})
	if !wrote || len(out) >= limit {
		t.Fatalf("wrote %t, %d bytes, want under %d", wrote, len(out), limit)
	}
	if reason := blockReason(t, out); !strings.HasSuffix(reason, ReviewInstruction) {
		t.Fatalf("the instruction was cut:\n%s", reason)
	}
}
