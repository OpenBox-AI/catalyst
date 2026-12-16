package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	snaps "github.com/openbox-ai/openbox-shift-left/internal/snapshot"
)

func init() { safetySubcommands["snapshots-prune"] = runSnapshotsPrune }

// runSnapshotsPrune is `openbox safety snapshots-prune`: the detached job a
// snapshot starts, at most once an hour, to drop snapshots past their
// retention and the oldest ones while the store is over its cap. It keeps the
// newest snapshot whatever the size, and is bounded by snapshot.PruneTime.
func runSnapshotsPrune(_ []string) int {
	home, err := devconfig.Home()
	if err != nil {
		fmt.Fprintln(os.Stderr, "safety snapshots-prune:", err)
		return exitError
	}
	keep := ""
	if all, err := snaps.List(home); err == nil && len(all) > 0 {
		keep = all[0].ID // newest first
	}
	if _, err := snaps.Prune(context.Background(), home, time.Now(), keep); err != nil {
		fmt.Fprintln(os.Stderr, "safety snapshots-prune:", err)
		return exitError
	}
	return exitOK
}
