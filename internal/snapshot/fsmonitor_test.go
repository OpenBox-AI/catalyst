package snapshot

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// core.fsmonitor names a program git starts when it reads the index. The
// checkout's own configuration sets it, so taking, planning or applying a
// snapshot must never start it.
func TestSnapshotsNeverStartTheRepositorysMonitorProgram(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "alpha edited\n")
	write(t, work, "dir/b.txt", "bravo edited\n")

	marker := filepath.Join(t.TempDir(), "monitor-ran")
	monitor := filepath.Join(t.TempDir(), "monitor.sh")
	if err := os.WriteFile(monitor, []byte("#!/bin/sh\necho ran >> '"+filepath.ToSlash(marker)+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A configured filter, the shape git-lfs leaves in every repository, makes a
	// snapshot list the work tree to see whether the filter applies.
	git(t, work, "config", "filter.x.clean", "cat")
	git(t, work, "config", "core.fsmonitor", filepath.ToSlash(monitor))
	// Without this the test could pass because this git ignores the setting.
	git(t, work, "status", "--porcelain")
	if err := os.Remove(marker); err != nil {
		t.Fatalf("git did not start the configured monitor: %v", err)
	}
	ran := func(step string) {
		t.Helper()
		if _, err := os.Stat(marker); err == nil {
			t.Errorf("%s started the repository's monitor program", step)
			_ = os.Remove(marker)
		}
	}

	ctx := context.Background()
	s, err := Take(ctx, opts(home), work)
	if err != nil {
		t.Fatalf("take: %v", err)
	}
	ran("taking a snapshot")

	git(t, work, "-c", "core.fsmonitor=false", "reset", "--hard", "-q")
	_ = os.Remove(marker)
	plan, err := PlanRestore(ctx, home, s)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if c, ok := changeFor(plan, "a.txt"); !ok || c.Action != ActionRestore {
		t.Fatalf("a.txt = %+v (%v); with nothing to restore the plan proves nothing", c, ok)
	}
	ran("planning a restore")

	if _, _, err := ApplyIfUnchanged(ctx, opts(home), s, false, ""); err != nil {
		t.Fatalf("apply: %v", err)
	}
	ran("restoring")
}
