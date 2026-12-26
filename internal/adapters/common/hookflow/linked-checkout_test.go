package hookflow

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
)

func TestCleanupCheckoutIdentity(t *testing.T) {
	main := constraints.Canonical(t.TempDir())
	gitRepoWithEdit(t, main)
	linked := filepath.Join(constraints.Canonical(t.TempDir()), "linked checkout")
	gitIn(t, main, "worktree", "add", "-q", "-b", "topic", linked)
	other := constraints.Canonical(t.TempDir())
	gitIn(t, other, "init", "-q")
	copied := constraints.Canonical(t.TempDir())
	marker, err := os.ReadFile(filepath.Join(linked, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	writeGitFixture(t, filepath.Join(copied, ".git"), string(marker))
	detached := filepath.Join(constraints.Canonical(t.TempDir()), "detached")
	gitIn(t, main, "worktree", "add", "-q", "--detach", detached)
	if _, ok := cleanupCheckout(linked, nil, constraints.WorktreeCleanup{Start: other, Directory: main, Target: linked}); ok {
		t.Fatal("accepted a cleanup starting in an unrelated native workdir")
	}
	for _, tc := range []struct {
		name, session, dir, target, branch string
		changes                            []constraints.FileChange
		want                               bool
	}{
		{"linked session", linked, main, linked, "topic", nil, true},
		{"main session", main, main, linked, "", nil, true},
		{"linked siblings", detached, detached, linked, "topic", nil, true},
		{"detached checkout", detached, main, detached, "", nil, true},
		{"branch of detached checkout", detached, main, detached, "topic", nil, false},
		{"scratch backup", linked, main, linked, "", []constraints.FileChange{{Path: filepath.Join(t.TempDir(), "backup")}}, true},
		{"other session", other, main, linked, "", nil, false},
		{"other command directory", linked, other, linked, "", nil, false},
		{"copied marker", main, main, copied, "", nil, false},
		{"copied session", copied, main, linked, "", nil, false},
		{"wrong branch", linked, main, linked, "main", nil, false},
		{"unknown write", linked, main, linked, "", []constraints.FileChange{{}}, false},
		{"different tree write", linked, main, linked, "", []constraints.FileChange{{Path: filepath.Join(main, "backup")}}, false},
		{"other repo write", linked, main, linked, "", []constraints.FileChange{{Path: filepath.Join(other, "backup")}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, ok := cleanupCheckout(tc.session, tc.changes, constraints.WorktreeCleanup{Start: tc.session, Target: tc.target, Directory: tc.dir, Branch: tc.branch})
			if ok != tc.want || ok && root != tc.target {
				t.Fatalf("root %q, verified %v", root, ok)
			}
		})
	}
}

func TestCleanupCheckoutLoadsSharedRulesAndRejectsLegacyConflict(t *testing.T) {
	main := constraints.Canonical(t.TempDir())
	gitRepoWithEdit(t, main)
	linked := filepath.Join(constraints.Canonical(t.TempDir()), "linked")
	gitIn(t, main, "worktree", "add", "-q", "-b", "topic", linked)
	const rule = "version: 1\nrules:\n  - label: marker\n    instruction: Leave marker alone.\n    check:\n      kind: path_scope\n      deny: [marker.txt]\n    on_violation: block\n    on_timeout: block\n    reason_policy: optional\n    owner: me\n"
	writeGitFixture(t, filepath.Join(main, localcore.RepoRuleFile), rule)
	g := OrgGate{Scope: constraints.Scope{Checkout: linked}, Cwd: linked,
		Source: localcore.FileSource{RepoRoot: linked, Repo: "local/test/repo", AgentID: "test"}}
	input := bashInput("set -e\nworktree=\"$PWD\"\nmain=\"" + filepath.ToSlash(main) + "\"\ncd \"$main\"\ngit worktree remove \"$worktree\"\ngit branch -d topic")
	load := g.AutonomousRulesFor("Bash", input)
	root, rules, err := load()
	if err != nil || root != linked || len(rules) != 1 || rules[0].Label != "marker" {
		t.Fatalf("root %q, rules %v, error %v", root, rules, err)
	}
	writeGitFixture(t, filepath.Join(linked, localcore.RepoRuleFile), rule+"\n")
	var fileErr *localcore.RuleFileError
	if _, _, err := load(); !errors.As(err, &fileErr) {
		t.Fatalf("expected legacy conflict, got %v", err)
	}
	writeGitFixture(t, filepath.Join(linked, localcore.RepoRuleFile), rule)
	path, err := localcore.RepoRulePath(main)
	if err != nil {
		t.Fatal(err)
	}
	writeGitFixture(t, path, "version: [")
	if _, _, err := load(); !errors.As(err, &fileErr) || fileErr.Path != path {
		t.Fatalf("invalid shared rules did not preserve their source error: %v", err)
	}
}
