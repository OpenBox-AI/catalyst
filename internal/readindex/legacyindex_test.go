package readindex

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// writeLegacyIndex builds an index.db as the previous release left it: an
// older rollup_rules shape (no useful_block), ingest flags, raw rows.
func writeLegacyIndex(t *testing.T, home string) string {
	t.Helper()
	dir := filepath.Join(home, "index")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "index.db")
	s, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		`CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`CREATE TABLE rollup_rules(utc_day TEXT NOT NULL, kind TEXT NOT NULL, rule TEXT NOT NULL, blocked INTEGER NOT NULL, allowed_once INTEGER NOT NULL, allowed_always INTEGER NOT NULL, false_alarm INTEGER NOT NULL, real_attack INTEGER NOT NULL, category TEXT NOT NULL, last_ts_ns INTEGER NOT NULL, PRIMARY KEY(utc_day, kind, rule))`,
		`CREATE TABLE rollup_days(utc_day TEXT PRIMARY KEY)`,
		`CREATE TABLE findings(file TEXT NOT NULL, offset INTEGER NOT NULL, ts_ns INTEGER NOT NULL, session_ref TEXT NOT NULL, finding_id TEXT NOT NULL, origin TEXT NOT NULL, outcome TEXT NOT NULL, line BLOB NOT NULL, PRIMARY KEY(file, offset))`,
		`INSERT INTO meta VALUES('schema_version','10'),('ingested_once','1'),('ingest_heartbeat_at','5'),('timeline_ingest_ready','1'),('alignment_ready','1'),('timeline_cache_id','x'),('timeline_trace_epoch','7'),('kept_setting','v')`,
		`INSERT INTO rollup_rules VALUES('2026-10-01','safety','r1',3,1,0,0,0,'secrets',11),('2026-10-02','safety','r2',1,0,0,1,0,'',12)`,
		`INSERT INTO rollup_days VALUES('2026-10-01'),('2026-10-02')`,
		`INSERT INTO findings VALUES('a.jsonl',0,1,'a','f','','blocked',x'7b7d')`,
	} {
		if _, err := s.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return path
}

func tableCount(t *testing.T, s *sql.DB, name string) int {
	t.Helper()
	var n int
	if err := s.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOpenAdoptsTheLegacyIndex(t *testing.T) {
	home := t.TempDir()
	old := writeLegacyIndex(t, home)
	other := filepath.Join(home, "index", "component-ab12cd34.json")
	if err := os.WriteFile(other, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if n := count(t, db, `SELECT COUNT(*) FROM rollup_rules`); n != 2 {
		t.Fatalf("rollup rows = %d, want 2", n)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM rollup_days`); n != 2 {
		t.Fatalf("rollup days = %d, want 2", n)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM findings`); n != 0 {
		t.Fatalf("raw rows were copied: %d (they rebuild from the files)", n)
	}
	if v := timelineMeta(t, db, "kept_setting"); v != "v" {
		t.Fatalf("kept meta = %q", v)
	}
	for _, k := range []string{"ingested_once", "ingest_heartbeat_at", "timeline_ingest_ready", "alignment_ready"} {
		if n := count(t, db, `SELECT COUNT(*) FROM meta WHERE key=?`, k); n != 0 {
			t.Fatalf("ingest flag %s was carried over", k)
		}
	}
	if v := timelineMeta(t, db, "schema_version"); v != strconv.Itoa(schemaVersion) {
		t.Fatalf("schema_version = %q", v)
	}
	if v := timelineMeta(t, db, "timeline_cache_id"); v == "x" {
		t.Fatal("the timeline identity was carried over")
	}
	for _, p := range []string{old, old + "-wal", old + "-shm"} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s still exists: %v", p, err)
		}
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("a file the index did not own was removed: %v", err)
	}
	baks, _ := filepath.Glob(filepath.Join(filepath.Dir(Path(home)), "index-backup-*.db"))
	if len(baks) != 1 {
		t.Fatalf("backups = %v, want one in the store folder", baks)
	}
	if fi, err := os.Stat(baks[0]); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode: %v %v", fi, err)
	}
	if ok, err := db.IncrementalVacuum(); err != nil || !ok {
		t.Fatalf("auto_vacuum incremental = %v, %v", ok, err)
	}
}

func TestLegacyMigrationFailureLeavesEverythingUsable(t *testing.T) {
	home := t.TempDir()
	old := writeLegacyIndex(t, home)
	injected := errors.New("injected")
	prev := legacyStep
	legacyStep = func(stage string) error {
		if stage == "copied" {
			return injected
		}
		return nil
	}
	t.Cleanup(func() { legacyStep = prev })
	if db, err := Open(home); err == nil || !errors.Is(err, injected) {
		db.Close()
		t.Fatalf("Open = %v, want the injected failure", err)
	}
	// The store holds no half-written read-index tables.
	s, err := sql.Open("sqlite", storeURI(t, Path(home)))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"meta", "rollup_rules", "rollup_days", "trace", "findings"} {
		if tableCount(t, s, name) != 0 {
			t.Fatalf("store has table %s after a failed migration", name)
		}
	}
	s.Close()
	// The old index and the backup both still read.
	baks, _ := filepath.Glob(filepath.Join(filepath.Dir(Path(home)), "index-backup-*.db"))
	if len(baks) != 1 {
		t.Fatalf("backups = %v", baks)
	}
	for _, p := range []string{old, baks[0]} {
		s, err := sql.Open("sqlite", "file:"+p+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if err := s.QueryRow(`SELECT COUNT(*) FROM rollup_rules`).Scan(&n); err != nil || n != 2 {
			t.Fatalf("%s: rollups = %d, %v", p, n, err)
		}
		s.Close()
	}
	// The next open completes the migration.
	legacyStep = prev
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if n := count(t, db, `SELECT COUNT(*) FROM rollup_rules`); n != 2 {
		t.Fatalf("rollup rows = %d after retry", n)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old index still exists after the retry: %v", err)
	}
}

// An older index that is not a readable database fails its adoption on every
// open, which would keep the store from ever opening. It is set aside under
// a name doctor reports, byte for byte, and the store opens without it.
func TestOpenSetsAsideAnUnreadableLegacyIndex(t *testing.T) {
	for name, content := range map[string][]byte{
		"not a database": bytes.Repeat([]byte("not a database\n"), 512),
		"corrupt pages":  nil, // filled in below from a real index
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			old := writeLegacyIndex(t, home)
			if content == nil {
				raw, err := os.ReadFile(old)
				if err != nil {
					t.Fatal(err)
				}
				// Keep the header, garble every page after the first.
				for i := 4096; i < len(raw); i++ {
					raw[i] = 0xA5
				}
				content = raw
			}
			for _, side := range []string{"-wal", "-shm"} {
				_ = os.Remove(old + side)
			}
			if err := os.WriteFile(old, content, 0o600); err != nil {
				t.Fatal(err)
			}
			db, err := Open(home)
			if err != nil {
				t.Fatalf("an unreadable older index kept the store from opening: %v", err)
			}
			defer db.Close()
			if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the unreadable index is still in place: %v", err)
			}
			aside := UnreadableLegacyIndexes(home)
			if len(aside) != 1 {
				t.Fatalf("set-aside files = %v, want one", aside)
			}
			if got, err := os.ReadFile(aside[0]); err != nil || !bytes.Equal(got, content) {
				t.Fatalf("the set-aside file differs from the unreadable index (%v)", err)
			}
			if db.IngestedOnce() || count(t, db, `SELECT COUNT(*) FROM rollup_rules`) != 0 {
				t.Fatal("the store did not start empty")
			}
			db.Close()
			again, err := Open(home)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			again.Close()
		})
	}
}

// A legacy index that reads fine leaves nothing for doctor to report.
func TestUnreadableLegacyIndexesIsEmptyAfterAnAdoption(t *testing.T) {
	home := t.TempDir()
	writeLegacyIndex(t, home)
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if aside := UnreadableLegacyIndexes(home); len(aside) != 0 {
		t.Fatalf("set-aside files = %v after a clean adoption", aside)
	}
}

func TestOpenLeavesAStoreWithOtherTablesInItsVacuumMode(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(Path(home)), 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := sql.Open("sqlite", storeURI(t, Path(home)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Exec(`CREATE TABLE finops_settings(k TEXT PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Exec(`INSERT INTO finops_settings VALUES('rate','1')`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if ok, err := db.IncrementalVacuum(); err != nil || ok {
		t.Fatalf("incremental = %v, %v; want the existing mode kept", ok, err)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM finops_settings`); n != 1 {
		t.Fatalf("another owner's table changed: %d rows", n)
	}
}

func TestOpenGivesAnEmptyStoreIncrementalVacuum(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(Path(home)), 0o700); err != nil {
		t.Fatal(err)
	}
	// An empty file, as a process that created it and stopped would leave.
	if err := os.WriteFile(Path(home), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if ok, err := db.IncrementalVacuum(); err != nil || !ok {
		t.Fatalf("incremental = %v, %v", ok, err)
	}
}
