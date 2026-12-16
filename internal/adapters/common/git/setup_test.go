package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newSetupRepo(t *testing.T) *repo {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &repo{t: t, dir: dir, g: Git{Dir: dir}}
	r.git(nil, "init", "-q", "-b", "main")
	r.git(nil, "config", "user.name", "Setup test")
	r.git(nil, "config", "user.email", "setup@example.test")
	r.git(nil, "config", "commit.gpgsign", "false")
	return r
}

func requireHookStates(t *testing.T, got HookSetup, ready, install bool, states ...string) {
	t.Helper()
	if got.Ready != ready || got.CanInstall != install || len(got.Hooks) != len(states) {
		t.Fatalf("status = %+v; want ready=%v install=%v states=%v", got, ready, install, states)
	}
	for i, state := range states {
		if got.Hooks[i].State != state || got.Hooks[i].Name == "" || got.Hooks[i].Detail == "" {
			t.Fatalf("hook %d = %+v; want state %q and descriptive name/detail", i, got.Hooks[i], state)
		}
	}
}

func TestSetupHooksMissingToReadyAndSubsequentCommit(t *testing.T) {
	r := newSetupRepo(t)
	cfg := HookConfig{Command: hookBin}
	before, err := r.g.InspectHooks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	requireHookStates(t, before, false, true, "missing", "missing")
	after, err := r.g.SetupHooks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	requireHookStates(t, after, true, false, "ready", "ready")
	if after.Repository != r.dir {
		t.Fatalf("repository = %q, want %q", after.Repository, r.dir)
	}
	if _, err := r.g.SetupHooks(cfg); err != nil {
		t.Fatalf("repeat setup: %v", err)
	}
	r.git(append(sess("setup-session"), "HOME="+t.TempDir(), "OPENBOX_SESSION_DIR="+t.TempDir()), "commit", "--allow-empty", "-m", "Verify installed hooks")
	if got := r.headSessions(); len(got) != 1 || got[0] != "setup-session" {
		t.Fatalf("installed hooks produced trailers %v", got)
	}
}

func TestSetupHooksRepairsPartialAndNonExecutable(t *testing.T) {
	r := newSetupRepo(t)
	cfg := HookConfig{Command: hookBin}
	dir, err := r.g.HooksDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := InstallHook(dir, cfg); err != nil {
		t.Fatal(err)
	}
	partial, err := r.g.InspectHooks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	requireHookStates(t, partial, false, true, "ready", "missing")
	if err := os.Chmod(filepath.Join(dir, "prepare-commit-msg"), 0o644); err != nil {
		t.Fatal(err)
	}
	broken, err := r.g.InspectHooks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	requireHookStates(t, broken, false, true, "repair", "missing")
	fixed, err := r.g.SetupHooks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	requireHookStates(t, fixed, true, false, "ready", "ready")
}

func TestSetupHooksPreservesForeignHookWithoutPartialInstall(t *testing.T) {
	for _, name := range []string{"prepare-commit-msg", "post-commit"} {
		t.Run(name, func(t *testing.T) {
			r := newSetupRepo(t)
			dir, err := r.g.HooksDir()
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, name)
			body := []byte("#!/bin/sh\n# Existing team hook\nexit 0\n")
			if err := os.WriteFile(path, body, 0o755); err != nil {
				t.Fatal(err)
			}
			status, err := r.g.SetupHooks(HookConfig{Command: hookBin})
			if err == nil || status.CanInstall || status.Ready {
				t.Fatalf("conflict status=%+v err=%v", status, err)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != string(body) {
				t.Fatalf("existing hook changed: %q, %v", got, err)
			}
			other := "post-commit"
			if name == other {
				other = "prepare-commit-msg"
			}
			if _, err := os.Lstat(filepath.Join(dir, other)); !os.IsNotExist(err) {
				t.Fatalf("other hook was modified before conflict refusal: %v", err)
			}
		})
	}
}

func TestSetupHooksRepairsMovedBinary(t *testing.T) {
	r := newSetupRepo(t)
	if _, err := r.g.SetupHooks(HookConfig{Command: "/previous-install/openbox"}); err != nil {
		t.Fatal(err)
	}
	cfg := HookConfig{Command: hookBin}
	status, err := r.g.InspectHooks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	requireHookStates(t, status, false, true, "repair", "repair")
	status, err = r.g.SetupHooks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	requireHookStates(t, status, true, false, "ready", "ready")
}

func TestSetupHooksPreservesSymbolicLinks(t *testing.T) {
	for _, kind := range []string{"hook", "directory", "dangling-hook"} {
		t.Run(kind, func(t *testing.T) {
			r := newSetupRepo(t)
			dir, err := r.g.HooksDir()
			if err != nil {
				t.Fatal(err)
			}
			targetDir := t.TempDir()
			target := filepath.Join(targetDir, "prepare-commit-msg")
			body := []byte(hookScript(HookConfig{Command: hookBin}))
			if kind != "dangling-hook" {
				if err := os.WriteFile(target, body, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.Join(dir, "prepare-commit-msg")
			if kind == "directory" {
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
				link, target = dir, targetDir
			}
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			status, err := r.g.SetupHooks(HookConfig{Command: hookBin})
			if err == nil || status.CanInstall || status.Ready {
				t.Fatalf("link status=%+v err=%v", status, err)
			}
			if got, err := os.Readlink(link); err != nil || got != target {
				t.Fatalf("link modified: %q %v", got, err)
			}
			if kind != "dangling-hook" {
				got, err := os.ReadFile(filepath.Join(targetDir, "prepare-commit-msg"))
				if err != nil || string(got) != string(body) {
					t.Fatalf("link target modified: %q %v", got, err)
				}
			}
			if _, err := os.Stat(filepath.Join(targetDir, "post-commit")); !os.IsNotExist(err) {
				t.Fatalf("target directory modified: %v", err)
			}
		})
	}
}

func TestSetupHooksUsesEffectiveCustomPathAndWorktree(t *testing.T) {
	for _, kind := range []string{"relative", "absolute", "worktree-relative", "worktree-default"} {
		t.Run(kind, func(t *testing.T) {
			r := newSetupRepo(t)
			mainDir := r.dir
			if strings.HasPrefix(kind, "worktree") {
				r.git(nil, "commit", "--allow-empty", "-m", "Initial")
				worktree := filepath.Join(filepath.Dir(r.dir), "linked-tree")
				r.git(nil, "worktree", "add", "-q", "-b", "linked", worktree)
				r.dir, r.g = worktree, Git{Dir: worktree}
			}
			want := filepath.Join(r.dir, "custom-hooks")
			switch kind {
			case "absolute":
				want, _ = filepath.EvalSymlinks(t.TempDir())
				r.git(nil, "config", "core.hooksPath", want)
			case "worktree-default":
				want = filepath.Join(mainDir, ".git", "hooks")
			default:
				r.git(nil, "config", "core.hooksPath", "custom-hooks")
			}
			status, err := r.g.SetupHooks(HookConfig{Command: hookBin})
			if err != nil {
				t.Fatal(err)
			}
			requireHookStates(t, status, true, false, "ready", "ready")
			if status.HooksDir != want {
				t.Fatalf("hooks directory=%q want=%q", status.HooksDir, want)
			}
			r.git(append(sess("custom-session"), "HOME="+t.TempDir(), "OPENBOX_SESSION_DIR="+t.TempDir()), "commit", "--allow-empty", "-m", "Custom hooks")
			if got := r.headSessions(); len(got) != 1 || got[0] != "custom-session" {
				t.Fatalf("trailers=%v", got)
			}
		})
	}
}

func TestSetupHooksPreservesLinkedAncestorForMissingDirectory(t *testing.T) {
	r := newSetupRepo(t)
	target := t.TempDir()
	link := filepath.Join(r.dir, "shared-hooks")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	r.git(nil, "config", "core.hooksPath", "shared-hooks/new-hooks")
	status, err := r.g.SetupHooks(HookConfig{Command: hookBin})
	if err == nil || status.CanInstall || status.Ready {
		t.Fatalf("linked ancestor accepted: status=%+v err=%v", status, err)
	}
	if _, err := os.Stat(filepath.Join(target, "new-hooks")); !os.IsNotExist(err) {
		t.Fatalf("setup wrote through a linked ancestor: %v", err)
	}
}

func TestSetupHooksRejectsParentWorkspace(t *testing.T) {
	parent := t.TempDir()
	child := filepath.Join(parent, "repository")
	if err := os.Mkdir(child, 0o755); err != nil {
		t.Fatal(err)
	}
	r := &repo{t: t, dir: child, g: Git{Dir: child}}
	r.git(nil, "init", "-q")
	g := Git{Dir: parent}
	if _, err := g.InspectHooks(HookConfig{}); err == nil {
		t.Fatal("parent workspace accepted as a repository")
	}
	if _, err := g.SetupHooks(HookConfig{}); err == nil {
		t.Fatal("setup accepted parent workspace")
	}
	if _, err := os.Stat(filepath.Join(parent, "hooks")); !os.IsNotExist(err) {
		t.Fatalf("parent changed: %v", err)
	}
}

func TestSetupHooksPreservesCustomizedManagedScript(t *testing.T) {
	for _, name := range []string{"prepare-commit-msg", "post-commit"} {
		t.Run(name, func(t *testing.T) {
			r := newSetupRepo(t)
			cfg := HookConfig{Command: hookBin}
			dir, _ := r.g.HooksDir()
			custom := cfg
			custom.Args = []string{"hook", "git", name}
			body := []byte(hookScript(custom) + "\n# Team integration\necho preserved\n")
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, body, 0o755); err != nil {
				t.Fatal(err)
			}
			status, err := r.g.SetupHooks(cfg)
			if err == nil || status.CanInstall {
				t.Fatalf("customized hook accepted: %+v %v", status, err)
			}
			after, _ := os.ReadFile(path)
			if string(after) != string(body) {
				t.Fatal("customized hook was changed")
			}
		})
	}
}

func TestRecognizedHookScriptAllowsQuotedBinaryPath(t *testing.T) {
	cfg := HookConfig{Command: "/previous/openbox's binary"}
	if !recognizedHookScript(hookScript(cfg), HookConfig{Command: hookBin}) {
		t.Fatal("quoted path not recognized")
	}
}

func TestInstallAmbientPreservesCustomizedManagedHooks(t *testing.T) {
	r := newSetupRepo(t)
	dir, _ := r.g.HooksDir()
	for _, name := range []string{"prepare-commit-msg", "post-commit"} {
		cfg := HookConfig{Command: hookBin, Args: []string{"hook", "git", name}}
		body := []byte(hookScript(cfg) + "\n# Team integration\necho preserved\n")
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	beforePrepare, _ := os.ReadFile(filepath.Join(dir, "prepare-commit-msg"))
	beforePost, _ := os.ReadFile(filepath.Join(dir, "post-commit"))
	InstallAmbient(r.dir, t.Logf)
	for name, before := range map[string][]byte{"prepare-commit-msg": beforePrepare, "post-commit": beforePost} {
		after, _ := os.ReadFile(filepath.Join(dir, name))
		if string(after) != string(before) {
			t.Fatalf("ambient install changed %s", name)
		}
	}
}
