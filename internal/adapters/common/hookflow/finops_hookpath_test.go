package hookflow

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

// Hooks never open the store. With the ledger's head gone (a crash inside a
// commit removes it first) the head can be rebuilt only from the store, so
// the capture is skipped with its reason and the head is left for a full
// store (the worker, maintenance) to rebuild.
func TestFinopsCaptureWithAStaleHeadIsDeferredToAFullStore(t *testing.T) {
	store := finopsTestStore(t)
	home, _ := devconfig.Home()
	if err := store.Compact(time.Now()); err != nil {
		t.Fatal(err)
	}
	head := filepath.Join(home, "finops", "head.json")
	if err := os.Remove(head); err != nil {
		t.Fatal(err)
	}
	source := FinopsSource{Provider: "claude-code", SessionID: "native", Checkout: t.TempDir()}

	result := CollectFinopsSource(source, nil)
	if result.Outcome != "skipped" || result.ErrorClass != "reconcile_pending" {
		t.Fatalf("capture with a stale head = %+v, want skipped/reconcile_pending", result)
	}
	if _, err := os.Stat(head); !os.IsNotExist(err) {
		t.Fatalf("the hook rebuilt the head, which needs the store: %v", err)
	}

	if _, err := store.Status(); err != nil {
		t.Fatal(err)
	}
	if result = CollectFinopsSource(source, nil); result.Outcome != "queued" {
		t.Fatalf("capture after a full store rebuilt the head = %+v", result)
	}
}

// Beside a store that may hold history `uninstall --keep-data` kept, the hook
// does not start a new ledger that would hide it.
func TestFinopsCaptureBesideAStoreDoesNotStartALedger(t *testing.T) {
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	if err := os.MkdirAll(devconfig.StoreDir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(devconfig.StorePath(home), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	result := CollectFinopsSource(FinopsSource{Provider: "claude-code", SessionID: "native", Checkout: t.TempDir()}, nil)
	if result.Outcome != "skipped" || result.ErrorClass != "reconcile_pending" {
		t.Fatalf("capture beside a store = %+v, want skipped/reconcile_pending", result)
	}
	if finops.Exists(home) {
		t.Fatal("the hook started a ledger beside the store")
	}
}
