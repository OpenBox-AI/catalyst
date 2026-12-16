package settings

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// memStore is a generation store the agent cannot reach, as the Keychain
// item or the Windows service is.
type memStore struct {
	doc  weakening.Doc
	fail error
	// advFail fails advances only: the store reads, and cannot be written.
	advFail error
}

func (m *memStore) Read() (weakening.Doc, error) {
	if m.fail != nil {
		return nil, m.fail
	}
	out := weakening.Doc{}
	for k, v := range m.doc {
		g := weakening.Generations{Epoch: v.Epoch, Gens: map[string]uint64{}}
		for kk, n := range v.Gens {
			g.Gens[kk] = n
		}
		out[k] = g
	}
	return out, nil
}

func (m *memStore) Advance(scope string, keys []string) (weakening.Doc, error) {
	if m.fail != nil {
		return nil, m.fail
	}
	if m.advFail != nil {
		return nil, m.advFail
	}
	if m.doc == nil {
		m.doc = weakening.Doc{}
	}
	if err := m.doc.Advance(scope, keys); err != nil {
		return nil, err
	}
	return m.Read()
}

func useMemStore(t *testing.T) *memStore {
	t.Helper()
	m := &memStore{}
	t.Cleanup(weakening.SetStore(m))
	return m
}

func readSettings(t *testing.T, dir string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// The reviewer's probe: a copy of settings.json taken while a lowering value
// was sealed, written back after the developer raised it through the CLI,
// leaves the stricter value in force, for every key that can lower
// protection; and the same copy counts before the raise.
func TestReplayedSealAfterRaiseIsIgnored(t *testing.T) {
	managed := filepath.Join(t.TempDir(), "managed.json")
	if err := os.WriteFile(managed, []byte(`{"safety":{"proxy_secret_enforce":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, managed)
	check := checkAt(t, Monitor)
	f, tr := false, true
	cases := []struct {
		name        string
		lower, rise File
		key         string
		lowered     func(Settings) bool
	}{
		{"check", File{Checks: map[string]string{check: Off}}, File{Checks: map[string]string{check: Enforce}}, CheckKey(check),
			func(s Settings) bool { return s.Mode(check) == Off }},
		{"preset", File{Preset: "relaxed"}, File{Preset: "lockdown"}, KeyPreset,
			func(s Settings) bool { return s.Preset == "relaxed" }},
		{"enabled", File{Enabled: &f}, File{Enabled: &tr}, KeyEnabled,
			func(s Settings) bool { return !s.Enabled }},
		{"earned", File{Earned: &f}, File{Earned: &tr}, KeyEarned,
			func(s Settings) bool { return s.EarnedOff }},
		{"agent_decides_ask", File{AgentDecidesAsk: &tr}, File{AgentDecidesAsk: &f}, KeyAgentDecidesAsk,
			Settings.RuntimeATRModelDecisionsEnabled},
		{"proxy_secret_enforce", File{ProxySecretEnforce: &f}, File{ProxySecretEnforce: &tr}, KeyProxySecretEnforce,
			func(s Settings) bool { return !s.ProxySecretEnforce }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			useMemStore(t)
			dir := t.TempDir()
			approvalsigtest.Confirmed(t, false)
			if err := SaveConfirmed(dir, c.lower, []string{c.key}); err != nil {
				t.Fatal(err)
			}
			s, _ := Resolve(dir)
			if !c.lowered(s) {
				t.Fatalf("the confirmed lowering does not count: %+v", s)
			}
			copyRaw := readSettings(t, dir)

			// The copy is replayed before any raise: it is the same state.
			writeFile(t, dir, string(copyRaw))
			if s, _ := Resolve(dir); !c.lowered(s) {
				t.Fatal("the current sealed file, written again, stopped counting")
			}

			if err := SaveConfirmed(dir, c.rise, []string{c.key}); err != nil {
				t.Fatal(err)
			}
			writeFile(t, dir, string(copyRaw))
			s, _ = Resolve(dir)
			if c.lowered(s) {
				t.Fatalf("an old sealed copy written back after the raise counted: %+v", s)
			}
			if len(s.Unsealed) != 1 || s.Unsealed[0].Key != c.key {
				t.Fatalf("Unsealed = %+v, want %s named", s.Unsealed, c.key)
			}
		})
	}
}

// Moving a sealed value to a stricter one without asking (a check from off
// to monitor) advances its generation too: the off copy no longer counts.
func TestResealAdvancesTheGeneration(t *testing.T) {
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "none.json"))
	useMemStore(t)
	dir, check := t.TempDir(), checkAt(t, Monitor)
	approvalsigtest.Confirmed(t, false)
	if err := SaveConfirmed(dir, File{Checks: map[string]string{check: Off}}, []string{CheckKey(check)}); err != nil {
		t.Fatal(err)
	}
	offCopy := readSettings(t, dir)
	asked := approvalsigtest.Confirmed(t, true) // a reseal must not ask
	if err := SaveConfirmed(dir, File{Checks: map[string]string{check: Monitor}}, []string{CheckKey(check)}); err != nil {
		t.Fatalf("reseal to the stricter monitor: %v", err)
	}
	if len(asked.Seen()) != 0 {
		t.Fatalf("a stricter value asked: %q", asked.Seen())
	}
	if s, _ := Resolve(dir); s.Mode(check) != Monitor || s.CheckSources[check] != SourceFile {
		t.Fatalf("resealed monitor: %s (%s)", s.Mode(check), s.CheckSources[check])
	}
	writeFile(t, dir, string(offCopy))
	if s, _ := Resolve(dir); s.Mode(check) != Monitor || s.CheckSources[check] != SourcePreset {
		t.Fatalf("the off copy counted after the reseal: %s", s.Mode(check))
	}
}

// A preset change clears every per-check value; a check's earlier off seal
// is withdrawn with it.
func TestPresetChangeWithdrawsClearedCheckSeals(t *testing.T) {
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "none.json"))
	useMemStore(t)
	dir, check := t.TempDir(), checkAt(t, Monitor)
	approvalsigtest.Confirmed(t, false)
	if err := SaveConfirmed(dir, File{Checks: map[string]string{check: Off}}, []string{CheckKey(check)}); err != nil {
		t.Fatal(err)
	}
	offCopy := readSettings(t, dir)
	if err := SaveConfirmed(dir, File{Preset: DefaultPreset}, []string{KeyPreset}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, string(offCopy))
	if s, _ := Resolve(dir); s.Mode(check) != Monitor {
		t.Fatalf("a cleared check's seal counted after the preset change: %s", s.Mode(check))
	}
}

// A store that cannot be read fails every seal: the stricter values stand
// and the note says why. A store that lost its state (deleted, recreated)
// has a new epoch, so no earlier seal counts either.
func TestUnreadableOrResetStoreFailsClosed(t *testing.T) {
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "none.json"))
	m := useMemStore(t)
	dir, check := t.TempDir(), checkAt(t, Monitor)
	approvalsigtest.Confirmed(t, false)
	if err := SaveConfirmed(dir, File{Checks: map[string]string{check: Off}}, []string{CheckKey(check)}); err != nil {
		t.Fatal(err)
	}
	m.fail = errors.New("keychain locked")
	s, _ := Resolve(dir)
	if s.Mode(check) != Monitor {
		t.Fatalf("with the store unreadable %s = %s", check, s.Mode(check))
	}
	if !strings.Contains(strings.Join(s.Ignored, "\n"), "keychain locked") {
		t.Fatalf("notes %q do not say the store is unreadable", s.Ignored)
	}
	// A raise is refused too, and nothing is written: it would leave the seal
	// of the earlier lowering valid, which is not a raise.
	before, _ := Load(dir)
	if err := SaveConfirmed(dir, File{Checks: map[string]string{check: Enforce}}, []string{CheckKey(check)}); err == nil {
		t.Fatal("a raise with the store down was reported as made")
	}
	if f, _ := Load(dir); f.Checks[check] != before.Checks[check] {
		t.Fatalf("a refused raise changed the file: %+v -> %+v", before, f)
	}
	// A lowering is refused.
	if err := SaveConfirmed(dir, File{Checks: map[string]string{check: Off}}, []string{CheckKey(check)}); err == nil {
		t.Fatal("a lowering with the store down was accepted")
	}

	m.fail = nil
	if err := SaveConfirmed(dir, File{Checks: map[string]string{check: Off}}, []string{CheckKey(check)}); err != nil {
		t.Fatal(err)
	}
	m.doc = nil // the store's state is gone
	if s, _ := Resolve(dir); s.Mode(check) != Monitor {
		t.Fatalf("a seal counted after the store was reset: %s", s.Mode(check))
	}
	if _, err := m.Advance(sealScope(dir), []string{CheckKey(check)}); err != nil {
		t.Fatal(err)
	}
	if s, _ := Resolve(dir); s.Mode(check) != Monitor {
		t.Fatalf("a seal counted under the store's new epoch: %s", s.Mode(check))
	}
}

// A store that reads and cannot be written (a locked Keychain, a held lock)
// refuses a raise as it refuses a lowering: the earlier lowering is not left
// silently valid by a file that says otherwise. The check stays as the
// developer's confirmed lowering made it, and the refusal says why.
func TestARaiseWhoseGenerationCannotBeAdvancedIsRefusedAndWritesNothing(t *testing.T) {
	m := useMemStore(t)
	check := checkAt(t, Monitor)
	dir := t.TempDir()
	approvalsigtest.Confirmed(t, false)
	if err := SaveConfirmed(dir, File{Checks: map[string]string{check: Off}}, []string{CheckKey(check)}); err != nil {
		t.Fatal(err)
	}
	if s, _ := Resolve(dir); s.Mode(check) != Off {
		t.Fatalf("setup: the confirmed lowering gives %s", s.Mode(check))
	}
	raw := readSettings(t, dir)
	m.advFail = errors.New("the lock cannot be taken")
	err := SaveConfirmed(dir, File{Checks: map[string]string{check: Enforce}}, []string{CheckKey(check)})
	if err == nil || !strings.Contains(err.Error(), "nothing was written") {
		t.Fatalf("a raise with the store unwritable = %v, want a refusal that says nothing was written", err)
	}
	if got := readSettings(t, dir); string(got) != string(raw) {
		t.Fatalf("the refused raise changed settings.json:\n%s\n->\n%s", raw, got)
	}
	m.advFail = nil
	if err := SaveConfirmed(dir, File{Checks: map[string]string{check: Enforce}}, []string{CheckKey(check)}); err != nil {
		t.Fatalf("the raise after the store recovered: %v", err)
	}
	if s, _ := Resolve(dir); s.Mode(check) != Enforce {
		t.Fatalf("after the raise %s = %s", check, s.Mode(check))
	}
}
