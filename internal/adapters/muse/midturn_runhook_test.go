package muse

import (
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// There is no recording of a message typed while Muse works. This is the
// recorded prompt shape with the turn id of the running turn.
func TestInstructionTypedWhileTheAgentWorks_Muse(t *testing.T) {
	goalEnv(t)
	root := constraints.Canonical(t.TempDir())
	const sid = "sess-mid-turn"
	hookflowtest.MidTurnPrompts(t, func(prompt string) {
		runHook(t, "UserPromptSubmit", payload("UserPromptSubmit", sid, root, map[string]any{"turn_id": "running-turn", "prompt": prompt}))
	}, func() constraints.State {
		s, err := constraints.Load(museScope(t, sid, root))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}, "<system-reminder>\nDo not edit docs.\n</system-reminder>")
}
