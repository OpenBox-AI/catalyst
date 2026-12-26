package readindex

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The hook index: one narrow row per trace row of a hook stage (a hook's
// input, an activity a hook observed, or a finding/response) of a provider
// the store routes,
// keyed by the trace row's rowid and deleted with it. observed marks the
// rows that show the hook running (HookObserved). Finding a provider's
// newest observation, or whether its hook ran since a time, reads a few
// index pages instead of walking the trace.
//
// The ingest fills it with the trace rows it stores. A store upgraded from a
// version without it records, in meta.hook_records_backfill, the highest
// trace rowid not yet indexed; each ingest pass indexes older rows down from
// there within hookBackfillBudget, and deletes the marker when none is left.
// Until then HookRecordsReady is false and a reader must not conclude
// anything from the index alone.

const hookBackfillKey = "hook_records_backfill"

// hookStages are the trace stages the hook index keeps.
var hookStages = map[string]bool{
	trace.StageHookIn: true, "activity.observed": true,
	trace.StageDecisionFinding: true, trace.StageDecisionNotice: true, trace.StageDecisionResponse: true,
	trace.StageDecisionRetry: true,
}

// Only what a lookup selects on is kept; the one row a lookup returns is read
// from the trace.
var hookRecordTables = []string{
	`CREATE TABLE IF NOT EXISTS hook_records(trace_rowid INTEGER PRIMARY KEY, provider TEXT NOT NULL, stage TEXT NOT NULL, ts_ns INTEGER NOT NULL, observed INTEGER NOT NULL, subagent INTEGER NOT NULL DEFAULT 0)`,
	`CREATE INDEX IF NOT EXISTS hook_records_subagent ON hook_records(provider, trace_rowid) WHERE subagent=1`,
	`CREATE INDEX IF NOT EXISTS hook_records_observed ON hook_records(provider, ts_ns) WHERE observed=1`,
	`CREATE INDEX IF NOT EXISTS hook_records_ran ON hook_records(provider, stage, ts_ns)`,
	`CREATE TRIGGER IF NOT EXISTS hook_records_unlink AFTER DELETE ON trace BEGIN DELETE FROM hook_records WHERE trace_rowid=old.rowid; END`,
}

const insertHookRecord = `INSERT INTO hook_records(trace_rowid, provider, stage, ts_ns, observed, subagent) VALUES(?, ?, ?, ?, ?, ?)
 ON CONFLICT(trace_rowid) DO UPDATE SET subagent=excluded.subagent WHERE hook_records.subagent<>excluded.subagent`

// hookBackfillBatch is how many trace rows one backfill transaction reads; a
// variable so a test can make passes small.
var hookBackfillBatch = 512

// hookBackfillBudget is how long one ingest pass spends on the backfill.
// Every pass indexes at least one batch.
const hookBackfillBudget = 250 * time.Millisecond

// HookObservation is a trace record showing a provider's hook running.
type HookObservation struct {
	TS         time.Time
	Provider   string
	SessionID  string
	SessionRef string
	Stage      string
	Outcome    string
}

// HookObserved reports whether a trace record with these fields shows its
// provider's hook running: a hook input that parsed, or an activity the hook
// observed, with no error and a time.
func HookObserved(stage, outcome, err string, at time.Time) bool {
	observed := stage == trace.StageHookIn && outcome == "ok" || stage == "activity.observed" && outcome == "received"
	return observed && err == "" && !at.IsZero()
}

// HookRecordsReady reports whether every trace row the store holds is in
// the hook index.
func (d *DB) HookRecordsReady() (bool, error) {
	_, pending, err := hookBackfillNext(d.sql)
	return !pending, err
}

// newestHookQuery finds the newest observation's time through the index,
// then breaks a tie at that instant as the trace readers order rows: by
// file, then offset.
const newestHookQuery = `SELECT h.ts_ns, t.line FROM hook_records h JOIN trace t ON t.rowid = h.trace_rowid
	WHERE h.provider=?1 AND h.observed=1 AND h.ts_ns = (SELECT MAX(ts_ns) FROM hook_records WHERE provider=?1 AND observed=1 AND ts_ns>=?2 AND ts_ns<=?3)
	ORDER BY t.file_key DESC, t.offset DESC LIMIT 1`

// NewestHookObservation is provider's newest hook observation recorded at
// or after since and at or before until (zero: unbounded), newest in the
// order the trace readers use. found is false when there is none; that is an
// answer only when HookRecordsReady and the trace ingest was complete.
func (d *DB) NewestHookObservation(provider string, since, until time.Time) (obs HookObservation, found bool, err error) {
	var ns int64
	var blob []byte
	err = d.sql.QueryRow(newestHookQuery, provider, sinceKey(since), untilKey(until)).Scan(&ns, &blob)
	if errors.Is(err, sql.ErrNoRows) {
		return HookObservation{}, false, nil
	}
	if err != nil {
		return HookObservation{}, false, wrap(err)
	}
	h, ok := storedHookRecord(d.sql, blob)
	if !ok {
		return HookObservation{}, false, fmt.Errorf("readindex: hook observation of %s does not decode", provider)
	}
	return HookObservation{TS: time.Unix(0, ns).UTC(), Provider: provider, SessionID: h.SessionID, SessionRef: h.SessionRef, Stage: h.Stage, Outcome: h.Outcome}, true, nil
}

const hookRanQuery = `SELECT EXISTS(SELECT 1 FROM hook_records WHERE provider=? AND stage=? AND ts_ns>=?)`

// HookRanSince reports whether a trace row of provider's hook at stage was
// recorded at or after since, whatever its outcome. false is an answer only
// when HookRecordsReady and the trace ingest was complete.
func (d *DB) HookRanSince(provider, stage string, since time.Time) (bool, error) {
	var ran bool
	err := d.sql.QueryRow(hookRanQuery, provider, stage, sinceKey(since)).Scan(&ran)
	return ran, wrap(err)
}

// indexHookRecord adds trace row rowid to the hook index when rec is of a
// hook stage and a provider the store routes.
func (w *traceWriter) indexHookRecord(rowid int64, provider string, rec trace.Record) error {
	if provider == "" || !hookStages[rec.Stage] {
		return nil
	}
	_, err := w.hook.Exec(rowid, provider, rec.Stage, tsKey(rec.TS), HookObserved(rec.Stage, rec.Outcome, rec.Err, rec.TS), subagentInput(rec.Stage, rec.EventType))
	return err
}

// hookBackfillNext is the highest trace rowid the backfill has still to
// index, and whether one is pending.
func hookBackfillNext(q interface {
	QueryRow(query string, args ...any) *sql.Row
}) (int64, bool, error) {
	var v string
	err := q.QueryRow(`SELECT value FROM meta WHERE key=?`, hookBackfillKey).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, wrap(err)
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, false, wrap(err)
	}
	return n, true, nil
}

// markHookBackfill records that every trace row the store holds now is still
// to be indexed, for a store upgraded from a version without the index.
func markHookBackfill(tx *sql.Tx) error {
	_, err := tx.Exec(`INSERT OR REPLACE INTO meta(key, value) SELECT ?, CAST(MAX(rowid) AS TEXT) FROM trace HAVING MAX(rowid) IS NOT NULL`, hookBackfillKey)
	return wrap(err)
}

// backfillHookRecords indexes trace rows down from the backfill marker, one
// batch per transaction, until none is left (done) or deadline passes; it
// always indexes one batch. Only the ingester runs it, under the ingest
// lock.
func (d *DB) backfillHookRecords(deadline time.Time) (done bool, err error) {
	for {
		finished, err := d.backfillHookBatch()
		if err != nil || finished {
			return finished, err
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
	}
}

func (d *DB) backfillHookBatch() (done bool, err error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return false, wrap(err)
	}
	defer tx.Rollback()
	next, pending, err := hookBackfillNext(tx)
	if err != nil || !pending {
		return !pending, err
	}
	type stored struct {
		rowid    int64
		provider string
		blob     []byte
	}
	var batch []stored
	err = scanRows(tx, `SELECT rowid, provider, line FROM trace WHERE rowid<=? AND provider<>'' ORDER BY rowid DESC LIMIT ?`, func(r *sql.Rows) error {
		var s stored
		if err := r.Scan(&s.rowid, &s.provider, &s.blob); err != nil {
			return err
		}
		batch = append(batch, s)
		return nil
	}, next, hookBackfillBatch)
	if err != nil {
		return false, wrap(err)
	}
	insert, err := tx.Prepare(insertHookRecord)
	if err != nil {
		return false, wrap(err)
	}
	defer insert.Close()
	for _, s := range batch {
		h, ok := storedHookRecord(tx, s.blob)
		if !ok {
			continue
		}
		if _, err := insert.Exec(s.rowid, s.provider, h.Stage, tsKey(h.TS), HookObserved(h.Stage, h.Outcome, h.Err, h.TS), subagentInput(h.Stage, h.EventType)); err != nil {
			return false, wrap(err)
		}
	}
	done = len(batch) < hookBackfillBatch
	if done {
		_, err = tx.Exec(`DELETE FROM meta WHERE key=?`, hookBackfillKey)
	} else {
		_, err = tx.Exec(`UPDATE meta SET value=? WHERE key=?`, strconv.FormatInt(batch[len(batch)-1].rowid-1, 10), hookBackfillKey)
	}
	if err != nil {
		return false, wrap(err)
	}
	return done, wrap(tx.Commit())
}

// hookFields are the fields the hook index keeps or decides on.
type hookFields struct {
	EventType  string    `json:"event_type"`
	TS         time.Time `json:"ts"`
	SessionID  string    `json:"session_id"`
	SessionRef string    `json:"session_ref"`
	Stage      string    `json:"stage"`
	Outcome    string    `json:"outcome"`
	Err        string    `json:"err"`
}

// storedHookRecord decodes a stored trace row of a hook stage. Its header
// decides whether it is one; a row whose long strings were stored apart is
// then read whole, since a cut string (an error, a session id) reads as ""
// in the header. A row that does not decode is no hook row, as for every
// reader.
func storedHookRecord(q rowQuerier, blob []byte) (hookFields, bool) {
	var line []byte
	var err error
	cut := hasBodies(blob)
	if cut {
		line, err = traceSkeleton(context.Background(), q, blob)
	} else {
		line, err = decodeStored(context.Background(), q, blob)
	}
	var h hookFields
	if err != nil || json.Unmarshal(line, &h) != nil || !hookStages[h.Stage] {
		return hookFields{}, false
	}
	if cut {
		if line, err = decodeStored(context.Background(), q, blob); err != nil {
			return hookFields{}, false
		}
		h = hookFields{}
		if json.Unmarshal(line, &h) != nil {
			return hookFields{}, false
		}
	}
	return h, true
}

// continueHookBackfill runs one pass's share of the backfill.
func (d *DB) continueHookBackfill() error {
	_, err := d.backfillHookRecords(time.Now().Add(hookBackfillBudget))
	return err
}

func subagentInput(stage, event string) bool {
	return stage == trace.StageHookIn && (event == "SubagentStart" || event == "SubagentStop")
}

// SubagentHooks reads only lifecycle records, in bounded batches. The hook
// index is maintained by ingest and removed with its underlying trace.
func (d *DB) SubagentHooks(provider string, visit func(trace.Record)) {
	var last int64
	for {
		var blobs [][]byte
		err := scanRows(d.sql, `SELECT t.rowid,t.line FROM hook_records h JOIN trace t ON t.rowid=h.trace_rowid
 WHERE h.provider=? AND h.subagent=1 AND h.trace_rowid>? ORDER BY h.trace_rowid LIMIT ?`, func(rows *sql.Rows) error {
			var b []byte
			if err := rows.Scan(&last, &b); err != nil {
				return err
			}
			blobs = append(blobs, b)
			return nil
		}, provider, last, traceScanBatch)
		if err != nil {
			return
		}
		for _, b := range blobs {
			var r trace.Record
			if json.Unmarshal(d.traceLine(b, true), &r) != nil || !subagentInput(r.Stage, r.EventType) {
				continue
			}
			if hasBodies(b) && r.Detail["subagent_id"] == nil && r.Detail["background_observer"] == nil && json.Unmarshal(d.traceLine(b, false), &r) != nil {
				continue
			}
			visit(r)
		}
		if len(blobs) < traceScanBatch {
			return
		}
	}
}
