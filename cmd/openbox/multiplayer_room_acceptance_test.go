package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// TestMultiplayerRoomRealBinary drives the room through the
// built hook binary: two of the developer's live sessions in one
// repository, one on a file the other then tries to change.
func TestMultiplayerRoomRealBinary(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "openbox-room.test")
	if out, err := exec.Command("go", "build", testBuildLdflags, "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build openbox: %v\n%s", err, out)
	}
	root, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(root, "project")
	if err := os.MkdirAll(filepath.Join(repo, "api", "auth"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeAcceptanceFixture(t, filepath.Join(repo, "api", "auth", "login.go"), "package auth\n", 0o644)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	home := filepath.Join(root, "home")
	config := filepath.Join(root, "dev.json")
	disabled := false
	if err := devconfig.WriteConfig(config, devconfig.Update{
		Mode: devconfig.ModeStandalone, AgentID: "room-test", Telemetry: &disabled, Finops: &disabled,
	}); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"HOME": home, "CODEX_HOME": filepath.Join(root, "codex-home"), "XDG_CONFIG_HOME": filepath.Join(root, "xdg"),
		devconfig.EnvHome: home, devconfig.EnvConfigPath: config, devconfig.EnvMode: devconfig.ModeStandalone,
		devconfig.EnvAgentID: "room-test", devconfig.EnvSpoolDir: filepath.Join(root, "spool"),
		devconfig.EnvBaseURL: "http://127.0.0.1:1", devconfig.EnvBackendURL: "http://127.0.0.1:1",
		devconfig.EnvAPIKeyDirect: "", devconfig.EnvWorkloadPrivateKey: "", devconfig.EnvOrganization: "",
		devconfig.EnvPendingApprovalDir: filepath.Join(root, "pending"), devconfig.EnvHaltDir: filepath.Join(root, "halts"),
		devconfig.EnvEnforcementFile: filepath.Join(root, "enforcements.jsonl"),
		devconfig.EnvRealtime:        "0", devconfig.EnvFinops: "0", "OPENBOX_SESSION_DIR": filepath.Join(root, "sessions"),
		"OPENBOX_ADVISORY_FILE":    filepath.Join(root, "advisories.jsonl"),
		devconfig.EnvManagedConfig: filepath.Join(root, "absent-managed.json"),
		"CLAUDE_PROJECT_DIR":       repo,
	}
	login := filepath.Join(repo, "api", "auth", "login.go")
	hook := func(provider, event, session, mode string, extra map[string]any) string {
		t.Helper()
		payload := map[string]any{"hook_event_name": event, "session_id": session, "cwd": repo, "permission_mode": mode, "turn_id": "turn-1"}
		for k, v := range extra {
			payload[k] = v
		}
		b, _ := json.Marshal(payload)
		return invokeAcceptanceHook(t, bin, provider, event, string(b), env, false)
	}
	edit := func(provider, session, mode, id string) string {
		return hook(provider, "PreToolUse", session, mode, map[string]any{"tool_use_id": id, "tool_name": "Edit",
			"tool_input": map[string]string{"file_path": login, "old_string": "auth", "new_string": "auth2"}})
	}
	edited := func(provider, session, id string) {
		hook(provider, "PostToolUse", session, "auto", map[string]any{"tool_use_id": id, "tool_name": "Edit",
			"tool_input":    map[string]string{"file_path": login, "old_string": "auth", "new_string": "auth2"},
			"tool_response": map[string]any{"filePath": login, "success": true}})
	}
	bash := func(provider, session, id, command string) string {
		return hook(provider, "PreToolUse", session, "auto", map[string]any{"tool_use_id": id, "tool_name": "Bash",
			"tool_input": map[string]string{"command": command}})
	}
	decision := func(out string) (string, string) {
		t.Helper()
		var r struct {
			HookSpecificOutput struct {
				Decision string `json:"permissionDecision"`
				Reason   string `json:"permissionDecisionReason"`
			} `json:"hookSpecificOutput"`
		}
		if strings.TrimSpace(out) != "" {
			if err := json.Unmarshal([]byte(out), &r); err != nil {
				t.Fatalf("hook output: %v: %q", err, out)
			}
		}
		return r.HookSpecificOutput.Decision, r.HookSpecificOutput.Reason
	}

	sam, ana := "sam-session-1111", "ana-session-2222"
	hook("claude-code", "SessionStart", sam, "auto", map[string]any{"source": "startup"})
	hook("claude-code", "SessionStart", ana, "auto", map[string]any{"source": "startup"})

	// Sam changes login.go: nobody else is on it.
	if d, r := decision(edit("claude-code", sam, "auto", "s1")); d == "deny" || d == "ask" {
		t.Fatalf("sam stopped on a free file: %s %s", d, r)
	}
	edited("claude-code", sam, "s1")

	// Ana, in auto mode, is stopped and told who is there.
	d, r := decision(edit("claude-code", ana, "auto", "a1"))
	if d != "deny" || !strings.Contains(r, "Claude Code session sam-sess") || !strings.Contains(r, "api/auth/login.go") ||
		!strings.Contains(r, "openbox room ask sam-sess") {
		t.Fatalf("ana in auto mode: %s %q", d, r)
	}
	// With the developer approving each step, the developer is asked.
	if d, r := decision(edit("claude-code", ana, "default", "a2")); d != "ask" || !strings.Contains(r, "Let this session change it anyway?") {
		t.Fatalf("ana in default mode: %s %q", d, r)
	}
	// Sam, the owner, is never stopped on his own file.
	if d, r := decision(edit("claude-code", sam, "auto", "s2")); d == "deny" || d == "ask" {
		t.Fatalf("the owner was stopped: %s %q", d, r)
	}

	// Ana asks; the hook carries the command out (it never runs).
	_, r = decision(bash("claude-code", ana, "a3", `openbox room ask sam-sess "Can I add the token refresh in api/auth/login.go?"`))
	id := regexp.MustCompile(`M-[0-9a-f]{8}`).FindString(r)
	if id == "" || !strings.Contains(r, "Asked Claude Code session sam-sess") {
		t.Fatalf("ask: %q", r)
	}
	// Sam is asked at his next step, and releases the file.
	if out := hook("claude-code", "UserPromptSubmit", sam, "auto", map[string]any{"prompt": "carry on"}); !strings.Contains(out, "asks ("+id+")") {
		t.Fatalf("sam was not asked: %q", out)
	}
	_, r = decision(bash("claude-code", sam, "s3", fmt.Sprintf(`openbox room reply %s "Yes, go ahead." --release api/auth/login.go`, id)))
	if !strings.Contains(r, "Released to it: api/auth/login.go") {
		t.Fatalf("reply: %q", r)
	}
	// Ana can change it now.
	if d, r := decision(edit("claude-code", ana, "auto", "a4")); d == "deny" || d == "ask" {
		t.Fatalf("released file still stopped: %s %q", d, r)
	}

	// Codex in auto mode is stopped the same way on a file Sam claims.
	_, r = decision(bash("claude-code", sam, "s4", `openbox room claim api/payments "building the checkout endpoints"`))
	if !strings.Contains(r, "Claimed api/payments") {
		t.Fatalf("claim: %q", r)
	}
	codex := "codex-session-3333"
	hook("codex", "SessionStart", codex, "", map[string]any{"source": "startup"})
	out := hook("codex", "PreToolUse", codex, "", map[string]any{"tool_use_id": "c1", "tool_name": "Bash",
		"tool_input": map[string]string{"command": "mkdir -p api/payments && echo x > api/payments/charge.go"}})
	if d, r := decision(out); d != "deny" || !strings.Contains(r, "building the checkout endpoints") {
		t.Fatalf("codex on a claimed path: %s %q (%s)", d, r, out)
	}
}
