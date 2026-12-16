package hookflow

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/snapshot"
)

// A discard the snapshot of the call's own work tree cannot undo is
// outside backup coverage: it names another work tree
// (git's own flags, a GIT_ variable, however it is exported), reaches files a
// snapshot never holds (ignored files, nested repositories, submodule trees),
// or is followed in the same command by something that drops the objects the
// snapshot of a staged file relies on.
func TestSnapshotNeverCoversADiscardItCannotUndo(t *testing.T) {
	for name, cmd := range map[string]string{
		"--work-tree and --git-dir":      "git --work-tree=OTHER --git-dir=OTHER/.git reset --hard",
		"GIT_ variables as a prefix":     "GIT_WORK_TREE=OTHER GIT_DIR=OTHER/.git git reset --hard",
		"GIT_ variables exported":        "export GIT_DIR=OTHER/.git GIT_WORK_TREE=OTHER; git reset --hard",
		"env with GIT_ variables":        "env GIT_DIR=OTHER/.git GIT_WORK_TREE=OTHER git reset --hard",
		"-c core.worktree":               "git -c core.worktree=OTHER --git-dir=OTHER/.git checkout -- .",
		"clean of ignored files":         "git clean -fdx",
		"clean of only ignored files":    "git clean -fdX",
		"clean of nested repositories":   "git clean -ffd",
		"reset into submodules":          "git reset --hard --recurse-submodules",
		"checkout into submodules":       "git checkout --recurse-submodules -- .",
		"gc after the reset":             "git reset --hard && git reflog expire --expire=now --all && git gc --prune=now",
		"prune after the checkout":       "git checkout -- . && git prune --expire=now",
		"a work tree set by git config":  "git config core.worktree OTHER && git reset --hard",
		"submodule recursion via config": "git -c submodule.recurse=true reset --hard",
	} {
		t.Run(name, func(t *testing.T) {
			home, dir, repo := safetyHome(t, devconfig.ModeCloud)
			lockdown(t, dir)
			gitRepoWithEdit(t, repo)
			other := t.TempDir()
			gitRepoWithEdit(t, other)
			command := strings.ReplaceAll(cmd, "OTHER", filepath.ToSlash(other))
			runSafety(t, toolCall(repo, "Bash", bashInput(command)))
			if snaps, _ := snapshot.List(home); len(snaps) != 0 {
				t.Fatalf("a snapshot was taken for a call it cannot undo: %+v", snaps)
			}
		})
	}
}

// The ordinary forms stay covered: the call's own work tree, -C to another one
// (that one is saved), a plain clean.
func TestSnapshotStillCoversTheOrdinaryForms(t *testing.T) {
	for name, tc := range map[string]struct {
		cmd       string
		otherTree bool
	}{
		"plain reset":     {"git reset --hard", false},
		"plain clean":     {"git clean -fd", false},
		"reset with -C":   {"git -C OTHER reset --hard", true},
		"clean one force": {"git clean -f -d", false},
	} {
		t.Run(name, func(t *testing.T) {
			home, dir, repo := safetyHome(t, devconfig.ModeCloud)
			lockdown(t, dir)
			gitRepoWithEdit(t, repo)
			other := t.TempDir()
			gitRepoWithEdit(t, other)
			command := strings.ReplaceAll(tc.cmd, "OTHER", filepath.ToSlash(other))
			if denied, out := runSafety(t, toolCall(repo, "Bash", bashInput(command))); denied {
				t.Fatalf("%q was stopped: %s", command, out)
			}
			snaps, _ := snapshot.List(home)
			if len(snaps) != 1 {
				t.Fatalf("%d snapshots, want 1", len(snaps))
			}
			want := repo
			if tc.otherTree {
				want = other
			}
			if a, b := evalPath(t, snaps[0].Repo), evalPath(t, want); a != b {
				t.Fatalf("the snapshot is of %s, want %s", a, b)
			}
		})
	}
}

// A work tree whose repository config turns submodule recursion on is not
// covered even when the command does not say so. A content filter on a file
// also leaves the call outside backup coverage.
func TestSnapshotNeverCoversARepositoryItsConfigurationReaches(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, repo string){
		"submodule.recurse in the repository config": func(t *testing.T, repo string) {
			gitIn(t, repo, "config", "submodule.recurse", "true")
		},
		"a clean filter on a file": func(t *testing.T, repo string) {
			gitIn(t, repo, "config", "filter.up.clean", "tr a-z A-Z")
			gitIn(t, repo, "config", "filter.up.smudge", "cat")
			if err := writeFileT(filepath.Join(repo, ".gitattributes"), "*.txt filter=up\n"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			home, dir, repo := safetyHome(t, devconfig.ModeCloud)
			lockdown(t, dir)
			gitRepoWithEdit(t, repo)
			setup(t, repo)
			runSafety(t, toolCall(repo, "Bash", bashInput("git checkout -- .")))
			if snaps, _ := snapshot.List(home); len(snaps) != 0 {
				t.Fatalf("a snapshot was taken: %+v", snaps)
			}
		})
	}
}
