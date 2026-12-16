package hookflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/snapshot"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// A discard is covered by a snapshot of the call's own work tree only when the
// rest of the command cannot change where git looks, or what it reads, after
// the snapshot is taken. Each of these was a discard that ran with no question
// and either no snapshot or one of the wrong tree, while another repository
// (OTHER) held uncommitted work: the command moves to it, points git at it, or
// turns a setting on that makes the discard reach into it.
func TestSnapshotNeverCoversADiscardTheRestOfTheCommandRedirects(t *testing.T) {
	for name, cmd := range map[string]string{
		"pushd to the other repository":         "pushd OTHER && git reset --hard",
		"pushd then popd":                       "pushd OTHER; popd; git reset --hard",
		"core.worktree appended to the config":  "printf '[core]\\n\\tworktree = OTHER\\n' >> .git/config && git reset --hard",
		"submodule.recurse appended":            "printf '[submodule]\\n\\trecurse = true\\n' >> .git/config && git reset --hard",
		"HOME with a config of its own":         "HOME=OTHER git reset --hard",
		"HOME exported":                         "export HOME=OTHER; git reset --hard",
		"XDG_CONFIG_HOME":                       "XDG_CONFIG_HOME=OTHER git reset --hard",
		"environment read from a file":          "export $(cat x.env) && git reset --hard",
		"set -a and a sourced file":             "set -a; . ./x.env; set +a; git reset --hard",
		"git config include.path":               "git config include.path OTHER/.gitconfig && git reset --hard",
		"git config --global include.path":      "git config --global include.path OTHER/.gitconfig; git reset --hard",
		"a copied config":                       "cp OTHER/.gitconfig .git/config && git reset --hard",
		"a config written by a command":         "git config --add submodule.recurse true && git reset --hard",
		"clean after a config write":            "git config core.worktree OTHER && git clean -f",
		"a branch switch before the discard":    "git checkout other-branch && git reset --hard",
		"a program nobody listed":               "make reset && git reset --hard",
		"a discard inside a subshell":           "(cd OTHER && git reset --hard)",
		"a stash drop after the discard":        "git reset --hard && git stash drop",
		"a worktree removal after the discard":  "git reset --hard && git worktree remove --force ../wt",
		"the stash cleared after the discard":   "git reset --hard && git stash clear",
		"git -c on a call that precedes it":     "git -c core.worktree=OTHER status && git reset --hard",
		"the config of a neighbour call":        "git --git-dir=OTHER/.git status && git reset --hard",
		"an upper-case git with a work tree":    "GIT --work-tree=OTHER --git-dir=OTHER/.git reset --hard",
		"a Windows path with a work tree":       `"C:\Program Files\Git\bin\git.exe" --work-tree=OTHER reset --hard`,
		"a push in the same command":            "GIT reset --hard && GIT push --force origin main",
		"git.exe push alone":                    "git.exe push --force origin main",
		"a stash drop alone":                    "git stash drop",
		"a forced worktree removal alone":       "git worktree remove --force ../wt",
		"a forced clean of ignored files":       "git clean -fx",
		"a forced clean of nested repositories": "git clean -ff",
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
				t.Fatalf("a snapshot was taken for a call it cannot stand behind: %+v", snaps)
			}
		})
	}
}

// Every discard a snapshot fully undoes runs without a question once its work
// tree is saved: the forms that used to run with no snapshot at all, and the
// ordinary neighbours a discard has in one command.
func TestSnapshotCoversEveryDiscardItUndoes(t *testing.T) {
	for name, cmd := range map[string]string{
		"clean without -d":                     "git clean -f",
		"checkout -f a branch":                 "git checkout -f main",
		"switch --discard-changes":             "git switch --discard-changes main",
		"switch -f":                            "git switch -f main",
		"checkout of a path from HEAD":         "git checkout HEAD a.txt",
		"rm -rf":                               "git rm -rf .",
		"rm -f":                                "git rm -f a.txt",
		"read-tree -u --reset":                 "git read-tree -u --reset HEAD",
		"checkout-index -f -a":                 "git checkout-index -f -a",
		"an upper-case git":                    "GIT reset --hard",
		"git.exe":                              "git.exe reset --hard",
		"a Windows path":                       `"C:\Program Files\Git\bin\git.exe" reset --hard`,
		"cd to a subdirectory":                 "cd sub && git checkout -- .",
		"a stash first":                        "git stash && git reset --hard",
		"a status and a print":                 "git status && echo going && git reset --hard && echo done",
		"output piped to a reader":             "git reset --hard 2>&1 | tail -3",
		"a read of the configuration":          "git config --get core.worktree && git reset --hard",
		"add and commit before the discard":    "git add -A && git commit -q -m x && git reset --hard HEAD~1",
		"the discard under timeout":            "timeout 30 git reset --hard",
		"output discarded":                     "git reset --hard > /dev/null 2>&1",
		"two discards in one tree":             "git reset --hard && git clean -f",
		"a discard before and after a listing": "ls && git clean -fd && ls -la",
	} {
		t.Run(name, func(t *testing.T) {
			home, dir, repo := safetyHome(t, devconfig.ModeCloud)
			lockdown(t, dir)
			gitRepoWithEdit(t, repo)
			if err := writeFileT(filepath.Join(repo, "untracked.txt"), "new\n"); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(repo, "sub"), 0o755); err != nil {
				t.Fatal(err)
			}
			if denied, out := runSafety(t, toolCall(repo, "Bash", bashInput(cmd))); denied {
				t.Fatalf("%q was stopped: %s", cmd, out)
			}
			snaps, _ := snapshot.List(home)
			if len(snaps) != 1 {
				t.Fatalf("%d snapshots, want 1", len(snaps))
			}
			if a, b := evalPath(t, snaps[0].Repo), evalPath(t, repo); a != b {
				t.Fatalf("the snapshot is of %s, want %s", a, b)
			}
		})
	}
}

// A snapshot is taken only for a discard the check classified: the new forms
// are findings under the rule that names them.
func TestSnapshotRecordsTheRuleOfTheNewForms(t *testing.T) {
	for cmd, rule := range map[string]string{
		"git clean -f":         "dangerous_commands/git-clean-force",
		"git checkout -f main": "dangerous_commands/git-checkout-discard",
		"git rm -rf .":         "dangerous_commands/git-rm-force",
	} {
		t.Run(cmd, func(t *testing.T) {
			home, dir, repo := safetyHome(t, devconfig.ModeCloud)
			lockdown(t, dir)
			gitRepoWithEdit(t, repo)
			if denied, out := runSafety(t, toolCall(repo, "Bash", bashInput(cmd))); denied {
				t.Fatalf("stopped: %s", out)
			}
			snaps, _ := snapshot.List(home)
			if len(snaps) != 1 || len(snaps[0].Trigger) != 1 || snaps[0].Trigger[0] != rule {
				t.Fatalf("snapshots = %+v, want one triggered by %s", snaps, rule)
			}
		})
	}
}

// Worktree backups cannot restore a stash or a different worktree.
func TestSnapshotSkipsStashDropAndWorktreeRemoval(t *testing.T) {
	for _, cmd := range []string{"git stash drop", "git worktree remove --force ../wt"} {
		t.Run(cmd, func(t *testing.T) {
			home, dir, repo := safetyHome(t, devconfig.ModeCloud)
			lockdown(t, dir)
			gitRepoWithEdit(t, repo)
			runSafety(t, toolCall(repo, "Bash", bashInput(cmd)))
			if snaps, _ := snapshot.List(home); len(snaps) != 0 {
				t.Fatalf("snapshots = %+v", snaps)
			}
		})
	}
}

// Every snapshot record names the call it belongs to, the ones for a call that
// was not saved as well as the one for a call that was: the timeline needs both
// to tell a call saved whole from one saved in part.
func TestSnapshotRecordsNameTheirCallWhetherSavedOrNot(t *testing.T) {
	for _, outcome := range []string{"ok", "skipped"} {
		t.Run(outcome, func(t *testing.T) {
			_, dir, repo := safetyHome(t, devconfig.ModeCloud)
			lockdown(t, dir)
			gitRepoWithEdit(t, repo)
			traceDir := t.TempDir()
			t.Cleanup(trace.SetDefault(&trace.Writer{Dir: traceDir, Proc: "hook"}))
			if outcome == "skipped" {
				t.Setenv("GIT_INDEX_FILE", filepath.Join(t.TempDir(), "index"))
			}
			runSafety(t, toolCall(repo, "Bash", bashInput("git reset --hard")))
			records, _, err := trace.Read(traceDir, nil)
			if err != nil {
				t.Fatal(err)
			}
			seen := 0
			for _, rec := range records {
				if rec.Stage != trace.StageSnapshot {
					continue
				}
				seen++
				if rec.Outcome != outcome {
					t.Errorf("outcome = %q, want %q", rec.Outcome, outcome)
				}
				if got, _ := rec.Detail["tool_use_id"].(string); got != "toolu_1" {
					t.Errorf("%s record carries tool_use_id %q, want toolu_1", rec.Outcome, got)
				}
			}
			if seen == 0 {
				t.Fatal("no snapshot record was traced")
			}
		})
	}
}
