package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The local store, openbox.db, is the only long-lived copy of local history:
// the files hooks append are journals it ingests and then deletes. Every
// verb that reads history (status, today, review, session, trace, activity,
// attention, doctor, safety report, atr scan, evidence preserve) and the
// daemon's sweep open it. Hooks never do: they append the journals.

// indexSources names the files the read index is derived from.
func indexSources(home string) readindex.Sources {
	src := readindex.Sources{
		FindingsDir:     store.FindingsDir(store.Dir(home)),
		AuditDir:        store.Dir(home),
		AlignmentDir:    intervention.Dir(home),
		EnforcementPath: hookflow.DefaultEnforcementPath(),
		AdvisoryPath:    hookflow.DefaultAdvisoryPath(),
		TraceDir:        resolveTraceDir(os.Getenv),
		SessionDirs:     map[string]string{},
		Rollup:          rollupDay(home),
		TraceLMS:        lmstrace.IsRecord,
		RetentionDays:   devconfig.RetentionDays(),
	}
	for _, tool := range provider.Supported() {
		if dir, err := constraints.SessionsDir(tool); err == nil {
			src.SessionDirs[tool] = dir
		}
	}
	return src
}

// openIndex opens the local store for a read at now. mode says whether to
// ingest first: the default skips it while the daemon's heartbeat is fresh.
// The error is the store's: it could not be opened, or the ingest this read
// ran failed before the store ever completed one, so it holds nothing it
// could answer from. A store another process is still filling for the first
// time, or one read without ingesting, is returned and reported stale.
func openIndex(home string, now time.Time, mode readindex.ReadMode) (*readindex.DB, readindex.ReadState, error) {
	// No OpenBox home: nothing was ever recorded, and a read must not
	// create the home to say so.
	if _, err := os.Stat(home); errors.Is(err, fs.ErrNotExist) {
		db, err := readindex.OpenEmpty()
		if err != nil {
			return nil, readindex.ReadState{}, fmt.Errorf("local store: %w", err)
		}
		return db, readindex.ReadState{}, nil
	}
	db, ready, st, err := readindex.OpenForRead(home, indexSources(home), now, mode)
	if db == nil {
		return nil, st, fmt.Errorf("local store: %w", err)
	}
	if !ready {
		if err != nil {
			db.Close()
			return nil, st, fmt.Errorf("local store: first ingest: %w", err)
		}
		st.Stale = true
	}
	if err != nil && os.Getenv("OPENBOX_DEBUG") != "" {
		fmt.Fprintln(os.Stderr, "openbox: local store:", err)
	}
	return db, st, nil
}

// openHomeIndex is openIndex under the OpenBox home.
func openHomeIndex(now time.Time, mode readindex.ReadMode) (*readindex.DB, readindex.ReadState, error) {
	home, err := devconfig.Home()
	if err != nil {
		return nil, readindex.ReadState{}, err
	}
	return openIndex(home, now, mode)
}

// withStore opens the local store under the OpenBox home for one read and
// closes it after.
func withStore(mode readindex.ReadMode, read func(*readindex.DB) error) error {
	db, _, err := openHomeIndex(time.Now(), mode)
	if err != nil {
		return err
	}
	defer db.Close()
	return read(db)
}

// storeTraceRecords opens the store and returns the trace records at or after
// since (zero: all) whose header passes prefilter and that match keeps,
// oldest first.
func storeTraceRecords(since time.Time, prefilter func([]byte) bool, match func(trace.Record) bool) ([]trace.Record, error) {
	var recs []trace.Record
	err := withStore(readindex.IngestIfStale, func(db *readindex.DB) error {
		var err error
		recs, _, err = traceRecords(db, readindex.TraceScan{Since: since}, prefilter, match)
		return err
	})
	return recs, err
}

// traceRecords is trace.ReadFiltered answered by the store: the records q
// selects whose header passes prefilter and that match keeps, in q's order,
// and how many rows did not decode as a record. prefilter sees the line
// without its bodies (readindex.TraceScan.Prefilter); nil keeps every row.
func traceRecords(db *readindex.DB, q readindex.TraceScan, prefilter func([]byte) bool, match func(trace.Record) bool) ([]trace.Record, int, error) {
	q.Prefilter = prefilter
	var recs []trace.Record
	skipped := 0
	err := db.EachTrace(q, func(line []byte) bool {
		var r trace.Record
		if json.Unmarshal(line, &r) != nil {
			skipped++
			return true
		}
		if match == nil || match(r) {
			recs = append(recs, r)
		}
		return true
	})
	return recs, skipped, err
}

// noIngestFlag registers --no-ingest on a read verb. The returned func is
// the read mode the parsed flags ask for.
func noIngestFlag(fs *flag.FlagSet) func() readindex.ReadMode {
	off := fs.Bool("no-ingest", false, "answer from the read index as it is, without ingesting new history first")
	return func() readindex.ReadMode {
		if *off {
			return readindex.NoIngest
		}
		return readindex.IngestIfStale
	}
}

// indexReport is the "index" key a document read from a stale index
// carries, so a caller can refresh in the background.
type indexReport struct {
	Stale bool       `json:"stale"`
	AsOf  *time.Time `json:"as_of,omitempty"`
}

func staleIndexReport(st readindex.ReadState) indexReport {
	r := indexReport{Stale: true}
	if !st.AsOf.IsZero() {
		at := st.AsOf.UTC()
		r.AsOf = &at
	}
	return r
}

// printIndexedDocument is printDocument for a document read from the index.
func (a *app) printIndexedDocument(v any, st readindex.ReadState) int {
	if err := indexedDocument(a.stdout, v, st); err != nil {
		return a.errorf("%v", err)
	}
	return exitOK
}

// indexedDocument writes v as a machine document, adding an "index" report
// when st says the index was read stale.
func indexedDocument(w io.Writer, v any, st readindex.ReadState) error {
	line, err := machine.DocumentLine(v)
	if err != nil || !st.Stale {
		if err == nil {
			_, err = w.Write(line)
		}
		return err
	}
	raw, err := json.Marshal(staleIndexReport(st))
	if err != nil {
		return err
	}
	// line is `{...}\n` and always carries schema_version, so the report
	// goes before the closing brace.
	out := make([]byte, 0, len(line)+len(raw)+10)
	out = append(out, line[:len(line)-2]...)
	out = append(out, `,"index":`...)
	out = append(out, raw...)
	out = append(out, "}\n"...)
	_, err = w.Write(out)
	return err
}

// readFindings is the findings recorded at or after since (zero: all), in
// store.ReadAll's order, read from the store.
func readFindings(db *readindex.DB, since time.Time) ([]store.Record, error) {
	rows, err := db.FindingsSince(since)
	return parsedFindings(rows, err)
}

// readFindingsWhere is readFindings keeping only the findings whose outcome
// is in outcomes, and parsing no other.
func readFindingsWhere(db *readindex.DB, since time.Time, outcomes ...[]string) ([]store.Record, error) {
	rows, err := db.FindingsWhere(since, slices.Concat(outcomes...))
	return parsedFindings(rows, err)
}

func parsedFindings(rows []readindex.FindingRow, err error) ([]store.Record, error) {
	if err != nil {
		return nil, err
	}
	out := make([]store.Record, 0, len(rows))
	for _, r := range rows {
		if rec, ok := store.ParseLine(r.Line, r.Ref); ok {
			out = append(out, rec)
		}
	}
	return out, nil
}

// indexedSessions is one tool's usable session states from the index, newest
// first, decoded with the store's own checks. ok is false when the index
// could not answer and the caller must read the store.
func indexedSessions(db *readindex.DB, tool string) ([]sessionRef, bool) {
	dir, _ := constraints.SessionsDir(tool)
	rows, err := db.CurrentSessions(tool, dir)
	if err != nil && dir != "" {
		// Reading historical sessions does not depend on destination provider
		// permissions or setup.
		rows, err = db.CurrentSessions(tool, "")
	}
	if err != nil {
		return nil, false
	}
	out := make([]sessionRef, 0, len(rows))
	for _, r := range rows {
		e, ok := r.Decode(tool)
		if !ok {
			continue
		}
		if s, ok := constraints.StateFromEntry(e); ok {
			out = append(out, sessionRef{tool: tool, state: s, mtime: s.UpdatedAt, backupID: r.BackupID})
		}
	}
	return out, true
}

// addRollups adds the sealed days of a review window: whole UTC days from
// since's day through as_of's day that the index folded into rollups. A
// folded day has no raw rows and a raw day has no rollup, so the two never
// count one record twice, whatever retention window folded the day. A row's
// category is the raw one when it has one.
func addRollups(rows map[string]*reviewRule, db *readindex.DB, since, asOf time.Time) error {
	end := readindex.UTCDay(asOf).AddDate(0, 0, 1)
	if !since.Before(end) {
		return nil
	}
	rollups, err := db.RuleRollups(readindex.UTCDay(since), end)
	if err != nil {
		return err
	}
	for _, ru := range rollups {
		r := reviewRow(rows, ru.Rule, ru.Kind)
		r.Blocked += ru.Blocked
		r.AllowedOnce += ru.AllowedOnce
		r.AllowedAlways += ru.AllowedAlways
		r.FalseAlarm += ru.FalseAlarm
		r.RealAttack += ru.RealAttack
		r.UsefulBlock += ru.UsefulBlock
		if r.Category == "" {
			r.Category = ru.Category
		}
		r.seen(ru.LastAt)
	}
	return nil
}
