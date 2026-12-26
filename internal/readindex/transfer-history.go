package readindex

import (
	"context"
	"database/sql"
	"errors"
	"math"
)

var transferJournalTables = []struct {
	prefix, table, file string
}{
	{tracePrefix, "trace", "file_key"},
	{findingsPrefix, "findings", "file"},
	{alignmentPrefix, "alignment", "file"},
	{enforcementsPrefix, "enforcements", "segment"},
	{advisoriesPrefix, "advisories", "segment"},
}

// SealTransferHistory retires the staged source journals without touching the
// filesystem. Destination writers may reuse their names. The existing
// generation bases keep imported rows and their evidence IDs stable.
func (d *DB) SealTransferHistory(ctx context.Context) error {
	return d.sealTransferHistory(ctx, true)
}

// SealCommittedTransferHistory retires the staged journal generations at
// the snapshot boundary. Incomplete cursors and truncation markers describe
// live source files outside the snapshot, so only their committed rows survive.
func (d *DB) SealCommittedTransferHistory(ctx context.Context) error {
	return d.sealTransferHistory(ctx, false)
}

func (d *DB) sealTransferHistory(ctx context.Context, requireComplete bool) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return wrap(err)
	}
	defer tx.Rollback()
	if requireComplete {
		var incomplete bool
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT value FROM meta WHERE key='timeline_trace_truncated'),'0')<>'0'
			OR EXISTS(SELECT 1 FROM cursors WHERE size=?)`, incompleteSize).Scan(&incomplete); err != nil {
			return wrap(err)
		}
		if incomplete {
			return errors.New("readindex: backup cannot seal incomplete journal history")
		}
	} else if _, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key IN ('timeline_trace_truncated','timeline_trace_truncated_files')`); err != nil {
		return wrap(err)
	}
	// Track surviving rows even if an earlier source was removed and its
	// cursor is already gone. A replacement may clear only the new generation.
	for _, source := range transferJournalTables {
		if _, err := tx.ExecContext(ctx, `INSERT INTO retired_sources(source,base)
			SELECT ? || `+source.file+`, MAX(offset)+1 FROM `+source.table+` GROUP BY `+source.file+`
			ON CONFLICT(source) DO UPDATE SET base=MAX(base,excluded.base)`, source.prefix); err != nil {
			return wrap(err)
		}
	}
	// Local review observations do not travel with transferred history.
	if err := deleteAudits(ctx, tx, ""); err != nil {
		return wrap(err)
	}
	for _, statement := range []string{`DELETE FROM cursors`, `DELETE FROM doc_cache`, `DELETE FROM doc_failures`} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return wrap(err)
		}
	}
	// A desktop may still hold a source or destination snapshot. Its handles
	// are invalid for the transferred store, while evidence digests stay stable.
	if err := resetTimelineIdentity(tx); err != nil {
		return err
	}
	return wrap(tx.Commit())
}

// checkSealedTransferHistory verifies the import boundary before any live
// journal could reuse a logical name from the archive.
func checkSealedTransferHistory(ctx context.Context, db *sql.DB) error {
	var unsafe bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cursors)
		OR EXISTS(SELECT 1 FROM security_audits)
		OR EXISTS(SELECT 1 FROM retired_sources WHERE typeof(base)<>'integer' OR base<0 OR base>?1)
		OR COALESCE((SELECT value FROM meta WHERE key='timeline_trace_truncated'),'0')<>'0'`, int64(math.MaxInt64-(1<<30))).Scan(&unsafe); err != nil {
		return wrap(err)
	}
	if unsafe {
		return errors.New("readindex: backup has unsealed journal history")
	}
	for _, source := range transferJournalTables {
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+source.table+` AS rows
			LEFT JOIN retired_sources AS retired ON retired.source = ? || rows.`+source.file+`
			WHERE typeof(rows.offset)<>'integer' OR rows.offset<0 OR rows.offset>=COALESCE(retired.base,0))`, source.prefix).Scan(&unsafe); err != nil {
			return wrap(err)
		}
		if unsafe {
			return errors.New("readindex: backup journal generation does not cover retained data")
		}
	}
	return nil
}
