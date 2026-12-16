package localcore

import (
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

// A block on a rule that could not be checked names the tool and why, so
// it does not read as a broken rule; a violation reads as before.
func TestConstraintReasonNamesTheToolForAnUncheckedRule(t *testing.T) {
	block := decide.Decision{Verdict: decide.VerdictBlock}
	unavailable := storedFinding{Label: "no-vietnamese-in-code", Result: decide.FindingUnavailable, ReasonCode: orgconstraints.ReasonChangeNotInspectable}
	for _, tc := range []struct{ tool, want string }{
		{"mcp__notes__save_file", "authored constraint blocks this action: no-vietnamese-in-code unavailable (could not check mcp__notes__save_file: it is an MCP tool whose writes are not understood)"},
		{"Bash", "authored constraint blocks this action: no-vietnamese-in-code unavailable (could not check Bash: the files it changes could not be read)"},
		{"", "authored constraint blocks this action: no-vietnamese-in-code unavailable (could not check: the files it changes could not be read)"},
	} {
		if got := constraintReason(block, []storedFinding{unavailable}, tc.tool); got != tc.want {
			t.Errorf("tool %q: reason = %q, want %q", tc.tool, got, tc.want)
		}
	}
	violation := storedFinding{Label: "no-forbidden", Result: decide.FindingViolation, Path: "forbidden/x.txt"}
	if got := constraintReason(block, []storedFinding{violation}, "Edit"); got != "authored constraint blocks this action: no-forbidden violation at forbidden/x.txt" {
		t.Errorf("violation reason = %q", got)
	}
}
