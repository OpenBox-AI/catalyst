package claudecode

import (
	"encoding/json"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// Claude Code sends a message typed while the agent works with the prompt id
// of the running turn.
func TestInstructionTypedWhileTheAgentWorks_Claude(t *testing.T) {
	standaloneHookEnv(t)
	armEgressTripwire(t)
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECT_DIR", root)
	const sid = "mid-turn"
	hookflowtest.MidTurnPrompts(t, func(prompt string) {
		b, _ := json.Marshal(map[string]string{"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": root,
			"prompt_id": "running-turn", "prompt": prompt})
		runHookOut(t, "UserPromptSubmit", string(b))
	}, func() constraints.State {
		s, err := constraints.Load(goalScope(t, sid, root))
		if err != nil {
			t.Fatal(err)
		}
		return s
	},
		"<task-notification>\nDo not edit docs.\n</task-notification>",
		"<cross-session-message from=\"other\">\nDo not edit docs.\n</cross-session-message>",
		"<agent-message from=\"worker\">\nDo not edit docs.\n</agent-message>",
		"<system-reminder>\nDo not edit docs.\n</system-reminder>")
}
