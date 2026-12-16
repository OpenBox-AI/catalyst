package trace_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestTimelineEvidenceSchema(t *testing.T) {
	raw, err := os.ReadFile("../../api/timeline.v1.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err = compiler.AddResource("timeline.json", doc); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("timeline.json#/$defs/activity_evidence")
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"hook", "model", "inference", "openbox"} {
		for _, kind := range []string{"prompt", "tool", "model", "goal", "review", "lifecycle", "observation"} {
			r := trace.ActivityRecord(kind, source, time.Time{})
			r.Activity.Content = map[string]trace.ContentAvailability{"input": trace.CaptureField("", true, true).Availability()}
			b, err := json.Marshal(r.Activity)
			if err != nil {
				t.Fatal(err)
			}
			var value any
			if err = json.Unmarshal(b, &value); err != nil {
				t.Fatal(err)
			}
			if err = schema.Validate(value); err != nil {
				t.Fatalf("%s/%s: %v", source, kind, err)
			}
		}
	}
	if err := schema.Validate(map[string]any{"version": float64(1), "kind": "tool", "source": "hook", "execution": "accepted"}); err == nil {
		t.Fatal("delivery must not be an execution outcome")
	}
	for _, scope := range []string{"call", "turn", "session", "observation"} {
		n := 2
		r := trace.ActivityRecord("model", "model", time.Time{})
		r.Activity.Usage = &trace.UsageEvidence{Scope: scope, Output: &n}
		r.Activity.Timing = &trace.TimingEvidence{Scope: scope, Unit: "ms", Value: 12}
		b, _ := json.Marshal(r.Activity)
		var value any
		json.Unmarshal(b, &value)
		if err := schema.Validate(value); err != nil {
			t.Fatalf("%s usage/timing: %v", scope, err)
		}
	}
}

func TestTimelineRecordedAndOccurredTimeRemainSeparate(t *testing.T) {
	occurred := time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC)
	recorded := occurred.Add(time.Minute)
	w := trace.Writer{Dir: t.TempDir(), Now: func() time.Time { return recorded }}
	w.Emit(trace.ActivityRecord("tool", "hook", occurred))
	rows, _, err := trace.Read(w.Dir, nil)
	if err != nil || len(rows) != 1 {
		t.Fatalf("read: %v", err)
	}
	if !rows[0].TS.Equal(recorded) || !rows[0].OccurredAt.Equal(occurred) {
		t.Fatal("native and writer time were conflated")
	}
}

func TestTimelineDocumentItemsAreNotRecursiveDocuments(t *testing.T) {
	raw, err := os.ReadFile("../../api/timeline.v1.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err = compiler.AddResource("timeline.json", doc); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("timeline.json")
	if err != nil {
		t.Fatal(err)
	}
	value := map[string]any{"schema_version": 1, "projection_version": 2, "session_ref": "sref1_" + strings.Repeat("a", 64), "mode": "activity", "snapshot": "snapshot", "activity": map[string]any{
		"activity_id": "activity-1", "kind": "tool", "source": "hook", "title": "Tool call received", "recorded_at": "2026-11-13T10:00:00Z", "execution": "unreported", "governance": []any{}, "delivery": []any{}, "evidence_count": 1, "content_availability": map[string]any{}, "provenance": map[string]any{"kind": []any{"evidence-1"}},
	}, "content": map[string]any{}, "checks": []any{}, "facts": []any{}, "usage": []any{}, "timing": []any{}, "evidence": []any{"evidence-1"}}
	b, _ := json.Marshal(value)
	var decoded any
	json.Unmarshal(b, &decoded)
	if err = schema.Validate(decoded); err != nil {
		t.Fatal(err)
	}
	// An activity item cannot contain another complete timeline document.
	value["activity"] = decoded
	b, _ = json.Marshal(value)
	json.Unmarshal(b, &decoded)
	if err = schema.Validate(decoded); err == nil {
		t.Fatal("nested timeline document was accepted as an activity item")
	}
}
