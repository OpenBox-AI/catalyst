package claudecode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

// A plain-words repo rule compiled to an exact check blocks the write it
// matches, even beside a judged rule that only asks: the agent is denied,
// not asked about the other rule, and the deny names the broken rule.
func TestStandaloneCompiledExactRuleDeniesTheWrite(t *testing.T) {
	standaloneHookEnv(t)
	t.Setenv("HOME", t.TempDir()) // the lockfile's file lock lives in the user cache dir
	cwd := filepath.Join(t.TempDir(), "project")
	if err := os.MkdirAll(filepath.Join(cwd, ".openbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	if canon, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = canon
	}
	text := "version: 2\nrules:\n" +
		"  - id: do-not-change-files-under-example-backend\n    text: Do not change files under example-backend\n" +
		"  - id: use-design-tokens-for-every-colour-in-example-fe\n    text: Use design tokens for every colour in example-fe\n"
	ruleFile := filepath.Join(cwd, ".openbox", "constraints.yaml")
	if err := os.WriteFile(ruleFile, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	rules, err := rulefile.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	if err := lock.Put(rules[0], rulelock.Entry{Method: rulelock.MethodExact, Check: map[string]any{
		"engine": "cel", "input_version": 1, "expr": `changed("example-backend/**")`,
		"applies_to": map[string]any{"kinds": []any{"change"}, "paths": []any{"example-backend/**"}},
	}}, "m", "p"); err != nil {
		t.Fatal(err)
	}
	if err := lock.Put(rules[1], rulelock.Entry{Method: rulelock.MethodJudged, Check: map[string]any{
		"engine": "judge", "family": "text-criterion", "criterion": "Use design tokens for every colour in example-fe",
	}}, "m", "p"); err != nil {
		t.Fatal(err)
	}
	if err := rulelock.Write(rulelock.PathFor(ruleFile), lock); err != nil {
		t.Fatal(err)
	}

	cwdJSON, _ := json.Marshal(cwd)
	write, _ := json.Marshal(map[string]string{"file_path": filepath.Join(cwd, "example-backend", "x.ts"), "content": "export const x = 1;\n"})
	const sid = "standalone-compiled-rule"
	var out bytes.Buffer
	RunHook("SessionStart", strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"`+sid+`","cwd":`+string(cwdJSON)+`,"source":"startup"}`), &bytes.Buffer{}, nopLogger())
	RunHook("PreToolUse", strings.NewReader(`{"hook_event_name":"PreToolUse","session_id":"`+sid+`","cwd":`+string(cwdJSON)+
		`,"tool_name":"Write","tool_use_id":"tu-1","tool_input":`+string(write)+`}`), &out, nopLogger())

	if !conformance.ToolDenialRequiresRevision(out.String(), "do-not-change-files-under-example-backend") {
		t.Fatalf("compiled rule did not deny the edit: %s", out.String())
	}
}
