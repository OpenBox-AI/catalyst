package muse

import (
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
)

func TestCleanOutput(t *testing.T) {
	t.Run("personal", func(t *testing.T) {
		standaloneMuseTimelineEnv(t)
		hookflowtest.CleanOutput(t, provider, "bash", true, RunHook)
	})
	t.Run("organization", func(t *testing.T) { goalEnv(t); hookflowtest.CleanOutput(t, provider, "bash", false, RunHook) })
}
