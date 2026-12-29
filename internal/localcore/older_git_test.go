package localcore

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
)

const (
	standInGitReal = "OPENBOX_TEST_STAND_IN_GIT"
	standInGitMode = "OPENBOX_TEST_STAND_IN_GIT_MODE"
)

// standInGit runs the real Git, except that `worktree list` answers as the
// mode says. The test binary itself is the stand-in, so it runs on Windows too.
func standInGit(real string) int {
	args := os.Args[1:]
	if off := gitexec.Args(); len(args) > len(off) && slices.Equal(args[:len(off)], off) {
		args = args[len(off):]
	}
	if len(args) > 1 && args[0] == "worktree" && args[1] == "list" {
		nul := slices.Contains(args, "-z")
		switch mode := os.Getenv(standInGitMode); {
		case mode == "broken":
			fmt.Fprintln(os.Stderr, "fatal: cannot read the worktrees")
			return 128
		case mode == "other-switch" && nul:
			fmt.Fprintln(os.Stderr, "error: unknown option `porcelain'")
			return 129
		case nul:
			// Older Git translates this message unless the caller asks otherwise.
			if os.Getenv("LC_ALL") != "C" {
				fmt.Fprintln(os.Stderr, "Fehler: Unbekannter Schalter `z'")
				return 129
			}
			fmt.Fprintln(os.Stderr, "error: unknown switch `z'\nusage: git worktree list [<options>]")
			return 129
		case mode == "then-broken":
			fmt.Fprintln(os.Stderr, "fatal: cannot read the worktrees")
			return 128
		case mode == "quoted":
			fmt.Print("worktree \"/tmp/quoted\\tpath\"\nHEAD 0000000000000000000000000000000000000000\ndetached\n\n")
			return 0
		}
	}
	cmd := exec.Command(real, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// useOlderGit puts the stand-in first on PATH. Set up repositories before it.
func useOlderGit(t *testing.T, mode string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git unavailable")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir, name := t.TempDir(), "git"
	if runtime.GOOS == "windows" {
		name = "git.exe"
	}
	in, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv(standInGitReal, real)
	t.Setenv(standInGitMode, mode)
	t.Cleanup(gitexec.SetForTest(filepath.Join(dir, name)))
	t.Setenv("LC_ALL", "de_DE.UTF-8")
}

func TestOlderGitReadsTheSameWorktrees(t *testing.T) {
	root, linked, legacy, _ := repoStoreFixture(t)
	seedRepoStoreLegacy(t, legacy)
	gone := filepath.Join(t.TempDir(), "gone")
	repoStoreGit(t, root, "worktree", "add", "--detach", gone)
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(t.TempDir(), "locked é tree")
	repoStoreGit(t, root, "worktree", "add", "--detach", locked)
	repoStoreGit(t, root, "worktree", "lock", "--reason", "two\nlines", locked)
	writeFile(t, filepath.Join(root, ".git", "worktrees", ".DS_Store"), "not a worktree")
	want, err := RegisteredWorktrees(t.Context(), linked)
	if err != nil || len(want) != 3 {
		t.Fatalf("worktrees with the installed Git = %q, %v", want, err)
	}

	useOlderGit(t, "")
	got, err := RegisteredWorktrees(t.Context(), linked)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("worktrees = %q, %v; want %q", got, err, want)
	}
	if got, want := CheckoutRepo("developer", linked), LocalRepo("developer", root); got != want {
		t.Fatalf("local repo = %q; want %q", got, want)
	}
	active, err := RepoRulePath(linked)
	if err != nil {
		t.Fatal(err)
	}
	assertStoreFile(t, active, worktreeRuleText)
}

// The rule files stay unverified, which blocks, unless Git rejected only -z.
func TestOlderGitKeepsOtherFailuresBlocking(t *testing.T) {
	for _, mode := range []string{"broken", "other-switch", "then-broken", "quoted"} {
		t.Run(mode, func(t *testing.T) {
			root, _, legacy, _ := repoStoreFixture(t)
			seedRepoStoreLegacy(t, legacy)
			useOlderGit(t, mode)
			assertRuleFilesUnverified(t, root)
		})
	}
}

// Without -z a line break in a path is the same byte as the end of a line, so
// one folder name can read as another worktree or hide its own.
func TestOlderGitRefusesAPathWithALineBreak(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows paths cannot hold a line break")
	}
	for name, folder := range map[string]string{
		"attribute": "tree\nbare",
		"record":    "tree\nHEAD 0000000000000000000000000000000000000000\ndetached\n\nworktree /other",
	} {
		t.Run("linked "+name, func(t *testing.T) {
			root, _, legacy, _ := repoStoreFixture(t)
			seedRepoStoreLegacy(t, legacy)
			odd := filepath.Join(t.TempDir(), folder)
			if err := os.MkdirAll(filepath.Dir(odd), 0o700); err != nil {
				t.Fatal(err)
			}
			repoStoreGit(t, root, "worktree", "add", "--detach", odd)
			useOlderGit(t, "")
			assertRuleFilesUnverified(t, root)
		})
	}
	t.Run("main", func(t *testing.T) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("Git unavailable")
		}
		root := filepath.Join(t.TempDir(), "main\nbare")
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
		repoStoreGit(t, root, "init", "-q", "--template=")
		useOlderGit(t, "")
		assertRuleFilesUnverified(t, root)
	})
}

func assertRuleFilesUnverified(t *testing.T, checkout string) {
	t.Helper()
	if got, err := RegisteredWorktrees(t.Context(), checkout); err == nil {
		t.Errorf("worktrees = %q without an error", got)
	}
	var broken *RuleFileError
	if _, err := RepoRulePath(checkout); !errors.As(err, &broken) {
		t.Errorf("rule path error = %v; want a rule file error", err)
	}
	if _, err := os.Stat(filepath.Join(checkout, ".git", rulefile.PrivateRepoStoreDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an unverified checkout got a rule store: %v", err)
	}
	if got, want := CheckoutRepo("developer", checkout), LocalRepo("developer", checkout); got != want {
		t.Errorf("local repo = %q; want %q", got, want)
	}
}
