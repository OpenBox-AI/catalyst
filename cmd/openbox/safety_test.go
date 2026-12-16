package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func TestSafetyVerbIsRegisteredOnce(t *testing.T) {
	if _, ok := lookupVerb("safety"); !ok {
		t.Fatal("the safety verb is not registered")
	}
}

func TestSafetyVerbWithoutASubcommandPrintsUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"frobnicate"}} {
		var errb bytes.Buffer
		if code := safetyDispatch(args, &errb); code != exitUsage {
			t.Errorf("safety %v: exit %d, want %d", args, code, exitUsage)
		}
		if !strings.Contains(errb.String(), "usage: openbox safety <subcommand>") {
			t.Errorf("safety %v: stderr = %q", args, errb.String())
		}
	}
}

func TestSafetyVerbRoutesSubcommands(t *testing.T) {
	var got []string
	safetySubcommands["probe"] = func(args []string) int { got = args; return 5 }
	t.Cleanup(func() { delete(safetySubcommands, "probe") })
	var errb bytes.Buffer
	if code := safetyDispatch([]string{"probe", "a", "b"}, &errb); code != 5 || !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("exit %d args %v", code, got)
	}
	safetyDispatch([]string{"nope"}, &errb)
	if !strings.Contains(errb.String(), "probe") {
		t.Fatalf("usage does not list the subcommands: %q", errb.String())
	}
}

func safetySettingsFile(t *testing.T, home string) settings.File {
	t.Helper()
	f, err := settings.Load(store.Dir(home))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store.Dir(home), settings.FileName)); err != nil {
		t.Fatalf("no safety settings file: %v", err)
	}
	return f
}

func TestInitStandaloneWritesDefaultSafetySettings(t *testing.T) {
	home, out := runStandaloneInit(t, "claude-code")
	f := safetySettingsFile(t, home)
	if f.Preset != settings.DefaultPreset || f.Enabled == nil || !*f.Enabled {
		t.Fatalf("settings.json = %+v, want safety on with preset recommended", f)
	}
	if !strings.Contains(out, "safety") {
		t.Errorf("init output does not report the safety settings:\n%s", out)
	}
}

func TestInitCloudWritesDefaultSafetySettingsAndKeepsAnExistingFile(t *testing.T) {
	isolateHome(t)
	seedCredentials(t)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	a, _, errb := testApp(nil)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}
	if f := safetySettingsFile(t, home); f.Preset != settings.DefaultPreset {
		t.Fatalf("settings.json = %+v, want preset recommended", f)
	}
	// A developer's own choice survives a re-run.
	if err := settings.Save(store.Dir(home), settings.File{Version: settings.FileVersion, Preset: "lockdown"}); err != nil {
		t.Fatal(err)
	}
	a, _, errb = testApp(nil)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("second init exit = %d; stderr=%q", code, errb.String())
	}
	if f := safetySettingsFile(t, home); f.Preset != "lockdown" {
		t.Fatalf("re-running init replaced the developer's preset: %+v", f)
	}
}
