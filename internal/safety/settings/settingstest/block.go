package settingstest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
)

// PreviousDefaultBlocks are the checks that blocked by default before every
// check defaulted to Warn. A test of what a blocking check does locks them
// (LockAtBlock), so it keeps testing the block.
var PreviousDefaultBlocks = []string{"secret_in_prompt", "secret_in_tool_call",
	builtin.CheckThreatInPrompt, builtin.CheckThreatInToolCall, builtin.CheckThreatInToolResult,
	builtin.CheckOrgBlockList, builtin.CheckSelfProtection, builtin.CheckPersonalDataTransfer}

// LockAtBlock locks the checks at Block through the managed configuration,
// which holds in Personal mode too, keeping whatever else the test's managed
// configuration (OPENBOX_MANAGED_CONFIG) already sets. Call it after the
// test's own managed configuration is in place.
func LockAtBlock(t testing.TB, checks ...string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "managed.json")
	if err := os.WriteFile(p, []byte(WithLockedAtBlock(t, currentManaged(t), checks...)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, p)
}

// WithLockedAtBlock is the managed configuration doc with the checks locked
// at Block.
func WithLockedAtBlock(t testing.TB, doc string, checks ...string) string {
	t.Helper()
	m := map[string]any{}
	if err := json.Unmarshal([]byte(doc), &m); err != nil {
		t.Fatal(err)
	}
	modes := map[string]string{}
	for _, id := range checks {
		modes[id] = settings.Enforce
	}
	m["safety"] = map[string]any{"checks": modes, "locked": checks}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// currentManaged is the managed configuration the test set, or {} when it
// set none or the file is absent.
func currentManaged(t testing.TB) string {
	t.Helper()
	p := os.Getenv(devconfig.EnvManagedConfig)
	if p == "" {
		return "{}"
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "{}"
	}
	return string(b)
}
