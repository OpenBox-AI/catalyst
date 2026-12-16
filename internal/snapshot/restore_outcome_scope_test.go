package snapshot

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// A discard that names one path reached only that path: a later checkout of
// another path from the same branch is the developer's own work, even though it
// holds exactly what the branch has.
func TestRestoreAfterCheckoutOfOnePathKeepsALaterCheckoutOfAnotherPath(t *testing.T) {
	work, home := twoCommits(t)
	write(t, work, "dir/b.txt", "bravo uncommitted\n")
	s := takeForCommand(t, work, home, "checkout", "other", "--", "a.txt")
	if read(t, work, "a.txt") != "alpha from other\n" || read(t, work, "dir/b.txt") != "bravo uncommitted\n" {
		t.Fatal("the command did not do what the test needs")
	}
	// The developer, after the discard, deliberately takes another file from
	// the same branch.
	git(t, work, "checkout", "other", "--", "dir/b.txt")
	if read(t, work, "dir/b.txt") != "bravo from other\n" {
		t.Fatal("the later checkout did not do what the test needs")
	}

	plan := planOf(t, home, s)
	a, ok := changeFor(plan, "a.txt")
	if !ok || a.Action != ActionRestore || a.Reason != ReasonLeftByCommand {
		t.Fatalf("a.txt = %+v (%v)", a, ok)
	}
	b, ok := changeFor(plan, "dir/b.txt")
	if !ok || b.Action != ActionConflict {
		t.Fatalf("dir/b.txt = %+v (%v): the developer's later checkout would be overwritten silently", b, ok)
	}
	if b.Reason != ReasonChangedAfterCommand && b.Reason != ReasonUnverified {
		t.Fatalf("dir/b.txt reason = %q", b.Reason)
	}

	res, err := Apply(context.Background(), opts(home), plan, false)
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("apply: %v %+v", err, res)
	}
	if got := read(t, work, "a.txt"); got != "alpha edited and not committed\n" {
		t.Fatalf("a.txt = %q", got)
	}
	if got := read(t, work, "dir/b.txt"); got != "bravo from other\n" {
		t.Fatalf("dir/b.txt = %q: the later checkout was overwritten", got)
	}
}

// A file the discard did not name, that was clean when it ran, is not in the
// plan at all whatever the developer did to it afterwards.
func TestRestoreAfterCheckoutOfOnePathLeavesUnnamedCleanFilesOut(t *testing.T) {
	work, home := twoCommits(t)
	s := takeForCommand(t, work, home, "checkout", "other", "--", "a.txt")
	git(t, work, "checkout", "other", "--", "dir/b.txt")
	plan := planOf(t, home, s)
	if c, ok := changeFor(plan, "dir/b.txt"); ok {
		t.Fatalf("dir/b.txt is planned although the command never named it: %+v", c)
	}
	restoreAll(t, home, s)
	if got := read(t, work, "dir/b.txt"); got != "bravo from other\n" {
		t.Fatalf("dir/b.txt = %q", got)
	}
}

// A removal the developer does after a discard of one path is not part of it:
// restoring must not put the file back as left by the command.
func TestRestoreAfterRestoreOfOnePathDoesNotUndoALaterRm(t *testing.T) {
	work, home := twoCommits(t)
	s := takeForCommand(t, work, home, "restore", "--source=HEAD~1", "--", "a.txt")
	if got := read(t, work, "a.txt"); got != "alpha\n" {
		t.Fatalf("the command did not overwrite the edit: %q", got)
	}
	git(t, work, "rm", "-q", "c.txt")
	if exists(work, "c.txt") {
		t.Fatal("the later rm did not do what the test needs")
	}

	plan := planOf(t, home, s)
	if c, ok := changeFor(plan, "c.txt"); ok {
		t.Fatalf("c.txt is planned (%+v) although the command never named it", c)
	}
	if a, ok := changeFor(plan, "a.txt"); !ok || a.Action != ActionRestore || a.Reason != ReasonLeftByCommand {
		t.Fatalf("a.txt = %+v (%v)", a, ok)
	}
	if len(plan.Conflicts()) != 0 {
		t.Fatalf("conflicts = %+v", plan.Conflicts())
	}
	restoreAll(t, home, s)
	if exists(work, "c.txt") {
		t.Fatal("the restore brought back a file the developer removed afterwards")
	}
	if got := read(t, work, "a.txt"); got != "alpha edited and not committed\n" {
		t.Fatalf("a.txt = %q", got)
	}
}

// The same holds for a removing command that names a path: git rm -f one file
// does not make every other missing file its own.
func TestRestoreAfterRmOfOnePathDoesNotUndoALaterRm(t *testing.T) {
	work, home := twoCommits(t)
	s := takeForCommand(t, work, home, "rm", "-f", "dir/b.txt")
	git(t, work, "rm", "-q", "c.txt")
	plan := planOf(t, home, s)
	if c, ok := changeFor(plan, "c.txt"); ok {
		t.Fatalf("c.txt is planned (%+v) although the command never named it", c)
	}
	if b, ok := changeFor(plan, "dir/b.txt"); !ok || b.Action != ActionRestore || b.Reason != ReasonLeftByCommand {
		t.Fatalf("dir/b.txt = %+v (%v)", b, ok)
	}
	restoreAll(t, home, s)
	if exists(work, "c.txt") || read(t, work, "dir/b.txt") != "bravo second commit\n" {
		t.Fatal("the restore did not bring back exactly what the command removed")
	}
}

// A directory operand reaches everything under it.
func TestRestoreScopeOfADirectoryCoversItsSubtree(t *testing.T) {
	work, home := twoCommits(t)
	write(t, work, "dir/deep/d.txt", "delta\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "deep")
	s := takeForCommand(t, work, home, "rm", "-r", "-f", "dir/")
	if exists(work, "dir/b.txt") || exists(work, "dir/deep/d.txt") {
		t.Fatal("the command did not remove the directory")
	}
	git(t, work, "rm", "-q", "c.txt")
	plan := planOf(t, home, s)
	for _, p := range []string{"dir/b.txt", "dir/deep/d.txt"} {
		if c, ok := changeFor(plan, p); !ok || c.Action != ActionRestore || c.Reason != ReasonLeftByCommand {
			t.Errorf("%s = %+v (%v)", p, c, ok)
		}
	}
	if c, ok := changeFor(plan, "c.txt"); ok {
		t.Errorf("c.txt is planned although the command never named it: %+v", c)
	}
}

// A relative operand is relative to where the command ran, not to the
// repository root: "." inside dir/ is that directory and nothing else.
func TestRestoreScopeFollowsTheCommandsDirectory(t *testing.T) {
	work, home := twoCommits(t)
	write(t, work, "dir/b.txt", "bravo edited\n")
	o := opts(home)
	o.Discards = [][]string{{"git", "checkout", "other", "--", "."}}
	s, err := Take(context.Background(), o, work+"/dir")
	if err != nil {
		t.Fatal(err)
	}
	git(t, work+"/dir", "checkout", "other", "--", ".")
	if read(t, work, "a.txt") != "alpha edited and not committed\n" {
		t.Fatal("the command reached a file outside its directory")
	}
	// Afterwards the developer takes a file outside that directory from the
	// same branch: not the command's output.
	git(t, work, "checkout", "other", "--", "a.txt")

	plan := planOf(t, home, s)
	if c, ok := changeFor(plan, "dir/b.txt"); !ok || c.Action != ActionRestore || c.Reason != ReasonLeftByCommand {
		t.Errorf("dir/b.txt = %+v (%v)", c, ok)
	}
	if c, ok := changeFor(plan, "a.txt"); !ok || c.Action != ActionConflict {
		t.Errorf("a.txt = %+v (%v): outside the command's directory, so not its output", c, ok)
	}
}

// A pathspec that is not a plain path leaves the outcome unrecorded, and the
// restore then judges the files as it did before outcomes existed.
func TestRestoreAfterCheckoutWithAGlobPathspecIsUnverified(t *testing.T) {
	for _, spec := range []string{"a.*", ":(glob)a.txt", ":!dir", "a.tx[t]", "a.tx?"} {
		work, home := twoCommits(t)
		s := takeForCommand(t, work, home, "checkout", "other", "--", spec)
		if read(t, work, "a.txt") != "alpha from other\n" {
			t.Fatalf("%s: the command did not do what the test needs", spec)
		}
		if s.Outcome != nil {
			t.Errorf("%s: outcome = %+v", spec, s.Outcome)
		}
		c, ok := changeFor(planOf(t, home, s), "a.txt")
		if !ok || c.Action != ActionConflict || c.Reason != ReasonUnverified {
			t.Errorf("%s: a.txt = %+v (%v)", spec, c, ok)
		}
	}
}

// A snapshot recorded before the pathspec was kept has an outcome that says
// which tree and whether it removes, and not which files: it cannot be trusted
// to cover them all, so the restore judges as it does with no outcome.
func TestRestoreWithARecordWithoutPathsIsUnverified(t *testing.T) {
	work, home := twoCommits(t)
	write(t, work, "dir/b.txt", "bravo uncommitted\n")
	s := takeForCommand(t, work, home, "reset", "--hard", "HEAD~1")
	if s.Outcome == nil {
		t.Fatal("no outcome recorded")
	}
	// What the previous version wrote: the tree and the removal, nothing else.
	var doc map[string]json.RawMessage
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var o map[string]any
	if err := json.Unmarshal(doc["outcome"], &o); err != nil {
		t.Fatal(err)
	}
	old := `{"tree":"` + o["tree"].(string) + `","removes":true}`
	if strings.Contains(old, "whole") || strings.Contains(old, "paths") {
		t.Fatal("the hand-made record is not an old one")
	}
	doc["outcome"] = json.RawMessage(old)
	raw, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var legacy Snapshot
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}

	plan := planOf(t, home, legacy)
	b, ok := changeFor(plan, "dir/b.txt")
	if !ok || b.Action != ActionConflict || b.Reason != ReasonUnverified {
		t.Fatalf("dir/b.txt = %+v (%v)", b, ok)
	}
	if c, ok := changeFor(plan, "c.txt"); ok {
		t.Fatalf("a clean file is planned although nothing says the command removed it: %+v", c)
	}

	// The record the current version writes for the same command is trusted.
	plan = planOf(t, home, s)
	if len(plan.Conflicts()) != 0 {
		t.Fatalf("conflicts with the current record: %+v", plan.Conflicts())
	}
	if b, ok := changeFor(plan, "dir/b.txt"); !ok || b.Action != ActionRestore || b.Reason != ReasonLeftByCommand {
		t.Fatalf("dir/b.txt = %+v (%v)", b, ok)
	}
}
