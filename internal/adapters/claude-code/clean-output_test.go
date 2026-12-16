package claudecode

import (
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
)

func TestCleanOutput(t *testing.T) {
	t.Run("personal", func(t *testing.T) { standaloneHookEnv(t); hookflowtest.CleanOutput(t, provider, "Bash", true, RunHook) })
	t.Run("organization", func(t *testing.T) { alignEnv(t); hookflowtest.CleanOutput(t, provider, "Bash", false, RunHook) })
}
