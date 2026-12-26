package conformance

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

const localProvenanceKey = "_openbox_local_provenance"

var provenanceLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

// ValidateSpoolEvent validates the spool's private provenance envelope and the
// unchanged remote event independently. The wire activity alias is checked as
// bounded structural identity here; its event-specific derivation remains the
// responsibility of the producer that creates the envelope.
func ValidateSpoolEvent(raw []byte, contentCaptureEnabled bool) error {
	var event map[string]json.RawMessage
	if err := json.Unmarshal(raw, &event); err != nil || event == nil {
		if err == nil {
			err = fmt.Errorf("expected a JSON object")
		}
		return fmt.Errorf("invalid JSON: %w", err)
	}

	const bindingKey = "_openbox_delivery_binding"
	if _, ok := event[bindingKey]; ok {
		value, ok := provenanceString(event, bindingKey)
		if !ok || len(value) != 64 {
			return fmt.Errorf("invalid private delivery binding")
		}
		if _, err := hex.DecodeString(value); err != nil {
			return fmt.Errorf("invalid private delivery binding")
		}
		delete(event, bindingKey)
	}
	if envelope, ok := event[localProvenanceKey]; ok {
		if err := validateLocalProvenance(envelope, event); err != nil {
			return fmt.Errorf("private provenance is not conformant: %w", err)
		}
		delete(event, localProvenanceKey)
	}

	remote, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("marshal remote event: %w", err)
	}
	return ValidateDevEvent(remote, contentCaptureEnabled)
}

func validateLocalProvenance(raw json.RawMessage, event map[string]json.RawMessage) error {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope == nil {
		if err == nil {
			err = fmt.Errorf("expected a JSON object")
		}
		return err
	}

	allowed := map[string]bool{
		"version": true, "provider": true, "session_id": true, "session_ref": true,
		"hook_invocation_id": true, "event_id": true, "wire_activity_id": true,
		"kind": true, "source": true, "tool": true, "request_id": true,
		"tool_call_id": true, "turn_id": true, "thread_id": true, "parent_id": true,
		"launch_id": true, "request_identity": true,
	}
	for key := range envelope {
		if !allowed[key] {
			return fmt.Errorf("unknown field %q", key)
		}
	}

	var version int
	if value, ok := envelope["version"]; !ok || json.Unmarshal(value, &version) != nil || version != 1 {
		return fmt.Errorf("version must be 1")
	}

	required := []string{"provider", "session_id", "session_ref", "event_id", "kind", "source"}
	values := make(map[string]string, len(envelope))
	for _, field := range required {
		value, ok := provenanceString(envelope, field)
		if !ok || value == "" {
			return fmt.Errorf("%s must be a non-empty string", field)
		}
		values[field] = value
	}
	for _, field := range []string{"hook_invocation_id", "wire_activity_id", "tool", "request_id", "tool_call_id", "turn_id", "thread_id", "parent_id", "launch_id", "request_identity"} {
		value, ok := provenanceOptionalString(envelope, field)
		if !ok {
			return fmt.Errorf("%s must be a string", field)
		}
		values[field] = value
	}

	switch values["provider"] {
	case "claude-code", "codex", "muse":
	default:
		return fmt.Errorf("provider is not recognized")
	}
	if provider := remoteProvider(event); provider != "" && provider != values["provider"] {
		return fmt.Errorf("provider does not match the remote event")
	}
	if remoteString(event, "openbox_session_id") != values["session_id"] {
		return fmt.Errorf("session_id does not match the remote event")
	}
	if remoteString(event, "event_id") != values["event_id"] {
		return fmt.Errorf("event_id does not match the remote event")
	}
	if !validSessionRef(values["session_ref"]) {
		return fmt.Errorf("session_ref is not a structural session reference")
	}
	switch values["kind"] {
	case "prompt", "tool", "model", "lifecycle", "review", "observation", "goal":
	default:
		return fmt.Errorf("kind is not recognized")
	}
	if values["source"] != "hook" && values["source"] != "model" {
		return fmt.Errorf("source is not recognized")
	}
	if tool := values["tool"]; tool != "" && !provenanceLabel.MatchString(tool) {
		return fmt.Errorf("tool is not a structural label")
	}
	if identity := values["request_identity"]; identity != "" && identity != "synthetic_observation" {
		return fmt.Errorf("request_identity is not recognized")
	}
	for _, field := range []string{"session_id", "event_id", "wire_activity_id", "hook_invocation_id", "request_id", "tool_call_id", "turn_id", "thread_id", "parent_id", "launch_id"} {
		if !validCorrelationID(values[field]) {
			return fmt.Errorf("%s is not bounded structural identity", field)
		}
	}
	return nil
}

func provenanceString(object map[string]json.RawMessage, field string) (string, bool) {
	raw, ok := object[field]
	if !ok {
		return "", false
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	text, ok := value.(string)
	return text, ok
}

func provenanceOptionalString(envelope map[string]json.RawMessage, field string) (string, bool) {
	if _, ok := envelope[field]; !ok {
		return "", true
	}
	return provenanceString(envelope, field)
}

func remoteString(event map[string]json.RawMessage, field string) string {
	value, _ := provenanceString(event, field)
	return value
}

func remoteProvider(event map[string]json.RawMessage) string {
	var metadata map[string]json.RawMessage
	if json.Unmarshal(event["metadata"], &metadata) != nil {
		return ""
	}
	return remoteString(metadata, "provider")
}

func validSessionRef(value string) bool {
	if !strings.HasPrefix(value, "sref1_") || len(value) != 70 {
		return false
	}
	_, err := hex.DecodeString(value[6:])
	return err == nil
}

func validCorrelationID(value string) bool {
	return len(value) <= 512 && !strings.ContainsAny(value, "\x00\r\n")
}
