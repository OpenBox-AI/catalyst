package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

// TestSharedWorktreeRulesHookBinary replays provider-shaped inputs through the
// compiled hooks. Each session uses its own checkout and a common rule store.
func TestSharedWorktreeRulesHookBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	platform := runtime.GOOS + "/" + runtime.GOARCH
	if want := os.Getenv("OPENBOX_TEST_EXPECT_PLATFORM"); want != "" && platform != want {
		t.Fatalf("hook test platform = %s, want %s", platform, want)
	}
	bin := os.Getenv("OPENBOX_TEST_HOOK_BINARY")
	if bin == "" {
		bin = buildTimelineIntegrationCLI(t)
	} else if !filepath.IsAbs(bin) {
		t.Fatal("OPENBOX_TEST_HOOK_BINARY must be absolute")
	}
	t.Logf("native hook binary: %s", platform)
	for _, tool := range []string{"claude-code", "codex"} {
		t.Run(tool, func(t *testing.T) {
			replaySharedWorktreeRules(t, bin, tool)
		})
	}
}

func replaySharedWorktreeRules(t *testing.T, bin, tool string) {
	t.Helper()
	root := t.TempDir()
	repo, linked, fresh := filepath.Join(root, "main"), filepath.Join(root, "linked"), filepath.Join(root, "fresh")
	env, agentID := timelineIntegrationEnv(t, root, true, "http://127.0.0.1:1")
	// Detached hook housekeeping can finish after the hook process exits.
	// Wait for its transfer lease before t.TempDir removes the fixture.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		release, err := lockDesktopTransfer(ctx, filepath.Join(root, "home"), true)
		if err != nil {
			t.Errorf("wait for isolated hook transfer lease: %v", err)
		} else {
			release()
		}
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			if err = os.RemoveAll(root); err == nil {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Errorf("remove isolated hook fixture: %v", err)
	})

	env = append(env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"OPENBOX_REALTIME=0", "OPENBOX_FINOPS=0", "USERPROFILE="+filepath.Join(root, "user-home"),
		"APPDATA="+filepath.Join(root, "appdata"), "LOCALAPPDATA="+filepath.Join(root, "localappdata"))
	if runtime.GOOS == "windows" {
		env = append(env, "SystemRoot="+os.Getenv("SystemRoot"), "TEMP="+root, "TMP="+root)
	}
	enabled, disabled := true, false
	if err := devconfig.WriteConfig(filepath.Join(root, "dev.json"), devconfig.Update{
		Mode: devconfig.ModeStandalone, AgentID: agentID, Telemetry: &disabled, Finops: &disabled,
		LocalConstraints: &devconfig.LocalConstraintsConfig{Enabled: &enabled},
	}); err != nil {
		t.Fatal(err)
	}
	run := func(dir, stdin, program string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), program, args...)
		cmd.Dir, cmd.Env, cmd.Stdin = dir, env, strings.NewReader(stdin)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil || panicked(stderr.String()) {
			t.Fatalf("%s %v: %v\n%s\n%s", program, args, err, out, stderr.String())
		}
		return string(out)
	}
	git := func(args ...string) string {
		t.Helper()
		return run(root, "", "git", args...)
	}
	git("init", "-q", repo)
	writeAcceptanceFixture(t, filepath.Join(repo, ".gitignore"), ".openbox/\n", 0o644)
	if err := os.Mkdir(filepath.Join(repo, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"guide.md", "other.md"} {
		writeAcceptanceFixture(t, filepath.Join(repo, "docs", name), "original\n", 0o644)
	}
	git("-C", repo, "add", ".gitignore", "docs")
	git("-C", repo, "-c", "user.name=OpenBox Test", "-c", "user.email=openbox-test@example.invalid", "commit", "-qm", "fixture")
	git("-C", repo, "worktree", "add", "-q", "--detach", linked)

	const text = "Do not change docs/**"
	const ruleID = "preserve-docs"
	legacy := filepath.Join(repo, ".openbox", "constraints.yaml")
	if err := os.Mkdir(filepath.Dir(legacy), 0o700); err != nil {
		t.Fatal(err)
	}
	source := "version: 2\nrules:\n  - id: " + ruleID + "\n    text: " + text +
		"\n    on_violation: warn\n    scope: {paths: [docs/guide.md]}\n"
	writeAcceptanceFixture(t, legacy, source, 0o600)
	rules, err := rulefile.Parse([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	if err := lock.Put(rules[0], rulelock.Entry{Method: rulelock.MethodExact,
		Check: map[string]any{"kind": "path_scope", "deny": []any{"docs/**"}}}, "fixture", "fixture"); err != nil {
		t.Fatal(err)
	}
	compiled, err := rulelock.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}
	writeAcceptanceFixture(t, rulelock.PathFor(legacy), string(compiled), 0o600)

	call := 0
	hook := func(dir, session, event, path string) string {
		t.Helper()
		payload := map[string]any{"hook_event_name": event, "session_id": session, "cwd": dir,
			"source": "startup", "turn_id": "turn-1", "permission_mode": "default"}
		if path != "" {
			call++
			payload["tool_name"], payload["tool_use_id"] = "apply_patch", fmt.Sprintf("shared-rule-call-%d", call)
			payload["tool_input"] = map[string]string{"command": "*** Begin Patch\n*** Update File: " + path + "\n@@\n-original\n+changed\n*** End Patch\n"}
			if tool == "claude-code" {
				payload["tool_name"] = "Write"
				payload["tool_input"] = map[string]string{"file_path": path, "content": "changed"}
			}
		}
		input, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return run(dir, string(input), bin, "hook", tool, managedHookArg, event)
	}
	start := func(dir, session string) {
		t.Helper()
		if out := hook(dir, session, "SessionStart", ""); !strings.Contains(out, ruleID) {
			t.Fatalf("session start omitted the shared rule: %s", out)
		}
	}
	// The first lookup happens in an already-registered linked checkout.
	start(linked, "existing-worktree")
	requireSharedRuleDeny(t, hook(linked, "existing-worktree", "PreToolUse", "docs/guide.md"), ruleID)
	git("-C", repo, "worktree", "add", "-q", "--detach", fresh)
	start(fresh, "fresh-worktree")
	requireSharedRuleDeny(t, hook(fresh, "fresh-worktree", "PreToolUse", "docs/guide.md"), ruleID)
	if out := hook(linked, "existing-worktree", "PreToolUse", "docs/other.md"); !strings.Contains(personalWarningContext(t, out), "ALLOW") {
		t.Fatalf("out-of-scope action lacked a reasoned allow: %s", out)
	}

	// Broaden an existing rule via the CLI. Both the active session and its
	// own checkout remain in place while the other checkout edits the rule.
	request := `{"id":"` + ruleID + `","text":"` + text + `","on_violation":"warn","scope":{"paths":["docs/guide.md","docs/other.md"]},"compiled":{"method":"exact","check":{"kind":"path_scope","deny":["docs/**"]}}}`
	// Keep the real hook processes on the same store as the developer edit.
	// The editor's confirmation belongs to the test process so a packaged
	// binary never asks the person running the test to approve fixture data.
	for _, assignment := range env {
		key, value, _ := strings.Cut(assignment, "=")
		t.Setenv(key, value)
	}
	args := []string{"set", "--json", "--repo", fresh}
	declined := fakeConfirm(t, errNotConfirmed)
	if _, code, errs := runRulesJSON(t, request, args...); code == exitOK || len(*declined) != 1 || !strings.Contains((*declined)[0], "a check supplied with the rule") {
		t.Fatalf("declined edit: exit %d, prompts %q, stderr %s", code, *declined, errs)
	}
	if out := hook(linked, "existing-worktree", "PreToolUse", "docs/other.md"); !strings.Contains(personalWarningContext(t, out), "ALLOW") {
		t.Fatalf("declined edit changed the shared scope: %s", out)
	}

	confirmed := fakeConfirm(t, nil)
	edited, code, errs := runRulesJSON(t, request, args...)
	if code != exitOK || len(*confirmed) != 1 || (*confirmed)[0] != (*declined)[0] || edited["id"] != ruleID || edited["method"] != rulelock.MethodExact {
		t.Fatalf("confirmed edit: exit %d, prompts %q, result %v, stderr %s", code, *confirmed, edited, errs)
	}
	requireSharedRuleDeny(t, hook(linked, "existing-worktree", "PreToolUse", "docs/other.md"), ruleID)
}

func requireSharedRuleDeny(t *testing.T, out, ruleID string) {
	t.Helper()
	var line struct {
		Hook struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &line); err != nil || line.Hook.Decision != "deny" || !strings.Contains(line.Hook.Reason, ruleID) || !strings.Contains(line.Hook.Reason, "CEL") {
		t.Fatalf("native response omitted the deciding shared rule %s: %s", ruleID, out)
	}
}
