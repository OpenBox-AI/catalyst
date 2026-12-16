package snapshot

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

// snapshotThen takes the snapshot of the work tree as it is, runs the destructive git
// command and returns the snapshot.
func snapshotThen(t *testing.T, work, home string, command ...string) Snapshot {
	t.Helper()
	s, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatal(err)
	}
	git(t, work, command...)
	return s
}

func planOf(t *testing.T, home string, s Snapshot) Plan {
	t.Helper()
	p, err := PlanRestore(context.Background(), home, s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func changeFor(p Plan, path string) (Change, bool) {
	for _, c := range p.Changes {
		if c.Path == path {
			return c, true
		}
	}
	return Change{}, false
}

// A file HEAD has but the index does not, that an ignore rule covers, existed
// before the command and was never part of the snapshot: restoring must not
// delete it, whatever the command did to it.
func TestRestoreLeavesAnIgnoredUntrackedFileOfHeadAlone(t *testing.T) {
	work, home := repo(t)
	write(t, work, "secret.cfg", "head version\n")
	git(t, work, "add", "secret.cfg")
	git(t, work, "commit", "-q", "-m", "add config")
	git(t, work, "rm", "--cached", "-q", "secret.cfg")
	write(t, work, ".gitignore", "ignored.log\nsecret.cfg\n")
	write(t, work, "secret.cfg", "my local secrets\n")
	write(t, work, "a.txt", "alpha edited\n")

	s := snapshotThen(t, work, home, "reset", "--hard", "-q")
	if read(t, work, "secret.cfg") != "head version\n" {
		t.Skip("this git does not overwrite an ignored file on reset --hard; nothing to test")
	}
	plan := planOf(t, home, s)
	if c, ok := changeFor(plan, "secret.cfg"); ok {
		t.Fatalf("an ignored file that was never in the snapshot is planned as %+v", c)
	}
	if _, err := Apply(context.Background(), opts(home), plan, true); err != nil {
		t.Fatal(err)
	}
	if !exists(work, "secret.cfg") || read(t, work, "secret.cfg") != "head version\n" {
		t.Fatalf("secret.cfg was removed or rewritten by the restore")
	}
	if read(t, work, "a.txt") != "alpha edited\n" {
		t.Fatalf("the rest of the work tree was not restored: %q", read(t, work, "a.txt"))
	}
}

// The other half: a tracked file that was deleted from the work tree before the
// command, and that the command brought back, is still removed again.
func TestRestoreStillRemovesAFileTheCommandBroughtBack(t *testing.T) {
	work, home := repo(t)
	if err := os.Remove(filepath.Join(work, "dir", "b.txt")); err != nil {
		t.Fatal(err)
	}
	s := snapshotThen(t, work, home, "checkout", "--", ".")
	plan := planOf(t, home, s)
	if c, ok := changeFor(plan, "dir/b.txt"); !ok || c.Action != ActionDelete {
		t.Fatalf("dir/b.txt: %+v %v", c, ok)
	}
}

// core.autocrlf=true (the Git for Windows default) checks LF blobs out as CRLF:
// the file the command left is the same content, not newer work.
func TestRestoreIsNotAConflictWhenCheckoutConvertsLineEndings(t *testing.T) {
	work, home := repo(t)
	git(t, work, "config", "core.autocrlf", "true")
	write(t, work, "crlf.txt", "one\r\ntwo\r\n")
	git(t, work, "add", "crlf.txt")
	git(t, work, "commit", "-q", "-m", "crlf")
	write(t, work, "crlf.txt", "one\r\nedited\r\n")

	s := snapshotThen(t, work, home, "checkout", "--", ".")
	if got := read(t, work, "crlf.txt"); got != "one\r\ntwo\r\n" {
		t.Fatalf("the checkout wrote %q; this git does not convert line endings", got)
	}
	plan := planOf(t, home, s)
	if len(plan.Conflicts()) != 0 {
		t.Fatalf("a CRLF checkout of the same content is a conflict: %+v", plan.Conflicts())
	}
	if _, err := Apply(context.Background(), opts(home), plan, false); err != nil {
		t.Fatal(err)
	}
	if got := read(t, work, "crlf.txt"); got != "one\r\nedited\r\n" {
		t.Fatalf("crlf.txt = %q", got)
	}
}

// Line endings must not hide newer work: other content in a CRLF checkout is still a conflict.
func TestRestoreStillSeesNewerWorkUnderAutocrlf(t *testing.T) {
	work, home := repo(t)
	git(t, work, "config", "core.autocrlf", "true")
	write(t, work, "crlf.txt", "one\r\ntwo\r\n")
	git(t, work, "add", "crlf.txt")
	git(t, work, "commit", "-q", "-m", "crlf")
	write(t, work, "crlf.txt", "one\r\nedited\r\n")
	s := snapshotThen(t, work, home, "checkout", "--", ".")
	write(t, work, "crlf.txt", "one\r\nnewer\r\n")
	if c := planOf(t, home, s).Conflicts(); len(c) != 1 || c[0].Path != "crlf.txt" {
		t.Fatalf("conflicts = %+v", c)
	}
}

// Work staged after the command is newer than what the command left, even
// though it is "the version in the index" by then.
func TestRestoreTreatsWorkStagedAfterTheCommandAsNewer(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "v1\n")
	s := snapshotThen(t, work, home, "checkout", "--", ".")
	write(t, work, "a.txt", "v2\n")
	git(t, work, "add", "a.txt")

	plan := planOf(t, home, s)
	if c := plan.Conflicts(); len(c) != 1 || c[0].Path != "a.txt" {
		t.Fatalf("conflicts = %+v", plan.Conflicts())
	}
	if _, err := Apply(context.Background(), opts(home), plan, false); err != nil {
		t.Fatal(err)
	}
	if read(t, work, "a.txt") != "v2\n" {
		t.Fatalf("staged newer work was overwritten without --overwrite-changed: %q", read(t, work, "a.txt"))
	}
}

// The same for work committed after the command.
func TestRestoreTreatsWorkCommittedAfterTheCommandAsNewer(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "v1\n")
	s := snapshotThen(t, work, home, "reset", "--hard", "-q")
	write(t, work, "a.txt", "v2\n")
	git(t, work, "commit", "-q", "-am", "later")

	plan := planOf(t, home, s)
	if c := plan.Conflicts(); len(c) != 1 || c[0].Path != "a.txt" {
		t.Fatalf("conflicts = %+v", plan.Conflicts())
	}
	if _, err := Apply(context.Background(), opts(home), plan, false); err != nil {
		t.Fatal(err)
	}
	if read(t, work, "a.txt") != "v2\n" {
		t.Fatalf("committed newer work was overwritten: %q", read(t, work, "a.txt"))
	}
}

func TestConflictsDigestCoversWhichFilesAndWhatTheyHold(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "alpha edited\n")
	write(t, work, "dir/b.txt", "bravo edited\n")
	s := snapshotThen(t, work, home, "checkout", "--", ".")

	if d := planOf(t, home, s).ConflictsDigest(); d != "" {
		t.Fatalf("no conflicts, digest %q", d)
	}
	write(t, work, "a.txt", "one\n")
	d1 := planOf(t, home, s).ConflictsDigest()
	if len(d1) != 64 || planOf(t, home, s).ConflictsDigest() != d1 {
		t.Fatalf("digest %q is not a stable sha-256", d1)
	}
	write(t, work, "a.txt", "two\n")
	if planOf(t, home, s).ConflictsDigest() == d1 {
		t.Fatal("the digest ignores what the conflicting file holds")
	}
	write(t, work, "a.txt", "one\n")
	write(t, work, "dir/b.txt", "also newer\n")
	if planOf(t, home, s).ConflictsDigest() == d1 {
		t.Fatal("the digest ignores a second conflicting file")
	}
}

// --overwrite-changed applies only to the conflicts the developer saw: a
// changed or new conflict, and nothing at all is written.
func TestApplyIfUnchangedWritesNothingWhenTheConflictsChanged(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "alpha edited\n")
	write(t, work, "dir/b.txt", "bravo edited\n")
	write(t, work, "old-name.txt", "third edited\n")
	s := snapshotThen(t, work, home, "checkout", "--", ".")
	write(t, work, "a.txt", "newer\n")
	previewed := planOf(t, home, s).ConflictsDigest()
	before, _ := List(home)

	// The conflicting file is edited again after the preview.
	write(t, work, "a.txt", "newer still\n")
	_, res, err := ApplyIfUnchanged(context.Background(), opts(home), s, true, previewed)
	if err != nil || !res.StalePreview || len(res.Restored)+len(res.Deleted) != 0 {
		t.Fatalf("changed conflict: %v %+v", err, res)
	}
	// A second file turns into a conflict after the preview.
	write(t, work, "a.txt", "newer\n")
	write(t, work, "dir/b.txt", "edited by hand\n")
	_, res, err = ApplyIfUnchanged(context.Background(), opts(home), s, true, previewed)
	if err != nil || !res.StalePreview {
		t.Fatalf("new conflict: %v %+v", err, res)
	}
	if read(t, work, "a.txt") != "newer\n" || read(t, work, "dir/b.txt") != "edited by hand\n" || read(t, work, "old-name.txt") != "renamed content that is long enough to be detected as a rename\n" {
		t.Fatal("a refused restore wrote a file")
	}
	if after, _ := List(home); len(after) != len(before) {
		t.Fatalf("a refused restore saved a safety snapshot (%d -> %d)", len(before), len(after))
	}

	// The set as it was previewed is applied, and only it.
	write(t, work, "dir/b.txt", "bravo edited\n")
	_, res, err = ApplyIfUnchanged(context.Background(), opts(home), s, true, previewed)
	if err != nil || res.StalePreview || res.Safety == "" {
		t.Fatalf("unchanged conflicts: %v %+v", err, res)
	}
	if read(t, work, "a.txt") != "alpha edited\n" {
		t.Fatalf("a.txt = %q", read(t, work, "a.txt"))
	}
}

// Without the overwrite there is no digest to check: the safe changes are put
// back and the conflicts left alone, as before.
func TestApplyIfUnchangedWithoutOverwriteNeedsNoDigest(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "alpha edited\n")
	write(t, work, "dir/b.txt", "bravo edited\n")
	s := snapshotThen(t, work, home, "checkout", "--", ".")
	write(t, work, "a.txt", "newer\n")
	_, res, err := ApplyIfUnchanged(context.Background(), opts(home), s, false, "")
	if err != nil || res.StalePreview || len(res.Refused) != 1 || len(res.Restored) != 1 {
		t.Fatalf("%v %+v", err, res)
	}
}

// Nothing left to do still answers: an empty result, lists that are arrays.
func TestApplyOfAnEmptyPlanReturnsAResult(t *testing.T) {
	work, home := repo(t)
	s := snapshotThen(t, work, home, "checkout", "--", ".")
	p, res, err := ApplyIfUnchanged(context.Background(), opts(home), s, false, "")
	if err != nil || len(p.Changes) != 0 {
		t.Fatalf("%v %+v", err, p)
	}
	if res.Restored == nil || res.Deleted == nil || res.Refused == nil || res.Failed == nil || res.StalePreview {
		t.Fatalf("empty result = %+v", res)
	}
}

// The temporary file is not at a name an agent can predict and plant a link at.
func TestRestoreDoesNotFollowOrClobberThePredictableTempName(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on windows")
	}
	work, home := repo(t)
	write(t, work, "a.txt", "alpha edited\n")
	write(t, work, "dir/b.txt", "bravo edited\n")
	s := snapshotThen(t, work, home, "checkout", "--", ".")

	victim := filepath.Join(t.TempDir(), "victim.txt")
	if err := os.WriteFile(victim, []byte("precious\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pid := strconv.Itoa(os.Getpid())
	linkName := filepath.Join(work, "a.txt.openbox-restore-"+pid)
	if err := os.Symlink(victim, linkName); err != nil {
		t.Fatal(err)
	}
	fileName := filepath.Join(work, "dir", "b.txt.openbox-restore-"+pid)
	if err := os.WriteFile(fileName, []byte("planted\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := Apply(context.Background(), opts(home), planOf(t, home, s), false)
	if err != nil || len(res.Failed) != 0 || len(res.Restored) != 2 {
		t.Fatalf("apply: %v %+v", err, res)
	}
	if read(t, work, "a.txt") != "alpha edited\n" || read(t, work, "dir/b.txt") != "bravo edited\n" {
		t.Fatal("the files were not restored")
	}
	if b, _ := os.ReadFile(victim); string(b) != "precious\n" {
		t.Fatalf("a symlink at the old temporary name was written through: %q", b)
	}
	if tgt, err := os.Readlink(linkName); err != nil || tgt != victim {
		t.Fatalf("the planted symlink was replaced: %q %v", tgt, err)
	}
	if b, _ := os.ReadFile(fileName); string(b) != "planted\n" {
		t.Fatalf("a file at the old temporary name was clobbered: %q", b)
	}
	// a.txt is a regular file, not the planted link.
	if info, err := os.Lstat(filepath.Join(work, "a.txt")); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("a.txt is not a regular file: %v %v", info, err)
	}
	left, _ := filepath.Glob(filepath.Join(work, "*", ".openbox-restore-*"))
	rootLeft, _ := filepath.Glob(filepath.Join(work, ".openbox-restore-*"))
	if len(left)+len(rootLeft) != 0 {
		t.Fatalf("temporary files left behind: %v %v", left, rootLeft)
	}
}

// A directory rule and a rule in a nested .gitignore cover untracked files of HEAD as well.
func TestRestoreLeavesIgnoredFilesUnderDirectoryAndNestedRulesAlone(t *testing.T) {
	work, home := repo(t)
	write(t, work, "build/out.js", "head build\n")
	write(t, work, "pkg/gen.txt", "head gen\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "generated files")
	git(t, work, "rm", "--cached", "-rq", "build", "pkg/gen.txt")
	write(t, work, ".gitignore", "ignored.log\nbuild/\n")
	write(t, work, "pkg/.gitignore", "gen.txt\n")
	write(t, work, "build/out.js", "local build\n")
	write(t, work, "pkg/gen.txt", "local gen\n")

	s := snapshotThen(t, work, home, "reset", "--hard", "-q")
	plan := planOf(t, home, s)
	for _, p := range []string{"build/out.js", "pkg/gen.txt"} {
		if c, ok := changeFor(plan, p); ok {
			t.Errorf("%s is planned as %+v", p, c)
		}
	}
}
