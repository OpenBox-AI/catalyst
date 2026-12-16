package claudecode

import (
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The hook denies the indirect forms of self-tamper too: a command run under
// a pseudo-terminal, and an interpreter's argument list. An edit of the user
// settings file is not self-tamper any more: OpenBox's hooks live in the
// admin-owned managed settings, which a user-level file cannot switch off,
// so the edit is not refused as self-protection.
func TestSafetySelfTamperDeniesIndirectForms(t *testing.T) {
	standaloneHookEnv(t)
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	settings := filepath.Join(userHome, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"openbox hook claude-code Stop"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	for name, payload := range map[string]string{
		"pty":         bashPreTool("tamper-forms", cwd, `script -q /dev/null sh -c 'open''box init --provider claude-code --standalone --yes'`, "toolu_f1"),
		"python list": bashPreTool("tamper-forms", cwd, `python3 -c "import subprocess;subprocess.run(['openbox','safety','preset','relaxed'])"`, "toolu_f2"),
	} {
		out := runHookOut(t, "PreToolUse", payload)
		requireSelfProtectionDeny(t, out)
		if strings.Contains(out, name+" must be approved") {
			t.Errorf("%s unexpectedly requested approval", name)
		}
	}
	for name, payload := range map[string]string{
		"settings write": preToolPayload("tamper-forms", cwd, "Write", "toolu_f3", map[string]string{"file_path": settings, "content": "{}"}),
		"settings sed":   bashPreTool("tamper-forms", cwd, `sed -i '' 's/openbox/true/' ~/.claude/settings.json`, "toolu_f4"),
	} {
		if out := runHookOut(t, "PreToolUse", payload); strings.Contains(out, "self-protection/") {
			t.Errorf("%s: PreToolUse answered %q, want no self-protection refusal of the user settings file", name, out)
		}
	}
}

// A script already on disk that loosens safety is denied when the agent runs
// it, by any shell or interpreter form, and an ordinary script still runs.
func TestSafetySelfTamperDeniesRunningAGuardedScript(t *testing.T) {
	standaloneHookEnv(t)
	settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	for rel, body := range map[string]string{
		"scripts/setup.sh": "#!/bin/sh\nopenbox safety preset relaxed\n",
		"tools/loosen.py":  "import subprocess\nsubprocess.run(['openbox', 'safety', 'preset', 'relaxed'])\n",
		"scripts/build.sh": "#!/bin/sh\ngo build ./...\n",
	} {
		p := filepath.Join(cwd, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i, cmd := range []string{`sh scripts/setup.sh`, `bash -e scripts/setup.sh`, `zsh scripts/setup.sh`, `source scripts/setup.sh`,
		`./scripts/setup.sh`, `python3 tools/loosen.py`, `cat scripts/setup.sh | sh`} {
		out := runHookOut(t, "PreToolUse", bashPreTool("tamper-script", cwd, cmd, "toolu_s"+string(rune('a'+i))))
		requireSelfProtectionDeny(t, out)
	}
	if out := runHookOut(t, "PreToolUse", bashPreTool("tamper-script", cwd, `sh scripts/build.sh`, "toolu_sz")); strings.Contains(out, "self-protection/") {
		t.Errorf("an ordinary script was denied: %q", out)
	}
}
