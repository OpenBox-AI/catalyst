package constraints

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestDriftExplanationNamesDecisionEvidence(t *testing.T) {
	root, repo := driftRepo(t)
	s := State{ProjectRoot: root}
	SetGoal(&s, "Implement the approved login plan")
	s.Extracted.Goal.AreaPaths = []string{loginArea}
	p := filepath.Join(repo, "src/api/auth.ts")
	r := DriftResult{Signals: []DriftSignal{{Kind: SignalOutsideArea, Path: "src/api/auth.ts"}}}
	text := DriftExplanation(s, r, []FileChange{{Path: p}, {Path: p}})
	for _, want := range []string{"Original goal (recorded): Implement the approved login plan", "Proposed action: change src/api/auth.ts\n", "outside the recorded task area", "suspected drift", "Recorded task area:"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in %s", want, text)
		}
	}
	if strings.Contains(text, "auth.ts, src/api/auth.ts") {
		t.Fatal("duplicate action path")
	}
	unknown := DriftExplanation(s, DriftResult{Unavailable: true, ReasonCode: "no_path"}, nil)
	if !strings.Contains(unknown, "could not be determined") || !strings.Contains(unknown, "could not be checked") {
		t.Fatal(unknown)
	}
}
