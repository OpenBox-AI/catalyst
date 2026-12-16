package finops

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

// holdWriterLock takes the ledger's writer lock as another process would (the
// worker between its steps) and returns its release.
func holdWriterLock(t *testing.T, s *Store) func() {
	t.Helper()
	lock := flock.New(filepath.Join(s.dir, "writer.lock"))
	ok, err := lock.TryLock()
	if err != nil || !ok {
		t.Fatalf("could not take the writer lock: %v", err)
	}
	var once sync.Once
	release := func() { once.Do(func() { _ = lock.Unlock() }) }
	t.Cleanup(release)
	return release
}

// releaseAfter frees the lock after d, as a worker step finishing would.
func releaseAfter(d time.Duration, release func()) {
	go func() { time.Sleep(d); release() }()
}

// interactiveLedger is a ledger with one recorded call and its projection
// built, then a second call the projection has not seen yet.
func interactiveLedger(t *testing.T) (*Store, string) {
	t.Helper()
	home := t.TempDir()
	s, err := Open(home, Interactive())
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return ledgerNow }
	if err = s.Ensure(); err != nil {
		t.Fatal(err)
	}
	status, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Record(observation(status.Epoch, "first")); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Summary(Query{}); err != nil {
		t.Fatal(err)
	}
	if err = s.Record(observation(status.Epoch, "second")); err != nil {
		t.Fatal(err)
	}
	return s, home
}

// A desktop read that finds the worker holding the writer lock answers from
// the last-built data at once, instead of waiting or reporting the store busy.
func TestInteractiveReadsAnswerFromTheLastProjectionWhileTheLockIsHeld(t *testing.T) {
	s, _ := interactiveLedger(t)
	release := holdWriterLock(t, s)

	started := time.Now()
	status, err := s.Status()
	if err != nil {
		t.Fatalf("status while the lock was held: %v", err)
	}
	if status.Observations != 1 {
		t.Fatalf("status should be the last-built one (1 call), got %d", status.Observations)
	}
	sum, err := s.Summary(Query{})
	if err != nil {
		t.Fatalf("summary while the lock was held: %v", err)
	}
	if sum.Inclusive.Units != 1 {
		t.Fatalf("summary should be the last-built one (1 unit), got %d", sum.Inclusive.Units)
	}
	if _, err = s.Items(Query{}); err != nil {
		t.Fatalf("items while the lock was held: %v", err)
	}
	receipt, err := s.Receipt(Query{SessionID: "session"})
	if err != nil {
		t.Fatalf("receipt while the lock was held: %v", err)
	}
	if receipt.Total != 1 {
		t.Fatalf("receipt should be the last-built one (1 unit), got %d", receipt.Total)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("stale reads waited %v; they should answer at once", elapsed)
	}

	release()
	if status, err = s.Status(); err != nil || status.Observations != 2 {
		t.Fatalf("after the lock is free a read is current again: %+v %v", status, err)
	}
	if sum, err = s.Summary(Query{}); err != nil || sum.Inclusive.Units != 2 {
		t.Fatalf("after the lock is free the summary is current again: %+v %v", sum.Inclusive, err)
	}
}

// A read no built projection fits (another zone here) cannot answer stale, so
// it waits for the lock rather than failing.
func TestInteractiveReadNoProjectionFitsWaitsForTheLock(t *testing.T) {
	s, _ := interactiveLedger(t)
	release := holdWriterLock(t, s)
	releaseAfter(300*time.Millisecond, release)

	started := time.Now()
	sum, err := s.Summary(Query{Timezone: "Asia/Tokyo"})
	if err != nil {
		t.Fatalf("a read in another zone should wait out the lock: %v", err)
	}
	if elapsed := time.Since(started); elapsed < 250*time.Millisecond {
		t.Fatalf("the read returned after %v, before the lock was released", elapsed)
	}
	if sum.Inclusive.Units != 2 {
		t.Fatalf("the waited read should be current (2 units), got %d", sum.Inclusive.Units)
	}
}

// A change a person makes waits for the worker's step to finish instead of
// failing after quickLockWait.
func TestInteractiveWriteWaitsForTheLock(t *testing.T) {
	s, _ := interactiveLedger(t)
	status, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	release := holdWriterLock(t, s)
	releaseAfter(300*time.Millisecond, release)

	started := time.Now()
	_, err = s.Mutate(Mutation{OperationID: "op", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Title: title("Task"), ObservationIDs: []string{"first"}})
	if err != nil {
		t.Fatalf("a change while the lock was held: %v", err)
	}
	if elapsed := time.Since(started); elapsed < 250*time.Millisecond {
		t.Fatalf("the change returned after %v, before the lock was released", elapsed)
	}
}

// Every other store keeps giving up after quickLockWait: the hook path must
// never wait on the worker, and the worker and maintenance never read stale.
func TestNonInteractiveStoresStillFailFastWhileTheLockIsHeld(t *testing.T) {
	s, home := interactiveLedger(t)
	holdWriterLock(t, s)

	full, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	hook, err := Open(home, WithoutStore())
	if err != nil {
		t.Fatal(err)
	}
	for name, store := range map[string]*Store{"full": full, "hook": hook} {
		started := time.Now()
		if _, err = store.Status(); !errors.Is(err, ErrBusy) {
			t.Fatalf("%s store status: want ErrBusy, got %v", name, err)
		}
		if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
			t.Fatalf("%s store waited %v for the lock", name, elapsed)
		}
	}
	if _, err = full.Summary(Query{}); !errors.Is(err, ErrBusy) {
		t.Fatalf("full store summary: want ErrBusy, got %v", err)
	}
}
