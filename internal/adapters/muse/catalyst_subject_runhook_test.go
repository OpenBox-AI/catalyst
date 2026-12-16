package muse

import (
	"io"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

// Muse's bash runs a command in its tool_input.workdir. A hard block on
// such a command names that folder in the system prompt, where
// self-protection found the protected file, not the session's directory:
// the developer confirms the action that runs.
func TestCatalystHardBlockPromptNamesTheWorkdir_Muse(t *testing.T) {
	s := newMuseReviewSession(t, "hard-block-workdir-muse")
	autonomousOff(t)
	started := hardBlockConfirmer(t)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	call := payload("PreToolUse", s.sid, s.root, map[string]any{"tool_name": "bash", "tool_use_id": "call-workdir",
		"tool_input": map[string]string{"command": "rm -f rules.yaml", "workdir": home}})
	label := s.chatHold(call)
	if out := s.prompt("explicit", "", label+": Allow once"); !strings.Contains(out, "needs your confirmation outside the chat") || len(*started) != 1 {
		t.Fatalf("explicit reply = %s, confirmations %v", out, *started)
	}
	req, err := hookflow.LoadConfirmRequest((*started)[0])
	if err != nil || req.Kind != hookflow.ConfirmCatalyst {
		t.Fatalf("confirmation request = %+v, %v", req, err)
	}
	defer hookflow.FinishConfirm((*started)[0])
	var shown []string
	t.Run("system prompt", func(t *testing.T) {
		asked := approvalsigtest.Confirmed(t, true)
		_, _ = hookflow.ApplyConfirmedReply(t.Context(), log.New(io.Discard, "", 0), req)
		shown = asked.Seen()
	})
	if len(shown) != 1 {
		t.Fatalf("the system prompt showed %q", shown)
	}
	where := filepath.Clean(home)
	if r := []rune(where); len(r) > 30 {
		where = string(r[len(r)-30:])
	}
	if text := shown[0]; !strings.Contains(text, `bash "rm -f rules.yaml" in `) || !strings.Contains(text, where+". Bypasses self-protection.") ||
		strings.Contains(text, filepath.Base(s.root)+". Bypasses") {
		t.Fatalf("the prompt %q does not name the workdir %s", text, home)
	}
}
