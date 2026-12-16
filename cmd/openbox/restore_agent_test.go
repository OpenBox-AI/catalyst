package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Applying a restore writes files back, so the governed agent never does it:
// not by id, not with --overwrite-changed and a digest. Listing and a dry run
// only read, and stay open to it.
func TestRestoreIsRefusedInAGovernedSessionExceptTheReadForms(t *testing.T) {
	work, _, snap := restoreFixture(t)
	digest := previewDigest(t, snap.ID)
	t.Setenv("CLAUDECODE", "1")

	for _, args := range [][]string{
		{snap.ID},
		{snap.ID, "--overwrite-changed"},
		{snap.ID, "--overwrite-changed", "--conflicts-digest", digest},
		{snap.ID, "--dry-run=false"},
	} {
		code, _, errOut := runRestore(t, args...)
		if code == exitOK || !strings.Contains(errOut, "governed") {
			t.Errorf("restore %v in a governed session: code %d, %q", args, code, errOut)
		}
		if b, _ := os.ReadFile(filepath.Join(work, "a.txt")); string(b) != "one\n" {
			t.Fatalf("restore %v wrote a file", args)
		}
	}
	if code, _, errOut := runRestore(t, "--list"); code != exitOK {
		t.Errorf("--list was refused: %d %q", code, errOut)
	}
	if code, _, errOut := runRestore(t, snap.ID, "--dry-run", "--json"); code != exitOK {
		t.Errorf("--dry-run was refused: %d %q", code, errOut)
	}
}
