package settings

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
)

// layers is one resolution's outside inputs, so each precedence row is
// stated without touching the process environment.
type layers struct {
	standalone bool
	managed    string // managed dev.json text; "" for none
	env        map[string]string
	locks      []Lock
	// dev.json safety_preset: the user's value, the managed value and
	// whether the managed value is locked.
	devUser, devManaged string
	devLocked           bool
}

func (l layers) inputs(t *testing.T) inputs {
	t.Helper()
	path := filepath.Join(t.TempDir(), "managed-dev.json")
	if l.managed != "" {
		if err := os.WriteFile(path, []byte(l.managed), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(devconfig.EnvManagedConfig, path)
	return inputs{
		standalone:    l.standalone,
		managedPath:   path,
		getenv:        func(k string) string { return l.env[k] },
		locks:         func() ([]Lock, error) { return l.locks, nil },
		devPreset:     func() (string, string, bool) { return l.devUser, l.devManaged, l.devLocked },
		managedBroken: ManagedConfigBroken,
	}
}

func writeFile(t *testing.T, dir, text string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustResolve(t *testing.T, dir string, l layers) Settings {
	t.Helper()
	s, err := resolve(dir, l.inputs(t))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	return s
}

func catalogue(t *testing.T) builtin.CatalogueFile {
	t.Helper()
	cat, err := builtin.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

func TestSettingsMissingFileIsRecommendedInBothModes(t *testing.T) {
	cat := catalogue(t)
	for _, standalone := range []bool{false, true} {
		s := mustResolve(t, t.TempDir(), layers{standalone: standalone})
		if !s.Enabled || s.EnabledSource != SourceDefault || s.Preset != DefaultPreset || s.PresetSource != SourceDefault {
			t.Fatalf("standalone=%v: %+v, want on, recommended, from the default", standalone, s)
		}
		if s.FileState != FileMissing {
			t.Fatalf("file state = %q, want missing", s.FileState)
		}
		for _, ch := range cat.Checks {
			want := ch.Modes[DefaultPreset]
			if standalone {
				want = cat.PersonalDefault(ch.ID, DefaultPreset)
			}
			if got := s.Mode(ch.ID); got != want {
				t.Errorf("standalone=%v %s = %q, want the recommended %q", standalone, ch.ID, got, want)
			}
			if s.CheckSources[ch.ID] != SourcePreset {
				t.Errorf("%s source = %q, want preset", ch.ID, s.CheckSources[ch.ID])
			}
		}
	}
}

func TestSettingsUnreadableFileIsRecommendedNeverOff(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, dir string){
		"malformed": func(t *testing.T, dir string) { writeFile(t, dir, `{"enabled": false,`) },
		"directory": func(t *testing.T, dir string) {
			if err := os.MkdirAll(filepath.Join(dir, FileName), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"wrong types": func(t *testing.T, dir string) { writeFile(t, dir, `{"enabled": "no", "preset": 3}`) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			setup(t, dir)
			s := mustResolve(t, dir, layers{})
			if !s.Enabled || s.Preset != DefaultPreset || s.FileState != FileUnreadable {
				t.Fatalf("%+v, want on and recommended with the file unreadable", s)
			}
			if s.Mode("secret_in_prompt") != Monitor {
				t.Fatalf("secret_in_prompt = %q, want the recommended monitor", s.Mode("secret_in_prompt"))
			}
			if len(s.Ignored) == 0 {
				t.Fatal("an unreadable settings file must leave a note")
			}
		})
	}
}

func TestSettingsFileOverridesThePreset(t *testing.T) {
	dir := t.TempDir()
	writeSealed(t, dir, `{"version":1,"enabled":true,"preset":"lockdown","checks":{"personal_data":"monitor"},"proxy_secret_enforce":true}`)
	s := mustResolve(t, dir, layers{})
	if s.Preset != "lockdown" || s.PresetSource != SourceFile || s.FileState != FilePresent {
		t.Fatalf("%+v, want lockdown from the file", s)
	}
	if s.Mode("secret_in_tool_call") != Enforce || s.CheckSources["secret_in_tool_call"] != SourcePreset {
		t.Fatalf("secret_in_tool_call = %q (%s), want lockdown's enforce", s.Mode("secret_in_tool_call"), s.CheckSources["secret_in_tool_call"])
	}
	if s.Mode("personal_data") != Monitor || s.CheckSources["personal_data"] != SourceFile {
		t.Fatalf("personal_data = %q (%s), want the file's monitor", s.Mode("personal_data"), s.CheckSources["personal_data"])
	}
	if !s.ProxySecretEnforce {
		t.Fatal("proxy_secret_enforce from the file was dropped")
	}
}

func TestSettingsFileMayTurnSafetyOff(t *testing.T) {
	dir := t.TempDir()
	writeSealed(t, dir, `{"enabled":false}`)
	s := mustResolve(t, dir, layers{})
	if s.Enabled || s.EnabledSource != SourceFile {
		t.Fatalf("enabled=%v source=%s, want off from the file", s.Enabled, s.EnabledSource)
	}
}

func TestSettingsUnknownValuesAreIgnoredWithANote(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"preset":"paranoid","checks":{"no_such_check":"enforce","secret_in_tool_call":"loud"}}`)
	s := mustResolve(t, dir, layers{})
	if s.Preset != DefaultPreset || s.Mode("secret_in_tool_call") != Monitor {
		t.Fatalf("%+v, want recommended defaults", s)
	}
	for _, want := range []string{"paranoid", "no_such_check", "loud"} {
		if !strings.Contains(strings.Join(s.Ignored, "\n"), want) {
			t.Errorf("notes %q do not name %q", s.Ignored, want)
		}
	}
}

func TestSettingsEnvMayOnlyTighten(t *testing.T) {
	dir := t.TempDir()
	writeSealed(t, dir, `{"preset":"recommended","checks":{"secret_in_tool_call":"enforce","personal_data":"off"}}`)
	s := mustResolve(t, dir, layers{env: map[string]string{
		"OPENBOX_SAFETY_MODE_SECRET_IN_TOOL_CALL": "monitor", // looser than the file: ignored
		"OPENBOX_SAFETY_MODE_PERSONAL_DATA":       "monitor", // stricter: applied
		"OPENBOX_SAFETY_PRESET":                   "relaxed", // looser preset: ignored
		"OPENBOX_SAFETY_ENABLED":                  "0",       // turning off is loosening: ignored
	}})
	if s.Mode("secret_in_tool_call") != Enforce || s.CheckSources["secret_in_tool_call"] != SourceFile {
		t.Fatalf("secret_in_tool_call = %q (%s), want the file's enforce", s.Mode("secret_in_tool_call"), s.CheckSources["secret_in_tool_call"])
	}
	if s.Mode("personal_data") != Monitor || s.CheckSources["personal_data"] != SourceEnv {
		t.Fatalf("personal_data = %q (%s), want env's monitor", s.Mode("personal_data"), s.CheckSources["personal_data"])
	}

	if s.Preset != "recommended" || !s.Enabled {
		t.Fatalf("preset=%s enabled=%v: a looser env value won", s.Preset, s.Enabled)
	}
	notes := strings.Join(s.Ignored, "\n")
	for _, v := range []string{"OPENBOX_SAFETY_MODE_SECRET_IN_TOOL_CALL", "OPENBOX_SAFETY_PRESET", "OPENBOX_SAFETY_ENABLED"} {
		if !strings.Contains(notes, v) {
			t.Errorf("the ignored loosening %s left no note in %q", v, s.Ignored)
		}
	}

	tight := mustResolve(t, dir, layers{env: map[string]string{"OPENBOX_SAFETY_PRESET": "lockdown"}})
	if tight.Preset != "lockdown" || tight.PresetSource != SourceEnv {
		t.Fatalf("preset = %s (%s), want env's lockdown", tight.Preset, tight.PresetSource)
	}

	off := t.TempDir()
	writeSealed(t, off, `{"enabled":false}`)
	on := mustResolve(t, off, layers{env: map[string]string{"OPENBOX_SAFETY_ENABLED": "1"}})
	if !on.Enabled || on.EnabledSource != SourceEnv {
		t.Fatalf("enabled=%v (%s), want env turning safety on", on.Enabled, on.EnabledSource)
	}
}

func TestSettingsManagedUnlockedIsADefaultTheFileOverrides(t *testing.T) {
	dir := t.TempDir()
	writeSealed(t, dir, `{"checks":{"secret_in_tool_call":"off"}}`)
	s := mustResolve(t, dir, layers{managed: `{"safety":{"preset":"lockdown","checks":{"secret_in_tool_call":"enforce","personal_data":"off"}}}`})
	if s.Preset != "lockdown" || s.PresetSource != SourceManagedDefault {
		t.Fatalf("preset = %s (%s), want the managed default", s.Preset, s.PresetSource)
	}
	if s.Mode("secret_in_tool_call") != Off || s.CheckSources["secret_in_tool_call"] != SourceFile {
		t.Fatalf("secret_in_tool_call = %q (%s), want the file over an unlocked managed value", s.Mode("secret_in_tool_call"), s.CheckSources["secret_in_tool_call"])
	}
	if s.Mode("personal_data") != Off || s.CheckSources["personal_data"] != SourceManagedDefault {
		t.Fatalf("personal_data = %q (%s), want the managed default", s.Mode("personal_data"), s.CheckSources["personal_data"])
	}
}

func TestSettingsCloudManagedLockOffWins(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"preset":"lockdown","checks":{"secret_in_tool_call":"enforce"}}`)
	s := mustResolve(t, dir, layers{
		managed: `{"safety":{"checks":{"secret_in_tool_call":"off"},"locked":["secret_in_tool_call"]}}`,
		env:     map[string]string{"OPENBOX_SAFETY_MODE_SECRET_IN_TOOL_CALL": "enforce"},
		locks:   []Lock{{Check: "secret_in_tool_call", Mode: Enforce}},
	})
	if s.Mode("secret_in_tool_call") != Off || s.CheckSources["secret_in_tool_call"] != SourceManaged {
		t.Fatalf("secret_in_tool_call = %q (%s), want the managed lock's off", s.Mode("secret_in_tool_call"), s.CheckSources["secret_in_tool_call"])
	}
}

func TestSettingsManagedLockOnEnabledAndPreset(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"enabled":false,"preset":"relaxed"}`)
	for _, standalone := range []bool{false, true} {
		s := mustResolve(t, dir, layers{standalone: standalone,
			managed: `{"safety":{"enabled":true,"preset":"lockdown","locked":["enabled","preset"]}}`})
		if !s.Enabled || s.EnabledSource != SourceManaged || s.Preset != "lockdown" || s.PresetSource != SourceManaged {
			t.Fatalf("standalone=%v: %+v, want the managed locks to win", standalone, s)
		}
	}
}

func TestSettingsServerLockIsAFloorInCloudOnly(t *testing.T) {
	dir := t.TempDir()
	writeSealed(t, dir, `{"checks":{"secret_in_tool_call":"enforce","secret_in_tool_result":"monitor"}}`)
	locks := []Lock{{Check: "secret_in_tool_call", Mode: Off}, {Check: "secret_in_tool_result", Mode: Enforce},
		{Check: "secret_in_prompt", Mode: Monitor}}

	cloud := mustResolve(t, dir, layers{locks: locks})
	if cloud.Mode("secret_in_tool_call") != Enforce || cloud.CheckSources["secret_in_tool_call"] != SourceFile {
		t.Fatalf("cloud secret_in_tool_call = %q (%s), want the file's enforce: a server lock never lowers a check",
			cloud.Mode("secret_in_prompt"), cloud.CheckSources["secret_in_prompt"])
	}
	if cloud.Mode("secret_in_prompt") != Monitor {
		t.Fatalf("cloud secret_in_prompt = %q (%s), want the preset's monitor kept under a monitor lock",
			cloud.Mode("secret_in_prompt"), cloud.CheckSources["secret_in_prompt"])
	}
	if cloud.Mode("secret_in_tool_result") != Enforce || cloud.CheckSources["secret_in_tool_result"] != SourceServerLock {
		t.Fatalf("cloud secret_in_tool_result = %q (%s), want the server lock's enforce",
			cloud.Mode("secret_in_tool_result"), cloud.CheckSources["secret_in_tool_result"])
	}

	// Personal mode honours no server lock, and its file's enforce resolves to
	// monitor: Personal is Off or Warn only.
	alone := mustResolve(t, dir, layers{standalone: true, locks: locks})
	if alone.Mode("secret_in_tool_call") != Monitor || alone.CheckSources["secret_in_tool_call"] != SourceFile ||
		alone.Mode("secret_in_tool_result") != Monitor {
		t.Fatalf("standalone honoured a server lock: %+v", alone.Checks)
	}
}

func TestSettingsServerLockHoldsWhenTheDeveloperTurnedSafetyOff(t *testing.T) {
	dir := t.TempDir()
	writeSealed(t, dir, `{"enabled":false}`)
	locks := []Lock{{Check: "secret_in_tool_result", Mode: Enforce}}

	cloud := mustResolve(t, dir, layers{locks: locks})
	if !cloud.Enabled || cloud.EnabledSource != SourceServerLock || !cloud.LocksOnly {
		t.Fatalf("enabled = %v (%s), locks only %v; want on by the server lock", cloud.Enabled, cloud.EnabledSource, cloud.LocksOnly)
	}
	for id, mode := range cloud.Checks {
		want := Off
		if id == "secret_in_tool_result" {
			want = Enforce
		}
		if mode != want {
			t.Fatalf("%s = %q, want %q: only the locked check runs", id, mode, want)
		}
	}
	if got := cloud.Mode(builtin.CheckOrgBlockList); got != Off {
		t.Fatalf("block list = %q, want off when only locks hold", got)
	}

	none := mustResolve(t, dir, layers{locks: []Lock{{Check: "secret_in_tool_result", Mode: Off}}})
	if none.Enabled {
		t.Fatal("an off lock turned safety on")
	}
	alone := mustResolve(t, dir, layers{standalone: true, locks: locks})
	if alone.Enabled {
		t.Fatal("standalone honoured a server lock")
	}
}

func TestSettingsServerLockFailureKeepsTheLowerLayers(t *testing.T) {
	in := layers{}.inputs(t)
	in.locks = func() ([]Lock, error) { return nil, errors.New("backend unreachable") }
	s, err := resolve(t.TempDir(), in)
	if err != nil {
		t.Fatalf("resolve with an unreachable lock source = %v, want the lower layers to decide", err)
	}
	if !s.Enabled || s.Preset != DefaultPreset || s.Mode("secret_in_tool_call") != Monitor {
		t.Fatalf("settings = %+v, want the recommended defaults", s)
	}
	if !strings.Contains(strings.Join(s.Ignored, "\n"), "server locks unavailable") {
		t.Fatalf("notes = %q, want the lock failure reported", s.Ignored)
	}
}

// dev.json carries no seal, so its `off` turns safety off only where the
// default or the managed default already has it off; written by hand over
// the default, it is ignored with a note naming the command that does it.
func TestSettingsDevPresetOffAloneTurnsSafetyOffOnlyBelowAnOffDefault(t *testing.T) {
	for _, standalone := range []bool{false, true} {
		s := mustResolve(t, t.TempDir(), layers{standalone: standalone, devUser: Off})
		if !s.Enabled || s.EnabledSource != SourceDefault {
			t.Fatalf("standalone=%v: enabled = %v (%s), want the default's on", standalone, s.Enabled, s.EnabledSource)
		}
		notesName(t, s, "dev.json safety_preset=off ignored", "openbox safety set enabled off")
		s = mustResolve(t, t.TempDir(), layers{standalone: standalone, devUser: Off, managed: `{"safety":{"enabled":false}}`})
		if s.Enabled || s.EnabledSource != SourceFile {
			t.Fatalf("standalone=%v under a managed off default: enabled = %v (%s), want off from the file layer", standalone, s.Enabled, s.EnabledSource)
		}
	}
}

func TestSettingsDevPresetOffYieldsToTheEnvironment(t *testing.T) {
	s := mustResolve(t, t.TempDir(), layers{devUser: Off, managed: `{"safety":{"enabled":false}}`, env: map[string]string{"OPENBOX_SAFETY_ENABLED": "1"}})
	if !s.Enabled || s.EnabledSource != SourceEnv {
		t.Fatalf("enabled = %v (%s), want the environment to turn safety back on", s.Enabled, s.EnabledSource)
	}
}

func TestSettingsDevPresetManagedLockBeatsUserAndEnvironment(t *testing.T) {
	env := map[string]string{"OPENBOX_SAFETY_ENABLED": "1", "OPENBOX_SAFETY_PRESET": "relaxed"}
	on := mustResolve(t, t.TempDir(), layers{devUser: Off, devManaged: "lockdown", devLocked: true, env: env})
	if !on.Enabled || on.EnabledSource != SourceManaged || on.Preset != "lockdown" || on.PresetSource != SourceManaged {
		t.Fatalf("locked lockdown: %+v, want the managed lock over dev.json off", on)
	}
	off := mustResolve(t, t.TempDir(), layers{devUser: "lockdown", devManaged: Off, devLocked: true, env: env})
	if off.Enabled || off.EnabledSource != SourceManaged {
		t.Fatalf("locked off: enabled = %v (%s), want the managed lock over the environment", off.Enabled, off.EnabledSource)
	}
}

func TestSettingsDevPresetRanksBelowTheSettingsFile(t *testing.T) {
	s := mustResolve(t, t.TempDir(), layers{devUser: "lockdown", devManaged: "relaxed"})
	if s.Preset != "lockdown" || s.PresetSource != SourceFile {
		t.Fatalf("preset = %s (%s), want the user's dev.json value over the managed default", s.Preset, s.PresetSource)
	}
	dir := t.TempDir()
	writeSealed(t, dir, `{"preset":"relaxed","enabled":true}`)
	s = mustResolve(t, dir, layers{devUser: Off})
	if !s.Enabled || s.Preset != "relaxed" || s.PresetSource != SourceFile {
		t.Fatalf("settings.json under dev.json off: %+v, want settings.json to decide", s)
	}
	s = mustResolve(t, t.TempDir(), layers{devManaged: "lockdown"})
	if s.Preset != "lockdown" || s.PresetSource != SourceManagedDefault {
		t.Fatalf("preset = %s (%s), want the unlocked managed value as the managed default", s.Preset, s.PresetSource)
	}
	s = mustResolve(t, t.TempDir(), layers{devManaged: Off})
	if s.Enabled || s.EnabledSource != SourceManagedDefault {
		t.Fatalf("unlocked managed off: enabled = %v (%s), want off as the managed default", s.Enabled, s.EnabledSource)
	}
}

func TestSettingsDevPresetIgnoredWhenTheManagedSafetyObjectSays(t *testing.T) {
	s := mustResolve(t, t.TempDir(), layers{devManaged: Off, devLocked: true,
		managed: `{"safety":{"preset":"recommended","locked":["preset"]}}`})
	if !s.Enabled || s.Preset != "recommended" || s.PresetSource != SourceManaged {
		t.Fatalf("settings = %+v, want the managed safety object over the managed safety_preset", s)
	}
}

// The organization block list is a check like the others: it warns until a
// preset, a choice or a lock moves it to Block.
func TestSettingsOrgBlockListFollowsThePreset(t *testing.T) {
	for preset, want := range map[string]string{"relaxed": Monitor, "recommended": Monitor, "lockdown": Enforce} {
		dir := t.TempDir()
		writeSealed(t, dir, `{"preset":"`+preset+`"}`)
		if got := mustResolve(t, dir, layers{}).Mode(builtin.CheckOrgBlockList); got != want {
			t.Errorf("%s block list mode = %q, want %q", preset, got, want)
		}
	}
}

func TestSettingsEnabledAndResolveReadTheAmbientLayers(t *testing.T) {
	managed := filepath.Join(t.TempDir(), "dev.json")
	if err := os.WriteFile(managed, []byte(`{"safety":{"checks":{"secret_in_tool_call":"off"},"locked":["secret_in_tool_call"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENBOX_MANAGED_CONFIG", managed)
	t.Setenv("OPENBOX_MODE", "standalone")
	t.Setenv("OPENBOX_SAFETY_DIR", filepath.Join(t.TempDir(), "elsewhere"))
	RegisterLockSource(func() ([]Lock, error) { return []Lock{{Check: "personal_data", Mode: Enforce}}, nil })
	t.Cleanup(func() { RegisterLockSource(nil) })

	dir := t.TempDir()
	on, source := Enabled(dir)
	if !on || source != SourceDefault {
		t.Fatalf("Enabled = %v, %q; want on by default", on, source)
	}
	s, err := Resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.Mode("secret_in_tool_call") != Off || s.CheckSources["secret_in_tool_call"] != SourceManaged {
		t.Fatalf("secret_in_tool_call = %q (%s), want the managed lock", s.Mode("secret_in_tool_call"), s.CheckSources["secret_in_tool_call"])
	}
	if s.CheckSources["personal_data"] == SourceServerLock {
		t.Fatal("standalone honoured a registered server lock")
	}
}

func TestSettingsEnsureDefaultWritesOnlyWhenAbsent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "safety")
	wrote, err := EnsureDefault(dir)
	if err != nil || !wrote {
		t.Fatalf("EnsureDefault = %v, %v; want the file written", wrote, err)
	}
	fi, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("settings.json mode = %v, want 0600", fi.Mode().Perm())
	}
	f, err := Load(dir)
	if err != nil || f.Preset != DefaultPreset || f.Enabled == nil || !*f.Enabled || f.Version != FileVersion {
		t.Fatalf("written file = %+v, %v", f, err)
	}

	writeFile(t, dir, `{"preset":"lockdown"}`)
	if wrote, err := EnsureDefault(dir); err != nil || wrote {
		t.Fatalf("EnsureDefault over an existing file = %v, %v; want untouched", wrote, err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	var got map[string]any
	if json.Unmarshal(raw, &got) != nil || got["preset"] != "lockdown" {
		t.Fatalf("existing file was rewritten: %s", raw)
	}
}

// A managed file that exists but does not parse locks every lockable key at
// its strictest, whatever the lower layers say, and names the file.
func TestSettingsBrokenManagedConfigLocksEverythingStrictest(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"version":1,"enabled":false,"preset":"relaxed","checks":{"secret_in_tool_call":"off"},"proxy_secret_enforce":false}`)
	s := mustResolve(t, dir, layers{managed: `{"safety": {"locked": [`, env: map[string]string{"OPENBOX_SAFETY_PRESET": "relaxed"}})
	if !s.Enabled || s.EnabledSource != SourceManaged || s.Preset != "lockdown" || s.PresetSource != SourceManaged || !s.ProxySecretEnforce {
		t.Fatalf("settings = %+v, want on, lockdown and the proxy switch, all managed", s)
	}
	for id, mode := range s.Checks {
		if mode != Enforce || s.CheckSources[id] != SourceManaged {
			t.Errorf("%s = %s (%s), want enforce, managed", id, mode, s.CheckSources[id])
		}
	}
	if !strings.HasSuffix(s.ManagedBroken, "managed-dev.json") || !strings.Contains(strings.Join(s.Ignored, "\n"), "cannot be read") {
		t.Fatalf("ManagedBroken = %q, Ignored = %v", s.ManagedBroken, s.Ignored)
	}
	// A server lock cannot lower it either.
	s = mustResolve(t, dir, layers{managed: `not json`, locks: []Lock{{Check: "secret_in_tool_call", Mode: Monitor}}})
	if s.Mode("secret_in_tool_call") != Enforce {
		t.Fatalf("secret_in_tool_call = %s under a broken managed file", s.Mode("secret_in_tool_call"))
	}
}

// A missing managed file is an unmanaged machine, and a valid one is read
// as before; neither is broken. A file that is not JSON, or whose `safety`
// object does not read, is broken, and resolves to the strictest locks over
// the developer's own settings.
func TestSettingsManagedFileBrokenOnlyWhenPresentAndUnreadable(t *testing.T) {
	s := mustResolve(t, t.TempDir(), layers{})
	if s.ManagedBroken != "" || s.Preset != DefaultPreset {
		t.Fatalf("no managed file: %+v", s)
	}
	s = mustResolve(t, t.TempDir(), layers{managed: `{"safety":{"preset":"lockdown"}}`})
	if s.ManagedBroken != "" || s.Preset != "lockdown" || s.PresetSource != SourceManagedDefault {
		t.Fatalf("valid managed file: %+v", s)
	}
	for name, text := range map[string]string{
		"not json":          "{",
		"safety not object": `{"safety":"on"}`,
		"check value type":  `{"safety":{"locked":["preset","enabled"],"enabled":true,"preset":"lockdown","checks":{"secret_in_tool_call":1}}}`,
		"check value":       `{"safety":{"checks":{"secret_in_tool_call":"sometimes"}}}`,
		"preset value":      `{"safety":{"preset":"strict"}}`,
		"enabled type":      `{"safety":{"enabled":"yes"}}`,
		"locked not a list": `{"safety":{"locked":"preset"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, `{"version":1,"enabled":false,"preset":"relaxed"}`)
			s := mustResolve(t, dir, layers{managed: text})
			if !strings.HasSuffix(s.ManagedBroken, "managed-dev.json") {
				t.Fatalf("ManagedBroken = %q", s.ManagedBroken)
			}
			if !s.Enabled || s.Preset != "lockdown" || s.EnabledSource != SourceManaged || s.PresetSource != SourceManaged {
				t.Fatalf("enabled=%v (%s) preset=%s (%s); want the strictest locks", s.Enabled, s.EnabledSource, s.Preset, s.PresetSource)
			}
			if s.Mode("secret_in_tool_call") != Enforce {
				t.Fatalf("secret_in_tool_call = %s", s.Mode("secret_in_tool_call"))
			}
		})
	}
}

// With no settings file every security check resolves to monitor (Warn), in
// Cloud and in Personal mode, except that Personal mode blocks the clear harms.
// The optional packs are off.
func TestSettingsNoFileMeansEveryCheckWarns(t *testing.T) {
	cat := catalogue(t)
	if len(cat.Checks) != 11+len(builtin.Packs) {
		t.Fatalf("catalogue has %d checks, want the 11 security checks and the packs", len(cat.Checks))
	}
	for _, standalone := range []bool{false, true} {
		s := mustResolve(t, t.TempDir(), layers{standalone: standalone})
		for _, ch := range cat.Checks {
			want := Monitor
			if slices.Contains(builtin.Optional, ch.ID) {
				want = Off
			} else if standalone && ch.ID == builtin.CheckClearHarm {
				want = Enforce
			}
			if s.Mode(ch.ID) != want {
				t.Errorf("standalone=%v %s = %q, want %s", standalone, ch.ID, s.Mode(ch.ID), want)
			}
		}
		if s.ProxySecretEnforce {
			t.Errorf("standalone=%v: the proxy hold enforces on a fresh install", standalone)
		}
	}
}

// Each preset's table, resolved: Relaxed turns the three noisy checks off,
// Lockdown blocks everything in Cloud mode.
func TestSettingsPresetTables(t *testing.T) {
	relaxedOff := map[string]bool{"secret_in_tool_result": true, "personal_data": true, builtin.CheckProxySecretHold: true}
	for _, preset := range []string{"relaxed", "recommended", "lockdown"} {
		dir := t.TempDir()
		writeSealed(t, dir, `{"preset":"`+preset+`"}`)
		s := mustResolve(t, dir, layers{})
		for id, got := range s.Checks {
			want := Monitor
			switch {
			case slices.Contains(builtin.Optional, id):
				want = Off
			case preset == "lockdown":
				want = Enforce
			case preset == "relaxed" && relaxedOff[id]:
				want = Off
			}
			if got != want {
				t.Errorf("%s %s = %q, want %q", preset, id, got, want)
			}
		}
	}
}

// Personal mode offers Off and Warn only: a saved Block, a Lockdown preset or
// an environment raise resolves to Warn there, and Off stays Off. A managed
// lock still wins.
func TestSettingsPersonalModeResolvesBlockToWarn(t *testing.T) {
	dir := t.TempDir()
	writeSealed(t, dir, `{"preset":"lockdown","checks":{"self_protection":"enforce","secret_in_tool_result":"off"}}`)
	s := mustResolve(t, dir, layers{standalone: true, env: map[string]string{"OPENBOX_SAFETY_MODE_THREAT_IN_PROMPT": "enforce"}})
	for id, mode := range s.Checks {
		if mode == Enforce && id != builtin.CheckClearHarm {
			t.Errorf("personal %s = enforce (%s), want monitor", id, s.CheckSources[id])
		}
	}
	if s.Mode("secret_in_tool_result") != Off {
		t.Errorf("personal secret_in_tool_result = %q, want the sealed off", s.Mode("secret_in_tool_result"))
	}
	if s.ProxySecretEnforce {
		t.Error("the proxy hold enforces in Personal mode")
	}
	locked := mustResolve(t, dir, layers{standalone: true,
		managed: `{"safety":{"checks":{"self_protection":"enforce"},"locked":["self_protection"]}}`})
	if locked.Mode(builtin.CheckSelfProtection) != Enforce || !locked.Locked(builtin.CheckSelfProtection) {
		t.Errorf("a managed lock lost in Personal mode: %q (%s)", locked.Mode(builtin.CheckSelfProtection), locked.CheckSources[builtin.CheckSelfProtection])
	}
	cloud := mustResolve(t, dir, layers{})
	if cloud.Mode(builtin.CheckSelfProtection) != Enforce || cloud.Mode(builtin.CheckThreatInToolCall) != Enforce {
		t.Errorf("Cloud mode lost Block: %+v", cloud.Checks)
	}
}

// Upgrading keeps every explicit choice of a settings file written before
// the new checks existed, and a legacy proxy_secret_enforce becomes the
// proxy_secret_hold check's value. Values the file never set follow the new
// Recommended, so nothing a developer did not choose blocks.
func TestSettingsUpgradeKeepsExplicitChoices(t *testing.T) {
	dir := t.TempDir()
	writeSealed(t, dir, `{"version":1,"enabled":true,"checks":{"secret_in_prompt":"enforce","personal_data":"off"},"proxy_secret_enforce":true}`)
	s := mustResolve(t, dir, layers{})
	if s.Mode("secret_in_prompt") != Enforce || s.CheckSources["secret_in_prompt"] != SourceFile {
		t.Errorf("secret_in_prompt = %q (%s), want the file's enforce", s.Mode("secret_in_prompt"), s.CheckSources["secret_in_prompt"])
	}
	if s.Mode("personal_data") != Off || s.CheckSources["personal_data"] != SourceFile {
		t.Errorf("personal_data = %q (%s), want the file's sealed off", s.Mode("personal_data"), s.CheckSources["personal_data"])
	}
	if s.Mode(builtin.CheckProxySecretHold) != Enforce || !s.ProxySecretEnforce {
		t.Errorf("legacy proxy_secret_enforce:true = %q, want proxy_secret_hold enforce", s.Mode(builtin.CheckProxySecretHold))
	}
	for _, id := range []string{"secret_in_tool_call", builtin.CheckThreatInPrompt, builtin.CheckSelfProtection, builtin.CheckOrgBlockList} {
		if s.Mode(id) != Monitor || s.CheckSources[id] != SourcePreset {
			t.Errorf("%s = %q (%s), want the new recommended monitor", id, s.Mode(id), s.CheckSources[id])
		}
	}
	legacyOff := t.TempDir()
	writeFile(t, legacyOff, `{"version":1,"proxy_secret_enforce":false}`)
	if s := mustResolve(t, legacyOff, layers{}); s.Mode(builtin.CheckProxySecretHold) != Monitor || len(s.Unsealed) != 0 {
		t.Errorf("legacy proxy_secret_enforce:false = %q, unsealed %+v; want monitor, no seal needed", s.Mode(builtin.CheckProxySecretHold), s.Unsealed)
	}
}

// Self-protection is configurable but guarded like every check: turning it
// off by hand is ignored, a confirmed (sealed) choice counts.
func TestSettingsSelfProtectionOffNeedsTheSeal(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"checks":{"self_protection":"off"}}`)
	s := mustResolve(t, dir, layers{})
	if s.Mode(builtin.CheckSelfProtection) != Monitor || len(s.Unsealed) != 1 || s.Unsealed[0].Key != CheckKey(builtin.CheckSelfProtection) {
		t.Fatalf("hand-written self_protection off = %q, unsealed %+v", s.Mode(builtin.CheckSelfProtection), s.Unsealed)
	}
	sealed := t.TempDir()
	writeSealed(t, sealed, `{"checks":{"self_protection":"off"}}`)
	if s := mustResolve(t, sealed, layers{}); s.Mode(builtin.CheckSelfProtection) != Off {
		t.Fatalf("sealed self_protection off = %q", s.Mode(builtin.CheckSelfProtection))
	}
}

// Personal mode blocks the clear harms by default. A developer can lower the
// check, which needs the confirmation that every lower value needs.
func TestSettingsPersonalModeBlocksClearHarms(t *testing.T) {
	personal := layers{standalone: true}
	for file, want := range map[string]string{
		`{}`:                                  Enforce,
		`{"preset":"relaxed"}`:                Monitor,
		`{"preset":"lockdown"}`:               Enforce,
		`{"checks":{"clear_harm":"monitor"}}`: Monitor,
		`{"checks":{"clear_harm":"off"}}`:     Off,
		`{"preset":"relaxed","checks":{"clear_harm":"enforce"}}`: Enforce,
	} {
		dir := t.TempDir()
		writeSealed(t, dir, file)
		if s := mustResolve(t, dir, personal); s.Mode(builtin.CheckClearHarm) != want {
			t.Errorf("%s: clear_harm = %q (%s), want %s", file, s.Mode(builtin.CheckClearHarm), s.CheckSources[builtin.CheckClearHarm], want)
		}
	}
	for _, mode := range []string{Off, Monitor} {
		dir := t.TempDir()
		writeFile(t, dir, `{"checks":{"clear_harm":"`+mode+`"}}`)
		s := mustResolve(t, dir, personal)
		if s.Mode(builtin.CheckClearHarm) != Enforce || len(s.Unsealed) != 1 || s.Unsealed[0].Key != CheckKey(builtin.CheckClearHarm) {
			t.Errorf("clear_harm %s written by hand = %q, unsealed %+v", mode, s.Mode(builtin.CheckClearHarm), s.Unsealed)
		}
	}
	if s := mustResolve(t, t.TempDir(), layers{}); s.Mode(builtin.CheckClearHarm) != Monitor {
		t.Errorf("an organization's default = %q, want monitor", s.Mode(builtin.CheckClearHarm))
	}
}
