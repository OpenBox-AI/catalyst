//go:build unix

package git

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSetupHooksRepairsOwnerWithoutExecutePermission(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can execute using another permission class")
	}
	r := newSetupRepo(t)
	cfg := HookConfig{Command: hookBin}
	installed, err := r.g.SetupHooks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(installed.HooksDir, "prepare-commit-msg")
	if err := os.Chmod(path, 0o641); err != nil {
		t.Fatal(err)
	}
	status, err := r.g.InspectHooks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	requireHookStates(t, status, false, true, "repair", "ready")
	status, err = r.g.SetupHooks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	requireHookStates(t, status, true, false, "ready", "ready")
}
