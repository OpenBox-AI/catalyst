package codex

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
)

// Codex's runtime rejects permissionDecision "ask": an ask is a deny whose
// reason is the question and how to answer it.
func TestAskIsADenyWithTheQuestion(t *testing.T) {
	var out bytes.Buffer
	res := hookflow.ApplyAsk(&out, hookflow.Ask{ID: "Q-4", Reason: "This may add an endpoint without input validation."}, contract)
	if res.Decision != codexDecisionDeny {
		t.Fatalf("applied = %q", res.Decision)
	}
	if strings.Contains(out.String(), `"ask"`) {
		t.Fatalf("Codex received a raw ask: %s", out.String())
	}
	var got preToolUseOutput
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(got.HookSpecificOutput.PermissionDecisionReason, "Reply `continue Q-4` to go ahead or `stop Q-4`.") {
		t.Fatalf("reason = %q", got.HookSpecificOutput.PermissionDecisionReason)
	}
}
