package hookflow

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func TestProtectionAttemptRequiresMatchingFreshHook(t *testing.T) {
	t.Setenv(devconfig.EnvHome, t.TempDir())
	t.Setenv("OPENBOX_PROTECTION_ATTEMPT", "")
	config, err := devconfig.DevConfigPathFor("codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(config), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	attempt, err := StartProtectionAttempt("codex", "bundled", now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(attempt.Workspace) })
	ObserveProtectionStart("codex", attempt.Workspace, "no-marker", now)
	t.Setenv("OPENBOX_PROTECTION_ATTEMPT", attempt.ID)
	ObserveProtectionStart("muse", attempt.Workspace, "wrong-provider", now)
	ObserveProtectionStart("codex", t.TempDir(), "wrong-workspace", now)
	ObserveProtectionStart("codex", attempt.Workspace, "expired", attempt.ExpiresAt)
	t.Setenv("OPENBOX_PROTECTION_ATTEMPT", "another-attempt")
	ObserveProtectionStart("codex", attempt.Workspace, "wrong-attempt", now)
	if _, got, err := ProtectionAttemptResult(attempt.ID, now); err != nil || got != "" {
		t.Fatalf("unrelated input produced status %q (%v)", got, err)
	}

	t.Setenv("OPENBOX_PROTECTION_ATTEMPT", attempt.ID)
	ObserveProtectionStart("codex", attempt.Workspace, "fresh-session", now)
	if _, got, err := ProtectionAttemptResult(attempt.ID, now); err != nil || got != "fresh-session" {
		t.Fatalf("matched hook produced status %q (%v)", got, err)
	}

	if err := os.WriteFile(config, []byte("{ }"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, got, err := ProtectionAttemptResult(attempt.ID, now); err == nil || got != "" {
		t.Fatalf("changed config retained status %q (%v)", got, err)
	}
	marker := filepath.Join(attempt.Workspace, "developer-output")
	if err := os.WriteFile(marker, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CancelProtectionAttempt(attempt.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("cancel removed user work: %v", err)
	}
	if _, got, err := ProtectionAttemptResult(attempt.ID, now); err == nil || got != "" {
		t.Fatalf("canceled attempt retained status %q (%v)", got, err)
	}
}
