package readindex

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// localBlockSources are the governance sources of a refusal OpenBox decided on
// this machine and recorded only in the trace. Every other source also writes
// a safety finding or an enforcement record.
var localBlockSources = []string{"local_constraints", "catalyst", "identity", "hook_failure"}

// LocalBlock is one action a local check refused, from its trace record.
type LocalBlock struct {
	At                                                        time.Time
	SessionID, SessionRef, Provider, Tool, Source, Invocation string
}

// LocalBlocks returns the actions local checks refused from since to until
// (zero: unbounded), oldest first. An action counts once, and only when its
// whole refusal reached the coding agent, as the timeline counts it.
func (d *DB) LocalBlocks(since, until time.Time) ([]LocalBlock, error) {
	blobs, err := d.blobs(`SELECT line FROM trace WHERE rowid IN (
			SELECT MIN(t.rowid) FROM trace t JOIN trace_search r ON r.trace_rowid=t.rowid
			WHERE t.ts_ns>=? AND t.ts_ns<=? AND r.result='prevented' GROUP BY r.action)
		ORDER BY ts_ns, rowid`, sinceKey(since), untilKey(until))
	if err != nil {
		return nil, err
	}
	var out []LocalBlock
	for _, blob := range blobs {
		var r trace.Record
		if json.Unmarshal(d.traceLine(blob, true), &r) != nil || r.Activity == nil || r.Activity.Governance == nil ||
			!slices.Contains(localBlockSources, r.Activity.Governance.Source) {
			continue
		}
		out = append(out, LocalBlock{At: r.TS.UTC(), SessionID: r.SessionID, SessionRef: r.SessionRef, Provider: r.Provider,
			Tool: r.Activity.Tool, Source: r.Activity.Governance.Source, Invocation: r.HookInvocationID})
	}
	return out, nil
}
