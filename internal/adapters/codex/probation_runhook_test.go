package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const probationRuleID = "do-not-change-files-under-example-backend"

// writeProbationRules writes the repository rule file with one rule and
// status (none: the rule is active), and its compiled exact check when lock
// is set: status is not part of the rule's content, so arming keeps the lock
// entry fresh.
func writeProbationRules(t *testing.T, cwd, status string, lock bool) {
	t.Helper()
	text := "version: 2\nrules:\n  - id: " + probationRuleID + "\n    text: Do not change files under example-backend\n"
	if status != "" {
		text += "    status: " + status + "\n"
	}
	ruleFile := filepath.Join(cwd, ".openbox", "constraints.yaml")
	if err := os.WriteFile(ruleFile, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if !lock {
		return
	}
	rules, err := rulefile.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	var l rulelock.File
	if err := l.Put(rules[0], rulelock.Entry{Method: rulelock.MethodExact, Check: map[string]any{
		"engine": "cel", "input_version": 1, "expr": `changed("example-backend/**")`,
		"applies_to": map[string]any{"kinds": []any{"change"}, "paths": []any{"example-backend/**"}},
	}}, "m", "p"); err != nil {
		t.Fatal(err)
	}
	if err := rulelock.Write(rulelock.PathFor(ruleFile), l); err != nil {
		t.Fatal(err)
	}
}

// A new block rule in probation is evaluated on the real hook and recorded as
// what it would have stopped, while the agent gets exactly the response it
// gets with no rule at all. Armed, the same rule denies the same patch.
func TestProbationRuleStopsNothingUntilArmed_Codex(t *testing.T) {
	standaloneHookEnv(t)
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	cwd := filepath.Join(t.TempDir(), "project")
	if err := os.MkdirAll(filepath.Join(cwd, ".openbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	if canon, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = canon
	}
	cwdJSON, _ := json.Marshal(cwd)
	const sid = "probation-rule-codex"
	runHook(t, "SessionStart", `{"hook_event_name":"SessionStart","session_id":"`+sid+`","cwd":`+string(cwdJSON)+`,"source":"startup"}`)
	patch, _ := json.Marshal(map[string]string{"command": "*** Begin Patch\n*** Add File: example-backend/x.ts\n+export const x = 1;\n*** End Patch"})
	write := func() string {
		out, _ := runHook(t, "PreToolUse", `{"hook_event_name":"PreToolUse","session_id":"`+sid+`","cwd":`+string(cwdJSON)+
			`,"tool_name":"apply_patch","tool_use_id":"call-same","tool_input":`+string(patch)+`}`)
		return out
	}

	clean := write()
	writeProbationRules(t, cwd, "probation", true)
	if held := write(); held != clean || strings.Contains(clean, probationRuleID) {
		t.Fatalf("a probation violation changed the hook output:\n got %q\nwant %q", held, clean)
	}
	recs, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(recs)
	if !strings.Contains(string(raw), `"would_stop":true`) || !strings.Contains(string(raw), `"probation":true`) {
		t.Fatalf("the trace does not record what the rule would have stopped: %s", raw)
	}
	writeProbationRules(t, cwd, "", false)
	if armed := write(); !conformance.ToolDenial(armed, probationRuleID) {
		t.Fatalf("the armed rule did not deny the patch: %s", armed)
	}
}
