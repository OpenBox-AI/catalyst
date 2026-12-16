package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

// keptFinopsLedger is a ledger whose one observation is folded into the store.
func keptFinopsLedger(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	ledger, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	if err = ledger.Ensure(); err != nil {
		t.Fatal(err)
	}
	status, err := ledger.Status()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err = ledger.Record(keepDataObservation(status.Epoch, "kept", now.Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	if err = ledger.Compact(now); err != nil {
		t.Fatal(err)
	}
	return home
}

// The check every hook runs before it starts a worker never opens the store:
// a head that only the store can rebuild is left for the worker it starts.
func TestFinopsWorkerCheckInAHookOpensNoStore(t *testing.T) {
	home := keptFinopsLedger(t)
	head := filepath.Join(home, "finops", "head.json")
	if err := os.Remove(head); err != nil {
		t.Fatal(err)
	}
	startFinopsWorker()
	if _, err := os.Stat(head); !os.IsNotExist(err) {
		t.Fatalf("the hook's worker check rebuilt the head from the store: %v", err)
	}
	if !finopsWorkerDue(home, time.Now()) {
		t.Fatal("a head only the store can rebuild does not start the worker")
	}
}

// After `uninstall --keep-data` and a reinstall the ledger folder is gone and
// the store holds the history. Hooks cannot look inside the store, so they
// start the worker, which adopts it.
func TestFinopsWorkerAdoptsAKeptStore(t *testing.T) {
	home := keptFinopsLedger(t)
	if err := os.RemoveAll(filepath.Join(home, "finops")); err != nil {
		t.Fatal(err)
	}
	if !finopsWorkerDue(home, time.Now()) {
		t.Fatal("a kept store with no ledger folder does not start the worker")
	}
	a, _, _ := testApp(nil)
	if code := a.runFinopsWorker(nil); code != exitOK {
		t.Fatalf("worker exit %d", code)
	}
	if !finops.Exists(home) {
		t.Fatal("the worker did not adopt the kept store")
	}
	ledger, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	if status, err := ledger.Status(); err != nil || status.Observations != 1 {
		t.Fatalf("adopted ledger: %+v %v", status, err)
	}
}

// With neither a ledger nor a store there is nothing to adopt or reconcile.
func TestFinopsWorkerIsNotDueOnAnEmptyHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	if finopsWorkerDue(home, time.Now()) {
		t.Fatal("a home with no ledger and no store starts the worker")
	}
}
