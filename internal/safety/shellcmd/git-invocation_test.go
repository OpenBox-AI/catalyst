package shellcmd

import (
	"slices"
	"testing"
)

func TestGitInvocationEffects(t *testing.T) {
	git := func(args ...string) GitPlan { return GitInvocation(args) }
	a := git("-C", "src", "-C", "nested", "--literal-pathspecs", "add", "--", "--output")
	if !a.Index || !a.ReadsWorktree || a.Output || !a.Literal || !slices.Equal(a.Directories, []string{"src", "nested"}) {
		t.Fatal(a)
	}
	if p := git("diff", "--cached"); p.Index || !p.ReadsIndex || p.ReadsWorktree {
		t.Fatal(p)
	}
	if p := git("restore", "--staged", "--worktree", "--", "note"); !p.Worktree || !p.Index {
		t.Fatal(p)
	}
	if p := git("push", "origin", "main"); !p.Network || !p.Refs {
		t.Fatal(p)
	}
	if !git("diff", "--output=file").Output || !git("diff", "--ext-diff").Helper || !git("add", "--pathspec-from-file=-").ExternalInput {
		t.Fatal("missing secondary effect")
	}
	for _, args := range [][]string{{"-c", "alias.x=add", "x", "."}, {"--git-dir", "other", "status"}, {"-C"}} {
		if git(args...).Verb != "" {
			t.Error("trusted override")
		}
	}
}
