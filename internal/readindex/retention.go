package readindex

import (
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// Retention has two tiers, both rolling by whole UTC days
// (devconfig.RetentionStartDay):
//
//   - Content rows (trace and their bodies, alignment, raw findings and
//     enforcement rows) keep today and the RetentionDays-1 days before it.
//     A findings or enforcement day leaving the window is first folded into
//     rule rollups, its content-free tier.
//   - Content-free decision rows (advisories and rollups) keep
//     devconfig.AggregateRetentionDaysFor(RetentionDays) days.
//
// Size never deletes a day inside the window: past
// devconfig.StoreSoftLimitBytes the caller warns (StoreBytes), nothing more.
// Settings and configuration are not rows here and are never pruned.

// applyRetention prunes the store at now, at the end of an ingest. Days are
// folded only when fold is set (every findings and enforcement file was read).
// Freed pages go back to the file system, a bounded number per pass.
func (d *DB) applyRetention(src Sources, now time.Time, fold bool) error {
	days := src.retentionDays()
	start := devconfig.RetentionStartDay(now, days)
	var errs []error
	if fold {
		_, err := d.foldBefore(start, src.Rollup)
		errs = append(errs, err)
	}
	_, err := d.pruneContent(start.UnixNano())
	errs = append(errs, err)
	aggregate := UTCDay(now).AddDate(0, 0, -(devconfig.AggregateRetentionDaysFor(days) - 1))
	_, err = d.pruneAggregates(aggregate)
	errs = append(errs, err)
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return d.returnFreePages()
}

// vacuumPagesPerPass bounds the free pages one pass returns to the file
// system: returning them holds the write lock, so a large prune is returned
// over several passes (2048 pages is 8 MiB at the default page size).
var vacuumPagesPerPass = 2048

// returnFreePages returns up to vacuumPagesPerPass free pages to the file
// system. A store whose vacuum mode keeps freed pages (IncrementalVacuum)
// reuses them instead and takes no lock here.
func (d *DB) returnFreePages() error {
	var free, mode int
	if err := d.sql.QueryRow(`PRAGMA freelist_count`).Scan(&free); err != nil || free == 0 {
		return err
	}
	if err := d.sql.QueryRow(`PRAGMA auto_vacuum`).Scan(&mode); err != nil || mode != 2 {
		return err
	}
	_, err := d.sql.Exec(`PRAGMA incremental_vacuum(` + strconv.Itoa(vacuumPagesPerPass) + `)`)
	return err
}

// pruneContent deletes trace and alignment rows recorded before start, and
// the bodies no remaining trace row links to, in one transaction.
func (d *DB) pruneContent(start int64) (bool, error) {
	// A tick with nothing to prune takes no write lock. A trace record with
	// no time (tsKey's minimum) belongs to no day, so the day rule cannot age
	// it; the trace writer always stamps one, so only a hand-written line has
	// none.
	var due bool
	if err := d.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM trace WHERE ts_ns < ?1 AND ts_ns > ?2) OR EXISTS(SELECT 1 FROM alignment WHERE ts_ns < ?1) OR EXISTS(SELECT 1 FROM sessions WHERE backup_id<>'' AND updated_at_ns < ?1)`, start, math.MinInt64).Scan(&due); err != nil {
		return false, err
	}
	if !due && !d.bodiesOrphaned.Load() {
		return false, nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`DELETE FROM trace WHERE ts_ns < ? AND ts_ns > ?`, start, int64(math.MinInt64))
	if err != nil {
		return false, err
	}
	traceRows, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if traceRows > 0 {
		if err := invalidateTimeline(tx); err != nil {
			return false, err
		}
	}
	res, err = tx.Exec(`DELETE FROM alignment WHERE ts_ns < ?`, start)
	if err != nil {
		return false, err
	}
	alignmentRows, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	res, err = tx.Exec(`DELETE FROM sessions WHERE backup_id<>'' AND updated_at_ns < ?`, start)
	if err != nil {
		return false, err
	}
	archivedRows, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	collect := traceRows > 0 || d.bodiesOrphaned.Load()
	var bodyRows int64
	if collect {
		if bodyRows, err = collectBodies(tx); err != nil {
			return false, err
		}
	}
	if traceRows+alignmentRows+bodyRows+archivedRows == 0 {
		if collect {
			d.bodiesOrphaned.Store(false)
		}
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if collect {
		d.bodiesOrphaned.Store(false)
	}
	return true, nil
}

// pruneAggregates deletes advisories and rollups older than the first day the
// analytics window keeps.
func (d *DB) pruneAggregates(start time.Time) (bool, error) {
	var due bool
	if err := d.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM advisories WHERE ts_ns < ?1) OR EXISTS(SELECT 1 FROM rollup_days WHERE utc_day < ?2) OR EXISTS(SELECT 1 FROM rollup_rules WHERE utc_day < ?2)`,
		start.UnixNano(), start.Format(time.DateOnly)).Scan(&due); err != nil || !due {
		return false, err
	}
	var n int64
	for _, q := range []struct {
		sql string
		arg any
	}{
		{`DELETE FROM advisories WHERE ts_ns < ?`, start.UnixNano()},
		{`DELETE FROM rollup_rules WHERE utc_day < ?`, start.Format(time.DateOnly)},
		{`DELETE FROM rollup_days WHERE utc_day < ?`, start.Format(time.DateOnly)},
	} {
		res, err := d.sql.Exec(q.sql, q.arg)
		if err != nil {
			return n > 0, err
		}
		k, err := res.RowsAffected()
		if err != nil {
			return n > 0, err
		}
		n += k
	}
	return n > 0, nil
}
