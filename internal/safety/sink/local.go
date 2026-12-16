package sink

import (
	"context"
	"errors"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// Local writes findings to findings/<sessionRef>.jsonl in the safety
// directory Dir. store.AppendAll validates every record and appends the
// batch under the file's flock, so concurrent hooks never interleave lines.
type Local struct{ Dir string }

// Record appends recs for sessionRef.
func (l Local) Record(ctx context.Context, sessionRef string, recs []store.Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.Dir == "" {
		return errors.New("sink: no safety directory")
	}
	if len(recs) == 0 {
		return nil
	}
	return store.AppendAll(l.Dir, sessionRef, recs)
}
