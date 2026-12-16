package readindex

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// legacyIndexPath is where the read index lived before the store. The folder
// itself is shared with other caches and is never removed.
func legacyIndexPath(home string) string { return filepath.Join(home, "index", "index.db") }

// legacyStep is a seam a test uses to fail the adoption at a named stage.
var legacyStep = func(stage string) error { return nil }

// droppedLegacyMeta are the meta keys an adopted index does not carry over:
// its schema version, the ingest flags and heartbeat (the raw rows rebuild
// from the files on the next ingest), and the timeline identity.
var droppedLegacyMeta = map[string]bool{
	"schema_version": true, "ingested_once": true, "ingest_heartbeat_at": true,
	"timeline_ingest_ready": true, "alignment_ready": true,
	"timeline_trace_truncated": true, "timeline_trace_truncated_files": true,
	"timeline_cache_id": true, "timeline_trace_epoch": true,
}

// adoptLegacyIndex moves an older <home>/index/index.db into the store on its
// first open; the caller holds the migration lock (prepareSchema). The old
// file is backed up into the store folder with VACUUM INTO, its meta and
// rollups are copied in one transaction, and only then are the old index
// files removed. Raw rows are not copied; the next ingest rebuilds them from
// the files, which still exist. A failure before the commit leaves the old
// file and the backup as they were and the store without read-index tables,
// and Open fails so the next open retries. An old file SQLite refuses for its
// content (not a database, or corrupt) is set aside instead, and the store
// opens empty.
func adoptLegacyIndex(s *sql.DB, home string) error {
	old := legacyIndexPath(home)
	if fi, err := os.Lstat(old); err != nil || !fi.Mode().IsRegular() {
		return nil // none, or another process finished the adoption
	}
	storeDir := filepath.Dir(Path(home))
	adopted, err := hasTable(s, "meta")
	if err != nil {
		return err
	}
	if !adopted {
		err := copyLegacyIndex(s, old, storeDir)
		if !errors.Is(err, errLegacyUnreadable) {
			if err != nil {
				return err
			}
			return removeLegacyIndex(old)
		}
		// Not a lock or a passing failure: the file itself does not read,
		// and would fail every open. It is kept, renamed, for whoever wants
		// to recover it; doctor names it.
		aside, renameErr := setAsideLegacyIndex(old)
		if renameErr != nil {
			return errors.Join(err, renameErr)
		}
		fmt.Fprintf(os.Stderr, "openbox: local store: the older index %s could not be read (%v); it was set aside as %s and the store starts without its history\n", old, err, aside)
	}
	return removeLegacyIndex(old)
}

// errLegacyUnreadable marks an older index whose file is not a database, or
// is corrupt: SQLite refused it for what it holds, not for a lock.
var errLegacyUnreadable = errors.New("the older index is unreadable")

// unreadableDatabase reports whether SQLite refused a file for its content:
// SQLITE_CORRUPT or SQLITE_NOTADB.
func unreadableDatabase(err error) bool {
	var coded interface{ Code() int }
	if !errors.As(err, &coded) {
		return false
	}
	switch coded.Code() & 0xff {
	case 11, 26:
		return true
	}
	return false
}

// unreadableSuffix names an older index set aside because it did not read.
const unreadableSuffix = ".unreadable-"

// setAsideLegacyIndex renames an unreadable older index, and its write-ahead
// log when there is one, to <index.db>.unreadable-<ns>, and returns the new
// path.
func setAsideLegacyIndex(old string) (string, error) {
	aside := old + unreadableSuffix + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := os.Rename(old, aside); err != nil {
		return "", fmt.Errorf("readindex: set aside %s: %w", old, err)
	}
	if err := os.Rename(old+"-wal", aside+"-wal"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return aside, fmt.Errorf("readindex: set aside %s-wal: %w", old, err)
	}
	return aside, nil
}

// UnreadableLegacyIndexes lists the older indexes under home that were set
// aside because they could not be read.
func UnreadableLegacyIndexes(home string) []string {
	matches, _ := filepath.Glob(legacyIndexPath(home) + unreadableSuffix + "*")
	out := matches[:0]
	for _, m := range matches {
		if !strings.HasSuffix(m, "-wal") {
			out = append(out, m)
		}
	}
	return out
}

func hasTable(q interface {
	QueryRow(string, ...any) *sql.Row
}, name string) (bool, error) {
	var n int
	err := q.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
	return n > 0, wrap(err)
}

func copyLegacyIndex(s *sql.DB, old, storeDir string) error {
	bak := filepath.Join(storeDir, "index-backup-"+strconv.FormatInt(time.Now().UnixNano(), 10)+".db")
	src, err := sql.Open("sqlite", devconfig.SQLiteFileURI(old)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return fmt.Errorf("readindex: open %s: %w", old, err)
	}
	_, err = src.Exec(`VACUUM INTO '` + strings.ReplaceAll(bak, "'", "''") + `'`)
	src.Close()
	if err != nil {
		_ = os.Remove(bak) // whatever the failed copy left
		if unreadableDatabase(err) {
			return fmt.Errorf("readindex: back up %s: %w: %w", old, errLegacyUnreadable, err)
		}
		return fmt.Errorf("readindex: back up %s: %w", old, err)
	}
	if err := os.Chmod(bak, 0o600); err != nil {
		return fmt.Errorf("readindex: protect %s: %w", bak, err)
	}
	if err := legacyStep("backup"); err != nil {
		return err
	}
	// Read from the backup: a consistent copy nothing else writes.
	b, err := sql.Open("sqlite", devconfig.SQLiteFileURI(bak)+"?mode=ro&immutable=1")
	if err != nil {
		return fmt.Errorf("readindex: open %s: %w", bak, err)
	}
	defer b.Close()
	tx, err := s.Begin()
	if err != nil {
		return wrap(err)
	}
	defer tx.Rollback()
	if err := createTables(tx, keptTables); err != nil {
		return err
	}
	if err := createTables(tx, rawTables); err != nil {
		return err
	}
	if err := copyLegacyMeta(b, tx); err != nil {
		return err
	}
	if err := copyLegacyRollups(b, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES('schema_version', ?)`, strconv.Itoa(schemaVersion)); err != nil {
		return wrap(err)
	}
	if err := resetTimelineIdentity(tx); err != nil {
		return err
	}
	if err := legacyStep("copied"); err != nil {
		return err
	}
	return wrap(tx.Commit())
}

func copyLegacyMeta(b *sql.DB, tx *sql.Tx) error {
	if ok, err := hasTable(b, "meta"); err != nil || !ok {
		return err
	}
	type kv struct{ k, v string }
	var keep []kv
	err := scanRows(b, `SELECT key, value FROM meta`, func(r *sql.Rows) error {
		var x kv
		if err := r.Scan(&x.k, &x.v); err != nil {
			return err
		}
		if !droppedLegacyMeta[x.k] {
			keep = append(keep, x)
		}
		return nil
	})
	if err != nil {
		return wrap(err)
	}
	for _, x := range keep {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES(?, ?)`, x.k, x.v); err != nil {
			return wrap(err)
		}
	}
	return nil
}

func copyLegacyRollups(b *sql.DB, tx *sql.Tx) error {
	if ok, err := hasTable(b, "rollup_rules"); err != nil {
		return err
	} else if ok {
		useful := "0"
		var n int
		if err := b.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('rollup_rules') WHERE name='useful_block'`).Scan(&n); err != nil {
			return wrap(err)
		}
		if n > 0 {
			useful = "useful_block"
		}
		var rows [][]any
		err := scanRows(b, `SELECT utc_day, kind, rule, blocked, allowed_once, allowed_always, false_alarm, real_attack, category, last_ts_ns, `+useful+` FROM rollup_rules`, func(r *sql.Rows) error {
			row := make([]any, 11)
			ptrs := make([]any, len(row))
			for i := range row {
				ptrs[i] = &row[i]
			}
			if err := r.Scan(ptrs...); err != nil {
				return err
			}
			rows = append(rows, row)
			return nil
		})
		if err != nil {
			return wrap(err)
		}
		for _, row := range rows {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO rollup_rules(utc_day, kind, rule, blocked, allowed_once, allowed_always, false_alarm, real_attack, category, last_ts_ns, useful_block) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, row...); err != nil {
				return wrap(err)
			}
		}
	}
	if ok, err := hasTable(b, "rollup_days"); err != nil || !ok {
		return err
	}
	var days []string
	if err := scanRows(b, `SELECT utc_day FROM rollup_days`, func(r *sql.Rows) error {
		var d string
		if err := r.Scan(&d); err != nil {
			return err
		}
		days = append(days, d)
		return nil
	}); err != nil {
		return wrap(err)
	}
	for _, d := range days {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO rollup_days(utc_day) VALUES(?)`, d); err != nil {
			return wrap(err)
		}
	}
	return nil
}

// removeLegacyIndex deletes the old index, its SQLite side files, its ingest
// lock and its older backups. Other files in the folder stay.
func removeLegacyIndex(old string) error {
	paths := []string{old, old + "-wal", old + "-shm", old + "-journal", filepath.Join(filepath.Dir(old), "ingest.lock")}
	baks, _ := filepath.Glob(old + ".bak-*")
	var errs []error
	for _, p := range append(paths, baks...) {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("readindex: remove the old index: %w", errors.Join(errs...))
	}
	return nil
}
