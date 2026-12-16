package readindex

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type FreshTimeline struct {
	Rows     []EvidenceRow
	HasMore  bool
	ReadAt   time.Time
	Unscoped int
	// Truncated is set when older trace was left unread at the byte budget.
	Truncated bool
}

// ReadFreshTimeline is the explicit file-only diagnostic path. Its first pass
// retains routing/digests only; the shared attribution helper selects ownership
// before the bounded page's bodies are read. It makes no snapshot promise.
func ReadFreshTimeline(ctx context.Context, dir, scope string, page int) (FreshTimeline, error) {
	out := FreshTimeline{Rows: []EvidenceRow{}, ReadAt: time.Now().UTC()}
	if !timelineSessionRef.MatchString(scope) || page < 1 || page > maxTimelineRows/10+1 {
		return out, timelineError("invalid_query", nil)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	files, err := traceFiles(dir)
	if err != nil {
		return out, timelineError("evidence_unreadable", err)
	}
	keys := make([]string, 0, len(files))
	for key := range files {
		keys = append(keys, key)
	}
	// Newest first, so the byte budget leaves out the oldest trace.
	sort.Sort(sort.Reverse(sort.StringSlice(keys)))
	var rows []EvidenceRow
	var routes []timelineRouting
	remaining := int64(maxTimelineFileBytes)
	metadata := 0
	for _, key := range keys {
		err = func() error {
			name := files[key]
			f, e := os.Open(filepath.Join(dir, name))
			if e != nil {
				return e
			}
			defer f.Close()
			fi, e := f.Stat()
			if e != nil {
				return e
			}
			if !fi.Mode().IsRegular() {
				return timelineError("evidence_unreadable", nil)
			}
			br, closeR, e := streamFrom(f, strings.HasSuffix(name, ".gz"))
			if e != nil {
				return e
			}
			defer closeR()
			r := &timelineReader{ctx: ctx, r: br, left: remaining}
			reader := bufio.NewReaderSize(r, 64<<10)
			off := int64(0)
			for {
				line, e := readTimelineLine(ctx, reader)
				if errors.Is(e, io.EOF) {
					break
				}
				if errors.Is(e, errTraceBudget) {
					out.Truncated = true
					break
				}
				if e != nil {
					return e
				}
				start := off
				off += int64(len(line))
				line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte{'\n'}), []byte{'\r'})
				var record trace.Record
				if json.Unmarshal(line, &record) != nil {
					continue
				}
				route := timelineRoute(record)
				encoded, _ := json.Marshal(route)
				metadata += len(encoded) + len(key) + 128
				if len(rows) >= maxTimelineRows || metadata > maxTimelineMetadata {
					return timelineError("query_budget_exceeded", nil)
				}
				rows = append(rows, EvidenceRow{FileKey: key, Offset: start, Digest: fmt.Sprintf("%x", sha256.Sum256(line)), recorded: tsKey(record.TS), routing: route})
				routes = append(routes, route)
			}
			remaining = r.left
			return nil
		}()
		if err != nil {
			if TimelineErrorCode(err) != "" {
				return out, err
			}
			return out, timelineError("evidence_unreadable", err)
		}
		if out.Truncated {
			break
		}
	}
	owners := resolveTimelineScopes(routes)
	scopes := timelineSessionScopes(routes, scope)
	// An unowned row counts only when it names the same tool and tool session
	// id as one of this session's rows, as the indexed read counts it.
	natives := toolSessions(rows, owners, scopes)
	var scoped []EvidenceRow
	for i, row := range rows {
		if owners[i] == "" && row.routing.Version == 1 && natives[toolSession{row.routing.Provider, row.routing.NativeSession}] {
			out.Unscoped++
		}
		if !scopes[owners[i]] {
			continue
		}
		row.SessionRef = owners[i]
		row.EvidenceID = evidenceIdentity(row.SessionRef, row.FileKey, row.Offset, row.Digest)
		scoped = append(scoped, row)
	}
	sort.Slice(scoped, func(i, j int) bool {
		if scoped[i].recorded != scoped[j].recorded {
			return scoped[i].recorded > scoped[j].recorded
		}
		return scoped[i].EvidenceID < scoped[j].EvidenceID
	})
	start := min((page-1)*10, len(scoped))
	end := min(start+10, len(scoped))
	out.HasMore = end < len(scoped)
	snapshot := &Snapshot{Boundary: SnapshotToken{SessionRef: scope}, Rows: scoped[start:end], scopes: scopes}
	if err := readFreshLines(ctx, dir, files, snapshot.Rows); err != nil {
		return FreshTimeline{}, err
	}
	byID := map[string]EvidenceRow{}
	err = (*DB)(nil).VisitEvidence(ctx, dir, snapshot, func(r EvidenceRow) error { byID[r.EvidenceID] = r; return nil })
	if err != nil {
		return FreshTimeline{}, err
	}
	for _, row := range snapshot.Rows {
		out.Rows = append(out.Rows, byID[row.EvidenceID])
	}
	return out, nil
}

// readFreshLines reads the page's lines from their trace files, each file
// opened and decompressed once, in offset order.
func readFreshLines(ctx context.Context, dir string, files map[string]string, rows []EvidenceRow) error {
	order := make([]int, len(rows))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool {
		ra, rb := rows[order[a]], rows[order[b]]
		if ra.FileKey != rb.FileKey {
			return ra.FileKey < rb.FileKey
		}
		return ra.Offset < rb.Offset
	})
	for from := 0; from < len(order); {
		end := from + 1
		for end < len(order) && rows[order[end]].FileKey == rows[order[from]].FileKey {
			end++
		}
		name, ok := files[rows[order[from]].FileKey]
		if !ok || !filepath.IsLocal(name) {
			return timelineError("evidence_unreadable", nil)
		}
		if err := readFreshFile(ctx, filepath.Join(dir, name), rows, order[from:end]); err != nil {
			return err
		}
		from = end
	}
	return nil
}

func readFreshFile(ctx context.Context, path string, rows []EvidenceRow, idx []int) error {
	f, err := os.Open(path)
	if err != nil {
		return timelineError("evidence_unreadable", err)
	}
	defer f.Close()
	countTimelineFile(ctx)
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return timelineError("evidence_unreadable", err)
	}
	br, closeR, err := streamFrom(f, strings.HasSuffix(path, ".gz"))
	if err != nil {
		return timelineError("evidence_unreadable", err)
	}
	defer closeR()
	reader := bufio.NewReaderSize(&timelineReader{ctx: ctx, r: br, left: maxTimelineFileBytes}, 64<<10)
	off := int64(0)
	for _, i := range idx {
		if rows[i].Offset < off {
			return timelineError("evidence_unreadable", nil)
		}
		n, err := io.CopyN(io.Discard, reader, rows[i].Offset-off)
		off += n
		if err != nil {
			return timelineError("evidence_unreadable", err)
		}
		line, err := readTimelineLine(ctx, reader)
		if err != nil {
			return timelineError("evidence_unreadable", err)
		}
		off += int64(len(line))
		rows[i].line = bytes.Clone(bytes.TrimSuffix(bytes.TrimSuffix(line, []byte{'\n'}), []byte{'\r'}))
	}
	return nil
}

// ReadArchivedRaw serves the diagnostic page from durable records when the
// original trace files are absent or belong to a different machine.
func (d *DB) ReadArchivedRaw(ctx context.Context, scope string, page int) (FreshTimeline, error) {
	out := FreshTimeline{Rows: []EvidenceRow{}, ReadAt: time.Now().UTC()}
	if page < 1 || page > maxTimelineRows/10+1 {
		return out, timelineError("invalid_query", nil)
	}
	snapshot, err := d.ReadSnapshot(ctx, scope, "")
	if err != nil {
		return out, err
	}
	sort.Slice(snapshot.Rows, func(i, j int) bool {
		if snapshot.Rows[i].recorded != snapshot.Rows[j].recorded {
			return snapshot.Rows[i].recorded > snapshot.Rows[j].recorded
		}
		return snapshot.Rows[i].EvidenceID < snapshot.Rows[j].EvidenceID
	})
	start := min((page-1)*10, len(snapshot.Rows))
	end := min(start+10, len(snapshot.Rows))
	out.HasMore = end < len(snapshot.Rows)
	out.Unscoped, out.Truncated = snapshot.Unscoped, snapshot.Truncated
	snapshot.Rows = snapshot.Rows[start:end]
	err = d.VisitEvidence(ctx, "", snapshot, func(row EvidenceRow) error {
		out.Rows = append(out.Rows, row)
		return nil
	})
	return out, err
}
