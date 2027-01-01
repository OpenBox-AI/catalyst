package readindex

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const maxTimelineLineBytes = 8 << 20

// maxTimelineFileBytes bounds what one read takes from a trace file; a
// variable so a test can exceed it without writing hundreds of megabytes.
var maxTimelineFileBytes int64 = 256 << 20

// errTraceBudget is a read stopping at its byte budget. The writer keeps each
// trace part well under maxTimelineFileBytes; an older single-file day can
// still exceed it, and its readable prefix is kept rather than the whole
// timeline failing.
var errTraceBudget = errors.New("readindex: decompressed trace exceeds query budget")

// A trace file is ingested in chunks: each chunk's rows commit with a cursor
// holding the offset reached and the hash of every byte consumed, so no
// write transaction holds the store's lock for long, and a file one pass
// cannot finish (a cold part of up to 128 MiB) is continued by the next
// rather than started over.
var (
	// traceChunkBytes and traceChunkTime end a chunk, whichever comes first.
	traceChunkBytes int64 = 4 << 20
	traceChunkTime        = 250 * time.Millisecond
	// traceIngestBudget is how long one pass reads trace files. A file the
	// pass leaves unfinished is reported (errTraceIncomplete) and continued
	// next pass; every pass commits at least one chunk.
	traceIngestBudget = 3 * time.Second
)

// errTraceIncomplete is a trace file a pass read only part of within its
// budget. What it read is stored; the next pass continues from its cursor.
var errTraceIncomplete = errors.New("readindex: trace file partly ingested; the next pass continues it")

// OnlyTraceIncomplete reports whether every error a pass returned is a trace
// file left for the next pass, which is progress, not a failure.
func OnlyTraceIncomplete(err error) bool {
	if err == nil {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range joined.Unwrap() {
			if !OnlyTraceIncomplete(e) {
				return false
			}
		}
		return true
	}
	return errors.Is(err, errTraceIncomplete)
}

// incompleteSize is the size a partly ingested trace file's cursor records.
// No stat matches it, so the next pass opens the file instead of skipping it,
// and the file is never retired before it is ingested to its end.
const incompleteSize = -1

// UnscopedTraceGap describes records the timeline could not attribute to a session.
const UnscopedTraceGap = "Some retained observations lack exact session ownership and are excluded."

// TruncatedGap is the coverage gap shown when part of the retained trace was
// beyond a read budget.
const TruncatedGap = "Part of the retained trace exceeded the read limit and is not shown."

type TimelineReadStats struct {
	Files             atomic.Int64
	DecompressedBytes atomic.Int64
}
type timelineStatsKey struct{}

func WithTimelineReadStats(ctx context.Context, stats *TimelineReadStats) context.Context {
	return context.WithValue(ctx, timelineStatsKey{}, stats)
}

func countTimelineFile(ctx context.Context) {
	if stats, ok := ctx.Value(timelineStatsKey{}).(*TimelineReadStats); ok && stats != nil {
		stats.Files.Add(1)
	}
}

// readTimelineLine bounds allocation even for malformed or unterminated lines.
// The returned bytes are valid until the next read from br.
func readTimelineLine(ctx context.Context, br *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		part, err := br.ReadSlice('\n')
		if len(line)+len(part) > maxTimelineLineBytes {
			return nil, fmt.Errorf("readindex: trace line exceeds query budget")
		}
		if len(line) == 0 && !errors.Is(err, bufio.ErrBufferFull) {
			return part, err
		}
		line = append(line, part...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

// countTimelineBytes counts the bytes a visit decoded from the store.
func countTimelineBytes(ctx context.Context, n int) {
	if stats, ok := ctx.Value(timelineStatsKey{}).(*TimelineReadStats); ok && stats != nil {
		stats.DecompressedBytes.Add(int64(n))
	}
}

// VisitEvidence streams one complete record at a time after the snapshot read
// transaction has closed, in snapshot order. Every line comes from the store:
// a line whose long bodies were stored apart is spliced back from the bodies
// table, then checked in full against its digest. dir is not read.
func (d *DB) VisitEvidence(ctx context.Context, dir string, snapshot *Snapshot, visit func(EvidenceRow) error) error {
	return d.visitEvidence(ctx, dir, snapshot, false, visit)
}

// Projection owns its snapshot rows and can release them while building compact
// facts. Public evidence visitors retain their reusable snapshot semantics.
func (d *DB) visitEvidence(ctx context.Context, dir string, snapshot *Snapshot, release bool, visit func(EvidenceRow) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if snapshot == nil {
		return timelineError("invalid_snapshot", nil)
	}
	if release {
		defer func() { snapshot.Rows = nil }()
	}
	var ahead []decodedEvidence
	for i := range snapshot.Rows {
		if i%evidenceBatch == 0 {
			ahead = d.decodeEvidence(ctx, snapshot, snapshot.Rows[i:min(i+evidenceBatch, len(snapshot.Rows))])
		}
		decoded := ahead[i%evidenceBatch]
		row := snapshot.Rows[i]
		if release {
			snapshot.Rows[i] = EvidenceRow{}
			row.routing = timelineRouting{}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if (row.SessionRef != snapshot.Boundary.SessionRef && !snapshot.scopes[row.SessionRef]) || row.EvidenceID != evidenceIdentity(row.SessionRef, row.FileKey, row.Offset, row.Digest) {
			return timelineError("evidence_not_found", nil)
		}
		line := row.line
		if decoded.whole {
			row.Record = decoded.record
			countTimelineBytes(ctx, decoded.bytes)
		} else if row.stored != nil {
			// Decoded now, one row at a time; long bodies are read from the
			// store. A row whose bodies left the store since the snapshot
			// (retention) is unreadable.
			var q rowQuerier
			if d != nil && d.sql != nil {
				q = d.sql
			}
			var err error
			if line, err = decodeStored(ctx, q, row.stored); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return timelineError("evidence_unreadable", err)
			}
			countTimelineBytes(ctx, len(line))
		}
		if !decoded.whole && (!matchesTraceDigest(line, row.Digest) || json.Unmarshal(line, &row.Record) != nil) {
			return timelineError("evidence_unreadable", nil)
		}
		row.line, row.stored = nil, nil
		if err := visit(row); err != nil {
			return err
		}
	}
	return nil
}

// evidenceBatch is how many rows are decoded ahead of the visit.
const evidenceBatch = 64

// decodedEvidence is one row decoded ahead. whole says that its line was read
// in full, matched the row's digest and decoded.
type decodedEvidence struct {
	record trace.Record
	bytes  int
	whole  bool
}

// decodeEvidence decodes and checks rows on all processors: a long session is
// thousands of them, and no row depends on another. It leaves the rows as they
// are, so a later visit checks them again. The visit reads a row that is not
// whole itself and reports what is wrong with it, in its order.
func (d *DB) decodeEvidence(ctx context.Context, snapshot *Snapshot, rows []EvidenceRow) []decodedEvidence {
	out := make([]decodedEvidence, len(rows))
	if d == nil || d.sql == nil {
		return out
	}
	var next atomic.Int64
	var group sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), 8, len(rows)/16+1) {
		group.Go(func() {
			for ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= len(rows) {
					return
				}
				row := &rows[i]
				if row.stored == nil || row.SessionRef != snapshot.Boundary.SessionRef && !snapshot.scopes[row.SessionRef] {
					continue
				}
				line, err := decodeStored(ctx, d.sql, row.stored)
				var record trace.Record
				if err == nil && matchesTraceDigest(line, row.Digest) && json.Unmarshal(line, &record) == nil {
					out[i] = decodedEvidence{record, len(line), true}
				}
			}
		})
	}
	group.Wait()
	return out
}

func matchesTraceDigest(line []byte, digest string) bool {
	return fmt.Sprintf("%x", sha256.Sum256(line)) == digest
}

// ReadEvidence accepts identities only; paths always come from the validated
// scoped snapshot. Callers cannot substitute a current row for an expired one.
func (d *DB) ReadEvidence(ctx context.Context, dir, scope, token, id string) (EvidenceRow, error) {
	rows, err := d.ReadEvidenceRows(ctx, dir, scope, token, []string{id})
	if err != nil {
		return EvidenceRow{}, err
	}
	if len(rows) == 0 {
		return EvidenceRow{}, timelineError("evidence_not_found", nil)
	}
	return rows[0], nil
}

// ReadEvidenceRows reads the named records of one session, in the session's
// order, from a single snapshot: building the snapshot reads the whole
// session, so a caller with several records must not ask for them one by one.
// Records the snapshot does not hold are left out. On an error it returns the
// rows read before it.
func (d *DB) ReadEvidenceRows(ctx context.Context, dir, scope, token string, ids []string) ([]EvidenceRow, error) {
	s, err := d.ReadSnapshot(ctx, scope, token)
	if err != nil {
		return nil, err
	}
	s.Rows = slices.DeleteFunc(s.Rows, func(row EvidenceRow) bool { return !slices.Contains(ids, row.EvidenceID) })
	rows := make([]EvidenceRow, 0, len(s.Rows))
	err = d.VisitEvidence(ctx, dir, s, func(row EvidenceRow) error { rows = append(rows, row); return nil })
	return rows, err
}

type timelineReader struct {
	ctx  context.Context
	r    io.Reader
	left int64
}

func (r *timelineReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if r.left <= 0 {
		return 0, errTraceBudget
	}
	if int64(len(p)) > r.left {
		p = p[:r.left]
	}
	n, err := r.r.Read(p)
	if stats, ok := r.ctx.Value(timelineStatsKey{}).(*TimelineReadStats); ok && stats != nil {
		stats.DecompressedBytes.Add(int64(n))
	}
	r.left -= int64(n)
	return n, err
}

// ingestTraceFile validates every previously consumed byte, not just the head
// or stat. This detects equal-length middle rewrites while allowing identical
// gzip rotation to preserve row identities. Other append-only indexes keep
// their existing cursor policy. It reads until lf.deadline, then leaves the
// rest for the next pass (errTraceIncomplete).
func (d *DB) ingestTraceFile(lf lineFile, cur cursor, have bool) error {
	return d.ingestTraceFileContext(context.Background(), lf, cur, have)
}

func (d *DB) ingestTraceFileContext(ctx context.Context, lf lineFile, cur cursor, have bool) (resultErr error) {
	defer func() {
		// A cancelled transaction can report sql.ErrTxDone after its automatic
		// rollback. Keep the deadline cause without changing a successful commit.
		if resultErr != nil && ctx.Err() != nil {
			resultErr = ctx.Err()
		}
	}()
	f, err := openSource(lf.path)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("readindex: trace is not regular")
	}
	gz := strings.HasSuffix(lf.path, ".gz")
	// A plain trace file is a journal hooks keep appending to, so a pass
	// reads it only as far as it reached when opened: lines appended
	// meanwhile are the next pass's, whose cursor (this open's size and
	// mtime) shows the growth. A gzipped day is closed and read whole.
	stream := func() (*bufio.Reader, func(), error) {
		if gz {
			return streamFrom(f, true)
		}
		return bufio.NewReaderSize(io.LimitReader(f, fi.Size()), 64<<10), func() {}, nil
	}
	br, closeR, err := stream()
	if err != nil {
		return err
	}
	defer func() { closeR() }()
	r := &timelineReader{ctx: ctx, r: br, left: maxTimelineFileBytes + 1}
	h := sha256.New()
	reset := false
	start := int64(0)
	if have {
		if cur.offset < 0 || cur.offset > maxTimelineFileBytes {
			return fmt.Errorf("readindex: invalid trace cursor")
		}
		n, e := io.CopyN(h, r, cur.offset)
		if e != nil && !errors.Is(e, io.EOF) {
			return e
		}
		reset = n != cur.offset || fmt.Sprintf("%x", h.Sum(nil)) != cur.head
		if !reset {
			start = cur.offset
		}
	}
	if reset {
		closeR()
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		br, closeR, err = stream()
		if err != nil {
			return err
		}
		r = &timelineReader{ctx: ctx, r: br, left: maxTimelineFileBytes + 1}
		h.Reset()
	}
	reader := bufio.NewReaderSize(r, 64<<10)
	deadline := lf.deadline
	if deadline.IsZero() {
		deadline = time.Now().Add(traceIngestBudget)
	}
	overBudget := false
	// verify runs before every commit. Past the byte budget nothing beyond
	// what was read is read, so an append there cannot change the stored
	// prefix; the next pass re-verifies that prefix's hash. Growth of a plain
	// file is an append past what this pass reads, so it cannot change what
	// it stored either. Anything else (a file that shrank, or changed at its
	// size, or a path now naming another file) was rewritten under the pass.
	verify := func() error {
		rewritten := func(now os.FileInfo) bool {
			if overBudget || (!gz && now.Size() > fi.Size()) {
				return false
			}
			return now.Size() != fi.Size() || now.ModTime() != fi.ModTime()
		}
		end, err := f.Stat()
		if err != nil {
			return err
		}
		if rewritten(end) {
			return fmt.Errorf("readindex: trace changed during ingestion")
		}
		current, err := os.Stat(lf.path)
		if err != nil || !os.SameFile(fi, current) || rewritten(current) {
			return fmt.Errorf("readindex: trace pathname changed during ingestion")
		}
		return nil
	}
	var tx *sql.Tx
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()
	// commit stores the cursor at off with this chunk's rows. A cursor short
	// of the end records incompleteSize, so the next pass opens the file.
	commit := func(off int64, complete bool) error {
		if lf.flush != nil {
			lf.flush()
		}
		size := fi.Size()
		if !complete {
			size = incompleteSize
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO cursors(source,inode,size,mtime_ns,offset,head_hash) VALUES(?,?,?,?,?,?)`, lf.source, inodeOf(fi), size, fi.ModTime().UnixNano(), off, fmt.Sprintf("%x", h.Sum(nil))); err != nil {
			return err
		}
		err := tx.Commit()
		tx = nil
		return err
	}
	if tx, err = d.sql.BeginTx(ctx, nil); err != nil {
		return err
	}
	// With no cursor, rows of this generation are from a file that has
	// since left (the store keeps them): this file's content replaces them.
	if reset || !have {
		if err = lf.clearRows(tx); err != nil {
			return err
		}
	}
	off := start
	incomplete := false
	chunkFrom, chunkStart := off, time.Now()
	for {
		line, e := readTimelineLine(ctx, reader)
		if errors.Is(e, io.EOF) {
			break
		}
		if errors.Is(e, errTraceBudget) || (e == nil && off+int64(len(line)) > maxTimelineFileBytes) {
			overBudget = true
			break
		}
		if e != nil {
			return e
		}
		if err = lf.store(tx, off, line[:len(line)-1]); err != nil {
			return err
		}
		h.Write(line)
		off += int64(len(line))
		if off-chunkFrom < traceChunkBytes && time.Since(chunkStart) < traceChunkTime {
			continue
		}
		if _, e := reader.Peek(1); e != nil {
			continue // nothing more to read: the loop ends on its next read
		}
		if err := verify(); err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			incomplete = true
			break
		}
		if err := commit(off, false); err != nil {
			return err
		}
		if tx, err = d.sql.BeginTx(ctx, nil); err != nil {
			return err
		}
		chunkFrom, chunkStart = off, time.Now()
	}
	if err := verify(); err != nil {
		return err
	}
	if err := commit(off, !incomplete); err != nil {
		return err
	}
	switch {
	case incomplete:
		return errTraceIncomplete
	case overBudget:
		return errTraceBudget
	}
	return nil
}
