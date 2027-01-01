package readindex

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Queries for the read verbs that used to scan the history files themselves
// (doctor, trace, status's hook history): a bounded walk over trace rows and
// the enforcement sink's newest lines.

// traceScanBatch is how many rows one EachTrace query reads. Rows are decoded
// after their result set closes, because the store's one connection serves
// one statement at a time and a body lookup is a statement.
const traceScanBatch = 256

// TraceScan selects the trace rows EachTrace visits.
type TraceScan struct {
	// Since and Until bound the record time, inclusively; zero is unbounded.
	Since, Until time.Time
	// Providers keeps only rows of these providers (claude-code, codex or
	// muse); empty keeps every row.
	Providers []string
	// Newest visits the newest row first; otherwise the oldest, in the order
	// the trace files are read (time, then file, then offset).
	Newest bool
	// Headers reads each row without its bodies: every JSON string the store
	// keeps in the bodies table reads as "". The line stays valid JSON and
	// keeps every short field, and no body is loaded.
	Headers bool
	// Prefilter, when set, skips a row whose header line (as Headers reads
	// it) it rejects, before any body is loaded. It may test only what a
	// record's short fields hold: a string longer than 4 KiB reads as "". It
	// is called from several goroutines at once and must keep no state.
	Prefilter func(header []byte) bool
	// Deadline, when set, stops the scan once it has passed, checked before
	// each batch, with ErrTraceScanDeadline.
	Deadline time.Time
}

// ErrTraceScanDeadline is a scan stopped at its deadline before it reached
// every row it selects.
var ErrTraceScanDeadline = errors.New("readindex: trace scan ran past its deadline")

// traceCursor is the position of the last row a batch returned.
type traceCursor struct {
	ts  int64
	key string
	off int64
}

// EachTrace calls each with the trace lines q selects, in q's order, until
// each returns false. A row that cannot be decoded is passed as an empty
// line, which every trace reader skips as unreadable. each may query the
// store.
func (d *DB) EachTrace(q TraceScan, each func(line []byte) bool) error {
	where := ` WHERE ts_ns >= ? AND ts_ns <= ?`
	args := []any{sinceKey(q.Since), untilKey(q.Until)}
	if len(q.Providers) > 0 {
		where += ` AND provider IN (` + placeholders(len(q.Providers)) + `)`
		args = append(args, strArgs(q.Providers)...)
	}
	order, after := ` ORDER BY ts_ns, file_key, offset`, ` AND (ts_ns, file_key, offset) > (?, ?, ?)`
	if q.Newest {
		order, after = ` ORDER BY ts_ns DESC, file_key DESC, offset DESC`, ` AND (ts_ns, file_key, offset) < (?, ?, ?)`
	}
	var cur *traceCursor
	for {
		if !q.Deadline.IsZero() && !time.Now().Before(q.Deadline) {
			return ErrTraceScanDeadline
		}
		query, batchArgs := `SELECT ts_ns, file_key, offset, line FROM trace`+where, slices.Clone(args)
		if cur != nil {
			query += after
			batchArgs = append(batchArgs, cur.ts, cur.key, cur.off)
			// The time index alone finds where to go on. With the window's own
			// bound every batch would walk all the rows before it again.
			if q.Newest {
				batchArgs[1] = cur.ts
			} else {
				batchArgs[0] = cur.ts
			}
		}
		query += order + ` LIMIT ?`
		batchArgs = append(batchArgs, traceScanBatch)
		var blobs [][]byte
		var last traceCursor
		if err := scanRows(d.sql, query, func(r *sql.Rows) error {
			var b []byte
			if err := r.Scan(&last.ts, &last.key, &last.off, &b); err != nil {
				return err
			}
			blobs = append(blobs, b)
			return nil
		}, batchArgs...); err != nil {
			return err
		}
		headers := d.traceHeaders(blobs, q)
		for i, b := range blobs {
			line := headers[i]
			if q.Prefilter != nil {
				if line == nil {
					continue
				}
				if !q.Headers && hasBodies(b) {
					line = d.traceLine(b, false)
				}
			}
			if !each(line) {
				return nil
			}
		}
		if len(blobs) < traceScanBatch {
			return nil
		}
		cur = &last
	}
}

// traceHeaders decodes a batch as a scan first sees it, with nil for each row
// the prefilter skips. Rows do not depend on each other, and decoding them is
// most of a long scan, so the batch is shared among the processors.
func (d *DB) traceHeaders(blobs [][]byte, q TraceScan) [][]byte {
	out := make([][]byte, len(blobs))
	var next atomic.Int64
	var group sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), 8, len(blobs)/16+1) {
		group.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= len(blobs) {
					return
				}
				line := d.traceLine(blobs[i], q.Headers || q.Prefilter != nil)
				if q.Prefilter == nil || q.Prefilter(line) {
					out[i] = line
				}
			}
		})
	}
	group.Wait()
	return out
}

// untilKey is until in Unix nanoseconds; the zero time means no bound.
func untilKey(until time.Time) int64 {
	if until.IsZero() {
		return math.MaxInt64
	}
	return tsKey(until)
}

// traceLine decodes one stored trace line, whole or as its skeleton; a corrupt
// row reads as an empty line.
func (d *DB) traceLine(blob []byte, headers bool) []byte {
	var line []byte
	var err error
	if headers && hasBodies(blob) {
		line, err = traceSkeleton(context.Background(), d.sql, blob)
	} else {
		line, err = decodeStored(context.Background(), d.sql, blob)
	}
	if err != nil {
		return []byte{}
	}
	return line
}

// traceSkeleton is a line with bodies (hasBodies) with its bodies left out:
// each cut string reads as "". q loads the dictionary its frame names, as for
// decodeStored.
func traceSkeleton(ctx context.Context, q rowQuerier, blob []byte) ([]byte, error) {
	payload, err := storedPayload(ctx, q, blob)
	if err != nil {
		return nil, err
	}
	n, k := binary.Uvarint(payload)
	if k <= 0 || n > uint64(len(payload)/33) {
		return nil, errCorruptLine
	}
	payload = payload[k:]
	for range n {
		_, k := binary.Uvarint(payload)
		if k <= 0 || len(payload) < k+32 {
			return nil, errCorruptLine
		}
		payload = payload[k+32:]
	}
	return payload, nil
}

// OpenEmpty is the store of a machine with no OpenBox home: it holds no
// record and lives in memory, so a read verb answers "nothing recorded"
// without creating the home. It is complete (nothing was left unread) and
// must never be ingested into: it has no folder for the ingest lock.
func OpenEmpty() (*DB, error) {
	s, err := sql.Open("sqlite", "file::memory:")
	if err != nil {
		return nil, fmt.Errorf("readindex: open: %w", err)
	}
	// One connection: each new connection to :memory: is its own database.
	s.SetMaxOpenConns(1)
	if err := migrate(s, ""); err != nil {
		s.Close()
		return nil, err
	}
	d := &DB{sql: s}
	d.alignmentReady.Store(true)
	d.timelineFresh.Store(true)
	return d, nil
}

// TraceComplete reports whether the last ingest this handle ran, or loaded
// the published result of, read every trace file (with the alignment and
// session-state files read beside them). A reader that would conclude from a
// record's absence -- a hook that never fired, a provider never observed --
// checks it first: a file the ingest could not read may hold that record.
func (d *DB) TraceComplete() bool { return d.timelineFresh.Load() }

// NewestEnforcementLines returns the last n lines of the enforcement sink in
// the order the sink was written (segment, then offset), oldest first: what
// the tail of the file showed when it was one file.
func (d *DB) NewestEnforcementLines(n int) ([][]byte, error) {
	if n <= 0 {
		return nil, nil
	}
	blobs, err := d.blobs(`SELECT line FROM enforcements ORDER BY seq DESC, offset DESC LIMIT ?`, n)
	if err != nil {
		return nil, err
	}
	slices.Reverse(blobs)
	return storedLines(blobs), nil
}
