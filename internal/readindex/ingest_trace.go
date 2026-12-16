package readindex

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const tracePrefix = "trace/"

// traceFiles lists the files trace.Read reads, keyed by file_key: the path
// relative to dir with any .gz suffix removed. When a day exists both plain
// and gzipped (mid-sweep), the plain file wins.
func traceFiles(dir string) (map[string]string, error) {
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() {
			continue
		}
		switch {
		case strings.HasSuffix(n, ".jsonl"):
			out[n] = n
		case strings.HasSuffix(n, ".jsonl.gz"):
			key := strings.TrimSuffix(n, ".gz")
			if _, ok := out[key]; !ok {
				out[key] = n
			}
		}
	}
	// Plain wins even when listed after its .gz (it cannot be: "x.jsonl" sorts
	// before "x.jsonl.gz", but do not rely on ReadDir's order).
	for key := range out {
		if _, err := os.Stat(filepath.Join(dir, key)); err == nil {
			out[key] = key
		}
	}
	lms, err := os.ReadDir(filepath.Join(dir, "lms"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range lms {
		n := e.Name()
		if e.Type().IsRegular() && strings.HasPrefix(n, "trace-") && strings.HasSuffix(n, ".jsonl") {
			out["lms/"+n] = filepath.Join("lms", n)
		}
	}
	return out, nil
}

// ingestTrace stores every trace line whole, with its routing metadata. Rows
// stay when their file leaves: the store is the record, and only retention
// removes them.
func (d *DB) ingestTrace(dir string, isLMS func(trace.Record) bool) error {
	return d.ingestTraceFiles(dir, isLMS, d.ingestTraceFile)
}

func (d *DB) ingestTraceFiles(dir string, isLMS func(trace.Record) bool, ingestFile func(lineFile, cursor, bool) error) error {
	return d.ingestTraceFilesUntil(dir, isLMS, time.Now().Add(traceIngestBudget), ingestFile)
}

func (d *DB) ingestTraceFilesUntil(dir string, isLMS func(trace.Record) bool, deadline time.Time, ingestFile func(lineFile, cursor, bool) error) error {
	if dir == "" {
		return nil
	}
	files, err := traceFiles(dir)
	if err != nil {
		return fmt.Errorf("readindex: trace: %w", err)
	}
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	known, err := d.cursorsWithPrefix(tracePrefix)
	if err != nil {
		return err
	}
	bases, err := d.retiredBases(tracePrefix)
	if err != nil {
		return err
	}
	codec, err := loadTraceCodec(d.sql)
	if err != nil {
		return err
	}
	var errs []error
	wasTruncated := d.truncatedTrace()
	truncatedKeys := []string{}
	// The pass's trace budget: past it, a changed file is left for the next
	// pass, once at least one file has been read.
	read := false
	for _, key := range keys {
		var w *traceWriter
		release := func() {
			if w != nil {
				w.close()
				w = nil
			}
		}
		lf := lineFile{
			source:   tracePrefix + key,
			path:     filepath.Join(dir, filepath.FromSlash(files[key])),
			base:     bases[tracePrefix+key],
			clear:    d.clearTrace(key),
			flush:    release,
			deadline: deadline,
			row: func(tx *sql.Tx, off int64, line []byte) error {
				line = bytes.TrimSuffix(line, []byte{'\r'})
				if len(bytes.TrimSpace(line)) == 0 {
					return nil
				}
				// Decoded exactly as trace.Read decodes it, so the index holds
				// the records the reader would return and counts match.
				var rec trace.Record
				if json.Unmarshal(line, &rec) != nil {
					return nil
				}
				lms := 0
				if isLMS != nil && isLMS(rec) {
					lms = 1
				}
				routing := timelineRoute(rec)
				envelope, err := json.Marshal(routing)
				if err != nil {
					return err
				}
				if w == nil {
					if w, err = newTraceWriter(tx); err != nil {
						return err
					}
				}
				skel, refs, bodies := splitBodies(line)
				res, err := w.insert.Exec(
					key, off, tsKey(rec.TS), rec.SessionID, rec.RunID, TraceSource(rec.Stage, rec.Lane, rec.Proc), lms, codec.blob(skel, refs), fmt.Sprintf("%x", sha256.Sum256(line)), routing.Provider, routing.SessionRef, codec.routingBlob(envelope),
					routing.SessionContext, routing.Invocation, routing.launchKey(), routing.Version)
				if err != nil {
					return err
				}
				// A row the insert ignored (already stored) adds nothing more.
				if n, err := res.RowsAffected(); err != nil || n != 1 {
					return err
				}
				rowid, err := res.LastInsertId()
				if err != nil {
					return err
				}
				if err := w.link(rowid, refs, bodies); err != nil {
					return err
				}
				if err := w.indexHookRecord(rowid, routing.Provider, rec); err != nil {
					return err
				}
				if s, ok := searchFields(line, rec, routing, key, off); ok {
					return w.search.index(rowid, s)
				}
				return nil
			},
		}
		cur, have := known[tracePrefix+key]
		ingestCurrent := func() error {
			defer release()
			return ingestFile(lf, cur, have)
		}
		// An unchanged inode, size and mtime is not opened, so a tick with
		// nothing new reads no trace. A rewrite that keeps all three is not
		// noticed until the file next changes.
		if fi, err := os.Lstat(lf.path); err == nil && unchanged(fi, cur, have) {
			if wasTruncated[key] {
				truncatedKeys = append(truncatedKeys, key)
			}
			continue
		}
		if read && !time.Now().Before(deadline) {
			errs = append(errs, fmt.Errorf("readindex: trace %s: %w", key, errTraceIncomplete))
			continue
		}
		read = true
		err := ingestCurrent()
		if errors.Is(err, fs.ErrNotExist) {
			// Rotation may replace a listed plain file with its gzip sibling.
			// Reconcile once; only confirmed logical-source removal drops rows.
			current, listErr := traceFiles(dir)
			if listErr != nil {
				err = listErr
			} else if name, exists := current[key]; exists {
				lf.path = filepath.Join(dir, filepath.FromSlash(name))
				err = ingestCurrent()
			} else {
				err = d.dropSource(lf.source, nil)
			}
		}
		if errors.Is(err, errTraceBudget) {
			// Its readable prefix is indexed; the rest is a coverage gap, not
			// a failure that would keep every session's timeline unavailable.
			truncatedKeys, err = append(truncatedKeys, key), nil
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("readindex: trace %s: %w", key, err))
		}
	}
	if err := d.storeTruncatedTrace(truncatedKeys); err != nil {
		errs = append(errs, err)
	}
	for s := range known {
		if _, ok := files[s[len(tracePrefix):]]; ok {
			continue
		}
		// The file left (retired after ingest, or swept): its rows stay.
		if err := d.dropSource(s, nil); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// truncatedTrace is the set of trace files the last pass left over budget.
// A file skipped as unchanged keeps its place in it.
func (d *DB) truncatedTrace() map[string]bool {
	var raw string
	var keys []string
	out := map[string]bool{}
	if d.sql.QueryRow(`SELECT value FROM meta WHERE key='timeline_trace_truncated_files'`).Scan(&raw) == nil && json.Unmarshal([]byte(raw), &keys) == nil {
		for _, k := range keys {
			out[k] = true
		}
	}
	return out
}

func (d *DB) storeTruncatedTrace(keys []string) error {
	raw, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	_, err = d.sql.Exec(`INSERT OR REPLACE INTO meta(key,value) VALUES('timeline_trace_truncated',?), ('timeline_trace_truncated_files',?)`, metaFlag(len(keys) > 0), string(raw))
	return err
}

// clearTrace deletes a replaced file's rows (those of its current
// generation); their body links go with them and the bodies themselves at
// the next retention pass.
func (d *DB) clearTrace(key string) func(tx *sql.Tx, from int64) error {
	return func(tx *sql.Tx, from int64) error {
		result, err := tx.Exec(`DELETE FROM trace WHERE file_key=? AND offset>=?`, key, from)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		d.bodiesOrphaned.Store(true)
		return invalidateTimeline(tx)
	}
}

// Every destructive mutation shares the transaction that advances the epoch.
func invalidateTimeline(tx *sql.Tx) error {
	result, err := tx.Exec(`UPDATE meta SET value=CAST(value AS INTEGER)+1 WHERE key='timeline_trace_epoch' AND CAST(value AS INTEGER)<9223372036854775807`)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return fmt.Errorf("readindex: invalid timeline epoch")
	}
	return err
}

// tsKey is t in Unix nanoseconds, clamped where UnixNano is undefined, so a
// record with no time (the zero time) sorts first, as trace.Read sorts it.
func tsKey(t time.Time) int64 {
	switch {
	case t.Year() < 1678:
		return math.MinInt64
	case t.Year() > 2261:
		return math.MaxInt64
	}
	return t.UnixNano()
}
