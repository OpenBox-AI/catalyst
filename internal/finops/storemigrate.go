package finops

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// migrationBackupPrefix names the copies of the legacy files taken before
// they move into the store. They hold raw usage, so maintenance removes them
// once they are older than the retention window, and Clear removes them.
const migrationBackupPrefix = "store-migration-"

const migrationStampLayout = "20060102T150405Z"

// migrateToStore moves a ledger an older binary kept in files (a gzip
// checkpoint and projection.db) into the store. It backs the files up, writes
// every row in one transaction, verifies the checkpoint round trip and the
// projection's row count, and only then publishes checkpoint.ref and removes
// the old files. A failure before the commit leaves the old files authority
// and the store without FinOps tables. Callers hold the writer lock; hooks
// never call it.
func (s *Store) migrateToStore() error {
	_, referenced, err := s.readRef()
	if err != nil {
		return err
	}
	legacy := false
	for _, name := range legacyNames {
		if _, e := os.Lstat(filepath.Join(s.dir, name)); e == nil {
			legacy = true
		}
	}
	if !legacy {
		return nil
	}
	if referenced {
		// The store is authority; these are leftovers of a finished migration.
		return s.removeLegacy()
	}
	boundary := func(name string) error {
		if s.migrationStep != nil {
			return s.migrationStep(name)
		}
		return nil
	}
	st, err := s.loadState(0)
	if err != nil {
		return err
	}
	stamp := migrationBackupPrefix + s.now().UTC().Format(migrationStampLayout)
	for _, name := range []string{"checkpoint.json.gz", "backup.json.gz", "checkpoint-stage.json.gz"} {
		b, e := s.read(name, BudgetBytes)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return e
		}
		if e = s.atomic(stamp+"-"+name, b); e != nil {
			return e
		}
	}
	projection := filepath.Join(s.dir, "projection.db")
	hasProjection := false
	if _, e := os.Lstat(projection); e == nil {
		if e = safePath(projection, false); e != nil {
			return e
		}
		hasProjection = true
		if e = vacuumInto(projection, filepath.Join(s.dir, stamp+"-projection.db")); e != nil {
			return e
		}
	}
	if err = s.syncDirectory(); err != nil {
		return err
	}
	if err = boundary("backup"); err != nil {
		return err
	}
	var copyProjection func(*sql.Tx) error
	if hasProjection {
		copyProjection = func(tx *sql.Tx) error { return copyLegacyProjection(tx, projection) }
	}
	return s.commitCheckpoint(st, projectLabels(st), copyProjection, s.migrationStep)
}

// vacuumInto writes a consistent copy of a legacy projection.db.
func vacuumInto(src, dst string) error {
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		return err
	}
	db, err := sql.Open("sqlite", devconfig.SQLiteFileURI(src)+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err = db.Exec("VACUUM INTO ?", dst); err != nil {
		return fmt.Errorf("back up %s: %w", filepath.Base(src), err)
	}
	return os.Chmod(dst, 0600)
}

func columns(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, table string) ([]string, error) {
	rows, err := q.Query("SELECT name FROM pragma_table_info(?) ORDER BY cid", table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// copyLegacyProjection copies projection.db's meta and units rows into the
// store and verifies the unit count. A projection whose columns differ from
// today's is stale anyway; it is dropped and rebuilt on the next read.
func copyLegacyProjection(tx *sql.Tx, path string) error {
	old, err := sql.Open("sqlite", devconfig.SQLiteFileURI(path)+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer old.Close()
	if _, err = tx.Exec("DROP TABLE IF EXISTS finops_units; DELETE FROM finops_meta;" + unitsSchema); err != nil {
		return err
	}
	have, err := columns(old, "units")
	if err != nil {
		return err
	}
	want, err := columns(tx, "finops_units")
	if err != nil {
		return err
	}
	if !slices.Equal(have, want) {
		return nil
	}
	var meta []byte
	switch err = old.QueryRow("SELECT data FROM meta WHERE id=1").Scan(&meta); {
	case err == sql.ErrNoRows:
		return nil
	case err != nil:
		return err
	}
	rows, err := old.Query("SELECT * FROM units")
	if err != nil {
		return err
	}
	defer rows.Close()
	insert, err := tx.Prepare("INSERT INTO finops_units VALUES (" + strings.TrimSuffix(strings.Repeat("?,", len(want)), ",") + ")")
	if err != nil {
		return err
	}
	defer insert.Close()
	values := make([]any, len(want))
	pointers := make([]any, len(want))
	for i := range values {
		pointers[i] = &values[i]
	}
	copied := 0
	for rows.Next() {
		if err = rows.Scan(pointers...); err != nil {
			return err
		}
		if _, err = insert.Exec(values...); err != nil {
			return err
		}
		copied++
	}
	if err = rows.Err(); err != nil {
		return err
	}
	var source, stored int
	if err = old.QueryRow("SELECT COUNT(*) FROM units").Scan(&source); err != nil {
		return err
	}
	if err = tx.QueryRow("SELECT COUNT(*) FROM finops_units").Scan(&stored); err != nil {
		return err
	}
	if source != copied || stored != copied {
		return fmt.Errorf("%w: projection migration copied %d of %d rows", ErrUnavailable, stored, source)
	}
	_, err = tx.Exec("INSERT INTO finops_meta(id,data) VALUES(1,?)", meta)
	return err
}

// dropExpiredMigrationBackups removes migration backups taken before the
// first day the retention window keeps.
func (s *Store) dropExpiredMigrationBackups(cutoff time.Time) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if !isMigrationBackup(name) || len(name) < len(migrationBackupPrefix)+len(migrationStampLayout) {
			continue
		}
		at, err := time.Parse(migrationStampLayout, name[len(migrationBackupPrefix):len(migrationBackupPrefix)+len(migrationStampLayout)])
		if err != nil || !at.Before(cutoff) {
			continue
		}
		p := filepath.Join(s.dir, name)
		if err = safePath(p, false); err != nil {
			return err
		}
		if err = os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
