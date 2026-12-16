package providers_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	claudecode "github.com/openbox-ai/openbox-shift-left/internal/adapters/claude-code"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/codex"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/muse"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
)

// Every settings path the command layer names is a location of the
// declared set, and it is the file each adapter's installer writes: the
// guard, the gate and the install address one file.
func TestSettingsPathsComeFromTheGuardedSet(t *testing.T) {
	for _, codexHome := range []string{"", filepath.Join(t.TempDir(), "cx")} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("CODEX_HOME", codexHome)
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		var declared []string
		for _, l := range devconfig.GuardedSettings(home, os.Getenv) {
			declared = append(declared, l.Path)
		}
		project := filepath.Join(home, "repo")
		for _, c := range []struct{ name, got, adapter string }{
			{"claude user", providers.ClaudeUserSettingsPath(), claudecode.UserSettingsPath()},
			{"claude project", providers.ClaudeProjectSettingsPath(project), claudecode.ProjectSettingsPath(project)},
			{"codex hooks", providers.CodexHooksPath(), codex.DefaultHooksPath()},
			{"codex config", providers.CodexConfigTOMLPath(), codex.ConfigTOMLPath()},
			{"muse settings", providers.MuseSettingsPath(), muse.SettingsPath()},
		} {
			if c.got != c.adapter {
				t.Errorf("%s (CODEX_HOME %q): %q, the adapter writes %q", c.name, codexHome, c.got, c.adapter)
			}
			rel, err := filepath.Rel(project, c.got)
			if !slices.Contains(declared, c.got) && (err != nil || !slices.Contains(declared, rel)) {
				t.Errorf("%s: %q is not a declared location", c.name, c.got)
			}
		}
		want := []string{filepath.Join(project, ".claude", "settings.json"), filepath.Join(project, ".claude", "settings.local.json")}
		if got := providers.ClaudeProjectHookFiles(project); !slices.Equal(got, want) {
			t.Errorf("project hook files %q, want %q", got, want)
		}
	}
}
