package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	snaps "github.com/openbox-ai/openbox-shift-left/internal/snapshot"
)

// discardFixture is a work tree with two committed files, one of them edited,
// a snapshot of it taken with the given discard line handed over (nil: none),
// and the command run.
func discardFixture(t *testing.T, discard []string) (work string, snap snaps.Snapshot) {
	t.Helper()
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	work = t.TempDir()
	restoreGit(t, work, "init", "-q", "-b", "main")
	writeWork(t, work, "a.txt", "one\n")
	writeWork(t, work, "b.txt", "two\n")
	restoreGit(t, work, "add", "-A")
	restoreGit(t, work, "commit", "-q", "-m", "first")
	writeWork(t, work, "a.txt", "one edited\n")
	o := snaps.Options{Home: home, Session: "s1", Trigger: []string{"dangerous_commands/git-rm-force"}}
	if discard != nil {
		o.Discards = [][]string{append([]string{"git"}, discard...)}
	}
	snap, err := snaps.Take(context.Background(), o, work)
	if err != nil {
		t.Fatal(err)
	}
	if discard != nil {
		restoreGit(t, work, discard...)
	}
	return work, snap
}

type restorePlanDoc struct {
	Plan []struct {
		Path   string `json:"path"`
		Action string `json:"action"`
		Reason string `json:"reason"`
	} `json:"plan"`
	StagedRemovals []string `json:"staged_removals"`
}

func decodePlanDoc(t *testing.T, out string) restorePlanDoc {
	t.Helper()
	var d restorePlanDoc
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	return d
}

// After git rm -r -f . the clean file is in the plan with the dirty one, both
// as left by the command, and the staged removal is named.
func TestRestoreAfterRmNamesTheStagedRemovalInTextAndJSON(t *testing.T) {
	work, snap := discardFixture(t, []string{"rm", "-r", "-f", "."})
	_, out, _ := runRestore(t, snap.ID, "--dry-run", "--json")
	d := decodePlanDoc(t, out)
	if len(d.Plan) != 2 || len(d.StagedRemovals) != 2 {
		t.Fatalf("plan = %+v, staged = %v", d.Plan, d.StagedRemovals)
	}
	for _, c := range d.Plan {
		if c.Action != "restore" || c.Reason != "left_by_command" {
			t.Fatalf("%+v", c)
		}
	}
	_, out, _ = runRestore(t, snap.ID, "--dry-run")
	for _, want := range []string{"Would restore 2 file(s) the command left changed or removed", "restore   b.txt", "the removal staged", "git restore --staged"} {
		if !strings.Contains(out, want) {
			t.Fatalf("dry run missing %q:\n%s", want, out)
		}
	}
	_, out, _ = runRestore(t, snap.ID)
	if !strings.Contains(out, "Restored 2 file(s)") || !strings.Contains(out, "Restoring put them back in the work tree and leaves the removal staged") {
		t.Fatalf("restore:\n%s", out)
	}
	if readWork(t, work, "b.txt") != "two\n" || readWork(t, work, "a.txt") != "one edited\n" {
		t.Fatal("the files did not come back")
	}
}

// The conflict is called "changed after the command" only where the command's
// result was known; otherwise the text says what is true: it differs.
func TestRestoreSaysOnlyWhatItKnowsAboutAConflict(t *testing.T) {
	work, snap := discardFixture(t, []string{"checkout", "--", "."})
	writeWork(t, work, "a.txt", "written afterwards\n")
	_, out, _ := runRestore(t, snap.ID, "--dry-run", "--json")
	if d := decodePlanDoc(t, out); len(d.Plan) != 1 || d.Plan[0].Action != "conflict" || d.Plan[0].Reason != "changed_after_command" {
		t.Fatalf("known: %q", out)
	}
	_, out, _ = runRestore(t, snap.ID)
	if !strings.Contains(out, "1 file(s) changed after the command were left alone") {
		t.Fatalf("known:\n%s", out)
	}

	work, snap = discardFixture(t, nil)
	restoreGit(t, work, "checkout", "--", ".")
	// The command's own output, with no record of what it would leave.
	_, out, _ = runRestore(t, snap.ID, "--dry-run", "--json")
	if d := decodePlanDoc(t, out); len(d.Plan) != 1 || d.Plan[0].Action != "restore" || d.Plan[0].Reason != "left_by_command" {
		t.Fatalf("unknown, left by the command: %q", out)
	}
	writeWork(t, work, "a.txt", "written afterwards\n")
	_, out, _ = runRestore(t, snap.ID, "--dry-run", "--json")
	if d := decodePlanDoc(t, out); len(d.Plan) != 1 || d.Plan[0].Action != "conflict" || d.Plan[0].Reason != "unverified" {
		t.Fatalf("unknown: %q", out)
	}
	_, out, _ = runRestore(t, snap.ID)
	if !strings.Contains(out, "differ from what the command is known to leave") || strings.Contains(out, "changed after the command") {
		t.Fatalf("unknown:\n%s", out)
	}
}

// A dry run of the restore never runs a content filter, not even on an ignored
// file the work tree's own check does not look at.
func TestRestoreDryRunRunsNoFilterOnAnIgnoredFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	work := t.TempDir()
	restoreGit(t, work, "init", "-q", "-b", "main")
	writeWork(t, work, ".gitattributes", "*.log filter=x\n")
	writeWork(t, work, "a.log", "logged\n")
	writeWork(t, work, "b.txt", "two\n")
	restoreGit(t, work, "add", "-A")
	restoreGit(t, work, "commit", "-q", "-m", "first")
	writeWork(t, work, "a.log", "logged and edited\n")
	writeWork(t, work, "b.txt", "two edited\n")
	snap, err := snaps.Take(context.Background(), snaps.Options{Home: home, Session: "s1", Trigger: []string{"dangerous_commands/git-reset-hard"}}, work)
	if err != nil {
		t.Fatal(err)
	}
	restoreGit(t, work, "reset", "--hard", "-q")
	writeWork(t, work, "a.log", "logged and edited\n")
	restoreGit(t, work, "rm", "--cached", "-q", "a.log")
	writeWork(t, work, ".gitignore", "*.log\n")
	marker := filepath.Join(t.TempDir(), "filter-ran")
	restoreGit(t, work, "config", "filter.x.clean", "sh -c 'echo ran >> "+filepath.ToSlash(marker)+"; cat'")
	restoreGit(t, work, "config", "filter.x.required", "true")

	code, out, errOut := runRestore(t, snap.ID, "--dry-run", "--json")
	if code != exitOK {
		t.Fatalf("dry run: %d %q %q", code, out, errOut)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a filter ran during the dry run")
	}
	d := decodePlanDoc(t, out)
	if len(d.Plan) != 1 || d.Plan[0].Path != "b.txt" {
		t.Fatalf("plan = %+v", d.Plan)
	}
}
