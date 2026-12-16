package muse

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// In Cloud mode Muse runs the native tool-result pass as Claude Code and
// Codex do: a credential in a tool result is recorded, the agent is told
// (at Block, that the result was blocked: Muse's PostToolUse is async, so
// the refusal is context, never a decision), and the finding reaches core.
func TestCloudToolResultSecretIsNotedAndDelivered(t *testing.T) {
	// A synthetic access-key shape, never a real credential.
	key := "AKIA" + "QX3KZ7NB4MWT2PLE"
	for _, mode := range []string{settings.Monitor, settings.Enforce} {
		t.Run(mode, func(t *testing.T) {
			setHookEnv(t)
			f := serveCore(t, fakecore.Script{Default: allowJSON})
			if devconfig.Standalone() {
				t.Fatal("setup: the hook runs in Personal mode")
			}
			settingstest.Save(t, store.Dir(os.Getenv(devconfig.EnvHome)), settings.File{Version: settings.FileVersion,
				Checks: map[string]string{"secret_in_tool_result": mode}})
			var doc map[string]any
			if err := json.Unmarshal([]byte(fixture(t, "post-tool-use", "s-result")), &doc); err != nil {
				t.Fatal(err)
			}
			doc["tool_response"] = "example credential shape: " + key
			post, _ := json.Marshal(doc)

			runHook(t, "PreToolUse", fixture(t, "pre-tool-use-bash", "s-result"))
			out, _ := runHook(t, "PostToolUse", string(post))
			if strings.Contains(out, key) {
				t.Fatal("the answer repeats the credential")
			}
			want := "credential format"
			if mode == settings.Enforce {
				want = "set to Block"
			}
			if !strings.Contains(out, want) || strings.Contains(out, `"decision"`) {
				t.Fatalf("the agent was not told (%s): %d bytes", want, len(out))
			}
			endSession(t, fixture(t, "session-end", "s-result"), "s-result")

			delivered := false
			for _, r := range f.Inbox() {
				raw := string(r.Raw)
				if strings.Contains(raw, key) {
					t.Fatal("the credential reached the wire")
				}
				delivered = delivered || strings.Contains(raw, "safety_finding") && strings.Contains(raw, "secret_in_tool_result")
			}
			if !delivered {
				t.Fatal("the tool-result finding never reached core")
			}
		})
	}
}
