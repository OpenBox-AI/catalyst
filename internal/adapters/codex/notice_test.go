package codex

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
)

// Codex shows a hook's top-level systemMessage to the developer (a Warning
// entry: inline in the terminal, "Message" in the ChatGPT app's hook stats)
// on PreToolUse and PermissionRequest, and rejects only continue:false,
// stopReason and suppressOutput there (hooks/src/engine/output_parser.rs,
// rust-v0.145.0, the floor, through rust-v0.167.0-alpha.4.1). Both tool
// contracts opt in.

func TestNoticeBudgetsMeetTheFloor(t *testing.T) {
	for name, c := range map[string]hookflow.NoticeSupport{"PreToolUse": contract, "PermissionRequest": permissionContract} {
		if b := c.NoticeBudget(); b < hookflow.MinNoticeBudget {
			t.Errorf("%s NoticeBudget %d < MinNoticeBudget %d", name, b, hookflow.MinNoticeBudget)
		}
	}
	if _, ok := any(promptContract).(hookflow.NoticeSupport); ok {
		t.Error("the prompt contract opted into notices; prompts are out of scope")
	}
}

// TestNoticedOutputMatchesUpstreamSchema: every answer a noticed tool
// contract renders still validates against Codex's own output schema,
// carries none of the fields Codex rejects there, and every refusal carries
// the notice.
func TestNoticedOutputMatchesUpstreamSchema(t *testing.T) {
	notices := map[string]hookflow.Notice{
		"warn":  {Kind: hookflow.NoticeWarn, Tool: "Bash", Cause: "may drift from your goal", Ref: "D-1"},
		"block": {Kind: hookflow.NoticeBlock, Tool: "Bash", Cause: "context exfiltration", Ref: "secret_in_tool_call/url_password"},
		"tool":  {Tool: "Bash"},
	}
	validated := 0
	for _, hook := range []HookName{HookPreToolUse, HookPermissionRequest} {
		schema := compileUpstreamSchema(t, schemaFileFor(hook))
		for _, row := range contractRows() {
			if row.hook != hook {
				continue
			}
			for nName, n := range notices {
				name := row.name + "/" + nName
				line, applied := hookflow.WithNotice(renderContractFor(hook), n).Render(row.decision, row.reason, row.updatedInput)
				plain, plainApplied := renderContractFor(hook).Render(row.decision, row.reason, row.updatedInput)
				if applied != plainApplied || !sameAnswerBesidesNotice(t, plain, line) {
					t.Errorf("%s: the notice changed the answer: %q/%q vs %q/%q", name, line, applied, plain, plainApplied)
				}
				if len(bytes.TrimSpace(line)) == 0 {
					continue
				}
				inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(line))
				if err != nil {
					t.Errorf("%s: not JSON: %v", name, err)
					continue
				}
				if err := schema.Validate(inst); err != nil {
					t.Errorf("%s: %s does not match the upstream schema: %v", name, line, err)
				}
				var out map[string]any
				_ = json.Unmarshal(line, &out)
				for _, k := range []string{"continue", "stopReason", "suppressOutput"} {
					if _, ok := out[k]; ok {
						t.Errorf("%s: carries %s, which Codex rejects here: %s", name, k, line)
					}
				}
				if hook == HookPermissionRequest {
					for k := range out {
						if !slices.Contains([]string{"hookSpecificOutput", "systemMessage"}, k) {
							t.Errorf("%s: unexpected key %s: %s", name, k, line)
						}
					}
				}
				if applied == codexDecisionDeny {
					if msg, _ := out["systemMessage"].(string); !strings.HasPrefix(msg, "OpenBox blocked Bash") {
						t.Errorf("%s: refusal without its notice: %s", name, line)
					}
				}
				validated++
			}
		}
	}
	if validated == 0 {
		t.Fatal("no noticed line was validated")
	}
}

func TestATRDenialUsesCodexNoticeAndPermissionContract(t *testing.T) {
	standaloneHookEnv(t)
	settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
	armEgressTripwire(t)
	const sid = "0195c7e4-2222-7000-8000-0000000000a1"
	token := atrFixtureCredential()
	out, _ := runHook(t, "PreToolUse", safetyBash(sid, t.TempDir(), "echo "+token, "call_n1"))
	decision, reason, _ := parsePreToolUse(t, []byte(out))
	var line struct {
		SystemMessage string `json:"systemMessage"`
	}
	if err := json.Unmarshal([]byte(out), &line); err != nil {
		t.Fatal(err)
	}
	if decision != "deny" || !strings.Contains(reason, "ATR-") || !strings.HasPrefix(line.SystemMessage, "OpenBox blocked Bash") ||
		strings.Contains(out, token) || strings.Contains(out, "allow S-") {
		t.Fatalf("unexpected content-free ATR denial: %s", out)
	}
}

func TestGoalDenialShowsTheDeveloperNotice(t *testing.T) {
	alignEnv(t)
	const sid = "notice-warn"
	fe := driftRepoAt(t, t.TempDir(), sid)
	// The goal denies a conflict only under the block policy.
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{
		LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock},
	}); err != nil {
		t.Fatal(err)
	}
	calls := lmstest.GoalScorer(t, func(string) string { return "violating" })
	out, _ := runHook(t, "PreToolUse", codexPreTool(sid, fe, "apply_patch", "call-notice-warn", patchAuth()))
	var reply struct {
		SystemMessage string `json:"systemMessage"`
		Hook          struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatalf("answer %q: %v", out, err)
	}
	if reply.Hook.Decision != codexDecisionDeny || !strings.Contains(reply.Hook.Reason, "Goal alignment") ||
		!strings.HasPrefix(reply.SystemMessage, "OpenBox blocked apply_patch") || calls.Load() != 1 {
		t.Fatalf("answer %s", out)
	}
}

// sameAnswerBesidesNotice: a noticed answer is empty exactly when the plain
// one is, and otherwise equals it, decoded, once its systemMessage is gone.
func sameAnswerBesidesNotice(t *testing.T, plain, noticed []byte) bool {
	t.Helper()
	if len(plain) == 0 || len(noticed) == 0 {
		return len(plain) == len(noticed)
	}
	var a, b map[string]any
	if json.Unmarshal(plain, &a) != nil || json.Unmarshal(noticed, &b) != nil {
		return false
	}
	delete(b, "systemMessage")
	return reflect.DeepEqual(a, b)
}

// A halt Codex folds into this call's deny is told as a block: the session
// was not stopped.
func TestHaltNoticeIsABlockOnCodexToolContracts(t *testing.T) {
	halt := hookflow.Notice{Kind: hookflow.NoticeHalt, Tool: "Bash", Cause: "governance policy", Ref: "p-9"}
	for name, c := range map[string]hookflow.OutputContract{"PreToolUse": contract, "PermissionRequest": permissionContract} {
		line, applied := hookflow.WithNotice(c, halt).Render(hookflow.DecisionHalt, "org kill switch", nil)
		var out map[string]any
		if err := json.Unmarshal(line, &out); err != nil || applied != codexDecisionDeny {
			t.Fatalf("%s: %s applied %q: %v", name, line, applied, err)
		}
		if msg, _ := out["systemMessage"].(string); msg != "OpenBox blocked Bash: governance policy (p-9)" {
			t.Errorf("%s: systemMessage = %q", name, msg)
		}
	}
}

// A permission request OpenBox lets through writes nothing, so the human's
// own approval prompt still appears.
func TestPermissionProceedStillWritesNothing(t *testing.T) {
	for _, n := range []hookflow.Notice{{Tool: "Bash"}, {Kind: hookflow.NoticeWarn, Tool: "Bash", Cause: "x"}, {Kind: hookflow.NoticeBlock, Tool: "Bash"}} {
		var out bytes.Buffer
		res := hookflow.ApplyDecision(&out, decision.Decision{Evaluation: client.Evaluation{Verdict: client.VerdictAllow}}, false, nil, hookflow.WithNotice(permissionContract, n))
		if out.Len() != 0 || res.Emitted {
			t.Fatalf("%+v: a proceed wrote %q", n, out.String())
		}
	}
}

// A halted session's replayed refusal names the tool, as a live one does.
func TestHaltReplayNamesTheTool(t *testing.T) {
	for _, hook := range []HookName{HookPreToolUse, HookPermissionRequest} {
		c, _, _ := haltReplayTriple(hook, &HookEvent{ToolName: "Bash"})
		line, _ := c.Render(codexDecisionDeny, "session halted", nil)
		var out map[string]any
		if err := json.Unmarshal(line, &out); err != nil {
			t.Fatalf("%s: %s: %v", hook, line, err)
		}
		if msg, _ := out["systemMessage"].(string); !strings.HasPrefix(msg, "OpenBox blocked Bash") {
			t.Errorf("%s: systemMessage = %q", hook, msg)
		}
	}
}
