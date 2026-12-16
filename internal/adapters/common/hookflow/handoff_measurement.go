package hookflow

import (
	"context"
	"errors"
	"fmt"
)

const handoffReadBudget = 256 << 20

// Handoff must bind to fresh bytes even when a prior tool scan populated
// the stamp cache. Stream all files without retaining their contents.
func measureHandoff(ctx context.Context, root string) (*worktreeSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snapshot := scanWorktreeSnapshot(ctx, root, false, nil, worktreeCapturePlan{private: true, readLimit: handoffReadBudget})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch snapshot.Gap {
	case "":
		return snapshot, nil
	case "snapshot_limit":
		return nil, fmt.Errorf("checkout exceeds the %d path handoff limit", maxObservedPaths)
	case "path_listing_unavailable":
		return nil, errors.New("handoff could not verify the Git file list")
	case "worktree_unavailable":
		return nil, errors.New("handoff could not open the checkout")
	case "unreadable_path":
		return nil, errors.New("handoff found an unreadable checkout path")
	}
	for _, file := range snapshot.Files {
		if file.Reason == "file_read_limit" {
			return nil, fmt.Errorf("checkout exceeds the %d MiB handoff read budget", handoffReadBudget>>20)
		}
	}
	return nil, errors.New("handoff could not read a stable checkout snapshot")
}
