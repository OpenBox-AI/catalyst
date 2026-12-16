//go:build !windows

package constraints

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// normaliseWithin runs Normalise on the real reader and fails if it does not
// return within d: a hook read that blocks or reads without bound hangs the
// gate until the harness kills it.
func normaliseWithin(t *testing.T, d time.Duration, tool string, input any, cwd string) []FileChange {
	t.Helper()
	raw, _ := json.Marshal(input)
	done := make(chan []FileChange, 1)
	go func() { done <- Normalise(tool, raw, cwd, nil) }()
	select {
	case got := <-done:
		return got
	case <-time.After(d):
		t.Fatalf("Normalise(%s) did not return within %v", tool, d)
		return nil
	}
}

func changeFor(t *testing.T, changes []FileChange, path string) FileChange {
	t.Helper()
	for _, fc := range changes {
		if fc.Path == path {
			return fc
		}
	}
	t.Fatalf("no change for %s in %+v", path, changes)
	return FileChange{}
}

func TestReviewFix_NormaliseFIFORedirectDoesNotBlock(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "p")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	got := normaliseWithin(t, time.Second, "Bash", map[string]string{"command": "echo hi > p; rm -rf src"}, dir)
	fc := changeFor(t, got, fifo)
	if fc.Coverage != CoverageUnavailable || !strings.Contains(fc.Reason, "not a regular file") {
		t.Errorf("FIFO target: coverage %q reason %q, want unavailable naming the file type", fc.Coverage, fc.Reason)
	}
	// The Write tool on the same FIFO takes the same path.
	got = normaliseWithin(t, time.Second, "Write", map[string]string{"file_path": fifo, "content": "x"}, dir)
	if fc := changeFor(t, got, fifo); fc.Coverage != CoverageUnavailable {
		t.Errorf("Write to a FIFO: coverage %q, want unavailable", fc.Coverage)
	}
}

func TestReviewFix_NormaliseDevZeroSymlinkDoesNotReadForever(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "z")
	if err := os.Symlink("/dev/zero", link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	got := normaliseWithin(t, time.Second, "Bash", map[string]string{"command": "echo x > z"}, dir)
	if fc := changeFor(t, got, link); fc.Coverage != CoverageUnavailable {
		t.Errorf("/dev/zero symlink: coverage %q reason %q, want unavailable", fc.Coverage, fc.Reason)
	}
}

func TestReviewFix_NormaliseOversizeFileIsBounded(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big.ts")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	// Sparse: no disk is used, but reading it whole means gigabytes.
	if err := f.Truncate(6 << 30); err != nil {
		f.Close()
		t.Skipf("truncate: %v", err)
	}
	f.Close()
	got := normaliseWithin(t, time.Second, "Write", map[string]string{"file_path": big, "content": "b"}, dir)
	if fc := changeFor(t, got, big); fc.Coverage != CoveragePathOnly || !strings.Contains(fc.Reason, "512 KiB") {
		t.Errorf("oversize file: coverage %q reason %q, want path_only over 512 KiB", fc.Coverage, fc.Reason)
	}
}

func TestReviewFix_ReadRegularRefusesNonRegular(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "p")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	for _, p := range []string{fifo, "/dev/zero", dir} {
		start := time.Now()
		if _, err := ReadRegular(p, MaxChangeBody); err == nil {
			t.Errorf("ReadRegular(%s) read a non-regular file", p)
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("ReadRegular(%s) took %v", p, d)
		}
	}
	ok := filepath.Join(dir, "ok.txt")
	if err := os.WriteFile(ok, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadRegular(ok, 5); err != nil || string(b) != "hello" {
		t.Errorf("ReadRegular(regular) = %q %v", b, err)
	}
	if _, err := ReadRegular(ok, 4); err == nil {
		t.Error("ReadRegular read a file over its limit")
	}
}
