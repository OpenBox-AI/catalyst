package snapshot

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// gitDirFiles lists every path under the real repository's git directory.
func gitDirFiles(t *testing.T, work string) string {
	t.Helper()
	var all []string
	root := filepath.Join(work, ".git")
	if err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		all = append(all, rel)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(all)
	return strings.Join(all, "\n")
}

func utf16le(s string) []byte {
	var b []byte
	for _, r := range s {
		b = append(b, byte(r), byte(r>>8))
	}
	return b
}

func restoreAll(t *testing.T, home string, s Snapshot) Result {
	t.Helper()
	plan := planOf(t, home, s)
	res, err := Apply(context.Background(), opts(home), plan, false)
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("apply: %v %+v", err, res)
	}
	return res
}

// Staged content that no ref reaches lives only in the real repository's object
// store, which a later gc may prune: the snapshot keeps its own copy.
func TestStagedContentSurvivesAGcOfTheRealRepository(t *testing.T) {
	work, home := repo(t)
	write(t, work, "staged.txt", "staged and never committed\n")
	git(t, work, "add", "staged.txt")
	blob := git(t, work, "rev-parse", ":staged.txt")
	s, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatal(err)
	}
	// The command, then the gc, as separate calls.
	git(t, work, "reset", "--hard", "-q")
	git(t, work, "reflog", "expire", "--expire=now", "--all")
	git(t, work, "gc", "--prune=now", "-q")
	if err := exec.Command("git", "-C", work, "cat-file", "-e", blob).Run(); err == nil {
		t.Fatal("test setup: the staged blob is still in the real repository")
	}
	// The private repository is self-contained for what the real one does not
	// keep, and still collects cleanly.
	pd := privateDir(home, mustTop(t, work))
	git(t, pd, "gc", "--prune=now", "-q")
	git(t, pd, "fsck", "--full", "--no-dangling")
	restoreAll(t, home, s)
	if got := read(t, work, "staged.txt"); got != "staged and never committed\n" {
		t.Fatalf("staged.txt = %q", got)
	}
}

// What the snapshot copies out of the real repository counts toward the cap.
func TestUnreachableStagedContentCountsTowardTheCap(t *testing.T) {
	work, home := repo(t)
	old := sizeCap
	sizeCap = 1 << 10
	t.Cleanup(func() { sizeCap = old })
	big := make([]byte, 64<<10)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "big.bin"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", "big.bin")
	if _, err := Take(context.Background(), opts(home), work); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
}

// The staged content is copied once: the next snapshot of the same work tree
// finds it in the earlier one and adds almost nothing.
func TestStagedContentIsNotCopiedAgainBySuccessiveSnapshots(t *testing.T) {
	work, home := repo(t)
	big := make([]byte, 64<<10)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "big.bin"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", "big.bin")
	first, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatal(err)
	}
	if first.NewBytes < 32<<10 || second.NewBytes > 1<<10 {
		t.Fatalf("new bytes: first %d, second %d", first.NewBytes, second.NewBytes)
	}
}

// The snapshot's files are what git add -A would pick, mode and content alike
// (a plain repository, where no conversion applies).
func TestSnapshotHoldsTheSameFilesAsAddAll(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks and the exec bit need a unix file system")
	}
	work, home := repo(t)
	write(t, work, "a.txt", "alpha edited\n")                              // tracked, edited
	write(t, work, "dir/b.txt", "bravo staged\n")                          // staged
	git(t, work, "add", "dir/b.txt")                                       //
	write(t, work, "dir/b.txt", "bravo staged and edited\n")               // and edited again
	if err := os.Remove(filepath.Join(work, "old-name.txt")); err != nil { // tracked, deleted
		t.Fatal(err)
	}
	write(t, work, "new/untracked.txt", "untracked\n")
	write(t, work, "empty.txt", "")
	write(t, work, "ignored.log", "ignored\n")
	write(t, work, "run.sh", "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(work, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.txt", filepath.Join(work, "link")); err != nil {
		t.Fatal(err)
	}
	s, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatal(err)
	}
	// The expected set: git add -A on a copy of the index.
	idx := filepath.Join(t.TempDir(), "idx")
	data, err := os.ReadFile(filepath.Join(work, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(idx, data, 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = work
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+idx, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("add", "-A", "--", ".")
	var want []string
	for _, l := range strings.Split(strings.TrimSpace(run("ls-files", "-s")), "\n") {
		meta, path, _ := strings.Cut(l, "\t")
		f := strings.Fields(meta)
		want = append(want, f[0]+" "+f[1]+" "+path)
	}
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(git(t, privateDir(home, mustTop(t, work)), "ls-tree", "-r", s.Tree)), "\n") {
		meta, path, _ := strings.Cut(l, "\t")
		f := strings.Fields(meta)
		got = append(got, f[0]+" "+f[2]+" "+path)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("snapshot tree differs from git add -A:\n--got--\n%s\n--want--\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A nested repository is not a file of the work tree: the snapshot is taken
// without it.
func TestANestedRepositoryIsLeftOutOfTheSnapshot(t *testing.T) {
	work, home := repo(t)
	git(t, work, "init", "-q", "-b", "main", "nested")
	write(t, work, "nested/f.txt", "inside\n")
	write(t, work, "a.txt", "alpha edited\n")
	s, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatal(err)
	}
	if out := git(t, privateDir(home, mustTop(t, work)), "ls-tree", "-r", "--name-only", s.Tree); strings.Contains(out, "nested") {
		t.Fatalf("a nested repository is in the snapshot:\n%s", out)
	}
}

// The pre-overwrite backup holds a file an ignore rule covers when that file is
// what a restore is about to overwrite.
func TestBackupBeforeOverwriteHoldsAnIgnoredConflictingFile(t *testing.T) {
	work, home := repo(t)
	write(t, work, "tmp.dat", "scratch data the command deletes\n")
	s := snapshotThen(t, work, home, "clean", "-fdq")
	if exists(work, "tmp.dat") {
		t.Fatal("the command did not delete the file")
	}
	// Afterwards the file is back with other content, and is now ignored.
	write(t, work, ".gitignore", "ignored.log\ntmp.dat\n")
	write(t, work, "tmp.dat", "newer work\n")
	plan := planOf(t, home, s)
	if c, ok := changeFor(plan, "tmp.dat"); !ok || c.Action != ActionConflict {
		t.Fatalf("tmp.dat = %+v %v, want a conflict", c, ok)
	}
	res, err := Apply(context.Background(), opts(home), plan, true)
	if err != nil {
		t.Fatal(err)
	}
	if read(t, work, "tmp.dat") != "scratch data the command deletes\n" {
		t.Fatalf("tmp.dat = %q", read(t, work, "tmp.dat"))
	}
	saved, err := Find(home, res.Safety)
	if err != nil {
		t.Fatal(err)
	}
	if got := git(t, privateDir(home, saved.Repo), "show", saved.Commit+":tmp.dat"); got != "newer work" {
		t.Fatalf("the backup holds %q for the file it was about to overwrite", got)
	}
}

func TestBackupHoldsRefusesABackupThatLacksAConflictingFile(t *testing.T) {
	work, home := repo(t)
	s, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatal(err)
	}
	pd := privateDir(home, s.Repo)
	cur := "0123456789012345678901234567890123456789"
	if err := backupHolds(context.Background(), pd, s, []Change{{Path: "a.txt", Current: cur}}); err != nil {
		t.Fatalf("a file the backup holds was refused: %v", err)
	}
	if err := backupHolds(context.Background(), pd, s, []Change{{Path: "missing.txt", Current: cur}}); err == nil {
		t.Fatal("a backup without the conflicting file was accepted")
	}
	if err := backupHolds(context.Background(), pd, s, []Change{{Path: "gone.txt", Current: CurrentAbsent}}); err != nil {
		t.Fatalf("a file that is absent has nothing to save: %v", err)
	}
}

// Restore writes back the bytes that were on disk, not git's normalised form:
// an end-of-line attribute and a working-tree-encoding both survive.
func TestRestoreIsByteExactUnderEolAndEncodingAttributes(t *testing.T) {
	work, home := repo(t)
	write(t, work, ".gitattributes", "*.bat text eol=crlf\n*.u16 text working-tree-encoding=UTF-16LE\n")
	git(t, work, "add", ".gitattributes")
	git(t, work, "commit", "-q", "-m", "attributes")
	write(t, work, "run.bat", "echo one\r\n")
	write(t, work, "note.u16", string(utf16le("hello one\n")))
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "files")
	bat := "echo one\r\necho edited\r\n"
	u16 := string(utf16le("hello edited\n"))
	newBat := "echo brand new\r\n"
	write(t, work, "run.bat", bat)
	write(t, work, "note.u16", u16)
	write(t, work, "new.bat", newBat)

	s := snapshotThen(t, work, home, "reset", "--hard", "-q")
	git(t, work, "clean", "-fdq")
	if read(t, work, "run.bat") == bat {
		t.Fatal("the command did not discard the edit")
	}
	if got := read(t, work, "note.u16"); got == u16 || len(got) != len(utf16le("hello one\n")) {
		t.Skip("this git does not write the work tree encoding back; nothing to test")
	}
	plan := planOf(t, home, s)
	if len(plan.Conflicts()) != 0 {
		t.Fatalf("conflicts right after the command: %+v", plan.Conflicts())
	}
	restoreAll(t, home, s)
	for name, want := range map[string]string{"run.bat": bat, "note.u16": u16, "new.bat": newBat} {
		if got := read(t, work, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// Opening the restore preview never runs a filter, and is refused when one now
// applies to a file where none did when the snapshot was taken.
func TestPlanningNeverRunsAFilterAndIsRefusedWhenOneNowApplies(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "alpha edited\n")
	s := snapshotThen(t, work, home, "reset", "--hard", "-q")

	marker := filepath.Join(t.TempDir(), "filter-ran")
	git(t, work, "config", "filter.x.clean", "sh -c 'echo ran >> "+filepath.ToSlash(marker)+"; cat'")
	write(t, work, ".gitattributes", "*.txt filter=x\n")
	_, err := PlanRestore(context.Background(), home, s)
	if !errors.Is(err, ErrFiltered) {
		t.Fatalf("planning with a filter in force gave %v, want ErrFiltered", err)
	}
	if _, serr := os.Stat(marker); serr == nil {
		t.Fatal("the filter ran while the restore was planned")
	}
	// The same refusal stops a restore that plans first.
	if _, _, err := ApplyIfUnchanged(context.Background(), opts(home), s, false, ""); !errors.Is(err, ErrFiltered) {
		t.Fatalf("restoring with a filter in force gave %v, want ErrFiltered", err)
	}
	if _, serr := os.Stat(marker); serr == nil {
		t.Fatal("the filter ran while a restore was applied")
	}
	// Without the attribute the plan goes ahead.
	if err := os.Remove(filepath.Join(work, ".gitattributes")); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanRestore(context.Background(), home, s); err != nil {
		t.Fatalf("planning with an unused filter configured: %v", err)
	}
}

// A prune does not run while a snapshot of the repository holds its lock.
func TestPruneWaitsForTheRepositoryLock(t *testing.T) {
	work, home := repo(t)
	o := opts(home)
	o.Now = func() time.Time { return time.Now().Add(-8 * 24 * time.Hour) }
	if _, err := Take(context.Background(), o, work); err != nil {
		t.Fatal(err)
	}
	old := pruneLockWait
	pruneLockWait = 100 * time.Millisecond
	t.Cleanup(func() { pruneLockWait = old })

	unlock, err := lock(home, mustTop(t, work))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := Prune(context.Background(), home, time.Now(), ""); err != nil || n != 0 {
		t.Fatalf("a prune ran while a snapshot held the lock: removed %d, %v", n, err)
	}
	if all, _ := List(home); len(all) != 1 {
		t.Fatalf("%d snapshots listed, want the 1 that is waiting for its prune", len(all))
	}
	unlock()
	if n, err := Prune(context.Background(), home, time.Now(), ""); err != nil || n != 1 {
		t.Fatalf("the prune after the unlock removed %d: %v", n, err)
	}
}

// While a prune holds a repository's lock a snapshot of it is refused as busy,
// loses nothing, and is taken as soon as the prune is done.
func TestASnapshotDuringAPruneIsBusyAndThenKept(t *testing.T) {
	work, home := repo(t)
	o := opts(home)
	o.Now = func() time.Time { return time.Now().Add(-8 * 24 * time.Hour) }
	if _, err := Take(context.Background(), o, work); err != nil {
		t.Fatal(err)
	}
	oldWait := takeLockWait
	takeLockWait = 100 * time.Millisecond
	entered, release := make(chan struct{}), make(chan struct{})
	pruneHook = func() {
		close(entered)
		<-release
	}
	t.Cleanup(func() { takeLockWait, pruneHook = oldWait, nil })

	done := make(chan int, 1)
	go func() {
		n, _ := Prune(context.Background(), home, time.Now(), "")
		done <- n
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("the prune never took the repository's lock")
	}
	write(t, work, "a.txt", "alpha taken during the prune\n")
	if _, err := Take(context.Background(), opts(home), work); !errors.Is(err, ErrBusy) {
		close(release)
		t.Fatalf("a snapshot during a prune gave %v, want ErrBusy", err)
	}
	close(release)
	if n := <-done; n != 1 {
		t.Fatalf("the prune removed %d", n)
	}
	s, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatalf("the snapshot after the prune: %v", err)
	}
	git(t, work, "reset", "--hard", "-q")
	restoreAll(t, home, s)
	if got := read(t, work, "a.txt"); got != "alpha taken during the prune\n" {
		t.Fatalf("a.txt = %q", got)
	}
}

// A prune and a snapshot started together: whichever order they take the lock
// in, the new snapshot restores.
func TestConcurrentTakeAndPruneKeepTheNewSnapshotRestorable(t *testing.T) {
	for i := 0; i < 5; i++ {
		work, home := repo(t)
		o := opts(home)
		o.Now = func() time.Time { return time.Now().Add(-8 * 24 * time.Hour) }
		write(t, work, "old.txt", "belongs to the expired snapshot "+string(rune('a'+i))+"\n")
		if _, err := Take(context.Background(), o, work); err != nil {
			t.Fatal(err)
		}
		body := strings.Repeat("new work "+string(rune('a'+i))+"\n", 200)
		write(t, work, "a.txt", body)
		pruned := make(chan struct{})
		go func() {
			_, _ = Prune(context.Background(), home, time.Now(), "")
			close(pruned)
		}()
		s, err := Take(context.Background(), opts(home), work)
		<-pruned
		if err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		git(t, work, "reset", "--hard", "-q")
		restoreAll(t, home, s)
		if got := read(t, work, "a.txt"); got != body {
			t.Fatalf("round %d: a.txt did not come back", i)
		}
	}
}

// A retention prune collects with a grace period: an object younger than an
// hour that no snapshot holds any more is left alone.
func TestRetentionPruneLeavesYoungObjectsAlone(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "an object only the expired snapshot holds\n")
	blob := git(t, work, "hash-object", "a.txt")
	o := opts(home)
	o.Now = func() time.Time { return time.Now().Add(-8 * 24 * time.Hour) }
	s, err := Take(context.Background(), o, work)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := Prune(context.Background(), home, time.Now(), ""); n != 1 {
		t.Fatalf("pruned %d", n)
	}
	if err := exec.Command("git", "--git-dir="+privateDir(home, s.Repo), "cat-file", "-e", blob).Run(); err != nil {
		t.Fatal("an object younger than the grace period was collected")
	}
}

// With core.splitIndex a naive git add would write a shared index file into the
// real repository: a snapshot writes nothing there, whether the real index is
// already split or git would split it on the first write.
func TestSnapshotWritesNothingInTheGitDirWithASplitIndex(t *testing.T) {
	for _, already := range []bool{true, false} {
		name := "not yet split"
		if already {
			name = "already split"
		}
		t.Run(name, func(t *testing.T) {
			work, home := repo(t)
			for i := 0; i < 10; i++ {
				write(t, work, "many/f"+string(rune('a'+i)), "content\n")
			}
			git(t, work, "add", "-A")
			git(t, work, "commit", "-q", "-m", "many")
			git(t, work, "config", "core.splitIndex", "true")
			if already {
				git(t, work, "update-index", "--split-index")
			}
			// Enough change against the index that git would write a new shared one.
			for i := 0; i < 8; i++ {
				write(t, work, "many/f"+string(rune('a'+i)), "edited\n")
			}
			write(t, work, "a.txt", "alpha edited\n")
			write(t, work, "new.txt", "untracked\n")
			before := gitDirFiles(t, work)
			if already != strings.Contains(before, "sharedindex.") {
				t.Fatalf("test setup: split index present = %v", !already)
			}
			idx, _ := os.ReadFile(filepath.Join(work, ".git", "index"))
			if _, err := Take(context.Background(), opts(home), work); err != nil {
				t.Fatal(err)
			}
			if after := gitDirFiles(t, work); after != before {
				t.Fatalf("a snapshot changed the git directory:\n--before--\n%s\n--after--\n%s", before, after)
			}
			if now, _ := os.ReadFile(filepath.Join(work, ".git", "index")); !bytes.Equal(now, idx) {
				t.Fatal("a snapshot rewrote the real index")
			}
		})
	}
}

// The wait for another snapshot of the work tree is not part of the time a
// snapshot may take.
func TestLockWaitDoesNotConsumeTheWorkBudget(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "alpha edited\n")
	old := hardTime
	hardTime = time.Second
	t.Cleanup(func() { hardTime = old })

	unlock, err := lock(home, mustTop(t, work))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(1500 * time.Millisecond)
		unlock()
	}()
	s, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatalf("a snapshot that waited 1.5 s for the lock: %v", err)
	}
	if s.Millis >= 1000 {
		t.Fatalf("the snapshot counted the wait: %d ms", s.Millis)
	}
}

// A lock that is held for long is refreshed, so it is never taken over as stale
// while its holder is still working.
func TestALongHeldLockIsNotTakenOverAsStale(t *testing.T) {
	work, home := repo(t)
	oldStale, oldBeat := lockStale, lockHeartbeat
	lockStale, lockHeartbeat = 300*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { lockStale, lockHeartbeat = oldStale, oldBeat })
	top := mustTop(t, work)
	unlock, err := lock(home, top)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	time.Sleep(700 * time.Millisecond)
	if _, err := lockWait(home, top, 50*time.Millisecond); !errors.Is(err, ErrBusy) {
		t.Fatalf("a lock held for longer than the stale limit was taken over: %v", err)
	}
}

// A name with a newline, a quote or a leading quote does not break the plan.
func TestOddFileNamesRoundTrip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("these names are not valid on windows")
	}
	work, home := repo(t)
	names := []string{"a\nb.txt", "has \"quote\" and space.txt", "\"leading.txt", "trailing-cr\r", "-dash.txt", "sub dir/\ttab.txt"}
	for _, n := range names {
		write(t, work, n, "body of "+strings.NewReplacer("\n", "NL", "\r", "CR", "\t", "TAB").Replace(n)+"\n")
	}
	git(t, work, "add", names[0]) // one of them tracked, the rest untracked
	git(t, work, "commit", "-q", "-m", "odd")
	write(t, work, names[0], "edited\n")
	s := snapshotThen(t, work, home, "reset", "--hard", "-q")
	git(t, work, "clean", "-fdq")
	for _, n := range names[1:] {
		if exists(work, n) {
			t.Fatalf("the command did not remove %q", n)
		}
	}
	plan := planOf(t, home, s)
	if len(plan.Conflicts()) != 0 {
		t.Fatalf("conflicts right after the command: %+v", plan.Conflicts())
	}
	restoreAll(t, home, s)
	if read(t, work, names[0]) != "edited\n" {
		t.Fatalf("%q = %q", names[0], read(t, work, names[0]))
	}
	for _, n := range names[1:] {
		want := "body of " + strings.NewReplacer("\n", "NL", "\r", "CR", "\t", "TAB").Replace(n) + "\n"
		if got := read(t, work, n); got != want {
			t.Errorf("%q = %q", n, got)
		}
	}
}

func TestSafeJoinRefusesEveryNameOfGitsDirectory(t *testing.T) {
	top := t.TempDir()
	for _, bad := range []string{
		".GIT/config", ".Git/x", "a/.GiT/b", "git~1/x", "GIT~1/x", ".git./x", ".git /x", ".git.. ./x",
		"git~1./x", ".git::$INDEX_ALLOCATION/x", ".git:stream/x", ".g\u200cit/x", "\ufeff.git/x", "a/b/.git",
	} {
		if _, err := safeJoin(top, bad); err == nil {
			t.Errorf("safeJoin(%q) did not refuse", bad)
		}
	}
	for _, ok := range []string{".gitignore", ".github/x", ".gitattributes", "git~2/x", "dot.git/x", "git/x", "a/.gi/b", "my.git.txt"} {
		if _, err := safeJoin(top, ok); err != nil {
			t.Errorf("safeJoin(%q) refused a legitimate path: %v", ok, err)
		}
	}
}

// core.excludesFile is read wherever git reads it from, the repository's own
// config included, and with ~ expanded.
func TestIgnoredAtSnapshotReadsCoreExcludesFile(t *testing.T) {
	for _, form := range []string{"absolute", "tilde"} {
		t.Run(form, func(t *testing.T) {
			work, home := repo(t)
			homeDir := t.TempDir()
			t.Setenv("HOME", homeDir)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(homeDir, "xdg"))
			excludes := filepath.Join(homeDir, "my-ignore")
			if err := os.WriteFile(excludes, []byte("secret.cfg\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			value := excludes
			if form == "tilde" {
				value = "~/my-ignore"
			}
			git(t, work, "config", "core.excludesFile", value)
			write(t, work, "secret.cfg", "head version\n")
			git(t, work, "add", "-f", "secret.cfg")
			git(t, work, "commit", "-q", "-m", "add config")
			git(t, work, "rm", "--cached", "-q", "secret.cfg")
			write(t, work, "secret.cfg", "my local secrets\n")
			write(t, work, "a.txt", "alpha edited\n")

			s := snapshotThen(t, work, home, "reset", "--hard", "-q")
			if read(t, work, "secret.cfg") != "head version\n" {
				t.Skip("this git does not overwrite an ignored file on reset --hard; nothing to test")
			}
			plan := planOf(t, home, s)
			if c, ok := changeFor(plan, "secret.cfg"); ok {
				t.Fatalf("a file the user's ignore file covers is planned as %+v", c)
			}
			restoreAll(t, home, s)
			if read(t, work, "secret.cfg") != "head version\n" || read(t, work, "a.txt") != "alpha edited\n" {
				t.Fatalf("secret.cfg=%q a.txt=%q", read(t, work, "secret.cfg"), read(t, work, "a.txt"))
			}
		})
	}
}
