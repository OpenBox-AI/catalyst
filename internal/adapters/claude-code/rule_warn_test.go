package claudecode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// ruleActionCheckout is a checkout with no git remote holding one repo rule,
// on_violation action, that any change under secrets/ breaks.
func ruleActionCheckout(t *testing.T, action string) string {
	t.Helper()
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	cwd := filepath.Join(t.TempDir(), "project")
	if err := os.MkdirAll(filepath.Join(cwd, ".openbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	if canon, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = canon
	}
	timeout := "allow"
	if action == "block" {
		timeout = "block"
	}
	rules := "version: 1\nrules:\n" +
		"  - label: no-secrets\n" +
		"    instruction: Never write files under secrets\n" +
		"    check:\n      kind: path_scope\n      deny: [\"secrets/**\"]\n" +
		"    on_violation: " + action + "\n" +
		"    on_timeout: " + timeout + "\n" +
		"    owner: me\n"
	if err := os.WriteFile(filepath.Join(cwd, ".openbox", "constraints.yaml"), []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	return cwd
}

// preToolUseWrite runs the real hook for one session start and one Write
// under secrets/, and returns the PreToolUse stdout.
func preToolUseWrite(t *testing.T, cwd, sid string) string {
	t.Helper()
	cwdJSON, _ := json.Marshal(cwd)
	input, _ := json.Marshal(map[string]string{"file_path": filepath.Join(cwd, "secrets", "key.txt"), "content": "k"})
	RunHook("SessionStart", strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"`+sid+`","cwd":`+string(cwdJSON)+`,"source":"startup"}`), &bytes.Buffer{}, nopLogger())
	var out bytes.Buffer
	RunHook("PreToolUse", strings.NewReader(`{"hook_event_name":"PreToolUse","session_id":"`+sid+`","cwd":`+string(cwdJSON)+
		`,"tool_name":"Write","tool_use_id":"toolu_warn_1","tool_input":`+string(input)+`}`), &out, nopLogger())
	return out.String()
}

// enforcementRecords reads every record the hook wrote to the enforcement sink.
func hookDecision(t *testing.T, stdout string) (decision, context string) {
	t.Helper()
	var reply struct {
		HookSpecificOutput struct {
			PermissionDecision string `json:"permissionDecision"`
			AdditionalContext  string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if strings.TrimSpace(stdout) != "" {
		if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &reply); err != nil {
			t.Fatalf("PreToolUse stdout is not one JSON answer: %q (%v)", stdout, err)
		}
	}
	return reply.HookSpecificOutput.PermissionDecision, reply.HookSpecificOutput.AdditionalContext
}

func requireClaudeContext(t *testing.T, out, event string, fragments ...string) string {
	t.Helper()
	var line struct {
		Context map[string]json.RawMessage `json:"hookSpecificOutput"`
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &top); err != nil || len(top) != 1 || top["hookSpecificOutput"] == nil {
		t.Fatalf("%s did not return only hook context: %q (%v)", event, out, err)
	}
	if err := json.Unmarshal([]byte(out), &line); err != nil || len(line.Context) != 2 {
		t.Fatalf("%s context has unexpected fields: %q", event, out)
	}
	var gotEvent, note string
	if json.Unmarshal(line.Context["hookEventName"], &gotEvent) != nil || gotEvent != event ||
		json.Unmarshal(line.Context["additionalContext"], &note) != nil || note == "" {
		t.Fatalf("%s returned an unusable model context response: %s", event, out)
	}
	for _, fragment := range fragments {
		if !strings.Contains(note, fragment) {
			t.Errorf("%s context lacks %q: %s", event, fragment, note)
		}
	}
	return note
}

func requireClaudeWarning(t *testing.T, out, event string, fragments ...string) string {
	t.Helper()
	return requireClaudeContext(t, out, event, append([]string{"OpenBox warning", "Why:", "Next:"}, fragments...)...)
}

// Rule evaluation stays correlated with the exact native refusal, including
// directory rules written by versions that offered warning-only actions.
func TestLegacyRuleActionProducesAnAuditableCatalystVerdict(t *testing.T) {
	for _, action := range []string{"warn", "block", "acknowledge"} {
		t.Run(action, func(t *testing.T) {
			standaloneHookEnv(t)
			dir := t.TempDir()
			t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
			cwd := ruleActionCheckout(t, action)
			sid := "rule-" + action
			out := preToolUseWrite(t, cwd, sid)
			if action == "warn" {
				requireExactWarnProceeds(t, out, dir, sid)
				return
			}
			// An asking rule holds the action for the developer by default;
			// an explicit block asks for a revised action.
			denied := conformance.ToolDenialRequiresRevision(out, "no-secrets")
			if action == "acknowledge" {
				if !strings.Contains(out, hookflowtest.OnlyCorrected) {
					t.Fatalf("the first hold is not a correction: %s", out)
				}
				out = preToolUseWrite(t, cwd, sid)
				denied = conformance.ToolDenialAsksDeveloper(out, "no-secrets")
			}
			if !denied {
				t.Fatalf("matched rule did not reach the current agent: %s", out)
			}
			rows, _, err := trace.Read(dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			evaluated, applied := "", ""
			for _, r := range rows {
				if r.Stage == trace.StagePerCall && r.Outcome == "catalyst" && r.SessionID == sid && r.Detail["verdict"] == "DENY" {
					raw, err := json.Marshal(r.Detail["checks"])
					if err != nil {
						t.Fatal(err)
					}
					var checks []hookflow.CatalystActionCheck
					if err := json.Unmarshal(raw, &checks); err != nil {
						t.Fatal(err)
					}
					for _, c := range checks {
						if c.Group == "repo" && c.Method == "cel" && c.Verdict == "DENY" && c.RuleUID != "" {
							evaluated = r.HookInvocationID
						}
					}
				}
				if r.Activity != nil && r.Activity.Execution == "prevented" && r.Activity.Governance != nil && r.Activity.Governance.WriteState == "complete" {
					applied = r.HookInvocationID
				}
			}
			if evaluated == "" || applied != evaluated {
				t.Fatalf("local check %q and delivered refusal %q did not identify the same action", evaluated, applied)
			}
		})
	}
}

// A v2 exact rule with no historical on_violation field is still checked.
func TestRuleWithoutOnViolationChecksTheAttempt(t *testing.T) {
	standaloneHookEnv(t)
	cwd := ruleActionCheckout(t, "block")
	text := "version: 2\nrules:\n  - id: no-secrets\n    text: Never write files under secrets\n"
	file := filepath.Join(cwd, ".openbox", "constraints.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	rules, err := rulefile.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	if err := lock.Put(rules[0], rulelock.Entry{Method: rulelock.MethodExact,
		Check: map[string]any{"engine": "cel", "input_version": 1, "expr": `changed("secrets/**")`}}, "m", "p"); err != nil {
		t.Fatal(err)
	}
	// Written directly: rulelock.Write takes a writer's lock in the user's
	// cache directory, outside this test's pinned paths.
	raw, err := rulelock.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rulelock.PathFor(file), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout := preToolUseWrite(t, cwd, "rule-default")
	if !conformance.ToolDenialRequiresRevision(stdout, "no-secrets") {
		t.Fatalf("default rule did not return the reason: %s", stdout)
	}
}

// A judged rule hand-set to block never refuses every write: through the
// real hook, a write outside its scope goes on.
func TestJudgedBlockRuleDoesNotRefuseOtherWrites(t *testing.T) {
	standaloneHookEnv(t)
	cwd := ruleActionCheckout(t, "block")
	text := "version: 2\nrules:\n  - id: api-validation\n    text: New API endpoints need input validation\n" +
		"    scope: { paths: [\"src/api/**\"] }\n    on_violation: block\n"
	file := filepath.Join(cwd, ".openbox", "constraints.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	rules, err := rulefile.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	if err := lock.Put(rules[0], rulelock.Entry{Method: rulelock.MethodJudged, Check: map[string]any{"engine": "judge",
		"family": "text-criterion", "criterion": "New API endpoints need input validation"}}, "m", "p"); err != nil {
		t.Fatal(err)
	}
	raw, err := rulelock.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rulelock.PathFor(file), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout := preToolUseWrite(t, cwd, "judged-block") // a Write to secrets/key.txt, outside src/api/
	if decision, _ := hookDecision(t, stdout); decision == "deny" || decision == "ask" {
		t.Fatalf("PreToolUse = %q; a judged rule must not refuse a write outside its scope", stdout)
	}
}

// requireExactWarnProceeds checks that a matched exact warn rule lets the
// call go on, tells the current agent which rule matched, and is recorded as
// an advisory check rather than a hold.
func requireExactWarnProceeds(t *testing.T, out, dir, sid string) {
	t.Helper()
	decision, note := hookDecision(t, out)
	if decision == "deny" || !strings.Contains(note, "Rule no-secrets (warn)") || !strings.Contains(note, "The action proceeds with this warning") {
		t.Fatalf("a matched warn rule must let the call go on with a warning: %s", out)
	}
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Stage != trace.StagePerCall || r.Outcome != "catalyst" || r.SessionID != sid {
			continue
		}
		if r.Detail["verdict"] != "ALLOW" {
			t.Fatalf("a warn rule held the action: %v", r.Detail)
		}
		raw, err := json.Marshal(r.Detail["checks"])
		if err != nil {
			t.Fatal(err)
		}
		var checks []hookflow.CatalystActionCheck
		if err := json.Unmarshal(raw, &checks); err != nil {
			t.Fatal(err)
		}
		for _, c := range checks {
			if c.Group == "repo" && c.Method == "cel" && c.Advisory && c.Verdict == "ALLOW" {
				return
			}
		}
	}
	t.Fatal("no advisory exact check was recorded for the warn rule")
}
