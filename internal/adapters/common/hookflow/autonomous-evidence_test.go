package hookflow

import (
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
)

func TestAddedLineEvidenceRequiresExactScopedAdditions(t *testing.T) {
	const line = "Audience: customer"
	root := t.TempDir()
	makeChange := func(path, text, coverage string) constraints.FileChange {
		return constraints.FileChange{Path: filepath.Join(root, path), Added: []string{text},
			Op: constraints.OpEdit, Coverage: coverage}
	}
	target := makeChange("docs/release.txt", line, constraints.CoverageFull)
	outside := makeChange("private/draft.txt", "no audience line", constraints.CoverageFull)
	missing := makeChange("docs/notes.txt", "no audience line", constraints.CoverageFull)
	lookalike := makeChange("docs/release.txt", line+" and staff", constraints.CoverageFull)
	partial := makeChange("docs/release.txt", line, constraints.CoveragePathOnly)
	const rule = `The new text must contain the exact line "Audience: customer".`
	for _, tc := range []struct {
		name, criterion string
		changes         []constraints.FileChange
		ok              bool
	}{
		{"verified", rule, []constraints.FileChange{target, outside}, true},
		{"another covered file is missing the line", rule, []constraints.FileChange{target, missing}, false},
		{"lookalike line", rule, []constraints.FileChange{lookalike}, false},
		{"incomplete coverage", rule, []constraints.FileChange{partial}, false},
		{"unsupported compound requirement", rule + " It must also describe privacy.", []constraints.FileChange{target}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := celcheck.Call{Root: root, Changes: tc.changes,
				Input: checkinput.Build(checkinput.Params{Tool: "Write", RepoRoot: root, Changes: tc.changes})}
			f := perCallFrame{kind: constraints.CallChange, call: call}
			evidence := addedLineEvidence(f, constraints.ActiveRule{Text: tc.criterion, Scope: []string{"docs/**"}})
			if (evidence != "") != tc.ok {
				t.Fatalf("evidence = %q, want evidence=%t", evidence, tc.ok)
			}
		})
	}
}
