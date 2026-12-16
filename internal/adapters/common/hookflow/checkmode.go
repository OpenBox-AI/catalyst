package hookflow

import (
	"errors"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// MeasureInterruption counts a safety check's block or question toward the
// measured mode of the check that owns its rule (internal/safety/earned), and
// traces any change that made. A note is not an interruption and a rule the
// catalogue does not name is not measured. A failure is not the call's: the
// occurrence is already traced.
func MeasureInterruption(o constraints.CheckOccurrence, now time.Time) {
	if o.Check != constraints.LabelCheckSafety || (o.Action != "block" && o.Action != "ask") || o.Rule == "" || o.ID == "" {
		return
	}
	home, err := devconfig.Home()
	if err != nil {
		return
	}
	changes, err := settings.RecordInterruption(store.Dir(home), o.Rule, o.ID, now, now)
	if err != nil {
		traceNotMeasured(o, err)
		return
	}
	TraceModeChanges(o.Provider, o.SessionID, changes)
}

// MeasureWatched counts a hit of a check at monitor that would have stopped
// the call at enforce (a note occurrence) toward that check's measured mode,
// as MeasureInterruption counts a block. Content-free: it records the rule,
// the occurrence id and the time, as the block path does.
func MeasureWatched(o constraints.CheckOccurrence, now time.Time) {
	if o.Check != constraints.LabelCheckSafety || o.Action != "note" || o.Rule == "" || o.ID == "" {
		return
	}
	home, err := devconfig.Home()
	if err != nil {
		return
	}
	changes, err := settings.RecordInterruption(store.Dir(home), o.Rule, o.ID, now, now)
	if err != nil {
		traceNotMeasured(o, err)
		return
	}
	TraceModeChanges(o.Provider, o.SessionID, changes)
}

// TraceModeChanges writes each change of a check's measured mode to the
// trace, content-free, so none is silent.
func TraceModeChanges(provider, session string, changes []earned.Change) {
	for _, c := range changes {
		trace.Emit(trace.Record{Provider: provider, SessionID: session, Stage: trace.StageCheckMode, Outcome: c.Kind, Summary: c.Summary(),
			Detail: map[string]any{"check": c.Check, "wrong": c.Wrong, "answers": c.Answers, "labelled": c.Labels}})
	}
}

// traceNotMeasured records an interruption that could not be counted (the
// measurement's file or its lock could not be used), so a check's tally is
// never short without a trace saying so. It is content-free: the rule, and a
// reason that names no path.
func traceNotMeasured(o constraints.CheckOccurrence, err error) {
	reason := "write_failed"
	if errors.Is(err, earned.ErrLock) {
		reason = "lock_unavailable"
	}
	trace.Emit(trace.Record{Provider: o.Provider, SessionID: o.SessionID, Stage: trace.StageCheckMode, Outcome: "not_measured",
		Summary: "an interruption of " + o.Rule + " was not counted toward its check's measured mode (" + reason + ")",
		Detail:  map[string]any{"rule": o.Rule, "reason": reason}})
}
