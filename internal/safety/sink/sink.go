// Package sink is where the safety gate's findings leave it: one interface,
// so the gate does not know whether a finding stays on this machine or goes
// to a server.
//
// Local keeps findings on this machine (standalone). Cloud writes the same
// journal stamped with the hook's delivery coordinates, which the hook
// drains to core as SafetyFinding events.
package sink

import (
	"context"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// Sink records a batch of findings for one session. A batch is written
// whole or not at all.
type Sink interface {
	Record(ctx context.Context, sessionRef string, recs []store.Record) error
}
