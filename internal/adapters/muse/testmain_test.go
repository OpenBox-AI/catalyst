package muse

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

// TestMain is the asserted-hermeticity control: a test that drives a real
// installer at default paths would write the developer's actual
// ~/.config/muse/settings.json and ~/.config/openbox/dev.json.
func TestMain(m *testing.M) {
	sentinel, err := os.MkdirTemp("", "openbox-hermetic-home-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "hermeticity guard: cannot create sentinel dir: %v\n", err)
		os.Exit(1)
	}
	os.Setenv("HOME", sentinel)
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(sentinel, "xdg-config"))
	devconfig.SetManagedRootForTest(filepath.Join(sentinel, "managed"))

	// Approvals are signed; the tests sign with the fixed test key.
	restoreSigner := approvalsigtest.Use()
	// Session scratch folders (storage cleanup) are made in a folder of the
	// run's own, never in the developer's temporary folder.
	scratchDir, err := os.MkdirTemp("", "openbox-test-scratch-")
	if err != nil {
		panic(err)
	}
	os.Setenv("OPENBOX_SCRATCH_DIR", scratchDir)
	// Prompts come from an attended session unless a test says otherwise,
	// whatever shell (often a coding agent's own) runs the suite.
	restoreProbe := hookflow.SetSessionProbeForTest(map[string]string{"CLAUDE_CODE_SESSION_ATTENDED": "1"})
	code := m.Run()
	restoreProbe()
	os.RemoveAll(scratchDir)
	restoreSigner()

	if leaks := filesUnder(sentinel); len(leaks) > 0 {
		fmt.Fprintf(os.Stderr, "HERMETICITY VIOLATION: %d file(s) written under the sentinel HOME; a test escaped its path pinning and would have touched the real home dir:\n", len(leaks))
		for _, l := range leaks {
			fmt.Fprintf(os.Stderr, "  %s\n", l)
		}
		if code == 0 {
			code = 1
		}
	}
	os.RemoveAll(sentinel)
	os.Exit(code)
}

func filesUnder(root string) []string {
	var out []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			out = append(out, fmt.Sprintf("(walk error at %s: %v)", path, err))
			return nil
		}
		if !d.IsDir() {
			rel, rerr := filepath.Rel(root, path)
			if rerr != nil {
				rel = path
			}
			out = append(out, rel)
		}
		return nil
	})
	return out
}

// storageCleanupOff turns storage cleanup off in the test's OpenBox home, for
// a test about what SessionStart writes when it is not there.
func storageCleanupOff(t *testing.T) {
	t.Helper()
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Open(home).SaveConfig(storage.Config{RetentionDays: storage.DefaultRetentionDays}); err != nil {
		t.Fatal(err)
	}
}
