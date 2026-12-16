package lms_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// The checker admits exactly the hooks the installer writes: if either side
// changes the managed command, a Claude checker would refuse to run once
// OpenBox protects Claude Code. lms may not import the Claude Code adapter
// (internal/depguard), so the installer's output is the fixture its own
// TestManagedHooksFixtureMatchesTheInstaller pins.
func TestCheckerAdmitsTheInstallersManagedHooks(t *testing.T) {
	const engine = "/Library/Application Support/OpenBox/bin/openbox"
	doc, err := os.ReadFile(filepath.Join("testdata", "claude-managed-settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := lms.ValidateClaudePolicyWith(doc, engine, func() bool { return true }); err != nil {
		t.Fatalf("the installer's managed hooks are refused: %v\n%s", err, doc)
	}
	if err := lms.ValidateClaudePolicyWith(doc, "/opt/other/openbox", func() bool { return true }); !lms.IsManagedClaudePolicy(err) {
		t.Fatalf("hooks at another engine must refuse: %v", err)
	}
}
