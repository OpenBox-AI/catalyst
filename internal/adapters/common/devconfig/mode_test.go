package devconfig

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// setupModeLayers writes the user dev.json and the managed file and sets or
// unsets OPENBOX_MODE, so one row of a table names every layer at once. An
// empty body means the file is absent; env "-" means the variable is unset.
func setupModeLayers(t *testing.T, user, managed, env string) *bytes.Buffer {
	t.Helper()
	isolateConfig(t)
	if user != "" {
		writeJSON(t, DefaultConfigPath(), user)
	}
	mp := filepath.Join(t.TempDir(), "managed.json")
	if managed != "" {
		writeJSON(t, mp, managed)
	}
	t.Setenv(EnvManagedConfig, mp)
	t.Setenv(EnvMode, env)
	if env == "-" {
		os.Unsetenv(EnvMode)
	}

	var warn bytes.Buffer
	prevOut := modeWarnOut
	modeWarnOut = &warn
	modeWarnOnce = sync.Once{}
	modeEnvWarnOnce = sync.Once{}
	t.Cleanup(func() {
		modeWarnOut = prevOut
		modeWarnOnce = sync.Once{}
		modeEnvWarnOnce = sync.Once{}
	})
	return &warn
}

func TestResolveMode(t *testing.T) {
	for _, tc := range []struct {
		name, user, managed, env string
		want                     string
		warns                    bool
	}{
		{"default is cloud", "", "", "-", ModeCloud, false},
		{"empty dev.json is cloud", `{}`, "", "-", ModeCloud, false},
		{"dev.json standalone", `{"mode":"standalone"}`, "", "-", ModeStandalone, false},
		{"dev.json cloud", `{"mode":"cloud"}`, "", "-", ModeCloud, false},
		{"env beats dev.json to standalone", `{"mode":"cloud"}`, "", "standalone", ModeStandalone, false},
		{"env beats dev.json to cloud", `{"mode":"standalone"}`, "", "cloud", ModeCloud, false},
		{"env is case and space tolerant", "", "", "  Standalone ", ModeStandalone, false},
		{"empty env is unset", `{"mode":"standalone"}`, "", "", ModeStandalone, false},
		{"unlocked managed is a default", "", `{"mode":"standalone"}`, "-", ModeStandalone, false},
		{"dev.json beats unlocked managed", `{"mode":"cloud"}`, `{"mode":"standalone"}`, "-", ModeCloud, false},
		{"env beats unlocked managed", "", `{"mode":"standalone"}`, "cloud", ModeCloud, false},
		{"locked managed beats env and dev.json", `{"mode":"standalone"}`, `{"mode":"cloud","locked":["mode"]}`, "standalone", ModeCloud, false},
		{"locked managed standalone", `{"mode":"cloud"}`, `{"mode":"standalone","locked":["mode"]}`, "cloud", ModeStandalone, false},
		{"lock without a value falls through", `{"mode":"standalone"}`, `{"locked":["mode"]}`, "-", ModeStandalone, false},
		{"unknown env is cloud", `{"mode":"standalone"}`, "", "offline", ModeCloud, true},
		{"unknown dev.json is cloud", `{"mode":"local"}`, "", "-", ModeCloud, true},
		{"unknown locked managed is cloud", `{"mode":"standalone"}`, `{"mode":"air-gap","locked":["mode"]}`, "-", ModeCloud, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			warn := setupModeLayers(t, tc.user, tc.managed, tc.env)
			if got := ResolveMode(); got != tc.want {
				t.Fatalf("ResolveMode() = %q, want %q", got, tc.want)
			}
			if got := Standalone(); got != (tc.want == ModeStandalone) {
				t.Fatalf("Standalone() = %v with mode %q", got, tc.want)
			}
			lines := strings.Count(warn.String(), "\n")
			if tc.warns && lines != 1 {
				t.Fatalf("want exactly one warning line, got %d: %q", lines, warn.String())
			}
			if !tc.warns && lines != 0 {
				t.Fatalf("want no warning, got %q", warn.String())
			}
		})
	}
}

func TestResolveModeWarnsOncePerProcess(t *testing.T) {
	warn := setupModeLayers(t, `{"mode":"bogus"}`, "", "-")
	for range 3 {
		if got := ResolveMode(); got != ModeCloud {
			t.Fatalf("ResolveMode() = %q, want cloud", got)
		}
	}
	if lines := strings.Count(warn.String(), "\n"); lines != 1 {
		t.Fatalf("want one warning line across calls, got %d: %q", lines, warn.String())
	}
}

func TestResolveModeForReadsThatToolsFile(t *testing.T) {
	setupModeLayers(t, "", "", "-")
	t.Setenv(EnvConfigPath, "")
	p, err := DevConfigPathFor("codex")
	if err != nil {
		t.Fatal(err)
	}
	writeJSON(t, p, `{"mode":"standalone"}`)
	if got, err := ResolveModeFor("codex"); err != nil || got != ModeStandalone {
		t.Fatalf("codex mode = %q, %v; want standalone", got, err)
	}
	if got, err := ResolveModeFor("claude-code"); err != nil || got != ModeCloud {
		t.Fatalf("claude-code mode = %q, %v; want cloud", got, err)
	}
}

func TestModeIsALockableManagedField(t *testing.T) {
	if !lockableFields()["mode"] {
		t.Fatal("mode is not a lockable managed field")
	}
}
