package snapshot

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
)

// ignoredFileUnderAFilter makes the case the check that refuses a filtered work
// tree does not see: a.log is in the snapshot, and when the restore is planned
// it is untracked and ignored, so no file git lists carries the filter, while
// the plan still has to read a.log's content.
func ignoredFileUnderAFilter(t *testing.T, process bool) (work, home, marker string, s Snapshot) {
	t.Helper()
	work, home = repo(t)
	write(t, work, ".gitattributes", "*.log filter=x\n")
	write(t, work, "a.log", "logged\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "log and attributes")
	write(t, work, "a.log", "logged and edited\n")
	write(t, work, "a.txt", "alpha edited\n")
	s = snapshotThen(t, work, home, "reset", "--hard", "-q")
	// The command removed nothing the test needs; the file is now one git no
	// longer tracks, an ignore rule covers, and a filter is attributed to.
	write(t, work, "a.log", "logged and edited\n")
	git(t, work, "rm", "--cached", "-q", "a.log")
	write(t, work, ".gitignore", "ignored.log\n*.log\n")
	marker = filepath.Join(t.TempDir(), "filter-ran")
	script := filepath.ToSlash(marker)
	git(t, work, "config", "filter.x.clean", "sh -c 'echo ran >> "+script+"; cat'")
	git(t, work, "config", "filter.x.smudge", "sh -c 'echo ran >> "+script+"; cat'")
	git(t, work, "config", "filter.x.required", "true")
	if process {
		// A long-running filter, the shape git-lfs has.
		git(t, work, "config", "filter.x.process", "sh -c 'echo ran >> "+script+"'")
	}
	return work, home, marker, s
}

func TestPlanningRunsNoFilterOnAnIgnoredFile(t *testing.T) {
	work, home, marker, s := ignoredFileUnderAFilter(t, false)
	plan, err := PlanRestore(context.Background(), home, s)
	if err != nil {
		t.Fatalf("planning: %v", err)
	}
	if _, serr := os.Stat(marker); serr == nil {
		t.Fatal("a filter ran while the restore was planned")
	}
	// A file with no filter is planned as ever.
	if c, ok := changeFor(plan, "a.txt"); !ok || c.Action != ActionRestore {
		t.Fatalf("a.txt = %+v (%v)", c, ok)
	}
	// The ignored file holds the snapshot's bytes: nothing to do for it.
	if c, ok := changeFor(plan, "a.log"); ok {
		t.Fatalf("a.log = %+v", c)
	}
	// Applying plans first and runs no filter either.
	if _, _, err := ApplyIfUnchanged(context.Background(), opts(home), s, false, ""); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if _, serr := os.Stat(marker); serr == nil {
		t.Fatal("a filter ran while the restore was applied")
	}
	if got := read(t, work, "a.txt"); got != "alpha edited\n" {
		t.Fatalf("a.txt = %q", got)
	}
}

// The comparison with a file that changed is still answered, without a filter.
func TestPlanningAnIgnoredFileThatChangedIsAConflictAndRunsNoFilter(t *testing.T) {
	work, home, marker, s := ignoredFileUnderAFilter(t, false)
	write(t, work, "a.log", "written afterwards\n")
	plan, err := PlanRestore(context.Background(), home, s)
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := changeFor(plan, "a.log"); !ok || c.Action != ActionConflict {
		t.Fatalf("a.log = %+v (%v)", c, ok)
	}
	if _, serr := os.Stat(marker); serr == nil {
		t.Fatal("a filter ran while the restore was planned")
	}
}

func TestPlanningRunsNoLongRunningFilterEither(t *testing.T) {
	_, home, marker, s := ignoredFileUnderAFilter(t, true)
	if _, err := PlanRestore(context.Background(), home, s); err != nil {
		t.Fatalf("planning: %v", err)
	}
	if _, serr := os.Stat(marker); serr == nil {
		t.Fatal("a filter ran while the restore was planned")
	}
}

// A driver whose name has a space is found and switched off like any other.
func TestConfigFactsReadsADriverNameWithASpace(t *testing.T) {
	// Only the repository's own drivers: a machine's global or system config
	// can add one (hosted CI runners install Git LFS's filter there).
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	work, _ := repo(t)
	git(t, work, "config", `filter.has space.clean`, "cat")
	git(t, work, "config", "filter.plain.smudge", "cat")
	drivers, _, err := configFacts(context.Background(), work)
	if err != nil {
		t.Fatal(err)
	}
	if !drivers["has space"] || !drivers["plain"] || len(drivers) != 2 {
		t.Fatalf("drivers = %v", drivers)
	}
	cfg := gitexec.FiltersOff(drivers)
	if len(cfg) != 16 || cfg[1] != "filter.has space.clean=" {
		t.Fatalf("cfg = %q", cfg)
	}
}

// Git looks inside a submodule with the submodule's own configuration. A
// snapshot holds nothing of one, so taking it starts none of its filters.
func TestTakeStartsNoFilterOfASubmodule(t *testing.T) {
	work, home := repo(t)
	sub := filepath.Join(work, "lib")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, sub, "init", "-q")
	write(t, sub, "f.txt", "ab")
	write(t, sub, ".gitattributes", "*.txt filter=y\n")
	git(t, sub, "add", ".")
	git(t, sub, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "lib")
	git(t, work, "add", "lib")
	marker := filepath.Join(t.TempDir(), "filter-ran")
	git(t, sub, "config", "filter.y.clean", "sh -c 'echo ran >> "+filepath.ToSlash(marker)+"; cat'")
	write(t, sub, "f.txt", "cd") // the same size, so git has to compare the content
	if _, err := Take(context.Background(), Options{Home: home, Session: "s"}, work); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a submodule's filter ran while the snapshot was taken")
	}
}
