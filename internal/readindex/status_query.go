package readindex

import (
	"database/sql"
	"strconv"
	"strings"
	"time"
)

// Queries for status, which needs two counts and the newest few rows, not
// every row of its window. The outcome and verdict names are the caller's:
// the index stores them as written and does not interpret them.

func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?, ", n), ", ") }

func strArgs(vs []string) []any {
	out := make([]any, len(vs))
	for i, v := range vs {
		out[i] = v
	}
	return out
}

// FindingCounts counts the findings at or after since whose outcome is not
// one of exclude, and how many of those have an outcome in blocked.
func (d *DB) FindingCounts(since time.Time, blocked, exclude []string) (total, blockedN int, err error) {
	q := `SELECT COUNT(*), COALESCE(SUM(outcome IN (` + placeholders(len(blocked)) + `)), 0) FROM findings WHERE ts_ns >= ?`
	args := append(strArgs(blocked), sinceKey(since))
	if len(exclude) > 0 {
		q += ` AND outcome NOT IN (` + placeholders(len(exclude)) + `)`
		args = append(args, strArgs(exclude)...)
	}
	err = d.sql.QueryRow(q, args...).Scan(&total, &blockedN)
	return total, blockedN, err
}

// NewestFindings returns up to limit findings at or after since whose outcome
// is in outcomes, newest first; rows with one time keep the readers' file and
// offset order.
func (d *DB) NewestFindings(since time.Time, outcomes []string, limit int) ([]FindingRow, error) {
	var out []FindingRow
	args := append([]any{sinceKey(since)}, strArgs(outcomes)...)
	err := scanRows(d.sql, `SELECT session_ref, line FROM findings WHERE ts_ns >= ? AND outcome IN (`+placeholders(len(outcomes))+`)
		ORDER BY ts_ns DESC, file, offset LIMIT `+strconv.Itoa(limit), func(r *sql.Rows) error {
		f, err := scanFinding(r)
		if err != nil {
			return err
		}
		out = append(out, f)
		return nil
	}, args...)
	return out, err
}

// EnforcementFindingCount counts, for the enforcement records at or after
// since with a verdict in verdicts, each record's findings, or one for a
// record with none.
func (d *DB) EnforcementFindingCount(since time.Time, verdicts []string) (int, error) {
	var n int
	args := append([]any{sinceKey(since)}, strArgs(verdicts)...)
	err := d.sql.QueryRow(`SELECT COALESCE(SUM(CASE WHEN findings = 0 THEN 1 ELSE findings END), 0) FROM enforcements
		WHERE ts_ns >= ? AND verdict IN (`+placeholders(len(verdicts))+`)`, args...).Scan(&n)
	return n, err
}

// EachEnforcementLine calls each with the enforcement lines at or after since
// whose verdict is in verdicts and that carry at least minFindings findings,
// newest first when newest is set (else in the readers' order), until each
// returns false. each must not query the index.
func (d *DB) EachEnforcementLine(since time.Time, verdicts []string, minFindings int, newest bool, each func(line []byte) bool) error {
	order := `ts_ns, seq, offset`
	if newest {
		order = `ts_ns DESC, seq, offset`
	}
	args := append([]any{sinceKey(since), minFindings}, strArgs(verdicts)...)
	rows, err := d.sql.Query(`SELECT line FROM enforcements WHERE ts_ns >= ? AND findings >= ? AND verdict IN (`+
		placeholders(len(verdicts))+`) ORDER BY `+order, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var l []byte
		if err := rows.Scan(&l); err != nil {
			return err
		}
		if !each(storedLine(l)) {
			return nil
		}
	}
	return rows.Err()
}
