package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// A command the developer types acts for no one tool. What it shows must be
// what the installed tools' hooks will do: in Personal mode they warn.
func TestSafetyShowSaysWhatPersonalHooksDo(t *testing.T) {
	home := safetySettingsHome(t)
	t.Cleanup(devconfig.UnbindForTest())
	t.Setenv(devconfig.EnvMode, "")
	install := func(tool, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(home, tool), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, tool, "dev.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(store.Dir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir(home), settings.FileName), []byte(`{"version":1,"preset":"lockdown"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	enforced := func() (n int, v safetySettingsView) {
		t.Helper()
		code, out, errOut := safetySettingsRun(t, home, "show", "--json")
		if code != exitOK {
			t.Fatalf("exit %d: %s", code, errOut)
		}
		if err := json.Unmarshal([]byte(out), &v); err != nil {
			t.Fatal(err)
		}
		for _, c := range v.Checks {
			if c.Mode == settings.Enforce && c.Check != builtin.CheckClearHarm {
				n++
			}
		}
		return n, v
	}

	install("claude-code", `{"mode":"standalone"}`)
	if n, v := enforced(); n != 0 || !slices.Equal(v.WarnOnlyTools, []string{"claude-code"}) {
		t.Errorf("Personal: %d checks shown as enforce, warn-only tools %v", n, v.WarnOnlyTools)
	}
	if _, out, _ := safetySettingsRun(t, home, "show"); !strings.Contains(out, "Personal mode warns and does not block") {
		t.Errorf("show does not say that Personal mode warns:\n%s", out)
	}

	install("codex", `{"agent_id":"a"}`)
	if n, v := enforced(); n == 0 || !slices.Equal(v.WarnOnlyTools, []string{"claude-code"}) {
		t.Errorf("mixed: %d checks shown as enforce, warn-only tools %v", n, v.WarnOnlyTools)
	}
	if _, out, _ := safetySettingsRun(t, home, "show"); !strings.Contains(out, "these modes apply to codex. claude-code runs in Personal mode") {
		t.Errorf("show does not say which tool only warns:\n%s", out)
	}

	// An administrator's lock blocks in Personal mode too.
	if err := os.Remove(filepath.Join(home, "codex", "dev.json")); err != nil {
		t.Fatal(err)
	}
	safetySettingsManaged(t, map[string]any{"checks": map[string]string{"personal_data": "enforce"}, "locked": []string{"personal_data"}})
	if n, _ := enforced(); n != 1 {
		t.Errorf("a managed lock: %d checks shown as enforce, want 1", n)
	}
}
