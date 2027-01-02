package finops

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// legacyUnitsSchema is the projection.db table an older binary wrote.
const legacyUnitsSchema = `CREATE TABLE IF NOT EXISTS units (id TEXT PRIMARY KEY, project TEXT, provider TEXT, model TEXT, session TEXT, source_time TEXT, item TEXT, work_type TEXT, activity TEXT, purpose TEXT, accounting TEXT, day TEXT, week TEXT, month TEXT, input INTEGER, output INTEGER, cache_read INTEGER, cache_write INTEGER, reasoning INTEGER, total INTEGER, estimated INTEGER, reported INTEGER, currency TEXT, data BLOB, units INTEGER NOT NULL, unknown_units INTEGER NOT NULL, priced_units INTEGER NOT NULL, aggregated INTEGER NOT NULL, cache_read_estimated INTEGER, split_estimated INTEGER, split_units INTEGER NOT NULL);`

func openStoreDB(t *testing.T, s *Store) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", storeURI(t, s.storePath)+"_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func storeTables(t *testing.T, s *Store) []string {
	t.Helper()
	if _, err := os.Stat(s.storePath); os.IsNotExist(err) {
		return nil
	}
	rows, err := openStoreDB(t, s).Query("SELECT name FROM sqlite_master WHERE type='table' AND name LIKE 'finops%' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		out = append(out, name)
	}
	return out
}

// legacyLedger lays out the files an older binary left: a gzip checkpoint, a
// journal suffix after it, and a projection.db holding unitRows rows.
func legacyLedger(t *testing.T, unitRows int) (*Store, Status) {
	t.Helper()
	s, status := enabledStore(t)
	for i := 0; i < 3; i++ {
		o := observation(status.Epoch, fmt.Sprint("legacy-", i))
		o.Checkout = "/work/alpha"
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	err := s.withLock(func() error {
		st, e := s.loadState(0)
		if e != nil {
			return e
		}
		st.Head.Offset, st.Head.LastStart = 0, 0
		b, e := checkpointBytes(st)
		if e != nil {
			return e
		}
		if e = s.atomic("checkpoint.json.gz", b); e != nil {
			return e
		}
		if e = s.atomic("journal.jsonl", nil); e != nil {
			return e
		}
		st.Head.CheckpointStamp = s.checkpointStamp()
		return s.saveHead(st.Head)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Record(observation(status.Epoch, "legacy-suffix")); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(s.dir, "projection.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	meta, _ := json.Marshal(projectionMeta{AccountingVersion: accountingVersion, Timezone: "Local"})
	if _, err = db.Exec("CREATE TABLE meta (id INTEGER PRIMARY KEY CHECK(id=1), data BLOB NOT NULL);"+legacyUnitsSchema+"INSERT INTO meta VALUES (1, ?)", meta); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < unitRows; i++ {
		if _, err = db.Exec("INSERT INTO units (id, project, units, unknown_units, priced_units, aggregated, split_units) VALUES (?, 'project', 1, 0, 0, 0, 0)", fmt.Sprint("row-", i)); err != nil {
			t.Fatal(err)
		}
	}
	return s, status
}

// writeLegacyCheckpoint replaces the ledger's authority with st as an older
// binary kept it: a gzip checkpoint file, an empty journal and a head. Callers
// hold the writer lock. The next read migrates it into the store.
func writeLegacyCheckpoint(s *Store, st state) error {
	if err := s.clearFiles(freshState(epochFence{Epoch: st.Head.Control.Epoch, Revision: st.Head.Control.Revision})); err != nil {
		return err
	}
	st.Head.Offset, st.Head.LastStart = 0, 0
	b, err := checkpointBytes(st)
	if err != nil {
		return err
	}
	if err = s.atomic("checkpoint.json.gz", b); err != nil {
		return err
	}
	st.Head.CheckpointStamp = s.checkpointStamp()
	return s.saveHead(st.Head)
}

func stateDigest(t *testing.T, s *Store) string {
	t.Helper()
	var st state
	err := s.withLock(func() error { var e error; st, e = s.loadState(0); return e })
	if err != nil {
		t.Fatal(err)
	}
	st.Head.CheckpointStamp, st.Head.Offset, st.Head.LastStart = "", 0, 0
	b, _ := json.Marshal(st)
	return digest(b)
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func TestLegacyLedgerMigratesEveryRowIntoTheStore(t *testing.T) {
	s, _ := legacyLedger(t, 5)
	before := stateDigest(t, s)
	err := s.withLock(func() error { return s.migrateToStore() })
	if err != nil {
		t.Fatal(err)
	}
	if after := stateDigest(t, s); after != before {
		t.Fatal("migration changed the ledger state")
	}
	var units, checkpoints int
	db := openStoreDB(t, s)
	if err = db.QueryRow("SELECT COUNT(*) FROM finops_units").Scan(&units); err != nil || units != 5 {
		t.Fatalf("migrated units = %d (%v), want 5", units, err)
	}
	if err = db.QueryRow("SELECT COUNT(*) FROM finops_checkpoint").Scan(&checkpoints); err != nil || checkpoints != 1 {
		t.Fatalf("checkpoint rows = %d (%v)", checkpoints, err)
	}
	for _, name := range []string{"checkpoint.json.gz", "projection.db"} {
		if exists(filepath.Join(s.dir, name)) {
			t.Fatalf("%s survived the migration", name)
		}
	}
	if !exists(filepath.Join(s.dir, checkpointRefName)) {
		t.Fatal("no checkpoint reference after migration")
	}
	backups, _ := filepath.Glob(filepath.Join(s.dir, migrationBackupPrefix+"*"))
	sort.Strings(backups)
	if len(backups) != 2 || !strings.HasSuffix(backups[0], "-checkpoint.json.gz") || !strings.HasSuffix(backups[1], "-projection.db") {
		t.Fatalf("backups %v", backups)
	}
	// The journal suffix and the checkpoint both survive, and reads keep working.
	if got := summary(t, s); got.Coding.Units != 4 {
		t.Fatalf("summary after migration %+v", got.Coding)
	}
	reopened, err := Open(filepath.Dir(s.dir))
	if err != nil {
		t.Fatal(err)
	}
	if got := summary(t, reopened); got.Coding.Units != 4 {
		t.Fatalf("reopened summary %+v", got.Coding)
	}
}

// Migration backups hold raw usage, so they leave with the retention window.
func TestMigrationBackupsRollWithTheRetentionWindow(t *testing.T) {
	s, _ := legacyLedger(t, 1)
	if err := s.withLock(func() error { return s.migrateToStore() }); err != nil {
		t.Fatal(err)
	}
	pattern := filepath.Join(s.dir, migrationBackupPrefix+"*")
	if err := s.Maintain(s.now().AddDate(0, 0, 6)); err != nil {
		t.Fatal(err)
	}
	if kept, _ := filepath.Glob(pattern); len(kept) != 2 {
		t.Fatalf("backups inside the window removed: %v", kept)
	}
	if err := s.Maintain(s.now().AddDate(0, 0, 7)); err != nil {
		t.Fatal(err)
	}
	if kept, _ := filepath.Glob(pattern); len(kept) != 0 {
		t.Fatalf("backups outlived the window: %v", kept)
	}
}

func TestReadsMigrateALegacyLedgerOnFirstOpen(t *testing.T) {
	s, _ := legacyLedger(t, 2)
	if got := summary(t, s); got.Coding.Units != 4 {
		t.Fatalf("summary %+v", got.Coding)
	}
	if exists(filepath.Join(s.dir, "checkpoint.json.gz")) || !exists(filepath.Join(s.dir, checkpointRefName)) {
		t.Fatal("a read did not migrate the legacy ledger")
	}
}

func TestFailedMigrationLeavesTheOldFilesUsable(t *testing.T) {
	for _, boundary := range []string{"backup", "verified"} {
		t.Run(boundary, func(t *testing.T) {
			s, _ := legacyLedger(t, 3)
			before := stateDigest(t, s)
			s.migrationStep = func(point string) error {
				if point == boundary {
					return errors.New("interrupted")
				}
				return nil
			}
			if err := s.withLock(func() error { return s.migrateToStore() }); err == nil {
				t.Fatal("expected the injected failure")
			}
			if tables := storeTables(t, s); len(tables) != 0 {
				t.Fatalf("half-written FinOps tables %v", tables)
			}
			for _, name := range []string{"checkpoint.json.gz", "projection.db"} {
				if !exists(filepath.Join(s.dir, name)) {
					t.Fatalf("%s removed by a failed migration", name)
				}
			}
			if exists(filepath.Join(s.dir, checkpointRefName)) {
				t.Fatal("a failed migration published a checkpoint reference")
			}
			if after := stateDigest(t, s); after != before {
				t.Fatal("old files no longer read the same ledger")
			}
			s.migrationStep = nil
			if got := summary(t, s); got.Coding.Units != 4 {
				t.Fatalf("retry summary %+v", got.Coding)
			}
			if after := stateDigest(t, s); after != before {
				t.Fatal("retried migration changed the ledger")
			}
		})
	}
}

// A crash after the store commit and before the reference is written leaves
// the legacy files authority; the retry replaces the committed rows.
func TestMigrationCommittedWithoutReferenceRetries(t *testing.T) {
	s, _ := legacyLedger(t, 3)
	before := stateDigest(t, s)
	s.migrationStep = func(point string) error {
		if point == "committed" {
			return errors.New("crash")
		}
		return nil
	}
	if err := s.withLock(func() error { return s.migrateToStore() }); err == nil {
		t.Fatal("expected the injected failure")
	}
	if after := stateDigest(t, s); after != before {
		t.Fatal("ledger changed")
	}
	s.migrationStep = nil
	if got := summary(t, s); got.Coding.Units != 4 {
		t.Fatalf("summary %+v", got.Coding)
	}
	if exists(filepath.Join(s.dir, "checkpoint.json.gz")) {
		t.Fatal("retry did not finish the migration")
	}
}

// The read index may have created openbox.db first; FinOps adds its own
// tables beside it and never touches another writer's.
func TestStoreSharedWithAnotherWriter(t *testing.T) {
	s, status := enabledStore(t)
	if err := os.MkdirAll(filepath.Dir(s.storePath), 0700); err != nil {
		t.Fatal(err)
	}
	other, err := sql.Open("sqlite", storeURI(t, s.storePath)+"_pragma=busy_timeout(5000)&_pragma=auto_vacuum(INCREMENTAL)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err = other.Exec("CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT); INSERT INTO meta VALUES ('schema','index'); CREATE TABLE units (id TEXT)"); err != nil {
		t.Fatal(err)
	}
	o := observation(status.Epoch, "shared")
	if err = s.Record(o); err != nil {
		t.Fatal(err)
	}
	if got := summary(t, s); got.Coding.Units != 1 {
		t.Fatalf("summary %+v", got.Coding)
	}
	if err = s.Maintain(s.now().AddDate(0, 0, 30)); err != nil {
		t.Fatal(err)
	}
	var value string
	var n int
	if err = other.QueryRow("SELECT value FROM meta WHERE key='schema'").Scan(&value); err != nil || value != "index" {
		t.Fatalf("other writer's meta changed: %q %v", value, err)
	}
	if err = other.QueryRow("SELECT COUNT(*) FROM units").Scan(&n); err != nil || n != 0 {
		t.Fatalf("other writer's units changed: %d %v", n, err)
	}
	var mode string
	if err = other.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal mode %q %v", mode, err)
	}
}

// Hooks append to the journal only; the first read creates the store.
func TestRecordingNeverOpensTheStore(t *testing.T) {
	s, status := enabledStore(t)
	if err := s.Record(observation(status.Epoch, "hook")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Status(); err != nil {
		t.Fatal(err)
	}
	if exists(s.storePath) {
		t.Fatal("recording opened the store")
	}
	summary(t, s)
	if !exists(s.storePath) {
		t.Fatal("a read did not build the projection in the store")
	}
	if runtime.GOOS == "windows" {
		return
	}
	for path, want := range map[string]os.FileMode{filepath.Dir(s.storePath): 0700, s.storePath: 0600} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s mode %v (%v), want %v", path, info.Mode().Perm(), err, want)
		}
	}
}

// With retention_days = 7 and usage on 8 consecutive UTC days, day 8's
// maintenance removes only day 1's raw usage and days 2–8 stay readable.
func TestRollingWindowRemovesOnlyTheOldestDay(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 7)
	day1 := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	for d := 0; d < 8; d++ {
		o := observation(status.Epoch, fmt.Sprint("day-", d+1))
		// Day 1 late and day 2 early: only a whole-day boundary splits them.
		o.SourceTime = day1.AddDate(0, 0, d).Add(23 * time.Hour)
		if d == 1 {
			o.SourceTime = day1.AddDate(0, 0, 1).Add(30 * time.Minute)
		}
		if err := recordAt(s, o); err != nil {
			t.Fatal(err)
		}
	}
	day8 := day1.AddDate(0, 0, 7).Add(time.Hour)
	s.now = func() time.Time { return day8 }
	before := summary(t, s).Coding
	raw := func() []string {
		t.Helper()
		r, err := s.Receipt(Query{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, u := range r.Units {
			ids = append(ids, u.ID)
		}
		sort.Strings(ids)
		return ids
	}
	if err := s.Maintain(day8.Add(-24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := raw(); len(got) != 8 {
		t.Fatalf("day 7 maintenance removed raw usage: %v", got)
	}
	if err := s.Maintain(day8); err != nil {
		t.Fatal(err)
	}
	got := raw()
	want := []string{"day-2", "day-3", "day-4", "day-5", "day-6", "day-7", "day-8"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("raw usage after day 8 = %v, want %v", got, want)
	}
	after := summary(t, s).Coding
	if after.Units != before.Units || *after.Tokens.Total != *before.Tokens.Total {
		t.Fatalf("day 1 was not folded into its aggregate: before %+v after %+v", before, after)
	}
	if cut := s.RetentionCutoff(); !cut.Equal(day1.AddDate(0, 0, 1)) {
		t.Fatalf("retention cutoff %v, want the start of day 2", cut)
	}
}

type keptRows struct{ settings, rates, labels string }

func keptTables(t *testing.T, s *Store) keptRows {
	t.Helper()
	db := openStoreDB(t, s)
	dump := func(query string) string {
		rows, err := db.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var buf bytes.Buffer
		for rows.Next() {
			var k, v []byte
			if err = rows.Scan(&k, &v); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&buf, "%s=%s\n", k, v)
		}
		return buf.String()
	}
	return keptRows{
		settings: dump("SELECT id, data FROM finops_settings"),
		rates:    dump("SELECT scope, data FROM finops_rates ORDER BY scope"),
		labels:   dump("SELECT project, label FROM finops_project_labels ORDER BY project"),
	}
}

// Pruning every day of data leaves settings, rates and project labels
// byte-for-byte as they were.
func TestPruningNeverTouchesSettingsRatesOrLabels(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 1)
	if err := s.AddRates([]Rate{cacheReadRate()}); err != nil {
		t.Fatal(err)
	}
	o := observation(status.Epoch, "only")
	o.Model = "known"
	o.Checkout = "/work/alpha-checkout"
	o.SourceTime = retentionNow
	if err := recordAt(s, o); err != nil {
		t.Fatal(err)
	}
	if err := s.Maintain(retentionNow.AddDate(0, 0, 3)); err != nil {
		t.Fatal(err)
	}
	first := keptTables(t, s)
	if first.settings == "" || strings.Count(first.rates, "\n") != 2 || !strings.Contains(first.labels, "project=alpha-checkout") {
		t.Fatalf("kept tables not written: %+v", first)
	}
	for _, days := range []int{10, 500, 900} {
		if err := s.Maintain(retentionNow.AddDate(0, 0, days)); err != nil {
			t.Fatal(err)
		}
		if got := keptTables(t, s); got != first {
			t.Fatalf("pruning at +%d days changed kept tables:\nbefore %+v\nafter  %+v", days, first, got)
		}
	}
	s.now = func() time.Time { return retentionNow.AddDate(0, 0, 900) }
	got := summary(t, s)
	if got.Coding.Units != 0 {
		t.Fatalf("data survived pruning: %+v", got.Coding)
	}
	st, err := s.Status()
	if err != nil || st.Settings.Timezone != "UTC" {
		t.Fatalf("settings lost: %+v %v", st.Settings, err)
	}
	var found bool
	err = s.withLock(func() error {
		state, e := s.loadState(0)
		for _, r := range state.Rates {
			found = found || r.Version == cacheReadRate().Version
		}
		return e
	})
	if err != nil || !found {
		t.Fatalf("rates lost after pruning (%v)", err)
	}
}

// Clear removes the ledger's rows from the store as well as its files.
func TestClearPurgesTheStoreRows(t *testing.T) {
	s, status := enabledStore(t)
	o := observation(status.Epoch, "clear-me")
	o.Checkout = "/work/secret-project"
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
	if err := s.Maintain(s.now().AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	summary(t, s)
	current, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Configure(SettingsRequest{OperationID: "clear", Epoch: current.Epoch, ExpectedRevision: current.Revision, Clear: true}); err != nil {
		t.Fatal(err)
	}
	db := openStoreDB(t, s)
	for _, table := range []string{"finops_checkpoint", "finops_units", "finops_meta", "finops_project_labels"} {
		var n int
		if err = db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s kept %d rows after clear (%v)", table, n, err)
		}
	}
}
