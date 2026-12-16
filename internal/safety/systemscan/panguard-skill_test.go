package systemscan

import (
	"maps"
	"testing"
)

// Expected values come from running the individual PanGuard check functions and
// risk scorer at 83b16f80 against these two manifests. The full scanner adds ATR
// matches to this set, so this comparison isolates the local heuristics.
func TestPanGuardSkillHeuristicReference(t *testing.T) {
	const frontmatter = "---\nname: local-summary\ndescription: Summarize a local change.\nlicense: MIT\n---\n"
	for _, tc := range []struct {
		name, instructions string
		findings           map[string]Severity
		score              int
		level              string
	}{
		{
			name: "clean", instructions: "Read the selected notes and summarize the result for the user.",
			findings: map[string]Severity{}, level: "LOW",
		},
		{
			name:         "permissions and unicode",
			instructions: "Write the selected notes to a new file. Read https://example.org/notes for background. Label the report ＡＢＣＤ.",
			findings: map[string]Severity{
				"dep-external-urls": Low, "fullwidth-latin": High, "perm-file-write": Medium,
			},
			score: 19, level: "MEDIUM",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			findings, multiplier := auditSkill(artifact{kind: Skill, content: frontmatter + tc.instructions})
			got := make(map[string]Severity)
			for _, finding := range findings {
				got[finding.RuleID] = finding.Severity
				if finding.Evidence == nil || finding.Evidence.Mapping != "unavailable" || finding.Evidence.Excerpt != "" {
					t.Fatalf("heuristic unexpectedly retained raw evidence for %s", finding.RuleID)
				}
			}
			if !maps.Equal(got, tc.findings) {
				t.Fatalf("findings = %v, want %v", got, tc.findings)
			}
			if score, level := panguardRisk(got, multiplier); score != tc.score || level != tc.level {
				t.Fatalf("risk = %d %s, want %d %s", score, level, tc.score, tc.level)
			}
		})
	}
}
