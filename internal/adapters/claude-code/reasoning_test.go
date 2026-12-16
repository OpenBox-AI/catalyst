package claudecode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeReasoningTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const (
	userPrompt  = `{"type":"user","message":{"role":"user","content":"Fix the login page"}}`
	toolResult  = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t0","content":"ok"}]}}`
	assistantTU = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Write","input":{}}]}}`
)

func assistantText(text string) string {
	return `{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hidden"},{"type":"text","text":"` + text + `"}]}}`
}

// The reasoning is the assistant text after the last user line: what the
// agent wrote before this call, not what it wrote before an earlier one.
func TestReasoningBeforeIsTheTextSinceTheLastUserLine(t *testing.T) {
	path := writeReasoningTranscript(t, userPrompt, assistantText("Earlier plan."), assistantTU, toolResult,
		assistantText("Now I will tidy billing."), assistantText("Then the form."), assistantTU)
	got := reasoningBefore(path, &HookEvent{})
	if got != "Now I will tidy billing.\n\nThen the form." {
		t.Fatalf("reasoning = %q", got)
	}
}

func TestReasoningBeforeIsEmptyWhenNothingFollowsTheUserLine(t *testing.T) {
	path := writeReasoningTranscript(t, userPrompt, assistantText("Earlier."), toolResult)
	if got := reasoningBefore(path, &HookEvent{}); got != "" {
		t.Fatalf("a stale reasoning was returned: %q", got)
	}
}

// A subagent's call, a missing transcript and a sidechain line give none.
func TestReasoningBeforeLeavesOutWhatIsNotTheMainAgents(t *testing.T) {
	path := writeReasoningTranscript(t, userPrompt, `{"type":"assistant","isSidechain":true,"message":{"content":[{"type":"text","text":"subagent"}]}}`, assistantText("Main."))
	if got := reasoningBefore(path, &HookEvent{AgentID: "a1"}); got != "" {
		t.Fatalf("a subagent call read the parent's text: %q", got)
	}
	if got := reasoningBefore(path, &HookEvent{}); got != "Main." {
		t.Fatalf("a sidechain line was read: %q", got)
	}
	if got := reasoningBefore(filepath.Join(t.TempDir(), "none.jsonl"), &HookEvent{}); got != "" {
		t.Fatalf("a missing transcript gave %q", got)
	}
}

// Only the tail of a large transcript is read, and its first, cut line is
// dropped.
func TestReasoningBeforeReadsOnlyTheTail(t *testing.T) {
	lines := []string{userPrompt, assistantText("Ancient.")}
	for i := 0; i < 3000; i++ {
		lines = append(lines, toolResult+strings.Repeat(" ", 200))
	}
	lines = append(lines, assistantText("Recent."))
	if got := reasoningBefore(writeReasoningTranscript(t, lines...), &HookEvent{}); got != "Recent." {
		t.Fatalf("reasoning = %q", got)
	}
}
