package readindex

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// journalIdle is how long a journal must go unmodified before it is retired.
const journalIdle = time.Hour

// RetireJournals deletes the history journals the store has fully ingested,
// so the store is the only long-lived copy, and returns the paths it removed.
// A journal is deleted only when all of these hold:
//
//   - its cursor is at its end: the stat the cursor recorded still matches
//     and every byte up to the end was stored (a partial last line, or a
//     trace file read only up to its budget, is not at its end);
//   - no writer can still pick it. Every writer names its file by the UTC
//     day it writes on and appends to the first file of that day with room,
//     so a file of today, even a full one, can be written again. Enforcement
//     segments go once their day is past; trace parts once their day is at
//     least two days old (a one-day margin over a writer that took its clock
//     before midnight); inference-helper trace files when a newer one exists
//     (their writer appends only to the newest);
//   - for advisory segments, their day is at least two UTC days old: hooks
//     read them by their own cursor (hookflow's findings delta), and a
//     deleted segment is skipped, so an idle provider does not see an
//     advisory older than that;
//   - its mtime is more than an hour before now.
//
// Never deleted: the undated legacy enforcement and advisory files (an older
// openbox and the git action still append to them), trace files with no day
// in their name, per-session findings files (hooks drain them by cursor for
// delivery and dedupe against them) and alignment shards (an approval
// recorded later is appended to the shard of its own day, so a past day's
// shard can still grow).
//
// A deleted journal's rows stay, and its cursor becomes a retirement marker:
// should the same name be written again, the new file is ingested as a new
// generation and never resets the retired one's rows (cursor.go).
func (d *DB) RetireJournals(src Sources, now time.Time) ([]string, error) {
	release, ok, err := acquireIngest(d.dir, 2*time.Second)
	if err != nil || !ok {
		return nil, err
	}
	defer release()
	today := UTCDay(now)
	pastDay := today.AddDate(0, 0, -1).Format(time.DateOnly)
	twoDaysOld := today.AddDate(0, 0, -2).Format(time.DateOnly)
	var removed []string
	var errs []error
	retire := func(r retirer, source, p string) {
		done, err := d.retireJournal(r, source, p, now)
		if done {
			removed = append(removed, p)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	for _, sink := range []struct {
		prefix, path string
		lastDay      string // the newest day whose segments may go
	}{
		{enforcementsPrefix, src.EnforcementPath, pastDay},
		{advisoriesPrefix, src.AdvisoryPath, twoDaysOld},
	} {
		if sink.path == "" {
			continue
		}
		dir, segs, err := listSegments(sink.path)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		r, err := d.retirerFor(sink.prefix)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, seg := range segs {
			if seg.day != "" && seg.day <= sink.lastDay {
				retire(r, sink.prefix+seg.name, filepath.Join(dir, seg.name))
			}
		}
	}
	if src.TraceDir != "" {
		files, err := traceFiles(src.TraceDir)
		if err != nil {
			errs = append(errs, err)
		} else if r, err := d.retirerFor(tracePrefix); err != nil {
			errs = append(errs, err)
		} else {
			for key, name := range retirableTrace(files, twoDaysOld) {
				retire(r, tracePrefix+key, filepath.Join(src.TraceDir, filepath.FromSlash(name)))
			}
		}
	}
	return removed, errors.Join(errs...)
}

// retireInterval is how often journals are retired: nothing needs it
// sooner, since a journal must sit idle for an hour first.
const retireInterval = time.Minute

// RetireJournalsIfDue runs RetireJournals when the last run, by any process,
// is a minute old (or the clock went back past it), and then deletes the
// store's migration backups older than the retention window. It records the
// run in meta and writes no heartbeat, so the daemon's tick and a read
// verb's own ingest share one pace.
func (d *DB) RetireJournalsIfDue(src Sources, now time.Time) ([]string, error) {
	var v string
	if d.sql.QueryRow(`SELECT value FROM meta WHERE key='journals_retired_at'`).Scan(&v) == nil {
		if ns, err := strconv.ParseInt(v, 10, 64); err == nil {
			last := time.Unix(0, ns)
			if !now.Before(last) && now.Sub(last) < retireInterval {
				return nil, nil
			}
		}
	}
	if _, err := d.sql.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES('journals_retired_at', ?)`, strconv.FormatInt(now.UnixNano(), 10)); err != nil {
		return nil, err
	}
	removed, err := d.RetireJournals(src, now)
	return removed, errors.Join(err, d.pruneBackups(devconfig.RetentionStartDay(now, src.retentionDays())))
}

// pruneBackups deletes the migration backups in the store folder taken
// before cutoff: the store's own (<store>.bak-<ns>) and those of an adopted
// older index (index-backup-<ns>.db), and a store set aside because no key
// opens it (<store>.unreadable-<ns>). A name whose time does not parse is
// not a backup this package wrote and stays.
func (d *DB) pruneBackups(cutoff time.Time) error {
	if d.dir == "" {
		return nil
	}
	entries, err := os.ReadDir(d.dir)
	if err != nil {
		return err
	}
	storeBackup := filepath.Base(d.path) + ".bak-"
	var errs []error
	for _, e := range entries {
		name := e.Name()
		stamp, ok := strings.CutPrefix(name, storeBackup)
		if !ok {
			stamp, ok = strings.CutPrefix(name, filepath.Base(d.path)+".unreadable-")
		}
		if !ok {
			if stamp, ok = strings.CutPrefix(name, "index-backup-"); ok {
				stamp, ok = strings.CutSuffix(stamp, ".db")
			}
		}
		if !ok || !e.Type().IsRegular() {
			continue
		}
		ns, err := strconv.ParseInt(stamp, 10, 64)
		if err != nil || !time.Unix(0, ns).Before(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(d.dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("readindex: prune backup %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// retirableTrace are the trace files no writer can still append to: day
// parts dated lastDay or earlier, and every inference-helper file but the
// newest.
func retirableTrace(files map[string]string, lastDay string) map[string]string {
	out := map[string]string{}
	newestLMS := ""
	for key := range files {
		if strings.HasPrefix(key, "lms/") {
			newestLMS = max(newestLMS, key)
		}
	}
	for key, name := range files {
		if strings.HasPrefix(key, "lms/") {
			if key != newestLMS {
				out[key] = name
			}
			continue
		}
		if day, ok := trace.FileDate(path.Base(key)); ok && day <= lastDay {
			out[key] = name
		}
	}
	return out
}

// retirer is what one prefix's sources were ingested to.
type retirer struct {
	known map[string]cursor
	bases map[string]int64
}

func (d *DB) retirerFor(prefix string) (retirer, error) {
	known, err := d.cursorsWithPrefix(prefix)
	if err != nil {
		return retirer{}, err
	}
	bases, err := d.retiredBases(prefix)
	return retirer{known: known, bases: bases}, err
}

// retireJournal deletes p when the rules above allow it and turns its cursor
// into a retirement marker; its rows stay.
func (d *DB) retireJournal(r retirer, source, p string, now time.Time) (bool, error) {
	cur, have := r.known[source]
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !unchanged(fi, cur, have) || now.Sub(fi.ModTime()) <= journalIdle {
		return false, nil
	}
	if strings.HasSuffix(p, ".gz") {
		n, err := gzipLength(p)
		if err != nil || n != cur.offset {
			return false, nil
		}
	} else if cur.offset != fi.Size() {
		return false, nil
	}
	if err := os.Remove(p); err != nil {
		return false, fmt.Errorf("readindex: retire %s: %w", p, err)
	}
	return true, d.retireSource(source, r.bases[source], cur)
}

// gzipLength is the decompressed length of a gzip file.
func gzipLength(p string) (int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return 0, err
	}
	defer zr.Close()
	return io.Copy(io.Discard, zr)
}
