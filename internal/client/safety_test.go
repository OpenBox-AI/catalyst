package client

import (
	"encoding/json"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
)

// safetyObjectKeys are the three structural metadata objects the safety
// check pillar carries: a finding on SafetyFinding, an outcome on a gated
// event, and the safety posture on SessionStarted.
var safetyObjectKeys = []string{"openbox_safety", "openbox_safety_outcome", "openbox_safety_posture"}

// safetyFindingJSON is a full 14-key finding as an adapter would write it.
const safetyFindingJSON = `{
	"finding_id": "3f9a1c2b4d5e6f70",
	"rule_id": "ATR-2026-00121",
	"corpus_version": "v4.2.4",
	"category": "context-exfiltration",
	"severity": "high",
	"checkpoint": "tool_call",
	"mode": "enforce",
	"outcome": "blocked",
	"fingerprint": "9b7c3e1f2a4d6b8c0e1f3a5b7c9d2e4f6a8b0c1d3e5f7a9b2c4d6e8f0a1b3c5d",
	"key_id": "a1b2c3d4e5f60718",
	"tool": "Bash",
	"path": "~/.aws/credentials",
	"truncated": false,
	"source": "hook"
}`

const safetyOutcomeJSON = `{"finding_id": "3f9a1c2b4d5e6f70", "rule_id": "sensitive_files", "outcome": "allowed_once"}`

const safetyPostureJSON = `{
	"preset": "recommended",
	"checks": {"dangerous_commands": "enforce", "secret_in_prompt": "enforce"},
	"atr_modes": {"prompt-injection": "monitor"},
	"corpus_version": "v4.2.4",
	"block_list_version": "bl-0",
	"scanner_corpus_version": "v4.2.4",
	"inventory": {"servers": 2, "tools": 14, "skills": 3},
	"scanner": "reachable",
	"transport": "present",
	"coverage": {"drift": "covered", "ai_requests": "partial"},
	"enabled_source": "file",
	"settings": "present",
	"scanner_dropped_total": 0,
	"local_counts": {"hookless": 0, "scan": 1}
}`

func jsonObject(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	return m
}

func safetyEvent(t *testing.T, et EventType, key, obj string) DevEvent {
	t.Helper()
	ev := DevEvent{
		SchemaVersion: SchemaVersion, EventID: "ev-safety-1", EventType: et, SessionID: "sess-1",
		DeveloperDID: "did:aip:7f3c9b2e-0000-5000-a000-000000000001",
		Timestamp:    "2026-11-04T10:00:00Z", Tool: Tool{Name: "Bash", Kind: ToolShell},
		Metadata: map[string]any{},
	}
	if et == EventToolCall {
		ev.Span = &Span{SemanticType: "internal", Stage: "started"}
	}
	if key != "" {
		ev.Metadata[key] = jsonObject(t, obj)
	}
	return ev
}

// TestSafetyFindingRidesSignalReceived: the new class is a stock signal, so a
// stock core admits it, and it never carries a signal_detail.
func TestSafetyFindingRidesSignalReceived(t *testing.T) {
	if EventSafetyFinding != "SafetyFinding" {
		t.Fatalf("EventSafetyFinding = %q", EventSafetyFinding)
	}
	if !slices.Contains(AllEventTypes, EventSafetyFinding) {
		t.Fatal("EventSafetyFinding is not in AllEventTypes")
	}
	wire, name, err := wireTypeFor(EventSafetyFinding)
	if err != nil || wire != wireSignalReceived || name != "safety_finding" {
		t.Fatalf("wireTypeFor(SafetyFinding) = %q, %q, %v; want SignalReceived, safety_finding", wire, name, err)
	}
	if k := signalDetailKeyFor(EventSafetyFinding); k != "" {
		t.Errorf("signalDetailKeyFor(SafetyFinding) = %q; a finding never carries free text", k)
	}

	ev := safetyEvent(t, EventSafetyFinding, "openbox_safety", safetyFindingJSON)
	ev.Content = &Content{SignalDetail: "matched text that must never egress"}
	raw := decodeRaw(t, ev)
	if raw["event_type"] != string(wireSignalReceived) || raw["signal_name"] != "safety_finding" {
		t.Errorf("wire event_type/signal_name = %v/%v", raw["event_type"], raw["signal_name"])
	}
	if b, _ := json.Marshal(raw); strings.Contains(string(b), "matched text that must never egress") {
		t.Error("a SafetyFinding carried Content.SignalDetail onto the wire")
	}

	if err := conformance.ValidateDevEvent(devEventJSON(t, safetyEvent(t, EventSafetyFinding, "openbox_safety", safetyFindingJSON)), false); err != nil {
		t.Errorf("a SafetyFinding with a full openbox_safety object is not conformant with capture off: %v", err)
	}
}

// TestSafetyMetadataIsStructural: the three objects and every key inside them
// are structural, so capture off leaves them whole in metadata and, on a
// signal, in signal_args. No key of the three is named in the content gate.
func TestSafetyMetadataIsStructural(t *testing.T) {
	schema, err := conformance.LoadSchema()
	if err != nil {
		t.Fatalf("load schema: %v", err)
	}
	props, _ := schema["properties"].(map[string]any)
	meta, _ := props["metadata"].(map[string]any)
	mprops, _ := meta["properties"].(map[string]any)
	for _, k := range safetyObjectKeys {
		if contentMetadataKeys[k] {
			t.Errorf("%q is in contentMetadataKeys; it is structural and must flow with capture off", k)
		}
		obj, ok := mprops[k].(map[string]any)
		if !ok {
			t.Errorf("metadata.%s is not declared in the schema", k)
			continue
		}
		var walk func(map[string]any, string)
		walk = func(node map[string]any, path string) {
			if node["x-content-gated"] == true {
				t.Errorf("%s is content-gated; the safety objects carry no content", path)
			}
			inner, _ := node["properties"].(map[string]any)
			for name, sub := range inner {
				if contentMetadataKeys[name] {
					t.Errorf("%s.%s is named in contentMetadataKeys", path, name)
				}
				if s, ok := sub.(map[string]any); ok {
					walk(s, path+"."+name)
				}
			}
		}
		walk(obj, "metadata."+k)
	}

	cases := []struct {
		et   EventType
		key  string
		obj  string
		args bool
	}{
		{EventSafetyFinding, "openbox_safety", safetyFindingJSON, true},
		{EventToolCall, "openbox_safety_outcome", safetyOutcomeJSON, false},
		{EventSessionStarted, "openbox_safety_posture", safetyPostureJSON, false},
	}
	for _, tc := range cases {
		ev := safetyEvent(t, tc.et, tc.key, tc.obj)
		ev.Content = &Content{SignalDetail: "free text"}
		want := jsonObject(t, tc.obj)
		off := decodeRaw(t, stripContent(ev))
		offMeta, _ := off["metadata"].(map[string]any)
		if !reflect.DeepEqual(offMeta[tc.key], want) {
			t.Errorf("%s: capture off, metadata.%s = %v, want %v", tc.et, tc.key, offMeta[tc.key], want)
		}
		if tc.args {
			args, _ := off["signal_args"].(map[string]any)
			if !reflect.DeepEqual(args[tc.key], want) {
				t.Errorf("%s: capture off, signal_args.%s = %v, want %v", tc.et, tc.key, args[tc.key], want)
			}
		}
		if err := conformance.ValidateDevEvent(devEventJSON(t, safetyEvent(t, tc.et, tc.key, tc.obj)), false); err != nil {
			t.Errorf("%s carrying %s is not conformant with capture off: %v", tc.et, tc.key, err)
		}
	}
}

// TestSafetyFindingEgressGolden: the wire metadata of a SafetyFinding is the
// key set every signal already carries plus `openbox_safety`, nothing else, and
// its signal_args is that one object.
func TestSafetyFindingEgressGolden(t *testing.T) {
	baseline := sortedKeys(rawMeta(t, decodePayload(t, safetyEvent(t, EventPermissionDenied, "", ""))))
	got := sortedKeys(rawMeta(t, decodePayload(t, stripContent(safetyEvent(t, EventSafetyFinding, "openbox_safety", safetyFindingJSON)))))
	want := append(slices.Clone(baseline), "openbox_safety")
	sort.Strings(want)
	if !slices.Equal(got, want) {
		t.Errorf("SafetyFinding wire metadata keys = %v, want baseline %v plus openbox_safety", got, baseline)
	}

	off := decodeRaw(t, stripContent(safetyEvent(t, EventSafetyFinding, "openbox_safety", safetyFindingJSON)))
	args, _ := off["signal_args"].(map[string]any)
	if keys := sortedKeys(args); !slices.Equal(keys, []string{"openbox_safety"}) {
		t.Errorf("SafetyFinding signal_args keys = %v, want [openbox_safety]", keys)
	}
	inner, _ := args["openbox_safety"].(map[string]any)
	if len(inner) != 14 {
		t.Errorf("signal_args.openbox_safety has %d keys, want 14", len(inner))
	}
}
