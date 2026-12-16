package claudecode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// Retain the production initializer before TestMain installs the isolated layout.
var defaultManagedSettingsPaths = managedSettingsPaths

// TestManagedSettingsPathsComeFromDevconfig: the fact reads the managed file
// on every system from the one table that names it.
func TestManagedSettingsPathsComeFromDevconfig(t *testing.T) {
	t.Cleanup(devconfig.SetManagedRootForTest(""))
	for i, goos := range []string{"linux", "darwin", "windows"} {
		if want := devconfig.ManagedHooksFileFor("claude-code", goos).Path; defaultManagedSettingsPaths[i] != want {
			t.Errorf("%s: managedSettingsPaths = %q, want %q", goos, defaultManagedSettingsPaths[i], want)
		}
	}
}

// TestManagedSettingsFact: the host counts as protected only when the managed
// file disables bypass-permissions mode and registers OpenBox's hook with a
// blocking failure mode; allowManagedHooksOnly is not needed.
func TestManagedSettingsFact(t *testing.T) {
	merged := mustMergeManaged(t, []byte(`{"permissions": {"disableBypassPermissionsMode": "disable"}}`), goldenEngine)
	for name, tc := range map[string]struct {
		doc  string
		want bool
	}{
		"OpenBox's merge over IT's bypass lock": {string(merged), true},
		"no bypass lock":                        {string(mustMergeManaged(t, nil, goldenEngine)), false},
		"bypass lock without OpenBox's hooks":   {`{"permissions": {"disableBypassPermissionsMode": "disable"}}`, false},
		"hooks without a blocking failure mode": {strings.ReplaceAll(string(merged), `"onFailure":"block"`, `"onFailure":"allow"`), false},
		"not JSON":                              {`{"permissions": `, false},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "managed-settings.json")
			if err := os.WriteFile(path, []byte(tc.doc), 0o644); err != nil {
				t.Fatal(err)
			}
			prev := managedSettingsPaths
			managedSettingsPaths = []string{filepath.Join(t.TempDir(), "absent.json"), path}
			t.Cleanup(func() { managedSettingsPaths = prev })
			if got := managedSettingsFact(); got == nil || *got != tc.want {
				t.Errorf("managedSettingsFact() = %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("no managed file", func(t *testing.T) {
		prev := managedSettingsPaths
		managedSettingsPaths = []string{filepath.Join(t.TempDir(), "absent.json")}
		t.Cleanup(func() { managedSettingsPaths = prev })
		if got := managedSettingsFact(); got == nil || *got {
			t.Errorf("managedSettingsFact() = %v, want false", got)
		}
	})
}
