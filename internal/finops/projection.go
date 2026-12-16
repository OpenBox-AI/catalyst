package finops

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"
)

// maxTextBytes bounds a query's Text, as the timeline bounds its search.
const maxTextBytes = 256

type projectionMeta struct {
	Projects          map[string]string              `json:"projects"`
	AsOf              time.Time                      `json:"as_of"`
	AccountingVersion int                            `json:"accounting_version"`
	Corrections       map[string][]CorrectionSummary `json:"corrections"`
	Head              head                           `json:"head"`
	Timezone          string                         `json:"timezone"`
	Items             map[string]WorkItem            `json:"items"`
	Suggestions       map[string]SuggestionResult    `json:"suggestions"`
}

// unitsSchema holds one row per canonical unit and one per daily aggregate.
// The units, unknown_units and priced_units columns carry the counts an
// aggregate row stands for (1/0 for a raw unit); an aggregate row has no
// session or receipt data, so those filters exclude it, and an activity only
// when its usage was labelled.
// cache_read_estimated and split_estimated are the re-reading part and the
// whole estimate of the split_units priced units whose part is known.
const unitsSchema = `CREATE TABLE IF NOT EXISTS finops_units (id TEXT PRIMARY KEY, project TEXT, provider TEXT, model TEXT, session TEXT, source_time TEXT, item TEXT, work_type TEXT, activity TEXT, purpose TEXT, accounting TEXT, day TEXT, week TEXT, month TEXT, input INTEGER, output INTEGER, cache_read INTEGER, cache_write INTEGER, reasoning INTEGER, total INTEGER, estimated INTEGER, reported INTEGER, currency TEXT, data BLOB, units INTEGER NOT NULL, unknown_units INTEGER NOT NULL, priced_units INTEGER NOT NULL, aggregated INTEGER NOT NULL, cache_read_estimated INTEGER, split_estimated INTEGER, split_units INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS finops_units_filter ON finops_units(project,provider,source_time,item);
`

// accountingVersion identifies the projection's row shape; a cached
// projection built under another version is rebuilt from the ledger. 9:
// aggregate rows carry their labelled activity, and a missing type reads as
// unknown.
const accountingVersion = 9

type view struct {
	release func()
	db      *sql.DB
	meta    projectionMeta
}

// ProjectionTimezone is the zone the cached projection was last built in, or
// "" when there is none. A query in another zone rebuilds the projection, so
// a background reader asks in this one.
func (s *Store) ProjectionTimezone() (string, error) {
	db, err := s.openDB(false)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer db.Close()
	var tables int
	if err = db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='finops_meta'`).Scan(&tables); err != nil || tables == 0 {
		return "", err
	}
	var raw []byte
	err = db.QueryRow(`SELECT data FROM finops_meta WHERE id=1`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var meta projectionMeta
	if json.Unmarshal(raw, &meta) != nil {
		return "", nil
	}
	return meta.Timezone, nil
}

func (s *Store) projection(q Query) (*view, error) {
	release, err := s.projectionLease()
	if err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			release()
		}
	}()
	var h head
	var stale *view
	err = s.readUnderLock(func() error {
		if _, e := s.adoptStore(); e != nil {
			return e
		}
		if e := s.migrateToStore(); e != nil {
			return e
		}
		var e error
		h, e = s.loadHead()
		return e
	}, func() bool {
		stale = s.staleView(q, release)
		return stale != nil
	})
	if err != nil {
		return nil, err
	}
	if stale != nil {
		success = true
		return stale, nil
	}
	zone := q.Timezone
	if zone == "" {
		zone = h.Control.Settings.Timezone
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, ErrInvalid
	}
	db, err := s.openDB(true)
	if err != nil {
		return nil, err
	}
	fail := func(e error) (*view, error) { db.Close(); return nil, e }
	if err = retryBusy(func() error { _, e := db.Exec(storeSchema); return e }); err != nil {
		return fail(err)
	}
	var meta projectionMeta
	var raw []byte
	readErr := db.QueryRow("SELECT data FROM finops_meta WHERE id=1").Scan(&raw)
	if readErr == nil {
		readErr = json.Unmarshal(raw, &meta)
	}
	target := h.Sequence
	if q.SnapshotSequence != nil {
		target = *q.SnapshotSequence
		if target > h.Sequence {
			return fail(ErrConflict)
		}
	}
	if readErr == nil && meta.AccountingVersion == accountingVersion && meta.Head.Sequence == target && meta.Head.Control.Epoch == h.Control.Epoch && meta.Timezone == zone && (target != h.Sequence || meta.Head.Hash == h.Hash && meta.Head.CheckpointStamp == h.CheckpointStamp) {
		success = true
		return &view{db: db, meta: meta, release: release}, nil
	}
	// The head moved on since the projection was built. While the writer lock
	// is held, the built one still answers a read of the same zone and epoch.
	var st state
	served := false
	err = s.readUnderLock(func() error { var e error; st, e = s.loadState(target); return e }, func() bool {
		served = readErr == nil && meta.AccountingVersion == accountingVersion && meta.Timezone == zone && meta.Head.Control.Epoch == h.Control.Epoch && (q.SnapshotSequence == nil || meta.Head.Sequence == target)
		return served
	})
	if err != nil {
		return fail(err)
	}
	if served {
		success = true
		return &view{db: db, meta: meta, release: release}, nil
	}
	if q.SnapshotSequence != nil && st.Head.Sequence != target {
		return fail(ErrConflict)
	}
	// The projection is disposable; reserve room to rebuild it beside the
	// checkpoint it is built from.
	ref, _, err := s.readRef()
	if err != nil {
		return fail(err)
	}
	available, err := freeBytes(filepath.Dir(s.storePath))
	if err != nil {
		return fail(err)
	}
	if available < uint64(ref.Bytes*6+1<<20) {
		return fail(ErrCapacity)
	}
	tx, err := beginWrite(db)
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback()
	rebuild := readErr != nil || meta.AccountingVersion != accountingVersion
	if err = writeProjectionRows(tx, st, loc, rebuild); err != nil {
		return fail(err)
	}
	labels := projectLabels(st)
	if err = keptLabels(tx, labels); err != nil {
		return fail(err)
	}
	meta = projectionMeta{Projects: labels, AsOf: st.Head.Control.RecordedAt, AccountingVersion: accountingVersion, Corrections: correctionHistory(st), Head: st.Head, Timezone: zone, Items: st.Items, Suggestions: st.Suggestions}
	raw, err = json.Marshal(meta)
	if err != nil {
		return fail(err)
	}
	if _, err = tx.Exec("INSERT INTO finops_meta(id,data) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data WHERE data IS NOT excluded.data", raw); err != nil {
		return fail(err)
	}
	if err = tx.Commit(); err != nil {
		return fail(err)
	}
	success = true
	return &view{db: db, meta: meta, release: release}, nil
}

// lastProjection opens the store at the projection last built under this
// accounting. A read may answer from it without the writer lock: it is
// written in one transaction, by a reader holding the projection lease.
func (s *Store) lastProjection() (*sql.DB, projectionMeta, error) {
	db, err := s.openDB(false)
	if err != nil {
		return nil, projectionMeta{}, err
	}
	var meta projectionMeta
	var raw []byte
	err = db.QueryRow("SELECT data FROM finops_meta WHERE id=1").Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &meta)
	}
	if err == nil && meta.AccountingVersion != accountingVersion {
		err = ErrUnavailable
	}
	if err != nil {
		db.Close()
		return nil, projectionMeta{}, err
	}
	return db, meta, nil
}

// staleView answers q from the last-built projection when it fits: built in
// q's zone (any, when q names none) and at q's snapshot when q names one. It
// returns nil when none fits, and the read waits for the writer lock instead.
func (s *Store) staleView(q Query, release func()) *view {
	db, meta, err := s.lastProjection()
	if err != nil {
		return nil
	}
	if (q.Timezone != "" && meta.Timezone != q.Timezone) || (q.SnapshotSequence != nil && *q.SnapshotSequence != meta.Head.Sequence) {
		db.Close()
		return nil
	}
	return &view{db: db, meta: meta, release: release}
}
func (s *Store) Rebuild() error {
	release, err := s.projectionLease()
	if err != nil {
		return err
	}
	err = s.withLock(s.dropProjection)
	release()
	if err != nil {
		return err
	}
	v, err := s.projection(Query{})
	if err == nil {
		v.close()
	}
	return err
}
func (v *view) where(q Query) (string, []any, error) {
	if q.SessionRef != "" && (!validSessionRef(q.SessionRef) || q.SessionID != "") {
		return "", nil, ErrInvalid
	}
	if q.Offset < 0 || q.Offset > 1000000 || q.Limit < 0 || q.Limit > 500 || !oneOf(q.Sort, "", "cost") || len(q.Text) > maxTextBytes || !utf8.ValidString(q.Text) {
		return "", nil, ErrInvalid
	}
	if q.Start != nil && q.End != nil && !q.Start.Before(*q.End) {
		return "", nil, ErrInvalid
	}
	where := " WHERE 1=1"
	args := []any{}
	for _, f := range []struct{ column, value string }{{"project", q.Project}, {"provider", q.Provider}, {"model", q.Model}, {"session", q.SessionID}, {"json_extract(data,'$.session_ref')", q.SessionRef}, {"work_type", q.WorkType}, {"activity", q.Activity}, {"purpose", q.Purpose}} {
		if f.value != "" {
			where += " AND " + f.column + "=?"
			args = append(args, f.value)
		}
	}
	if q.WorkItemID != "" {
		id := q.WorkItemID
		if id == "unassigned" {
			id = ""
		} else {
			id = survivingItem(v.meta.Items, id)
		}
		where += " AND item=?"
		args = append(args, id)
	}
	if q.Start != nil {
		where += " AND source_time>=?"
		args = append(args, sqlTime(*q.Start))
	}
	if q.End != nil {
		where += " AND source_time<?"
		args = append(args, sqlTime(*q.End))
	}
	return where, args, nil
}
func groupColumn(group string) (string, error) {
	switch group {
	case "":
		return "''", nil
	case "project", "provider", "model", "day", "week", "month":
		return group, nil
	case "session", "activity":
		return "COALESCE(" + group + ",'" + AggregatedGroup + "')", nil
	case "type", "work_type":
		return "work_type", nil
	default:
		return "", fmt.Errorf("%w: unsupported grouping", ErrInvalid)
	}
}

func (v *view) close() {
	_ = v.db.Close()
	if v.release != nil {
		v.release()
		v.release = nil
	}
}

func sqlTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

// calendar returns the day, ISO week start (Monday) and month of a local date.
func calendar(date time.Time) (string, string, string) {
	weekday := (int(date.Weekday()) + 6) % 7
	return date.Format("2006-01-02"), date.AddDate(0, 0, -weekday).Format("2006-01-02"), date.Format("2006-01")
}

func projectLabels(st state) map[string]string {
	labels := map[string]string{}
	for _, o := range st.Observations {
		if o.Checkout == "" {
			continue
		}
		label := filepath.Base(filepath.Clean(o.Checkout))
		if label == "." || label == string(filepath.Separator) {
			continue
		}
		if old := labels[o.Project]; old == "" || label < old {
			labels[o.Project] = label
		}
	}
	// Folded usage keeps the checkout label its detail carried.
	for _, a := range st.Aggregates {
		if a.Label == "" || a.Label == "Project" {
			continue
		}
		if old := labels[a.Project]; old == "" || a.Label < old {
			labels[a.Project] = a.Label
		}
	}
	for _, item := range st.Items {
		if labels[item.Project] == "" {
			labels[item.Project] = "Project"
		}
	}
	for _, a := range st.Aggregates {
		if labels[a.Project] == "" {
			labels[a.Project] = "Project"
		}
	}
	for _, o := range st.Observations {
		if labels[o.Project] == "" {
			labels[o.Project] = "Project"
		}
	}
	return labels
}
