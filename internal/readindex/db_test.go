package readindex

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

func TestOpenCreatesSchema(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	want := []string{"meta", "cursors", "findings", "enforcements", "trace", "sessions", "alignment", "rollup_rules", "rollup_days"}
	for _, name := range want {
		var n int
		if err := db.sql.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("table %s missing", name)
		}
	}
	var v string
	if err := db.sql.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != strconv.Itoa(schemaVersion) {
		t.Errorf("schema_version = %q, want %d", v, schemaVersion)
	}
}

func TestOpenBacksUpFinOpsBeforeInitializingHistory(t *testing.T) {
	home := t.TempDir()
	path := Path(home)
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	dsn, err := storeDSN(path)
	if err != nil {
		t.Fatal(err)
	}
	finops, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, &DB{sql: finops}, `CREATE TABLE finops_settings(id INTEGER PRIMARY KEY CHECK(id=1), data BLOB NOT NULL); INSERT INTO finops_settings VALUES(1, x'7b7d')`)
	if err := finops.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := count(t, db, `SELECT COUNT(*) FROM finops_settings WHERE id=1 AND data=x'7b7d'`); got != 1 {
		t.Fatalf("FinOps settings after initialization = %d, want 1", got)
	}
	var version string
	if err := db.sql.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&version); err != nil || version != strconv.Itoa(schemaVersion) {
		t.Fatalf("schema version = %q, error = %v", version, err)
	}
	backups, err := filepath.Glob(path + ".bak-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v, error = %v, want one pre-initialization backup", backups, err)
	}
	backup, err := sql.Open("sqlite", storeURI(t, backups[0])+"mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	if got := count(t, &DB{sql: backup}, `SELECT COUNT(*) FROM finops_settings WHERE id=1 AND data=x'7b7d'`); got != 1 {
		t.Fatalf("FinOps settings in backup = %d, want 1", got)
	}
	if present, err := hasTable(backup, "meta"); err != nil || present {
		t.Fatalf("backup has readindex meta = %v, error = %v", present, err)
	}
}

func TestOpenDoesNotCreateAMissingHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "missing-home")
	db, err := Open(home)
	if db != nil {
		db.Close()
		t.Fatal("Open returned a database for an absent home")
	}
	if err == nil {
		t.Fatal("Open accepted an absent home")
	}
	if _, statErr := os.Lstat(home); !os.IsNotExist(statErr) {
		t.Fatalf("Open recreated an absent home: %v", statErr)
	}
}

func TestOpenFileModes(t *testing.T) {
	home := t.TempDir()
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	di, err := os.Stat(filepath.Join(home, "store"))
	if err != nil {
		t.Fatal(err)
	}
	if got := di.Mode().Perm(); got != 0o700 {
		t.Errorf("dir mode = %o, want 700", got)
	}
	fi, err := os.Stat(Path(home))
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Errorf("file mode = %o, want 600", got)
	}
}

func TestOpenNormalizesAnExistingStoreDirectory(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "store")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Fatalf("existing store directory mode = %o, want 700", got)
	}
}

func TestOpenRejectsARegularStoreFileWithoutMutatingIt(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "store")
	if err := os.WriteFile(path, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := Open(home)
	if db != nil {
		db.Close()
		t.Fatal("Open returned a database for a regular store file")
	}
	if err == nil {
		t.Fatal("Open accepted a regular store file")
	}
	info, statErr := os.Stat(path)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("regular store file mode changed to %o", got)
	}
	if raw, readErr := os.ReadFile(path); readErr != nil || string(raw) != "not a directory" {
		t.Fatalf("regular store file changed: contents=%q err=%v", raw, readErr)
	}
}

func TestOpenRejectsAStoreSymlinkWithoutMutatingItsTarget(t *testing.T) {
	home := t.TempDir()
	target := t.TempDir()
	if err := os.Chmod(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "store")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	db, err := Open(home)
	if db != nil {
		db.Close()
		t.Fatal("Open returned a database through an store symlink")
	}
	if err == nil {
		t.Fatal("Open accepted an store symlink")
	}
	if info, statErr := os.Lstat(link); statErr != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("store symlink changed: info=%v err=%v", info, statErr)
	}
	info, statErr := os.Stat(target)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if got := info.Mode().Perm(); got != 0o755 {
		t.Fatalf("store symlink target mode changed to %o", got)
	}
	if _, statErr := os.Lstat(filepath.Join(target, "openbox.db")); !os.IsNotExist(statErr) {
		t.Fatalf("Open wrote through the store symlink: %v", statErr)
	}
}

// Opening the store takes no write lock: a read verb opening it while the
// ingester holds a write transaction opens at once and reads, instead of
// queueing behind the writer and failing with SQLITE_BUSY when it outlasts
// the busy timeout.
func TestOpenTakesNoWriteLock(t *testing.T) {
	home := t.TempDir()
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.sql.Begin() // BEGIN IMMEDIATE: the write lock
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO meta(key, value) VALUES('held', '1')`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	reader, err := Open(home)
	if err != nil {
		t.Fatalf("open while a writer holds the lock: %v (after %v)", err, time.Since(start))
	}
	defer reader.Close()
	if took := time.Since(start); took > time.Second {
		t.Fatalf("open waited %v for the writer", took)
	}
	if n := count(t, reader, `SELECT COUNT(*) FROM meta WHERE key='held'`); n != 0 {
		t.Fatal("the reader saw an uncommitted write")
	}
}

// Several openers racing to create a new store (the daemon's ingester and a
// read verb at first start) all succeed: switching a new file to WAL takes
// SQLite's exclusive lock, and two connections switching at once are refused
// at once, with no busy wait, unless that first open is serialized.
func TestConcurrentFirstOpensOfANewStoreAllSucceed(t *testing.T) {
	for round := range 20 {
		home := t.TempDir()
		const openers = 6
		errs := make(chan error, openers)
		start := make(chan struct{})
		for range openers {
			go func() {
				<-start
				db, err := Open(home)
				if db != nil {
					db.Close()
				}
				errs <- err
			}()
		}
		close(start)
		for range openers {
			if err := <-errs; err != nil {
				t.Fatalf("round %d: a concurrent first open failed: %v", round, err)
			}
		}
	}
}

// The journals a rebuild would read are deleted once ingested, so an older
// store this openbox has no upgrade for is refused, byte for byte untouched:
// its rows exist nowhere else.
func TestUnknownOlderSchemaIsRefusedUntouched(t *testing.T) {
	home := t.TempDir()
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `INSERT INTO findings(file, offset, ts_ns, session_ref, finding_id, origin, outcome, line) VALUES('a.jsonl', 0, 1, 'a', 'f', '', 'blocked', x'7b7d')`)
	mustExec(t, db, `UPDATE meta SET value='10' WHERE key='schema_version'`)
	db.Close()
	before, err := os.ReadFile(Path(home))
	if err != nil {
		t.Fatal(err)
	}

	if db, err := Open(home); err == nil {
		db.Close()
		t.Fatal("a store with an unknown older schema was opened")
	} else if !strings.Contains(err.Error(), "schema version 10") {
		t.Fatalf("error %q does not name the version", err)
	}
	if baks, _ := filepath.Glob(Path(home) + ".bak-*"); len(baks) != 0 {
		t.Errorf("backups = %v, want none", baks)
	}
	after, err := os.ReadFile(Path(home))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("the refused store was changed (%v)", err)
	}
}

// The known older versions upgrade in place, keeping every row, after a
// backup.
func TestKnownOlderSchemaUpgradesKeepingRows(t *testing.T) {
	for _, from := range []int{searchUpgradeFrom, docCacheUpgradeFrom} {
		home := t.TempDir()
		db, err := Open(home)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `INSERT INTO findings(file, offset, ts_ns, session_ref, finding_id, origin, outcome, line) VALUES('a.jsonl', 0, 1, 'a', 'f', '', 'blocked', x'7b7d')`)
		mustExec(t, db, `INSERT INTO rollup_rules(utc_day, kind, rule, blocked, allowed_once, allowed_always, false_alarm, real_attack, category, last_ts_ns) VALUES('2026-11-01', 'safety', 'r', 1, 0, 0, 0, 0, '', 1)`)
		mustExec(t, db, `UPDATE meta SET value=? WHERE key='schema_version'`, strconv.Itoa(from))
		db.Close()

		db, err = Open(home)
		if err != nil {
			t.Fatalf("from %d: %v", from, err)
		}
		if baks, _ := filepath.Glob(Path(home) + ".bak-*"); len(baks) != 1 {
			t.Errorf("from %d: backups = %v, want one", from, baks)
		}
		if n := count(t, db, `SELECT COUNT(*) FROM findings`); n != 1 {
			t.Errorf("from %d: findings rows = %d, want 1", from, n)
		}
		if n := count(t, db, `SELECT COUNT(*) FROM rollup_rules`); n != 1 {
			t.Errorf("from %d: rollup rows = %d, want 1", from, n)
		}
		var v string
		_ = db.sql.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v)
		if v != strconv.Itoa(schemaVersion) {
			t.Errorf("from %d: schema_version = %q after the upgrade", from, v)
		}
		db.Close()
	}
}

func TestIngestLockIsExclusive(t *testing.T) {
	dir := t.TempDir()
	release, ok, err := acquireIngest(dir, time.Second)
	if err != nil || !ok {
		t.Fatalf("first acquire: ok=%v err=%v", ok, err)
	}
	if _, ok2, err := acquireIngest(dir, 50*time.Millisecond); err != nil || ok2 {
		t.Fatalf("second acquire: ok=%v err=%v, want false nil", ok2, err)
	}
	release()
	release3, ok3, err := acquireIngest(dir, time.Second)
	if err != nil || !ok3 {
		t.Fatalf("third acquire: ok=%v err=%v", ok3, err)
	}
	release3()
}

func mustExec(t *testing.T, db *DB, q string, args ...any) {
	t.Helper()
	if _, err := db.sql.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func count(t *testing.T, db *DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.sql.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func TestNewerSchemaIsLeftAlone(t *testing.T) {
	home := t.TempDir()
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `UPDATE meta SET value='99' WHERE key='schema_version'`)
	db.Close()
	if _, err := Open(home); err == nil {
		t.Fatal("an index from a newer openbox was opened")
	}
	baks, _ := filepath.Glob(Path(home) + ".bak-*")
	if len(baks) != 0 {
		t.Fatalf("a newer index was backed up and rebuilt: %v", baks)
	}
}

func TestBeforeMigrationExcludesReadersDuringSupervisorTransition(t *testing.T) {
	home := t.TempDir()
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	other := flock.New(filepath.Join(filepath.Dir(Path(home)), "migrate.lock"))
	t.Cleanup(func() { _ = other.Close() })
	if err := BeforeMigration(home, func() error {
		got, err := other.TryLock()
		if err != nil || got {
			t.Fatalf("competing migration lock = %v, %v", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := other.TryLock(); err != nil || !got {
		t.Fatalf("lock after transition = %v, %v", got, err)
	}
}
