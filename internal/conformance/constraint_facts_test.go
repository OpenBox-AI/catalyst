package conformance

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// An org-mode event carries its constraint facts under schema 1.13, and
// only then: a 1.12 event with facts, a 1.13 event without them, an unknown
// fact field (a goal text, a matched value) and a malformed fingerprint are
// each rejected. Local-mode events keep 1.12 byte-for-byte.
func TestConstraintFactsVersionRule(t *testing.T) {
	ok := read(t, filepath.Join("testdata", "valid", "tool_call_constraint_facts.json"))
	if err := ValidateDevEvent(ok, false); err != nil {
		t.Fatalf("1.13 event with facts: %v", err)
	}
	for _, name := range []string{
		"constraint_facts_on_1_12",
		"constraint_facts_missing_on_1_13",
		"constraint_facts_unknown_field",
		"constraint_facts_bad_fingerprint",
		"constraint_facts_matched_value",
	} {
		t.Run(name, func(t *testing.T) {
			raw := read(t, filepath.Join("testdata", "invalid", name+".json"))
			if err := ValidateDevEvent(raw, false); err == nil {
				t.Fatalf("%s validated", name)
			}
		})
	}
	// Every pre-existing valid sample is still a 1.12 event.
	for _, name := range []string{"tool_call.json", "prompt_submitted.json", "session_started.json"} {
		var e map[string]any
		if err := json.Unmarshal(read(t, filepath.Join("testdata", "valid", name)), &e); err != nil {
			t.Fatal(err)
		}
		if e["schema_version"] != "1.12" {
			t.Errorf("%s carries schema_version %v; local-mode events stay 1.12", name, e["schema_version"])
		}
		if md, _ := e["metadata"].(map[string]any); md != nil && md["openbox_constraints"] != nil {
			t.Errorf("%s carries constraint facts", name)
		}
	}
	if !strings.Contains(string(ok), `"schema_version": "1.13"`) {
		t.Fatal("the org-mode sample is not a 1.13 event")
	}
}
