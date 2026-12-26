package hookflow

import (
	"encoding/json"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/rules"
)

func TestApplicationStateHasOneOwner(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	config := filepath.Join(home, ".openbox")
	path := filepath.Join(config, "claude-code", "dev.json")
	input, err := json.Marshal(map[string]string{"file_path": path, "content": "{}"})
	if err != nil {
		t.Fatal(err)
	}
	denied, reason := constraints.SelfTamperViolation("Write", input, home, config, false)
	if !denied || reason.Rule == "" {
		t.Fatal("no self-protection violation")
	}
	flavor := effects.FlavorPOSIX
	if runtime.GOOS == "windows" {
		flavor = effects.FlavorWindows
	}
	call := effects.Normalize("claude-code", "Write", input)
	extracted := effects.Extract(call, effects.Options{Home: home, CWD: home, Flavor: flavor})
	checked := false
	for _, e := range rules.Project(extracted, rules.Env{Flavor: flavor, Home: home}) {
		if target := e.GetTarget(); target != nil {
			checked = true
			for _, m := range target.GetProtected() {
				if m.GetSet() == rules.SetSelfProtection || m.GetSet() == rules.SetAgentHookConfig {
					t.Fatalf("application state is protected twice: %s + %s", reason.Rule, m.GetSet())
				}
			}
		}
	}
	if !checked {
		t.Fatal("write produced no target")
	}
}
