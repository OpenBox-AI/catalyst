//go:build !windows

package testrun

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestInputRootPinsDirectoryAcrossPathSwap(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(parent, "root")
	outside := filepath.Join(parent, "outside")
	writeInput(t, rootPath, "value.go", "original")
	writeInput(t, outside, "value.go", "outside")
	root, err := openInputRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := os.Rename(rootPath, rootPath+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, rootPath); err != nil {
		t.Fatal(err)
	}
	f, _, err := root.OpenRegular("value.go", MaxInputFileBytes)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	raw, err := io.ReadAll(f)
	if err != nil || string(raw) != "original" {
		t.Fatalf("read swapped root: %q %v", raw, err)
	}
	if reopened, err := openInputRoot(rootPath); err == nil {
		reopened.Close()
		t.Fatal("new root open followed substituted symlink")
	}
}

func TestInputRootRejectsAncestorAndLeafSwaps(t *testing.T) {
	for _, component := range []string{"ancestor", "leaf"} {
		t.Run(component, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			writeInput(t, dir, "nested/value.go", "original")
			outside, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			writeInput(t, outside, "value.go", "outside")
			root, err := openInputRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			target := filepath.Join(dir, "nested")
			link := outside
			if component == "leaf" {
				target = filepath.Join(target, "value.go")
				link = filepath.Join(outside, "value.go")
			}
			// Swap only after the trusted root is opened, at the exact boundary
			// where a pathname-based check followed by open was vulnerable.
			if err := os.Rename(target, target+"-moved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(link, target); err != nil {
				t.Fatal(err)
			}
			f, _, err := root.OpenRegular("nested/value.go", MaxInputFileBytes)
			if err == nil {
				f.Close()
				t.Fatal("followed substituted input component")
			}
		})
	}
}
