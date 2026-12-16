package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// heldContract is a deny-only contract whose provider cannot be shown
// anything on a call that goes on, with a short reason cap.
type heldContract struct{ denyContract }

func (heldContract) ReasonBudget() int { return 3000 }

func heldWrite(t *testing.T, c OutputContract, scope constraints.Scope, root, rel, body, toolUseID string) (LocalGateResult, string) {
	t.Helper()
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, filepath.FromSlash(rel)), "content": body})
	var out bytes.Buffer
	r := LocalGate(context.Background(), &out, log.New(io.Discard, "", 0), c, scope, root, "Write", in, toolUseID)
	return r, out.String()
}

func denyReason(t *testing.T, out string) string {
	t.Helper()
	var m map[string]string
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &m); err != nil || m["decision"] != DecisionDeny {
		t.Fatalf("not one deny line: %q", out)
	}
	return m["reason"]
}

// A context-free provider holds once to deliver a model reminder.
func TestContextFreeContractHoldsOnTheFirstModelJudgement(t *testing.T) {
	root, scope := goalJudgeSession(t, "held-gate")
	a := goalJudgeAgent{contract: WithAlsoBreaks(heldContract{}, nil)}
	if stopped, output, note := goalJudgeCall(t, a, scope, root, "src/api/a.ts", "x", "first"); stopped || output != "" || note != "" {
		t.Fatalf("the action was stopped before the goal was judged: %q %q", output, note)
	}
	stopped, out, _ := goalJudgeCall(t, a, scope, root, "src/api/b.ts", "x", "hold")
	if !stopped {
		t.Fatal("the model reminder was not delivered")
	}
	reason := denyReason(t, out)
	for _, want := range []string{"Fix the login page", "src/api/a.ts", goalHeldEnding} {
		if !strings.Contains(reason, want) {
			t.Fatalf("held reason lacks %q:\n%s", want, reason)
		}
	}
	if !strings.HasSuffix(reason, goalHeldEnding) || len(reason) > 3000 {
		t.Fatalf("held reason exceeds its contract: %q", reason)
	}
	s, _ := constraints.Load(scope)
	if s.Drift.PendingQuestion != nil || s.Interruptions.Total != 0 {
		t.Fatal("the first model reminder asked the developer")
	}
	if stopped, out, _ := goalJudgeCall(t, a, scope, root, "src/api/b.ts", "x", "retry"); stopped || out != "" {
		t.Fatalf("identical retry stopped: %q", out)
	}
}

// Structural observations cannot start a hold even for changed input.
func TestContextFreeStructuralEvidenceCannotHoldDifferentInputs(t *testing.T) {
	root, scope := driftSession(t, "held-changed", devconfig.LocalActionBlock)
	for i, body := range []string{"x", "y"} {
		r, out := heldWrite(t, heldContract{}, scope, root, "src/api/a.ts", body, "hc-"+body)
		if r.Handled || r.Notification != "" || out != "" {
			t.Fatalf("attempt %d used structural observations to hold: %+v %q", i, r, out)
		}
	}
}

// Notify mode never blocks, on any provider: a context-free provider simply
// cannot be shown the notification; the change is still flagged for the
// end-of-run review.
func TestContextFreeContractNeverHoldsInNotifyMode(t *testing.T) {
	root, scope := driftSession(t, "held-notify", devconfig.LocalActionNotify)
	scriptJudge(t, map[string]string{constraints.GoalItemID: constraints.TextBreaks})
	a := goalJudgeAgent{contract: heldContract{}}
	for _, path := range []string{"src/api/a.ts", "src/api/b.ts"} {
		if stopped, out, _ := goalJudgeCall(t, a, scope, root, path, "x", path); stopped || out != "" {
			t.Fatalf("notify mode held the call: %q", out)
		}
	}
	s, _ := constraints.Load(scope)
	if len(s.Run.Flagged) != 1 || s.Run.Flagged[0].Kind != constraints.SignalGoalJudge {
		t.Fatalf("notify mode did not retain the model finding: %+v", s.Run.Flagged)
	}
}

// A context-free contract never carries additionalContext, wrapped or not;
// any other contract is unchanged.
func TestWithContextLeavesAContextFreeContractAlone(t *testing.T) {
	for name, c := range map[string]OutputContract{
		"bare":    heldContract{},
		"wrapped": WithAlsoBreaks(heldContract{}, Breaks([]string{"R-1 \"x\""})),
	} {
		line, _ := WithContext(c, "PreToolUse", "a note").Render(DecisionDeny, "no", nil)
		if strings.Contains(string(line), "additionalContext") {
			t.Fatalf("%s: context reached a context-free contract: %s", name, line)
		}
	}
	line, _ := WithContext(denyContract{}, "PreToolUse", "a note").Render(DecisionDeny, "no", nil)
	if !strings.Contains(string(line), `"additionalContext":"a note"`) {
		t.Fatalf("a contract that carries context lost it: %s", line)
	}
}

// failWriter refuses every write: the hook's answer never reaches the agent.
type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("stdout closed") }

// An unwritten explicit budget refusal never grants a pass or records a reminder.
func TestUnwrittenBudgetRefusalRetainsNoReminderOrPass(t *testing.T) {
	root, scope := fileBudgetSession(t, "held-unwritten", devconfig.LocalActionBlock)
	logger := log.New(io.Discard, "", 0)
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, "src/api/a.ts"), "content": "x"})
	r := LocalGate(t.Context(), failWriter{}, logger, heldContract{}, scope, root, "Write", in, "hu-1")
	r.Settle(logger, false)
	s, _ := constraints.Load(scope)
	if len(s.Drift.Reminded) != 0 || len(s.Drift.Confirmations) != 0 {
		t.Fatalf("an unwritten hold left: reminded %+v confirmations %+v", s.Drift.Reminded, s.Drift.Confirmations)
	}
	r, out := heldWrite(t, heldContract{}, scope, root, "src/api/a.ts", "x", "hu-2")
	if !r.Handled || !strings.Contains(denyReason(t, out), "the drift threshold") {
		t.Fatalf("the retry did not enforce the explicit budget: %q", out)
	}
}
