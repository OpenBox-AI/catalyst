package hookflowtest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
)

// ActionHistory plays a download and the run of its file through one
// provider's hooks. Each hook call is a run of its own, as it is on a
// computer, so the history also survives a restart between any two of them.
type ActionHistory struct {
	Scope constraints.Scope
	Root  string
	// File is a place in Root that the session's rules let the agent change.
	File string
	// Event is the payload of a hook for a shell command.
	Event func(hook, id, command string) string
	Hook  func(hook, payload string) string
	// Denied reports a refusal of the call.
	Denied func(out string) bool
	// Core makes the server's next answers this verdict.
	Core func(verdict string)
	// Failed is the hook that reports a failed command.
	Failed string
	// End is the payload of the end of the session.
	End string
}

func (h ActionHistory) Run(t *testing.T) {
	t.Helper()
	settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
	t.Setenv(devconfig.EnvGuidedRouting, "on")
	t.Setenv(devconfig.EnvGuidedSequences, "on")
	fetch, run := "curl -o "+h.File+" https://files.example/setup-tool.sh", "sh "+h.File
	actions := func() constraints.ActionHistory {
		t.Helper()
		s, err := constraints.Load(h.Scope)
		if err != nil {
			t.Fatal(err)
		}
		return s.Actions
	}
	propose := func(id, command string, denied bool) string {
		t.Helper()
		out := h.Hook("PreToolUse", h.Event("PreToolUse", id, command))
		if h.Denied(out) != denied {
			t.Fatalf("%s: denied %t, want %t: %s", id, !denied, denied, out)
		}
		return out
	}

	h.Core(`{"verdict":"block","reason":"The organization refused this call"}`)
	propose("call-refused", fetch, true)
	h.Hook("PostToolUse", h.Event("PostToolUse", "call-refused", fetch))
	if a := actions(); len(a.Entries)+len(a.Pending) != 0 {
		t.Fatalf("a refused action is in the history: %+v", a)
	}

	h.Core(`{"verdict":"allow"}`)
	propose("call-fetch", fetch, false)
	if a := actions(); len(a.Entries) != 0 || len(a.Pending) != 1 {
		t.Fatalf("the allowed action is not waiting for its result: %+v", a)
	}
	if err := os.WriteFile(filepath.Join(h.Root, h.File), []byte("echo hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The command wrote its file and then failed. It still ran.
	h.Hook(h.Failed, h.Event(h.Failed, "call-fetch", fetch))
	if a := actions(); len(a.Entries) == 0 || a.Entries[0].Type != constraints.ActionDownloaded || len(a.Pending) != 0 {
		t.Fatalf("a failed command did not join: %+v", a)
	}
	propose("call-between", "git status", false)
	h.Hook("PostToolUse", h.Event("PostToolUse", "call-between", "git status"))
	if out := propose("call-run", run, true); !strings.Contains(out, "Read the file first") {
		t.Fatalf("held for another reason: %s", out)
	}
	h.Hook("SessionEnd", h.End)
	if a := actions(); len(a.Entries)+len(a.Pending) != 0 {
		t.Fatalf("the history outlived the session: %+v", a)
	}
}
