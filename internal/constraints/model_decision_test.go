package constraints

import (
	"fmt"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestModelUncertaintyDoesNotBecomeAnInstructionOrRemoveAcceptedRules(t *testing.T) {
	isolate(t)
	scope := sc("model-uncertainty")
	rev, err := QueuePrompt(scope, "continue; the new scope is unclear")
	if err != nil {
		t.Fatal(err)
	}
	_, err = Update(scope, func(s *State) error {
		s.Extracted.Goal = Goal{Text: "fix UI", Status: GoalActive}
		AddConstraint(s, "do not edit api", SourceExtracted)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalPreserve, Goal: "fix UI", Uncertainties: []string{"only edit invented-path"}}) {
		t.Fatal("uncertain preserve result was rejected")
	}
	s, err := Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Extracted.Constraints) != 1 || s.Extracted.Constraints[0].Released || s.Extracted.Goal.Text != "fix UI" {
		t.Fatalf("accepted state changed: %+v", s)
	}
	if len(s.ExtractionUncertainties) != 1 {
		t.Fatal("uncertainty was lost")
	}
	if strings.Contains(Render(s), "invented-path") {
		t.Fatal("pending interpretation leaked into binding agent instructions")
	}
}

func TestModelListBoundsNeverApplyPartialExtraction(t *testing.T) {
	isolate(t)
	scope := sc("model-bounds")
	rev, err := QueuePrompt(scope, "only edit the complete list")
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 65)
	for i := range paths {
		paths[i] = fmt.Sprintf("repo-%d", i)
	}
	if ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "edit repos", AreaPaths: paths}) {
		t.Fatal("oversized list applied")
	}
	s, _ := Load(scope)
	if s.Extracted.Goal.Text != "" || s.PendingExtraction == nil {
		t.Fatal("rejection changed accepted state or discarded pending input")
	}
	if !ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "edit repos", AreaPaths: paths[:12]}) {
		t.Fatal("12 repository result rejected")
	}
	s, _ = Load(scope)
	if len(s.Extracted.Goal.AreaPaths) != 12 {
		t.Fatalf("list shortened to %d", len(s.Extracted.Goal.AreaPaths))
	}
	_, err = Update(scope, func(s *State) error { s.Extracted.Goal.AreaPaths = paths[:64]; return nil })
	if err != nil {
		t.Fatal(err)
	}
	rev, err = QueuePrompt(scope, "also edit another-repo")
	if err != nil {
		t.Fatal(err)
	}
	if ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalRefine, Goal: "changed", AreaPaths: []string{"another-repo"}}) {
		t.Fatal("refinement silently truncated the combined scope")
	}
	s, _ = Load(scope)
	if len(s.Extracted.Goal.AreaPaths) != 64 || s.Extracted.Goal.Text != "edit repos" || s.PendingExtraction == nil {
		t.Fatal("rejected refinement changed accepted state")
	}
}

func TestModelScopeBoundsNeverCompileAPartialAllowlist(t *testing.T) {
	root := t.TempDir()
	allow := make([]string, 65)
	for i := range allow {
		allow[i] = fmt.Sprintf("repo-%d", i)
	}
	check := buildCheck(lms.ConstraintCheckResult{Kind: lms.CheckKindPathScope, AllowTargets: allow}, root)
	if check.Enforcing() || len(check.Allow) != 0 {
		t.Fatalf("partial scope compiled: %+v", check)
	}
}
