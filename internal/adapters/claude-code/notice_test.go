package claudecode

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
)

// Claude Code shows a hook's top-level systemMessage to the developer; the
// PreToolUse contract opts in. Its prompt and ConfigChange contracts do not:
// nobody verified a notice there.

func TestNoticeOptInIsPreToolUseOnly(t *testing.T) {
	if b := contract.NoticeBudget(); b < hookflow.MinNoticeBudget {
		t.Fatalf("NoticeBudget %d < MinNoticeBudget %d", b, hookflow.MinNoticeBudget)
	}
	for name, c := range map[string]any{"UserPromptSubmit": promptContract, "ConfigChange": configContract} {
		if _, ok := c.(hookflow.NoticeSupport); ok {
			t.Errorf("%s opted into notices", name)
		}
	}
}

func TestHaltKeepsTheSessionStopBesideTheNotice(t *testing.T) {
	halt := client.Evaluation{Verdict: client.VerdictHalt, Reason: "org kill switch", PolicyID: "p-9"}
	var out bytes.Buffer
	plainLine, _ := contract.Render(hookflow.DecisionHalt, hookflow.GovReason(halt, ""), nil)
	res := hookflow.ApplyDecision(&out, decision.Decision{Evaluation: halt, Source: hookflow.SourceEvaluate, SessionHalt: true},
		false, nil, hookflow.WithNotice(contract, hookflow.Notice{Tool: "Bash"}))
	if res.Decision != hookflow.DecisionHalt {
		t.Fatalf("applied %q", res.Decision)
	}
	var got, plain map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(plainLine, &plain)
	if got["continue"] != false || got["stopReason"] != plain["stopReason"] {
		t.Fatalf("session stop changed: %s", out.String())
	}
	if got["systemMessage"] != "OpenBox stopped the session at Bash: governance policy (p-9)\norg kill switch" {
		t.Fatalf("systemMessage = %q", got["systemMessage"])
	}
}

func TestNativeAskHasNoNoticeButItsFallbackDoes(t *testing.T) {
	c := hookflow.WithNotice(contract, hookflow.Notice{Tool: "Edit"})
	var native bytes.Buffer
	res := hookflow.ApplyAsk(&native, askFor(&HookEvent{PermissionMode: "default"}, "Q-2", "This may add an endpoint."), c)
	if res.Decision != hookflow.DecisionAsk || strings.Contains(native.String(), "systemMessage") {
		t.Fatalf("native ask: %s (%q)", native.String(), res.Decision)
	}
	var fallback bytes.Buffer
	res = hookflow.ApplyAsk(&fallback, askFor(&HookEvent{PermissionMode: "bypassPermissions"}, "Q-2", "This may add an endpoint."), c)
	var got map[string]any
	if err := json.Unmarshal(fallback.Bytes(), &got); err != nil || res.Decision != ccDecisionDeny {
		t.Fatalf("fallback: %s (%q): %v", fallback.String(), res.Decision, err)
	}
	if msg, _ := got["systemMessage"].(string); !strings.HasPrefix(msg, "OpenBox blocked Edit") || !strings.Contains(msg, "(Q-2)") {
		t.Fatalf("fallback systemMessage = %q", msg)
	}
}
