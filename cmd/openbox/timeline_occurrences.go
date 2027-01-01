package main

import (
	"bytes"
	"context"
	"sort"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// timelineOccurrence is one interruption a check issued while an activity ran
// (a block, a question or a note), as the desktop's "This is wrong" control
// names it: the id `openbox checks wrong` takes.
type timelineOccurrence struct {
	ID     string `json:"occurrence_id"`
	Check  string `json:"check"`
	Rule   string `json:"rule"`
	Action string `json:"action"`
	// MarkedWrong is set once the developer marked it wrong.
	MarkedWrong bool `json:"marked_wrong"`
}

// maxTimelineOccurrences bounds the interruptions one activity lists.
const (
	maxTimelineOccurrences = 8
	maxOccurrenceEvidence  = 40
	// occurrenceSlack is how far from an activity's own records a check's
	// occurrence may sit: a hook writes both within one run.
	occurrenceSlack = 2 * time.Minute
)

// activityOccurrences lists the interruptions the checks issued in the hook
// processes that wrote the activity's evidence. A check's occurrence record
// carries no call id, so it is joined to the activity by the process that
// wrote it and the time: the same hook run writes the activity's own records
// and the occurrences, within a moment of each other.
func activityOccurrences(ctx context.Context, db *readindex.DB, dir string, r timelineRequest, evidence []string) []timelineOccurrence {
	out := []timelineOccurrence{}
	var spans []trace.Record
	// What could be read before an error still names its processes.
	rows, _ := db.ReadEvidenceRows(ctx, dir, r.scope, r.snapshot, evidence[:min(len(evidence), maxOccurrenceEvidence)])
	for _, row := range rows {
		if row.Record.PID != 0 {
			spans = append(spans, row.Record)
		}
	}
	if len(spans) == 0 {
		return out
	}
	lo, hi := spans[0].TS, spans[0].TS
	for _, s := range spans {
		if s.TS.Before(lo) {
			lo = s.TS
		}
		if s.TS.After(hi) {
			hi = s.TS
		}
	}
	recs, _, err := traceRecords(db, readindex.TraceScan{Since: lo.Add(-occurrenceSlack), Until: hi.Add(occurrenceSlack)},
		func(line []byte) bool { return bytes.Contains(line, []byte(`"`+constraints.StageCheckOccurrence+`"`)) }, nil)
	if err != nil {
		return out
	}
	// A mark can come long after the call, so the labels are read over the
	// whole retention window, not near the call.
	labels, _, err := traceRecords(db, readindex.TraceScan{Since: lo.Add(-occurrenceSlack), Until: time.Now().Add(time.Hour)},
		func(line []byte) bool { return bytes.Contains(line, []byte(`"`+trace.StageCheckLabel+`"`)) }, nil)
	if err != nil {
		return out
	}
	wrong := map[string]bool{}
	for _, rec := range labels {
		if l, ok := constraints.CheckLabelOf(rec); ok && l.Label == constraints.LabelFalse && l.OccurrenceID != "" {
			wrong[l.OccurrenceID] = true
		}
	}
	seen := map[string]bool{}
	for _, rec := range recs {
		o, ok := constraints.CheckOccurrenceOf(rec)
		if !ok || o.Action == "" || seen[o.ID] || !sameProcess(rec, spans) {
			continue
		}
		seen[o.ID] = true
		out = append(out, timelineOccurrence{ID: o.ID, Check: o.Check, Rule: o.Rule, Action: o.Action, MarkedWrong: wrong[o.ID]})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if len(out) > maxTimelineOccurrences {
		out = out[:maxTimelineOccurrences]
	}
	return out
}

// sameProcess reports whether rec was written by one of the processes that
// wrote the activity's records, close in time to that record.
func sameProcess(rec trace.Record, spans []trace.Record) bool {
	for _, s := range spans {
		d := rec.TS.Sub(s.TS)
		if rec.PID == s.PID && d < occurrenceSlack && d > -occurrenceSlack {
			return true
		}
	}
	return false
}
