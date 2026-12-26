//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

// storageApp points the storage verbs at a store of its own, with one ended
// session's scratch ready to collect, and returns the app and the paths.
func storageApp(t *testing.T) (run func(args ...string) (int, string, string), st *storage.Store, made, note string) {
	t.Helper()
	run, st, made, note, _ = storageAppWith(t, nil)
	return run, st, made, note
}

// storageAppWith is storageApp on the clock now (the real one when nil), and
// also returns the temporary folder everything is under.
func storageAppWith(t *testing.T, now func() time.Time) (run func(args ...string) (int, string, string), st *storage.Store, made, note, base string) {
	t.Helper()
	base = t.TempDir()
	st = storage.Open(filepath.Join(base, "home"))
	st.ScratchBase = filepath.Join(base, "scratch")
	st.Now = now
	prev := openStorage
	openStorage = func() (*storage.Store, error) { return st, nil }
	t.Cleanup(func() { openStorage = prev })

	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	scratch, _, err := st.Begin("codex", "thr-1", repo, repo)
	if err != nil {
		t.Fatal(err)
	}
	note = filepath.Join(scratch, "notes.txt")
	if err := os.WriteFile(note, []byte("scratch"), 0o600); err != nil {
		t.Fatal(err)
	}
	made = filepath.Join(base, "agent-out")
	in, _ := json.Marshal(map[string]string{"command": "mkdir " + made})
	c := storage.Call{ToolUseID: "c1", Tool: "Bash", Input: in, Cwd: repo, ProjectDir: repo}
	if err := st.Pre("codex", "thr-1", c); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(made, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := st.Post("codex", "thr-1", c); err != nil {
		t.Fatal(err)
	}
	run = func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		a := &app{stdout: &out, stderr: &errb, getenv: os.Getenv}
		code := a.runStorage(args)
		return code, out.String(), errb.String()
	}
	return run, st, made, note, base
}

func TestStorageCollectStatusRestoreEmpty(t *testing.T) {
	run, store, made, note := storageApp(t)
	// Seed an older installation's mixed trash to verify recovery after upgrade.
	col, err := store.Collect("codex", "thr-1")
	if err != nil || len(col.Trashed) != 2 {
		t.Fatalf("legacy trash: %+v %v", col, err)
	}
	for _, p := range []string{made, note} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("%s still there after collect", p)
		}
	}

	code, out, _ := run("status", "--json")
	var st storage.Status
	if code != exitOK || json.Unmarshal([]byte(out), &st) != nil {
		t.Fatalf("status = %d %q", code, out)
	}
	if st.SchemaVersion != 1 || len(st.Trash) != 2 || st.TrashBytes != int64(len("scratch")) || len(st.Sessions) != 1 || st.Sessions[0].EndedAt == nil {
		t.Fatalf("status = %+v", st)
	}
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("status --json is not one line: %q", out)
	}

	code, out, _ = run("restore", "--all", "--json")
	var res struct {
		SchemaVersion int            `json:"schema_version"`
		Restored      []storage.Item `json:"restored"`
		Failed        []any          `json:"failed"`
	}
	if code != exitOK || json.Unmarshal([]byte(out), &res) != nil || len(res.Restored) != 2 || len(res.Failed) != 0 {
		t.Fatalf("restore = %d %q", code, out)
	}
	if b, err := os.ReadFile(note); err != nil || string(b) != "scratch" {
		t.Fatalf("restored note = %q %v", b, err)
	}
	if info, err := os.Stat(made); err != nil || !info.IsDir() {
		t.Fatalf("restored folder: %v", err)
	}
}

func TestStorageEmptyRefusesWithoutASelection(t *testing.T) {
	run, st, _, _ := storageApp(t)
	col, err := st.Collect("codex", "thr-1")
	if err != nil || len(col.Trashed) != 2 {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"empty"}, {"empty", "--all", "--json"}, {"empty", col.Trashed[0].ID}} {
		if code, _, _ := run(args...); code == exitOK {
			t.Fatal("unconfirmed permanent empty")
		}
	}
	if items, err := st.Items(); err != nil || len(items) != 2 {
		t.Fatal("trash changed")
	}
}

func TestStorageRestoreNamesWhatFailed(t *testing.T) {
	run, st, made, _ := storageApp(t)
	col, err := st.Collect("codex", "thr-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(made, 0o700); err != nil { // something is there again
		t.Fatal(err)
	}
	var id string
	for _, it := range col.Trashed {
		if it.OriginalPath == made {
			id = it.ID
		}
	}
	code, out, errs := run("restore", id, "--json")
	if code != exitError || !strings.Contains(out, `"failed":[{"id":"`+id+`"`) || !strings.Contains(errs, "not restored "+id) {
		t.Fatalf("restore over an existing path = %d %q %q", code, out, errs)
	}
}

func TestStorageConfig(t *testing.T) {
	run, st, _, _ := storageApp(t)
	code, out, _ := run("config", "--retention-days", "3", "--session-tmpdir", "off", "--json")
	if code != exitOK || !strings.Contains(out, `"retention_days":3`) || !strings.Contains(out, `"session_tmpdir":false`) || !strings.Contains(out, `"cleanup":true`) {
		t.Fatalf("config = %d %q", code, out)
	}
	if c, _ := st.LoadConfig(); c.RetentionDays != 3 || c.SessionTmpdir {
		t.Fatalf("saved config = %+v", c)
	}
	if code, _, _ := run("config", "--retention-days", "0", "--cleanup", "maybe"); code != exitUsage {
		t.Fatalf("a bad on/off = %d", code)
	}
	if code, _, _ := run("config", "--retention-days", "9999"); code != exitError {
		t.Fatalf("an out-of-range retention = %d", code)
	}
}

// The resource lane's housekeeping purges the trash at once and records it.
func TestStorageHousekeepingPurgesOnTheLaneTick(t *testing.T) {
	home := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		storageHousekeeping(ctx, home, slog.New(slog.NewTextHandler(io.Discard, nil)), func() bool { return false })
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for storage.Open(home).LastPurge() == nil && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if storage.Open(home).LastPurge() == nil {
		t.Fatal("the lane tick did not purge")
	}
}
