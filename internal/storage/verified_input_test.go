//go:build darwin || linux || windows

package storage

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestStorageVerifiedInput(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := Open(filepath.Join(root, "home"))
	path := filepath.Join(root, "input")
	write := func(p, v string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(path, "first")
	pins := map[string]string{"input": fmt.Sprintf("%x", sha256.Sum256([]byte("first")))}
	var dirs sync.Map
	inspect := func(dir string) error {
		data, err := os.ReadFile(filepath.Join(dir, "input"))
		if err != nil || string(data) != "first" {
			return fmt.Errorf("unverified input %v", err)
		}
		dirs.Store(dir, true)
		return nil
	}
	var group sync.WaitGroup
	for range 5 {
		group.Go(func() {
			if err := s.WithVerifiedInput("cpu", pins, root, inspect); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	var cached string
	dirs.Range(func(k, v any) bool {
		if cached != "" {
			t.Error("duplicate publication")
		}
		cached = k.(string)
		return true
	})
	if cached == "" {
		t.Fatal("no admission")
	}
	if err := s.WithVerifiedInput("cpu", pins, "", inspect); err != nil {
		t.Fatal(err)
	}
	if err := s.WithVerifiedInput("gpu", pins, "", inspect); err == nil {
		t.Fatal("cross-variant reuse")
	}
	write(filepath.Join(cached, "input"), "damaged")
	if err := s.WithVerifiedInput("cpu", pins, "", inspect); err == nil {
		t.Fatal("corrupt hit")
	}
	if err := s.WithVerifiedInput("cpu", pins, root, inspect); err != nil {
		t.Fatal(err)
	}
	write(path, "second")
	if err := s.WithVerifiedInput("cpu", pins, root, inspect); err == nil {
		t.Fatal("wrong digest admitted")
	}
	pins["input"] = fmt.Sprintf("%x", sha256.Sum256([]byte("second")))
	if err := s.WithVerifiedInput("cpu", pins, root, func(dir string) error {
		if dir == cached {
			t.Error("digest collision")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
