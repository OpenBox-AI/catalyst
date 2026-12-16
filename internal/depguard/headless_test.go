package depguard

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Hooks stay headless: a hook call behaves the same whether the desktop app
// is installed, running or deleted. The app drives the CLI; the CLI never
// looks for the app. These markers are how a dependency on it would show up:
// a path into the app's directory, or a variable the app would set.
//
// Built by concatenation so this file is not itself a match.
var appMarkers = []string{"desk" + "top/", "OPENBOX_" + "DESKTOP"}

// appReferences lists `file:line` for every non-test Go line under dirs
// (relative to root) that names the desktop app.
func appReferences(root string, dirs ...string) ([]string, error) {
	var hits []string
	for _, d := range dirs {
		err := filepath.WalkDir(filepath.Join(root, d), func(path string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for i, line := range strings.Split(string(b), "\n") {
				for _, m := range appMarkers {
					if strings.Contains(line, m) {
						rel, _ := filepath.Rel(root, path)
						hits = append(hits, rel+":"+strconv.Itoa(i+1))
						break
					}
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(hits)
	return hits, nil
}

func TestCLIDoesNotDependOnTheDesktopApp(t *testing.T) {
	hits, err := appReferences(repoRoot(t), "cmd", "internal")
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	if len(hits) > 0 {
		t.Errorf("the CLI must work with no desktop app present; these lines refer to it:\n  %s", strings.Join(hits, "\n  "))
	}
}

func TestAppReferencesFindsAMarker(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("cmd/x/main.go", "package main\n\nvar _ = \"OPENBOX_"+"DESKTOP\"\n")
	write("internal/y/y.go", "package y\n\n// see ../../desk"+"top/src\n")
	write("internal/y/y_test.go", "package y\n\nvar _ = \"desk"+"top/\"\n")
	write("internal/y/notes.md", "desk"+"top/\n")

	hits, err := appReferences(root, "cmd", "internal")
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	want := []string{filepath.Join("cmd", "x", "main.go") + ":3", filepath.Join("internal", "y", "y.go") + ":3"}
	if strings.Join(hits, ",") != strings.Join(want, ",") {
		t.Errorf("hits = %v, want %v", hits, want)
	}
}
