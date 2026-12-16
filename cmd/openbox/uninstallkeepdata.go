package main

import (
	"errors"
	"fmt"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

// preserveHistory brings the local store up to date before `uninstall
// --keep-data` deletes the journals it is built from: one forced ingest of
// the read index, then the FinOps journal folded into the store with the
// authority marker a reinstalled ledger adopts. It runs once the lane daemons
// (the resident ingester) are stopped and before anything holding history is
// deleted; an error means the store does not hold everything, and the caller
// stops without deleting it.
func (a *app) preserveHistory(st *uninstallState, inv uninstallInventory, now time.Time) error {
	if !dirExists(inv.openboxHome) {
		return nil
	}
	db, _, read, err := readindex.OpenForRead(inv.openboxHome, indexSources(inv.openboxHome), now, readindex.ForceIngest)
	if db != nil {
		if closeErr := db.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		return fmt.Errorf("local store: %w", err)
	}
	if !read.Ingested {
		return errors.New("local store: another OpenBox process is updating it; wait for it to finish (quit the OpenBox app if it is open)")
	}
	if inv.finopsDir != "" && finops.Exists(inv.openboxHome) {
		ledger, err := finops.Open(inv.openboxHome, finopsRetention())
		if err != nil {
			return fmt.Errorf("FinOps ledger: %w", err)
		}
		defer ledger.Close()
		if err = a.holdFinopsDispatcher(st, ledger); err != nil {
			return fmt.Errorf("FinOps ledger: %w", err)
		}
		if err = ledger.Compact(now); err != nil {
			return fmt.Errorf("FinOps ledger: %w", err)
		}
	}
	a.row("updated", "%s (what the journals held is in the store before they are deleted)", devconfig.StoreDir(inv.openboxHome))
	return nil
}

// holdFinopsDispatcher takes the FinOps dispatcher lease once per run and
// holds it until uninstall exits, so no worker commits while the ledger is
// folded, cleared or deleted. A running worker is a retryable blocker.
func (a *app) holdFinopsDispatcher(st *uninstallState, ledger *finops.Store) error {
	if st.finopsRelease != nil {
		return nil
	}
	deadline := time.Now().Add(6 * time.Second)
	release, acquired, err := ledger.TryWorkerLease("dispatcher")
	for st.desktopUninstall && err == nil && !acquired && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		release, acquired, err = ledger.TryWorkerLease("dispatcher")
	}
	if err != nil {
		return err
	}
	if !acquired {
		return errors.New("a FinOps worker is still active; wait for its bounded pass to finish")
	}
	st.finopsRelease = release
	st.finopsLeasePath = ledger.WorkerLeasePath("dispatcher")
	return nil
}
