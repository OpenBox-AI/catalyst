package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// TestPersonalWarningsAndOrganizationBlocksRealBinary verifies exact-rule denials and
// post-tool privacy advisories alongside an independent Organization decision.
func TestPersonalWarningsAndOrganizationBlocksRealBinary(t *testing.T) {
	memhttptest.RequireBind(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "openbox-acceptance.test")
	if out, err := exec.Command("go", "build", testBuildLdflags, "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build openbox: %v\n%s", err, out)
	}

	providers := []struct {
		name                 string
		personalTool         string
		personalInput        map[string]string
		personalManaged      bool
		organizationTool     string
		organizationDecision string
	}{
		{name: "claude-code", personalTool: "Write", personalInput: map[string]string{"file_path": "docs/draft.txt", "content": "changed"}, personalManaged: true, organizationTool: "Bash", organizationDecision: "deny"},
		{name: "codex", personalTool: "Bash", personalInput: map[string]string{"command": "echo changed > docs/draft.txt"}, personalManaged: true, organizationTool: "Bash", organizationDecision: "deny"},
		{name: "muse", personalTool: "write_file", personalInput: map[string]string{"path": "docs/draft.txt", "content": "changed"}, organizationTool: "shell", organizationDecision: "deny"},
	}

	for _, provider := range providers {
		provider := provider
		t.Run(provider.name+"/Personal", func(t *testing.T) {
			root := t.TempDir()
			repo := filepath.Join(root, "project")
			if err := os.MkdirAll(filepath.Join(repo, ".openbox"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(repo, "docs"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeAcceptanceFixture(t, filepath.Join(repo, "docs", "draft.txt"), "original\n", 0o644)
			writeAcceptanceFixture(t, filepath.Join(repo, ".openbox", "constraints.yaml"), `version: 1
rules:
  - label: keep-draft
    instruction: Keep docs/draft.txt unchanged
    check:
      kind: path_scope
      deny: ["docs/draft.txt"]
    on_violation: block
    on_timeout: block
    owner: developer
  - label: require-human
    instruction: Ask a human before writing docs/restricted.txt
    check:
      kind: path_scope
      deny: ["docs/restricted.txt"]
    on_violation: approve
    on_timeout: block
    owner: developer
`, 0o600)

			home := filepath.Join(root, "home")
			// Registered after the folder, so it runs before that is removed.
			awaitHookChildrenOf(t, home)
			config := filepath.Join(root, "dev.json")
			enabled, disabled := true, false
			if err := devconfig.WriteConfig(config, devconfig.Update{
				Mode: devconfig.ModeStandalone, AgentID: "local-personal-test", Telemetry: &disabled, Finops: &disabled,
				LocalConstraints: &devconfig.LocalConstraintsConfig{Enabled: &enabled, Action: devconfig.LocalActionBlock},
			}); err != nil {
				t.Fatal(err)
			}
			pendingDir := filepath.Join(root, "pending-approvals")
			haltDir := filepath.Join(root, "halts")
			traceDir := filepath.Join(root, "trace")
			overrides := map[string]string{
				"HOME": home, "CODEX_HOME": filepath.Join(root, "codex-home"), "XDG_CONFIG_HOME": filepath.Join(root, "xdg"),
				devconfig.EnvHome: home, devconfig.EnvConfigPath: config, devconfig.EnvMode: devconfig.ModeStandalone,
				devconfig.EnvAgentID: "local-personal-test", devconfig.EnvSpoolDir: filepath.Join(root, "spool"),
				devconfig.EnvBaseURL: "http://127.0.0.1:1", devconfig.EnvBackendURL: "http://127.0.0.1:1",
				devconfig.EnvAPIKeyDirect: "", devconfig.EnvWorkloadPrivateKey: "", devconfig.EnvOrganization: "",
				devconfig.EnvPendingApprovalDir: pendingDir, devconfig.EnvHaltDir: haltDir,
				devconfig.EnvEnforcementFile: filepath.Join(root, "enforcements.jsonl"),
				devconfig.EnvRealtime:        "0", devconfig.EnvFinops: "0", "OPENBOX_SESSION_DIR": filepath.Join(root, "sessions"),
				"OPENBOX_ADVISORY_FILE":      filepath.Join(root, "advisories.jsonl"),
				devconfig.EnvManagedConfig:   filepath.Join(root, "absent-managed.json"),
				devconfig.EnvContentCapture:  "true",
				devconfig.EnvSecretDetection: "true",
				trace.EnvDir:                 traceDir,
			}

			managed := filepath.Join(root, "managed.json")
			writeAcceptanceFixture(t, managed, `{"local_constraints":{"autonomous_judging":true,"enabled":true},"locked":["local_constraints"]}`, 0600)
			overrides[devconfig.EnvManagedConfig] = managed

			session := "personal-mixed-" + provider.name
			start := fmt.Sprintf(`{"hook_event_name":"SessionStart","session_id":%q,"cwd":%q,"source":"startup"}`, session, repo)
			invokeAcceptanceHook(t, bin, provider.name, "SessionStart", start, overrides, provider.personalManaged)
			hook := func(event, id, tool string, input map[string]string, result ...string) string {
				t.Helper()
				payload := map[string]any{
					"hook_event_name": event, "session_id": session, "cwd": repo, "turn_id": "turn-1",
					"permission_mode": "default", "tool_use_id": id, "tool_name": tool, "tool_input": input,
				}
				if event == "PostToolUse" {
					payload["tool_response"] = "fixture complete"
					if len(result) != 0 {
						payload["tool_response"] = map[string]string{"stdout": result[0], "output": result[0]}
					}
				}
				raw, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				return invokeAcceptanceHook(t, bin, provider.name, event, string(raw), overrides, provider.personalManaged)
			}
			call := func(id, tool string, input map[string]string) string {
				return hook("PreToolUse", id, tool, input)
			}
			deliver := func(out string) string {
				t.Helper()
				if provider.name != "muse" {
					return personalWarningContext(t, out)
				}
				if out != "" {
					t.Fatalf("Muse tool hook returned a permission response: %q", out)
				}
				raw := fmt.Sprintf(`{"hook_event_name":"PreLLMCall","session_id":%q,"cwd":%q,"turn_id":"turn-1"}`, session, repo)
				return personalWarningContext(t, invokeAcceptanceHook(t, bin, provider.name, "PreLLMCall", raw, overrides, provider.personalManaged))
			}
			for _, id := range []string{"initial", "repeat"} {
				reason := wireDenial(t, call(id, provider.personalTool, provider.personalInput))
				if !strings.Contains(reason, "keep-draft") || !strings.Contains(reason, "This action breaks the rule") || strings.Contains(reason, "catalyst-review") || !strings.Contains(reason, "Do this instead: ") && !strings.Contains(reason, "Revise the proposed action or stop") {
					t.Fatalf("expected an actionable repo rule denial, got %q", reason)
				}
			}
			shell := map[string]string{"command": "git status --short"}
			if out := deliver(call("unrelated", provider.organizationTool, shell)); out != "" && !strings.Contains(out, "ALLOW — ") {
				t.Fatalf("unrelated Personal call inherited a hold or ask: %q", out)
			}
			fixtureToken := "AK" + "IA" + strings.Repeat("X7", 8)
			note := personalWarningContext(t, hook("PostToolUse", "unrelated", provider.organizationTool, shell, "fixture key: "+fixtureToken))
			if !strings.Contains(note, "secret_in_tool_result") || strings.Contains(note, fixtureToken) {
				t.Fatalf("missing or unredacted post-tool advisory: %q", note)
			}
			followUp := deliver(call("after-result", provider.organizationTool, shell))
			if strings.Contains(followUp, "session.powerful_after_untrusted") {
				t.Fatalf("routine tool call after flagged output delivered a retired session advisory: %q", followUp)
			}
			personalWarningContext(t, hook("PostToolUse", "after-result", provider.organizationTool, shell))
			verifyPersonalVerdictTimeline(t, bin, traceDir, overrides)
			if n := countFiles(t, pendingDir); n != 0 {
				t.Fatalf("a denied edit wrote %d pending approval file(s)", n)
			}
			if n := countFiles(t, haltDir); n != 0 {
				t.Fatalf("a denied edit wrote %d halt latch file(s)", n)
			}
			approvalInput := make(map[string]string, len(provider.personalInput))
			for key, value := range provider.personalInput {
				approvalInput[key] = strings.ReplaceAll(value, "draft.txt", "restricted.txt")
			}
			if first := wireDenial(t, call("corrected", provider.personalTool, approvalInput)); !strings.Contains(first, hookflowtest.OnlyCorrected) {
				t.Fatalf("the first hold is not a correction: %q", first)
			}
			if reason := wireDenial(t, call("requires-human", provider.personalTool, approvalInput)); !(strings.Contains(reason, "require-human") && strings.Contains(reason, "catalyst-review")) {
				t.Fatalf("the approval rule did not return a reason to the acting agent: %q", reason)
			}
		})

		t.Run(provider.name+"/Organization", func(t *testing.T) {
			root := t.TempDir()
			fake := fakecore.NewReal(t, fakecore.Script{Verdicts: map[string]string{"org-call": blockVerdict}})
			evalEnv(t, fake, root, filepath.Join(root, "spool"), fakecore.Posture{})
			t.Setenv(devconfig.EnvFinops, "0")
			awaitHookChildrenOf(t, os.Getenv(devconfig.EnvHome))
			session := "organization-mixed-" + provider.name
			start := fmt.Sprintf(`{"hook_event_name":"SessionStart","session_id":%q,"cwd":%q,"source":"startup"}`, session, root)
			invokeAcceptanceHook(t, bin, provider.name, "SessionStart", start, nil, true)
			payload := fmt.Sprintf(`{"hook_event_name":"PreToolUse","session_id":%q,"cwd":%q,"tool_use_id":"org-call","tool_name":%q,"tool_input":{"command":"deploy production"}}`, session, root, provider.organizationTool)
			out := invokeAcceptanceHook(t, bin, provider.name, "PreToolUse", payload, nil, true)
			requireOrganizationBlock(t, out, provider.organizationDecision)
			if fake.V3EvaluateAttempts() == 0 {
				t.Fatal("Organization call never reached policy evaluation")
			}
		})
	}
}

func verifyPersonalVerdictTimeline(t *testing.T, bin, traceDir string, env map[string]string) {
	t.Helper()
	findings, _, err := trace.Read(traceDir, func(r trace.Record) bool {
		return r.Stage == trace.StagePerCall && r.Outcome == "catalyst" && r.Detail["verdict"] == "DENY"
	})
	if err != nil || len(findings) != 2 {
		t.Fatalf("expected a Catalyst denial for each attempted edit, got %d: %v", len(findings), err)
	}
	schema := timelineSchema(t)
	read := func(document any, args ...string) {
		t.Helper()
		argv := append([]string{"timeline", "--session-ref", findings[0].SessionRef, "--json"}, args...)
		cmd := exec.CommandContext(t.Context(), bin, argv...)
		cmd.Env = acceptanceEnv(env)
		trackHookChildren(t, cmd)
		data, err := cmd.Output()
		if err != nil {
			t.Fatalf("read Timeline: %v (%s)", err, data)
		}
		var schemaDocument any
		if err := json.Unmarshal(data, &schemaDocument); err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(schemaDocument); err != nil {
			t.Fatalf("Timeline hold output failed schema validation: %v", err)
		}
		if err := json.Unmarshal(data, document); err != nil {
			t.Fatal(err)
		}
	}
	var doc struct {
		Items  []timeline.Item  `json:"items"`
		Groups []timeline.Group `json:"groups"`
	}
	read(&doc)
	var blocked int
	for _, group := range doc.Groups {
		blocked += group.Summary.Blocked
	}
	if blocked != 2 {
		t.Fatalf("Timeline counted %d blocks for two denied edits", blocked)
	}
	for _, item := range doc.Items {
		if item.HoldOutcome != nil && item.HoldOutcome.Decision != nil {
			t.Errorf("an unanswered denial acquired a decision: %+v", item.HoldOutcome)
		}
	}
}

func writeAcceptanceFixture(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// invokeAcceptanceHook runs one hook. The fixture must wait for the background
// processes the hook starts (awaitHookChildrenOf).
func invokeAcceptanceHook(t *testing.T, bin, provider, event, payload string, overrides map[string]string, managed bool) string {
	t.Helper()
	args := []string{"hook", provider}
	if managed {
		args = append(args, "--managed")
	}
	args = append(args, event)
	cmd := exec.CommandContext(t.Context(), bin, args...)
	cmd.Env = acceptanceEnv(overrides)
	cmd.Stdin = strings.NewReader(payload)
	trackHookChildren(t, cmd)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %s exited: %v; stderr=%q", provider, event, err, stderr.String())
	}
	return stdout.String()
}

func acceptanceEnv(overrides map[string]string) []string {
	if overrides == nil {
		return os.Environ()
	}
	filtered := make([]string, 0, len(os.Environ())+len(overrides))
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		if _, replaced := overrides[key]; !replaced {
			filtered = append(filtered, pair)
		}
	}
	for key, value := range overrides {
		filtered = append(filtered, key+"="+value)
	}
	return filtered
}

func assertNativeAllowContext(t *testing.T, out string) {
	t.Helper()
	if note := personalWarningContext(t, out); note != "" && !strings.Contains(note, "ALLOW — ") {
		t.Fatalf("not a native allowance: %q", out)
	}
}

func personalWarningContext(t *testing.T, out string) string {
	t.Helper()
	if strings.TrimSpace(out) == "" {
		return ""
	}
	var response struct {
		Decision           string `json:"decision"`
		Continue           *bool  `json:"continue"`
		HookSpecificOutput struct {
			Decision string `json:"permissionDecision"`
			Context  string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &response); err != nil {
		t.Fatalf("invalid advisory output: %v: %q", err, out)
	}
	if response.Decision != "" || response.HookSpecificOutput.Decision != "" ||
		response.Continue != nil && !*response.Continue || strings.Contains(out, "warn-decision") || strings.Contains(out, "catalyst-review") {
		t.Fatalf("native advisory interrupted the action: %q", out)
	}
	return response.HookSpecificOutput.Context
}

func wireDenial(t *testing.T, out string) string {
	t.Helper()
	var response struct {
		Decision           string `json:"decision"`
		Reason             string `json:"reason"`
		HookSpecificOutput struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &response); err != nil {
		t.Fatalf("invalid native refusal: %v: %q", err, out)
	}
	if response.HookSpecificOutput.Decision == "deny" {
		return response.HookSpecificOutput.Reason
	}
	if response.Decision == "deny" {
		return response.Reason
	}
	t.Fatalf("native response did not deny the call: %q", out)
	return ""
}

func requireOrganizationBlock(t *testing.T, out, wantDecision string) {
	t.Helper()
	if reason := wireDenial(t, out); wantDecision != "deny" || !strings.Contains(reason, "policy forbids recursive deletion") {
		t.Fatalf("Organization baseline decision changed: reason=%q output=%q", reason, out)
	}
}
