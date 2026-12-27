package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
)

// elevateInProcessForTest stands in for sudo and UAC: it loads the plan the
// way the developer's own process does and applies it here. The ownership
// checks run against the test user (adminOwner is widened in the Unix test
// setup), so the plan, the engine and the managed files are still checked.
func elevateInProcessForTest(a *app, plan activation.AdminPlanRef) (elevation, string) {
	ap, err := activation.LoadOwnAdminPlan(plan.Path, a.homeDir())
	if err == nil {
		err = ap.CheckRef(plan)
	}
	if err != nil {
		return elevationFailed, err.Error()
	}
	if err := applyHooksPlan(ap, func(activation.AdminOpResult) {}); err != nil {
		return elevationFailed, err.Error()
	}
	return elevationApplied, ""
}

// isolateManaged points every administrator-owned hooks location under a
// fresh directory for one test, and returns Claude Code's managed file there.
func isolateManaged(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved // the scanner refuses a path through a link (/var on macOS)
	}
	t.Cleanup(devconfig.SetManagedRootForTest(filepath.Join(root, "system")))
	// A fresh machine: no approval key in the store, none pinned.
	withKeyStore(t)
	return devconfig.ManagedHooksFileHere("claude-code").Path
}

// writeManagedForTest writes a managed file as an administrator would.
func writeManagedForTest(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
}

// standInEngine gives the install an engine named openbox to copy into the
// administrator-owned location: the test binary, which it would otherwise
// copy, is not.
func standInEngine(path string) {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	engineSourceFn = func() (string, error) { return path, nil }
}

// writeAdminEngineForTest places an engine at the administrator-owned
// location as an install would, and returns its path.
func writeAdminEngineForTest(t *testing.T) string {
	t.Helper()
	path := devconfig.AdminEnginePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// withEngineSource stands in source for the engine one test's install
// copies.
func withEngineSource(t *testing.T, source string) {
	t.Helper()
	prev := engineSourceFn
	engineSourceFn = func() (string, error) { return source, nil }
	t.Cleanup(func() { engineSourceFn = prev })
}
