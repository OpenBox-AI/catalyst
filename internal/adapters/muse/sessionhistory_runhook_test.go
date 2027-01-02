package muse

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
)

func TestSessionHistory_Muse(t *testing.T) {
	s := newMuseReviewSession(t, "session-history")
	museSessionHistory(t, s.sid, s.root).Run(t)
}

func TestCommandLineRule_Muse(t *testing.T) {
	s := newMuseReviewSession(t, "command-line")
	museSessionHistory(t, s.sid, s.root).RunCommandLine(t)
}

func museSessionHistory(t *testing.T, sid, root string) hookflowtest.SessionHistory {
	return hookflowtest.SessionHistory{Scope: museScope(t, sid, root), Root: root, Failed: "PostToolUseFailure", End: payload("SessionEnd", sid, root, map[string]any{"reason": "other"}),
		Start: payload("SessionStart", sid, root, map[string]any{"source": "startup"}),
		Hook:  func(hook, payload string) string { out, _ := runHook(t, hook, payload); return out },
		Event: func(hook, id, command string) string {
			ev := map[string]any{"tool_name": "bash", "tool_use_id": id, "tool_input": map[string]string{"command": command}}
			switch hook {
			case "PostToolUse":
				ev["tool_response"] = map[string]string{"stdout": ""}
			case "PostToolUseFailure":
				ev["error"] = "exit status 1"
			}
			return payload(hook, sid, root, ev)
		},
		Denied: func(out string) bool { return strings.Contains(out, `"deny"`) },
		Core:   func(verdict string) { serveCore(t, fakecore.Script{Default: verdict}) },
	}
}

func TestLateRuleCheckPersonal_Muse(t *testing.T) {
	goalEnv(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	museSessionHistory(t, "late-rule-check", root).RunLateRuleCheck(t)
}

func TestBrokenGitPersonal_Muse(t *testing.T) {
	goalEnv(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	museSessionHistory(t, "broken-git", root).RunBrokenGit(t)
}

func TestHeldSecretsPersonal_Muse(t *testing.T) {
	goalEnv(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	museSessionHistory(t, "held-secrets", root).RunHeldSecrets(t, "write_file", "edit_file", "find", "replace", false)
}

func TestLostWorkPersonal_Muse(t *testing.T) {
	goalEnv(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	museSessionHistory(t, "lost-work", root).RunLostWork(t)
}

func TestOwnCorrectionsPersonal_Muse(t *testing.T) {
	goalEnv(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	museSessionHistory(t, "own-corrections", root).RunOwnCorrections(t)
}

func TestRecentProjectPersonal_Muse(t *testing.T) {
	goalEnv(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	museSessionHistory(t, "recent-project", root).RunRecentProject(t)
}
