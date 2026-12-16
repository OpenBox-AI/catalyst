package codex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func rollout(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func item(payload string) string {
	return `{"timestamp":"t","type":"response_item","payload":` + payload + `}`
}

func TestReasoningBeforeIsTheAssistantTextSinceTheLastOutput(t *testing.T) {
	path := rollout(t,
		item(`{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix the login page"}]}`),
		item(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Earlier."}]}`),
		item(`{"type":"function_call_output","call_id":"c0","output":"ok"}`),
		`{"timestamp":"t","type":"event_msg","payload":{"type":"token_count"}}`,
		item(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Now billing."}]}`),
		item(`{"type":"function_call","name":"shell","call_id":"c1","arguments":"{}"}`))
	if got := reasoningBefore(path, &HookEvent{}); got != "Now billing." {
		t.Fatalf("reasoning = %q", got)
	}
}

func TestReasoningBeforeIsEmptyForASubagentOrAMissingRollout(t *testing.T) {
	path := rollout(t, item(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"x"}]}`))
	if got := reasoningBefore(path, &HookEvent{AgentID: "a1"}); got != "" {
		t.Fatalf("a subagent call read the parent's text: %q", got)
	}
	if got := reasoningBefore(filepath.Join(t.TempDir(), "none"), &HookEvent{}); got != "" {
		t.Fatalf("a missing rollout gave %q", got)
	}
}
