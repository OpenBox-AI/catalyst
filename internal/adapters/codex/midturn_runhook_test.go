package codex

import (
	"encoding/json"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// There is no recording of a message typed while Codex works. This is the
// recorded prompt shape with the turn id of the running turn.
func TestInstructionTypedWhileTheAgentWorks_Codex(t *testing.T) {
	standaloneHookEnv(t)
	armEgressTripwire(t)
	root := t.TempDir()
	const sid = "0195c7e4-aaaa-7000-8000-0000000000a1"
	hookflowtest.MidTurnPrompts(t, func(prompt string) {
		b, _ := json.Marshal(map[string]string{"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": root,
			"turn_id": "running-turn", "prompt": prompt})
		runHook(t, "UserPromptSubmit", string(b))
	}, func() constraints.State {
		s, err := constraints.Load(goalScope(t, sid, root))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}, "<system-reminder>\nDo not edit docs.\n</system-reminder>")
}
