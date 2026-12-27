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
	// Registered after the folders, so it runs before they are removed.
	awaitHookChildrenOf(t, home)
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
	hookAt := func(t *testing.T, cwd, provider, event, session, mode string, extra map[string]any) string {
		t.Helper()
		payload := map[string]any{"hook_event_name": event, "session_id": session, "cwd": cwd, "permission_mode": mode, "turn_id": "turn-1"}
		for k, v := range extra {
			payload[k] = v
		}
		env["CLAUDE_PROJECT_DIR"] = cwd
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return invokeAcceptanceHook(t, bin, provider, event, string(b), env, false)
	}
	hook := func(provider, event, session, mode string, extra map[string]any) string {
		t.Helper()
		return hookAt(t, repo, provider, event, session, mode, extra)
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

	// Each provider edits an independent copy of Sam's file. A second
	// session in that linked checkout must then see the actual edit.
	for _, provider := range []string{"claude-code", "codex", "muse"} {
		t.Run(provider, func(t *testing.T) {
			linked := filepath.Join(root, provider+"-checkout")
			if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-q", "--detach", linked, "HEAD").CombinedOutput(); err != nil {
				t.Fatalf("git worktree add: %v\n%s", err, out)
			}
			call := func(session, event string, extra map[string]any) string {
				t.Helper()
				return hookAt(t, linked, provider, event, session, "auto", extra)
			}
			writer, other := "writer-"+provider, "other-"+provider
			start := map[string]any{"source": "startup"}
			call(writer, "SessionStart", start)
			path := filepath.Join(linked, "api", "auth", "login.go")
			tool := map[string]any{"tool_use_id": "write-1"}
			switch provider {
			case "claude-code":
				tool["tool_name"] = "Edit"
				tool["tool_input"] = map[string]string{"file_path": path, "old_string": "auth", "new_string": "auth2"}
			case "codex":
				tool["tool_name"] = "Bash"
				tool["tool_input"] = map[string]string{"command": "echo 'package auth2' > api/auth/login.go"}
			case "muse":
				tool["tool_name"] = "write_file"
				tool["tool_input"] = map[string]string{"path": path, "content": "package auth2\n"}
			}
			personalWarningContext(t, call(writer, "PreToolUse", tool))
			writeAcceptanceFixture(t, path, "package auth2\n", 0o644)
			tool["tool_response"] = "fixture complete"
			out := call(writer, "PostToolUse", tool)
			if provider == "muse" {
				// Muse does not read asynchronous PostToolUse output.
				out = call(writer, "UserPromptSubmit", map[string]any{"prompt": "carry on"})
			}
			note := personalWarningContext(t, out)
			if !strings.Contains(note, "possible merge conflict") || !strings.Contains(note, "api/auth/login.go") || strings.Contains(note, "openbox room ask sam-sess") {
				t.Fatalf("expected advisory for separate copies: %q", out)
			}
			call(other, "SessionStart", start)
			delete(tool, "tool_response")
			tool["tool_use_id"] = "write-2"
			reason := wireDenial(t, call(other, "PreToolUse", tool))
			if !strings.Contains(reason, "writer-") || !strings.Contains(reason, "api/auth/login.go") || strings.Contains(reason, "sam-sess") {
				t.Fatalf("expected only the local writer to block the edit: %q", reason)
			}
		})
	}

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

	// A claim alone cannot stop Codex from editing a file.
	_, r = decision(bash("claude-code", sam, "s4", `openbox room claim api/payments "building the checkout endpoints"`))
	if !strings.Contains(r, "Claimed api/payments") {
		t.Fatalf("claim: %q", r)
	}
	codex := "codex-session-3333"
	hook("codex", "SessionStart", codex, "", map[string]any{"source": "startup"})
	out := hook("codex", "PreToolUse", codex, "", map[string]any{"tool_use_id": "c1", "tool_name": "Bash",
		"tool_input": map[string]string{"command": "mkdir -p api/payments && echo x > api/payments/charge.go"}})
	personalWarningContext(t, out)
}
