package hookflow

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// When the agent's harness could not be told the goal where it lost it (a
// compaction it takes no context on, a resume with no SessionStart), the
// next prompt re-tells it, once.
func TestRetellOnNextPromptMarksTheBlockOwedOnce(t *testing.T) {
	goalEnv(t, true)
	captureSpawn(t)
	scope := subagentScope("retell-next")
	seedSubagentSession(t, scope)
	if _, err := constraints.Update(scope, func(s *constraints.State) error { s.InjectionPending = false; return nil }); err != nil {
		t.Fatal(err)
	}
	RetellOnNextPrompt(log.New(&bytes.Buffer{}, "", 0), scope)
	var out bytes.Buffer
	if !PromptGoalHooks(log.New(&bytes.Buffer{}, "", 0), "UserPromptSubmit", GoalEvent{Scope: scope, Prompt: "keep going"}, &out) ||
		!strings.Contains(out.String(), subagentGoal) {
		t.Fatalf("the next prompt did not re-tell: %q", out.String())
	}
	out.Reset()
	PromptGoalHooks(log.New(&bytes.Buffer{}, "", 0), "UserPromptSubmit", GoalEvent{Scope: scope, Prompt: "and more"}, &out)
	if strings.Contains(out.String(), subagentGoal) {
		t.Fatalf("the prompt after it re-told again: %q", out.String())
	}
}

// With local constraints off, or no session, nothing is recorded.
func TestRetellOnNextPromptIsOffWithoutASession(t *testing.T) {
	goalEnv(t, false)
	scope := subagentScope("retell-off")
	RetellOnNextPrompt(log.New(&bytes.Buffer{}, "", 0), scope)
	RetellOnNextPrompt(log.New(&bytes.Buffer{}, "", 0), constraints.Scope{})
	if st, err := constraints.Load(scope); err == nil && st.InjectionPending {
		t.Fatal("a retell was owed with local constraints off")
	}
}
