package muse

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/snapshot"
)

func museGitWorkTreeWithEdit(t *testing.T) string {
	t.Helper()
	for _, field := range os.Environ() {
		name, _, _ := strings.Cut(field, "=")
		if name == "GIT_CONFIG_COUNT" || strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_") {
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	repo := t.TempDir()
	if canon, err := filepath.EvalSymlinks(repo); err == nil {
		repo = canon
	}
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
			"GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	run("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("committed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-q", "-m", "first")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("uncommitted work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return repo
}

// Muse takes a local worktree backup before an ATR-allowed discard reaches
// the independently configured Organization gate.
func TestMuseHookBacksUpAnATRAllowedDiscard(t *testing.T) {
	setHookEnv(t)
	t.Setenv("OPENBOX_SAFETY_PRESET", "lockdown")
	serveCore(t, fakecore.Script{Default: verdictJSON("allow", "")})
	repo := museGitWorkTreeWithEdit(t)
	payload := strings.ReplaceAll(strings.ReplaceAll(fixture(t, "pre-tool-use-bash", "s-snap-"), "ls -la", "git checkout -- ."), "/tmp/proj", repo)
	stdout, _ := runHook(t, "PreToolUse", payload)
	if strings.TrimSpace(stdout) != "" {
		t.Fatalf("Muse answered a local discard: %q", stdout)
	}
	ob, _ := devconfig.Home()
	if snaps, _ := snapshot.List(ob); len(snaps) != 1 || snaps[0].ToolUseID != "call_0001" {
		t.Fatalf("Muse did not record the expected backup: %+v", snaps)
	}
}

// Muse's "bash" and the other harnesses' "Bash" both support backups for
// ATR-allowed worktree discards.
func TestMuseShapedDiscardThroughTheGate(t *testing.T) {
	for name, tc := range map[string]struct {
		tool      string
		snapshots int
	}{"muse's own tool name": {"bash", 1}, "the gate's shell name": {"Bash", 1}} {
		t.Run(name, func(t *testing.T) {
			home := setHookEnv(t)
			t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
			if err := settings.Save(store.Dir(home), settings.File{Version: settings.FileVersion, Preset: "lockdown"}); err != nil {
				t.Fatal(err)
			}
			repo := museGitWorkTreeWithEdit(t)
			input, _ := json.Marshal(map[string]string{"command": "git checkout -- ."})
			var stdout, logs bytes.Buffer
			res := hookflow.SafetyGate(context.Background(), log.New(&logs, "", 0), &stdout, hookflow.SafetyInput{
				Personal: true, Provider: "muse", SessionRef: "muse-snapshot", Contract: contract, Tool: tc.tool, Input: input,
				Cwd: repo, ProjectRoot: repo, ToolUseID: "toolu_m2"})
			if res.Denied {
				t.Fatalf("the gate stopped a local discard: %q", stdout.String())
			}
			ob, _ := devconfig.Home()
			if snaps, _ := snapshot.List(ob); len(snaps) != tc.snapshots {
				t.Fatalf("%d snapshots in %s (test dir %s), want %d (gate log: %s)", len(snaps), ob, home, tc.snapshots, logs.String())
			}
		})
	}
}
