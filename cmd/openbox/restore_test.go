package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	snaps "github.com/openbox-ai/openbox-shift-left/internal/snapshot"
)

func restoreGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func restoreFixture(t *testing.T) (work, home string, snap snaps.Snapshot) {
	t.Helper()
	home = t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	work = t.TempDir()
	restoreGit(t, work, "init", "-q", "-b", "main")
	for name, body := range map[string]string{"a.txt": "one\n", "b.txt": "two\n"} {
		if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	restoreGit(t, work, "add", "-A")
	restoreGit(t, work, "commit", "-q", "-m", "first")
	for name, body := range map[string]string{"a.txt": "one edited\n", "b.txt": "two edited\n"} {
		if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The gate hands the snapshot the command it precedes, so that the result the
	// command leaves is known when the restore is planned.
	snap, err := snaps.Take(context.Background(), snaps.Options{Home: home, Session: "s1", Trigger: []string{"dangerous_commands/git-checkout-discard"},
		Discards: [][]string{{"git", "checkout", "--", "."}}}, work)
	if err != nil {
		t.Fatal(err)
	}
	restoreGit(t, work, "checkout", "--", ".")
	return work, home, snap
}

func runRestore(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := restoreMain(args, nil, &out, &errb)
	return code, out.String(), errb.String()
}

// previewDigest is the conflicts_digest a developer's dry run reports.
func previewDigest(t *testing.T, id string) string {
	t.Helper()
	code, out, errOut := runRestore(t, id, "--dry-run", "--json")
	var doc struct {
		Digest string `json:"conflicts_digest"`
	}
	if err := json.Unmarshal([]byte(out), &doc); code != exitOK || err != nil {
		t.Fatalf("dry run: %d %v %q %q", code, err, out, errOut)
	}
	return doc.Digest
}

func TestRestoreListAndRestore(t *testing.T) {
	work, _, snap := restoreFixture(t)
	code, out, errOut := runRestore(t, "--list")
	if code != exitOK || !strings.Contains(out, snap.ID) || !strings.Contains(out, "git-checkout-discard") {
		t.Fatalf("list: %d %q %q", code, out, errOut)
	}
	code, out, _ = runRestore(t, "--list", "--json")
	var listed struct {
		Snapshots []snaps.Snapshot `json:"snapshots"`
	}
	if err := json.Unmarshal([]byte(out), &listed); code != exitOK || err != nil || len(listed.Snapshots) != 1 {
		t.Fatalf("list --json: %d %v %q", code, err, out)
	}

	// A dry run changes nothing.
	code, out, _ = runRestore(t, snap.ID[:8], "--dry-run")
	if code != exitOK || !strings.Contains(out, "a.txt") {
		t.Fatalf("dry run: %d %q", code, out)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "a.txt")); string(b) != "one\n" {
		t.Fatal("a dry run changed a file")
	}

	code, out, errOut = runRestore(t, snap.ID[:8])
	if code != exitOK {
		t.Fatalf("restore: %d %q %q", code, out, errOut)
	}
	for name, want := range map[string]string{"a.txt": "one edited\n", "b.txt": "two edited\n"} {
		if b, _ := os.ReadFile(filepath.Join(work, name)); string(b) != want {
			t.Fatalf("%s = %q", name, b)
		}
	}
	// Run again: nothing left to do.
	if _, out, _ = runRestore(t, snap.ID); !strings.Contains(out, "Nothing to restore") {
		t.Fatalf("second restore: %q", out)
	}
}

func TestRestoreRefusesNewerWorkUnlessConfirmed(t *testing.T) {
	work, _, snap := restoreFixture(t)
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("newer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runRestore(t, snap.ID)
	if code != exitOK || !strings.Contains(out, "--overwrite-changed") || !strings.Contains(out, "left alone") {
		t.Fatalf("restore: %d %q", code, out)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "a.txt")); string(b) != "newer\n" {
		t.Fatal("newer work was overwritten without --overwrite-changed")
	}
	if b, _ := os.ReadFile(filepath.Join(work, "b.txt")); string(b) != "two edited\n" {
		t.Fatal("the untouched file was not restored")
	}
	code, out, _ = runRestore(t, snap.ID, "--overwrite-changed", "--conflicts-digest", previewDigest(t, snap.ID))
	if code != exitOK || !strings.Contains(out, "saved as snapshot") {
		t.Fatalf("overwrite: %d %q", code, out)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "a.txt")); string(b) != "one edited\n" {
		t.Fatalf("a.txt = %q", b)
	}
}

// The desktop app reads `--json` as one versioned object on one line.
func TestRestoreJSONIsOneVersionedLine(t *testing.T) {
	work, _, snap := restoreFixture(t)
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("newer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oneLine := func(out string) map[string]any {
		t.Helper()
		if strings.Count(strings.TrimSuffix(out, "\n"), "\n") != 0 || !strings.HasSuffix(out, "\n") {
			t.Fatalf("not one line: %q", out)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatal(err)
		}
		if doc["schema_version"] != float64(1) {
			t.Fatalf("schema_version = %v", doc["schema_version"])
		}
		return doc
	}
	_, out, _ := runRestore(t, "--list", "--json")
	oneLine(out)

	code, out, _ := runRestore(t, snap.ID, "--dry-run", "--json")
	doc := oneLine(out)
	plan, _ := doc["plan"].([]any)
	if code != exitOK || doc["dry_run"] != true || doc["result"] != nil || len(plan) != 2 {
		t.Fatalf("dry run: %d %q", code, out)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "b.txt")); string(b) != "two\n" {
		t.Fatal("a dry run changed a file")
	}

	code, out, _ = runRestore(t, snap.ID, "--json")
	doc = oneLine(out)
	res, _ := doc["result"].(map[string]any)
	refused, _ := res["refused"].([]any)
	if code != exitOK || doc["dry_run"] != false || len(refused) != 1 || refused[0] != "a.txt" {
		t.Fatalf("restore: %d %q", code, out)
	}

	code, out, _ = runRestore(t, snap.ID, "--overwrite-changed", "--conflicts-digest", previewDigest(t, snap.ID), "--json")
	doc = oneLine(out)
	res, _ = doc["result"].(map[string]any)
	if code != exitOK || res["safety_snapshot"] == nil || res["safety_snapshot"] == "" {
		t.Fatalf("overwrite: %d %q", code, out)
	}

	// Nothing left to do: the plan is an empty list, not null.
	_, out, _ = runRestore(t, snap.ID, "--dry-run", "--json")
	if plan, ok := oneLine(out)["plan"].([]any); !ok || len(plan) != 0 {
		t.Fatalf("empty plan: %q", out)
	}
}

// restoreGoldenLine is a `--json` document with what differs from run to run (commit ids, the work tree's
// path, times, trees) set to fixed values, pretty-printed for review. The desktop app's tests parse these
// exact documents (`desktop/scripts/sync-fixtures.sh` copies them).
func restoreGoldenLine(t *testing.T, line string) string {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(line), &doc); err != nil {
		t.Fatal(err)
	}
	snap := doc["snapshot"].(map[string]any)
	for k := range snap {
		switch k {
		case "id", "repo", "created", "files", "trigger":
		default:
			delete(snap, k)
		}
	}
	snap["id"] = "3fa9c1d2b4e6"
	snap["repo"] = "/workspace/app"
	snap["created"] = "2026-11-30T09:00:00Z"
	if res, ok := doc["result"].(map[string]any); ok && res["safety_snapshot"] != nil {
		res["safety_snapshot"] = "9d8c7b6a5f40"
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw) + "\n"
}

func TestRestoreJSONGoldens(t *testing.T) {
	work, _, snap := restoreFixture(t)
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("newer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name string
		args []string
	}{
		{"dry-run", []string{snap.ID, "--dry-run", "--json"}},
		{"diff", []string{snap.ID, "--diff", "a.txt", "--json"}},
		{"diff-restored-file", []string{snap.ID, "--diff", "b.txt", "--json"}},
		{"restored", []string{snap.ID, "--json"}},
		{"overwritten", []string{snap.ID, "--overwrite-changed", "--conflicts-digest", previewDigest(t, snap.ID), "--json"}},
		{"nothing-to-restore", []string{snap.ID, "--dry-run", "--json"}},
	} {
		code, out, errOut := runRestore(t, step.args...)
		if code != exitOK {
			t.Fatalf("%s: %d %q", step.name, code, errOut)
		}
		todayGolden(t, "restore/"+step.name+".json.golden", restoreGoldenLine(t, out))
	}
}

func TestRestoreUnknownSnapshotAndUsage(t *testing.T) {
	restoreFixture(t)
	if code, _, errOut := runRestore(t, "ffffffffffff"); code != exitError || !strings.Contains(errOut, "no snapshot starts with") {
		t.Fatalf("unknown id: %d %q", code, errOut)
	}
	if code, _, errOut := runRestore(t, "ab"); code != exitError || !strings.Contains(errOut, "too short") {
		t.Fatalf("short id: %d %q", code, errOut)
	}
	if code, _, _ := runRestore(t); code != exitUsage {
		t.Fatalf("no arguments: %d", code)
	}
}

// --diff reads one file of the plan, even inside an agent session (it writes nothing), and refuses a
// path the restore would not change or a flag that writes.
func TestRestoreDiffOnlyReadsPlannedFiles(t *testing.T) {
	work, _, snap := restoreFixture(t)
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("newer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDECODE", "1")
	if code, out, errOut := runRestore(t, snap.ID, "--diff", "a.txt"); code != exitOK || !strings.Contains(out, "-newer\n") {
		t.Fatalf("diff: %d %q %q", code, out, errOut)
	}
	if got, err := os.ReadFile(filepath.Join(work, "a.txt")); err != nil || string(got) != "newer\n" {
		t.Fatalf("a diff changed the file: %q %v", got, err)
	}
	if code, _, errOut := runRestore(t, snap.ID, "--diff", "not-in-plan.txt", "--json"); code != exitUsage || !strings.Contains(errOut, "does not change") {
		t.Fatalf("unplanned path: %d %q", code, errOut)
	}
	if code, _, _ := runRestore(t, snap.ID, "--diff", "a.txt", "--overwrite-changed"); code != exitUsage {
		t.Fatalf("--diff with --overwrite-changed: %d", code)
	}
}
