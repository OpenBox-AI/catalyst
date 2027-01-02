package hookflow

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/snapshot"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// A backup is of the work tree that the command discards work in. Each of these
// gets none: the command does not show which tree that is, points git at
// another one (OTHER) or changes the settings that say so, or discards
// something that is in no work tree.
func TestSnapshotNeverCoversADiscardTheRestOfTheCommandRedirects(t *testing.T) {
	for name, cmd := range map[string]string{
		"pushd then popd":                      "pushd OTHER; popd; git reset --hard",
		"core.worktree appended to the config": "printf '[core]\\n\\tworktree = OTHER\\n' >> .git/config && git reset --hard",
		"submodule.recurse appended":           "printf '[submodule]\\n\\trecurse = true\\n' >> .git/config && git reset --hard",
		"git config include.path":              "git config include.path OTHER/.gitconfig && git reset --hard",
		"git config --global include.path":     "git config --global include.path OTHER/.gitconfig; git reset --hard",
		"a copied config":                      "cp OTHER/.gitconfig .git/config && git reset --hard",
		"a config written by a command":        "git config --add submodule.recurse true && git reset --hard",
		"clean after a config write":           "git config core.worktree OTHER && git clean -f",
		"an upper-case git with a work tree":   "GIT --work-tree=OTHER --git-dir=OTHER/.git reset --hard",
		"a Windows path with a work tree":      `"C:\Program Files\Git\bin\git.exe" --work-tree=OTHER reset --hard`,
		"git.exe push alone":                   "git.exe push --force origin main",
		"a stash drop alone":                   "git stash drop",
		"a forced worktree removal alone":      "git worktree remove --force ../wt",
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

// A discard is saved whatever else is on the line, in the tree it works in. The
// other commands run either way, so leaving the backup out only loses the work.
func TestSnapshotSavesADiscardBesideAnyOtherCommand(t *testing.T) {
	inOther := []string{"pushd to the other repository", "a discard inside a subshell", "another repository's folder"}
	for name, cmd := range map[string]string{
		"pushd to the other repository":         "pushd OTHER && git reset --hard",
		"HOME with a config of its own":         "HOME=OTHER git reset --hard",
		"HOME exported":                         "export HOME=OTHER; git reset --hard",
		"XDG_CONFIG_HOME":                       "XDG_CONFIG_HOME=OTHER git reset --hard",
		"environment read from a file":          "export $(cat x.env) && git reset --hard",
		"set -a and a sourced file":             "set -a; . ./x.env; set +a; git reset --hard",
		"a branch switch before the discard":    "git checkout other-branch && git reset --hard",
		"a program nobody listed":               "make reset && git reset --hard",
		"a discard inside a subshell":           "(cd OTHER && git reset --hard)",
		"a stash drop after the discard":        "git reset --hard && git stash drop",
		"a worktree removal after the discard":  "git reset --hard && git worktree remove --force ../wt",
		"the stash cleared after the discard":   "git reset --hard && git stash clear",
		"git -c on a call that precedes it":     "git -c core.worktree=OTHER status && git reset --hard",
		"the config of a neighbour call":        "git --git-dir=OTHER/.git status && git reset --hard",
		"a push in the same command":            "GIT reset --hard && GIT push --force origin main",
		"a forced clean of ignored files":       "git clean -fx",
		"a forced clean of nested repositories": "git clean -ff",
		"another repository's folder":           "cd OTHER && npm ci && git checkout . && npm test",
		"tests after the reset":                 "git reset --hard && npm test",
		"an install after the checkout":         "git checkout . && npm install",
		"a build after one file":                "git checkout -- a.txt && go build ./...",
		"an install after the clean":            "git clean -fd && npm ci",
		"make after the restore":                "git restore . ; make",
		"an install after the switch":           "git switch -f main && npm i",
		"a fetch before the reset":              "git fetch origin && git reset --hard origin/main",
		"a push after the reset":                "git reset --hard HEAD~1 && git push",
		"a clean of all ignored files":          "git clean -fdX",
		"a deletion beside the clean":           "rm -rf sub && git clean -fdx && npm ci",
		"inside an if":                          "if true; then git reset --hard; fi",
		"under sudo":                            "sudo git reset --hard",
		"a git prune after the checkout":        "git checkout -- . && git prune --expire=now",
		"a commit identity on the call":         "git -c user.name=x reset --hard",
		"a name set first":                      "git config user.name x && git reset --hard",
		"a folder that later calls leave":       "cd sub && make; cd .. && git clean -fd",
	} {
		t.Run(name, func(t *testing.T) {
			home, _, repo := safetyHome(t, devconfig.ModeCloud)
			gitRepoWithEdit(t, repo)
			if err := os.MkdirAll(filepath.Join(repo, "sub"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := writeFileT(filepath.Join(repo, "sub", "new.txt"), "new\n"); err != nil {
				t.Fatal(err)
			}
			other := t.TempDir()
			gitRepoWithEdit(t, other)
			runSafety(t, toolCall(repo, "Bash", bashInput(strings.ReplaceAll(cmd, "OTHER", filepath.ToSlash(other)))))
			snaps, _ := snapshot.List(home)
			if len(snaps) != 1 {
				t.Fatalf("%d snapshots, want 1", len(snaps))
			}
			want := repo
			if slices.Contains(inOther, name) {
				want = other
			}
			if a, b := evalPath(t, snaps[0].Repo), evalPath(t, want); a != b {
				t.Fatalf("the snapshot is of %s, want %s", a, b)
			}
		})
	}
}

// A discard, or a part of one, that gets no backup says why on the timeline.
func TestSnapshotRecordsWhyADiscardIsNotSaved(t *testing.T) {
	for cmd, want := range map[string]string{
		"git --work-tree=/srv/other reset --hard && npm test": "other_work_tree",
		"git worktree remove --force ../wt":                   "other_work_tree",
		"GIT_DIR=/srv/other/.git git reset --hard":            "git_variable_set",
		"git config core.worktree /srv/o && git reset --hard": "git_settings_changed",
		"echo x >> .git/config; git reset --hard":             "git_settings_changed",
		`cd "$D" && git reset --hard`:                         "folder_unknown",
		"f() { git reset --hard; }; cd /srv/other; f":         "folder_unknown",
		"git reset --hard && git stash drop":                  "stash",
		"git stash pop && git reset --hard":                   "stash",
		"git clean -ffdx":                                     "nested_repositories",
		"git reset --hard --recurse-submodules":               "submodule_recurse",
		"git reset --hard X && git reflog expire --all":       "history_removed",
		"git clean -nfdx":                                     "",
		"git clean -n && npm test":                            "",
		"git reset --hard && npm test":                        "",
	} {
		_, _, repo := safetyHome(t, devconfig.ModeCloud)
		gitRepoWithEdit(t, repo)
		traceDir := t.TempDir()
		restore := trace.SetDefault(&trace.Writer{Dir: traceDir, Proc: "hook"})
		runSafety(t, toolCall(repo, "Bash", bashInput(cmd)))
		restore()
		records, _, err := trace.Read(traceDir, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, rec := range records {
			if rec.Stage == trace.StageSnapshot && rec.Outcome == "skipped" {
				got, _ = rec.Detail["reason"].(string)
			}
		}
		if got != want {
			t.Errorf("%s: reason %q, want %q", cmd, got, want)
		}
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
