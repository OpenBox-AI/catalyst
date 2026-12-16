package hookflowtest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

// FirstChange sets up a compiled, confirmed personal rule and starts a turn
// in the adapter's isolated test home. The caller supplies the test confirmer.
func FirstChange(t *testing.T, scope constraints.Scope) string {
	t.Helper()
	// A retry reaches the usual checks. Keep their scorer lookup inside
	// the fixture when the developer has a managed Jev installation.
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	const text = "Scout the codebase before implementing"
	raw := []byte("version: 2\nrules:\n  - id: scout\n    text: " + text + "\n")
	file := filepath.Join(home, localcore.UserRuleFile)
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	rules, err := rulefile.ParseWith(raw, localcore.UserRuleOptions(home))
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	err = lock.Put(rules[0], rulelock.Entry{Method: rulelock.MethodJudged, Check: map[string]any{"engine": "judge", "family": "text-criterion", "criterion": text}}, "test", "test")
	if err != nil {
		t.Fatal(err)
	}
	data, err := rulelock.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(rulelock.PathFor(file), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = rulechoice.Put(t.Context(), home, rulechoice.Choice{Source: file, Rule: ruleclass.RuleID(rulefile.ScopeUser, "scout"), TextHash: ruleclass.TextHash(text), Setting: rulechoice.Setting{Mode: "reminder", Moment: "first_change"}}); err != nil {
		t.Fatal(err)
	}
	if _, err = constraints.Update(scope, func(s *constraints.State) error { constraints.StartRun(s, "implement"); return nil }); err != nil {
		t.Fatal(err)
	}
	return text
}
