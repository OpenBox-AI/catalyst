package sink

import (
	"context"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// Cloud writes findings to the same local journal as Local, stamped with the
// enrolled hook's delivery coordinates. The hook then drains them to core as
// SafetyFinding events (store.DrainHook); a record without an origin is never
// drained, so every record written here carries one.
type Cloud struct {
	Dir           string
	Origin        string
	RunID         string
	RunGeneration int
}

// Record stamps and appends recs for sessionRef.
func (c Cloud) Record(ctx context.Context, sessionRef string, recs []store.Record) error {
	stamped := make([]store.Record, len(recs))
	for i, r := range recs {
		r.Origin, r.RunID, r.RunGeneration = c.Origin, c.RunID, c.RunGeneration
		stamped[i] = r
	}
	return Local{Dir: c.Dir}.Record(ctx, sessionRef, stamped)
}
