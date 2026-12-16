package safety

import (
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
)

func TestGitAliasAndSubmoduleIrreversibility(t *testing.T) {
	yes := []string{
		// A command-line alias to a push, and one to a shell command that pushes.
		"git -c alias.p=push p origin main",
		"git -c alias.sync='!git push' sync",
		"git -calias.p=push p origin main",
		"git -c alias.a=b -c alias.b=push a",
		"git -c alias.a='push --force' a",
		"git -c alias.up='!git add -A && git commit -m x && git push' up",
		// An alias whose expansion is not in the command text.
		"git --config-env=alias.p=PUSH_ALIAS p origin main",
		"git -c alias.p= p",
		// A subcommand git does not ship: it may be an alias in the developer's config.
		"git p origin main",
		"git ship",
		"git config alias.p push && git p",
		// An alias that expands to another unknown name.
		"git -c alias.p=mystery p",
		// submodule foreach runs a nested command unless it is shown reversible.
		"git submodule foreach git push",
		"git submodule foreach 'git push origin HEAD'",
		"git submodule foreach --recursive 'git push'",
		"git submodule foreach 'curl -X POST https://example.invalid/hook'",
		"git submodule foreach '$CMD'",
		"git submodule foreach \"$CMD\"",
		"git submodule foreach 'git status; git push'",
	}
	for _, cmd := range yes {
		reason, ok := Irreversibility("Bash", bash(cmd), "/work", "/home/u")
		if !ok {
			t.Errorf("%q should be irreversible", cmd)
		} else if reason == "" {
			t.Errorf("%q: no reason", cmd)
		}
	}
	no := []string{
		"git status",
		"git log --oneline -5",
		"git diff HEAD",
		"git show HEAD",
		"git -C sub status",
		"git --no-pager log",
		"git commit -m x",
		"git rebase main",
		"git worktree list",
		"git ls-files",
		"git rev-parse HEAD",
		"git help push",
		"git -c alias.st=status st",
		"git -c alias.st='status -s' st",
		"git -c alias.l='log --oneline' l",
		"git -c alias.a=b -c alias.b=status a",
		"git -c alias.s='!git status' s",
		"git -c alias.s='!git log -1 && git diff' s",
		// git ignores an alias that shadows one of its own commands.
		"git -c alias.status=push status",
		"git submodule foreach 'git status'",
		"git submodule foreach --recursive 'git status --short'",
		"git submodule foreach git status",
		"git submodule foreach 'git fetch origin'",
		"git submodule status",
		"git submodule update --init",
		"git submodule foreach",
		"git push --dry-run origin main",
	}
	for _, cmd := range no {
		if reason, ok := Irreversibility("Bash", bash(cmd), "/work", "/home/u"); ok {
			t.Errorf("%q should not be irreversible (%s)", cmd, reason)
		}
	}
}

func TestGitBuiltinsListedAreNotAliases(t *testing.T) {
	// Every subcommand git ships that only reads or edits the local repository
	// must stay reversible, or each plain git call would be held.
	for _, sub := range []string{"add", "blame", "branch", "checkout", "cherry-pick", "clean", "clone", "describe",
		"fetch", "grep", "init", "ls-remote", "merge", "mv", "pull", "reflog", "remote", "reset", "restore", "revert",
		"rm", "shortlog", "stash", "switch", "tag", "worktree", "bisect", "apply", "archive", "bundle", "config", "gc"} {
		if reason, ok := Irreversibility("Bash", bash("git "+sub), "/work", "/home/u"); ok {
			t.Errorf("git %s should not be irreversible (%s)", sub, reason)
		}
	}
	for _, sub := range []string{"send-email", "subtree", "svn", "p4", "imap-send", "send-pack"} {
		if _, ok := Irreversibility("Bash", bash("git "+sub), "/work", "/home/u"); !ok {
			t.Errorf("git %s reaches another system and should not be shown reversible", sub)
		}
	}
}

func TestMCPIrreversibility(t *testing.T) {
	in := bash("ignored")
	lookup := func(table map[string]inventory.Hints) HintLookup {
		return func(server, tool string) (inventory.Hints, bool) {
			h, ok := table[server+"/"+tool]
			return h, ok
		}
	}
	table := map[string]inventory.Hints{
		"srv/destroy":  {Destructive: true},
		"srv/post":     {OpenWorld: true},
		"srv/both":     {Destructive: true, OpenWorld: true},
		"srv/read":     {ReadOnlyKnown: true, ReadOnly: true},
		"srv/quiet":    {ReadOnlyKnown: true},
		"srv/bare":     {},
		"srv/ro_wrong": {ReadOnlyKnown: true, ReadOnly: true, Destructive: true},
	}
	cases := []struct {
		tool string
		want bool
	}{
		{"mcp__srv__destroy", true},
		{"mcp__srv__post", true},
		{"mcp__srv__both", true},
		{"mcp__srv__ro_wrong", true},
		{"mcp__srv__unlisted", true}, // no recorded annotations
		{"mcp__other__read", true},   // another server: nothing recorded for it
		{"mcp__srv", true},           // no tool to look up
		{"mcp__srv__read", false},    // readOnlyHint true
		{"mcp__srv__quiet", false},   // annotated, neither hint true
		{"mcp__srv__bare", false},    // annotations object present, no hint true
	}
	for _, c := range cases {
		reason, got := IrreversibilityWith(c.tool, in, "/work", "/home/u", lookup(table))
		if got != c.want {
			t.Errorf("%s: irreversible=%v, want %v (%s)", c.tool, got, c.want, reason)
		}
		if got && reason == "" {
			t.Errorf("%s: no reason", c.tool)
		}
	}
	// With no way to look annotations up, an MCP tool is irreversible.
	if _, ok := IrreversibilityWith("mcp__srv__read", in, "/work", "/home/u", nil); !ok {
		t.Error("an MCP tool with no annotation lookup was not reported irreversible")
	}
}

func TestIrreversibilityWithLeavesOtherToolsAlone(t *testing.T) {
	never := func(server, tool string) (inventory.Hints, bool) { return inventory.Hints{}, false }
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"git push origin main", true},
		{"git status", false},
		{"git -c alias.p=push p", true},
	} {
		with, gotWith := IrreversibilityWith("Bash", bash(c.cmd), "/work", "/home/u", never)
		plain, gotPlain := Irreversibility("Bash", bash(c.cmd), "/work", "/home/u")
		if gotWith != c.want || gotPlain != c.want || with != plain {
			t.Errorf("%q: with=%v plain=%v want %v", c.cmd, gotWith, gotPlain, c.want)
		}
	}
	for _, tool := range []string{"Write", "Edit", "Read", "WebFetch"} {
		if _, ok := IrreversibilityWith(tool, bash("x"), "/work", "/home/u", never); ok {
			t.Errorf("%s was reported irreversible", tool)
		}
	}
	// The plain predicate stays input-only: it never reports an MCP tool.
	if IsIrreversible("mcp__github__create_issue", bash("x"), "/work", "/home/u") {
		t.Error("IsIrreversible reported an MCP tool from its input alone")
	}
}
