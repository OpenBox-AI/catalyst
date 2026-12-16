package hookflow

import "github.com/openbox-ai/openbox-shift-left/internal/constraints"

// SelfProtectionMessage renders the established self-protection notice.
func SelfProtectionMessage(tool string, v constraints.Violation) string {
	return selfProtectionText(tool, v)
}

// DriftMessage renders the independent goal-alignment reminder.
func DriftMessage(s constraints.State, dr constraints.DriftResult) string {
	return driftReminder(s, dr, reminderMaxBytes, reminderEnding)
}

// ToolResultMessage renders privacy and ATR notices for a tool result.
func ToolResultMessage(tool string, secretCats, threatRules []string) string {
	return toolResultNote(tool, secretCats, threatRules, resultBlock{})
}
