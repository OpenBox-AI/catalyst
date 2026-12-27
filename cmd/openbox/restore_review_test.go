package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	snaps "github.com/openbox-ai/openbox-shift-left/internal/snapshot"
)

func writeWork(t *testing.T, work, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readWork(t *testing.T, work, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(work, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type restoreResultDoc struct {
	Digest string `json:"conflicts_digest"`
	Plan   []struct {
		Path    string `json:"path"`
		Action  string `json:"action"`
		Current string `json:"current"`
	} `json:"plan"`
	Result *struct {
		Restored []string `json:"restored"`
		Deleted  []string `json:"deleted"`
		Refused  []string `json:"refused"`
		Failed   []string `json:"failed"`
		Safety   string   `json:"safety_snapshot"`
		Stale    bool     `json:"stale_preview"`
	} `json:"result"`
}

func decodeRestore(t *testing.T, out string) restoreResultDoc {
	t.Helper()
	var d restoreResultDoc
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	return d
}

// --overwrite-changed without a terminal must name the conflicts the developer saw.
func TestRestoreOverwriteWithoutATerminalNeedsTheConflictsDigest(t *testing.T) {
	work, _, snap := restoreFixture(t)
	writeWork(t, work, "a.txt", "newer\n")

	code, _, errOut := runRestore(t, snap.ID, "--overwrite-changed")
	if code != exitUsage || !strings.Contains(errOut, "--conflicts-digest") {
		t.Fatalf("no digest: %d %q", code, errOut)
	}
	if readWork(t, work, "a.txt") != "newer\n" || readWork(t, work, "b.txt") != "two\n" {
		t.Fatal("a refused restore wrote a file")
	}
	// A digest without the overwrite is a mistake, not a silent no-op.
	if code, _, errOut = runRestore(t, snap.ID, "--conflicts-digest", previewDigest(t, snap.ID)); code != exitUsage || !strings.Contains(errOut, "--overwrite-changed") {
		t.Fatalf("digest alone: %d %q", code, errOut)
	}
}

func TestRestoreDryRunReportsTheConflictsItShows(t *testing.T) {
	work, _, snap := restoreFixture(t)
	writeWork(t, work, "a.txt", "newer\n")
	_, out, _ := runRestore(t, snap.ID, "--dry-run", "--json")
	d := decodeRestore(t, out)
	if len(d.Digest) != 64 {
		t.Fatalf("conflicts_digest = %q", d.Digest)
	}
	for _, c := range d.Plan {
		if (c.Action == "conflict") != (c.Current != "") {
			t.Fatalf("only a conflict carries the hash of what it holds now: %+v", c)
		}
	}
	// Nothing changed since the command: no conflicts, no digest.
	writeWork(t, work, "a.txt", "one\n")
	_, out, _ = runRestore(t, snap.ID, "--dry-run", "--json")
	if d := decodeRestore(t, out); d.Digest != "" {
		t.Fatalf("no conflicts but a digest: %q", d.Digest)
	}
}

// The digest is the conflict set the developer saw: when it is not the set now,
// nothing is written, the safe files included.
func TestRestoreOverwriteRefusesWhenTheConflictsChangedSincePreview(t *testing.T) {
	work, _, snap := restoreFixture(t)
	writeWork(t, work, "a.txt", "newer\n")
	digest := previewDigest(t, snap.ID)
	writeWork(t, work, "a.txt", "newer still\n")

	code, out, _ := runRestore(t, snap.ID, "--overwrite-changed", "--conflicts-digest", digest, "--json")
	d := decodeRestore(t, out)
	if code != exitOK || d.Result == nil || !d.Result.Stale || len(d.Result.Restored) != 0 || d.Result.Safety != "" {
		t.Fatalf("json: %d %q", code, out)
	}
	if d.Digest == "" || d.Digest == digest {
		t.Fatalf("the refusal must carry the conflicts as they are now: %q", d.Digest)
	}
	if readWork(t, work, "a.txt") != "newer still\n" || readWork(t, work, "b.txt") != "two\n" {
		t.Fatal("a stale preview still wrote files")
	}

	// The text form fails, and says why.
	code, out, _ = runRestore(t, snap.ID, "--overwrite-changed", "--conflicts-digest", digest)
	if code != exitError || !strings.Contains(out, "nothing was written") {
		t.Fatalf("text: %d %q", code, out)
	}
	// With the digest of what is there now, it goes ahead and saves it first.
	code, out, _ = runRestore(t, snap.ID, "--overwrite-changed", "--conflicts-digest", d.Digest, "--json")
	d = decodeRestore(t, out)
	if code != exitOK || d.Result == nil || d.Result.Stale || d.Result.Safety == "" || readWork(t, work, "a.txt") != "one edited\n" {
		t.Fatalf("current digest: %d %q", code, out)
	}
}

// promptWatcher is the standard error of a terminal run: onPrompt runs when the prompt is
// printed, before the answer is read.
type promptWatcher struct {
	bytes.Buffer
	onPrompt func()
}

func (p *promptWatcher) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("[y/N]")) && p.onPrompt != nil {
		p.onPrompt()
	}
	return p.Buffer.Write(b)
}

func answering(t *testing.T, answer string) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(answer + "\n"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	t.Cleanup(func() { r.Close() })
	old := stdinIsTerminal
	stdinIsTerminal = func(*os.File) bool { return true }
	t.Cleanup(func() { stdinIsTerminal = old })
	return r
}

func TestRestoreInTheTerminalReChecksTheSetRightBeforeApplying(t *testing.T) {
	work, _, snap := restoreFixture(t)
	writeWork(t, work, "a.txt", "newer\n")
	var out bytes.Buffer
	stderr := &promptWatcher{onPrompt: func() {
		// While the prompt is open, the developer's editor writes the file again.
		writeWork(t, work, "a.txt", "newer than the prompt\n")
	}}
	code := restoreMain([]string{snap.ID, "--overwrite-changed"}, answering(t, "y"), &out, stderr)
	if code != exitError || !strings.Contains(out.String(), "nothing was written") {
		t.Fatalf("%d %q", code, out.String())
	}
	if readWork(t, work, "a.txt") != "newer than the prompt\n" || readWork(t, work, "b.txt") != "two\n" {
		t.Fatal("the terminal path wrote after the set changed")
	}
}

func TestRestoreInTheTerminalReplacesTheFilesItShowed(t *testing.T) {
	work, _, snap := restoreFixture(t)
	writeWork(t, work, "a.txt", "newer\n")
	var out bytes.Buffer
	var stderr bytes.Buffer
	code := restoreMain([]string{snap.ID, "--overwrite-changed"}, answering(t, "y"), &out, &stderr)
	if code != exitOK || !strings.Contains(stderr.String(), "a.txt") || readWork(t, work, "a.txt") != "one edited\n" {
		t.Fatalf("%d %q %q", code, out.String(), stderr.String())
	}
}

func TestRestoreInTheTerminalLeavesChangedFilesWhenDeclined(t *testing.T) {
	work, _, snap := restoreFixture(t)
	writeWork(t, work, "a.txt", "newer\n")
	var out, stderr bytes.Buffer
	code := restoreMain([]string{snap.ID, "--overwrite-changed"}, answering(t, "n"), &out, &stderr)
	if code != exitOK || readWork(t, work, "a.txt") != "newer\n" || readWork(t, work, "b.txt") != "two edited\n" {
		t.Fatalf("%d %q", code, out.String())
	}
}

// The desktop app starts the command with the null device as its input. That is
// a character device but not a terminal: nobody can answer a question there, so
// the digest is the developer's answer, and without one nothing is written.
func TestRestoreWithTheNullDeviceAsInputDoesNotAsk(t *testing.T) {
	work, _, snap := restoreFixture(t)
	writeWork(t, work, "a.txt", "newer\n")
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { null.Close() })

	var out, stderr bytes.Buffer
	code := restoreMain([]string{snap.ID, "--overwrite-changed", "--json"}, null, &out, &stderr)
	if code != exitUsage || !strings.Contains(stderr.String(), "--conflicts-digest") || readWork(t, work, "a.txt") != "newer\n" {
		t.Fatalf("without a digest: %d %q %q", code, out.String(), stderr.String())
	}

	digest := previewDigest(t, snap.ID)
	out.Reset()
	stderr.Reset()
	code = restoreMain([]string{snap.ID, "--overwrite-changed", "--conflicts-digest", digest, "--json"}, null, &out, &stderr)
	d := decodeRestore(t, out.String())
	if code != exitOK || stderr.Len() != 0 || d.Result == nil || d.Result.Safety == "" || readWork(t, work, "a.txt") != "one edited\n" {
		t.Fatalf("with the digest: %d %q %q", code, out.String(), stderr.String())
	}
}

// The text form says what it did: a dry run "would", a run "did", and a file
// the snapshot did not have is "removed", not "restored".
func TestRestorePrintsWhatItWouldDoAndWhatItDid(t *testing.T) {
	work, home, _ := restoreFixture(t)
	// A tracked file deleted from the work tree before the snapshot is brought back
	// by the command, so restoring removes it again.
	writeWork(t, work, "c.txt", "three\n")
	restoreGit(t, work, "add", "-A")
	restoreGit(t, work, "commit", "-q", "-m", "c")
	if err := os.Remove(filepath.Join(work, "c.txt")); err != nil {
		t.Fatal(err)
	}
	writeWork(t, work, "a.txt", "one again edited\n")
	snap, err := snaps.Take(context.Background(), snaps.Options{Home: home, Session: "s2", Trigger: []string{"dangerous_commands/git-checkout-discard"}}, work)
	if err != nil {
		t.Fatal(err)
	}
	restoreGit(t, work, "checkout", "--", ".")

	_, out, _ := runRestore(t, snap.ID, "--dry-run")
	for _, want := range []string{"Would restore 1 file(s) the command left changed or removed, remove 1 it brought back; 0 changed after the command.", "restore   a.txt", "remove    c.txt"} {
		if !strings.Contains(out, want) {
			t.Fatalf("dry run missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Restores ") || strings.Contains(out, "Restored ") {
		t.Fatalf("a dry run says it restored:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(work, "c.txt")); err != nil {
		t.Fatal("a dry run removed a file")
	}

	_, out, _ = runRestore(t, snap.ID)
	for _, want := range []string{"Restored 1 file(s), removed 1.", "restored  a.txt", "removed   c.txt"} {
		if !strings.Contains(out, want) {
			t.Fatalf("restore missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Would restore") {
		t.Fatalf("a finished restore says would:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(work, "c.txt")); err == nil {
		t.Fatal("c.txt was not removed")
	}
}

// Nothing left to do at apply time still answers, with a result of zero.
func TestRestoreOfAnEmptyPlanReturnsAResult(t *testing.T) {
	_, _, snap := restoreFixture(t)
	if code, _, _ := runRestore(t, snap.ID); code != exitOK {
		t.Fatal("first restore failed")
	}
	code, out, _ := runRestore(t, snap.ID, "--json")
	d := decodeRestore(t, out)
	if code != exitOK || len(d.Plan) != 0 || d.Result == nil || d.Result.Restored == nil || d.Result.Deleted == nil ||
		d.Result.Refused == nil || d.Result.Failed == nil || len(d.Result.Restored) != 0 {
		t.Fatalf("empty plan: %d %q", code, out)
	}
	if !strings.Contains(out, `"result"`) {
		t.Fatalf("no result in %q", out)
	}
}
