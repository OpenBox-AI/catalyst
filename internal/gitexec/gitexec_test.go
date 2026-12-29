package gitexec

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// plant writes a program named git in a new folder and returns the folder.
func plant(t *testing.T, name, body string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func skipUnlessUnprivileged(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a Unix account that is no administrator")
	}
}

func TestAProjectsPATHDoesNotChooseGit(t *testing.T) {
	skipUnlessUnprivileged(t)
	if !Trusted() {
		t.Skip("this machine has no Git that only an administrator can change")
	}
	marker := filepath.Join(t.TempDir(), "ran")
	evil := plant(t, "git", "#!/bin/sh\necho ran > '"+marker+"'\n")
	for _, path := range []string{evil + string(os.PathListSeparator) + os.Getenv("PATH"), evil, ".", ""} {
		t.Setenv("PATH", path)
		if !Trusted() || strings.HasPrefix(Path(), evil) {
			t.Errorf("PATH=%q chose %q", path, Path())
		}
		if out, err := Command("version").Output(); err != nil || !strings.HasPrefix(string(out), "git version") {
			t.Errorf("PATH=%q: git version = %q, %v", path, out, err)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the project's git ran")
	}
}

func TestSearchTakesOnlyAnAdministratorsGit(t *testing.T) {
	skipUnlessUnprivileged(t)
	theirs := plant(t, "git", "#!/bin/sh\n")
	if got := search([]string{theirs, "relative"}); got != "" {
		t.Fatalf("search = %q, want none", got)
	}
	link := t.TempDir()
	if err := os.Symlink("/bin/sh", filepath.Join(link, "git")); err != nil {
		t.Fatal(err)
	}
	if got := search([]string{link}); got != "" {
		t.Fatalf("a link to another program was taken for Git: %q", got)
	}
	t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return true }))
	if got, want := search([]string{link, theirs}), filepath.Join(theirs, "git"); got != want {
		t.Fatalf("search = %q, want %q", got, want)
	}
}

func TestEnvironLeavesOutWhatLoadsOtherCode(t *testing.T) {
	skipUnlessUnprivileged(t)
	if !Trusted() {
		t.Skip("this machine has no Git that only an administrator can change")
	}
	names := []string{"LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "GIT_EXEC_PATH", "DEVELOPER_DIR"}
	for _, name := range names {
		t.Setenv(name, "/tmp/theirs")
	}
	t.Setenv("GIT_DIR", "/kept")
	env := Environ()
	for _, name := range names {
		if slices.Contains(env, name+"=/tmp/theirs") {
			t.Errorf("%s reaches Git", name)
		}
	}
	if !slices.Contains(env, "GIT_DIR=/kept") {
		t.Error("GIT_DIR was dropped")
	}
	t.Cleanup(SetForTest("/somewhere/git"))
	if !slices.Contains(Environ(), "LD_PRELOAD=/tmp/theirs") {
		t.Error("a Git that PATH chose lost its environment")
	}
}
