package readindex

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/sealvfs"
)

// The whole package runs against an encrypted store when this is set, so
// every other test here also proves the encrypted form.
func init() {
	if os.Getenv("OPENBOX_TEST_SEALED_STORE") != "" {
		sealvfs.Key = func() ([]byte, error) { return bytes.Repeat([]byte{7}, sealvfs.KeySize), nil }
	}
}

func withStoreKey(t *testing.T, b byte) {
	t.Helper()
	old := sealvfs.Key
	sealvfs.Key = func() ([]byte, error) { return bytes.Repeat([]byte{b}, sealvfs.KeySize), nil }
	t.Cleanup(func() { sealvfs.Key = old })
}

func withoutStoreKey(t *testing.T) {
	t.Helper()
	old := sealvfs.Key
	sealvfs.Key = nil
	t.Cleanup(func() { sealvfs.Key = old })
}

// storeURI starts the URI a test opens a store file with, as the package
// itself would: "file:<path>?" and, for an encrypted file, its VFS.
func storeURI(t testing.TB, path string) string {
	t.Helper()
	uri, err := sealvfs.FileURI(path)
	if err != nil {
		t.Fatal(err)
	}
	return uri
}

const sealMarker = "walrus-history-marker"

func putMarker(t *testing.T, db *DB) {
	t.Helper()
	if _, err := db.sql.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES('seal_test', ?)`, sealMarker); err != nil {
		t.Fatal(err)
	}
}

func hasMarker(t *testing.T, db *DB) bool {
	t.Helper()
	var v string
	err := db.sql.QueryRow(`SELECT value FROM meta WHERE key='seal_test'`).Scan(&v)
	if err == sql.ErrNoRows {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return v == sealMarker
}

func storeFilesReadable(t *testing.T, home string) []string {
	t.Helper()
	dir := devconfig.StoreDir(home)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var readable []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), "-shm") || strings.HasSuffix(e.Name(), ".lock") || e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(sealMarker)) || bytes.Contains(b, []byte("SQLite format 3")) {
			readable = append(readable, e.Name())
		}
	}
	return readable
}

func TestNewStoreIsEncryptedWhereThereIsAKey(t *testing.T) {
	withStoreKey(t, 1)
	home := t.TempDir()
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	putMarker(t, db)
	if got := storeFilesReadable(t, home); len(got) != 0 {
		t.Fatalf("readable while open: %v", got)
	}
	db.Close()
	if got := storeFilesReadable(t, home); len(got) != 0 {
		t.Fatalf("readable after close: %v", got)
	}
	if s, err := sealvfs.StateOf(Path(home)); err != nil || s != sealvfs.Sealed {
		t.Fatalf("state = %v, %v", s, err)
	}
	if !walStore(Path(home)) {
		t.Fatal("an encrypted store is not seen as a WAL store, so every open would take the migration lock")
	}
	again, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if !hasMarker(t, again) {
		t.Fatal("the row did not survive a reopen")
	}
}

func TestPlainStoreIsEncryptedOnItsNextOpen(t *testing.T) {
	withoutStoreKey(t)
	home := t.TempDir()
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	putMarker(t, db)
	if _, err := db.sql.Exec(`CREATE TABLE finops_settings (id INTEGER PRIMARY KEY CHECK(id=1), data BLOB NOT NULL); INSERT INTO finops_settings VALUES(1, x'0102')`); err != nil {
		t.Fatal(err)
	}
	if err := backupForMigration(db.sql, db.path); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if got := storeFilesReadable(t, home); len(got) < 2 {
		t.Fatalf("expected a plain store and a plain backup, got %v", got)
	}

	withStoreKey(t, 1)
	db, err = Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if !hasMarker(t, db) {
		t.Fatal("history was lost in the conversion")
	}
	var n int
	if err := db.sql.QueryRow(`SELECT count(*) FROM finops_settings`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("another owner's table did not come across: %d, %v", n, err)
	}
	var mode string
	if err := db.sql.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal mode = %q, %v", mode, err)
	}
	var vacuum int
	if err := db.sql.QueryRow(`PRAGMA auto_vacuum`).Scan(&vacuum); err != nil || vacuum != 2 {
		t.Fatalf("auto_vacuum = %d, %v", vacuum, err)
	}
	if got := storeFilesReadable(t, home); len(got) != 0 {
		t.Fatalf("still readable after the conversion: %v", got)
	}
	if fi, err := os.Stat(Path(home)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("store mode: %v, %v", fi.Mode(), err)
	}
}

// A store another connection has open is left plain, and still works.
func TestBusyPlainStoreWaitsForALaterOpen(t *testing.T) {
	withoutStoreKey(t)
	home := t.TempDir()
	holder, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	putMarker(t, holder)

	withStoreKey(t, 1)
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if !hasMarker(t, db) {
		t.Fatal("a busy plain store could not be read")
	}
	if s, _ := sealvfs.StateOf(Path(home)); s != sealvfs.Plain {
		t.Fatalf("a store in use was replaced: %v", s)
	}
	if _, err := os.Stat(Path(home) + SealPendingSuffix); err != nil {
		t.Fatalf("nothing asks the other program to let go: %v", err)
	}
	db.Close()
	if !hasMarker(t, holder) {
		t.Fatal("the first connection lost the store")
	}
	holder.Close()

	db, err = Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if s, _ := sealvfs.StateOf(Path(home)); s != sealvfs.Sealed {
		t.Fatalf("a free store was not encrypted: %v", s)
	}
	if _, err := os.Stat(Path(home) + SealPendingSuffix); !os.IsNotExist(err) {
		t.Fatalf("the request to let go outlived the conversion: %v", err)
	}
	if !hasMarker(t, db) {
		t.Fatal("history was lost")
	}
}

func TestStoreUnderAnotherKeyIsSetAside(t *testing.T) {
	withStoreKey(t, 1)
	home := t.TempDir()
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	putMarker(t, db)
	db.Close()

	withStoreKey(t, 2)
	db, err = Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if hasMarker(t, db) {
		t.Fatal("a store under another key was read")
	}
	aside, _ := filepath.Glob(Path(home) + ".unreadable-*")
	if len(aside) != 1 {
		t.Fatalf("set aside: %v", aside)
	}
	putMarker(t, db)
}

func TestEncryptedStoreIsRefusedWithoutAKey(t *testing.T) {
	withStoreKey(t, 1)
	home := t.TempDir()
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	before, _ := os.ReadFile(Path(home))

	withoutStoreKey(t)
	if db, err := Open(home); err == nil {
		db.Close()
		t.Fatal("an encrypted store opened in a process with no key")
	}
	after, _ := os.ReadFile(Path(home))
	if !bytes.Equal(before, after) {
		t.Fatal("the refused store was changed")
	}
}

func keepPlain(t *testing.T) {
	t.Helper()
	old := sealvfs.KeepPlain
	sealvfs.KeepPlain = true
	t.Cleanup(func() { sealvfs.KeepPlain = old })
}

// A program that has a key and keeps the store plain makes and leaves it plain.
func TestKeepPlainLeavesThePlainStore(t *testing.T) {
	withStoreKey(t, 1)
	keepPlain(t)
	home := t.TempDir()
	for range 2 {
		db, err := Open(home)
		if err != nil {
			t.Fatal(err)
		}
		putMarker(t, db)
		if !hasMarker(t, db) {
			t.Fatal("the store does not read back")
		}
		db.Close()
		if s, err := sealvfs.StateOf(Path(home)); err != nil || s != sealvfs.Plain {
			t.Fatalf("state = %v, %v", s, err)
		}
		if _, err := os.Stat(Path(home) + SealPendingSuffix); !os.IsNotExist(err) {
			t.Fatalf("the store is marked as waiting to be encrypted: %v", err)
		}
	}
}

// A store that an earlier release encrypted keeps its history and its form.
func TestKeepPlainStillOpensAnEncryptedStore(t *testing.T) {
	withStoreKey(t, 1)
	home := t.TempDir()
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	putMarker(t, db)
	db.Close()

	keepPlain(t)
	db, err = Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if !hasMarker(t, db) {
		t.Fatal("the encrypted history was lost")
	}
	if err := backupForMigration(db.sql, db.path); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if got := storeFilesReadable(t, home); len(got) != 0 {
		t.Fatalf("an encrypted store left readable files: %v", got)
	}
}
