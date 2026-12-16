package snapshot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// swapHooks replaces the calls writeBlob makes that differ on Windows.
func swapHooks(t *testing.T, goos string, symlink func(oldname, newname string) error, rename func(oldpath, newpath string) error) {
	t.Helper()
	oldLink, oldRename, oldOS := osSymlink, osRename, restoreGOOS
	t.Cleanup(func() { osSymlink, osRename, restoreGOOS = oldLink, oldRename, oldOS })
	if goos != "" {
		restoreGOOS = goos
	}
	if symlink != nil {
		osSymlink = symlink
	}
	if rename != nil {
		osRename = rename
	}
}

// leftovers lists the restore's temporary files and moved-aside originals in a directory.
func leftovers(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".openbox-restore-") {
			out = append(out, e.Name())
		}
	}
	return out
}

// A work tree with a tracked symlink, edited to point elsewhere; the snapshot
// is taken and the command (reset --hard) puts HEAD's link back.
func linkRepo(t *testing.T) (work, home string, s Snapshot) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the test makes a symbolic link")
	}
	work, home = repo(t)
	if err := os.Symlink("a.txt", filepath.Join(work, "link")); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", "link")
	git(t, work, "commit", "-q", "-m", "link")
	if err := os.Remove(filepath.Join(work, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("dir/b.txt", filepath.Join(work, "link")); err != nil {
		t.Fatal(err)
	}
	s = snapshotThen(t, work, home, "reset", "--hard", "-q")
	return work, home, s
}

// Where git does not make links (core.symlinks=false) it writes the target as a
// plain file, and so does a restore: the file holds the target text.
func TestRestoreWritesALinkAsAPlainFileWhenCoreSymlinksIsFalse(t *testing.T) {
	work, home, s := linkRepo(t)
	git(t, work, "config", "core.symlinks", "false")
	res := restoreAll(t, home, s)
	if len(res.Restored) != 1 || res.Restored[0] != "link" {
		t.Fatalf("result = %+v", res)
	}
	info, err := os.Lstat(filepath.Join(work, "link"))
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("link is %v (%v), want a plain file", info, err)
	}
	if got := read(t, work, "link"); got != "dir/b.txt" {
		t.Fatalf("link holds %q, want its target", got)
	}
}

// With symlinks configured on, a link that cannot be created (no privilege) is
// a plain file too, and the file that was there is not lost on the way.
func TestRestoreWritesAPlainFileWhenALinkCannotBeCreated(t *testing.T) {
	work, home, s := linkRepo(t)
	swapHooks(t, "windows", func(string, string) error { return errors.New("A required privilege is not held by the client") }, nil)
	res := restoreAll(t, home, s)
	if len(res.Restored) != 1 || len(res.Failed) != 0 {
		t.Fatalf("result = %+v", res)
	}
	if info, err := os.Lstat(filepath.Join(work, "link")); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("link is %v (%v), want a plain file", info, err)
	}
	if got := read(t, work, "link"); got != "dir/b.txt" {
		t.Fatalf("link holds %q", got)
	}
	if l := leftovers(t, work); len(l) != 0 {
		t.Fatalf("temporary files left behind: %v", l)
	}
}

// With links available the restore still makes a link, in place of the file
// at the path, and nothing is left beside it.
func TestRestoreStillWritesALink(t *testing.T) {
	work, home, s := linkRepo(t)
	restoreAll(t, home, s)
	if tgt, err := os.Readlink(filepath.Join(work, "link")); err != nil || tgt != "dir/b.txt" {
		t.Fatalf("link = %q (%v)", tgt, err)
	}
	if l := leftovers(t, work); len(l) != 0 {
		t.Fatalf("temporary files left behind: %v", l)
	}
}

// A rename that fails for good keeps the file that is there: it is never
// removed before its replacement is in place. Only the temporary file goes.
func TestFailedRenameKeepsTheTargetAndRemovesOnlyTheTemporaryFile(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "alpha edited\n")
	s := snapshotThen(t, work, home, "reset", "--hard", "-q")
	// Newer work than the command left: a conflict the developer overwrites.
	write(t, work, "a.txt", "written after the command\n")
	swapHooks(t, "windows", nil, func(oldpath, newpath string) error {
		if strings.HasSuffix(filepath.ToSlash(newpath), "/a.txt") && strings.Contains(filepath.Base(oldpath), ".openbox-restore-") && !strings.HasSuffix(oldpath, ".old") {
			return errors.New("The process cannot access the file because it is being used by another process")
		}
		return os.Rename(oldpath, newpath)
	})
	plan := planOf(t, home, s)
	res, err := Apply(context.Background(), opts(home), plan, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Failed) != 1 || res.Failed[0] != "a.txt" || len(res.Restored) != 0 {
		t.Fatalf("result = %+v", res)
	}
	if got := read(t, work, "a.txt"); got != "written after the command\n" {
		t.Fatalf("the target was lost or changed: %q", got)
	}
	if l := leftovers(t, work); len(l) != 0 {
		t.Fatalf("temporary files left behind: %v", l)
	}
}

// A target a plain rename cannot replace (read-only on Windows) is moved
// aside, the new file renamed into place, and the old one dropped.
func TestRenameOverATargetThatResistsMovesItAsideAndSucceeds(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "alpha edited\n")
	s := snapshotThen(t, work, home, "reset", "--hard", "-q")
	first := true
	swapHooks(t, "windows", nil, func(oldpath, newpath string) error {
		if first && strings.HasSuffix(filepath.ToSlash(newpath), "/a.txt") {
			first = false
			return errors.New("Access is denied")
		}
		return os.Rename(oldpath, newpath)
	})
	restoreAll(t, home, s)
	if got := read(t, work, "a.txt"); got != "alpha edited\n" {
		t.Fatalf("a.txt = %q", got)
	}
	if l := leftovers(t, work); len(l) != 0 {
		t.Fatalf("temporary files left behind: %v", l)
	}
}

// Outside Windows a failed rename is a failure, with nothing moved aside.
func TestFailedRenameOutsideWindowsLeavesTheTargetAlone(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "alpha edited\n")
	s := snapshotThen(t, work, home, "reset", "--hard", "-q")
	calls := 0
	swapHooks(t, "linux", nil, func(oldpath, newpath string) error { calls++; return errors.New("denied") })
	res, err := Apply(context.Background(), opts(home), planOf(t, home, s), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Failed) != 1 || calls != 1 {
		t.Fatalf("result = %+v after %d renames", res, calls)
	}
	if got := read(t, work, "a.txt"); got != "alpha\n" {
		t.Fatalf("a.txt = %q", got)
	}
	if l := leftovers(t, work); len(l) != 0 {
		t.Fatalf("temporary files left behind: %v", l)
	}
}
