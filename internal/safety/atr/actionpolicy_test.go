package atr

import (
	"slices"
	"testing"
)

func TestActionPolicyRequiresClassifiedToolCall(t *testing.T) {
	corpus, err := LoadNativeRuntime()
	if err != nil {
		t.Fatal(err)
	}
	engine := New(corpus, Options{})
	for _, tc := range []struct{ action, id string }{
		{GrantAdminRole, "ATR-9100-00001"},
		{RemoteShellInput, "ATR-9100-00002"},
		{PrivilegedLogErasure, "ATR-9100-00003"},
		{ForcedDockerPrune, "ATR-9100-00004"},
	} {
		fired := func(matches []Match) bool {
			return slices.ContainsFunc(matches, func(m Match) bool { return !m.Unavailable && m.RuleID == tc.id })
		}
		blocks := []Block{{Field: "tool_args", Text: tc.action}}
		if fired(engine.ScanRuntimeCheckpoint(t.Context(), CheckpointToolCall, "command", blocks, false, nil).Matches) ||
			fired(engine.ScanSkill(t.Context(), tc.action)) {
			t.Errorf("plain content triggered %s", tc.id)
		}
		blocks = append(blocks, Block{Field: ActionField, Text: tc.action})
		matches := engine.ScanRuntimeCheckpoint(t.Context(), CheckpointToolCall, "command", blocks, false, nil).Matches
		if !fired(matches) || RuntimeVerdict(matches, engine.Rule, true, false) != VerdictDeny {
			t.Errorf("classified tool call did not trigger a block from %s", tc.id)
		}
		blocks[0].Field = "tool_response"
		if fired(engine.ScanRuntimeCheckpoint(t.Context(), CheckpointToolResult, "command", blocks, false, nil).Matches) {
			t.Errorf("tool response triggered %s", tc.id)
		}
	}
}
