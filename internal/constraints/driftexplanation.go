package constraints

import (
	"fmt"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// DriftExplanation uses recorded evidence, not a model's prose, for the
// information the developer needs to decide whether to change the goal.
func DriftExplanation(s State, r DriftResult, changes []FileChange) string {
	goal := s.EffectiveGoal()
	var paths, reasons []string
	for _, change := range changes {
		if change.Path != "" {
			shown := cleanText(ShownPath(Canonical(change.Path), s.ProjectRoot), 240)
			if shown != "" && !slices.Contains(paths, shown) {
				paths = append(paths, shown)
			}
		}
	}
	for _, signal := range r.Signals {
		p := cleanText(signal.Path, 240)
		if p != "" && !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
		switch signal.Kind {
		case SignalOutsideArea:
			reasons = append(reasons, p+" is outside the recorded task area")
		case SignalFileCount:
			reasons = append(reasons, "the work has spread across more files than the drift threshold")
		case SignalDependencyManifest:
			reasons = append(reasons, "this changes dependencies in "+p)
		case SignalTestRemoved:
			reasons = append(reasons, "this removes or skips a test in "+p)
		default:
			reasons = append(reasons, "the action may not align with the recorded goal ("+cleanText(signal.Kind, 80)+")")
		}
	}
	if r.Unavailable {
		reasons = append(reasons, "part of the action could not be checked ("+cleanText(r.ReasonCode, 120)+")")
	}
	action := "the pending tool action (its file paths could not be determined)"
	if r.Remote != "" {
		action = cleanText(r.Remote, 240) + " (a call to an MCP server that changes no file on this machine)"
	}
	if len(paths) > 0 {
		action = "change " + strings.Join(paths[:min(len(paths), 8)], ", ")
		if len(paths) > 8 {
			action += fmt.Sprintf(" and %d more paths", len(paths)-8)
		}
	}
	if r.Tool != "" {
		action = "a " + cleanText(check.CallName(r.Tool), 160) + " call: " + action
	}
	text := fmt.Sprintf("Original goal (recorded): %s\nProposed action: %s\nWhy OpenBox paused it: %s. This is suspected drift, not proof that the action is wrong.", cleanText(goal.Text, MaxGoalRunes), action, strings.Join(reasons, "; "))
	if len(goal.AreaPaths) > 0 {
		text += "\nRecorded task area: " + strings.Join(goal.AreaPaths[:min(len(goal.AreaPaths), 8)], ", ")
	}
	return text
}
