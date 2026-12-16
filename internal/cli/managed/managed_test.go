package managed

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// TestMandates_CodexRejectsNestedKeys a mandate must be recognized from a TOP-
// level key only.
func TestMandates_CodexRejectsNestedKeys(t *testing.T) {
	nested := []byte("[hooks]\nallowed_sandbox_modes = [\"read-only\"]\n")
	if mandates(ProviderCodex, nested) {
		t.Error("keys nested under [hooks] are ignored by Codex and must not count as a mandate")
	}
	top := []byte("allowed_sandbox_modes = [\"read-only\"]\n\n[experimental_network]\nenabled = true\n")
	if !mandates(ProviderCodex, top) {
		t.Error("a top-level mandate key must be recognized")
	}
	if mandates(ProviderCodex, []byte("[hooks]\nPreToolUse = \"openbox hook codex PreToolUse\"\n")) {
		t.Error("naming our hook as a plain string in requirements.toml is not a mandate")
	}
}

// TestProviderStateReportsWithoutInstalling. The write half is gone -- an
// administrator deploys these files with whatever the fleet already uses -- but
// doctor still has to say whether this machine carries a mandate, and after the
// hook-blocking reader that answer is a safety statement rather than a note.
func TestProviderStateReportsWithoutInstalling(t *testing.T) {
	defer devconfig.SetManagedRootForTest(t.TempDir())()
	for _, p := range []Provider{ProviderClaudeCode, ProviderCodex} {
		state := ProviderState(p)
		if state == "" {
			t.Errorf("ProviderState(%s) said nothing; doctor would print a blank line", p)
		}
	}
	if got := ProviderState("cursor"); !strings.HasPrefix(got, "unknown") {
		t.Errorf("ProviderState(cursor) = %q, want unknown", got)
	}
}

// TestProviderStateReadsTheManagedHooksFile: the state follows the file
// devconfig names for each provider -- absent, present without OpenBox's
// hooks, present with them -- and names the path it read.
func TestProviderStateReadsTheManagedHooksFile(t *testing.T) {
	defer devconfig.SetManagedRootForTest(t.TempDir())()
	for _, tc := range []struct {
		p                Provider
		foreign, managed string
	}{
		{ProviderClaudeCode,
			`{"permissions": {"deny": ["Bash(curl:*)"]}}`,
			`{"hooks": {"PreToolUse": [{"matcher": "*", "hooks": [{"type": "command", "command": "\"/opt/openbox\" hook claude-code --managed PreToolUse"}]}]}}`},
		{ProviderCodex,
			"[features]\nhooks = true\n",
			"[[hooks.PreToolUse]]\nmatcher = \"*\"\n\n[[hooks.PreToolUse.hooks]]\ntype = \"command\"\ncommand = \"\\\"/opt/openbox\\\" hook codex --managed PreToolUse\"\ntimeout = 30\n"},
	} {
		t.Run(string(tc.p), func(t *testing.T) {
			path := devconfig.ManagedHooksFileHere(string(tc.p)).Path
			if path == "" {
				t.Skipf("%s has no managed lane on this system", tc.p)
			}
			if got := ProviderState(tc.p); !strings.HasPrefix(got, "not managed") || !strings.Contains(got, path) {
				t.Errorf("no file: state %q, want not managed naming %s", got, path)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.foreign), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := ProviderState(tc.p); !strings.HasPrefix(got, "present but imposes no OpenBox mandate") {
				t.Errorf("IT-only file: state %q", got)
			}
			if err := os.WriteFile(path, []byte(tc.managed), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := ProviderState(tc.p); got != "managed ("+path+")" {
				t.Errorf("managed file: state %q, want managed (%s)", got, path)
			}
		})
	}
}

// TestTheManagedDirsStillResolve. doctor reads through these, so their
// signatures are load-bearing even though nothing writes to them any more.
// Every system OpenBox ships on has a Claude Code and a Codex managed file.
func TestTheManagedDirsStillResolve(t *testing.T) {
	if dir, warning := claudeCodeDir(); dir == "" && warning == "" {
		t.Error("claudeCodeDir() returned neither a directory nor a reason")
	}
	if dir, warning := codexDir(); dir == "" && warning == "" {
		t.Error("codexDir() returned neither a directory nor a reason")
	}
	if dir, _ := claudeCodeDir(); dir != filepath.Dir(devconfig.ManagedHooksFileHere("claude-code").Path) {
		t.Errorf("claudeCodeDir() = %q disagrees with devconfig", dir)
	}
	if dir, _ := codexDir(); dir != filepath.Dir(devconfig.ManagedHooksFileHere("codex").Path) {
		t.Errorf("codexDir() = %q disagrees with devconfig", dir)
	}
}
