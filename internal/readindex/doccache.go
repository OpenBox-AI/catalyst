package readindex

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
)

// The document cache keeps, for the desktop to read without running the CLI,
// the JSON documents the CLI prints for the reads the desktop makes most. The
// code that builds a document stays with the command that prints it: a
// DocBuilder plans and builds one kind, and this file only stores what it
// built and records when each document was last found current
// (docs/architecture.md).
//
// A pass (RefreshDocs) runs after an ingest that wrote the heartbeat. It
// rebuilds a document only when its inputs changed, and marks every document
// it found current with that heartbeat. v1_doc returns only documents marked
// with the latest heartbeat, so a document no pass has vouched for since the
// last ingest is never served.

// maxDocBytes bounds one stored document; the CLI's own documents stay
// under 2 MiB.
const maxDocBytes = 8 << 20

// StoredDoc is what the cache holds for one document, besides its JSON.
type StoredDoc struct {
	Version int
	BuiltAt time.Time
	// CheckedAt is the heartbeat the document was last found current at.
	CheckedAt time.Time
	// Inputs is the builder's account of what the document was built from.
	Inputs string
}

// DocPlan is one document a builder wants the cache to hold.
type DocPlan struct {
	Key     string
	Version int
	// Inputs names what the document is built from, as a JSON object. A
	// stored document with the same Version and Inputs is current and is not
	// rebuilt.
	Inputs string
	// Verify, when set, is asked about a stored document whose inputs
	// changed: true says it is still what Build would print, so only its
	// inputs are rewritten.
	Verify func() bool
	// Build returns the document's bytes, exactly as the CLI prints them.
	Build func() ([]byte, error)
	// Unbuildable, when set, is asked about a document whose last build ran
	// out of a read budget (overBudget) under failed inputs: true says a
	// build now would too, so the pass does not attempt one. A builder sets
	// it only when its reads only grow with its inputs.
	Unbuildable func(failed string) bool
}

// DocBuilder plans the documents of one kind. Plan sees what the cache holds
// for the kind, keyed by document key; a key it does not return is removed.
// With a Budget, the documents that need work after the kind has spent it
// wait for a later pass, unmarked, in the order Plan returned them.
type DocBuilder struct {
	Kind   string
	Plan   func(stored map[string]StoredDoc) ([]DocPlan, error)
	Budget time.Duration
}

// DocStats counts what a pass did.
type DocStats struct {
	// Built were built; Kept had unchanged inputs; Updated were verified
	// under new inputs; Deferred waited for a later pass; Deleted were
	// removed; Unbuildable were not attempted, their last build having run
	// out of a read budget that would still be exceeded.
	Built, Kept, Updated, Deferred, Deleted, Unbuildable int
}

type docWrite struct {
	kind, key string
	plan      DocPlan
	blob      []byte // nil: mark current, and rewrite inputs when updated
	updated   bool
}

// overBudget reports whether a build failed for running past one of a
// read's fixed budgets (rows, bytes), which a larger history only exceeds
// further; a deadline is not one, since a busy machine can miss it once.
func overBudget(err error) bool {
	if TimelineErrorCode(err) == "query_budget_exceeded" {
		return true
	}
	var projection *timeline.Error
	return errors.As(err, &projection) && projection.Code == "query_budget_exceeded"
}

// RefreshDocs brings the document cache up to date with builders. Documents
// are built before any write, so no write transaction is held while a
// builder reads; the writes then commit together. A document whose build
// fails, and every document of a kind whose plan fails, is removed. Without
// a heartbeat nothing is done: no pass can say what it covered.
func (d *DB) RefreshDocs(builders []DocBuilder, now time.Time) (DocStats, error) {
	var st DocStats
	beat, ok := d.heartbeatValue()
	if !ok {
		return st, nil
	}
	stored, err := d.storedDocs()
	if err != nil {
		return st, wrap(err)
	}
	failed, err := docFailures(d.sql)
	if err != nil {
		return st, wrap(err)
	}
	// failing is what doc_failures holds after the pass: the failures still
	// holding, and the builds that ran out of a budget now.
	failing := map[[2]string]string{}
	var writes []docWrite
	var deletes [][2]string
	var errs []error
	for _, b := range builders {
		have := stored[b.Kind]
		plans, err := b.Plan(have)
		if err != nil {
			errs = append(errs, fmt.Errorf("readindex: plan %s documents: %w", b.Kind, err))
			for key := range have {
				deletes = append(deletes, [2]string{b.Kind, key})
			}
			continue
		}
		start := time.Now()
		wanted := map[string]bool{}
		for _, p := range plans {
			wanted[p.Key] = true
			prev, exists := have[p.Key]
			same := exists && prev.Version == p.Version
			if same && prev.Inputs == p.Inputs {
				writes = append(writes, docWrite{kind: b.Kind, key: p.Key, plan: p})
				st.Kept++
				continue
			}
			id := [2]string{b.Kind, p.Key}
			if inputs, ok := failed[id]; ok && p.Unbuildable != nil && p.Unbuildable(inputs) {
				failing[id] = inputs
				st.Unbuildable++
				continue
			}
			if b.Budget > 0 && time.Since(start) > b.Budget {
				st.Deferred++
				continue
			}
			if same && p.Verify != nil && p.Verify() {
				writes = append(writes, docWrite{kind: b.Kind, key: p.Key, plan: p, updated: true})
				continue
			}
			doc, err := p.Build()
			if err == nil && len(doc) > maxDocBytes {
				err = fmt.Errorf("document is %d bytes", len(doc))
			}
			if err != nil {
				if overBudget(err) {
					failing[id] = p.Inputs
				}
				errs = append(errs, fmt.Errorf("readindex: build %s document: %w", b.Kind, err))
				if exists {
					deletes = append(deletes, [2]string{b.Kind, p.Key})
				}
				continue
			}
			writes = append(writes, docWrite{kind: b.Kind, key: p.Key, plan: p, blob: encodeLine(doc)})
		}
		for key := range have {
			if !wanted[key] {
				deletes = append(deletes, [2]string{b.Kind, key})
			}
		}
	}
	if err := d.commitDocs(writes, deletes, failing, beat, now, &st); err != nil {
		errs = append(errs, err)
	}
	return st, errors.Join(errs...)
}

// commitDocs marks what the pass found current with the heartbeat it
// started from. An ingest since then wrote a later heartbeat, which leaves
// these documents out of v1_doc until the next pass.
func (d *DB) commitDocs(writes []docWrite, deletes [][2]string, failing map[[2]string]string, beat int64, now time.Time, st *DocStats) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return wrap(err)
	}
	defer tx.Rollback()
	// Read the committed set under the write lock. Another pass may have
	// finished while this one was building its documents.
	previous, err := docFailures(tx)
	if err != nil {
		return wrap(err)
	}
	for id := range previous {
		if _, keep := failing[id]; !keep {
			if _, err := tx.Exec(`DELETE FROM doc_failures WHERE kind=? AND key=?`, id[0], id[1]); err != nil {
				return wrap(err)
			}
		}
	}
	for id, inputs := range failing {
		if old, ok := previous[id]; ok && old == inputs {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO doc_failures(kind, key, inputs) VALUES(?, ?, ?)
			ON CONFLICT(kind,key) DO UPDATE SET inputs=excluded.inputs`, id[0], id[1], inputs); err != nil {
			return wrap(err)
		}
	}
	for _, w := range writes {
		var err error
		switch {
		case w.blob != nil:
			_, err = tx.Exec(`INSERT OR REPLACE INTO doc_cache(kind, key, version, built_at, checked_at, inputs, json) VALUES(?, ?, ?, ?, ?, ?, ?)`,
				w.kind, w.key, w.plan.Version, now.UnixNano(), beat, w.plan.Inputs, w.blob)
			st.Built++
		case w.updated:
			_, err = tx.Exec(`UPDATE doc_cache SET inputs=?1, checked_at=?2 WHERE kind=?3 AND key=?4 AND (inputs<>?1 OR checked_at<>?2)`, w.plan.Inputs, beat, w.kind, w.key)
			st.Updated++
		default:
			_, err = tx.Exec(`UPDATE doc_cache SET checked_at=?1 WHERE kind=?2 AND key=?3 AND checked_at<>?1`, beat, w.kind, w.key)
		}
		if err != nil {
			return wrap(err)
		}
	}
	for _, k := range deletes {
		res, err := tx.Exec(`DELETE FROM doc_cache WHERE kind=? AND key=?`, k[0], k[1])
		if err != nil {
			return wrap(err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			st.Deleted++
		}
	}
	return wrap(tx.Commit())
}

func (d *DB) heartbeatValue() (int64, bool) {
	var v string
	if d.sql.QueryRow(`SELECT value FROM meta WHERE key='ingest_heartbeat_at'`).Scan(&v) != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	return n, err == nil
}

// docFailures is the documents whose last build ran out of a read budget,
// with the inputs it was planned with.
func docFailures(q querier) (map[[2]string]string, error) {
	out := map[[2]string]string{}
	err := scanRows(q, `SELECT kind, key, inputs FROM doc_failures`, func(r *sql.Rows) error {
		var kind, key, inputs string
		if err := r.Scan(&kind, &key, &inputs); err != nil {
			return err
		}
		out[[2]string{kind, key}] = inputs
		return nil
	})
	return out, err
}

func (d *DB) storedDocs() (map[string]map[string]StoredDoc, error) {
	out := map[string]map[string]StoredDoc{}
	err := scanRows(d.sql, `SELECT kind, key, version, built_at, checked_at, inputs FROM doc_cache`, func(r *sql.Rows) error {
		var kind, key string
		var doc StoredDoc
		var built, checked int64
		if err := r.Scan(&kind, &key, &doc.Version, &built, &checked, &doc.Inputs); err != nil {
			return err
		}
		doc.BuiltAt, doc.CheckedAt = time.Unix(0, built).UTC(), time.Unix(0, checked).UTC()
		if out[kind] == nil {
			out[kind] = map[string]StoredDoc{}
		}
		out[kind][key] = doc
		return nil
	})
	return out, err
}

// Doc is one cached document's bytes, as the CLI printed them, whether or
// not it is current.
func (d *DB) Doc(kind, key string) ([]byte, StoredDoc, bool, error) {
	var doc StoredDoc
	var built, checked int64
	var blob []byte
	err := d.sql.QueryRow(`SELECT version, built_at, checked_at, inputs, json FROM doc_cache WHERE kind=? AND key=?`, kind, key).Scan(&doc.Version, &built, &checked, &doc.Inputs, &blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, doc, false, nil
	}
	if err != nil {
		return nil, doc, false, wrap(err)
	}
	doc.BuiltAt, doc.CheckedAt = time.Unix(0, built).UTC(), time.Unix(0, checked).UTC()
	body, err := decodeLine(blob)
	if err != nil {
		return nil, doc, false, err
	}
	return body, doc, true, nil
}

// Boundary is the trace snapshot boundary a timeline read opens at: the
// cache identity, the destructive-change epoch and the trace watermark.
type Boundary struct {
	CacheID   string `json:"cache_id"`
	Epoch     int64  `json:"epoch"`
	Watermark int64  `json:"watermark"`
}

// TimelineBoundary is the boundary a timeline read made now would take.
func (d *DB) TimelineBoundary() (Boundary, error) {
	var b Boundary
	var epoch string
	err := d.sql.QueryRow(`SELECT (SELECT value FROM meta WHERE key='timeline_cache_id'), (SELECT value FROM meta WHERE key='timeline_trace_epoch'), COALESCE(MAX(rowid), 0) FROM trace`).Scan(&b.CacheID, &epoch, &b.Watermark)
	if err != nil {
		return b, wrap(err)
	}
	if b.Epoch, err = strconv.ParseInt(epoch, 10, 64); err != nil {
		return b, wrap(err)
	}
	return b, nil
}

// HistoryMark changes whenever a row is added to, replaced in or removed
// from the history a session list counts from, and never takes a value it
// had before: session state, findings, enforcement records and alignment
// history through the change counter their triggers advance
// (historyTriggers), and trace through its rowid bounds and the timeline
// epoch every trace deletion advances.
func (d *DB) HistoryMark() (string, error) {
	var mark string
	err := d.sql.QueryRow(historyMarkQuery).Scan(&mark)
	return mark, wrap(err)
}

// historyMarkQuery reads each rowid bound in its own subquery: SQLite finds
// a lone MIN or MAX of the rowid at the table's end, but computes the two
// together by scanning every row.
const historyMarkQuery = `SELECT
	COALESCE((SELECT value FROM meta WHERE key='history_changes'), '0') || '/' ||
	COALESCE((SELECT MIN(rowid) FROM trace), 0) || ':' || COALESCE((SELECT MAX(rowid) FROM trace), 0) || ':' ||
	COALESCE((SELECT value FROM meta WHERE key='timeline_trace_epoch'), '')`
