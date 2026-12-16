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

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, dir, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

func exists(dir, rel string) bool {
	_, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel)))
	return err == nil
}

// repo makes a work tree with one commit and returns it with a store home.
func repo(t *testing.T) (work, home string) {
	t.Helper()
	root := t.TempDir()
	work = filepath.Join(root, "work")
	home = filepath.Join(root, "home")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, work, "init", "-q", "-b", "main")
	write(t, work, "a.txt", "alpha\n")
	write(t, work, "dir/b.txt", "bravo\n")
	write(t, work, "old-name.txt", "renamed content that is long enough to be detected as a rename\n")
	write(t, work, ".gitignore", "ignored.log\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "first")
	return work, home
}

func opts(home string) Options {
	return Options{Home: home, Session: "sess-1", ToolUseID: "tu1", Trigger: []string{"dangerous_commands/git-reset-hard"}}
}

// fingerprintOf is what must not change in the real repository when a
// snapshot is taken: status, refs, index bytes and the object directory.
func fingerprintOf(t *testing.T, work string) string {
	t.Helper()
	status := git(t, work, "status", "--porcelain", "--untracked-files=all")
	refs := git(t, work, "for-each-ref")
	idx, _ := os.ReadFile(filepath.Join(work, ".git", "index"))
	var objs []string
	_ = filepath.Walk(filepath.Join(work, ".git", "objects"), func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			objs = append(objs, p)
		}
		return nil
	})
	sort.Strings(objs)
	return status + "\n--\n" + refs + "\n--\n" + string(idx) + "\n--\n" + strings.Join(objs, "\n")
}

func TestRoundTripAfterResetAndClean(t *testing.T) {
	work, home := repo(t)
	bin := make([]byte, 4096)
	if _, err := rand.Read(bin); err != nil {
		t.Fatal(err)
	}
	// Dirty tracked file, staged change, untracked file, binary file, rename, ignored file.
	write(t, work, "a.txt", "alpha changed\n")
	write(t, work, "dir/b.txt", "bravo staged\n")
	git(t, work, "add", "dir/b.txt")
	write(t, work, "dir/b.txt", "bravo staged then edited\n")
	write(t, work, "new/untracked.txt", "untracked body\n")
	if err := os.WriteFile(filepath.Join(work, "blob.bin"), bin, 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, work, "mv", "old-name.txt", "new-name.txt")
	write(t, work, "ignored.log", "ignored\n")

	before := fingerprintOf(t, work)
	s, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatal(err)
	}
	if after := fingerprintOf(t, work); after != before {
		t.Fatalf("taking a snapshot changed the real repository:\n--before--\n%s\n--after--\n%s", before, after)
	}
	if s.Files == 0 || s.ID == "" || s.NewBytes <= 0 {
		t.Fatalf("snapshot = %+v", s)
	}

	git(t, work, "reset", "--hard", "-q")
	git(t, work, "clean", "-fdq")
	if exists(work, "new/untracked.txt") || exists(work, "blob.bin") || read(t, work, "a.txt") != "alpha\n" {
		t.Fatalf("the destructive commands did not destroy what the test needs")
	}

	plan, err := PlanRestore(context.Background(), home, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Conflicts()) != 0 {
		t.Fatalf("conflicts right after the command: %+v", plan.Conflicts())
	}
	res, err := Apply(context.Background(), opts(home), plan, false)
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("apply: %v %+v", err, res)
	}
	if got := read(t, work, "a.txt"); got != "alpha changed\n" {
		t.Fatalf("a.txt = %q", got)
	}
	if got := read(t, work, "dir/b.txt"); got != "bravo staged then edited\n" {
		t.Fatalf("dir/b.txt = %q", got)
	}
	if got := read(t, work, "new/untracked.txt"); got != "untracked body\n" {
		t.Fatalf("untracked = %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "blob.bin")); !bytes.Equal(b, bin) {
		t.Fatal("binary file is not byte-equal after restore")
	}
	if !exists(work, "new-name.txt") || exists(work, "old-name.txt") {
		t.Fatalf("the rename was not restored: new=%v old=%v", exists(work, "new-name.txt"), exists(work, "old-name.txt"))
	}
	if read(t, work, "ignored.log") != "ignored\n" {
		t.Fatal("an ignored file was touched")
	}
	if out := git(t, filepath.Join(home, "snapshots", "repos", repoKey(mustTop(t, work))+".git"), "ls-tree", "-r", "--name-only", s.Tree); strings.Contains(out, "ignored.log") {
		t.Fatal("an ignored file was snapshotted")
	}
}

func TestRestoreAfterCheckoutDiscardIsExact(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "alpha edited by the developer\n")
	s, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatal(err)
	}
	git(t, work, "checkout", "--", ".")
	plan, err := PlanRestore(context.Background(), home, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(context.Background(), opts(home), plan, false); err != nil {
		t.Fatal(err)
	}
	if got := read(t, work, "a.txt"); got != "alpha edited by the developer\n" {
		t.Fatalf("a.txt = %q", got)
	}
}

func TestRestoreNeverOverwritesNewerWorkSilently(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "alpha edited\n")
	write(t, work, "dir/b.txt", "bravo edited\n")
	s, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatal(err)
	}
	git(t, work, "checkout", "--", ".")
	// Work after the command: a.txt is edited again, b.txt is left alone.
	write(t, work, "a.txt", "alpha written after the command\n")

	plan, err := PlanRestore(context.Background(), home, s)
	if err != nil {
		t.Fatal(err)
	}
	conf := plan.Conflicts()
	if len(conf) != 1 || conf[0].Path != "a.txt" {
		t.Fatalf("conflicts = %+v", conf)
	}
	res, err := Apply(context.Background(), opts(home), plan, false)
	if err != nil {
		t.Fatal(err)
	}
	if read(t, work, "a.txt") != "alpha written after the command\n" {
		t.Fatal("a newer file was overwritten without confirmation")
	}
	if read(t, work, "dir/b.txt") != "bravo edited\n" {
		t.Fatal("the untouched file was not restored")
	}
	if len(res.Refused) != 1 || res.Refused[0] != "a.txt" {
		t.Fatalf("refused = %v", res.Refused)
	}

	// With confirmation it overwrites, after saving what is there now.
	res, err = Apply(context.Background(), opts(home), plan, true)
	if err != nil {
		t.Fatal(err)
	}
	if read(t, work, "a.txt") != "alpha edited\n" || res.Safety == "" {
		t.Fatalf("confirmed restore: a.txt=%q safety=%q", read(t, work, "a.txt"), res.Safety)
	}
	saved, err := Find(home, res.Safety)
	if err != nil {
		t.Fatal(err)
	}
	pd := privateDir(home, saved.Repo)
	if got := git(t, pd, "show", saved.Commit+":a.txt"); got != "alpha written after the command" {
		t.Fatalf("the pre-restore snapshot holds %q", got)
	}
}

func TestSnapshotOutsideGitFallsBack(t *testing.T) {
	dir := t.TempDir()
	if _, err := Take(context.Background(), opts(filepath.Join(dir, "home")), dir); !errors.Is(err, ErrNotGit) {
		t.Fatalf("err = %v, want ErrNotGit", err)
	}
}

func TestSnapshotOverTheCapFallsBack(t *testing.T) {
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
	if _, err := Take(context.Background(), opts(home), work); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	// Nothing of the refused snapshot is left in the store.
	if all, _ := List(home); len(all) != 0 {
		t.Fatalf("a refused snapshot left %d records", len(all))
	}
}

func TestOverTheCapIsNotRetriedAtOnce(t *testing.T) {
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
	if _, err := Take(context.Background(), opts(home), work); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("first: %v", err)
	}
	if _, err := Take(context.Background(), opts(home), work); !errors.Is(err, ErrCooldown) {
		t.Fatalf("second: %v, want ErrCooldown", err)
	}
	// After the cooldown the work tree is tried again.
	o := opts(home)
	o.Now = func() time.Time { return time.Now().Add(Cooldown + time.Minute) }
	if _, err := Take(context.Background(), o, work); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("third: %v, want ErrTooLarge again", err)
	}
}

func TestUnchangedTreeAddsAlmostNothing(t *testing.T) {
	work, home := repo(t)
	first, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatal(err)
	}
	if second.N != first.N+1 {
		t.Fatalf("numbers %d then %d", first.N, second.N)
	}
	if second.NewBytes > 1<<10 {
		t.Fatalf("a clean tree added %d bytes", second.NewBytes)
	}
}

func TestPruneRemovesOldSnapshots(t *testing.T) {
	work, home := repo(t)
	o := opts(home)
	o.Now = func() time.Time { return time.Now().Add(-8 * 24 * time.Hour) }
	old, err := Take(context.Background(), o, work)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatal(err)
	}
	if all, _ := List(home); len(all) != 2 {
		t.Fatalf("listed %d snapshots, want 2", len(all))
	}
	n, err := Prune(context.Background(), home, time.Now(), "")
	if err != nil || n != 1 {
		t.Fatalf("prune removed %d: %v", n, err)
	}
	if _, err := Find(home, old.ID); err == nil {
		t.Fatal("the old snapshot is still listed")
	}
	if _, err := Find(home, fresh.ID); err != nil {
		t.Fatalf("the fresh snapshot is gone: %v", err)
	}
}

func TestEmptyRepositoryAndSymlinkAndMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks and the exec bit need a unix file system")
	}
	root := t.TempDir()
	work, home := filepath.Join(root, "w"), filepath.Join(root, "h")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, work, "init", "-q", "-b", "main")
	write(t, work, "run.sh", "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(work, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("run.sh", filepath.Join(work, "link")); err != nil {
		t.Fatal(err)
	}
	s, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatalf("a repository with no commit: %v", err)
	}
	if s.Head != "" || s.Files != 2 {
		t.Fatalf("snapshot = %+v", s)
	}
	if err := os.Remove(filepath.Join(work, "run.sh")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, "link")); err != nil {
		t.Fatal(err)
	}
	// Nothing in HEAD or the index: a deleted untracked file leaves "absent", which is what the command left.
	plan, err := PlanRestore(context.Background(), home, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(context.Background(), opts(home), plan, false); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(work, "run.sh"))
	if err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("exec bit lost: %v %v", info, err)
	}
	if tgt, err := os.Readlink(filepath.Join(work, "link")); err != nil || tgt != "run.sh" {
		t.Fatalf("symlink = %q %v", tgt, err)
	}
}

func TestSafeJoinRefusesEscapes(t *testing.T) {
	top := t.TempDir()
	for _, bad := range []string{"../x", "a/../../x", "/etc/passwd", ".git/config", "a//b", ""} {
		if _, err := safeJoin(top, bad); err == nil {
			t.Errorf("safeJoin(%q) did not refuse", bad)
		}
	}
	if runtime.GOOS != "windows" {
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(top, "link")); err != nil {
			t.Fatal(err)
		}
		if _, err := safeJoin(top, "link/x"); err == nil {
			t.Error("a path through a symlink out of the tree was accepted")
		}
	}
	if _, err := safeJoin(top, "ok/file.txt"); err != nil {
		t.Errorf("a plain path was refused: %v", err)
	}
}

func mustTop(t *testing.T, work string) string {
	t.Helper()
	r, err := inspect(context.Background(), work)
	if err != nil {
		t.Fatal(err)
	}
	return r.top
}
