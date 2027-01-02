package readindex

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/openbox-ai/openbox-shift-left/internal/sealvfs"
	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const maxTimelineInline = 64 << 20

// One timeline read's routing budget. It bounds the rows selected for a
// session, never the whole index; variables so a test can exceed them.
var (
	maxTimelineRows     = 250000
	maxTimelineMetadata = 64 << 20
)

type TimelineError struct {
	Code  string
	cause error
}

func (e *TimelineError) Error() string { return "timeline: " + e.Code }
func (e *TimelineError) Unwrap() error { return e.cause }
func TimelineErrorCode(err error) string {
	var e *TimelineError
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}
func timelineError(code string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || TimelineErrorCode(err) != "" {
		return err
	}
	return &TimelineError{Code: code, cause: err}
}

type SnapshotToken struct {
	Version           int    `json:"v"`
	ProjectionVersion int    `json:"p"`
	SessionRef        string `json:"s"`
	CacheID           string `json:"c"`
	Epoch             int64  `json:"e"`
	Watermark         int64  `json:"w"`
}

func (s SnapshotToken) encode() string {
	b, _ := json.Marshal(s)
	return base64.RawURLEncoding.EncodeToString(b)
}
func decodeSnapshot(token, scope string) (SnapshotToken, error) {
	var s SnapshotToken
	bad := func() (SnapshotToken, error) { return SnapshotToken{}, timelineError("invalid_snapshot", nil) }
	if len(token) == 0 || len(token) > 4096 {
		return bad()
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil {
		return bad()
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&s) != nil || s.encode() != token || s.Version != 1 || s.ProjectionVersion != 1 || s.SessionRef != scope || s.Epoch < 0 || s.Watermark < 0 {
		return bad()
	}
	u, err := uuid.Parse(s.CacheID)
	if err != nil || u.String() != s.CacheID {
		return bad()
	}
	return s, nil
}

type EvidenceRow struct {
	RowID      int64
	FileKey    string
	Offset     int64
	Digest     string
	EvidenceID string
	SessionRef string
	Record     trace.Record
	// line is a line read from its file (the file-only diagnostic path).
	line []byte
	// stored is the row's stored blob, decoded (and any long bodies spliced
	// back) only when the row is visited (timeline_io.go).
	stored   []byte
	routing  timelineRouting
	recorded int64
}

type Snapshot struct {
	scopes       map[string]bool
	Encoded      string
	Boundary     SnapshotToken
	Rows         []EvidenceRow
	RecordedAsOf time.Time
	Unscoped     int
	// Truncated is set when a trace file was only indexed up to its budget.
	Truncated bool
}

func evidenceIdentity(scope, key string, offset int64, digest string) string {
	b, _ := json.Marshal([]any{scope, key, offset, digest})
	return fmt.Sprintf("e1_%x", sha256.Sum256(b))
}

// timelineTransaction uses a separate read-only connection with BEGIN DEFERRED.
// Ingestion retains its existing immediate write transactions.
func (d *DB) timelineTransaction(ctx context.Context) (*sql.DB, *sql.Tx, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if d == nil || d.sql == nil {
		return nil, nil, timelineError("index_unavailable", nil)
	}
	uri, err := sealvfs.FileURI(d.path)
	if err != nil {
		return nil, nil, timelineError("index_unavailable", err)
	}
	s, err := sql.Open("sqlite", uri+"mode=ro&_pragma=busy_timeout(1500)&_pragma=query_only(ON)&"+storeMmapPragma+"&_txlock=deferred")
	if err != nil {
		return nil, nil, timelineError("index_unavailable", err)
	}
	s.SetMaxOpenConns(1)
	tx, err := s.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		s.Close()
		return nil, nil, timelineError("index_unavailable", err)
	}
	return s, tx, nil
}

func snapshotBoundary(ctx context.Context, tx *sql.Tx, scope string) (SnapshotToken, error) {
	s := SnapshotToken{Version: 1, ProjectionVersion: 1, SessionRef: scope}
	var version, epoch string
	err := tx.QueryRowContext(ctx, `SELECT (SELECT value FROM meta WHERE key='schema_version'),(SELECT value FROM meta WHERE key='timeline_cache_id'),(SELECT value FROM meta WHERE key='timeline_trace_epoch'),COALESCE(MAX(rowid),0) FROM trace`).Scan(&version, &s.CacheID, &epoch, &s.Watermark)
	if err != nil || version != strconv.Itoa(schemaVersion) {
		return s, timelineError("index_unavailable", err)
	}
	s.Epoch, err = strconv.ParseInt(epoch, 10, 64)
	if err != nil || s.Epoch < 0 {
		return s, timelineError("index_unavailable", err)
	}
	if _, err := uuid.Parse(s.CacheID); err != nil {
		return s, timelineError("index_unavailable", err)
	}
	return s, nil
}

// scopedMetadata is the routing a timeline read needs for one session: every
// row of the sessions its continuity links could join, and the complete link
// components of the selected sessions' rows. Ownership is decided per
// component, so resolving it over these rows gives the same answer as
// resolving it over the whole index, at the cost of this session rather than
// of every session retained.
type scopedMetadata struct {
	ctx       context.Context
	tx        *sql.Tx
	watermark int64
	seen      map[int64]bool
	rows      []EvidenceRow
	size      int
}

const timelineMetadataColumns = `SELECT rowid,file_key,offset,line_sha256,routing,ts_ns FROM trace WHERE rowid<=? AND `

// load adds the rows a query selects that were not already read, and returns
// only those. The read budget bounds what one session's read retains.
func (m *scopedMetadata) load(where string, args ...any) ([]EvidenceRow, error) {
	rows, err := m.tx.QueryContext(m.ctx, timelineMetadataColumns+where, append([]any{m.watermark}, args...)...)
	if err != nil {
		return nil, timelineError("index_unavailable", err)
	}
	defer rows.Close()
	var added []EvidenceRow
	// A routing compressed with a dictionary this process has not read yet
	// loads it through the transaction, which cannot run a query while this
	// result set is open: such rows are decoded once it is closed.
	var deferred []int
	var stored [][]byte
	for rows.Next() {
		var row EvidenceRow
		var routing []byte
		if err := rows.Scan(&row.RowID, &row.FileKey, &row.Offset, &row.Digest, &routing, &row.recorded); err != nil {
			return nil, err
		}
		if m.seen[row.RowID] {
			continue
		}
		m.seen[row.RowID] = true
		envelope, err := decodeRouting(m.ctx, nil, routing)
		if err != nil {
			deferred, stored = append(deferred, len(added)), append(stored, routing)
		}
		m.size += len(row.FileKey) + len(row.Digest) + len(envelope) + 64
		if len(m.rows)+len(added) >= maxTimelineRows || m.size > maxTimelineMetadata {
			return nil, timelineError("query_budget_exceeded", nil)
		}
		if err == nil && json.Unmarshal(envelope, &row.routing) != nil {
			return nil, timelineError("index_unavailable", nil)
		}
		added = append(added, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i, at := range deferred {
		envelope, err := decodeRouting(m.ctx, m.tx, stored[i])
		if err != nil || json.Unmarshal(envelope, &added[at].routing) != nil {
			return nil, timelineError("index_unavailable", err)
		}
		if m.size += len(envelope); m.size > maxTimelineMetadata {
			return nil, timelineError("query_budget_exceeded", nil)
		}
	}
	// Historic routing did not mark worktree-window members. Recover their
	// stage from the bounded stored header without hydrating content bodies.
	for i := range added {
		row := &added[i]
		if !row.routing.needsMemberStage() {
			continue
		}
		var blob []byte
		if err := m.tx.QueryRowContext(m.ctx, `SELECT line FROM trace WHERE rowid=?`, row.RowID).Scan(&blob); err != nil {
			return nil, timelineError("index_unavailable", err)
		}
		var header []byte
		var err error
		if hasBodies(blob) {
			header, err = traceSkeleton(m.ctx, m.tx, blob)
		} else {
			header, err = decodeStored(m.ctx, m.tx, blob)
		}
		var rec struct {
			Stage string `json:"stage"`
		}
		if err != nil || json.Unmarshal(header, &rec) != nil {
			return nil, timelineError("evidence_unreadable", err)
		}
		member := rec.Stage == timeline.WorktreeMemberStage
		row.routing.WorktreeMember = &member
	}
	m.rows = append(m.rows, added...)
	return added, nil
}

// loadEach runs one IN query per batch of values, staying under SQLite's
// bound-parameter limit.
func (m *scopedMetadata) loadEach(column string, values []string) ([]EvidenceRow, error) {
	var added []EvidenceRow
	for from := 0; from < len(values); from += 500 {
		batch := values[from:min(from+500, len(values))]
		args := make([]any, len(batch))
		for i, v := range batch {
			args[i] = v
		}
		rows, err := m.load(column+`<>'' AND `+column+` IN (`+strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")+`)`, args...)
		if err != nil {
			return nil, err
		}
		added = append(added, rows...)
	}
	return added, nil
}

// neighbors lists the sessions a continuity link could join to member: its own
// context, and every session naming member as its context.
func (m *scopedMetadata) neighbors(member string) ([]string, error) {
	var out []string
	for _, q := range []string{
		`SELECT DISTINCT session_context FROM trace WHERE rowid<=? AND session_ref=? AND session_context<>''`,
		`SELECT DISTINCT session_ref FROM trace WHERE rowid<=? AND session_context=? AND session_context<>''`,
	} {
		rows, err := m.tx.QueryContext(m.ctx, q, m.watermark, member)
		if err != nil {
			return nil, timelineError("index_unavailable", err)
		}
		for rows.Next() {
			var ref string
			if err = rows.Scan(&ref); err != nil {
				break
			}
			out = append(out, ref)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// sessionScopes loads sessions until no selected session has an unloaded
// neighbor, then selects exactly as timelineSessionScopes does over the whole
// index: every link of a selected session is then visible, and each loaded
// session's anchor is built from all of its rows.
func (m *scopedMetadata) sessionScopes(scope string) (map[string]bool, error) {
	loaded := map[string]bool{}
	pending := []string{scope}
	for {
		for _, ref := range pending {
			if loaded[ref] {
				continue
			}
			loaded[ref] = true
			if _, err := m.load(`session_ref=?`, ref); err != nil {
				return nil, err
			}
		}
		pending = pending[:0]
		routes := make([]timelineRouting, len(m.rows))
		for i, row := range m.rows {
			routes[i] = row.routing
		}
		members := timelineSessionScopes(routes, scope)
		for member := range members {
			refs, err := m.neighbors(member)
			if err != nil {
				return nil, err
			}
			for _, ref := range refs {
				if !loaded[ref] {
					pending = append(pending, ref)
				}
			}
		}
		if len(pending) == 0 {
			return members, nil
		}
	}
}

// components completes the link components of the selected sessions' rows.
func (m *scopedMetadata) components(scopes map[string]bool) error {
	invocations, launches := map[string]bool{}, map[string]bool{}
	var frontier []EvidenceRow
	for _, row := range m.rows {
		if scopes[row.routing.SessionRef] {
			frontier = append(frontier, row)
		}
	}
	for len(frontier) > 0 {
		var newInvocations, newLaunches []string
		for _, row := range frontier {
			if v := row.routing.Invocation; v != "" && !invocations[v] {
				invocations[v] = true
				newInvocations = append(newInvocations, v)
			}
			if v := row.routing.launchKey(); v != "" && !launches[v] {
				launches[v] = true
				newLaunches = append(newLaunches, v)
			}
		}
		byInvocation, err := m.loadEach("link_invocation", newInvocations)
		if err != nil {
			return err
		}
		byLaunch, err := m.loadEach("link_launch", newLaunches)
		if err != nil {
			return err
		}
		frontier = append(byInvocation, byLaunch...)
	}
	return nil
}

// readScopedMetadata returns, in rowid order, the rows that may belong to
// scope's timeline with each row's owner, the selected sessions, and how many
// retained activity observations lack exact ownership: the unattributed rows
// linked to this session, plus the activity rows carrying no session and no
// link that name the same tool and tool session id as one of its own rows:
// such a row could be this session's, one from another tool session could not.
func readScopedMetadata(ctx context.Context, tx *sql.Tx, scope string, watermark int64) (rows []EvidenceRow, owners []string, scopes map[string]bool, unscoped int, err error) {
	m := &scopedMetadata{ctx: ctx, tx: tx, watermark: watermark, seen: map[int64]bool{}}
	if scopes, err = m.sessionScopes(scope); err != nil {
		return nil, nil, nil, 0, err
	}
	if err = m.components(scopes); err != nil {
		return nil, nil, nil, 0, err
	}
	slices.SortFunc(m.rows, func(a, b EvidenceRow) int { return cmp.Compare(a.RowID, b.RowID) })
	routes := make([]timelineRouting, len(m.rows))
	for i, row := range m.rows {
		routes[i] = row.routing
	}
	owners = resolveTimelineScopes(routes)
	for i, row := range m.rows {
		if owners[i] == "" && row.routing.Version == 1 {
			unscoped++
		}
	}
	natives := toolSessions(m.rows, owners, scopes)
	for native := range natives {
		var unlinked int
		if err = tx.QueryRowContext(ctx, unlinkedToolSessionCount, native.id, native.provider, watermark).Scan(&unlinked); err != nil {
			return nil, nil, nil, 0, timelineError("index_unavailable", err)
		}
		unscoped += unlinked
	}
	return m.rows, owners, scopes, unscoped, nil
}

// unlinkedToolSessionCount counts one tool session's activity rows that carry
// no session and no link, through trace_unlinked_session.
const unlinkedToolSessionCount = `SELECT COUNT(*) FROM trace WHERE session_id=? AND provider=? AND rowid<=? AND session_ref='' AND link_invocation='' AND link_launch='' AND activity_version=1`

// toolSession is one tool's own session id.
type toolSession struct{ provider, id string }

// toolSessions are the tool sessions the selected sessions' own rows name.
func toolSessions(rows []EvidenceRow, owners []string, scopes map[string]bool) map[toolSession]bool {
	out := map[toolSession]bool{}
	for i, row := range rows {
		if scopes[owners[i]] && row.routing.Provider != "" && row.routing.NativeSession != "" {
			out[toolSession{row.routing.Provider, row.routing.NativeSession}] = true
		}
	}
	return out
}

// ReadSnapshot copies immutable scoped rows inside one deferred transaction.
// No projection or file-backed body read occurs while that transaction is open.
func (d *DB) ReadSnapshot(ctx context.Context, scope, token string) (result *Snapshot, err error) {
	defer func() {
		err = normalizeTimelineDBError(err)
		if err != nil {
			result = nil
		}
	}()
	if !timelineSessionRef.MatchString(scope) {
		return nil, timelineError("invalid_query", nil)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var requested SnapshotToken
	if token != "" {
		requested, err = decodeSnapshot(token, scope)
		if err != nil {
			return nil, err
		}
	}
	s, tx, err := d.timelineTransaction(ctx)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	defer tx.Rollback()
	current, err := snapshotBoundary(ctx, tx, scope)
	if err != nil {
		return nil, err
	}
	if token == "" {
		var ready string
		if !d.timelineFresh.Load() || tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='timeline_ingest_ready'`).Scan(&ready) != nil || ready != "1" {
			return nil, timelineError("index_unavailable", nil)
		}
		requested = current
	} else {
		if requested.CacheID != current.CacheID || requested.Epoch != current.Epoch {
			return nil, timelineError("snapshot_expired", nil)
		}
		if requested.Watermark > current.Watermark {
			return nil, timelineError("invalid_snapshot", nil)
		}
	}
	all, owners, scopes, unscoped, err := readScopedMetadata(ctx, tx, scope, requested.Watermark)
	if err != nil {
		return nil, err
	}
	result = &Snapshot{Encoded: requested.encode(), Boundary: requested, scopes: scopes, Unscoped: unscoped}
	var truncated string
	if e := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='timeline_trace_truncated'`).Scan(&truncated); e != nil && !errors.Is(e, sql.ErrNoRows) {
		return nil, e
	}
	result.Truncated = truncated == "1"
	for i, row := range all {
		if !scopes[owners[i]] {
			continue
		}
		row.SessionRef = owners[i]
		row.EvidenceID = evidenceIdentity(row.SessionRef, row.FileKey, row.Offset, row.Digest)
		result.Rows = append(result.Rows, row)
		at := time.Unix(0, row.recorded).UTC()
		if at.After(result.RecordedAsOf) {
			result.RecordedAsOf = at
		}
	}
	if result.RecordedAsOf.IsZero() {
		result.RecordedAsOf = time.Unix(0, 0).UTC()
	}
	// Batch exact rowids only after resolving all ownership candidates.
	byID := map[int64]int{}
	for i, row := range result.Rows {
		byID[row.RowID] = i
	}
	inlineBytes := 0
	for from := 0; from < len(result.Rows); from += 500 {
		end := min(from+500, len(result.Rows))
		args := make([]any, 0, end-from)
		for _, row := range result.Rows[from:end] {
			args = append(args, row.RowID)
		}
		q := `SELECT rowid,line FROM trace WHERE rowid IN (` + strings.TrimSuffix(strings.Repeat("?,", len(args)), ",") + `)`
		rows, e := tx.QueryContext(ctx, q, args...)
		if e != nil {
			return nil, e
		}
		for rows.Next() {
			var id int64
			var blob []byte
			if e = rows.Scan(&id, &blob); e != nil {
				break
			}
			// Lines stay compressed until their row is visited, and long
			// bodies stay in the bodies table, so a snapshot stays small.
			result.Rows[byID[id]].stored = blob
			inlineBytes += len(blob)
			if inlineBytes > maxTimelineInline {
				e = timelineError("query_budget_exceeded", nil)
				break
			}
		}
		if e == nil {
			e = rows.Err()
		}
		rows.Close()
		if e != nil {
			return nil, e
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

type SnapshotStatus struct {
	Valid          bool `json:"valid"`
	Expired        bool `json:"expired"`
	HasNewEvidence bool `json:"has_new_evidence"`
}

// CheckSnapshot reads routing metadata only. It never hydrates bodies or
// advances the supplied snapshot, including when newer evidence exists.
func (d *DB) CheckSnapshot(ctx context.Context, scope, encoded string) (status SnapshotStatus, err error) {
	defer func() { err = normalizeTimelineDBError(err) }()
	if !timelineSessionRef.MatchString(scope) {
		return status, timelineError("invalid_query", nil)
	}
	requested, err := decodeSnapshot(encoded, scope)
	if err != nil {
		return status, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	s, tx, err := d.timelineTransaction(ctx)
	if err != nil {
		return status, err
	}
	defer s.Close()
	defer tx.Rollback()
	current, err := snapshotBoundary(ctx, tx, scope)
	if err != nil {
		return status, err
	}
	if current.CacheID != requested.CacheID || current.Epoch != requested.Epoch {
		status.Expired = true
		return status, nil
	}
	if requested.Watermark > current.Watermark {
		return status, timelineError("invalid_snapshot", nil)
	}
	status.Valid = true
	// Only an activity row can be new evidence: when every row since the
	// snapshot is something else (a process's own start record), the
	// session's rows need not be read to say so.
	var activity bool
	if requested.Watermark < current.Watermark {
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM trace WHERE rowid > ? AND rowid <= ? AND activity_version = 1)`, requested.Watermark, current.Watermark).Scan(&activity); err != nil {
			return SnapshotStatus{}, err
		}
	}
	if activity {
		rows, owners, scopes, _, e := readScopedMetadata(ctx, tx, scope, current.Watermark)
		if e != nil {
			return SnapshotStatus{}, e
		}
		for i, row := range rows {
			if row.RowID > requested.Watermark && scopes[owners[i]] && row.routing.listVisible() {
				status.HasNewEvidence = true
				break
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return SnapshotStatus{}, err
	}
	return status, nil
}

func normalizeTimelineDBError(err error) error {
	if err == nil || TimelineErrorCode(err) != "" || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return timelineError("index_unavailable", err)
}
