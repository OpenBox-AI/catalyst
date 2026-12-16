package hookflow

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// addedLineEvidence supports a rule that states one exact, positive condition.
// Every affected file must carry the required line in its proposed additions.
func addedLineEvidence(f perCallFrame, rule constraints.ActiveRule) string {
	if f.external != nil || f.kind != constraints.CallChange {
		return ""
	}
	line, ok := requiredAddedLine(rule.Text)
	if !ok {
		return ""
	}
	call := f.call
	if len(rule.Scope) != 0 {
		call = call.ScopedEndpoints(rule.Scope)
	}
	changes := call.Input.Action.Changes
	if len(changes) == 0 || len(changes) != len(call.Changes) {
		return ""
	}
	for i, change := range changes {
		if change.Path == "" || change.Coverage != constraints.CoverageFull ||
			(change.Op != constraints.OpEdit && change.Op != constraints.OpWrite) || !slices.Contains(call.Changes[i].Added, line) {
			return ""
		}
	}
	return "OpenBox verified this exact added line in every file covered by the rule: " + line
}

// requiredAddedLine recognizes the whole obligation: extra conditions may
// also apply to other actions and must still reach the judge.
func requiredAddedLine(criterion string) (string, bool) {
	text, ok := strings.CutPrefix(strings.TrimSpace(criterion), "The new text must contain the exact line ")
	if !ok {
		return "", false
	}
	var line string
	text = strings.TrimSuffix(text, ".")
	if err := json.Unmarshal([]byte(text), &line); err != nil || strings.TrimSpace(line) == "" ||
		len(line) > 160 || strings.ContainsAny(line, "\r\n") || redact(line) != line {
		return "", false
	}
	return line, true
}
