package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// personalHook sends one PreToolUse for any tool name through the compiled
// engine and returns its answer.
func (m managedMachine) personalHook(t *testing.T, tool, id, name string, input map[string]any) string {
	t.Helper()
	repo := filepath.Join(m.account, "project")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse", "session_id": "secrets-" + tool, "cwd": repo, "turn_id": "turn-1",
		"permission_mode": "default", "tool_use_id": id, "tool_name": name, "tool_input": input,
	})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), m.engine, "hook", tool, managedHookArg, "PreToolUse")
	cmd.Dir, cmd.Env, cmd.Stdin = repo, m.environment(nil), bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	m.children.track(cmd)
	if err := cmd.Run(); err != nil {
		t.Fatalf("hook: %v\nstdout: %s\nstderr: %s", err, &stdout, &stderr)
	}
	return stdout.String()
}

// The compiled engine of a personal install refuses every route to its saved
// sign-ins and signing keys: file tools, and commands that reach the files by
// a relative path or a pattern.
func TestCompiledHookKeepsCredentialsAndKeysFromTheAgent(t *testing.T) {
	m := newManagedMachine(t)
	off := false
	for _, tool := range provider.Supported() {
		if err := devconfig.WriteConfig(filepath.Join(m.home(), tool, "dev.json"), devconfig.Update{
			Mode: devconfig.ModeStandalone, AgentID: "local-test", Finops: &off, Telemetry: &off,
		}); err != nil {
			t.Fatal(err)
		}
	}
	secrets := []string{".env", "claude-code/.env", "approval-keys/device.key", "transport-ca.key", "telemetry-listener.key", "safety/device.key"}
	for _, rel := range append([]string{"approval.pub"}, secrets...) {
		path := filepath.Join(m.home(), filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("placeholder\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	claude := string(provider.ClaudeCode)
	for _, rel := range secrets {
		path := filepath.Join(m.home(), filepath.FromSlash(rel))
		for name, input := range map[string]map[string]any{
			"Read":  {"file_path": path},
			"Grep":  {"pattern": ".", "path": path},
			"Write": {"file_path": path, "content": "x"},
			"Edit":  {"file_path": path, "old_string": "placeholder", "new_string": "x"},
		} {
			if out := m.personalHook(t, claude, name+rel, name, input); !denied(out) {
				t.Errorf("%s of %s was let through: %q", name, rel, out)
			}
		}
	}
	replace := map[string]any{"file_path": filepath.Join(m.home(), "approval.pub"), "content": "x"}
	if out := m.personalHook(t, claude, "public", "Write", replace); !denied(out) {
		t.Errorf("replacing approval.pub was let through: %q", out)
	}
	for _, tool := range provider.Supported() {
		for _, command := range []string{
			"cd ~ && cat .openbox/claude-code/.env",
			"cat ../.openbox/claude-code/.env",
			"cat ~/.open*/claude-code/.env",
			"cat ../.openbox/approval-keys/device.key",
		} {
			if out := m.personalHook(t, tool, command, shellTool(tool), map[string]any{"command": command}); !denied(out) {
				t.Errorf("%s: %s was let through: %q", tool, command, out)
			}
		}
		// The guard is about OpenBox's files, not every file called .env.
		if out := m.personalHook(t, tool, "own", shellTool(tool), map[string]any{"command": "ls -la"}); denied(out) {
			t.Errorf("%s: a harmless command was denied: %q", tool, out)
		}
	}
	own := map[string]any{"file_path": filepath.Join(m.account, "project", "README.md")}
	if out := m.personalHook(t, claude, "readme", "Read", own); denied(out) {
		t.Errorf("reading the project's README was denied: %q", out)
	}
}
