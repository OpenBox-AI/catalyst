package hookflow

import (
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// checkOutcome is what a security check's match does under the check's
// resolved mode (Settings → Safety Checks).
type checkOutcome string

const (
	// outcomeSkipped: the check is off. It records no finding and tells
	// the agent nothing.
	outcomeSkipped checkOutcome = "skipped"
	// outcomeWarn: the check watches. It records the finding and warns the
	// agent; it never denies.
	outcomeWarn checkOutcome = "warn"
	// outcomeBlock: the check enforces. A match is refused, a decision ATR
	// asks for goes to the security checker, and a scan that could not
	// finish fails closed.
	outcomeBlock checkOutcome = "block"
)

// checkTrace renders a table action in the existing trace vocabulary.
func checkTrace(action decision.Action) checkOutcome {
	if action.Stops() {
		return outcomeBlock
	}
	if action == decision.Warn {
		return outcomeWarn
	}
	return outcomeSkipped
}

// hookCheckMode is a check's mode for one hook call. A Personal hook offers
// Off and Warn only, as the resolver does in standalone: Block watches there
// unless a managed or server lock holds the check. clear_harm is the
// exception: it can block there.
func hookCheckMode(s settings.Settings, personal bool, check string) string {
	mode := s.Mode(check)
	if personal && mode == settings.Enforce && check != builtin.CheckClearHarm && !s.Locked(check) {
		return settings.Monitor
	}
	return mode
}

// mode is the run's mode for a check (hookCheckMode).
func (r *safetyRun) mode(check string) string { return hookCheckMode(r.settings, r.in.Personal, check) }

// traceCheckDecision records one security check's decision for one action:
// the check, its mode and what it did, so a block or a warning can always be
// explained from the trace. activity is nil outside a hook (wrapped MCP).
func traceCheckDecision(activity *TraceActivity, session, provider, check, mode string, outcome checkOutcome, rule string) {
	rec := trace.Record{Stage: "safety.check.decision", Outcome: string(outcome),
		Detail: map[string]any{"check": check, "mode": mode, "rule": rule}}
	if activity != nil {
		activity.Emit(rec)
		return
	}
	rec.SessionID, rec.Provider = session, provider
	trace.Emit(rec)
}
