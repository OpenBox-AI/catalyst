//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// The install steps' reads (readManagedFile, checkAdminDirChain) and the
// hook-time reader of the managed config (devconfig.CheckAdminOwned) judge a
// location by one implementation: an unsafe folder or file is refused by both
// entry points with the same words, so a second copy of the rules that drifts
// from the first shows here.
func TestInstallStepsAndTheManagedReaderRefuseAnUnsafeLocationAlike(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	build := func(name string, dirMode, fileMode os.FileMode) (dir, file string) {
		dir = filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		file = filepath.Join(dir, "managed.json")
		if err := os.WriteFile(file, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(file, fileMode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, dirMode); err != nil {
			t.Fatal(err)
		}
		return dir, file
	}
	run := func(name string, refused bool, dir, file string) {
		t.Run(name, func(t *testing.T) { sameVerdict(t, dir, file, refused) })
	}
	dir, file := build("sound", 0o755, 0o644)
	run("a sound folder and file", false, dir, file)

	dir, file = build("filewritable", 0o755, 0o666)
	run("a file others can write", true, dir, file)

	dir, file = build("dirwritable", 0o775, 0o644)
	run("a folder its group can write", true, dir, file)

	dir, file = build("link", 0o755, 0o644)
	real := filepath.Join(dir, "real.json")
	if err := os.Rename(file, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, file); err != nil {
		t.Fatal(err)
	}
	run("a file that is a link", true, dir, file)

	dir, file = build("notregular", 0o755, 0o644)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0o755); err != nil {
		t.Fatal(err)
	}
	run("a file that is a folder", true, dir, file)

	// Only root counts as an administrator here, and the files are the
	// developer's own.
	if os.Geteuid() != 0 {
		dir, file = build("owner", 0o755, 0o644)
		t.Cleanup(devconfig.SetAdminOwnerForTest(func(owner string) bool { return owner == "0" }))
		run("a folder and file the developer owns", true, dir, file)
	}
}

// sameVerdict requires the install steps and the managed reader to agree on
// the folder and on the file: both accept, or both refuse with one message.
// refused says which the location deserves, so two copies that drifted
// toward accepting together do not pass.
func sameVerdict(t *testing.T, dir, file string, refused bool) {
	t.Helper()
	wantFolder := devconfig.CheckAdminDirChain(dir)
	gotFolder := checkAdminDirChain(dir, false)
	if (wantFolder == nil) != (gotFolder == nil) || (wantFolder != nil && wantFolder.Error() != gotFolder.Error()) {
		t.Errorf("the folder: devconfig says %v, the install step says %v", wantFolder, gotFolder)
	}
	want := devconfig.CheckAdminOwned(file)
	_, _, got := readManagedFile(file)
	if refused && want == nil {
		t.Error("devconfig accepted a location that is no administrator's")
	}
	if !refused && (want != nil || got != nil) {
		t.Errorf("a sound location was refused: devconfig %v, the install step %v", want, got)
	}
	if (want == nil) != (got == nil) || (want != nil && want.Error() != got.Error()) {
		t.Errorf("the file: devconfig says %v, the install step says %v", want, got)
	}
}
