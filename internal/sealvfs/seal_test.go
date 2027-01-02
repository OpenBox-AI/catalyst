package sealvfs

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite"
)

func testKey(b byte) []byte { return bytes.Repeat([]byte{b}, KeySize) }

func open(t *testing.T, path string, key []byte, params string) *sql.DB {
	t.Helper()
	name, err := Name(key)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+url.PathEscape(path)+"?vfs="+name+"&_pragma=busy_timeout(5000)"+params)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

const marker = "zebra-crossing-marker"

func fill(t *testing.T, db *sql.DB, from, to int) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := from; i < to; i++ {
		if _, err := tx.Exec(`INSERT INTO t(id, body) VALUES(?, ?)`, i, fmt.Sprintf("%s %d %s", marker, i, strings.Repeat("x", i%700))); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM t WHERE body LIKE ?`, marker+"%").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// noPlainText fails when any file in dir holds the marker or SQLite's own
// header, and when a sealed file is not a whole number of sectors.
func noPlainText(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), "-shm") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(marker)) || bytes.Contains(b, []byte("SQLite format 3")) || bytes.Contains(b, []byte("CREATE TABLE")) {
			t.Errorf("%s holds readable content", e.Name())
		}
		if !strings.HasSuffix(e.Name(), "-wal") && len(b)%SectorSize != 0 {
			t.Errorf("%s is %d bytes, not whole sectors", e.Name(), len(b))
		}
	}
}

func TestSealedDatabaseRoundTrip(t *testing.T) {
	for _, mode := range []string{"WAL", "DELETE", "TRUNCATE", "PERSIST"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "store.db")
			db := open(t, path, testKey(1), "&_pragma=journal_mode("+mode+")")
			if _, err := db.Exec(`CREATE TABLE t(id INTEGER PRIMARY KEY, body TEXT); CREATE INDEX t_body ON t(body)`); err != nil {
				t.Fatal(err)
			}
			fill(t, db, 0, 3000)
			noPlainText(t, dir)
			if _, err := db.Exec(`UPDATE t SET body = body || '!' WHERE id % 3 = 0; DELETE FROM t WHERE id % 7 = 0`); err != nil {
				t.Fatal(err)
			}
			want := count(t, db)
			noPlainText(t, dir)
			db.Close()
			noPlainText(t, dir)

			if s, err := StateOf(path); err != nil || s != Sealed {
				t.Fatalf("state = %v, %v", s, err)
			}
			h, err := Header(path, testKey(1))
			if err != nil || string(h[:16]) != sqliteMagic {
				t.Fatalf("header: %q, %v", h, err)
			}
			if _, err := Header(path, testKey(2)); !errors.Is(err, ErrWrongKey) {
				t.Fatalf("wrong key header: %v", err)
			}

			again := open(t, path, testKey(1), "")
			if got := count(t, again); got != want {
				t.Fatalf("reopened: %d rows, want %d", got, want)
			}
			var check string
			if err := again.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
				t.Fatalf("integrity: %q, %v", check, err)
			}
			if _, err := again.Exec(`VACUUM`); err != nil {
				t.Fatal(err)
			}
			if got := count(t, again); got != want {
				t.Fatalf("after vacuum: %d rows, want %d", got, want)
			}
			noPlainText(t, dir)
		})
	}
}

// Full synchronous commits pad the log to a sector and split a frame across
// the sync, and a size limit truncates the log: the paths that write or cut
// part of a unit.
func TestSealedLogWithFullSyncAndSizeLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path, testKey(1), "&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=journal_size_limit(20000)")
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE t(id INTEGER PRIMARY KEY, body TEXT)`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		fill(t, db, i*50, i*50+50)
		if i%10 == 9 {
			if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
				t.Fatal(err)
			}
		}
		if i%7 == 3 {
			if _, err := db.Exec(`PRAGMA wal_checkpoint(RESTART)`); err != nil {
				t.Fatal(err)
			}
		}
	}
	noPlainText(t, dir)
	if got := count(t, db); got != 2000 {
		t.Fatalf("%d rows, want 2000", got)
	}
	db.Close()
	again := open(t, path, testKey(1), "")
	var check string
	if err := again.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
		t.Fatalf("integrity: %q, %v", check, err)
	}
	if got := count(t, again); got != 2000 {
		t.Fatalf("reopened: %d rows, want 2000", got)
	}
}

// The log of a database with another page size has frames of another length.
func TestSealedLogWithOtherPageSizes(t *testing.T) {
	for _, page := range []string{"1024", "8192", "65536"} {
		t.Run(page, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "store.db")
			db := open(t, path, testKey(1), "")
			db.SetMaxOpenConns(1)
			if _, err := db.Exec(`PRAGMA page_size=` + page + `; CREATE TABLE t(id INTEGER PRIMARY KEY, body TEXT); PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0`); err != nil {
				t.Fatal(err)
			}
			fill(t, db, 0, 1500)
			var got string
			if err := db.QueryRow(`PRAGMA page_size`).Scan(&got); err != nil || got != page {
				t.Fatalf("page size %q, %v", got, err)
			}
			noPlainText(t, dir)
			other := open(t, path, testKey(1), "")
			if n := count(t, other); n != 1500 {
				t.Fatalf("a second connection read %d rows from the log", n)
			}
			other.Close()
			db.Close()
			again := open(t, path, testKey(1), "")
			if n := count(t, again); n != 1500 {
				t.Fatalf("reopened: %d rows", n)
			}
		})
	}
}

// Sorts, temporary tables and statement journals that outgrow memory go to
// files with no name, which SQLite reads back at any offset.
func TestSealedScratchFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path, testKey(1), "&_pragma=journal_mode(WAL)&_pragma=temp_store(FILE)&_pragma=cache_size(20)")
	db.SetMaxOpenConns(1)
	before := scratchOpened.Load()
	if _, err := db.Exec(`CREATE TABLE t(id INTEGER PRIMARY KEY, body TEXT UNIQUE)`); err != nil {
		t.Fatal(err)
	}
	fill(t, db, 0, 4000)
	// One statement that changes many pages and then fails: the statement
	// journal has to put every one of them back.
	if _, err := db.Exec(`UPDATE OR ABORT t SET body = CASE WHEN id < 3999 THEN body || '-changed' ELSE (SELECT body FROM t WHERE id = 5) END`); err == nil {
		t.Fatal("the statement was meant to fail on its last row")
	}
	var changed int
	if err := db.QueryRow(`SELECT count(*) FROM t WHERE body LIKE '%-changed'`).Scan(&changed); err != nil || changed != 0 {
		t.Fatalf("a failed statement left %d rows changed (%v)", changed, err)
	}
	if _, err := db.Exec(`CREATE TEMP TABLE copy AS SELECT id, body FROM t`); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT c.body FROM copy c JOIN t USING(id) ORDER BY substr(c.body, 24) || c.body DESC`)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(body, marker) {
			t.Fatalf("row %d came back damaged: %.40q", n, body)
		}
		n++
	}
	if err := rows.Err(); err != nil || n != 4000 {
		t.Fatalf("%d rows, %v", n, err)
	}
	rows.Close()
	if scratchOpened.Load() == before {
		t.Fatal("no scratch file was used, so this proved nothing")
	}
	var check string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
		t.Fatalf("integrity: %q, %v", check, err)
	}
}

func TestScratchCipherIsPositional(t *testing.T) {
	if err := newScratchFile(1); err != nil {
		t.Fatal(err)
	}
	defer scratchFiles.Delete(uintptr(1))
	s := scratchOf(1)
	plain := bytes.Repeat([]byte("0123456789abcdefXYZ"), 40)
	whole := make([]byte, len(plain))
	s.apply(whole, plain, 0)
	if bytes.Equal(whole, plain) {
		t.Fatal("nothing was encrypted")
	}
	for _, cut := range []int{1, 15, 16, 17, 33, 500} {
		part := make([]byte, len(plain)-cut)
		s.apply(part, whole[cut:], int64(cut))
		if !bytes.Equal(part, plain[cut:]) {
			t.Fatalf("decrypting from offset %d gave other bytes", cut)
		}
	}
}

func TestWalUnitsTileTheLog(t *testing.T) {
	const page = 4096
	var log, phys int64
	for n := uint64(0); n < 9; n++ {
		u := walUnit(log, page)
		if u.log != log || u.phys != phys || u.number != n || u.physLen%16 != 0 || u.physLen < u.logLen {
			t.Fatalf("unit %d at %d: %+v (stored at %d)", n, log, u, phys)
		}
		if mid := walUnit(log+u.logLen-1, page); mid != u {
			t.Fatalf("the last byte of unit %d is in %+v", n, mid)
		}
		log, phys = u.end(), u.phys+u.physLen
	}
}

func TestWrongKeyDoesNotOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path, testKey(1), "&_pragma=journal_mode(WAL)")
	if _, err := db.Exec(`CREATE TABLE t(id INTEGER PRIMARY KEY, body TEXT)`); err != nil {
		t.Fatal(err)
	}
	fill(t, db, 0, 50)
	db.Close()
	other := open(t, path, testKey(2), "")
	var n int
	if err := other.QueryRow(`SELECT count(*) FROM t`).Scan(&n); err == nil {
		t.Fatalf("another key read %d rows", n)
	}
}

func TestPlainDriverCannotReadSealed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path, testKey(1), "")
	if _, err := db.Exec(`CREATE TABLE t(id INTEGER PRIMARY KEY, body TEXT)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	plain, err := sql.Open("sqlite", "file:"+url.PathEscape(path))
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	var n int
	if err := plain.QueryRow(`SELECT count(*) FROM t`).Scan(&n); err == nil {
		t.Fatal("the plain driver read a sealed database")
	}
}

// A copy of the files taken while a connection still holds them is what a
// crash leaves: the log has to replay under the same key.
func TestSealedLogReplaysAfterCrash(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	db := open(t, path, testKey(1), "&_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)")
	if _, err := db.Exec(`CREATE TABLE t(id INTEGER PRIMARY KEY, body TEXT)`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		fill(t, db, i*100, i*100+100)
	}
	crash := t.TempDir()
	for _, suffix := range []string{"", "-wal"} {
		src, err := os.Open(path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		dst, err := os.Create(filepath.Join(crash, "store.db"+suffix))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(dst, src); err != nil {
			t.Fatal(err)
		}
		src.Close()
		dst.Close()
	}
	if fi, err := os.Stat(filepath.Join(crash, "store.db-wal")); err != nil || fi.Size() == 0 {
		t.Fatalf("no log to replay: %v", err)
	}
	after := open(t, filepath.Join(crash, "store.db"), testKey(1), "")
	if got := count(t, after); got != 2000 {
		t.Fatalf("replayed %d rows, want 2000", got)
	}
	var check string
	if err := after.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
		t.Fatalf("integrity: %q, %v", check, err)
	}
}

func TestSealedConcurrentReadersAndWriter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	w := open(t, path, testKey(1), "&_pragma=journal_mode(WAL)&_txlock=immediate")
	w.SetMaxOpenConns(1)
	if _, err := w.Exec(`CREATE TABLE t(id INTEGER PRIMARY KEY, body TEXT)`); err != nil {
		t.Fatal(err)
	}
	fill(t, w, 0, 10)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	errs := make(chan error, 8)
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name, _ := Name(testKey(1))
			db, err := sql.Open("sqlite", "file:"+url.PathEscape(path)+"?vfs="+name+"&mode=ro&_pragma=busy_timeout(5000)")
			if err != nil {
				errs <- err
				return
			}
			defer db.Close()
			for {
				select {
				case <-stop:
					return
				default:
				}
				var n, bad int
				if err := db.QueryRow(`SELECT count(*), count(*) FILTER (WHERE body NOT LIKE ?) FROM t`, marker+"%").Scan(&n, &bad); err != nil {
					errs <- err
					return
				}
				if bad != 0 {
					errs <- fmt.Errorf("%d of %d rows read back damaged", bad, n)
					return
				}
			}
		}()
	}
	for i := 0; i < 150; i++ {
		fill(t, w, 10+i*20, 30+i*20)
	}
	close(stop)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if got := count(t, w); got != 3010 {
		t.Fatalf("%d rows, want 3010", got)
	}
}

func TestStateOf(t *testing.T) {
	dir := t.TempDir()
	if s, err := StateOf(filepath.Join(dir, "none")); err != nil || s != Absent {
		t.Fatalf("missing: %v, %v", s, err)
	}
	empty := filepath.Join(dir, "empty")
	os.WriteFile(empty, nil, 0o600)
	if s, _ := StateOf(empty); s != Absent {
		t.Fatalf("empty: %v", s)
	}
	plain := filepath.Join(dir, "plain.db")
	db, _ := sql.Open("sqlite", "file:"+url.PathEscape(plain))
	if _, err := db.Exec(`CREATE TABLE t(x)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if s, _ := StateOf(plain); s != Plain {
		t.Fatalf("plain: %v", s)
	}
}
