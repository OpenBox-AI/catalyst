package claudecode

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
)

func TestAskRendersTheNativePrompt(t *testing.T) {
	var out bytes.Buffer
	res := hookflow.ApplyAsk(&out, askFor(&HookEvent{PermissionMode: "default"}, "Q-2", "This may add an endpoint without input validation."), contract)
	if res.Decision != hookflow.DecisionAsk {
		t.Fatalf("applied = %q", res.Decision)
	}
	var got preToolUseOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	h := got.HookSpecificOutput
	if h.PermissionDecision != ccDecisionAsk || h.HookEventName != string(HookPreToolUse) ||
		!strings.Contains(h.PermissionDecisionReason, "input validation") || !strings.Contains(h.PermissionDecisionReason, "Q-2") {
		t.Fatalf("native ask = %+v", h)
	}
}

func TestAskFallsBackUnderBypassPermissions(t *testing.T) {
	var out bytes.Buffer
	res := hookflow.ApplyAsk(&out, askFor(&HookEvent{PermissionMode: "bypassPermissions"}, "Q-2", "why"), contract)
	decision, reason := parsePermissionDecision(t, out.Bytes())
	if res.Decision != ccDecisionDeny || decision != ccDecisionDeny || !strings.Contains(reason, "continue Q-2") {
		t.Fatalf("fallback = %q %q", decision, reason)
	}
}

// Nothing but the Ask verb reaches the native prompt.
func TestAskIsTheOnlyPathToTheNativePrompt(t *testing.T) {
	line, applied := contract.Render(ccDecisionAsk, "r", nil)
	if applied != ccDecisionDeny || strings.Contains(string(line), `"ask"`) {
		t.Fatalf("Render emitted ask: %s (%q)", line, applied)
	}
	if contract.ApprovalDecision() == ccDecisionAsk {
		t.Fatal("an unheld approval must not render the native prompt")
	}
}
