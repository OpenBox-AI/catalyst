package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

// startStorageHousekeeping keeps a blocked filesystem from holding up lane shutdown.
func startStorageHousekeeping(ctx context.Context, home string, logger *slog.Logger) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		storageHousekeeping(ctx, home, logger, storageUnderPressure)
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			logger.Warn("storage: shutdown deadline reached")
		}
	}
}

func storageHousekeeping(ctx context.Context, home string, logger *slog.Logger, pressure func() bool) {
	if ctx.Err() != nil || !storage.Supported || !filepath.IsAbs(home) {
		return
	}
	st := storage.Open(home)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	runStorageSchedule(ctx, home, logger, ticker.C, st, pressure)
}

type storageMaintenance interface {
	Reconcile(context.Context) error
	ReconcilePending() bool
	PurgeContext(context.Context) (storage.PurgeRecord, error)
}

func runStorageSchedule(ctx context.Context, home string, logger *slog.Logger, ticks <-chan time.Time, st storageMaintenance, pressure func() bool) {
	defer func() {
		if recover() != nil {
			logger.Warn("storage: maintenance stopped after unexpected failure")
		}
	}()
	if ctx.Err() != nil {
		return
	}
	lock := flock.New(filepath.Join(home, ".storage-maintenance.lock"), flock.SetPermissions(0600))
	defer lock.Close()
	var nextRetry, nextPurge time.Time
	for now := time.Now(); ctx.Err() == nil; {
		if (!now.Before(nextRetry) || !now.Before(nextPurge)) && !pressure() {
			if ok, err := lock.TryLock(); err == nil && ok {
				nextRetry, nextPurge = storagePass(ctx, home, logger, st, now, nextRetry, nextPurge)
			}
		}
		select {
		case <-ctx.Done():
			return
		case tick, ok := <-ticks:
			if !ok {
				return
			}
			now = tick
		}
	}
}

// Use separate deadlines so a failed reconciliation neither delays retention
// nor waits for the last purge to age out before retrying.
func storagePass(ctx context.Context, home string, logger *slog.Logger, st storageMaintenance, now, retry, purge time.Time) (time.Time, time.Time) {
	release, err := tryDesktopTransferReadLock(home)
	if err != nil {
		return retry, purge
	}
	defer release()
	if !now.Before(retry) {
		batch, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		retry = now.Add(time.Hour)
		if err := st.Reconcile(batch); err != nil {
			retry = now.Add(time.Minute)
			logger.Warn("storage: reconciliation deferred")
		} else if st.ReconcilePending() {
			retry = now.Add(time.Minute)
		}
	}
	if ctx.Err() == nil && !now.Before(purge) {
		batch, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		rec, err := st.PurgeContext(batch)
		purge = now.Add(time.Hour)
		if err != nil {
			purge = now.Add(time.Minute)
			logger.Warn("storage: purge deferred")
		} else if rec.Removed > 0 {
			logger.Info("storage: purged the trash", "removed", rec.Removed, "bytes", rec.Bytes)
		}
	}
	return retry, purge
}
