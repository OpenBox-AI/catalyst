package trace

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

const dateLayout = "2006-01-02"

// Sweep deletes days outside the retainDays window (see cutoffDate) and any
// staging file an older version's interrupted gzip left. Closed days stay
// plain: the local store ingests them and then deletes them, so this delete
// is only the safety net for a day nothing ingested. Emit never calls this --
// a hook process has a 30s budget and Emit is meant to cost microseconds --
// so Sweep is only ever invoked by a daemon's own ticker, `openbox trace`, or
// `openbox doctor`.
//
// Multiple processes may race to sweep the same directory (a daemon's
// ticker, a concurrent `openbox trace` run); TryLock on .rotate.lock means
// exactly one wins and every other caller returns nil having done nothing.
func (w *Writer) Sweep(retainDays int) (err error) {
	defer func() {
		if recover() != nil {
			err = nil // Sweep is best-effort background hygiene; a panic here
			// must not take down whatever called it. Every step below either
			// fully completes or leaves files untouched, so trying again next
			// sweep is safe.
		}
	}()

	dir := w.Dir
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	fl := flock.New(filepath.Join(dir, ".rotate.lock"))
	locked, lockErr := fl.TryLock()
	if lockErr != nil || !locked {
		// Held by another sweeper right now, or the lock itself couldn't be
		// taken (e.g. a permissions oddity): either way, skip without error --
		// there is always a next sweep.
		return nil
	}
	defer fl.Unlock()

	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	today := now().UTC().Format(dateLayout)

	if err := removeStaleTmp(dir); err != nil {
		return err
	}
	return pruneOutsideRetention(dir, today, retainDays)
}

// removeStaleTmp deletes any *.gz.tmp an older version's sweep left behind
// when it was killed mid-gzip. Nothing reads such a file.
func removeStaleTmp(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".gz.tmp") {
			continue
		}
		// Best-effort: a stale tmp that resists removal (e.g. still open on
		// Windows) is retried on the next sweep, not a hard failure now.
		_ = os.Remove(filepath.Join(dir, e.Name()))
	}
	return nil
}

// pruneOutsideRetention deletes any file (plain, or gzipped by an older
// version) dated before the retainDays window, so a day older than "today
// plus the retainDays-1 days before it" never lingers.
func pruneOutsideRetention(dir, today string, retainDays int) error {
	cutoff, err := cutoffDate(today, retainDays)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := dateFileRE.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		dt, err := time.Parse(dateLayout, m[1])
		if err != nil {
			continue
		}
		if dt.Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name())) // Windows-tolerant: retried next sweep
		}
	}
	return nil
}

// cutoffDate returns the oldest date the retention window keeps: today minus
// (retainDays-1) days, since today itself occupies one of the retainDays
// slots, so 7 keeps today and the six days before it -- the same rolling rule
// as devconfig.RetentionStartDay, which this package cannot import. A window
// below one day keeps today alone: today's file is never deleted.
func cutoffDate(today string, retainDays int) (time.Time, error) {
	t, err := time.Parse(dateLayout, today)
	if err != nil {
		return time.Time{}, err
	}
	return t.AddDate(0, 0, -(max(retainDays, 1) - 1)), nil
}
