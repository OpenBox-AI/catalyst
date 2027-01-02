package claudecode

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
)

func claudeSessionHistory(t *testing.T, sid, root string, core func(string)) hookflowtest.SessionHistory {
	event := func(hook string, extra map[string]any) string {
		extra["hook_event_name"], extra["session_id"], extra["cwd"] = hook, sid, root
		raw, _ := json.Marshal(extra)
		return string(raw)
	}
	return hookflowtest.SessionHistory{Scope: goalScope(t, sid, root), Root: root, Failed: "PostToolUseFailure", Core: core,
		Start: event("SessionStart", map[string]any{"source": "startup"}), End: sessionEndPayload(sid, "other"),
		Hook: func(hook, payload string) string { return runHookOut(t, hook, payload) },
		Event: func(hook, id, command string) string {
			ev := map[string]any{"tool_name": "Bash", "tool_use_id": id, "tool_input": map[string]string{"command": command}}
			switch hook {
			case "PostToolUse":
				ev["tool_response"] = map[string]string{"stdout": "", "stderr": ""}
			case "PostToolUseFailure":
				ev["error"] = "exit status 1"
			}
			return event(hook, ev)
		},
		Denied: func(out string) bool {
			if strings.TrimSpace(out) == "" {
				return false
			}
			decision, _ := denyOf(t, out)
			return decision == ccDecisionDeny
		},
	}
}

func TestSessionHistory_Claude(t *testing.T) {
	s := newClaudeReviewSession(t, "session-history")
	claudeSessionHistory(t, s.sid, s.w.root, func(verdict string) { url, _ := serveEvaluate(t, verdict, 200, 0); evalCreds(t, url) }).Run(t)
}

func TestCommandLineRule_Claude(t *testing.T) {
	s := newClaudeReviewSession(t, "command-line")
	url, _ := serveEvaluate(t, `{"verdict":"allow"}`, 200, 0)
	evalCreds(t, url)
	claudeSessionHistory(t, s.sid, s.w.root, nil).RunCommandLine(t)
}

// Personal mode checks the rule a second time, from the developer's own
// rule files, with the same calls.
func TestSessionHistoryPersonal_Claude(t *testing.T) {
	standaloneHookEnv(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	claudeSessionHistory(t, "session-history-personal", root, nil).Run(t)
}

func TestLateRuleCheckPersonal_Claude(t *testing.T) {
	standaloneHookEnv(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	claudeSessionHistory(t, "late-rule-check", root, nil).RunLateRuleCheck(t)
}

func TestBrokenGitPersonal_Claude(t *testing.T) {
	standaloneHookEnv(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	claudeSessionHistory(t, "broken-git", root, nil).RunBrokenGit(t)
}

func TestHeldSecretsPersonal_Claude(t *testing.T) {
	standaloneHookEnv(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	claudeSessionHistory(t, "held-secrets", root, nil).RunHeldSecrets(t, "Write", "Edit", "old_string", "new_string", false)
}

func TestLostWorkPersonal_Claude(t *testing.T) {
	standaloneHookEnv(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	claudeSessionHistory(t, "lost-work", root, nil).RunLostWork(t)
}

func TestOwnCorrectionsPersonal_Claude(t *testing.T) {
	standaloneHookEnv(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	claudeSessionHistory(t, "own-corrections", root, nil).RunOwnCorrections(t)
}

func TestRecentProjectPersonal_Claude(t *testing.T) {
	standaloneHookEnv(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	claudeSessionHistory(t, "recent-project", root, nil).RunRecentProject(t)
}
