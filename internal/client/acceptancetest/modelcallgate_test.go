package acceptancetest

import (
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
)

// TestModelCallGateActivityIDNamespaceIsDisjoint gives every producer the same request id
// text and requires distinct activity ids: core dedupes on the id, so a shared
// namespace would silently absorb one producer's row into another's.
func TestModelCallGateActivityIDNamespaceIsDisjoint(t *testing.T) {
	const id = "same-id.1"
	zero := 0
	events := map[string]client.DevEvent{
		"llmgate": {EventType: client.EventModelCallRequested, ModelCallRequestID: id},
		"proxy":   {EventType: client.EventTurnStarted, ProxyRequestID: id},
		"otel":    {EventType: client.EventTurnStarted, OtelRequestID: id},
		"gateway": {EventType: client.EventTurnStarted, GatewayRequestID: id},
		"turn":    {EventType: client.EventTurnStarted, TurnIndex: &zero},
		"rollup":  {EventType: client.EventTurnStarted, SessionRollup: true},
		"tool":    {EventType: client.EventToolCall, Tool: client.Tool{Name: id}},
	}
	seen := map[string]string{}
	for name, ev := range events {
		ev.SessionID = "sess-1"
		got := client.WireActivityID(ev)
		if got == "" {
			t.Errorf("%s: no activity id", name)
			continue
		}
		if prev, dup := seen[got]; dup {
			t.Errorf("%s and %s both map to activity id %q", name, prev, got)
		}
		seen[got] = name
	}
}

// TestConformanceVersionMatchesTheClient: the conformance tests restate the
// version they stamp, so this is where the two are held together. The client
// stamps two versions: 1.13 on an org-mode event carrying constraint facts,
// 1.12 on every other event. The schema's own version is the newest of them
// and its schema_version enum accepts exactly the ones the client stamps.
func TestConformanceVersionMatchesTheClient(t *testing.T) {
	schema, err := conformance.LoadSchema()
	if err != nil {
		t.Fatal(err)
	}
	if got := schema["x-schema-version"]; got != client.SchemaVersionConstraintFacts {
		t.Errorf("schema x-schema-version = %v, newest client version = %q", got, client.SchemaVersionConstraintFacts)
	}
	props, _ := schema["properties"].(map[string]any)
	sv, _ := props["schema_version"].(map[string]any)
	enum, _ := sv["enum"].([]any)
	stamped := map[string]bool{client.SchemaVersion: false, client.SchemaVersionConstraintFacts: false}
	for _, v := range enum {
		s, _ := v.(string)
		if _, ok := stamped[s]; !ok {
			t.Errorf("schema_version enum accepts %q, which the client never stamps", s)
		}
		stamped[s] = true
	}
	for v, ok := range stamped {
		if !ok {
			t.Errorf("schema_version enum does not accept %q, which the client stamps", v)
		}
	}
}
