package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestCommandGitDirs(t *testing.T) {
	cwd := "/work/a"
	cases := []struct {
		command string
		want    []string
	}{
		{`git commit -m "x"`, []string{"/work/a"}},
		{`cd ../b && git commit -m x`, []string{"/work/b"}},
		{`git -C sub -C deeper status`, []string{"/work/a/sub/deeper"}},
		{`git -C /abs/repo commit`, []string{"/abs/repo"}},
		{`git -Csub log`, []string{"/work/a/sub"}},
		{`git -c user.name=x commit`, []string{"/work/a"}},
		{`git add . && git commit -m x`, []string{"/work/a"}},
		{`git -C "" status`, []string{"/work/a"}},
		{`ls -la`, nil},
		{`echo git commit`, nil},
		{`git -C "$DIR" commit`, nil},
	}
	for _, c := range cases {
		if got := CommandGitDirs(c.command, cwd); !slices.Equal(got, c.want) {
			t.Errorf("CommandGitDirs(%q) = %v, want %v", c.command, got, c.want)
		}
	}
	if got := CommandGitDirs("git status", "relative"); got != nil {
		t.Errorf("a relative cwd resolved %v; it must resolve nothing", got)
	}
}

// The hooks land in the repository the command runs git in, not the one the
// session started in.
func TestInstallForCommand_InstallsIntoTheRepoGitRunsIn(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	parent := t.TempDir()
	repo := filepath.Join(parent, "sibling")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := (Git{Dir: repo}).run("init", "-q"); err != nil {
		t.Skipf("git init: %v", err)
	}
	InstallForCommand(`git -C sibling commit -m x`, parent, t.Logf)
	for _, hook := range []string{"prepare-commit-msg", "post-commit"} {
		info, err := os.Stat(filepath.Join(repo, ".git", "hooks", hook))
		if err != nil {
			t.Fatalf("%s not installed: %v", hook, err)
		}
		if info.Mode()&0o111 == 0 {
			t.Errorf("%s is not executable", hook)
		}
	}
}
