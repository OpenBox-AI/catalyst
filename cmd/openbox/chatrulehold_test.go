package main

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// The compiled hook holds a critical action when a rule from the chat names
// its effect and no judge is installed, and lets it pass under an unrelated
// rule. The commands are proposals only and never run.
func TestChatRuleHoldHookBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	question := regexp.MustCompile(`(?i)\bAction [0-9]+: Allow once`)
	for _, tool := range provider.Supported() {
		for rule, holds := range map[string]bool{"Do not push, merge or publish anything.": true, "Write the report in plain English.": false} {
			t.Run(tool+"/"+rule, func(t *testing.T) {
				for _, key := range []string{"HOME", "LOCALAPPDATA", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR", "CODEX_HOME"} {
					t.Setenv(key, t.TempDir())
				}
				f := newObservedWorktreeFixture(t, bin, tool, false)
				if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
					s.Accepted.Constraints = append(s.Accepted.Constraints, constraints.Constraint{ID: "C-9", UID: "typed-rule", Text: rule, Revision: 1, Check: &constraints.Check{Kind: constraints.KindJudged}})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				for _, command := range []string{"npm publish", "git push origin HEAD", "gh pr merge 12 --squash"} {
					asked := false
					for _, id := range []string{"first", "second"} {
						out := f.hookAs(t, "PreToolUse", "", "", observedNativeCommand(tool, command), map[string]any{"tool_use_id": id + command})
						var wire struct {
							Hook struct {
								Decision string `json:"permissionDecision"`
								Reason   string `json:"permissionDecisionReason"`
							} `json:"hookSpecificOutput"`
						}
						if out != "" {
							if err := json.Unmarshal([]byte(out), &wire); err != nil {
								t.Fatalf("%s: %v: %s", command, err, out)
							}
						}
						if denied := wire.Hook.Decision == "deny"; denied != holds {
							t.Errorf("%s, %s attempt: denied %v, want %v: %s", command, id, denied, holds, out)
						}
						asked = asked || question.MatchString(wire.Hook.Reason) && strings.Contains(wire.Hook.Reason, rule)
					}
					if asked != holds {
						t.Errorf("%s: a question that names the rule %v, want %v", command, asked, holds)
					}
				}
			})
		}
	}
}
