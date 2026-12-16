package git

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// homeWithStableCopy points the home folder at a temporary one and, when
// present is true, places a stable copy of the CLI in it.
func homeWithStableCopy(t *testing.T, present bool) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	stable := StableCLIPath(home)
	if present {
		if err := os.MkdirAll(filepath.Dir(stable), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stable, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return stable
}

func TestHookCommandPrefersTheStableCopy(t *testing.T) {
	const self = "/opt/plugin/bin/openbox"

	stable := homeWithStableCopy(t, false)
	if got := HookCommand(self); got != self {
		t.Fatalf("without a stable copy HookCommand = %q, want the installing binary %q", got, self)
	}

	if err := os.MkdirAll(stable, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := HookCommand(self); got != self {
		t.Fatalf("a directory at the stable path is not a CLI; HookCommand = %q, want %q", got, self)
	}

	stable = homeWithStableCopy(t, true)
	if runtime.GOOS != "windows" {
		if err := os.Chmod(stable, 0o644); err != nil {
			t.Fatal(err)
		}
		if got := HookCommand(self); got != self {
			t.Fatalf("the hook script skips a non-executable CLI; HookCommand = %q, want %q", got, self)
		}
		if err := os.Chmod(stable, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got := HookCommand(self); got != stable {
		t.Fatalf("HookCommand = %q, want the stable copy %q", got, stable)
	}
}

func hookCommandIn(t *testing.T, dir, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(body)
}

// An agent session starting from a copy other than the stable one records the
// stable copy, so the desktop app's check, which runs the stable copy, reads
// the hooks as installed. Hooks an earlier session wrote with its own copy's
// path are rewritten to the stable path at the next session start.
func TestInstallAmbientRecordsTheStableCopy(t *testing.T) {
	stable := homeWithStableCopy(t, true)
	r := newSetupRepo(t)
	dir, err := r.g.HooksDir()
	if err != nil {
		t.Fatal(err)
	}
	plugin := HookConfig{Command: "/opt/plugin/bin/openbox"}
	if err := InstallPostCommitHook(dir, plugin); err != nil {
		t.Fatal(err)
	}
	if err := InstallHook(dir, plugin); err != nil {
		t.Fatal(err)
	}
	if v, err := r.g.InspectHooks(HookConfig{Command: stable}); err != nil || v.Ready || !v.CanInstall {
		t.Fatalf("hooks naming another copy should need repair before the session start: %+v %v", v, err)
	}

	InstallAmbient(r.dir, t.Logf)

	for _, name := range []string{"prepare-commit-msg", "post-commit"} {
		body := hookCommandIn(t, dir, name)
		if !strings.Contains(body, shellQuote(stable)) || strings.Contains(body, plugin.Command) {
			t.Fatalf("%s does not record the stable copy:\n%s", name, body)
		}
	}
	v, err := r.g.InspectHooks(HookConfig{Command: HookCommand("/Applications/OpenBox.app/Contents/MacOS/openbox")})
	if err != nil || !v.Ready {
		t.Fatalf("status after the session start = %+v %v; want ready", v, err)
	}
}

// `openbox hook git install`, run from any copy, records the stable copy too.
func TestHookGitInstallRecordsTheStableCopy(t *testing.T) {
	stable := homeWithStableCopy(t, true)
	r := newSetupRepo(t)
	dir, err := r.g.HooksDir()
	if err != nil {
		t.Fatal(err)
	}

	runInstall(r.g, []string{"hook", "git", "prepare-commit-msg"}, t.Logf)

	for _, name := range []string{"prepare-commit-msg", "post-commit"} {
		if body := hookCommandIn(t, dir, name); !strings.Contains(body, shellQuote(stable)) {
			t.Fatalf("%s does not record the stable copy:\n%s", name, body)
		}
	}
}

func TestInstallAmbientWithoutStableCopyRecordsItself(t *testing.T) {
	homeWithStableCopy(t, false)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := newSetupRepo(t)
	dir, err := r.g.HooksDir()
	if err != nil {
		t.Fatal(err)
	}

	InstallAmbient(r.dir, t.Logf)

	for _, name := range []string{"prepare-commit-msg", "post-commit"} {
		if body := hookCommandIn(t, dir, name); !strings.Contains(body, shellQuote(self)) {
			t.Fatalf("%s does not record the installing binary %q:\n%s", name, self, body)
		}
	}
}
