package memhttptest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var skipDirs = map[string]bool{
	"." + "git":    true,
	"node_modules": true,
	"testdata":     true,
}

// TestMemhttptestStaysTestOnly is the tripwire the package doc promises.
func TestMemhttptestStaysTestOnly(t *testing.T) {
	root := repoRoot(t)
	offenders, err := nonTestImporters(root)
	if err != nil {
		t.Fatalf("walking %s: %v", root, err)
	}
	for _, o := range offenders {
		t.Errorf("%s is a NON-TEST file importing memhttptest. This package replaces http.DefaultTransport for the whole process; production code must never reach it.", o)
	}
}

func nonTestImporters(root string) ([]string, error) {
	const self = "github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"

	// testOnlyPackages are packages that are themselves test-only and therefore
	// may reach memhttptest from a non-_test.go file. Each one must carry its
	// own tripwire proving nothing in production imports IT; the entry is the
	// second link of a chain, never a hole. fakecore's is
	// TestFakecoreStaysTestOnly.
	testOnlyPackages := []string{
		"internal" + string(filepath.Separator) + "client" + string(filepath.Separator) + "fakecore" + string(filepath.Separator),
	}

	var offenders []string

	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			// A nested checkout owns its own guard and fakecore allowlist.
			if path != root && isRepoRoot(path) {
				if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), self) {
			rel, _ := filepath.Rel(root, path)
			for _, pkg := range testOnlyPackages {
				if strings.HasPrefix(rel, pkg) {
					return nil
				}
			}
			offenders = append(offenders, rel)
		}
		return nil
	})
	return offenders, err
}

func TestGuardExcludesIndependentCheckoutButKeepsProductionImports(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, ".claude", "worktrees", "other")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(root, "production.go"):   "package fixture\nimport _ \"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest\"\n",
		filepath.Join(nested, "production.go"): "package fixture\nimport _ \"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest\"\n",
		filepath.Join(nested, "go.mod"):        "module github.com/openbox-ai/openbox-shift-left\n",
		filepath.Join(nested, ".git"):          "gitdir: /disposable/worktree\n",
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	offenders, err := nonTestImporters(root)
	if err != nil || len(offenders) != 1 || offenders[0] != "production.go" {
		t.Fatalf("offenders=%v err=%v", offenders, err)
	}
}

// repoRoot the marker is the root go.mod.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for i := 0; i < 8; i++ {
		if isRepoRoot(dir) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatalf("no root go.mod found above %s; the guard would scan the wrong tree", dir)
	return ""
}

// isRepoRoot reports whether dir holds the repository's root go.mod. It checks
// the module PATH rather than the file's mere existence, so the walk cannot
// stop at some unrelated module that happens to sit above the checkout.
func isRepoRoot(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "module github.com/openbox-ai/openbox-shift-left" {
			return true
		}
	}
	return false
}
