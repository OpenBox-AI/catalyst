package hookflow

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/snapshot"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// A snapshot is taken with git run without the variables that point it at
// another repository or configuration; the command inherits them. A call whose
// hook carries one of them is outside backup coverage.
func TestSnapshotDoesNotCoverADiscardWhenTheEnvironmentRedirectsGit(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"config entries that turn submodule.recurse on": {"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "submodule.recurse", "GIT_CONFIG_VALUE_0": "true"},
		"config parameters":                             {"GIT_CONFIG_PARAMETERS": "'submodule.recurse=true'"},
		"a git directory":                               {"GIT_DIR": "OTHER/.git"},
		"a work tree":                                   {"GIT_WORK_TREE": "OTHER"},
		"an index file":                                 {"GIT_INDEX_FILE": "OTHER/index"},
		"an object directory":                           {"GIT_OBJECT_DIRECTORY": "OTHER/objects"},
		"alternate object directories":                  {"GIT_ALTERNATE_OBJECT_DIRECTORIES": "OTHER/objects"},
		"a namespace":                                   {"GIT_NAMESPACE": "ns"},
	} {
		t.Run(name, func(t *testing.T) {
			home, dir, repo := safetyHome(t, devconfig.ModeCloud)
			lockdown(t, dir)
			gitRepoWithEdit(t, repo)
			traceDir := t.TempDir()
			t.Cleanup(trace.SetDefault(&trace.Writer{Dir: traceDir, Proc: "hook"}))
			other := t.TempDir()
			for k, v := range env {
				if v == "OTHER/.git" || v == "OTHER" || v == "OTHER/index" || v == "OTHER/objects" {
					v = filepath.Join(other, v[len("OTHER"):])
				}
				t.Setenv(k, v)
			}
			runSafety(t, toolCall(repo, "Bash", bashInput("git reset --hard")))
			if snaps, _ := snapshot.List(home); len(snaps) != 0 {
				t.Fatalf("a snapshot was taken for a call it cannot stand behind: %+v", snaps)
			}
			// The reason is on the timeline.
			records, _, err := trace.Read(traceDir, nil)
			if err != nil {
				t.Fatal(err)
			}
			reason := ""
			for _, rec := range records {
				if rec.Stage == trace.StageSnapshot {
					reason, _ = rec.Detail["reason"].(string)
				}
			}
			if reason != "env_redirects_git" {
				t.Fatalf("skip reason = %q", reason)
			}
		})
	}
}

// The same call with a clean environment is covered.
func TestSnapshotStillCoversADiscardWithNoRedirectingEnvironment(t *testing.T) {
	home, dir, repo := safetyHome(t, devconfig.ModeCloud)
	lockdown(t, dir)
	gitRepoWithEdit(t, repo)
	if denied, out := runSafety(t, toolCall(repo, "Bash", bashInput("git reset --hard"))); denied {
		t.Fatalf("stopped: %s", out)
	}
	if snaps, _ := snapshot.List(home); len(snaps) != 1 {
		t.Fatalf("snapshots = %d, want 1", len(snaps))
	}
}

// The snapshot records what the command is expected to leave, resolved before
// it runs; a command whose revisions would mean something else once an earlier
// call has moved HEAD records nothing.
func TestSnapshotRecordsWhatTheDiscardLeavesWhereItIsKnown(t *testing.T) {
	for name, c := range map[string]struct {
		cmd     string
		outcome bool
	}{
		"reset --hard":                  {"git reset --hard", true},
		"checkout of paths":             {"git checkout -- .", true},
		"rm -rf":                        {"git rm -rf .", true},
		"clean":                         {"git clean -f", true},
		"a commit before the reset":     {"git add -A && git commit -q -m x && git reset --hard HEAD~1", false},
		"a stash before the discard":    {"git stash && git reset --hard", false},
		"a branch switch -f (unparsed)": {"git switch -f main", false},
	} {
		t.Run(name, func(t *testing.T) {
			home, dir, repo := safetyHome(t, devconfig.ModeCloud)
			lockdown(t, dir)
			gitRepoWithEdit(t, repo)
			if denied, out := runSafety(t, toolCall(repo, "Bash", bashInput(c.cmd))); denied {
				t.Fatalf("stopped: %s", out)
			}
			snaps, _ := snapshot.List(home)
			if len(snaps) != 1 {
				t.Fatalf("snapshots = %d", len(snaps))
			}
			if got := snaps[0].Outcome != nil; got != c.outcome {
				t.Fatalf("outcome = %+v, want recorded=%v", snaps[0].Outcome, c.outcome)
			}
		})
	}
}

// The restore after a covered `git checkout other -- .` treats the command's
// own output as left by the command.
func TestGateSnapshotRestoresOverTheCommandsOwnOutput(t *testing.T) {
	home, dir, repo := safetyHome(t, devconfig.ModeCloud)
	lockdown(t, dir)
	gitRepoWithEdit(t, repo)
	gitIn(t, repo, "stash", "-q")
	gitIn(t, repo, "switch", "-q", "-c", "other")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("other branch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "commit", "-q", "-am", "other")
	gitIn(t, repo, "switch", "-q", "main")
	gitIn(t, repo, "stash", "pop", "-q")
	if denied, out := runSafety(t, toolCall(repo, "Bash", bashInput("git checkout other -- ."))); denied {
		t.Fatalf("stopped: %s", out)
	}
	gitIn(t, repo, "checkout", "other", "--", ".") // the command the gate let run
	snaps, _ := snapshot.List(home)
	if len(snaps) != 1 {
		t.Fatalf("snapshots = %d", len(snaps))
	}
	plan, err := snapshot.PlanRestore(context.Background(), home, snaps[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Conflicts()) != 0 {
		t.Fatalf("conflicts: %+v", plan.Conflicts())
	}
	if _, err := snapshot.Apply(context.Background(), snapshot.Options{Home: home}, plan, false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "a.txt")); string(b) != "uncommitted work\n" {
		t.Fatalf("a.txt = %q", b)
	}
}
