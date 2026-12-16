package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

func TestCodexPrivateHandoffRealHook(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and invokes the real hook")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, tc := range []struct {
		name    string
		capture bool
	}{{"capture-off", false}, {"capture-on", true}} {
		t.Run(tc.name, func(t *testing.T) { checkCodexPrivateHandoff(t, bin, tc.capture) })
	}
}
func checkCodexPrivateHandoff(t *testing.T, bin string, capture bool) {
	t.Helper()
	root := constraints.Canonical(t.TempDir())
	env, agent := timelineIntegrationEnv(t, root, capture, "")
	project := filepath.Join(root, "codex-home", "worktrees", "project")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", project, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	home := filepath.Join(root, "home")
	t.Setenv(devconfig.EnvHome, home)
	on := true
	if err := devconfig.WriteConfig(filepath.Join(root, "dev.json"), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Enabled: &on}}); err != nil {
		t.Fatal(err)
	}
	const instruction = "File `release-note.md` must exist at handoff."
	if err := os.WriteFile(filepath.Join(home, localcore.UserRuleFile), []byte("version: 2\nrules:\n  - id: require-release-note\n    text: "+instruction+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const sid = "excluded-from-history"
	const canary = "private-file-name-canary-9284"
	if err := os.WriteFile(filepath.Join(project, canary), []byte("private checkout content"), 0600); err != nil {
		t.Fatal(err)
	}
	scope := constraints.Scope{Provider: "codex", AgentID: agent, Checkout: project, SessionID: sid, RuleDecisionsOnly: true}
	stop := func(message string, active bool) string {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"hook_event_name": "Stop", "session_id": sid, "cwd": project, "turn_id": "turn", "last_assistant_message": message, "stop_hook_active": active})
		if err != nil {
			t.Fatal(err)
		}
		return runTimelineIntegrationHook(t, bin, env, "codex", timelineIntegrationEvent{hook: "Stop"}, raw)
	}
	message := "I am handing this back.\n" + hookflow.HandoffMarker
	var result struct{ Decision, Reason string }
	out := stop(message, false)
	if err := json.Unmarshal([]byte(out), &result); err != nil || result.Decision != "block" || !strings.Contains(result.Reason, "hidden from Decisions") {
		t.Fatalf("private correction: %q (%v)", out, err)
	}
	if out = stop(message, true); out != "" {
		t.Fatalf("repeated hold %q", out)
	}
	s, err := constraints.Load(scope)
	if err != nil || len(constraints.OutstandingObligations(s)) == 0 || s.FollowThrough.Pending == "" || s.FollowThrough.Pending == "unverified" {
		t.Fatalf("missing private decision: %q %v", s.FollowThrough.Pending, err)
	}
	store, err := sessionstate.StoreFor("codex")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := store.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil || len(fields) != 1 || fields["follow_through"] == nil {
		t.Fatalf("unexpected private projection: %v", err)
	}
	if bytes.Contains(raw, []byte(message)) || bytes.Contains(raw, []byte(instruction)) || bytes.Contains(raw, []byte(canary)) {
		t.Fatal("raw content in private projection")
	}
	listed, err := constraints.List("codex")
	if err != nil || len(listed) != 0 {
		t.Fatalf("private session appeared in session browsing: %v, %v", listed, err)
	}
	cmd := exec.CommandContext(t.Context(), bin, "attention", "--json", "--provider", "codex")
	cmd.Env = env
	resultJSON, err := cmd.Output()
	if err != nil {
		t.Fatalf("Decisions read failed: %v", err)
	}
	var view attentionView
	if err := json.Unmarshal(resultJSON, &view); err != nil || view.TotalItems != 0 || bytes.Contains(resultJSON, []byte(s.FollowThrough.Pending)) {
		t.Fatalf("private decision appeared in desktop projection: %v", err)
	}
	scope.RuleDecisionsOnly = false
	if raw, err = store.Load(scope); err != nil || len(raw) != 0 {
		t.Fatal("wrote a regular session for private Stop")
	}
	for _, dir := range []string{home, filepath.Join(root, "trace"), filepath.Join(root, "spool")} {
		err = filepath.WalkDir(dir, func(path string, d os.DirEntry, e error) error {
			if os.IsNotExist(e) {
				return nil
			}
			if e != nil {
				return e
			}
			if d.IsDir() {
				return nil
			}
			raw, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			if bytes.Contains(raw, []byte(canary)) || bytes.Contains(raw, []byte(message)) {
				t.Fatalf("excluded filename or message retained in %s", filepath.Base(path))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
