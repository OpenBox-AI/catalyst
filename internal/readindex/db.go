// Package readindex keeps the local store of record, openbox.db, for the
// CLI's history: findings, enforcement records, advisories, trace logs and
// alignment history are ingested from the files hooks append, and session
// state is mirrored. The read verbs query it instead of the files.
//
// Rows stay when their file is deleted; only retention removes them, by
// whole UTC days. Migrations back up the database first and keep every row;
// a version with no upgrade is refused untouched. Hooks, enforcement, dedupe
// and delivery never open it; only read verbs and the daemon's sweep tick do. Other tables in the same file (the
// FinOps store's) belong to their own code and are never touched here.
package readindex

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/sealvfs"
	_ "modernc.org/sqlite" // pure-Go driver: the CLI compiles with CGO_ENABLED=0
)

// DB is an open store.
type DB struct {
	sql            *sql.DB
	dir            string
	path           string
	alignmentReady atomic.Bool
	timelineFresh  atomic.Bool
	// bodiesOrphaned is set when trace rows were deleted, so the next
	// retention pass collects the bodies no row links to any more.
	bodiesOrphaned atomic.Bool
}

// Path is the store file under an OpenBox home.
func Path(home string) string { return devconfig.StorePath(home) }

// storeDSN opens the store. busy_timeout comes first so the WAL switch itself
// waits on a busy database; _txlock=immediate makes every Begin a BEGIN
// IMMEDIATE, so a write transaction waits for the lock up front instead of
// failing to upgrade a read. Opening a connection takes no write lock:
// setting auto_vacuum does (it rewrites a header field even when the mode is
// unchanged), so it is set once, on an empty file, by ensureIncrementalVacuum,
// and a read verb opening the store never queues behind the ingester.
func storeDSN(path string) (string, error) {
	uri, err := sealvfs.FileURI(path)
	if err != nil {
		return "", err
	}
	return uri + "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&" + storeMmapPragma + "&_txlock=immediate", nil
}

// storeMmapBytes is how much of the store a connection reads through a
// memory map rather than a read call per page: each read verb is a new
// process with a cold page cache, and copying pages one call at a time
// dominated its reads. Writes still go through the file; a platform whose
// SQLite cannot map files keeps reading pages as before.
const storeMmapBytes = 1 << 30

var storeMmapPragma = "_pragma=mmap_size(" + strconv.Itoa(storeMmapBytes) + ")"

// Open opens (creating if needed) the store under an existing home, adopts
// an older read index's rollups on first open, and brings the schema to the
// current version. It never recreates a missing OpenBox home: read-only
// commands must be able to report an empty machine without writing.
func Open(home string) (*DB, error) {
	path := Path(home)
	dir := filepath.Dir(path)
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return nil, fmt.Errorf("readindex: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("readindex: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("readindex: %s is not a directory", dir)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("readindex: %w", err)
	}
	// The first open of a new store switches the file to WAL, which takes
	// SQLite's exclusive lock; two processes switching at once fail at once
	// (SQLite's deadlock check skips the busy wait), so that open runs under
	// the migration lock. Every later open finds a WAL file and takes none.
	if err := sealStore(dir, path); err != nil {
		return nil, err
	}
	locked := !walStore(path)
	if locked {
		release, err := lockMigration(dir, path)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	dsn, err := storeDSN(path)
	if err != nil {
		return nil, fmt.Errorf("readindex: open: %w", err)
	}
	s, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("readindex: open: %w", err)
	}
	s.SetMaxOpenConns(1)
	if err := s.Ping(); err != nil {
		s.Close()
		return nil, fmt.Errorf("readindex: open: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		s.Close()
		return nil, fmt.Errorf("readindex: %w", err)
	}
	if err := prepareSchema(s, home, dir, path, locked); err != nil {
		s.Close()
		return nil, err
	}
	return &DB{sql: s, dir: dir, path: path}, nil
}

// walStore reports whether path is already a SQLite database in WAL mode,
// from its header alone: the magic string, and read and write versions 2.
func walStore(path string) bool {
	h, err := storeHeader(path)
	return err == nil && string(h[:16]) == "SQLite format 3\x00" && h[18] == 2 && h[19] == 2
}

// lockMigration takes the cross-process lock every schema change runs under,
// waiting up to 30 s.
func lockMigration(dir, path string) (func(), error) {
	lock := flock.New(filepath.Join(dir, "migrate.lock"), flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if ok, err := lock.TryLockContext(ctx, 20*time.Millisecond); err != nil || !ok {
		return nil, fmt.Errorf("readindex: open %s: another process holds the migration lock: %v", path, err)
	}
	return func() { _ = lock.Unlock() }, nil
}

// BeforeMigration runs a supervisor transition while newly started readers
// wait on the existing migration lock. The caller may open the store after
// this returns. An installation with no store yet has nothing to protect.
func BeforeMigration(home string, transition func() error) error {
	path := Path(home)
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return transition()
	} else if err != nil {
		return err
	}
	release, err := lockMigration(filepath.Dir(path), path)
	if err != nil {
		return err
	}
	defer release()
	return transition()
}

// prepareSchema creates the store's schema, adopts an older index into it or
// upgrades it. Each of those writes, so they run only when needed and under
// the cross-process migration lock (taken here unless the caller already
// holds it): a second process opening the store meanwhile waits on that
// lock, not on SQLite's write lock behind the ingester, and then finds the
// schema current. Opening a store already at the current version (what every
// read verb does) only reads; it still creates, once, an object a later build
// of the same version added.
func prepareSchema(s *sql.DB, home, dir, path string, locked bool) error {
	current, err := schemaCurrent(s, home)
	if err != nil {
		return err
	}
	if current {
		return migrate(s, path)
	}
	if !locked {
		release, err := lockMigration(dir, path)
		if err != nil {
			return err
		}
		defer release()
	}
	// FinOps can populate the shared store before the first history read.
	// Preserve that database before adding any read-index tables or rollups.
	var finopsOnly bool
	if err := s.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name GLOB 'finops_*')
		AND NOT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='meta')`).Scan(&finopsOnly); err != nil {
		return wrap(err)
	}
	if finopsOnly {
		if err := backupForMigration(s, path); err != nil {
			return err
		}
	}
	if err := ensureIncrementalVacuum(s); err != nil {
		return err
	}
	if err := adoptLegacyIndex(s, home); err != nil {
		return err
	}
	return migrate(s, path)
}

// schemaCurrent reports whether the store is at the current schema version
// with no older index left to adopt, reading only.
func schemaCurrent(s *sql.DB, home string) (bool, error) {
	if fi, err := os.Lstat(legacyIndexPath(home)); err == nil && fi.Mode().IsRegular() {
		return false, nil
	}
	if ok, err := hasTable(s, "meta"); err != nil || !ok {
		return false, err
	}
	var v string
	err := s.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return v == strconv.Itoa(schemaVersion), wrap(err)
}

// ensureIncrementalVacuum gives a store that holds no tables yet
// auto_vacuum=INCREMENTAL, so pruning can return space to the file system. A
// store that already holds tables keeps its mode (only a full VACUUM could
// change it, and that would rewrite tables this package does not own);
// IncrementalVacuum reports it.
func ensureIncrementalVacuum(s *sql.DB) error {
	var mode, tables int
	if err := s.QueryRow(`PRAGMA auto_vacuum`).Scan(&mode); err != nil {
		return wrap(err)
	}
	if mode == 2 {
		return nil
	}
	if err := s.QueryRow(`SELECT COUNT(*) FROM sqlite_master`).Scan(&tables); err != nil {
		return wrap(err)
	}
	if tables > 0 {
		return nil
	}
	if _, err := s.Exec(`PRAGMA auto_vacuum=INCREMENTAL`); err != nil {
		return wrap(err)
	}
	_, err := s.Exec(`VACUUM`)
	return wrap(err)
}

// IncrementalVacuum reports whether pruning returns freed pages to the file
// system. It is false only for a store file that already held other tables
// when this package first opened it; such a store reuses freed pages instead.
func (d *DB) IncrementalVacuum() (bool, error) {
	var mode int
	err := d.sql.QueryRow(`PRAGMA auto_vacuum`).Scan(&mode)
	return mode == 2, err
}

// StoreBytes is the store's size on disk under home: the database file and
// its write-ahead log. A missing store is zero.
func StoreBytes(home string) (int64, error) {
	path := Path(home)
	var total int64
	for _, p := range []string{path, path + "-wal"} {
		n, err := fileSize(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("readindex: %w", err)
		}
		total += n
	}
	return total, nil
}

// fileSize is a seam so a test can fake a store past the soft limit.
var fileSize = func(path string) (int64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

// Close closes the database. Safe on a nil DB.
func (d *DB) Close() error {
	if d == nil || d.sql == nil {
		return nil
	}
	return d.sql.Close()
}
