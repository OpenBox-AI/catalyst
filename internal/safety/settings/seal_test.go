package settings

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

// writeSealed writes the settings file text with every value it sets sealed,
// as the CLI leaves a value the developer confirmed.
func writeSealed(t *testing.T, dir, text string) {
	t.Helper()
	var f File
	if err := json.Unmarshal([]byte(text), &f); err != nil {
		t.Fatal(err)
	}
	approvalsigtest.Confirmed(t, false)
	if err := SaveConfirmed(dir, f, allKeys(f)); err != nil {
		t.Fatal(err)
	}
}

// allKeys is every key f sets.
func allKeys(f File) []string {
	var keys []string
	for k := range f.values() {
		keys = append(keys, k)
	}
	return keys
}

func notesName(t *testing.T, s Settings, want ...string) {
	t.Helper()
	notes := strings.Join(s.Ignored, "\n")
	for _, w := range want {
		if !strings.Contains(notes, w) {
			t.Errorf("notes %q do not name %q", s.Ignored, w)
		}
	}
}

// The reviewer's probe: a check turned off by writing settings.json by hand
// stays at its preset's monitor, and the note names the value and the command
// that sets it properly.
func TestHandWrittenCheckOffIsIgnored(t *testing.T) {
	dir, check := t.TempDir(), checkAt(t, Monitor)
	writeFile(t, dir, `{"checks":{"`+check+`":"off"}}`)
	s := mustResolve(t, dir, layers{})
	if s.Mode(check) != Monitor || s.CheckSources[check] != SourcePreset {
		t.Fatalf("%s = %s (%s), want the preset's monitor", check, s.Mode(check), s.CheckSources[check])
	}
	if len(s.Unsealed) != 1 || s.Unsealed[0].Key != CheckKey(check) || s.Unsealed[0].Value != Off || s.Unsealed[0].Kept != Monitor {
		t.Fatalf("Unsealed = %+v", s.Unsealed)
	}
	notesName(t, s, "checks."+check+"=off ignored", "openbox safety set "+check+" off")
}

// Every developer-owned value that lowers protection is ignored unsealed:
// safety off, a lower preset, the measured layer off, the proxy's secret hold
// off below a managed default, and dev.json's single-key form.
func TestHandWrittenLoweringValuesAreIgnored(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `{"enabled":false,"preset":"relaxed","earned":false,"proxy_secret_enforce":false}`)
	s := mustResolve(t, dir, layers{managed: `{"safety":{"proxy_secret_enforce":true}}`})
	if !s.Enabled || s.EnabledSource != SourceDefault || s.Preset != DefaultPreset || s.PresetSource != SourceDefault || s.EarnedOff || !s.ProxySecretEnforce {
		t.Fatalf("settings = %+v, want every lowering value ignored", s)
	}
	notesName(t, s, "enabled=false", "openbox safety set enabled off", "preset=relaxed", "openbox safety preset relaxed",
		"earned=false", "openbox safety set earned off", "proxy_secret_enforce=false")

	for _, user := range []string{Off, "relaxed"} {
		s := mustResolve(t, t.TempDir(), layers{devUser: user})
		if !s.Enabled || s.Preset != DefaultPreset || s.PresetSource != SourceDefault {
			t.Fatalf("dev.json safety_preset %s by hand: %+v", user, s)
		}
		notesName(t, s, "dev.json safety_preset="+user)
	}
	// Raising is the developer's to do without a seal.
	if s := mustResolve(t, t.TempDir(), layers{devUser: "lockdown"}); s.Preset != "lockdown" || len(s.Unsealed) != 0 {
		t.Fatalf("dev.json lockdown: %+v", s)
	}
}

// Sealed values count; the same file with any of them unsealed does not.
func TestSealedLoweringValuesCount(t *testing.T) {
	dir, check := t.TempDir(), checkAt(t, Monitor)
	writeSealed(t, dir, `{"enabled":true,"preset":"relaxed","earned":false,"checks":{"`+check+`":"off"}}`)
	s := mustResolve(t, dir, layers{})
	if s.Preset != "relaxed" || s.PresetSource != SourceFile || !s.EarnedOff || s.Mode(check) != Off || len(s.Unsealed) != 0 {
		t.Fatalf("sealed settings = %+v", s)
	}
	off := t.TempDir()
	writeSealed(t, off, `{"enabled":false}`)
	if s := mustResolve(t, off, layers{}); s.Enabled || s.EnabledSource != SourceFile {
		t.Fatalf("sealed enabled false: %+v", s)
	}
}

// A seal binds the key, the value and the file: one moved to another check,
// a value edited after sealing, or a sealed file copied to another home is
// ignored.
func TestSealIsBoundToKeyValueAndFile(t *testing.T) {
	cat := catalogue(t)
	var a, b string
	for _, ch := range cat.Checks {
		if cat.Default(ch.ID, DefaultPreset) != Monitor {
			continue
		}
		if a == "" {
			a = ch.ID
		} else if b == "" {
			b = ch.ID
		}
	}
	if b == "" {
		t.Skip("the catalogue has fewer than two monitor checks")
	}
	dir := t.TempDir()
	writeSealed(t, dir, `{"checks":{"`+a+`":"off"}}`)
	f, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	sig := f.Seals[CheckKey(a)]

	moved := t.TempDir()
	if err := Save(moved, File{Checks: map[string]string{b: Off}, Seals: map[string]string{CheckKey(b): sig}}); err != nil {
		t.Fatal(err)
	}
	if s := mustResolve(t, moved, layers{}); s.Mode(b) != Monitor {
		t.Fatalf("a seal moved to %s turned it %s", b, s.Mode(b))
	}

	// Under Lockdown monitor is itself a lowering, sealed; edited to off it
	// is not the sealed value.
	edited := t.TempDir()
	writeSealed(t, edited, `{"preset":"lockdown","checks":{"`+a+`":"monitor"}}`)
	g, _ := Load(edited)
	g.Checks[a] = Off
	if err := Save(edited, g); err != nil {
		t.Fatal(err)
	}
	if s := mustResolve(t, edited, layers{}); s.Mode(a) != Enforce || s.Preset != "lockdown" {
		t.Fatalf("an edited sealed value counted: %s = %s", a, s.Mode(a))
	}

	copied := t.TempDir()
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	writeFile(t, copied, string(raw))
	if s := mustResolve(t, copied, layers{}); s.Mode(a) != Monitor {
		t.Fatalf("a sealed file copied to another directory counted: %s = %s", a, s.Mode(a))
	}

	// Without the approval key nothing verifies: the stricter value holds.
	restore := approvalsigtest.Unavailable()
	defer restore()
	if s := mustResolve(t, dir, layers{}); s.Mode(a) != Monitor {
		t.Fatalf("with the key unreachable %s = %s", a, s.Mode(a))
	}
}

// Raising protection by hand needs no seal: a monitor check set to enforce,
// a higher preset, safety on.
func TestHandWrittenRaisingValuesCount(t *testing.T) {
	dir, check := t.TempDir(), checkAt(t, Monitor)
	writeFile(t, dir, `{"enabled":true,"preset":"lockdown","checks":{"`+check+`":"enforce"}}`)
	s := mustResolve(t, dir, layers{})
	if !s.Enabled || s.Preset != "lockdown" || s.Mode(check) != Enforce || s.CheckSources[check] != SourceFile || len(s.Unsealed) != 0 {
		t.Fatalf("raising by hand: %+v", s)
	}
	// A value equal to the managed default the administrator chose is not
	// lower than it.
	dir = t.TempDir()
	writeFile(t, dir, `{"checks":{"`+check+`":"off"}}`)
	s = mustResolve(t, dir, layers{managed: `{"safety":{"checks":{"` + check + `":"off"}}}`})
	if s.Mode(check) != Off || s.CheckSources[check] != SourceFile || len(s.Unsealed) != 0 {
		t.Fatalf("a file value equal to the managed default: %s (%s), %+v", s.Mode(check), s.CheckSources[check], s.Unsealed)
	}
}

// A managed value or lock is the administrator's: it lowers protection with
// no seal.
func TestManagedLoweringNeedsNoSeal(t *testing.T) {
	check := checkAt(t, Monitor)
	s := mustResolve(t, t.TempDir(), layers{managed: `{"safety":{"enabled":false,"preset":"relaxed","checks":{"` + check + `":"off"},"locked":["` + check + `"]}}`})
	if s.Enabled || s.EnabledSource != SourceManagedDefault || s.Preset != "relaxed" || s.Mode(check) != Off || s.CheckSources[check] != SourceManaged || len(s.Unsealed) != 0 {
		t.Fatalf("managed lowering: %+v", s)
	}
}

// SaveConfirmed seals only with the confirmation, seals only the keys the
// caller sets, and drops a seal a raised value no longer needs.
func TestSaveConfirmedSealsWhatTheCallerSets(t *testing.T) {
	t.Setenv("OPENBOX_MANAGED_CONFIG", filepath.Join(t.TempDir(), "none.json"))
	dir, check := t.TempDir(), checkAt(t, Monitor)
	f := File{Version: FileVersion, Checks: map[string]string{check: Off}}
	err := SaveConfirmed(dir, f, []string{CheckKey(check)})
	if !errors.Is(err, approvalsig.ErrNeedsConfirmation) {
		t.Fatalf("SaveConfirmed with no confirmer = %v, want ErrNeedsConfirmation", err)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); !os.IsNotExist(err) {
		t.Fatalf("an unconfirmed lowering was written: %v", err)
	}
	need, err := NeedsConfirmation(dir, f, []string{CheckKey(check)})
	if err != nil || len(need) != 1 || need[0].Summary() != "Turn check "+check+" off" {
		t.Fatalf("NeedsConfirmation = %+v, %v", need, err)
	}

	declined := approvalsigtest.Confirmed(t, true)
	if err := SaveConfirmed(dir, f, []string{CheckKey(check)}); err == nil {
		t.Fatal("a declined confirmation wrote the change")
	}
	if len(declined.Seen()) != 1 || !strings.Contains(declined.Seen()[0], "Turn check "+check+" off") {
		t.Fatalf("asked %q", declined.Seen())
	}

	approvalsigtest.Confirmed(t, false)
	if err := SaveConfirmed(dir, f, []string{CheckKey(check)}); err != nil {
		t.Fatal(err)
	}
	s, err := Resolve(dir)
	if err != nil || s.Mode(check) != Off {
		t.Fatalf("a confirmed lowering: %s, %v", s.Mode(check), err)
	}

	// A hand-written lowering of another key is not sealed by a write that
	// sets something else.
	other := otherCheckAt(t, Monitor, check)
	g, _ := Load(dir)
	g.Preset = "relaxed"
	g.Checks[other] = Enforce
	if err := SaveConfirmed(dir, g, []string{CheckKey(other)}); err != nil {
		t.Fatal(err)
	}
	if s, _ := Resolve(dir); s.Preset != DefaultPreset || s.Mode(check) != Off || s.Mode(other) != Enforce {
		t.Fatalf("after setting %s: preset %s, %s %s", other, s.Preset, check, s.Mode(check))
	}

	// Raising a sealed value to what the preset gives does not ask, and
	// drops the seal it no longer needs.
	approvalsigtest.Confirmed(t, true)
	h, _ := Load(dir)
	h.Checks[check] = Monitor
	if err := SaveConfirmed(dir, h, []string{CheckKey(check)}); err != nil {
		t.Fatalf("raising a sealed value asked again: %v", err)
	}
	if s, _ := Resolve(dir); s.Mode(check) != Monitor {
		t.Fatalf("raised to monitor: %s", s.Mode(check))
	}
	if h, _ = Load(dir); h.Seals[CheckKey(check)] != "" {
		t.Fatalf("a value that lowers nothing kept its seal: %v", h.Seals)
	}
}

// A raise written by hand does not advance the key's generation, so the
// earlier confirmed lowering stays valid: a copy of the earlier file written
// back lowers the check again. A raise through the CLI advances it. The
// resolver cannot tell the first from a replay, but RaisedOverSeal names the
// raised value whose lower seal is still in the file.
func TestARaiseByHandLeavesTheConfirmedLoweringValid(t *testing.T) {
	dir, check := t.TempDir(), checkAt(t, Monitor)
	writeSealed(t, dir, `{"checks":{"`+check+`":"off"}}`)
	if got := RaisedOverSeal(dir); len(got) != 0 {
		t.Fatalf("a value still at its sealed lowering was named: %q", got)
	}
	earlier, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}

	f, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.Checks[check] = Enforce
	if err := Save(dir, f); err != nil {
		t.Fatal(err)
	}
	got := RaisedOverSeal(dir)
	if len(got) != 1 || !strings.Contains(got[0], "checks."+check+"=enforce was raised by hand") ||
		!strings.Contains(got[0], "checks."+check+"=off") || !strings.Contains(got[0], "`openbox safety set "+check+" enforce`") {
		t.Fatalf("RaisedOverSeal = %q", got)
	}
	// The limit the line is about: the earlier file, written back, counts.
	if err := os.WriteFile(filepath.Join(dir, FileName), earlier, 0o600); err != nil {
		t.Fatal(err)
	}
	if s := mustResolve(t, dir, layers{}); s.Mode(check) != Off {
		t.Fatalf("the earlier sealed file written back after a hand raise gives %s, want the sealed off", s.Mode(check))
	}

	// The CLI raise advances the generation: nothing is named, and the
	// earlier file no longer counts.
	f.Checks[check] = Enforce
	approvalsigtest.Confirmed(t, false)
	if err := SaveConfirmed(dir, f, []string{CheckKey(check)}); err != nil {
		t.Fatal(err)
	}
	if got := RaisedOverSeal(dir); len(got) != 0 {
		t.Fatalf("a raise through the CLI is still named: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), earlier, 0o600); err != nil {
		t.Fatal(err)
	}
	if s := mustResolve(t, dir, layers{}); s.Mode(check) != Monitor || s.CheckSources[check] != SourcePreset {
		t.Fatalf("the earlier file written back after a CLI raise gives %s, want the preset's monitor", s.Mode(check))
	}
}
