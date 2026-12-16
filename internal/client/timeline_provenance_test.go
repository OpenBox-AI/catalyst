package client

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

func provenanceFixture() *EventProvenance {
	return &EventProvenance{
		Version: 1, Provider: "claude-code", SessionID: "session-private", SessionRef: "sref1-private",
		HookInvocationID: "invocation-private", EventID: "event-private", WireActivityID: "wire-private",
		Kind: "tool", Source: "hook", Tool: "Bash", RequestID: "request-private",
		ToolCallID: "call-private", TurnID: "turn-private", ThreadID: "thread-private",
		ParentID: "parent-private", LaunchID: "launch-private", RequestIdentity: "identity-private",
	}
}

func provenanceEvent() DevEvent {
	return DevEvent{
		SchemaVersion:   SchemaVersion,
		EventID:         "evt-provenance",
		EventType:       EventToolCall,
		SessionID:       "session-private",
		DeveloperDID:    "did:aip:provenance",
		Timestamp:       time.Date(2026, 11, 14, 4, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
		StartedAt:       time.Date(2026, 11, 14, 4, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
		Tool:            Tool{Name: "claude-code", Kind: ToolShell},
		Metadata:        map[string]any{"provider": "claude-code", "tool_name": "Bash"},
		LocalProvenance: provenanceFixture(),
	}
}

func TestLocalProvenanceNeverEntersOrdinaryEventJSON(t *testing.T) {
	raw, err := json.Marshal(provenanceEvent())
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"_openbox_local_provenance", "sref1-private", "invocation-private", "request-private", "launch-private"} {
		if bytes.Contains(raw, []byte(forbidden)) {
			t.Fatalf("ordinary DevEvent JSON leaked local provenance %q: %s", forbidden, raw)
		}
	}
}

func TestLocalProvenanceNeverEntersRemotePayload(t *testing.T) {
	raw, err := buildPayload(provenanceEvent())
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"_openbox_local_provenance", "sref1-private", "invocation-private", "request-private", "call-private", "launch-private"} {
		if bytes.Contains(raw, []byte(forbidden)) {
			t.Fatalf("remote payload leaked local provenance %q: %s", forbidden, raw)
		}
	}
}
