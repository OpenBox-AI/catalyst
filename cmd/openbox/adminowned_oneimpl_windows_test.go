//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// The install steps' reads (readManagedFile, checkAdminDir) and the hook-time
// reader of the managed config (devconfig.CheckAdminOwned) judge a location
// by one implementation: with no owner counting as an administrator, a folder
// and a file in it are refused by both with the same words.
func TestInstallStepsAndTheManagedReaderRefuseAUserOwnedLocationAlike(t *testing.T) {
	t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return false }))
	dir := t.TempDir()
	file := filepath.Join(dir, "managed.json")
	if err := os.WriteFile(file, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantDir, gotDir := devconfig.CheckAdminDir(dir), checkAdminDir(dir, false)
	if wantDir == nil || gotDir == nil || wantDir.Error() != gotDir.Error() {
		t.Errorf("the folder: devconfig says %v, the install step says %v", wantDir, gotDir)
	}
	want := devconfig.CheckAdminOwned(file)
	_, _, got := readManagedFile(file)
	if want == nil || got == nil || want.Error() != got.Error() {
		t.Errorf("the file: devconfig says %v, the install step says %v", want, got)
	}
}
