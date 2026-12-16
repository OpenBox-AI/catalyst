// Package settingstest writes safety settings the way the CLI leaves them
// once the developer confirmed them: every value that lowers protection
// sealed with the tests' approval key. A test that needs a check off, a lower
// preset or safety off uses it instead of writing settings.json by hand,
// which the resolver ignores. Nothing outside tests may import it.
package settingstest

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// Save writes f to the safety directory dir with every value it sets sealed,
// under the tests' signer and a confirmer that answers yes, both put back
// when the test ends.
func Save(t testing.TB, dir string, f settings.File) {
	t.Helper()
	t.Cleanup(approvalsigtest.Use())
	approvalsigtest.Confirmed(t, false)
	useGenerations(t)
	if err := settings.SaveConfirmed(dir, f, Keys(f)); err != nil {
		t.Fatalf("sealed safety settings: %v", err)
	}
}

// Keys is every key f sets, as settings.SaveConfirmed names them.
func Keys(f settings.File) []string {
	var keys []string
	if f.Enabled != nil {
		keys = append(keys, settings.KeyEnabled)
	}
	if f.Preset != "" {
		keys = append(keys, settings.KeyPreset)
	}
	if f.Earned != nil {
		keys = append(keys, settings.KeyEarned)
	}
	if f.ProxySecretEnforce != nil {
		keys = append(keys, settings.KeyProxySecretEnforce)
	}
	for id := range f.Checks {
		keys = append(keys, settings.CheckKey(id))
	}
	return keys
}

// generations is each test's seal generation store, so a test's seals never
// reach the OpenBox home of the account running the tests.
var generations sync.Map // testing.TB -> struct{}

// useGenerations installs, once per test, a generation store in a file of
// the test's own temporary folder, put back when the test ends.
func useGenerations(t testing.TB) {
	if _, loaded := generations.LoadOrStore(t, struct{}{}); loaded {
		return
	}
	path := filepath.Join(t.TempDir(), weakening.FileName)
	restore := weakening.SetStore(weakening.FileStore{Path: func() (string, error) { return path, nil }})
	t.Cleanup(func() {
		restore()
		generations.Delete(t)
	})
}
