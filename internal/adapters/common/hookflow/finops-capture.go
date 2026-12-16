package hookflow

import (
	"errors"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The retry window bounds lock acquisition retries, not filesystem work after
// acquisition. It leaves the ordinary hook timeout available for governance.
const finopsCaptureRetryWindow = 250 * time.Millisecond

// FinopsCaptureResult carries only closed diagnostic categories. It never
// contains a path, provider payload, prompt, or raw error message.
type FinopsCaptureResult struct {
	Outcome, Stage, ErrorClass                 string
	Attempts                                   int
	ChildSource, SourceReadable, SourceMissing bool
}

func (r FinopsCaptureResult) Trace(activity TraceActivity) {
	if r.Outcome == "not_applicable" {
		return
	}
	activity.Emit(trace.Record{Stage: "finops.capture", Outcome: r.Outcome, ErrClass: r.ErrorClass, Attempt: r.Attempts,
		Detail: map[string]any{"capture_stage": r.Stage, "child_source": r.ChildSource, "source_readable": r.SourceReadable, "source_missing": r.SourceMissing}})
}

func (r *FinopsCaptureResult) fail(err error) {
	r.Outcome = "failed"
	switch {
	case errors.Is(err, finops.ErrBusy):
		r.ErrorClass = "contention_exhausted"
	case errors.Is(err, finops.ErrDisabled):
		r.Outcome, r.ErrorClass = "skipped", "collection_disabled"
	case errors.Is(err, finops.ErrDeferred):
		// The ledger needs the store, which the hook never opens; the worker
		// started after this hook reconciles it.
		r.Outcome, r.ErrorClass = "skipped", "reconcile_pending"
	case errors.Is(err, finops.ErrEpoch):
		r.ErrorClass = "epoch_changed"
	case errors.Is(err, finops.ErrCapacity):
		r.ErrorClass = "capacity"
	case errors.Is(err, finops.ErrMigration):
		r.ErrorClass = "migration_required"
	case errors.Is(err, finops.ErrSchema):
		r.ErrorClass = "unsupported_schema"
	case errors.Is(err, finops.ErrInvalid):
		r.ErrorClass = "invalid_input"
	case errors.Is(err, finops.ErrUnavailable):
		r.ErrorClass = "store_unavailable"
	default:
		r.ErrorClass = "operation_failed"
	}
}

func retryFinopsCapture(deadline time.Time, attempts *int, operation func() error) error {
	for {
		*attempts += 1
		err := operation()
		// Each store attempt already waits up to 25ms. Do not begin another
		// attempt unless it fits inside this invocation's shared retry window.
		if !errors.Is(err, finops.ErrBusy) || time.Until(deadline) < 25*time.Millisecond {
			return err
		}
	}
}
