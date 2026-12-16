package laneservice

import (
	"path/filepath"
	"testing"
)

func TestLMSSpec_LaunchdPlist(t *testing.T) {
	home := t.TempDir()
	spec := LegacyLMS()
	if spec.Label != "ai.openbox.lms" {
		t.Fatalf("label = %q", spec.Label)
	}
	if got := spec.LaunchdPath(home); got != filepath.Join(home, "Library", "LaunchAgents", "ai.openbox.lms.plist") {
		t.Errorf("LaunchdPath = %q", got)
	}
}
