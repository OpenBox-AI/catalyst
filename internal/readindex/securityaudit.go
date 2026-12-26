package readindex

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
)

const (
	auditTable = `CREATE TABLE IF NOT EXISTS security_audits(
		decision_id TEXT NOT NULL, row_id TEXT NOT NULL, ts_ns INTEGER NOT NULL,
		rule_id TEXT NOT NULL, action TEXT NOT NULL, occurrence_id TEXT NOT NULL,
		jev TEXT NOT NULL, miss TEXT NOT NULL, PRIMARY KEY(decision_id,row_id))`
	auditTimeIndex = `CREATE INDEX IF NOT EXISTS security_audits_time ON security_audits(ts_ns DESC,decision_id)`
	auditColumns   = "decision_id,row_id,ts_ns,rule_id,action,occurrence_id,jev,miss"
	maxAudits      = 8192
)

func (d *DB) ingestAudits(dir string, now time.Time) error {
	if dir == "" {
		return nil
	}
	cutoff := now.Add(-decision.AuditWindow)
	path := filepath.Join(dir, decision.AuditFile)
	fi, err := os.Lstat(path)
	if err == nil {
		if !fi.Mode().IsRegular() {
			return errors.New("readindex: invalid audit journal")
		}
		known, err := d.cursorsWithPrefix(decision.AuditFile)
		if err != nil {
			return err
		}
		cur, have := known[decision.AuditFile]
		file := lineFile{source: decision.AuditFile, path: path,
			// The journal compacts by age and size. Observations are
			// immutable and keyed by identity, never by file offset.
			clear: func(*sql.Tx, int64) error { return nil },
			row: func(tx *sql.Tx, _ int64, line []byte) error {
				a, ok := decision.ParseAudit(line)
				if !ok || a.At.Before(cutoff) || a.At.After(now.Add(time.Minute)) {
					return nil
				}
				_, err := tx.Exec(`INSERT OR IGNORE INTO security_audits (`+auditColumns+`) VALUES(?,?,?,?,?,?,?,?)`,
					a.DecisionID, a.RowID, a.At.UnixNano(), a.RuleID, a.Action, a.OccurrenceID, a.Jev, a.Miss)
				return err
			},
		}
		if err := d.ingestFile(file, cur, have); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteAudits(context.Background(), tx, `WHERE ts_ns < ? OR rowid IN
		(SELECT rowid FROM security_audits ORDER BY ts_ns DESC,decision_id LIMIT -1 OFFSET ?)`, cutoff.UnixNano(), maxAudits); err != nil {
		return err
	}
	return tx.Commit()
}

// The online backup API copies free pages too. Scrub both expired observations
// and the remaining rows removed from a staged transfer. Restore the connection
// setting before unrelated retention work can use it.
func deleteAudits(ctx context.Context, tx *sql.Tx, condition string, args ...any) (err error) {
	var mode int
	if err = tx.QueryRowContext(ctx, `PRAGMA secure_delete`).Scan(&mode); err != nil {
		return err
	}
	if mode != 1 {
		if _, err = tx.ExecContext(ctx, `PRAGMA secure_delete=ON`); err != nil {
			return err
		}
		defer func() {
			restore := `PRAGMA secure_delete=OFF`
			if mode == 2 {
				restore = `PRAGMA secure_delete=FAST`
			}
			_, restoreErr := tx.Exec(restore)
			err = errors.Join(err, restoreErr)
		}()
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM security_audits "+condition, args...)
	return err
}

func scanAudit(r interface{ Scan(...any) error }) (decision.Audit, error) {
	var a decision.Audit
	var at int64
	err := r.Scan(&a.DecisionID, &a.RowID, &at, &a.RuleID, &a.Action, &a.OccurrenceID, &a.Jev, &a.Miss)
	a.At = time.Unix(0, at).UTC()
	return a, err
}

func (d *DB) AuditSummary(now time.Time) (decision.AuditSummary, error) {
	var records []decision.Audit
	err := scanRows(d.sql, `SELECT `+auditColumns+` FROM security_audits WHERE ts_ns BETWEEN ? AND ?
		ORDER BY ts_ns DESC,decision_id LIMIT ?`, func(r *sql.Rows) error {
		a, err := scanAudit(r)
		if err == nil {
			records = append(records, a)
		}
		return err
	}, now.Add(-decision.AuditWindow).UnixNano(), now.UnixNano(), maxAudits)
	return decision.SummarizeAudits(records), err
}

// DisputedInterruption permits label-only feedback on a disputed action
// without a trace occurrence. A normal occurrence always uses its own ID.
func (d *DB) DisputedInterruption(id string, now time.Time) (decision.Audit, bool, error) {
	r := d.sql.QueryRow(`SELECT `+auditColumns+` FROM security_audits WHERE decision_id=? AND ts_ns BETWEEN ? AND ?
		AND occurrence_id='' AND rule_id<>'' AND jev='safe' AND action IN ('warn','hold','deny')`,
		id, now.Add(-decision.AuditWindow).UnixNano(), now.UnixNano())
	a, err := scanAudit(r)
	if errors.Is(err, sql.ErrNoRows) {
		return decision.Audit{}, false, nil
	}
	return a, err == nil && a.Valid() && a.Disagrees(), err
}
