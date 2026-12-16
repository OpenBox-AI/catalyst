package muse

import (
	"strings"
	"testing"
)

// The chat question offers the "Action N: Wrong" label in one line. The
// label is taken from the developer's typed prompt, releases nothing (the
// retry is still held under the same question), and the developer's Allow
// once after it releases the one retry.
func TestCatalystChatWrongLabel_Muse(t *testing.T) {
	s := newMuseReviewSession(t, "chat-wrong-muse")
	prompts := autonomousOff(t)
	edit := func(id string) string { return s.apiEdit(s.sid, id, "fetch('/v2/login')") }
	out, _ := runHook(t, "PreToolUse", edit("call-held"))
	reason := denyReasonOf(t, out)
	m := catalystChatLabel.FindStringSubmatch(reason)
	if m == nil || !strings.Contains(reason, m[1]+": Wrong") || !strings.Contains(reason, "releases nothing") {
		t.Fatalf("the question does not offer the label form: %q", reason)
	}
	label := m[1]
	if out := s.prompt("wrong-turn", "", label+": Wrong"); !strings.Contains(out, "recorded the developer's label that "+label) || !strings.Contains(out, "releases nothing") {
		t.Fatalf("the label was not taken: %s", out)
	}
	if again := s.chatHold(edit("call-after-label")); again != label {
		t.Fatalf("after the label the retry was asked as %s, want %s still held", again, label)
	}
	if out := s.prompt("answer-turn", "", label+": Allow once"); !strings.Contains(out, "recorded the developer's Allow once for "+label) {
		t.Fatalf("the answer after the label was not taken: %s", out)
	}
	s.admitted(edit("call-retry"), "call-retry")
	if n := prompts.Load(); n != 0 {
		t.Fatalf("%d system prompts opened", n)
	}
}
