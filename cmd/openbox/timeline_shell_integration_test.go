package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func assertLocalShellInput(t *testing.T, detail map[string]any, want string) {
	t.Helper()
	content, _ := detail["content"].(map[string]any)
	field, _ := content["input"].(map[string]any)
	if field["state"] != "captured" || field["redacted"] != true || field["value"] != want {
		t.Errorf("expected redacted command %q, got state=%v redacted=%v valueMatches=%v", want, field["state"], field["redacted"], field["value"] == want)
	}
}

func TestTimelineIntegrationPrivateShellCommand(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	memhttptest.RequireBind(t)
	bin := buildTimelineIntegrationCLI(t)
	const sid = "0195c7e4-1111-7000-8000-000000000001"
	const marker = "local-command-canary"
	const email = "fixture@company.invalid"
	secret := "gh" + "p_" + strings.Repeat("Zq9Lm2", 6)
	command := "echo " + marker + " " + secret + " " + email
	for _, tc := range []struct{ provider, pre, post string }{
		{"claude-code", "timeline-pre-tool-use.json", "timeline-post-tool-use.json"},
		{"codex", "pretooluse.json", "posttooluse.json"},
		{"muse", "pre-tool-use-bash.json", "post-tool-use.json"},
	} {
		for _, capture := range []string{"1", "0"} {
			t.Run(tc.provider+"/capture-"+capture, func(t *testing.T) {
				root := t.TempDir()
				project := filepath.Join(root, "project")
				if err := os.MkdirAll(project, 0o700); err != nil {
					t.Fatal(err)
				}
				server := fakecore.NewReal(t, fakecore.Script{})
				env, agentID := timelineIntegrationCloudEnv(t, root, server.URL())
				env = timelineIntegrationSetEnv(env, devconfig.EnvContentCapture, capture)
				var callID string
				for _, event := range []timelineIntegrationEvent{{"PreToolUse", tc.pre}, {"PostToolUse", tc.post}} {
					path := filepath.Join("..", "..", "internal", "adapters", tc.provider, "testdata", event.fixture)
					payload := timelineIntegrationPayload(t, path, project, sid, func(doc map[string]any) {
						callID = doc["tool_use_id"].(string)
						doc["tool_input"] = map[string]string{"command": command}
						if tc.provider == "muse" && event.hook == "PostToolUse" {
							doc["tool_response"] = strings.ReplaceAll(doc["tool_response"].(string), "ls -la", command)
						}
					})
					stdout := runTimelineIntegrationHook(t, bin, env, tc.provider, event, payload)
					if strings.Contains(stdout, secret) || strings.Contains(stdout, email) || strings.Contains(stdout, `"permissionDecision":"deny"`) {
						t.Fatalf("%s exposed sensitive input or unexpectedly denied a warning", event.hook)
					}
				}
				// The command fragment is safe locally, but even that fragment
				// must stay out of the evaluation and the queued result.
				check := func(destination string, raw []byte, withhold bool) {
					t.Helper()
					if bytes.Contains(raw, []byte(secret)) || bytes.Contains(raw, []byte(email)) || withhold && bytes.Contains(raw, []byte(marker)) {
						t.Errorf("private command content reached %s", destination)
					}
				}
				sawCall := false
				for _, req := range server.Inbox() {
					sawCall = sawCall || req.ToolUseID() == callID
					check("platform "+req.EventType(), req.Raw, true)
				}
				queued := bytes.Join(fakecore.SpoolLines(filepath.Join(root, "spool")), nil)
				if !sawCall || !bytes.Contains(queued, []byte(callID)) {
					t.Error("missing matching platform evaluation or queued tool result")
				}
				check("spool", queued, true)
				ref := timelineIntegrationSessionRef(t, tc.provider, agentID, project, sid)
				list, _ := runTimelineIntegrationCLI(t, bin, env, ref)
				_, detail := timelineIntegrationExactTool(t, bin, env, ref, list, callID)
				if capture == "1" {
					assertLocalShellInput(t, detail, "echo "+marker+" [redacted secret] [redacted personal data]")
				} else {
					field := detail["content"].(map[string]any)["input"].(map[string]any)
					if field["state"] != "capture_disabled" || field["value"] != nil {
						t.Errorf("capture off state = %v", field["state"])
					}
				}
				rows, skipped, err := trace.Read(filepath.Join(root, "trace"), nil)
				if err != nil || skipped != 0 || len(rows) == 0 {
					t.Fatalf("reading hook trace: rows=%d skipped=%d err=%v", len(rows), skipped, err)
				}
				for _, row := range rows {
					raw, err := json.Marshal(row)
					if err != nil {
						t.Fatal(err)
					}
					check(row.Stage, raw, capture == "0")
				}
				output, _ := detail["content"].(map[string]any)["output"].(map[string]any)
				if capture == "1" && (output["state"] != "captured" || output["value"] == nil) || capture == "0" && (output["state"] != "capture_disabled" || output["value"] != nil) {
					t.Errorf("unexpected paired output state %v", output["state"])
				}
				raw, err := json.Marshal([]any{list, detail})
				if err != nil {
					t.Fatal(err)
				}
				check("Timeline", raw, capture == "0")
			})
		}
	}
}

// The hook receives an inline edit that mentions a protected command. Even
// when the gate stops it before execution, Timeline needs the exact text.
func TestTimelineIntegrationBlockedShellCommand(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	const command = `python3 - <<'PY'
from pathlib import Path
import sys
pp = sys.argv[1:] or ['fixture.md']
p = Path(pp[0])
p.write_text(p.read_text().replace('OpenBox login page', 'Sign-in page'))
PY`
	const sid = "blocked-inline-edit"
	for _, tc := range []struct{ provider, tool, field string }{
		{"claude-code", "Bash", "command"},
		{"codex", "exec_command", "cmd"},
		{"muse", "shell", "command"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			root := t.TempDir()
			project := filepath.Join(root, "project")
			if err := os.MkdirAll(project, 0o700); err != nil {
				t.Fatal(err)
			}
			baseURL, requests := timelineIntegrationNoEgressServer(t)
			env, agentID := timelineIntegrationEnv(t, root, true, baseURL)
			managed := filepath.Join(root, "managed.json")
			writeAcceptanceFixture(t, managed, settingstest.WithLockedAtBlock(t, "{}", settingstest.PreviousDefaultBlocks...), 0o600)
			env = append(env, devconfig.EnvManagedConfig+"="+managed)
			payload, err := json.Marshal(map[string]any{
				"hook_event_name": "PreToolUse", "session_id": sid, "cwd": project, "turn_id": "turn-1", "permission_mode": "default",
				"tool_name": tc.tool, "tool_use_id": "inline-edit", "tool_input": map[string]string{tc.field: command},
			})
			if err != nil {
				t.Fatal(err)
			}
			stdout := runTimelineIntegrationHook(t, bin, env, tc.provider, timelineIntegrationEvent{hook: "PreToolUse"}, payload)
			if reason := wireDenial(t, stdout); !strings.Contains(reason, "self-protection/install-commands") {
				t.Fatalf("unexpected denial: %s", reason)
			}
			ref := timelineIntegrationSessionRef(t, tc.provider, agentID, project, sid)
			list, _ := runTimelineIntegrationCLI(t, bin, env, ref)
			tool, detail := timelineIntegrationExactTool(t, bin, env, ref, list, "inline-edit")
			input := detail["content"].(map[string]any)["input"].(map[string]any)
			if tool["execution"] != "prevented" || input["state"] != "captured" || input["value"] != command {
				t.Errorf("blocked command missing or changed, execution=%v input=%v", tool["execution"], input)
			}
			if n := requests.Load(); n != 0 {
				t.Errorf("blocked standalone command attempted %d requests", n)
			}
		})
	}
}
