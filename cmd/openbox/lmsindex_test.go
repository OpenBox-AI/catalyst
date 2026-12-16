package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func lmsIndexRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "src", "components"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "components", "Button.tsx"),
		[]byte("export function Button({ label }) { return <button>{label}</button>; }\n"), 0o644); err != nil {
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

func TestLMSIndexVerbBuildsAndCaches(t *testing.T) {
	home := isolateHome(t)
	repo := lmsIndexRepo(t)

	a, out, errb := testApp(nil)
	if code := a.run([]string{"lms", "index", "--repo", repo}); code != exitOK {
		t.Fatalf("lms index exit %d, stderr %q", code, errb.String())
	}
	if !strings.HasPrefix(out.String(), "indexed 1 components at ") || !strings.Contains(out.String(), filepath.Join(home, "index")) {
		t.Errorf("stdout %q", out.String())
	}
	if !constraints.IndexCached(repo) {
		t.Error("no cached index after the verb ran")
	}
	if got, _ := devconfig.Home(); got != home {
		t.Errorf("home %s, want %s", got, home)
	}
}

func TestLMSIndexVerbSecondBuilderExits(t *testing.T) {
	home := isolateHome(t)
	repo := lmsIndexRepo(t)
	locks := func() []string {
		m, _ := filepath.Glob(filepath.Join(home, "index", "*.lock"))
		return m
	}
	// A first build creates the lock file; hold it as a running builder would.
	a, _, _ := testApp(nil)
	if code := a.run([]string{"lms", "index", "--repo", repo}); code != exitOK || len(locks()) != 1 {
		t.Fatalf("first build exit %d, locks %v", code, locks())
	}
	held := flock.New(locks()[0])
	if ok, err := held.TryLock(); !ok || err != nil {
		t.Fatalf("take lock: %v %v", ok, err)
	}
	defer held.Unlock()
	a, out, errb := testApp(nil)
	if code := a.run([]string{"lms", "index", "--repo", repo}); code != exitOK || out.Len() != 0 || !strings.Contains(errb.String(), "another build") {
		t.Errorf("second builder: exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
}

func TestLMSIndexVerbRejectsBadInput(t *testing.T) {
	isolateHome(t)
	for _, args := range [][]string{
		{"lms", "index"},
		{"lms", "index", "--repo", filepath.Join(t.TempDir(), "missing")},
		{"lms", "index", "--repo", t.TempDir()}, // not a git repo
		{"lms", "index", "--repo", ".", "extra"},
	} {
		a, _, errb := testApp(nil)
		if code := a.run(args); code == exitOK || errb.Len() == 0 {
			t.Errorf("%v: exit %d, stderr %q", args, code, errb.String())
		}
	}
}
