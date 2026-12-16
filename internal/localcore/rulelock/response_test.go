package rulelock

import (
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
)

func TestExactActionSurvivesRuleRecompile(t *testing.T) {
	const text = "version: 2\nrules:\n  - id: git-review\n    text: Ask me before running git reset --hard, git clean -f, or git push --force\n"
	check := map[string]any{"engine": "cel", "input_version": 1, "expr": `command_matches("git reset --hard")`, "applies_to": map[string]any{"kinds": []any{"command"}}}
	path := filepath.Join(t.TempDir(), "rules.lock.yaml")
	var previous string
	for _, tc := range []struct{ action, timeout string }{{"block", "block"}, {"acknowledge", "allow"}} {
		original := parseRules(t, text+"    on_violation: "+tc.action+"\n")
		saved := rulefile.MarshalV2([]rulefile.V2Rule{rulefile.AsV2(original[0], "")})
		rr := parseRules(t, string(saved))
		var revision string
		for range 2 {
			lock := compiled(t, rr, check)
			if err := Write(path, lock); err != nil {
				t.Fatal(err)
			}
			loaded, err := Read(path)
			if err != nil {
				t.Fatal(err)
			}
			rules := served(t, rr, loaded)
			if len(rules) != 1 || rules[0].OnViolation != tc.action || rules[0].OnTimeout != tc.timeout || rules[0].RuleRevisionUID == previous || rules[0].RuleRevisionUID == "" || (revision != "" && revision != rules[0].RuleRevisionUID) {
				t.Fatalf("response or revision lost after reload for %s", tc.action)
			}
			revision = rules[0].RuleRevisionUID
		}
		previous = revision
	}
}
