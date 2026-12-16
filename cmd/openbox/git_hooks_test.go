package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
)

func gitHooksTestRepo(t *testing.T) string {
	t.Helper()
	isolateHomeOnly(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", dir, "init", "-q")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("initialize repo: %v: %s", err, out)
	}
	return dir
}

func TestGitHooksMachineStatusAndInstall(t *testing.T) {
	dir := gitHooksTestRepo(t)
	for i, verb := range []string{"status", "install", "status"} {
		a, out, errb := testApp(nil)
		if code := a.run([]string{"git-hooks", verb, "--repo", dir, "--json"}); code != exitOK {
			t.Fatalf("%s exit=%d stderr=%s", verb, code, errb)
		}
		docs := requireMachineLines(t, out.String())
		if len(docs) != 1 {
			t.Fatalf("expected one status document, got %d", len(docs))
		}
		var status obgit.HookSetup
		if err := json.Unmarshal(out.Bytes(), &status); err != nil {
			t.Fatal(err)
		}
		if status.Repository != dir || !filepath.IsAbs(status.HooksDir) || len(status.Hooks) != 2 {
			t.Fatalf("incomplete setup contract: %+v", status)
		}
		wantReady := i > 0
		if status.Ready != wantReady || status.CanInstall == wantReady {
			t.Fatalf("%s status=%+v; want ready=%v", verb, status, wantReady)
		}
		if errb.Len() != 0 {
			t.Fatalf("unexpected stderr: %s", errb)
		}
	}
}

// The app runs the stable copy, so setup run from any other copy records the
// stable copy too, and the app's own check reads the hooks as installed.
func TestGitHooksInstallRecordsTheStableCopy(t *testing.T) {
	dir := gitHooksTestRepo(t)
	home := os.Getenv("HOME")
	t.Setenv("USERPROFILE", home) // os.UserHomeDir reads it on Windows
	stable := obgit.StableCLIPath(home)
	if err := os.MkdirAll(filepath.Dir(stable), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stable, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	a, _, errb := testApp(nil)
	if code := a.run([]string{"git-hooks", "install", "--repo", dir, "--json"}); code != exitOK {
		t.Fatalf("install exit=%d stderr=%s", code, errb)
	}
	g := obgit.Git{Dir: dir}
	hooksDir, err := g.HooksDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"prepare-commit-msg", "post-commit"} {
		body, err := os.ReadFile(filepath.Join(hooksDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), "'"+stable+"'") {
			t.Fatalf("%s does not record the stable copy %s:\n%s", name, stable, body)
		}
	}
	if v, err := g.InspectHooks(obgit.HookConfig{Command: stable}); err != nil || !v.Ready {
		t.Fatalf("the stable copy's check = %+v %v; want ready", v, err)
	}
}

func TestGitHooksRequiresExplicitAbsoluteRepository(t *testing.T) {
	gitHooksTestRepo(t)
	for _, args := range [][]string{
		{"git-hooks"},
		{"git-hooks", "remove"},
		{"git-hooks", "status", "--json"},
		{"git-hooks", "install", "--json"},
		{"git-hooks", "status", "--repo", ".", "--json"},
		{"git-hooks", "install", "--repo", "relative/repo", "--json"},
		{"git-hooks", "status", "--repo", t.TempDir(), "unexpected", "--json"},
		{"git-hooks", "status", "--repo", t.TempDir(), "--json"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			a, out, errb := testApp(nil)
			if code := a.run(args); code == exitOK {
				t.Fatalf("invalid request accepted: %v", args)
			}
			if out.Len() != 0 || errb.Len() == 0 {
				t.Fatalf("error output stdout=%s stderr=%s", out, errb)
			}
		})
	}
}

func TestGitHooksReportsConflictWithoutReplacingHooks(t *testing.T) {
	dir := gitHooksTestRepo(t)
	hooks := filepath.Join(dir, ".git", "hooks")
	path := filepath.Join(hooks, "post-commit")
	body := []byte("#!/bin/sh\n# Team-managed hook\nexit 0\n")
	if err := os.WriteFile(path, body, 0o755); err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"git-hooks", "status", "--repo", dir, "--json"}); code != exitOK {
		t.Fatalf("status exit=%d stderr=%s", code, errb)
	}
	var status obgit.HookSetup
	if err := json.Unmarshal(out.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.Ready || status.CanInstall || len(status.Hooks) != 2 || status.Hooks[1].State != "conflict" {
		t.Fatalf("conflict not represented: %+v", status)
	}
	a, _, errb = testApp(nil)
	if code := a.run([]string{"git-hooks", "install", "--repo", dir, "--json"}); code == exitOK {
		t.Fatal("install silently accepted conflict")
	}
	if !strings.Contains(errb.String(), "preserved") {
		t.Fatalf("missing preservation guidance: %s", errb)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(body) {
		t.Fatalf("foreign hook changed: %q %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(hooks, "prepare-commit-msg")); !os.IsNotExist(err) {
		t.Fatalf("partial installation occurred: %v", err)
	}
}

func TestGitHooksAttributionIsProviderScopedAndReadOnly(t *testing.T) {
	dir := gitHooksTestRepo(t)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	local, err := identity.Ensure(home)
	if err != nil {
		t.Fatal(err)
	}
	path, err := devconfig.DevConfigPathFor("codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(devconfig.DevConfig{Mode: devconfig.ModeStandalone, AgentID: local.AgentID})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	seedCredentials(t, "claude-code")
	before, _ := os.ReadFile(identity.Path(home))
	for _, tc := range []struct{ tool, state, mode string }{
		{"codex", "local_ready", "standalone"}, {"claude-code", "cloud_ready", "cloud"}, {"muse", "unavailable", "cloud"},
	} {
		a, out, errb := testApp(nil)
		if code := a.run([]string{"git-hooks", "status", "--repo", dir, "--provider", tc.tool, "--json"}); code != exitOK {
			t.Fatalf("%s: %d %s", tc.tool, code, errb)
		}
		var doc gitHooksDocument
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if doc.Attribution == nil || doc.Attribution.Provider != tc.tool || doc.Attribution.State != tc.state || doc.Attribution.Mode != tc.mode {
			t.Fatalf("%s: %+v", tc.tool, doc.Attribution)
		}
		if tc.state == "local_ready" && !strings.Contains(doc.Attribution.Detail, "on this computer") {
			t.Fatalf("expected platform-neutral local attribution: %q", doc.Attribution.Detail)
		}
		if doc.Ready {
			t.Fatal("identity readiness falsely asserted installed hooks")
		}
	}
	after, _ := os.ReadFile(identity.Path(home))
	if string(before) != string(after) {
		t.Fatal("status modified local identity")
	}
	if err := os.Remove(identity.Path(home)); err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"git-hooks", "install", "--repo", dir, "--provider", "codex", "--json"}); code != exitOK {
		t.Fatalf("install: %d %s", code, errb)
	}
	var doc gitHooksDocument
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if !doc.Ready || doc.Attribution == nil || doc.Attribution.State != "unavailable" {
		t.Fatalf("installed hooks must not hide missing identity: %+v", doc)
	}
	if _, err := os.Stat(identity.Path(home)); !os.IsNotExist(err) {
		t.Fatalf("hook setup created identity: %v", err)
	}
}

func TestGitHooksRejectsUnsupportedProviderBeforeInstalling(t *testing.T) {
	dir := gitHooksTestRepo(t)
	a, _, _ := testApp(nil)
	if a.run([]string{"git-hooks", "install", "--repo", dir, "--provider", "../codex", "--json"}) == exitOK {
		t.Fatal("unsupported provider accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "hooks", "prepare-commit-msg")); !os.IsNotExist(err) {
		t.Fatalf("hook written before provider validation: %v", err)
	}
}
