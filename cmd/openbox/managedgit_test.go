package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// The compiled engine starts neither the monitor program a repository names
// in its Git settings, nor a git that a project puts first in PATH.
func TestCompiledHookStartsNoProgramTheProjectChose(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in programs are shell scripts")
	}
	m := newManagedMachine(t)
	off := false
	repo := filepath.Join(m.root, "monitored")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = repo, m.environment(nil)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	script := func(path, marker string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\necho ran >> '"+marker+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	started := func(marker string) bool {
		_, err := os.Stat(marker)
		return err == nil
	}
	if err := os.WriteFile(filepath.Join(repo, "A.tsx"), []byte("export function A() { return <div/> }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("init", "-q")
	git("add", ".")
	git("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "start")
	monitored, substituted := filepath.Join(m.root, "monitor-ran"), filepath.Join(m.root, "substitute-ran")
	monitor, bin := filepath.Join(m.root, "monitor.sh"), filepath.Join(m.root, "bin")
	script(monitor, monitored)
	script(filepath.Join(bin, "git"), substituted)
	git("config", "core.fsmonitor", monitor)
	// Without this the test could pass because this git ignores the setting.
	git("status", "--porcelain")
	if !started(monitored) {
		t.Fatal("git did not start the configured monitor")
	}
	if err := os.Remove(monitored); err != nil {
		t.Fatal(err)
	}

	hook := func(t *testing.T, tool, event string, fields map[string]any, extra map[string]string) {
		t.Helper()
		body := map[string]any{
			"hook_event_name": event, "session_id": "git-" + tool, "cwd": repo, "turn_id": "turn-1", "permission_mode": "default",
		}
		for k, v := range fields {
			body[k] = v
		}
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), m.engine, "hook", tool, managedHookArg, event)
		cmd.Dir, cmd.Env, cmd.Stdin = repo, m.environment(extra), bytes.NewReader(payload)
		m.children.track(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", event, err, out)
		}
	}
	for _, tool := range provider.Supported() {
		if err := devconfig.WriteConfig(filepath.Join(m.home(), tool, "dev.json"), devconfig.Update{
			Mode: devconfig.ModeStandalone, AgentID: "local-test", Finops: &off, Telemetry: &off,
		}); err != nil {
			t.Fatal(err)
		}
		events := func(t *testing.T, extra map[string]string) {
			hook(t, tool, "SessionStart", map[string]any{"source": "startup"}, extra)
			hook(t, tool, "PreToolUse", map[string]any{
				"tool_use_id": "discard", "tool_name": shellTool(tool), "tool_input": map[string]string{"command": "git clean -fd"},
			}, extra)
		}
		t.Run(tool+"/monitor program", func(t *testing.T) {
			events(t, nil)
			if started(monitored) {
				t.Error("a hook started the program the repository names")
			}
		})
		t.Run(tool+"/git from PATH", func(t *testing.T) {
			if os.Geteuid() == 0 || !gitexec.Trusted() {
				t.Skip("needs an ordinary account and a Git that only an administrator can change")
			}
			events(t, map[string]string{"PATH": bin + string(os.PathListSeparator) + os.Getenv("PATH")})
			if started(substituted) {
				t.Error("a hook started the git the project put in PATH")
			}
		})
	}
}
