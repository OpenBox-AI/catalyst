//go:build darwin

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

func TestProviderUsesFirstChangeChoiceAfterKeyRotation(t *testing.T) {
	for _, tool := range provider.Supported() {
		t.Run(tool, func(t *testing.T) {
			repo, root := t.TempDir(), t.TempDir()
			endpoint, requests := timelineIntegrationNoEgressServer(t)
			env, _ := timelineIntegrationEnv(t, root, false, endpoint)
			for _, item := range env {
				key, value, _ := strings.Cut(item, "=")
				t.Setenv(key, value)
			}
			t.Setenv("OPENBOX_SESSION_DIR", filepath.Join(root, "sessions"))
			t.Setenv("CLAUDE_BIN", filepath.Join(root, "absent-claude"))
			t.Setenv("CODEX_BIN", filepath.Join(root, "absent-codex"))
			t.Setenv("MUSE_HOME", filepath.Join(root, "muse"))
			t.Setenv("OPENBOX_REALTIME", "0")
			enabled := true
			if err := devconfig.WriteConfig(os.Getenv(devconfig.EnvConfigPath), devconfig.Update{
				LocalConstraints: &devconfig.LocalConstraintsConfig{Enabled: &enabled},
			}); err != nil {
				t.Fatal(err)
			}
			bindProviderForTest(t, tool)
			scope, err := hookflow.GoalScopeFor(tool, "upgrade-session", repo)
			if err != nil {
				t.Fatal(err)
			}
			rotate := prepareRuleChoiceUpgrade(t)
			text := hookflowtest.FirstChange(t, scope)
			rotate()
			for _, step := range []struct {
				id, command string
				hold        bool
			}{
				{"read", "cat docs/guide.md", false},
				{"first", "echo changed > docs/guide.md", true},
				{"retry", "echo changed > docs/guide.md", false},
				{"second", "echo another >> docs/guide.md", false},
			} {
				payload := observedNativeCommand(tool, step.command)
				payload["hook_event_name"] = "PreToolUse"
				payload["session_id"] = scope.SessionID
				payload["turn_id"] = "rotation-turn"
				payload["tool_use_id"] = step.id
				payload["cwd"] = repo
				payload["permission_mode"] = "default"
				input, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				a, out, errOut := testApp(nil)
				a.stdin = bytes.NewReader(input)
				if code := a.run([]string{"hook", tool, managedHookArg, "PreToolUse"}); code != exitOK {
					t.Fatalf("%s: exit %d: %s", step.id, code, errOut)
				}
				held := strings.Contains(out.String(), `"permissionDecision":"deny"`)
				told := strings.Contains(out.String(), text)
				if held != step.hold || told != step.hold || (!held && tool != "muse" && out.Len() != 0 && !strings.Contains(out.String(), "ALLOW")) {
					t.Fatalf("%s: unexpected provider response: %q (%s)", step.id, out, errOut)
				}
			}
			if requests.Load() != 0 {
				t.Fatal("hook attempted external communication")
			}
		})
	}
}
