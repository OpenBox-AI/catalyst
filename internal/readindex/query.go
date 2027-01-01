package readindex

import (
	"database/sql"
	"math"
	"strings"
	"time"
)

// sinceKey is since in Unix nanoseconds; the zero time means everything.
func sinceKey(since time.Time) int64 {
	if since.IsZero() {
		return math.MinInt64
	}
	return tsKey(since)
}

// The orders below reproduce the file readers': store.ReadAll stable-sorts by
// time over files in name order; the enforcement sink is read in file order
// (the legacy undated file, then dated segments by day and number);
// trace.Read stable-sorts by time over relative names in order.

// FindingsSince returns the findings lines recorded at or after since.
func (d *DB) FindingsSince(since time.Time) ([]FindingRow, error) {
	return d.findings(`SELECT session_ref, line FROM findings WHERE ts_ns >= ? ORDER BY ts_ns, file, offset`, sinceKey(since))
}

// FindingsWhere returns, in FindingsSince's order, the findings lines
// recorded at or after since whose outcome is in outcomes: the rows a reader
// that skips every other outcome would keep, without reading the rest.
func (d *DB) FindingsWhere(since time.Time, outcomes []string) ([]FindingRow, error) {
	if len(outcomes) == 0 {
		return nil, nil
	}
	return d.findings(`SELECT session_ref, line FROM findings WHERE ts_ns >= ? AND outcome IN (`+placeholders(len(outcomes))+`) ORDER BY ts_ns, file, offset`,
		append([]any{sinceKey(since)}, strArgs(outcomes)...)...)
}

func (d *DB) findings(query string, args ...any) ([]FindingRow, error) {
	var out []FindingRow
	err := scanRows(d.sql, query, func(r *sql.Rows) error {
		f, err := scanFinding(r)
		if err != nil {
			return err
		}
		out = append(out, f)
		return nil
	}, args...)
	return out, err
}

// FindingCountsBySession counts the findings recorded at or after since
// whose outcome is in outcomes, by session reference.
func (d *DB) FindingCountsBySession(since time.Time, outcomes []string) (map[string]int, error) {
	return d.findingCounts("session_ref", since, time.Time{}, outcomes)
}

// FindingCountsByCategory counts the findings recorded at or after since
// and at or before until (zero: unbounded) whose outcome is in outcomes, by
// their openbox_safety category ("" when it has none, or one that is not a
// string).
func (d *DB) FindingCountsByCategory(since, until time.Time, outcomes []string) (map[string]int, error) {
	return d.findingCounts("category", since, until, outcomes)
}

func (d *DB) findingCounts(column string, since, until time.Time, outcomes []string) (map[string]int, error) {
	out := map[string]int{}
	if len(outcomes) == 0 {
		return out, nil
	}
	err := scanRows(d.sql, `SELECT `+column+`, COUNT(*) FROM findings WHERE ts_ns >= ? AND ts_ns <= ? AND outcome IN (`+placeholders(len(outcomes))+`) GROUP BY `+column,
		func(r *sql.Rows) error {
			var key string
			var n int
			if err := r.Scan(&key, &n); err != nil {
				return err
			}
			out[key] = n
			return nil
		}, append([]any{sinceKey(since), untilKey(until)}, strArgs(outcomes)...)...)
	return out, err
}

// scanFinding reads a (session_ref, line) row. A corrupt line reads as empty,
// which store.ParseLine rejects as it rejects any unreadable line.
func scanFinding(r *sql.Rows) (FindingRow, error) {
	var f FindingRow
	var blob []byte
	if err := r.Scan(&f.Ref, &blob); err != nil {
		return f, err
	}
	f.Line = storedLine(blob)
	return f, nil
}

// EnforcementLinesSince returns the trimmed enforcement lines recorded at or
// after since.
func (d *DB) EnforcementLinesSince(since time.Time) ([][]byte, error) {
	blobs, err := d.blobs(`SELECT line FROM enforcements WHERE ts_ns >= ? ORDER BY seq, offset`, sinceKey(since))
	return storedLines(blobs), err
}

// AdvisoryLinesSince returns the advisory lines recorded at or after since,
// oldest first; one time keeps the sink's segment and line order.
func (d *DB) AdvisoryLinesSince(since time.Time) ([][]byte, error) {
	blobs, err := d.blobs(`SELECT line FROM advisories WHERE ts_ns >= ? ORDER BY ts_ns, seq, offset`, sinceKey(since))
	return storedLines(blobs), err
}

func storedLines(blobs [][]byte) [][]byte {
	out := make([][]byte, len(blobs))
	for i, b := range blobs {
		out[i] = storedLine(b)
	}
	return out
}

// blobs collects one blob column, closing the result set before returning.
func (d *DB) blobs(query string, args ...any) ([][]byte, error) {
	var out [][]byte
	err := scanRows(d.sql, query, func(r *sql.Rows) error {
		var b []byte
		if err := r.Scan(&b); err != nil {
			return err
		}
		out = append(out, b)
		return nil
	}, args...)
	return out, err
}

// RuleRollups sums the per-day rollups of the UTC days in [fromDay, toDay)
// per rule. Category is the latest day's non-empty category; LastAt is the
// latest firing.
func (d *DB) RuleRollups(fromDay, toDay time.Time) ([]RuleRollup, error) {
	var out []RuleRollup
	err := scanRows(d.sql, `SELECT kind, rule,
		SUM(blocked), SUM(allowed_once), SUM(allowed_always), SUM(false_alarm), SUM(real_attack), SUM(useful_block), MAX(last_ts_ns),
		COALESCE((SELECT c.category FROM rollup_rules c WHERE c.kind = r.kind AND c.rule = r.rule AND c.category != ''
			AND c.utc_day >= ?1 AND c.utc_day < ?2 ORDER BY c.utc_day DESC LIMIT 1), '')
		FROM rollup_rules r WHERE utc_day >= ?1 AND utc_day < ?2 GROUP BY kind, rule ORDER BY kind, rule`, func(r *sql.Rows) error {
		var x RuleRollup
		var last int64
		if err := r.Scan(&x.Kind, &x.Rule, &x.Blocked, &x.AllowedOnce, &x.AllowedAlways, &x.FalseAlarm, &x.RealAttack, &x.UsefulBlock, &last, &x.Category); err != nil {
			return err
		}
		x.LastAt = time.Unix(0, last).UTC()
		out = append(out, x)
		return nil
	}, fromDay.Format(time.DateOnly), toDay.Format(time.DateOnly))
	return out, err
}

// SessionRow is one session state file's raw envelope.
type SessionRow struct {
	File     string
	Envelope []byte
	BackupID string
}

// Sessions returns a tool's session state files, newest first.
func (d *DB) Sessions(tool string) ([]SessionRow, error) {
	var out []SessionRow
	err := scanRows(d.sql, `SELECT file, envelope, backup_id FROM sessions WHERE tool = ? ORDER BY updated_at_ns DESC, file`, func(r *sql.Rows) error {
		s, err := scanSessionRow(r)
		if err != nil {
			return err
		}
		out = append(out, s)
		return nil
	}, tool)
	return out, err
}

// TraceLines returns the trace lines at or after since (zero: all) whose
// session or run id is id (empty: all), oldest first. traceDir is not read:
// every line comes whole from the store.
func (d *DB) TraceLines(traceDir string, since time.Time, id string) ([][]byte, error) {
	q := `SELECT line FROM trace WHERE 1=1`
	var args []any
	if !since.IsZero() {
		q += ` AND ts_ns >= ?`
		args = append(args, since.UnixNano())
	}
	if id != "" {
		q += ` AND` + strings.TrimPrefix(traceIDWhere, ` WHERE`)
		args = append(args, id, id)
	}
	q += ` ORDER BY ts_ns, file_key, offset`
	blobs, err := d.blobs(q, args...)
	if err != nil {
		return nil, err
	}
	return d.decodeTraceBlobs(blobs), nil
}

// TraceLinesWhere is TraceLines of one id for the rows prefilter keeps, which
// is tested as TraceScan.Prefilter is. No other row's bodies are read. A row
// that cannot be decoded is returned as an empty line.
func (d *DB) TraceLinesWhere(id string, prefilter func(header []byte) bool) ([][]byte, error) {
	blobs, err := d.blobs(`SELECT line FROM trace`+traceIDWhere+` ORDER BY ts_ns, file_key, offset`, id, id)
	if err != nil {
		return nil, err
	}
	var out [][]byte
	for i, line := range d.traceHeaders(blobs, TraceScan{Prefilter: func(header []byte) bool {
		return len(header) == 0 || prefilter(header)
	}}) {
		if line == nil {
			continue
		}
		if hasBodies(blobs[i]) {
			line = d.traceLine(blobs[i], false)
		}
		out = append(out, line)
	}
	return out, nil
}

// traceIDWhere selects the rows of one non-empty session or run id (bound
// twice) through the id indexes, which hold only rows with an id.
const traceIDWhere = ` WHERE ((session_id = ? AND session_id <> '') OR (run_id = ? AND run_id <> ''))`

// TraceQuery selects one session's or run's trace records for a page.
type TraceQuery struct {
	ID      string    // session or run id
	Source  string    // one TraceSource value; empty means every source
	LMSOnly bool      // only records the trace source callback marked
	Since   time.Time // zero means no lower bound
	AsOf    time.Time // records after it are left out
}

// TracePage returns one page of the records q selects, newest first (the
// exact reverse of trace.Read's order), and how many it selects in all.
// traceDir is not read: every line comes whole from the store.
func (d *DB) TracePage(traceDir string, q TraceQuery, offset, limit int) ([][]byte, int, error) {
	where := traceIDWhere + ` AND ts_ns <= ?`
	if q.ID == "" {
		// Rows without an id are not in the id indexes.
		where = ` WHERE (session_id = ? OR run_id = ?) AND ts_ns <= ?`
	}
	args := []any{q.ID, q.ID, tsKey(q.AsOf)}
	if !q.Since.IsZero() {
		where += ` AND ts_ns >= ?`
		args = append(args, tsKey(q.Since))
	}
	if q.Source != "" {
		where += ` AND source = ?`
		args = append(args, q.Source)
	}
	if q.LMSOnly {
		where += ` AND lms = 1`
	}
	var total int
	if err := d.sql.QueryRow(`SELECT COUNT(*) FROM trace`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	blobs, err := d.blobs(`SELECT line FROM trace`+where+
		` ORDER BY ts_ns DESC, file_key DESC, offset DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	return d.decodeTraceBlobs(blobs), total, nil
}
