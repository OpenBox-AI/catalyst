package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
)

func codexSessionHistory(t *testing.T, sid, root string, core func(string)) hookflowtest.SessionHistory {
	log := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeLog := func(lines ...string) {
		t.Helper()
		if err := os.WriteFile(log, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeLog(`{"type":"session_meta","payload":{}}`)
	event := func(hook string, extra map[string]any) string {
		extra["hook_event_name"], extra["session_id"], extra["cwd"] = hook, sid, root
		extra["transcript_path"] = log
		raw, _ := json.Marshal(extra)
		return string(raw)
	}
	return hookflowtest.SessionHistory{Scope: goalScope(t, sid, root), Root: root, Failed: "PostToolUse", LogFailure: func(id string) { writeLog(callOutput(id, "Process exited with code 1\nOutput:\nFAIL")) }, End: event("SessionEnd", map[string]any{"reason": "other"}),
		Start: event("SessionStart", map[string]any{"source": "startup"}),
		Hook:  func(hook, payload string) string { out, _ := runHook(t, hook, payload); return out },
		Event: func(hook, id, command string) string {
			ev := map[string]any{"turn_id": "t1", "tool_name": "Bash", "tool_use_id": id, "tool_input": map[string]string{"command": command}}
			if hook == "PostToolUse" {
				ev["tool_response"] = "ok"
			}
			return event(hook, ev)
		},
		Denied: func(out string) bool {
			decision, _, _ := parsePreToolUse(t, []byte(out))
			return decision == codexDecisionDeny
		},
		Core: core,
	}
}

func TestSessionHistory_Codex(t *testing.T) {
	s := newCodexReviewSession(t, "session-history")
	codexSessionHistory(t, s.sid, s.w.root, func(verdict string) { serveVerdictServer(t, verdict) }).Run(t)
}

func TestCommandLineRule_Codex(t *testing.T) {
	s := newCodexReviewSession(t, "command-line")
	serveVerdictServer(t, `{"verdict":"allow"}`)
	codexSessionHistory(t, s.sid, s.w.root, nil).RunCommandLine(t)
}

func TestLateRuleCheckPersonal_Codex(t *testing.T) {
	standaloneHookEnv(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	codexSessionHistory(t, "late-rule-check", root, nil).RunLateRuleCheck(t)
}

func TestBrokenGitPersonal_Codex(t *testing.T) {
	standaloneHookEnv(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	codexSessionHistory(t, "broken-git", root, nil).RunBrokenGit(t)
}

func TestHeldSecretsPersonal_Codex(t *testing.T) {
	standaloneHookEnv(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	codexSessionHistory(t, "held-secrets", root, nil).RunHeldSecrets(t, "", "", "", "", true)
}

func TestLostWorkPersonal_Codex(t *testing.T) {
	standaloneHookEnv(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	codexSessionHistory(t, "lost-work", root, nil).RunLostWork(t)
}

func TestOwnCorrectionsPersonal_Codex(t *testing.T) {
	standaloneHookEnv(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	codexSessionHistory(t, "own-corrections", root, nil).RunOwnCorrections(t)
}

func TestRecentProjectPersonal_Codex(t *testing.T) {
	standaloneHookEnv(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	codexSessionHistory(t, "recent-project", root, nil).RunRecentProject(t)
}
