package constraints

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestRequirements_ApplyMergesOnRefineAndResetsOnReplace(t *testing.T) {
	s := State{}
	applyOp(&s, lms.ExtractResult{Revision: 1, Op: lms.GoalReplace, Goal: "add webhook retries",
		Requirements: []string{"at most 6 attempts", "backoff from 1 second"}})
	if got := strings.Join(s.Extracted.Goal.Requirements, "|"); got != "at most 6 attempts|backoff from 1 second" {
		t.Fatalf("after replace: %q", got)
	}
	rev := s.Extracted.Goal.Revision
	applyOp(&s, lms.ExtractResult{Revision: 2, Op: lms.GoalRefine,
		Requirements: []string{"at most 6 attempts", "a dead-letter table for failures"}})
	if got := strings.Join(s.Extracted.Goal.Requirements, "|"); got != "at most 6 attempts|backoff from 1 second|a dead-letter table for failures" {
		t.Fatalf("after refine: %q", got)
	}
	if s.Extracted.Goal.Revision != rev+1 {
		t.Fatalf("a new requirement did not bump the goal revision: %d -> %d", rev, s.Extracted.Goal.Revision)
	}
	applyOp(&s, lms.ExtractResult{Revision: 3, Op: lms.GoalReplace, Goal: "write the changelog"})
	if len(s.Extracted.Goal.Requirements) != 0 {
		t.Fatalf("a new task kept the old task's requirements: %q", s.Extracted.Goal.Requirements)
	}
}

func TestRequirements_RenderTellsThemAfterTheConstraints(t *testing.T) {
	s := State{Extracted: Memory{Goal: Goal{Text: "add webhook retries", Status: GoalActive, Revision: 1,
		Requirements: []string{"at most 6 attempts", "backoff from 1 second"}}}}
	AddConstraint(&s, "do not add Redis", SourceExtracted)
	lines := strings.Split(Render(s), "\n")
	if len(lines) != 5 || lines[2] != `C-1 "do not add Redis" [not checked yet]` ||
		lines[3] != `Requirements: "at most 6 attempts"; "backoff from 1 second"` {
		t.Fatalf("render = %q", lines)
	}

	only := State{Extracted: Memory{Goal: Goal{Requirements: []string{"by friday"}}}}
	if out := Render(only); !strings.Contains(out, `Requirements: "by friday"`) {
		t.Fatalf("requirements alone were not told: %q", out)
	}
}
