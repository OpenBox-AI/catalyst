package claudecode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// probationRuleText is a repository rule file holding one rule, written with
// status (none: the rule is active).
func probationRuleText(status string) string {
	text := "version: 2\nrules:\n  - id: do-not-change-files-under-example-backend\n    text: Do not change files under example-backend\n"
	if status != "" {
		text += "    status: " + status + "\n"
	}
	return text
}

// writeProbationRules writes the rule file with status, and its compiled
// exact check once: status is not part of the rule's content, so arming
// keeps the lock entry fresh.
func writeProbationRules(t *testing.T, cwd, status string, lock bool) {
	t.Helper()
	ruleFile := filepath.Join(cwd, ".openbox", "constraints.yaml")
	if err := os.WriteFile(ruleFile, []byte(probationRuleText(status)), 0o600); err != nil {
		t.Fatal(err)
	}
	if !lock {
		return
	}
	rules, err := rulefile.Parse([]byte(probationRuleText(status)))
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
// gets with no rule at all. Armed, the same rule denies the same write.
func TestProbationRuleStopsNothingUntilArmed_Claude(t *testing.T) {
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
	const sid = "probation-rule"
	RunHook("SessionStart", strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"`+sid+`","cwd":`+string(cwdJSON)+`,"source":"startup"}`), &bytes.Buffer{}, nopLogger())
	write := func() string {
		input, _ := json.Marshal(map[string]string{"file_path": filepath.Join(cwd, "example-backend", "x.ts"), "content": "export const x = 1;\n"})
		var out bytes.Buffer
		RunHook("PreToolUse", strings.NewReader(`{"hook_event_name":"PreToolUse","session_id":"`+sid+`","cwd":`+string(cwdJSON)+
			`,"tool_name":"Write","tool_use_id":"tu-same","tool_input":`+string(input)+`}`), &out, nopLogger())
		return out.String()
	}

	clean := write()
	writeProbationRules(t, cwd, "probation", true)
	held := write()
	if held != clean || !strings.Contains(clean, "ALLOW") {
		t.Fatalf("a probation violation changed the hook output:\n got %q\nwant %q", held, clean)
	}
	data := readTrace(t, dir)
	if !strings.Contains(data, `"would_stop":true`) || !strings.Contains(data, `"probation":true`) {
		t.Fatalf("the trace does not record what the rule would have stopped: %s", data)
	}
	// The row names the rule as `openbox rules show --local` counts it: its
	// rule_uid, revision and compiled check, read from the same rule file.
	p, err := localcore.FileSource{RepoRoot: cwd, AgentID: "a"}.Pack("local/dev/r")
	if err != nil || len(p.Rules) != 1 {
		t.Fatalf("pack = %+v %v", p, err)
	}
	r := p.Rules[0]
	for _, want := range []string{`"rule_uid":"` + r.RuleUID + `"`, `"revision_uid":"` + r.RuleRevisionUID + `"`,
		`"check_revision_uid":"` + hookflow.RuleCheckRevision(r) + `"`} {
		if hookflow.RuleCheckRevision(r) == "" || !strings.Contains(data, want) {
			t.Fatalf("the probation row does not carry %s: %s", want, data)
		}
	}
	writeProbationRules(t, cwd, "", false)
	if armed := write(); !conformance.ToolDenialRequiresRevision(armed, "do-not-change-files-under-example-backend") {
		t.Fatalf("the armed rule did not deny the write: %s", armed)
	}
}

func readTrace(t *testing.T, dir string) string {
	t.Helper()
	recs, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, r := range recs {
		line, _ := json.Marshal(r)
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.String()
}
