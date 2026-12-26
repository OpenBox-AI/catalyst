package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

func TestRejectUnmanagedBuilds(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OPENBOX_JEV_PILOT_ROOT", root)
	for _, tc := range []struct{ release, bundle, target string }{
		{"1", "", "aarch64-apple-darwin"},
		{"", root, "aarch64-apple-darwin"},
		{"", "", "bash"},
	} {
		t.Setenv("OPENBOX_RELEASE_BUILD", tc.release)
		t.Setenv("OPENBOX_JEV_BUNDLE_DIR", tc.bundle)
		t.Setenv("OPENBOX_JEV_GPU", "0")
		if err := run([]string{tc.target}); err == nil {
			t.Fatal("accepted unmanaged build")
		}
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("unexpected state %v, %v", entries, err)
	}
}

func TestIsolatedScorerHandoff(t *testing.T) {
	if !storage.Supported {
		t.Skip("storage identity unavailable")
	}
	t.Chdir("../../..")
	t.Setenv("OPENBOX_RELEASE_BUILD", "")
	t.Setenv("OPENBOX_JEV_GPU", "0")
	outside := t.TempDir()
	t.Setenv("OPENBOX_HOME", outside)
	t.Setenv(storage.EnvScratchDir, outside)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"closed", "cancelled"} {
		t.Run(state, func(t *testing.T) {
			root := t.TempDir()
			w, err := start(root)
			if err != nil {
				t.Fatal(err)
			}
			name := "openbox-jev"
			if runtime.GOOS == "windows" {
				name += ".exe"
			}
			if state == "closed" {
				if err := os.WriteFile(filepath.Join(w.Dir, name), payload, 0700); err != nil {
					t.Fatal(err)
				}
			}
			dest := t.TempDir()
			err = stage(w, runtime.GOOS, runtime.GOARCH, dest, false)
			if (err == nil) != (state == "closed") {
				t.Fatalf("handoff for %s: %v", state, err)
			}
			if state == "closed" {
				if data, err := os.ReadFile(filepath.Join(dest, name)); err != nil || !bytes.Equal(data, payload) {
					t.Fatalf("staged bytes differ: %v", err)
				}
			}
			runs, err := os.ReadDir(root)
			if err != nil || len(runs) != 1 {
				t.Fatalf("isolated run %v, %v", runs, err)
			}
			s := storage.Open(filepath.Join(root, runs[0].Name(), "home"))
			sess, err := s.Session("jev-development", "packaging")
			if err != nil || sess == nil || len(sess.Operations) != 1 || sess.Operations[0].State != state {
				t.Fatalf("ledger %v, %v", sess, err)
			}
		})
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("shared storage modified %v, %v", entries, err)
	}
}
