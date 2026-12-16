package muse

import (
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
)

// Muse has not opted into the developer notice: whether its PreToolUse and
// PermissionRequest accept a top-level systemMessage is unprobed, and an
// answer Muse rejects lets the call run.
func TestMuseHasNotOptedIntoNotices(t *testing.T) {
	for name, c := range map[string]any{"PreToolUse": contract, "UserPromptSubmit": promptContract,
		"model call": llmContract, "PermissionRequest": permissionContract} {
		if _, ok := c.(hookflow.NoticeSupport); ok {
			t.Errorf("Muse %s opted into notices before a probe showed it accepts them", name)
		}
	}
}
