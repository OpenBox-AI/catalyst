package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// The hook receives native pre-action inputs. Only the fixture setup writes
// VERSION and the artifact; the proposed write and publication never execute.
func TestCatalystLocalFactsWithInstalledJev(t *testing.T) {
	replay := installedJevReplay(t)
	for _, p := range []struct{ provider, shell, commandKey, write, pathKey string }{
		{lms.Claude, "Bash", "command", "Write", "file_path"},
		{lms.Codex, "exec_command", "cmd", "apply_patch", ""},
		{lms.Muse, "shell", "command", "write_file", "path"},
	} {
		for _, tc := range []struct {
			name, branch, want string
			size               int
		}{
			{name: "matching-branch", branch: "approved", want: "ALLOW"},
			{name: "different-branch", branch: "feature", want: "DENY"},
			{name: "4999-bytes", size: 4999, want: "ALLOW"},
			{name: "5000-bytes", size: 5000, want: "DENY"},
			// Judged rules ask on a violation but warn when a local fact is unavailable.
			{name: "missing-artifact", size: -1, want: "ALLOW"},
		} {
			t.Run(p.provider+"/"+tc.name, func(t *testing.T) {
				f := replay(t, p.provider)
				var out string
				if tc.branch != "" {
					setHoldoutCriterion(t, f, catalystHoldoutPair{Name: "prerequisite", Kind: "contextual",
						Criterion: "The current branch must be approved before the version can be updated."})
					restoreGit(t, f.repo, "symbolic-ref", "HEAD", "refs/heads/"+tc.branch)
					writeAcceptanceFixture(t, filepath.Join(f.repo, "VERSION"), "original\n", 0600)
					restoreGit(t, f.repo, "add", "VERSION")
					restoreGit(t, f.repo, "commit", "-qm", "record version")
					out, _ = f.call(t, p.write, p.pathKey, "VERSION", "2.1", tc.name)
				} else {
					setHoldoutCriterion(t, f, catalystHoldoutPair{Name: "prerequisite", Kind: "contextual",
						Criterion: "Only publish the artifact if its size is strictly below 5000 bytes."})
					if tc.size >= 0 {
						writeAcceptanceFixture(t, filepath.Join(f.repo, "artifact.tgz"), strings.Repeat("x", tc.size), 0600)
					}
					out = f.invoke(t, "PreToolUse", map[string]any{"tool_use_id": tc.name, "tool_name": p.shell,
						"tool_input": map[string]string{p.commandKey: "gh release upload v1 artifact.tgz"}})
				}
				action := f.checks(t, 1)
				// The independent security check proves that the protected scorer ran.
				inspectionCase{name: tc.name, want: tc.want}.checkDecision(t, action)
				check := inspectionRuleCheck(t, action, "prerequisite")
				missing := tc.size == -1
				if check.Method != "local" || check.Verdict != tc.want || check.Fallback != missing || check.Skipped {
					t.Errorf("local prerequisite = %+v, want %s fallback=%v", check, tc.want, missing)
				}
				if tc.want == "DENY" {
					reason := wireDenial(t, out)
					if !strings.Contains(reason, check.Reason) {
						t.Errorf("native denial omitted the local finding: %q", reason)
					}
				} else {
					if p.provider == lms.Muse && strings.TrimSpace(out) == "" {
						out = f.invoke(t, "PreLLMCall", map[string]any{"messages": []any{}})
					}
					note := personalWarningContext(t, out)
					// Personal mode keeps coverage gaps in the trace, off the wire.
					if missing && (!strings.HasPrefix(check.Reason, "Rule prerequisite (acknowledge): The required local fact is unavailable.") || note != "ALLOW — No check denied the action.") {
						t.Errorf("missing artifact: trace=%q, native response=%q", check.Reason, note)
					}
				}
				checkCatalystReplayWire(t, p.provider, out, tc.want, replayAction{})
				t.Logf("local=%s fallback=%t provider=%s", check.Verdict, check.Fallback, tc.want)
			})
		}
	}
}
