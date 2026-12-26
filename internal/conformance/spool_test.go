package conformance

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

const spoolProvenanceKey = "_openbox_local_provenance"

func validSpoolEnvelope() map[string]any {
	return map[string]any{
		"version":            1,
		"provider":           "claude-code",
		"session_id":         "sess-abc123",
		"session_ref":        "sref1_" + strings.Repeat("a", 64),
		"hook_invocation_id": "invocation-1",
		"event_id":           "evt-0003",
		"wire_activity_id":   "cc-act-0123456789abcdef0123456789abcdef",
		"kind":               "tool",
		"source":             "hook",
		"tool":               "Edit",
		"request_id":         "request-1",
		"tool_call_id":       "tool-call-1",
		"turn_id":            "turn-1",
		"thread_id":          "thread-1",
		"parent_id":          "parent-1",
		"launch_id":          "launch-1",
	}
}

func spoolEvent(t *testing.T, mutate func(map[string]any)) []byte {
	t.Helper()
	var event map[string]any
	if err := json.Unmarshal(read(t, "testdata/valid/tool_call.json"), &event); err != nil {
		t.Fatal(err)
	}
	mutate(event)
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestValidateSpoolEventAcceptsLegacyAndPrivateEnvelope(t *testing.T) {
	legacy := read(t, "testdata/valid/tool_call.json")
	if err := ValidateSpoolEvent(legacy, false); err != nil {
		t.Fatalf("legacy event: %v", err)
	}

	withEnvelope := spoolEvent(t, func(event map[string]any) {
		event[spoolProvenanceKey] = validSpoolEnvelope()
	})
	if err := ValidateSpoolEvent(withEnvelope, false); err != nil {
		t.Fatalf("event with private envelope: %v", err)
	}
}

func TestValidateSpoolEventKeepsRemoteAndPrivateContractsSeparate(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(map[string]any)
		part   string
	}{
		{
			name: "unknown remote property",
			mutate: func(event map[string]any) {
				event[spoolProvenanceKey] = validSpoolEnvelope()
				event["future_remote_property"] = true
			},
			part: "additional properties",
		},
		{
			name: "unknown private property",
			mutate: func(event map[string]any) {
				envelope := validSpoolEnvelope()
				envelope["future_private_property"] = true
				event[spoolProvenanceKey] = envelope
			},
			part: "private provenance",
		},
		{
			name: "malformed private envelope",
			mutate: func(event map[string]any) {
				event[spoolProvenanceKey] = "not-an-object"
			},
			part: "private provenance",
		},
		{
			name: "private provider conflicts with remote event",
			mutate: func(event map[string]any) {
				event[spoolProvenanceKey] = validSpoolEnvelope()
				event["metadata"].(map[string]any)["provider"] = "codex"
			},
			part: "provider does not match",
		},
		{
			name: "invalid remote event",
			mutate: func(event map[string]any) {
				event[spoolProvenanceKey] = validSpoolEnvelope()
				delete(event, "event_type")
			},
			part: "event is not conformant",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			raw := spoolEvent(t, test.mutate)
			err := ValidateSpoolEvent(raw, false)
			if err == nil || !strings.Contains(err.Error(), test.part) {
				t.Fatalf("error = %v, want containing %q", err, test.part)
			}
		})
	}
}

func TestValidateSpoolEventChecksPrivateIdentityWithoutChangingOriginal(t *testing.T) {
	tests := []struct {
		name  string
		field string
		value any
	}{
		{name: "version", field: "version", value: 2},
		{name: "field type", field: "hook_invocation_id", value: 7},
		{name: "session identity", field: "session_id", value: "another-session"},
		{name: "event identity", field: "event_id", value: "another-event"},
		{name: "session ref", field: "session_ref", value: "sref1_private-canary"},
		{name: "provider", field: "provider", value: "unknown-provider"},
		{name: "kind", field: "kind", value: "unknown-kind"},
		{name: "source", field: "source", value: "unknown-source"},
		{name: "tool label", field: "tool", value: "Edit\nprivate-canary"},
		{name: "correlation bound", field: "request_id", value: "request\nprivate-canary"},
		{name: "request identity", field: "request_identity", value: "private-canary"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			raw := spoolEvent(t, func(event map[string]any) {
				envelope := validSpoolEnvelope()
				envelope[test.field] = test.value
				event[spoolProvenanceKey] = envelope
			})
			original := bytes.Clone(raw)
			if err := ValidateSpoolEvent(raw, false); err == nil {
				t.Fatal("invalid private provenance was accepted")
			}
			if !bytes.Equal(raw, original) {
				t.Fatal("validator changed the original spool bytes")
			}
		})
	}
}

func TestDeliveryBindingIsPrivateToSpool(t *testing.T) {
	for _, binding := range []string{strings.Repeat("a", 64), "", strings.Repeat("z", 64)} {
		raw := spoolEvent(t, func(event map[string]any) { event["_openbox_delivery_binding"] = binding })
		valid := binding == strings.Repeat("a", 64)
		if err := ValidateSpoolEvent(raw, false); (err == nil) != valid {
			t.Errorf("binding validity mismatch: %v", err)
		}
		if err := ValidateDevEvent(raw, false); err == nil {
			t.Error("remote schema accepted local delivery binding")
		}
	}
}
