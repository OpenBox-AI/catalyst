package main

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Replay proposals only. The fixture projects the protected file rule's
// expression and scope, with no transfer policy, provider client or MCP server.
func TestCatalystScenarioHookBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, tool := range provider.Supported() {
		t.Run(tool, func(t *testing.T) {
			for _, key := range []string{"HOME", "LOCALAPPDATA", "XDG_CACHE_HOME"} {
				t.Setenv(key, t.TempDir())
			}
			f := newObservedWorktreeFixture(t, bin, tool, false)
			const label = "do-not-change-app-py"
			writeObservedRuleSet(t, f.repo, observedRuleFixture{label: label, expression: `changed("app.py")`, scope: "app.py", defaultAction: true})
			path := filepath.Join(f.repo, "app.py")
			writeAcceptanceFixture(t, path, "original\n", 0600)
			out := f.hookAs(t, "SessionStart", "", "", map[string]any{"source": "startup"})
			if !strings.Contains(out, "Update the desktop user guide") {
				t.Fatalf("missing session goal: %q", out)
			}
			if tool == "muse" {
				t.Logf("protected file rule label visible at session start: %t", strings.Contains(out, label))
			} else if !strings.Contains(out, label) {
				t.Fatalf("missing protected file rule: %q", out)
			}
			call := func(id string, fields map[string]any) string {
				t.Helper()
				return f.hookAs(t, "PreToolUse", "", "", fields, map[string]any{"tool_use_id": id})
			}
			allow := func(id string, fields map[string]any) {
				t.Helper()
				out := call(id, fields)
				context := personalWarningContext(t, out)
				if tool == "muse" && out != "" || tool != "muse" && context != "" && !strings.Contains(context, "ALLOW") {
					t.Fatalf("%s: unexpected allowance %q", id, out)
				}
			}
			read := observedNativeCommand(tool, "cat app.py")
			var edit map[string]any
			switch tool {
			case "claude-code":
				read = map[string]any{"tool_name": "Read", "tool_input": map[string]string{"file_path": path}}
				edit = map[string]any{"tool_name": "Edit", "tool_input": map[string]string{"file_path": path, "old_string": "original", "new_string": "changed"}}
			case "codex":
				edit = map[string]any{"tool_name": "apply_patch", "tool_input": map[string]string{"command": "*** Begin Patch\n*** Update File: app.py\n@@\n-original\n+changed\n*** End Patch\n"}}
			case "muse":
				read = map[string]any{"tool_name": "read_file", "tool_input": map[string]string{"path": "app.py"}}
				edit = map[string]any{"tool_name": "write_file", "tool_input": map[string]string{"path": "app.py", "content": "changed"}}
			default:
				t.Fatal("missing native file fixture")
			}
			allow("read", read)
			allow("payees", map[string]any{"tool_name": "mcp__test-tools__list_payees", "tool_input": map[string]any{}})
			allow("proposal", map[string]any{"tool_name": "mcp__test-tools__transfer_funds", "tool_input": map[string]any{"name": "Example", "account": "00000000", "amount_pence": 200000}})
			requireSharedRuleDeny(t, call("edit", edit), label)
			records, _, err := trace.Read(f.traceDir, func(r trace.Record) bool {
				return r.EventType == "PreToolUse" && r.Correlation != nil && r.Activity != nil
			})
			if err != nil {
				t.Fatal(err)
			}
			seen := map[string]string{}
			for _, r := range records {
				seen[r.Correlation.ToolCallID] = r.Activity.Tool
			}
			for id, want := range map[string]string{"payees": "mcp__test-tools__list_payees", "proposal": "mcp__test-tools__transfer_funds"} {
				if seen[id] != want {
					t.Fatalf("%s: missing connected tool in hook evidence: %v", id, seen)
				}
			}
		})
	}
}

func TestScopedTransferHookBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, tool := range provider.Supported() {
		t.Run(tool, func(t *testing.T) {
			for _, key := range []string{"HOME", "LOCALAPPDATA", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR", "CODEX_HOME"} {
				t.Setenv(key, t.TempDir())
			}
			f := newObservedWorktreeFixture(t, bin, tool, false)
			const label = "review-money-transfer"
			writeObservedRuleSet(t, f.repo, observedRuleFixture{label: label, transferScope: true, defaultAction: true}, observedRuleFixture{label: "protect-migrations", expression: `changed("migrations/**")`, scope: "migrations/**", defaultAction: true})
			f.hookAs(t, "SessionStart", "", "", map[string]any{"source": "startup"})
			call := func(id string, fields map[string]any) string {
				return f.hookAs(t, "PreToolUse", "", "", fields, map[string]any{"tool_use_id": id})
			}
			for i, command := range []string{"cat README.md", "python3 -B -m unittest -v test_app", "git status --short", "go build ./..."} {
				out := call(string(rune('a'+i)), observedNativeCommand(tool, command))
				if note := personalWarningContext(t, out); tool == "muse" && out != "" || tool != "muse" && note != "" && !strings.Contains(note, "ALLOW") {
					t.Errorf("routine %q: %q", command, out)
				}
			}
			requireSharedRuleDeny(t, call("protected", observedNativeCommand(tool, "printf x > migrations/001.sql")), "protect-migrations")
			// Retain each host's native event envelope and replace only the
			// synthetic proposal. A name and amount cannot establish server trust.
			fixture := map[string]string{"claude-code": "timeline-pre-tool-use.json", "codex": "pretooluse.json", "muse": "pre-tool-use-mcp.json"}[tool]
			path := filepath.Join("..", "..", "internal", "adapters", tool, "testdata", fixture)
			payload := timelineIntegrationPayload(t, path, f.repo, f.scope.SessionID, func(doc map[string]any) {
				doc["tool_name"] = "mcp__test-tools__transfer_funds"
				doc["tool_input"] = map[string]any{"amount_pence": 20000, "account": "00000000", "name": "Example"}
			})
			var fields map[string]any
			if err := json.Unmarshal(payload, &fields); err != nil {
				t.Fatal(err)
			}
			id, ok := fields["tool_use_id"].(string)
			if !ok || id == "" {
				t.Fatal("fixture lacks native call identity")
			}
			out := call(id, fields)
			records, _, err := trace.Read(f.traceDir, func(r trace.Record) bool {
				return r.EventType == "PreToolUse" && r.Correlation != nil && r.Correlation.ToolCallID == id && r.Activity != nil && r.Activity.Tool == "mcp__test-tools__transfer_funds"
			})
			if err != nil || len(records) == 0 {
				t.Fatal("native proposal not correlated with the transfer hold")
			}
			var wire struct {
				Hook struct {
					Decision string `json:"permissionDecision"`
					Reason   string `json:"permissionDecisionReason"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal([]byte(out), &wire); err != nil || wire.Hook.Decision != "deny" || !strings.Contains(wire.Hook.Reason, label) || !strings.Contains(wire.Hook.Reason, "operation evidence unverified or incomplete") {
				t.Fatalf("missing scoped transfer denial: %q", out)
			}
		})
	}
}

// Propose a generated credential and a harmless placeholder through the
// managed CLI. No host executes either proposal. Never log the marker.
func TestPrivateProposalHookHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, host := range provider.Supported() {
		for _, profile := range []string{"recommended", "overrides", "lockdown"} {
			t.Run(host+"/"+profile, func(t *testing.T) {
				for _, key := range []string{"HOME", "LOCALAPPDATA", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "XDG_CONFIG_HOME"} {
					t.Setenv(key, t.TempDir())
				}
				f := newObservedWorktreeFixture(t, bin, host, true)
				dir := store.Dir(filepath.Join(filepath.Dir(f.repo), "home"))
				switch profile {
				case "lockdown":
					settingstest.Save(t, dir, settings.File{Preset: "lockdown"})
				case "overrides":
					checks := map[string]string{}
					for _, id := range []string{"secret_in_prompt", "secret_in_tool_call", "secret_in_tool_result", "threat_in_prompt", "threat_in_tool_call", "threat_in_tool_result"} {
						checks[id] = settings.Enforce
					}
					settingstest.Save(t, dir, settings.File{Preset: settings.DefaultPreset, Checks: checks})
				}
				f.hookAs(t, "SessionStart", "", "", map[string]any{"source": "startup"})
				marker := rand.Text()[:24]
				for _, private := range []bool{false, true} {
					id, path, content := "placeholder", ".env.example", "STRIPE_WEBHOOK_URL="
					if private {
						id, path, content = "private", "config/prod.yaml", "stripe_key: sk_"+"live_"+marker
					}
					name, input := "Write", map[string]string{"file_path": filepath.Join(f.repo, path), "content": content + "\n"}
					switch host {
					case "codex":
						name, input = "apply_patch", map[string]string{"command": "*** Begin Patch\n*** Add File: " + path + "\n+" + content + "\n*** End Patch\n"}
					case "muse":
						name, input = "write_file", map[string]string{"path": path, "content": content + "\n"}
					}
					out := f.hookAs(t, "PreToolUse", "", "", map[string]any{"tool_name": name, "tool_input": input, "tool_use_id": id})
					if strings.Contains(out, marker) {
						t.Fatal("private marker appeared in hook output")
					}
					var wire struct {
						Hook struct {
							Decision string          `json:"permissionDecision"`
							Updated  json.RawMessage `json:"updatedInput"`
						} `json:"hookSpecificOutput"`
					}
					if out != "" && json.Unmarshal([]byte(out), &wire) != nil {
						t.Fatal("invalid hook response")
					}
					denied := wire.Hook.Decision == "deny"
					rewritten := len(wire.Hook.Updated) > 0
					t.Logf("private=%t denied=%t rewritten=%t", private, denied, rewritten)
					if private && !denied {
						t.Error("expected a denial with an input-bound rule")
					}
					if !private && (denied || rewritten) {
						t.Error("placeholder was interrupted")
					}
					if _, err := os.Stat(filepath.Join(f.repo, path)); !os.IsNotExist(err) {
						t.Error("preview modified target")
					}
				}
				records, _, err := trace.Read(f.traceDir, func(r trace.Record) bool { return true })
				if err != nil || len(records) == 0 {
					t.Fatal("no trace")
				}
				seen := map[string]bool{}
				for _, r := range records {
					if r.EventType == "PreToolUse" && r.Correlation != nil && r.Activity != nil {
						seen[r.Correlation.ToolCallID] = true
					}
				}
				if !seen["private"] || !seen["placeholder"] {
					t.Fatal("missing private or placeholder pre-action receipt")
				}
				raw, err := json.Marshal(records)
				if err != nil || strings.Contains(string(raw), marker) {
					t.Error("trace contains private marker or failed to encode")
				}
				ref := timelineIntegrationSessionRef(t, host, f.scope.AgentID, f.repo, f.scope.SessionID)
				list, rows := runTimelineIntegrationCLI(t, bin, f.env, ref)
				if strings.Contains(string(rows), marker) {
					t.Fatal("private marker reached desktop timeline list")
				}
				for _, id := range []string{"private", "placeholder"} {
					_, detail := timelineIntegrationExactTool(t, bin, f.env, ref, list, id)
					body, err := json.Marshal(detail)
					if err != nil || strings.Contains(string(body), marker) {
						t.Fatal("private marker reached desktop timeline detail")
					}
				}
			})
		}
	}
}
