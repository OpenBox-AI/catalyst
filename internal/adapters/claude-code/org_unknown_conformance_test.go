package claudecode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnknownRuleCheckoutHoldsRegardlessOfLegacyTimeout(t *testing.T) {
	cases := []struct{ name, onViolation, onTimeout string }{
		{"block", "block", "block"},
		{"allow", "acknowledge", "allow"},
		{"acknowledge", "acknowledge", "acknowledge"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			standaloneHookEnv(t)
			cwd := orgRuleCheckout(t, tc.onViolation, tc.onTimeout)
			sid := "org-unknown-" + tc.name
			run := func(id, command string) string {
				payload, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "session_id": sid, "cwd": cwd,
					"tool_name": "Bash", "tool_use_id": id, "tool_input": map[string]string{"command": command}})
				var stdout bytes.Buffer
				RunHook("PreToolUse", bytes.NewReader(payload), &stdout, nopLogger())
				return stdout.String()
			}
			// The command changes into a directory known only at run time,
			// so no repository's rules can be placed.
			out := run("toolu_"+sid, `cd "$WORKDIR" && echo hi > $OUT`)
			decision, reason := denyOf(t, out)
			if decision != "deny" || !strings.Contains(reason, "rule files could not be verified") || strings.Contains(reason, "Allow once") {
				t.Fatalf("unverified rule scope should hold independently of review: %s", out)
			}
			// A write to a path known only at run time, from a known working
			// directory, is checked against that checkout's rules.
			out = run("toolu_placed_"+sid, "echo hi > $OUT")
			if strings.Contains(out, "rule files could not be verified") {
				t.Fatalf("a write from a known directory was not placed in its checkout: %s", out)
			}
			if tc.onViolation == "block" {
				if decision, reason := denyOf(t, out); decision != "deny" || !strings.Contains(reason, "no-forbidden") {
					t.Fatalf("the checkout's rule did not check the unresolved write: %s", out)
				}
			}
		})
	}
}

// orgRuleCheckout is a checkout with one rule file rule denying changes
// under forbidden/, with the given actions.
func orgRuleCheckout(t *testing.T, onViolation, onTimeout string) string {
	t.Helper()
	cwd := filepath.Join(t.TempDir(), "project")
	if err := os.MkdirAll(filepath.Join(cwd, ".openbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	if canon, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = canon
	}
	rules := "version: 1\nrules:\n" +
		"  - label: no-forbidden\n" +
		"    instruction: Leave the forbidden directory alone\n" +
		"    check:\n      kind: path_scope\n      deny: [\"forbidden/**\"]\n" +
		"    on_violation: " + onViolation + "\n" +
		"    on_timeout: " + onTimeout + "\n" +
		"    owner: me\n"
	if err := os.WriteFile(filepath.Join(cwd, ".openbox", "constraints.yaml"), []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	return cwd
}
