package snapshot

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// takeForCommand takes the snapshot the gate takes before a discard: the
// command's own line is handed to the snapshot, which resolves what it will
// leave in the work tree. The command then runs.
func takeForCommand(t *testing.T, work, home string, command ...string) Snapshot {
	t.Helper()
	o := opts(home)
	o.Discards = [][]string{append([]string{"git"}, command...)}
	s, err := Take(context.Background(), o, work)
	if err != nil {
		t.Fatal(err)
	}
	git(t, work, command...)
	return s
}

// twoCommits is a work tree whose second commit changes b.txt, adds c.txt and
// leaves a.txt alone, and whose a.txt then holds work that is not committed.
// Branch "other" differs from main in a.txt, b.txt and a file of its own.
func twoCommits(t *testing.T) (work, home string) {
	t.Helper()
	work, home = repo(t)
	git(t, work, "branch", "other")
	git(t, work, "switch", "-q", "other")
	write(t, work, "a.txt", "alpha from other\n")
	write(t, work, "dir/b.txt", "bravo from other\n")
	write(t, work, "only-on-other.txt", "other\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "other")
	git(t, work, "switch", "-q", "main")
	write(t, work, "dir/b.txt", "bravo second commit\n")
	write(t, work, "c.txt", "charlie second commit\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "second")
	write(t, work, "a.txt", "alpha edited and not committed\n")
	return work, home
}

// What the command wrote is not newer work: the file that holds exactly what
// `git checkout other -- .` put there is restored over with no confirmation.
func TestRestoreAfterCheckoutOfPathsFromAnotherBranchHasNoConflict(t *testing.T) {
	work, home := twoCommits(t)
	s := takeForCommand(t, work, home, "checkout", "other", "--", ".")
	if read(t, work, "a.txt") != "alpha from other\n" {
		t.Fatal("the command did not overwrite the edit")
	}
	if s.Outcome == nil || s.Outcome.Tree == "" || s.Outcome.Removes {
		t.Fatalf("outcome = %+v", s.Outcome)
	}
	plan := planOf(t, home, s)
	if len(plan.Conflicts()) != 0 {
		t.Fatalf("the command's own output is planned as a conflict: %+v", plan.Conflicts())
	}
	c, ok := changeFor(plan, "a.txt")
	if !ok || c.Action != ActionRestore || c.Reason != ReasonLeftByCommand {
		t.Fatalf("a.txt = %+v (%v)", c, ok)
	}
	// dir/b.txt was clean and the command overwrote it too: it comes back as well.
	if c, ok := changeFor(plan, "dir/b.txt"); !ok || c.Action != ActionRestore {
		t.Fatalf("dir/b.txt = %+v (%v)", c, ok)
	}
	res, err := Apply(context.Background(), opts(home), plan, false)
	if err != nil || len(res.Failed) != 0 || len(res.Refused) != 0 {
		t.Fatalf("apply: %v %+v", err, res)
	}
	if got := read(t, work, "a.txt"); got != "alpha edited and not committed\n" {
		t.Fatalf("a.txt = %q", got)
	}
	if got := read(t, work, "dir/b.txt"); got != "bravo second commit\n" {
		t.Fatalf("dir/b.txt = %q", got)
	}
	if !exists(work, "only-on-other.txt") {
		t.Fatal("checkout of paths deletes nothing, and neither does its restore")
	}
}

func TestRestoreAfterResetHardToAnEarlierCommitHasNoConflict(t *testing.T) {
	work, home := twoCommits(t)
	s := takeForCommand(t, work, home, "reset", "--hard", "HEAD~1")
	if exists(work, "c.txt") || read(t, work, "dir/b.txt") != "bravo\n" {
		t.Fatal("the command did not do what the test needs")
	}
	if s.Outcome == nil || !s.Outcome.Removes {
		t.Fatalf("outcome = %+v", s.Outcome)
	}
	plan := planOf(t, home, s)
	if len(plan.Conflicts()) != 0 {
		t.Fatalf("conflicts right after the command: %+v", plan.Conflicts())
	}
	res, err := Apply(context.Background(), opts(home), plan, false)
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("apply: %v %+v", err, res)
	}
	// The edit, the clean file the command rewrote and the clean file it removed.
	for name, want := range map[string]string{"a.txt": "alpha edited and not committed\n", "dir/b.txt": "bravo second commit\n", "c.txt": "charlie second commit\n"} {
		if got := read(t, work, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestRestoreAfterRestoreFromAnEarlierCommitHasNoConflict(t *testing.T) {
	work, home := twoCommits(t)
	s := takeForCommand(t, work, home, "restore", "--source=HEAD~1", ".")
	if exists(work, "c.txt") {
		t.Fatal("the command did not remove the file the source lacks")
	}
	plan := planOf(t, home, s)
	if len(plan.Conflicts()) != 0 {
		t.Fatalf("conflicts right after the command: %+v", plan.Conflicts())
	}
	restoreAll(t, home, s)
	for name, want := range map[string]string{"a.txt": "alpha edited and not committed\n", "dir/b.txt": "bravo second commit\n", "c.txt": "charlie second commit\n"} {
		if got := read(t, work, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// git rm -r -f . deletes every tracked file, the clean ones among them, and
// stages the removal. The files come back; the removal stays staged, which the
// plan says.
func TestRestoreAfterRmBringsBackCleanFilesAndNamesTheStagedRemoval(t *testing.T) {
	work, home := twoCommits(t)
	s := takeForCommand(t, work, home, "rm", "-r", "-f", ".")
	if exists(work, "dir/b.txt") || exists(work, "a.txt") {
		t.Fatal("the command did not remove the files")
	}
	plan := planOf(t, home, s)
	if len(plan.Conflicts()) != 0 {
		t.Fatalf("conflicts right after the command: %+v", plan.Conflicts())
	}
	var paths []string
	for _, c := range plan.Changes {
		if c.Action != ActionRestore || c.Reason != ReasonLeftByCommand {
			t.Fatalf("%+v", c)
		}
		paths = append(paths, c.Path)
	}
	want := []string{".gitignore", "a.txt", "c.txt", "dir/b.txt", "old-name.txt"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("the plan restores %v, want %v", paths, want)
	}
	if !reflect.DeepEqual(plan.StagedRemovals, want) {
		t.Fatalf("staged removals = %v, want %v", plan.StagedRemovals, want)
	}
	res, err := Apply(context.Background(), opts(home), plan, false)
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("apply: %v %+v", err, res)
	}
	for name, body := range map[string]string{"a.txt": "alpha edited and not committed\n", "dir/b.txt": "bravo second commit\n", "c.txt": "charlie second commit\n"} {
		if got := read(t, work, name); got != body {
			t.Errorf("%s = %q, want %q", name, got, body)
		}
	}
	// The restore writes the work tree only: the removal is still staged.
	if out := git(t, work, "diff", "--cached", "--name-only", "--diff-filter=D"); out == "" {
		t.Fatal("the restore changed the index")
	}
}

// A developer who really edited a file after the command still gets a conflict,
// and it says so.
func TestRestoreKeepsAConflictForWorkDoneAfterTheCommand(t *testing.T) {
	work, home := twoCommits(t)
	s := takeForCommand(t, work, home, "reset", "--hard", "HEAD~1")
	write(t, work, "a.txt", "written after the command\n")
	write(t, work, "dir/b.txt", "also written after the command\n")
	plan := planOf(t, home, s)
	conf := plan.Conflicts()
	if len(conf) != 2 {
		t.Fatalf("conflicts = %+v", conf)
	}
	for _, c := range conf {
		if c.Reason != ReasonChangedAfterCommand {
			t.Errorf("%s: reason %q", c.Path, c.Reason)
		}
	}
	// A file deleted after the command that did not remove it is newer work too.
	s2 := takeForCommand(t, work, home, "checkout", "other", "--", "dir/b.txt")
	if err := os.Remove(filepath.Join(work, "dir", "b.txt")); err != nil {
		t.Fatal(err)
	}
	c, ok := changeFor(planOf(t, home, s2), "dir/b.txt")
	if !ok || c.Action != ActionConflict || c.Current != CurrentAbsent {
		t.Fatalf("a file deleted afterwards = %+v (%v)", c, ok)
	}
}

// When what the command leaves is not known, a restore judges as it always did:
// the command's own output looks like a conflict and a clean removal is not in
// the plan, and the conflict does not claim the file was changed afterwards.
func TestRestoreWithoutARecordedOutcomeBehavesAsBefore(t *testing.T) {
	work, home := twoCommits(t)
	s := snapshotThen(t, work, home, "checkout", "other", "--", ".")
	if s.Outcome != nil {
		t.Fatalf("outcome = %+v", s.Outcome)
	}
	c, ok := changeFor(planOf(t, home, s), "a.txt")
	if !ok || c.Action != ActionConflict || c.Reason != ReasonUnverified {
		t.Fatalf("a.txt = %+v (%v)", c, ok)
	}

	work, home = twoCommits(t)
	s = snapshotThen(t, work, home, "rm", "-r", "-f", ".")
	plan := planOf(t, home, s)
	if _, ok := changeFor(plan, "dir/b.txt"); ok {
		t.Fatal("a clean file is planned although nothing says the command removed it")
	}
}

// Commands whose result cannot be read leave the outcome unknown.
func TestOutcomeIsUnknownForWhatItCannotRead(t *testing.T) {
	work, _ := twoCommits(t)
	snap := Snapshot{IndexTree: git(t, work, "write-tree")}
	for name, discards := range map[string][][]string{
		"no command":                 {},
		"a revision that is not one": {{"git", "reset", "--hard", "no-such-rev"}},
		"an unknown flag":            {{"git", "reset", "--hard", "--keep", "HEAD~1"}},
		"a global option":            {{"git", "-c", "core.worktree=/x", "reset", "--hard"}},
		"two commands that rewrite":  {{"git", "reset", "--hard", "HEAD~1"}, {"git", "reset", "--hard", "HEAD~1"}},
		"a removal and a rewrite":    {{"git", "rm", "-f", "a.txt"}, {"git", "checkout", "--", "."}},
		"rm --cached":                {{"git", "rm", "-r", "--cached", "."}},
		"restore --staged only":      {{"git", "restore", "--staged", "."}},
		"checkout of a branch":       {{"git", "checkout", "other"}},
		"an option as a revision":    {{"git", "checkout", "--output=/x", "--", "."}},
	} {
		if o := resolveOutcome(context.Background(), work, work, snap, discards); o != nil {
			t.Errorf("%s: outcome = %+v", name, o)
		}
	}
	// What it does read.
	head := git(t, work, "rev-parse", "HEAD^{tree}")
	for name, c := range map[string]struct {
		discards [][]string
		want     Outcome
	}{
		"reset --hard":         {[][]string{{"git", "reset", "--hard"}}, Outcome{Tree: head, Removes: true, Whole: true}},
		"checkout .":           {[][]string{{"git", "checkout", "."}}, Outcome{Tree: snap.IndexTree, Whole: true}},
		"restore with index":   {[][]string{{"git", "restore", "."}}, Outcome{Tree: snap.IndexTree, Whole: true}},
		"rm -rf then clean":    {[][]string{{"git", "rm", "-rf", "."}, {"git", "clean", "-fd"}}, Outcome{Removes: true, Whole: true}},
		"clean":                {[][]string{{"git", "-C", "sub", "clean", "-f"}}, Outcome{}},
		"reset then clean":     {[][]string{{"git", "reset", "--hard"}, {"git", "clean", "-fd"}}, Outcome{Tree: head, Removes: true, Whole: true}},
		"restore -S -W":        {[][]string{{"git", "restore", "-S", "-W", "."}}, Outcome{Tree: head, Removes: true, Whole: true}},
		"checkout -f a branch": {[][]string{{"git", "checkout", "-f", "other"}}, Outcome{Tree: git(t, work, "rev-parse", "other^{tree}"), Removes: true, Whole: true}},
	} {
		o := resolveOutcome(context.Background(), work, work, snap, c.discards)
		if o == nil || !reflect.DeepEqual(*o, c.want) {
			t.Errorf("%s: outcome = %+v, want %+v", name, o, c.want)
		}
	}
}
