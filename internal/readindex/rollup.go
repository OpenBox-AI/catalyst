package readindex

import (
	"database/sql"
	"time"
)

// UTCDay is midnight UTC of t's UTC date.
func UTCDay(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// RuleRollup is one rule's counts on one UTC day, as review counts them.
type RuleRollup struct {
	Kind, Rule, Category string
	// LastAt is when the rule last fired that day.
	LastAt                                                                   time.Time
	Blocked, AllowedOnce, AllowedAlways, FalseAlarm, RealAttack, UsefulBlock int
}

// FindingRow is one stored findings line and the session file it came from.
type FindingRow struct {
	Ref  string
	Line []byte
}

// RollupFunc counts one UTC day's raw findings and enforcement lines into rule
// rollups. The CLI supplies it so the counting code is the one review uses.
type RollupFunc func(day time.Time, findings []FindingRow, enforcementLines [][]byte) ([]RuleRollup, error)

// foldBefore folds every day before start into rollups and deletes its raw
// findings and enforcement rows, one transaction per day. Older days live only
// in rollups, which a reader finds by day (RuleRollups), never by recomputing
// this boundary: a window widened after a day was folded leaves it folded.
// A nil fn keeps every raw row.
func (d *DB) foldBefore(start time.Time, fn RollupFunc) (folded bool, err error) {
	if fn == nil {
		return false, nil
	}
	days, err := d.daysBefore(start)
	if err != nil {
		return false, err
	}
	for _, day := range days {
		if err := d.foldDay(day, fn); err != nil {
			return folded, err
		}
		folded = true
	}
	return folded, nil
}

// daysBefore lists the distinct UTC days, oldest first, holding raw findings
// or enforcement rows before cutoff.
func (d *DB) daysBefore(cutoff time.Time) ([]time.Time, error) {
	var out []time.Time
	err := scanRows(d.sql, `SELECT ts_ns FROM findings WHERE ts_ns < ?1 UNION SELECT ts_ns FROM enforcements WHERE ts_ns < ?1 ORDER BY 1`, func(r *sql.Rows) error {
		var ns int64
		if err := r.Scan(&ns); err != nil {
			return err
		}
		if day := UTCDay(time.Unix(0, ns)); len(out) == 0 || !out[len(out)-1].Equal(day) {
			out = append(out, day)
		}
		return nil
	}, cutoff.UnixNano())
	return out, err
}

func (d *DB) foldDay(day time.Time, fn RollupFunc) error {
	from, to := day.UnixNano(), day.AddDate(0, 0, 1).UnixNano()
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var findings []FindingRow
	if err := scanRows(tx, `SELECT session_ref, line FROM findings WHERE ts_ns >= ? AND ts_ns < ? ORDER BY ts_ns, file, offset`, func(r *sql.Rows) error {
		f, err := scanFinding(r)
		if err != nil {
			return err
		}
		findings = append(findings, f)
		return nil
	}, from, to); err != nil {
		return err
	}
	var lines [][]byte
	if err := scanRows(tx, `SELECT line FROM enforcements WHERE ts_ns >= ? AND ts_ns < ? ORDER BY seq, offset`, func(r *sql.Rows) error {
		var l []byte
		if err := r.Scan(&l); err != nil {
			return err
		}
		lines = append(lines, storedLine(l))
		return nil
	}, from, to); err != nil {
		return err
	}
	rollups, err := fn(day, findings, lines)
	if err != nil {
		return err
	}
	key := day.Format(time.DateOnly)
	for _, r := range rollups {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO rollup_rules(utc_day, kind, rule, blocked, allowed_once, allowed_always, false_alarm, real_attack, category, last_ts_ns, useful_block) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			key, r.Kind, r.Rule, r.Blocked, r.AllowedOnce, r.AllowedAlways, r.FalseAlarm, r.RealAttack, r.Category, r.LastAt.UnixNano(), r.UsefulBlock); err != nil {
			return err
		}
	}
	for _, q := range []string{
		`INSERT OR IGNORE INTO rollup_days(utc_day) VALUES(?3)`,
		`DELETE FROM findings WHERE ts_ns >= ?1 AND ts_ns < ?2`,
		`DELETE FROM enforcements WHERE ts_ns >= ?1 AND ts_ns < ?2`,
	} {
		if _, err := tx.Exec(q, from, to, key); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// scanRows runs query and calls each per row, closing the rows before it
// returns: the index has one connection, so an open result set would block
// the next statement.
func scanRows(q querier, query string, each func(*sql.Rows) error, args ...any) error {
	rows, err := q.Query(query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := each(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
