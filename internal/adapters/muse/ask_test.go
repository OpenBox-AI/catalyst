package muse

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
)

// Muse's PermissionRequest is not a gate, so an ask is a deny whose reason
// is the question and how to answer it.
func TestAskIsADenyWithTheQuestion(t *testing.T) {
	var out bytes.Buffer
	res := hookflow.ApplyAsk(&out, hookflow.Ask{ID: "Q-5", Reason: "OpenBox could not check this rule"}, contract)
	if res.Decision != hookflow.DecisionDeny {
		t.Fatalf("applied = %q", res.Decision)
	}
	var got toolAnswer
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	reason := got.HookSpecificOutput.PermissionDecisionReason
	if got.HookSpecificOutput.PermissionDecision != hookflow.DecisionDeny ||
		!strings.HasSuffix(reason, "Reply `continue Q-5` to go ahead or `stop Q-5`.") ||
		!strings.HasPrefix(reason, "OpenBox could not check this rule.") {
		t.Fatalf("answer = %+v", got)
	}
}
