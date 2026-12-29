package constraints

import (
	"os"
	"path/filepath"
	"testing"
)

// core.fsmonitor names a program git starts when it reads the index. The
// checkout's own configuration sets it, so building the component index,
// which a session start does, must never start it.
func TestTheComponentIndexNeverStartsTheRepositorysMonitorProgram(t *testing.T) {
	root := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := runGit(root, args...); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(root, "A.tsx"), []byte("export function A() { return <div/> }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "x")
	marker := filepath.Join(t.TempDir(), "monitor-ran")
	monitor := filepath.Join(t.TempDir(), "monitor.sh")
	if err := os.WriteFile(monitor, []byte("#!/bin/sh\necho ran >> '"+filepath.ToSlash(marker)+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run("config", "core.fsmonitor", filepath.ToSlash(monitor))
	// Without this the test could pass because this git ignores the setting.
	run("-c", "core.fsmonitor="+filepath.ToSlash(monitor), "status", "--porcelain")
	if err := os.Remove(marker); err != nil {
		t.Fatalf("git did not start the configured monitor: %v", err)
	}
	if _, err := BuildIndex(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("building the component index started the repository's monitor program")
	}
}
