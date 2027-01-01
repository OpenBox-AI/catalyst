package cloudlink

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// maxBacklog is how far back a queued record keeps its own time.
const maxBacklog = 7 * 24 * time.Hour

// history appends one batch to this computer's trace and returns the offset
// it wants next. The offset is the server's own: a batch sent twice is
// skipped, and one that leaves a gap is not taken, so the cloud machine sends
// from the returned offset again. The offset is saved after the records, so a
// crash between the two can repeat that batch but never loses it.
func (s Store) history(ctx context.Context, traceDir string, capture bool, r HistoryRequest) (int64, error) {
	if !idPattern.MatchString(r.Machine) || !filePattern.MatchString(r.File) || r.Offset < 0 ||
		(r.Repo != "" && !repoPattern.MatchString(r.Repo)) || (r.Data != "" && !strings.HasSuffix(r.Data, "\n")) {
		return 0, errInvalid
	}
	key := r.Machine + "/" + r.File
	var next int64
	err := s.update(ctx, func(d *document) error {
		next = d.Cursors[key].Next
		end := r.Offset + int64(len(r.Data))
		if r.Offset > next || end <= next {
			return nil
		}
		data := r.Data[next-r.Offset:]
		if err := s.record(ctx, d, traceDir, r.Repo, data, capture); err != nil {
			return err
		}
		if d.Cursors == nil {
			d.Cursors = map[string]cursor{}
		}
		next = end
		d.Cursors[key] = cursor{Next: next, At: s.now()}
		dropOldCursors(d)
		return nil
	})
	return next, err
}

func dropOldCursors(d *document) {
	for len(d.Cursors) > maxCursors {
		oldest := ""
		for k, c := range d.Cursors {
			if oldest == "" || c.At.Before(d.Cursors[oldest].At) {
				oldest = k
			}
		}
		delete(d.Cursors, oldest)
	}
}

// record rewrites each record into the cloud thread's own local session and
// appends it. Whatever session a record names, it can only land there.
func (s Store) record(ctx context.Context, d *document, traceDir, repo, data string, capture bool) error {
	scopes := map[string]constraints.Scope{}
	for line := range strings.Lines(data) {
		var head struct {
			TS        time.Time `json:"ts"`
			SessionID string    `json:"session_id"`
			Provider  string    `json:"provider"`
			Stage     string    `json:"stage"`
		}
		if len(line) > maxHistoryRow || json.Unmarshal([]byte(line), &head) != nil || !idPattern.MatchString(head.SessionID) || head.Stage == "" ||
			(head.Provider != "" && head.Provider != Provider) || head.Stage == trace.StageCheckLabel {
			continue // not a cloud session's record, or a label only this computer gives
		}
		session := LocalSession(head.SessionID)
		scope, ok := scopes[session]
		if !ok {
			var err error
			if scope, err = s.touch(ctx, session, d.pin(session, repo, s.now())); err != nil {
				return err
			}
			scopes[session] = scope
		}
		var rec trace.Record
		if json.Unmarshal([]byte(strings.ReplaceAll(line, head.SessionID, session)), &rec) != nil {
			continue
		}
		ref := "sref1_" + scope.Key()
		rec.SessionID = session
		if rec.SessionRef != "" {
			rec.SessionRef = ref
		}
		if c := rec.Correlation; c != nil && c.SessionContextRef != "" {
			c.SessionContextRef = ref
		}
		if a := rec.Activity; a != nil && a.Governance != nil && a.Governance.EvaluatedSessionRef != "" {
			a.Governance.EvaluatedSessionRef = ref
		}
		if !capture {
			dropText(&rec)
		}
		now := s.now()
		at := head.TS.UTC()
		if at.After(now) || at.Before(now.Add(-maxBacklog)) {
			at = now
		}
		if rec.OccurredAt.After(now) {
			rec.OccurredAt = now
		}
		w := &trace.Writer{Dir: traceDir, Now: func() time.Time { return at }, Proc: trace.ProcCloud}
		if err := w.Append(rec); err != nil {
			return err
		}
	}
	return nil
}

// dropText leaves what happened, without the words of it.
func dropText(rec *trace.Record) { rec.Detail, rec.Summary, rec.Err = nil, "", "" }
