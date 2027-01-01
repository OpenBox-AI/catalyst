package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// safetySettingsHome isolates the home with no managed config and no
// safety environment overrides, so only the settings file decides.
func safetySettingsHome(t *testing.T) string {
	t.Helper()
	home := todayHome(t)
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "absent.json"))
	t.Setenv("OPENBOX_SAFETY_ENABLED", "")
	t.Setenv("OPENBOX_SAFETY_PRESET", "")
	cat, err := builtin.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range cat.Checks {
		t.Setenv("OPENBOX_SAFETY_MODE_"+strings.ToUpper(strings.ReplaceAll(ch.ID, ".", "_")), "")
	}
	return home
}

// safetySettingsManaged writes a managed config with a safety object.
func safetySettingsManaged(t *testing.T, safety map[string]any) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"safety": safety})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "managed.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, path)
}

func safetySettingsRun(t *testing.T, home string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := safetySettingsMain(args, &out, &errb)
	clean := func(s string) string { return strings.ReplaceAll(s, home, "~/.openbox") }
	return code, clean(out.String()), clean(errb.String())
}

func safetySettingsResolve(t *testing.T, home string) settings.Settings {
	t.Helper()
	s, err := settings.Resolve(store.Dir(home))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSafetySettingsShowDefaultsGolden(t *testing.T) {
	home := safetySettingsHome(t)
	code, out, errOut := safetySettingsRun(t, home, "show")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	todayGolden(t, "safety/show.golden", out)
}

func TestSafetySettingsShowSourcesJSONGolden(t *testing.T) {
	home := safetySettingsHome(t)
	on := true
	if err := settings.Save(store.Dir(home), settings.File{Enabled: &on, Preset: "recommended",
		Checks: map[string]string{"secret_in_tool_result": "enforce"}}); err != nil {
		t.Fatal(err)
	}
	safetySettingsManaged(t, map[string]any{"checks": map[string]string{"secret_in_tool_call": "enforce"},
		"locked": []string{"secret_in_tool_call"}})
	t.Setenv("OPENBOX_SAFETY_MODE_PERSONAL_DATA", "enforce")
	code, out, errOut := safetySettingsRun(t, home, "show", "--json")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	todayGolden(t, "safety/show.json.golden", out)
	_, text, _ := safetySettingsRun(t, home, "show")
	for _, want := range []string{"secret_in_tool_result", "file", "managed lock", "env"} {
		if !strings.Contains(text, want) {
			t.Errorf("show lacks %q:\n%s", want, text)
		}
	}
}

func TestSafetySettingsSetWritesOneOverrideTheResolverReads(t *testing.T) {
	home := safetySettingsHome(t)
	code, out, errOut := safetySettingsRun(t, home, "set", "secret_in_tool_result", "enforce")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	todayGolden(t, "safety/set.golden", out)
	// The test home is in Personal mode, which offers Off and Warn only: the
	// saved enforce is kept and resolves to monitor, and set says so.
	s := safetySettingsResolve(t, home)
	if s.Mode("secret_in_tool_result") != settings.Monitor || s.CheckSources["secret_in_tool_result"] != settings.SourceFile {
		t.Fatalf("resolved secret_in_tool_result = %s (%s)", s.Mode("secret_in_tool_result"), s.CheckSources["secret_in_tool_result"])
	}
	// A second override keeps the first and the preset.
	if code, _, _ := safetySettingsRun(t, home, "set", "personal_data", "off"); code != exitOK {
		t.Fatalf("second set exit %d", code)
	}
	f, err := settings.Load(store.Dir(home))
	if err != nil {
		t.Fatal(err)
	}
	if f.Checks["secret_in_tool_result"] != "enforce" || f.Checks["personal_data"] != "off" || f.Version != settings.FileVersion {
		t.Fatalf("settings.json = %+v", f)
	}
	if s := safetySettingsResolve(t, home); s.Mode("personal_data") != settings.Off {
		t.Fatalf("personal_data = %s", s.Mode("personal_data"))
	}
}

func TestSafetySettingsSetRefusesUnknownChecksAndModes(t *testing.T) {
	home := safetySettingsHome(t)
	code, _, errOut := safetySettingsRun(t, home, "set", "no_such_check", "off")
	if code != exitUsage || !strings.Contains(errOut, "secret_in_tool_call") || !strings.Contains(errOut, "personal_data") {
		t.Fatalf("unknown check: exit %d, stderr %q", code, errOut)
	}
	for _, args := range [][]string{{"set", "personal_data", "loud"}, {"set", "personal_data"}, {"set"}} {
		if code, _, _ := safetySettingsRun(t, home, args...); code != exitUsage {
			t.Errorf("%v: exit %d, want %d", args, code, exitUsage)
		}
	}
	if _, err := os.Stat(filepath.Join(store.Dir(home), settings.FileName)); !os.IsNotExist(err) {
		t.Fatal("a refused set wrote the settings file")
	}
}

func TestSafetySettingsSetRefusesAManagedLock(t *testing.T) {
	home := safetySettingsHome(t)
	safetySettingsManaged(t, map[string]any{"checks": map[string]string{"secret_in_tool_call": "enforce"},
		"locked": []string{"secret_in_tool_call"}})
	code, _, errOut := safetySettingsRun(t, home, "set", "secret_in_tool_call", "off")
	if code != exitError || !strings.Contains(errOut, "locked to enforce by the managed config") {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(store.Dir(home), settings.FileName)); !os.IsNotExist(err) {
		t.Fatal("a locked set wrote the settings file")
	}
}

func TestSafetySettingsPresetClearsOverridesAfterPrintingThem(t *testing.T) {
	home := safetySettingsHome(t)
	on := true
	if err := saveSealedSafety(store.Dir(home), settings.File{Enabled: &on, Preset: "recommended",
		Checks: map[string]string{"personal_data": "off", "secret_in_tool_result": "enforce"}}); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := safetySettingsRun(t, home, "preset", "lockdown")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	todayGolden(t, "safety/preset.golden", out)
	f, err := settings.Load(store.Dir(home))
	if err != nil {
		t.Fatal(err)
	}
	if f.Preset != "lockdown" || len(f.Checks) != 0 || f.Enabled == nil || !*f.Enabled {
		t.Fatalf("settings.json = %+v", f)
	}
	// Lockdown in Personal mode warns: Block applies in Cloud mode.
	if s := safetySettingsResolve(t, home); s.Preset != "lockdown" || s.Mode("personal_data") != settings.Monitor {
		t.Fatalf("resolved = %s / %s", s.Preset, s.Mode("personal_data"))
	}
}

func TestSafetySettingsPresetRefusesBadNamesAndLocks(t *testing.T) {
	home := safetySettingsHome(t)
	code, _, errOut := safetySettingsRun(t, home, "preset", "paranoid")
	if code != exitUsage || !strings.Contains(errOut, "relaxed, recommended, lockdown") {
		t.Fatalf("bad preset: exit %d, stderr %q", code, errOut)
	}
	safetySettingsManaged(t, map[string]any{"preset": "lockdown", "locked": []string{"preset"}})
	code, _, errOut = safetySettingsRun(t, home, "preset", "relaxed")
	if code != exitError || !strings.Contains(errOut, "locked to lockdown by the managed config") {
		t.Fatalf("locked preset: exit %d, stderr %q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(store.Dir(home), settings.FileName)); !os.IsNotExist(err) {
		t.Fatal("a refused preset wrote the settings file")
	}
}

func TestSafetySettingsRefusesAnUnreadableFile(t *testing.T) {
	home := safetySettingsHome(t)
	path := filepath.Join(store.Dir(home), settings.FileName)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"set", "personal_data", "off"}, {"preset", "relaxed"}} {
		if code, _, errOut := safetySettingsRun(t, home, args...); code != exitError || !strings.Contains(errOut, "cannot be read") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
		}
	}
	if raw, _ := os.ReadFile(path); string(raw) != "{not json" {
		t.Fatal("an unreadable settings file was overwritten")
	}
}

func TestSafetySettingsSubcommandsAndTheGuard(t *testing.T) {
	for _, name := range []string{"show", "preset", "set"} {
		if _, ok := safetySubcommands[name]; !ok {
			t.Errorf("%s is not a safety subcommand", name)
		}
	}
	bash := func(cmd string) json.RawMessage {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		return raw
	}
	home := t.TempDir()
	for cmd, deny := range map[string]bool{
		"openbox safety show":                        false,
		"openbox safety show --json":                 false,
		"openbox safety preset relaxed":              true,
		"openbox safety set secret_in_tool_call off": true,
	} {
		if got, _ := constraints.SelfAckViolation("Bash", bash(cmd), "", home); got != deny {
			t.Errorf("%q: guard denies = %v, want %v", cmd, got, deny)
		}
	}
}

// safety show lists every security check, with the title and description the
// Settings screen shows. On a fresh install every one of them warns, except
// the optional packs, which are off, and the clear harms, which are blocked.
func TestSafetySettingsShowListsEverySecurityCheckAtWarn(t *testing.T) {
	home := safetySettingsHome(t)
	_, out, _ := safetySettingsRun(t, home, "show")
	if strings.Contains(out, "packages_malicious") || strings.Contains(out, "proxy_secret_enforce") {
		t.Fatalf("show:\n%s", out)
	}
	_, js, _ := safetySettingsRun(t, home, "show", "--json")
	var v safetySettingsView
	if err := json.Unmarshal([]byte(js), &v); err != nil {
		t.Fatal(err)
	}
	if v.ProxySecretEnforceEffect != "recorded_only" || v.ProxySecretEnforce || len(v.Rules) != 0 || len(v.Checks) != 11+len(builtin.Packs) {
		t.Fatalf("json view = %+v", v)
	}
	for _, c := range v.Checks {
		mode := "monitor"
		if slices.Contains(builtin.Optional, c.Check) {
			mode = "off"
		} else if c.Check == builtin.CheckClearHarm {
			mode = "enforce" // the test home is in Personal mode
		}
		if !c.Evaluated || c.Mode != mode || c.Title == "" || c.Description == "" || c.Locked {
			t.Errorf("%s = %+v, want an evaluated, unlocked, titled check at %s", c.Check, c, mode)
		}
		if !strings.Contains(out, c.Check) {
			t.Errorf("show does not list %s", c.Check)
		}
	}
}

// A managed config that does not parse locks everything at its strictest;
// show says so and names the file, and set refuses to loosen.
func TestSafetySettingsBrokenManagedConfigLocksStrictest(t *testing.T) {
	home := safetySettingsHome(t)
	path := filepath.Join(t.TempDir(), "managed.json")
	if err := os.WriteFile(path, []byte(`{"safety":`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, path)
	_, out, _ := safetySettingsRun(t, home, "show")
	if !strings.Contains(out, "Preset: lockdown (managed lock)") || !strings.Contains(out, path) || !strings.Contains(out, "cannot be read") {
		t.Fatalf("show:\n%s", out)
	}
	code, _, errOut := safetySettingsRun(t, home, "set", "personal_data", "off")
	if code != exitError || !strings.Contains(errOut, "locked to enforce by the managed config") {
		t.Fatalf("set: exit %d, stderr %q", code, errOut)
	}
}

// saveSealedSafety writes f as `openbox safety set` leaves it once the
// developer confirmed it: every value that lowers protection sealed.
func saveSealedSafety(dir string, f settings.File) error {
	defer confirmedCommand()()
	return settings.SaveConfirmed(dir, f, settingstest.Keys(f))
}

// warnedCheck is an evaluated check the default preset runs at monitor
// (Warn): turning it off lowers protection.
func warnedCheck(t *testing.T) string {
	t.Helper()
	cat, err := builtin.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range cat.Checks {
		if cat.Default(ch.ID, settings.DefaultPreset) == settings.Monitor {
			return ch.ID
		}
	}
	t.Fatal("no evaluated check warns by default")
	return ""
}

// The reviewer's probe: a check turned off by writing settings.json by hand
// stays at its preset's monitor, and show and doctor name the ignored value and the command
// that sets it with the confirmation.
func TestSafetyHandWrittenCheckOffIsIgnoredAndNamed(t *testing.T) {
	home := safetySettingsHome(t)
	check := warnedCheck(t)
	path := filepath.Join(store.Dir(home), settings.FileName)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"checks":{"`+check+`":"off"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := safetySettingsResolve(t, home); s.Mode(check) != settings.Monitor {
		t.Fatalf("a hand-written off took effect: %s = %s", check, s.Mode(check))
	}
	fix := "openbox safety set " + check + " off"
	_, out, _ := safetySettingsRun(t, home, "show")
	if !strings.Contains(out, "checks."+check+"=off ignored") || !strings.Contains(out, fix) {
		t.Fatalf("show does not name the ignored value:\n%s", out)
	}
	a, dout, _ := testApp(nil)
	a.reportLoosening()
	a.reportStandaloneSafety(store.Dir(home))
	if d := dout.String(); strings.Count(d, "checks."+check+"=off ignored") != 2 || !strings.Contains(d, fix) {
		t.Fatalf("doctor does not name the ignored value in loosening and the safety section:\n%s", d)
	}

	// Re-set through the CLI with the confirmation, it counts and the note
	// goes.
	asked := fakeConfirm(t, nil)
	if code, _, errOut := safetySettingsRun(t, home, "set", check, "off"); code != exitOK {
		t.Fatalf("set: exit %d, %s", code, errOut)
	}
	if s := safetySettingsResolve(t, home); s.Mode(check) != settings.Off || len(s.Unsealed) != 0 || len(*asked) != 1 {
		t.Fatalf("after set: %s = %s, unsealed %v, prompts %q", check, s.Mode(check), s.Unsealed, *asked)
	}
}

// `openbox safety set` seals the lowering value only after the confirmation:
// declined, nothing is written; confirmed, it is sealed and in force.
func TestSafetySetLoweringIsSealedOnlyWhenConfirmed(t *testing.T) {
	home := safetySettingsHome(t)
	check := warnedCheck(t)
	path := filepath.Join(store.Dir(home), settings.FileName)
	declined := fakeConfirm(t, errNotConfirmed)
	for _, args := range [][]string{{"set", check, "off"}, {"set", "earned", "off"}, {"set", "enabled", "off"}, {"preset", "relaxed"}} {
		if code, _, errOut := safetySettingsRun(t, home, args...); code == exitOK || !strings.Contains(errOut, "not confirmed") {
			t.Fatalf("%v declined: exit %d, %s", args, code, errOut)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) || len(*declined) != 4 {
		t.Fatalf("a declined change wrote %s (%v) or skipped the prompt (%q)", path, err, *declined)
	}

	fakeConfirm(t, nil)
	for _, args := range [][]string{{"set", check, "off"}, {"set", "earned", "off"}, {"preset", "relaxed"}} {
		if code, _, errOut := safetySettingsRun(t, home, args...); code != exitOK {
			t.Fatalf("%v: exit %d, %s", args, code, errOut)
		}
	}
	f, err := settings.Load(store.Dir(home))
	if err != nil {
		t.Fatal(err)
	}
	if f.Seals[settings.KeyEarned] == "" || f.Seals[settings.KeyPreset] == "" {
		t.Fatalf("settings.json seals = %v", f.Seals)
	}
	if s := safetySettingsResolve(t, home); !s.EarnedOff || s.Preset != "relaxed" || s.PresetSource != settings.SourceFile || len(s.Unsealed) != 0 {
		t.Fatalf("sealed: earned off %v, preset %s (%s), unsealed %v", s.EarnedOff, s.Preset, s.PresetSource, s.Unsealed)
	}
	if code, _, errOut := safetySettingsRun(t, home, "set", "enabled", "off"); code != exitOK {
		t.Fatalf("enabled off: exit %d, %s", code, errOut)
	}
	if s := safetySettingsResolve(t, home); s.Enabled {
		t.Fatal("a confirmed safety off is not in force")
	}

	// Raising needs no prompt and no seal.
	none := fakeConfirm(t, errNotConfirmed)
	for _, args := range [][]string{{"set", "enabled", "on"}, {"set", "earned", "on"}, {"preset", "lockdown"}} {
		if code, _, errOut := safetySettingsRun(t, home, args...); code != exitOK {
			t.Fatalf("%v: exit %d, %s", args, code, errOut)
		}
	}
	if len(*none) != 0 {
		t.Fatalf("raising asked: %q", *none)
	}
	if f, _ := settings.Load(store.Dir(home)); len(f.Seals) != 0 {
		t.Fatalf("raised values kept seals: %v", f.Seals)
	}
}

// A sealed value copied to another key, or edited, is ignored.
func TestSafetySealedValueMovedOrEditedIsIgnored(t *testing.T) {
	home := safetySettingsHome(t)
	dir := store.Dir(home)
	// Under Lockdown monitor is a lowering, so it is sealed.
	fakeConfirm(t, nil)
	if code, _, errOut := safetySettingsRun(t, home, "preset", "lockdown"); code != exitOK {
		t.Fatalf("preset: exit %d, %s", code, errOut)
	}
	a, b := builtin.CheckThreatInPrompt, builtin.CheckSelfProtection
	if code, _, errOut := safetySettingsRun(t, home, "set", a, "monitor"); code != exitOK {
		t.Fatalf("set: exit %d, %s", code, errOut)
	}
	if s := safetySettingsResolve(t, home); s.Mode(a) != settings.Monitor || s.CheckSources[a] != settings.SourceFile || len(s.Unsealed) != 0 {
		t.Fatalf("sealed %s = %s (%s)", a, s.Mode(a), s.CheckSources[a])
	}
	f, err := settings.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	sig := f.Seals[settings.CheckKey(a)]
	f.Checks[a] = settings.Off // edited after sealing
	f.Checks[b] = settings.Monitor
	f.Seals[settings.CheckKey(b)] = sig // copied to another key
	if err := settings.Save(dir, f); err != nil {
		t.Fatal(err)
	}
	s := safetySettingsResolve(t, home)
	if s.CheckSources[a] != settings.SourcePreset || s.CheckSources[b] != settings.SourcePreset || len(s.Unsealed) != 2 {
		t.Fatalf("edited or moved seals counted: %s = %s, %s = %s, unsealed %+v", a, s.Mode(a), b, s.Mode(b), s.Unsealed)
	}
}

// `config set` seals the safety values it lowers with its one confirmation.
func TestConfigSetSealsLoweringSafetyValues(t *testing.T) {
	home := safetySettingsHome(t)
	check := warnedCheck(t)
	fakeConfirm(t, nil)
	if code, _, errb := configRun(t, `{"changes":{"safety.preset":"relaxed","safety.checks.`+check+`":"off"}}`, "set", "--json"); code != exitOK {
		t.Fatalf("config set: exit %d, %s", code, errb)
	}
	s := safetySettingsResolve(t, home)
	if s.Preset != "relaxed" || s.Mode(check) != settings.Off || len(s.Unsealed) != 0 {
		t.Fatalf("config set: preset %s, %s %s, unsealed %v", s.Preset, check, s.Mode(check), s.Unsealed)
	}
}
