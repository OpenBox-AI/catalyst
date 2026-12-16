//go:build darwin || linux

package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

// storageTick is how often the resource lane looks at the trash, and
// storagePurgeEvery how often it purges it.
var (
	storageTick       = time.Minute
	storagePurgeEvery = time.Hour
)

// storageHousekeeping purges the storage trash of the OpenBox home
// openboxHome (the parent of the lane's own directory, which init writes into
// the unit) on the resource lane's tick: at start, then once an hour.
func storageHousekeeping(ctx context.Context, openboxHome string, logger *slog.Logger) {
	st := storage.Open(openboxHome)
	t := time.NewTicker(storageTick)
	defer t.Stop()
	for {
		if last := st.LastPurge(); last == nil || time.Since(last.At) >= storagePurgeEvery {
			rec, err := st.Purge()
			if err != nil {
				logger.Warn("storage: purge", "err", err)
			} else if rec.Removed > 0 {
				logger.Info("storage: purged the trash", "removed", rec.Removed, "bytes", rec.Bytes)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
