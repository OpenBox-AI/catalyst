package hookflow

import (
	"bytes"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// componentRepo is a one-commit repo with src/components/Button.tsx.
func componentRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "src", "components"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "components", "Button.tsx"),
		[]byte("export function Button({ label, onClick }) { return <button>{label}</button>; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "-A"},
		{"-c", "user.name=openbox-test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "init"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func captureIndexSpawn(t *testing.T) *[][]string {
	t.Helper()
	var got [][]string
	prevSelf, prevStart := indexSelfOverride, indexStart
	indexSelfOverride = "/opt/openbox/bin/openbox"
	indexStart = func(c *exec.Cmd) error { got = append(got, c.Args); return nil }
	t.Cleanup(func() { indexSelfOverride, indexStart = prevSelf, prevStart })
	return &got
}

func indexNames(t *testing.T, repo string) []string {
	t.Helper()
	idx, err := constraints.LoadIndex(repo)
	if err != nil {
		t.Fatalf("LoadIndex: %v", err)
	}
	var names []string
	for _, c := range idx.Components {
		names = append(names, c.Name)
	}
	return names
}

func TestWarmIndexSpawnsBuilderOnCacheMissOnly(t *testing.T) {
	logger := log.New(&bytes.Buffer{}, "", 0)
	repo := componentRepo(t)
	root, err := constraints.RepoRoot(repo)
	if err != nil {
		t.Fatal(err)
	}

	goalEnv(t, false)
	spawned := captureIndexSpawn(t)
	WarmIndex(logger, "claude-code", repo)
	if len(*spawned) != 0 {
		t.Fatalf("local_constraints off spawned %q", *spawned)
	}

	goalEnv(t, true)
	WarmIndex(logger, "claude-code", filepath.Join(repo, "src"))
	WarmIndex(logger, "claude-code", t.TempDir()) // not a repo
	want := "/opt/openbox/bin/openbox lms index --repo " + root
	if len(*spawned) != 1 || strings.Join((*spawned)[0], " ") != want {
		t.Fatalf("spawned %q, want one %q", *spawned, want)
	}

	if _, _, err := constraints.RebuildIndex(repo); err != nil {
		t.Fatal(err)
	}
	WarmIndex(logger, "claude-code", repo)
	if len(*spawned) != 1 {
		t.Errorf("a cached index still spawned a builder: %q", *spawned)
	}
}

func TestMaybeRefreshIndexAddsNewComponent(t *testing.T) {
	goalEnv(t, true)
	repo := componentRepo(t)
	if _, _, err := constraints.RebuildIndex(repo); err != nil {
		t.Fatal(err)
	}
	nb := filepath.Join(repo, "src", "components", "NewButton.tsx")
	if err := os.WriteFile(nb, []byte("export const NewButton = ({ label }) => <button>{label}</button>;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(repo, "src", "Page.tsx") // not under components/
	if err := os.WriteFile(other, []byte("export function Page() { return <main />; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct{ tool, path string }{
		{"Read", nb},     // not a write
		{"Write", other}, // outside components/
		{"Write", filepath.Join(repo, "src", "components", "styles.css")},
	} {
		if err := MaybeRefreshIndex(repo, c.tool, c.path); err != nil {
			t.Errorf("%s %s: %v", c.tool, c.path, err)
		}
	}
	if got := indexNames(t, repo); strings.Join(got, ",") != "Button" {
		t.Fatalf("index changed by a non-refreshing call: %v", got)
	}

	// A relative path is taken from cwd.
	if err := MaybeRefreshIndex(filepath.Join(repo, "src"), "Write", "components/NewButton.tsx"); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got := indexNames(t, repo); strings.Join(got, ",") != "Button,NewButton" {
		t.Errorf("after refresh: %v, want Button,NewButton", got)
	}
	if top := constraints.TopK(mustLoad(t, repo), "NewButton", []string{"label"}, 1); len(top) != 1 || top[0].Name != "NewButton" {
		t.Errorf("the refreshed component is not retrievable: %+v", top)
	}

}

func mustLoad(t *testing.T, repo string) constraints.Index {
	t.Helper()
	idx, err := constraints.LoadIndex(repo)
	if err != nil {
		t.Fatal(err)
	}
	return idx
}
