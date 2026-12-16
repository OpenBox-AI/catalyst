//go:build unix

package systemscan

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func testRoot(t *testing.T) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func putFile(t *testing.T, name string, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSafeReaderContractManifest(t *testing.T) {
	root := testRoot(t)
	real := filepath.Join(root, "real")
	putFile(t, real, "123456")
	for name, target := range map[string]string{"file-link": "real", "loop": "loop", "dir-link": root, "broken-link": "missing"} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	socketDir, err := os.MkdirTemp("/tmp", "obx-scan-socket-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(socketDir) })
	socketDir, err = filepath.EvalSymlinks(socketDir)
	if err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(socketDir, "sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	if err := unix.Mkfifo(filepath.Join(root, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(root, "binary"), "he\x00lo!")
	putFile(t, filepath.Join(root, "invalid"), "\xff")
	limits := DefaultLimits()
	limits.TextBytes, limits.StructuredBytes = 5, 5
	for _, tc := range []struct {
		name, path string
		exact      bool
		want       SkipReason
		truncated  bool
	}{
		{"text-prefix", "real", false, "", true},
		{"structured-whole", "real", true, Oversize, false},
		{"skill-final-symlink", "file-link", false, Symlink, false},
		{"config-final-symlink", "file-link", true, Oversize, false},
		{"config-parent-symlink", "dir-link/real", true, Symlink, false},
		{"loop", "loop", true, Symlink, false},
		{"broken-link", "broken-link", true, Raced, false},
		{"fifo", "pipe", false, SpecialFile, false},
		{"directory", ".", false, SpecialFile, false},
		{"missing", "missing", false, Absent, false},
		{"binary", "binary", false, InvalidText, false},
		{"invalid-utf8", "invalid", false, InvalidText, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSafeReader(context.Background(), limits)
			done := make(chan readResult, 1)
			go func() { done <- r.read(filepath.Join(root, tc.path), tc.exact) }()
			select {
			case got := <-done:
				if got.reason != tc.want || got.truncated != tc.truncated {
					t.Fatalf("got %q truncated=%t, want %q truncated=%t", got.reason, got.truncated, tc.want, tc.truncated)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("read blocked")
			}
		})
	}
	t.Run("special-socket-and-device", func(t *testing.T) {
		for _, name := range []string{socketPath, "/dev/null"} {
			if got := newSafeReader(context.Background(), limits).read(name, false); got.reason != SpecialFile {
				t.Fatalf("%s: %q", name, got.reason)
			}
		}
	})
	t.Run("swap-and-permission", func(t *testing.T) {
		dir := filepath.Join(root, "swap")
		child := filepath.Join(dir, "SKILL.md")
		putFile(t, child, "hello")
		for _, tc := range []struct {
			name   string
			reason SkipReason
			open   func(string, bool, bool) (*os.File, error)
		}{
			{"permission", Permission, func(string, bool, bool) (*os.File, error) { return nil, os.ErrPermission }},
			{"disappearance", Raced, func(string, bool, bool) (*os.File, error) { return nil, errRaced }},
			{"parent swap", Symlink, func(path string, dirFlag, link bool) (*os.File, error) {
				if err := os.Rename(dir, dir+"-old"); err != nil {
					return nil, err
				}
				if err := os.Symlink(dir+"-old", dir); err != nil {
					return nil, err
				}
				return openCandidate(path, dirFlag, link)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := newSafeReader(context.Background(), limits)
				r.open = tc.open
				if got := r.read(child, false); got.reason != tc.reason {
					t.Fatalf("got %q want %q", got.reason, tc.reason)
				}
			})
		}
	})
	t.Run("shared-budget", func(t *testing.T) {
		limits.TotalBytes = 5
		r := newSafeReader(context.Background(), limits)
		if got := r.read(real, false); got.reason != "" || !got.truncated || r.bytes != 5 {
			t.Fatalf("first read: %+v, bytes=%d", got, r.bytes)
		}
		putFile(t, filepath.Join(root, "other"), "ok")
		if got := r.read(filepath.Join(root, "other"), false); got.reason != ByteBudget {
			t.Fatalf("got %q", got.reason)
		}
	})
	t.Run("prefix-boundaries", func(t *testing.T) {
		for _, tc := range []struct {
			input, want string
			cap         int64
			reason      SkipReason
			truncated   bool
		}{
			{"hello\x00", "hello", 5, "", true}, {"abcd€", "abcd", 5, "", true}, {"abc€", "abc", 5, "", true},
			{"ab€x", "ab€", 5, "", true}, {"€x", "", 1, "", true}, {"\xffabcde", "", 5, InvalidText, false},
			{"\x80\x80aaaa", "", 5, InvalidText, false}, {"a\xe2\x82", "", 5, InvalidText, false},
		} {
			name := filepath.Join(root, "prefix")
			putFile(t, name, tc.input)
			prefixLimits := limits
			prefixLimits.TextBytes = tc.cap
			got := newSafeReader(context.Background(), prefixLimits).read(name, false)
			if string(got.data) != tc.want || got.reason != tc.reason || got.truncated != tc.truncated {
				t.Errorf("%q at %d: %q, %q, truncated=%t", tc.input, tc.cap, got.data, got.reason, got.truncated)
			}
		}
	})
	t.Run("deadline", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if got := newSafeReader(ctx, limits).read(real, false); got.reason != TimeBudget {
			t.Fatalf("got %q", got.reason)
		}
	})
	t.Run("directory-budget", func(t *testing.T) {
		limits.DirectoryEntries = 1
		if names, reason := newSafeReader(context.Background(), limits).children(root); reason != EntryBudget || len(names) != 0 {
			t.Fatalf("%v %s", names, reason)
		}
	})
	t.Run("changed-shared-file", func(t *testing.T) {
		path := filepath.Join(root, "cache-race")
		putFile(t, path, "first")
		r := newSafeReader(context.Background(), limits)
		if got := r.read(path, false); got.reason != "" {
			t.Fatalf("first read: %s", got.reason)
		}
		putFile(t, path, "second")
		if got := r.read(path, false); got.reason != Raced {
			t.Fatalf("changed cached file: %q", got.reason)
		}
	})
}
