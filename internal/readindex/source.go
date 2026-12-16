package readindex

import "strings"

// Trace sources, as the desktop timeline's filter chips name them.
const (
	SourceHook      = "hook"
	SourceModel     = "model"
	SourceInference = "inference"
	SourceOther     = "other"
)

// TraceSource classifies a trace record for the session timeline's filter.
// The app's timeline badges records by the same four sources with the same
// rules; keep the two in step.
func TraceSource(stage, lane, proc string) string {
	switch {
	case strings.HasPrefix(stage, "lms") || strings.Contains(proc, "lms"):
		return SourceInference
	case lane != "":
		return SourceModel
	case strings.HasPrefix(stage, "hook.") || strings.HasPrefix(stage, "decision.") || strings.HasPrefix(stage, "gate."):
		return SourceHook
	}
	return SourceOther
}
