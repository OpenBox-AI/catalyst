package claudecode

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// ManagedHooksFixture is the managed settings file the installer writes for
// the engine below, shared with internal/lms, whose Claude checker must admit
// exactly these hooks. lms may not import this adapter (internal/depguard), so
// the two sides meet in this file: this test pins the installer to it, and
// lms's TestCheckerAdmitsTheInstallersManagedHooks reads it.
// OPENBOX_UPDATE_GOLDENS=1 rewrites it.
func TestManagedHooksFixtureMatchesTheInstaller(t *testing.T) {
	const engine = "/Library/Application Support/OpenBox/bin/openbox"
	got, _, err := MergeManagedHooks([]byte(`{"permissions":{"deny":["Read(./.env)"]}}`), engine)
	if err != nil {
		t.Fatal(err)
	}
	// Anchored to this file, not the working directory a TestMain may change.
	_, self, _, _ := runtime.Caller(0)
	path := filepath.Join(filepath.Dir(self), "..", "..", "lms", "testdata", "claude-managed-settings.json")
	if os.Getenv("OPENBOX_UPDATE_GOLDENS") == "1" {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s (run with OPENBOX_UPDATE_GOLDENS=1 to create it): %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("the installer's managed hooks changed; rerun with OPENBOX_UPDATE_GOLDENS=1 and check lms still admits them\n--- got\n%s\n--- %s\n%s", got, path, want)
	}
}
