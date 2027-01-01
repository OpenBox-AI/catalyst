package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// The cleanup script is only PreToolUse input. No shell runs it.
func TestLinkedWorktreeCleanupHook(t *testing.T) {
	if testing.Short() {
		t.Skip("runs compiled hooks")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, tool := range provider.Supported() {
		t.Run(tool, func(t *testing.T) {
			for _, key := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "MUSE_HOME"} {
				t.Setenv(key, t.TempDir())
			}
			f := newObservedWorktreeFixture(t, bin, tool, false)
			main := f.repo
			root := filepath.Dir(main)
			f.repo = filepath.Join(root, "linked")
			other := filepath.Join(root, "other")
			branch := "fix/fixture-" + tool
			restoreGit(t, main, "worktree", "add", "-q", "-b", branch, f.repo)
			restoreGit(t, root, "init", "-q", other)
			const label = "protect-guide"
			writeObservedRuleSet(t, main, observedRuleFixture{label: label, expression: `changed("docs/guide.md")`, scope: "docs/guide.md", defaultAction: true})
			writeCleanupPersonalRule(t, filepath.Join(root, "home", localcore.UserRuleFile))
			f.hookAs(t, "SessionStart", "", "", map[string]any{"source": "startup"})
			call := func(t *testing.T, id, script string) string {
				t.Helper()
				return f.hookAs(t, "PreToolUse", "", "", observedNativeCommand(tool, script), map[string]any{"tool_use_id": id})
			}
			cleanup := fmt.Sprintf(`export PATH="$HOME/.nvm/versions/node/v24.15.0/bin:$PATH" S=%s; export GOMAXPROCS=2 CARGO_BUILD_JOBS=2 VITEST_MAX_WORKERS=2; set -e
worktree="$PWD"
main=%s
test "$worktree" = "%s"
test "$(git rev-parse HEAD)" = 0123456789abcdef0123456789abcdef01234567
test -z "$(git status --porcelain)"
git merge-base --is-ancestor HEAD origin/develop
journal=docs/fixture.md
cp "$journal" "$S/journal.txt"
cmp "$journal" "$S/journal.txt"
cd "$main"
git worktree remove "$worktree"
git branch -d %s
test ! -e "$worktree"
if git worktree list --porcelain | grep -Fx "worktree $worktree"; then exit 1; fi
git log -1 --oneline origin/develop
echo 'Worktree removal verified'`, filepath.ToSlash(root), filepath.ToSlash(main), filepath.ToSlash(f.repo), branch)
			t.Run("cleanup", func(t *testing.T) {
				out := call(t, "cleanup", cleanup)
				context := personalWarningContext(t, out)
				if tool == "muse" && out != "" || tool != "muse" && context != "" && !strings.Contains(context, "ALLOW") {
					t.Fatalf("unexpected cleanup response %q", out)
				}
			})
			for _, tc := range []struct{ rule, file string }{
				{label, "guide.md"}, {"protect-notes", "notes.md"},
			} {
				t.Run(tc.rule, func(t *testing.T) {
					script := strings.ReplaceAll(cleanup, `"$S/journal.txt"`, `"$S/linked/docs/`+tc.file+`"`)
					// What the script changes can't all be known before it runs.
					requireSharedRuleDenial(t, call(t, tc.rule, script), tc.rule, "The CEL check could not evaluate the action")
				})
			}
			for _, tc := range []struct{ id, script string }{
				{"unrelated", strings.Replace(cleanup, filepath.ToSlash(main), filepath.ToSlash(other), 1)},
				{"wrong-branch", strings.Replace(cleanup, "branch -d "+branch, "branch -d another", 1)},
				{"other-backup", strings.ReplaceAll(cleanup, "$S/journal.txt", "$S/other/journal.txt")},
				{"unknown", strings.Replace(cleanup, `cd "$main"`, `cd "$UNKNOWN"`, 1)},
			} {
				t.Run(tc.id, func(t *testing.T) {
					reason := wireDenial(t, call(t, tc.id, tc.script))
					want := "same rule scope"
					if tc.id == "unknown" {
						want = "working directory or backup destination"
					}
					if !strings.Contains(reason, want) {
						t.Fatalf("unexpected location refusal: %s", reason)
					}
				})
			}
		})
	}
}

func writeCleanupPersonalRule(t *testing.T, path string) {
	t.Helper()
	const source = `version: 2
rules:
  - id: protect-notes
    text: Keep notes unchanged
    scope: {paths: [docs/notes.md]}
`
	rules, err := rulefile.Parse([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	entry := rulelock.Entry{Method: rulelock.MethodExact, Check: map[string]any{"engine": "cel", "input_version": 1, "expr": `changed("docs/notes.md")`}}
	if err := lock.Put(rules[0], entry, "fixture", "fixture"); err != nil {
		t.Fatal(err)
	}
	writeAcceptanceFixture(t, path, source, 0600)
	if err := rulelock.Write(rulelock.PathFor(path), lock); err != nil {
		t.Fatal(err)
	}
}
