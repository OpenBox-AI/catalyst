package finops

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// commitNow folds the journal into a checkpoint in the store, as maintenance
// does when it has work.
func commitNow(t *testing.T, s *Store) {
	t.Helper()
	err := s.withLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		return s.commitCheckpoint(st, projectLabels(st), nil, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// keptLedger is a ledger whose history is in the store: settings, a label,
// one observation folded into the checkpoint and one still in the journal.
func keptLedger(t *testing.T) (*Store, Status) {
	t.Helper()
	s, status := enabledStore(t)
	zone := "Asia/Saigon"
	status, err := s.Configure(SettingsRequest{OperationID: "zone", Epoch: status.Epoch, ExpectedRevision: status.Revision, Timezone: &zone})
	if err != nil {
		t.Fatal(err)
	}
	o := observation(status.Epoch, "folded")
	o.Checkout = "/work/alpha-checkout"
	if err = s.Record(o); err != nil {
		t.Fatal(err)
	}
	commitNow(t, s)
	return s, status
}

// countOpens counts every connection the store package opens to openbox.db.
func countOpens(t *testing.T) *int {
	t.Helper()
	n := 0
	prev := openStoreSQL
	openStoreSQL = func(driver, dsn string) (*sql.DB, error) {
		n++
		return prev(driver, dsn)
	}
	t.Cleanup(func() { openStoreSQL = prev })
	return &n
}

func hookStore(t *testing.T, s *Store) *Store {
	t.Helper()
	h, err := Open(filepath.Dir(s.dir), WithoutStore())
	if err != nil {
		t.Fatal(err)
	}
	h.now = s.now
	return h
}

// The ledger folder goes with the OpenBox home on `uninstall --keep-data`;
// the store stays. The next ledger adopts the store's history, settings and
// labels instead of starting over and deleting them at its first commit.
func TestAKeptStoreIsAdoptedWhenTheLedgerFolderIsGone(t *testing.T) {
	s, status := keptLedger(t)
	before := keptTables(t, s)
	if !strings.Contains(before.labels, "alpha-checkout") || !strings.Contains(before.settings, "Asia/Saigon") {
		t.Fatalf("fixture: kept tables %+v", before)
	}
	if err := os.RemoveAll(s.dir); err != nil {
		t.Fatal(err)
	}

	again, err := Open(filepath.Dir(s.dir))
	if err != nil {
		t.Fatal(err)
	}
	again.now = s.now
	if err = again.Ensure(); err != nil {
		t.Fatal(err)
	}
	got, err := again.Status()
	if err != nil {
		t.Fatal(err)
	}
	if got.Epoch != status.Epoch || got.Observations != 1 || got.Settings.Timezone != "Asia/Saigon" {
		t.Fatalf("the kept history was not adopted: %+v", got)
	}
	if err = again.Record(observation(got.Epoch, "after-reinstall")); err != nil {
		t.Fatal(err)
	}
	commitNow(t, again)
	if after := keptTables(t, again); after.labels != before.labels || after.settings != before.settings {
		t.Fatalf("the first commit after adoption rewrote kept rows:\nbefore %+v\nafter  %+v", before, after)
	}
	if sum := summary(t, again); sum.Inclusive.Units != 2 || sum.Projects["project"] != "alpha-checkout" {
		t.Fatalf("summary after adoption: units %d projects %v", sum.Inclusive.Units, sum.Projects)
	}
}

// Maintenance (the daemon's hourly pass) and reads adopt a kept store too, so
// history is back before any hook or worker runs.
func TestMaintenanceAndReadsAdoptAKeptStore(t *testing.T) {
	for name, adopt := range map[string]func(*Store) error{
		"maintain": func(s *Store) error { return s.Maintain(s.now()) },
		"summary":  func(s *Store) error { _, err := s.Summary(Query{}); return err },
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := keptLedger(t)
			if err := os.RemoveAll(s.dir); err != nil {
				t.Fatal(err)
			}
			again, err := Open(filepath.Dir(s.dir))
			if err != nil {
				t.Fatal(err)
			}
			again.now = s.now
			if err = adopt(again); err != nil {
				t.Fatal(err)
			}
			if got, err := again.Status(); err != nil || got.Observations != 1 {
				t.Fatalf("not adopted: %+v %v", got, err)
			}
		})
	}
}

// A store whose rows carry no authority (written before the marker existed,
// or left by an interrupted clear) is never adopted.
func TestAStoreWithoutAuthorityIsNotAdopted(t *testing.T) {
	s, _ := keptLedger(t)
	if _, err := openStoreDB(t, s).Exec("DELETE FROM finops_authority"); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(s.dir); err != nil {
		t.Fatal(err)
	}
	again, err := Open(filepath.Dir(s.dir))
	if err != nil {
		t.Fatal(err)
	}
	again.now = s.now
	if err = again.Ensure(); err != nil {
		t.Fatal(err)
	}
	if got := summary(t, again); got.Inclusive.Units != 0 {
		t.Fatalf("rows without authority resurfaced: %+v", got.Inclusive)
	}
}

// A checkpoint.ref left by an earlier build still names the authoritative
// row, and the next commit writes the store's own marker.
func TestALedgerWithOnlyCheckpointRefKeepsWorking(t *testing.T) {
	s, _ := keptLedger(t)
	db := openStoreDB(t, s)
	if _, err := db.Exec("DROP TABLE finops_authority"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Status(); err != nil || got.Observations != 1 {
		t.Fatalf("status with only checkpoint.ref: %+v %v", got, err)
	}
	commitNow(t, s)
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM finops_authority").Scan(&n); err != nil || n != 1 {
		t.Fatalf("authority rows after commit = %d (%v)", n, err)
	}
}

// Hooks never open the store. A head that is missing or stale (a crash
// inside a commit removes it first) cannot be rebuilt without the store, so
// the hook path records nothing and leaves the rebuild to a full store.
func TestHookPathRecordWithAStaleHeadOpensNoStore(t *testing.T) {
	for name, spoil := range map[string]func(*Store) error{
		"missing": func(s *Store) error { return os.Remove(filepath.Join(s.dir, "head.json")) },
		"corrupt": func(s *Store) error { return os.WriteFile(filepath.Join(s.dir, "head.json"), []byte("{}"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			s, status := keptLedger(t)
			if err := spoil(s); err != nil {
				t.Fatal(err)
			}
			journal, err := os.ReadFile(filepath.Join(s.dir, "journal.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			opens := countOpens(t)
			hook := hookStore(t, s)
			err = hook.Record(observation(status.Epoch, "hook"))
			if !errors.Is(err, ErrDeferred) {
				t.Fatalf("Record = %v, want ErrDeferred", err)
			}
			if _, err = hook.Status(); !errors.Is(err, ErrDeferred) {
				t.Fatalf("Status = %v, want ErrDeferred", err)
			}
			if *opens != 0 {
				t.Fatalf("the hook path opened the store %d times", *opens)
			}
			if after, _ := os.ReadFile(filepath.Join(s.dir, "journal.jsonl")); string(after) != string(journal) {
				t.Fatal("the hook path changed the journal without a head")
			}

			// A full store rebuilds the head; hooks then append without the store.
			if _, err = s.Status(); err != nil {
				t.Fatal(err)
			}
			*opens = 0
			if err = hook.Record(observation(status.Epoch, "hook")); err != nil {
				t.Fatal(err)
			}
			if *opens != 0 {
				t.Fatalf("a hook with a valid head opened the store %d times", *opens)
			}
		})
	}
}

// The hook path cannot see inside the store, so beside one it does not start
// a ledger that would hide a kept history; the worker or maintenance does.
func TestHookPathDoesNotStartALedgerBesideAStore(t *testing.T) {
	s, _ := keptLedger(t)
	if err := os.RemoveAll(s.dir); err != nil {
		t.Fatal(err)
	}
	opens := countOpens(t)
	hook := hookStore(t, s)
	if err := hook.Ensure(); !errors.Is(err, ErrDeferred) {
		t.Fatalf("Ensure beside a store = %v, want ErrDeferred", err)
	}
	if *opens != 0 || Exists(filepath.Dir(s.dir)) {
		t.Fatalf("the hook path opened the store (%d) or started a ledger", *opens)
	}

	// With no store at all there is nothing to hide: the hook starts one.
	fresh, err := Open(t.TempDir(), WithoutStore())
	if err != nil {
		t.Fatal(err)
	}
	if err = fresh.Ensure(); err != nil || !Exists(filepath.Dir(fresh.dir)) {
		t.Fatalf("a hook without a store did not start the ledger: %v", err)
	}
	if *opens != 0 {
		t.Fatalf("the hook path opened the store %d times", *opens)
	}
}

// Compact folds the whole journal into the store even when maintenance has
// nothing to prune, and leaves the authority marker that survives the folder.
func TestCompactFoldsTheJournalIntoTheStore(t *testing.T) {
	s, status := enabledStore(t)
	if err := s.Record(observation(status.Epoch, "pending")); err != nil {
		t.Fatal(err)
	}
	if err := s.Compact(s.now()); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(s.dir, "journal.jsonl")); err != nil || info.Size() != 0 {
		t.Fatalf("journal not folded: %v %v", info, err)
	}
	if err := os.RemoveAll(s.dir); err != nil {
		t.Fatal(err)
	}
	again, err := Open(filepath.Dir(s.dir))
	if err != nil {
		t.Fatal(err)
	}
	again.now = s.now
	if err = again.Ensure(); err != nil {
		t.Fatal(err)
	}
	if got, err := again.Status(); err != nil || got.Observations != 1 {
		t.Fatalf("the folded observation is not in the kept store: %+v %v", got, err)
	}
}

// The read index commits its ingest while FinOps writes; a FinOps write that
// finds the store busy waits it out instead of failing.
func TestFinopsWritesWaitOutAnIngestHoldingTheStore(t *testing.T) {
	// One attempt's wait is shorter than the ~1 s the other writer holds the
	// store; the retry's second wait outlasts it.
	prev := storeBusyTimeout
	storeBusyTimeout = 700 * time.Millisecond
	t.Cleanup(func() { storeBusyTimeout = prev })

	s, status := keptLedger(t)
	other, err := sql.Open("sqlite", storeURI(t, s.storePath)+"_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	hold := func() <-chan struct{} {
		t.Helper()
		tx, err := other.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec("CREATE TABLE IF NOT EXISTS ingest_probe (v INTEGER); INSERT INTO ingest_probe VALUES (1)"); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			time.Sleep(time.Second)
			_ = tx.Commit()
			close(done)
		}()
		return done
	}

	done := hold()
	if err = s.Record(observation(status.Epoch, "busy")); err != nil {
		t.Fatal(err)
	}
	if err = s.Compact(s.now()); err != nil {
		t.Fatalf("a commit while the store was busy: %v", err)
	}
	<-done

	done = hold()
	current, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Configure(SettingsRequest{OperationID: "clear", Epoch: current.Epoch, ExpectedRevision: current.Revision, Clear: true}); err != nil {
		t.Fatalf("a settings write while the store was busy: %v", err)
	}
	<-done
}
