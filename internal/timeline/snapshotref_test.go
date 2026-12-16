package timeline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func snapshotRecord(provider, outcome string, offset int, detail map[string]any) trace.Record {
	return trace.Record{TS: testTime.Add(time.Duration(offset) * time.Second), Provider: provider, SessionRef: testScope,
		SessionID: "native", Stage: trace.StageSnapshot, Outcome: outcome, Detail: detail}
}

func TestTimelineSnapshotFollowsItsToolCall(t *testing.T) {
	ok := func(call string, offset int) trace.Record {
		return snapshotRecord("claude-code", "ok", offset, map[string]any{"id": "3fa9c1d2b4e6", "files": 12, "tool_use_id": call})
	}
	for _, tc := range []struct {
		name    string
		records []trace.Record
		want    *SnapshotRef
		status  string
	}{
		{"none recorded", nil, nil, ""},
		{"saved before the call", []trace.Record{ok("call", 1)}, &SnapshotRef{ID: "3fa9c1d2b4e6", Files: 12}, "snapshotted"},
		{"another call's snapshot", []trace.Record{ok("other", 1)}, nil, ""},
		{"another provider's call", []trace.Record{snapshotRecord("codex", "ok", 1, map[string]any{"id": "3fa9c1d2b4e6", "files": 1, "tool_use_id": "call"})}, nil, ""},
		{"a snapshot that failed", []trace.Record{snapshotRecord("claude-code", "failed", 1, map[string]any{"reason": "too_large", "tool_use_id": "call"})}, nil, ""},
		{"an id that is not a snapshot id", []trace.Record{snapshotRecord("claude-code", "ok", 1, map[string]any{"id": "../../etc/passwd", "files": 1, "tool_use_id": "call"})}, nil, ""},
		{"a control character in the call id", []trace.Record{ok("ca\nll", 1)}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := append([]trace.Record{toolRecord("claude-code", "call", "post", "succeeded")}, tc.records...)
			for _, listOnly := range []bool{false, true} {
				b, err := NewBuilder(testScope, Options{ListOnly: listOnly})
				if err != nil {
					t.Fatal(err)
				}
				for i, r := range records {
					if err := b.Add(string(rune('a'+i)), r); err != nil {
						t.Fatal(err)
					}
				}
				activities, err := b.Build(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				if len(activities) != 1 || activities[0].Item.EvidenceCount != 1 {
					t.Fatalf("got %d activities, want the one call", len(activities))
				}
				got := activities[0].Item.Snapshot
				if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
					t.Fatalf("snapshot %+v, want %+v", got, tc.want)
				}
				if tc.want != nil && activities[0].Item.Status != tc.status {
					t.Fatalf("status %q, want %q", activities[0].Item.Status, tc.status)
				}
			}
		})
	}
}

func TestTimelineSnapshotDoesNotHideABlock(t *testing.T) {
	if snapshotStatus("blocked") != "blocked" || snapshotStatus("failed") != "failed" || snapshotStatus("halted") != "halted" {
		t.Fatal("a snapshot replaced a status that needs a look")
	}
	if snapshotStatus("") != "snapshotted" || snapshotStatus("ok") != "snapshotted" || snapshotStatus(notChecked) != "snapshotted" {
		t.Fatal("a snapshotted call keeps a routine status")
	}
}

func TestTimelineSnapshotMatchesTheContract(t *testing.T) {
	raw, err := os.ReadFile("../../api/timeline.v1.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var contract any
	if err = json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err = compiler.AddResource("timeline.json", contract); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("timeline.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewBuilder(testScope, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range []trace.Record{toolRecord("claude-code", "call", "pre", "succeeded"),
		snapshotRecord("claude-code", "ok", 2, map[string]any{"id": "3fa9c1d2b4e6", "files": 3, "tool_use_id": "call"})} {
		if err = b.Add(fmt.Sprintf("e1_%064x", i+1), r); err != nil {
			t.Fatal(err)
		}
	}
	activities, err := b.Build(context.Background())
	if err != nil || len(activities) != 1 {
		t.Fatalf("activities %d, %v", len(activities), err)
	}
	a := activities[0]
	if a.Item.Snapshot == nil || !strings.Contains(string(mustJSON(t, a.Item)), `"snapshot":{"id":"3fa9c1d2b4e6","files":3}`) {
		t.Fatalf("item %+v", a.Item)
	}
	doc := map[string]any{"schema_version": 1, "projection_version": ProjectionVersion, "session_ref": testScope, "mode": "activity", "snapshot": "snapshot",
		"activity": a.Item, "content": a.Content, "checks": a.Item.Governance, "facts": a.Facts, "usage": a.Usage, "timing": a.Timing, "evidence": a.Evidence}
	var decoded any
	if err = json.Unmarshal(mustJSON(t, doc), &decoded); err != nil {
		t.Fatal(err)
	}
	if err = schema.Validate(decoded); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A call that saved several work trees keeps every snapshot id on the
// timeline, the first as `snapshot` and the rest as `more_snapshots`, and the
// document still matches the published contract. Before, the first record
// read was kept and the others were dropped.
func TestTimelineKeepsEverySnapshotOfACallThatSavedSeveral(t *testing.T) {
	raw, err := os.ReadFile("../../api/timeline.v1.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var contract any
	if err = json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err = compiler.AddResource("timeline.json", contract); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("timeline.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewBuilder(testScope, Options{})
	if err != nil {
		t.Fatal(err)
	}
	records := []trace.Record{toolRecord("claude-code", "call", "pre", "succeeded"),
		snapshotRecord("claude-code", "ok", 2, map[string]any{"id": "111111111111", "files": 3, "tool_use_id": "call"}),
		snapshotRecord("claude-code", "ok", 3, map[string]any{"id": "222222222222", "files": 5, "tool_use_id": "call"}),
		snapshotRecord("claude-code", "ok", 4, map[string]any{"id": "222222222222", "files": 5, "tool_use_id": "call"}), // a repeat of one
		snapshotRecord("claude-code", "ok", 5, map[string]any{"id": "333333333333", "files": 1, "tool_use_id": "call"})}
	for i, r := range records {
		if err = b.Add(fmt.Sprintf("e1_%064x", i+1), r); err != nil {
			t.Fatal(err)
		}
	}
	activities, err := b.Build(context.Background())
	if err != nil || len(activities) != 1 {
		t.Fatalf("activities %d, %v", len(activities), err)
	}
	item := activities[0].Item
	if item.Snapshot == nil || item.Snapshot.ID != "111111111111" || len(item.MoreSnapshots) != 2 ||
		item.MoreSnapshots[0].ID != "222222222222" || item.MoreSnapshots[1].ID != "333333333333" {
		t.Fatalf("snapshot %+v, more %+v", item.Snapshot, item.MoreSnapshots)
	}
	a := activities[0]
	doc := map[string]any{"schema_version": 1, "projection_version": ProjectionVersion, "session_ref": testScope, "mode": "activity", "snapshot": "snapshot",
		"activity": a.Item, "content": a.Content, "checks": a.Item.Governance, "facts": a.Facts, "usage": a.Usage, "timing": a.Timing, "evidence": a.Evidence}
	var decoded any
	if err = json.Unmarshal(mustJSON(t, doc), &decoded); err != nil {
		t.Fatal(err)
	}
	if err = schema.Validate(decoded); err != nil {
		t.Fatal(err)
	}
}

// A call that saved a snapshot while another snapshot of the same call was
// skipped or failed ran with some of its work not saved: it keeps the
// snapshot ids it has, says so with snapshot_partial, and its status does not
// read "snapshotted". A miss that names no call, or another call, changes
// nothing, and the document still matches the published contract.
func TestTimelineAPartiallySnapshottedCallIsNotMarkedSnapshotted(t *testing.T) {
	raw, err := os.ReadFile("../../api/timeline.v1.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var contract any
	if err = json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err = compiler.AddResource("timeline.json", contract); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("timeline.json")
	if err != nil {
		t.Fatal(err)
	}
	saved := snapshotRecord("claude-code", "ok", 2, map[string]any{"id": "111111111111", "files": 3, "tool_use_id": "call"})
	for _, tc := range []struct {
		name    string
		extra   []trace.Record
		partial bool
		status  string
	}{
		{"a second tree failed", []trace.Record{snapshotRecord("claude-code", "failed", 3, map[string]any{"reason": "too_large", "tool_use_id": "call"})}, true, ""},
		{"a second tree was skipped", []trace.Record{snapshotRecord("claude-code", "skipped", 3, map[string]any{"reason": "submodule_recurse", "tool_use_id": "call"})}, true, ""},
		{"the miss came first", []trace.Record{snapshotRecord("claude-code", "failed", 1, map[string]any{"reason": "timeout", "tool_use_id": "call"})}, true, ""},
		{"a miss that names no call", []trace.Record{snapshotRecord("claude-code", "failed", 3, map[string]any{"reason": "too_large"})}, false, "snapshotted"},
		{"another call's miss", []trace.Record{snapshotRecord("claude-code", "failed", 3, map[string]any{"reason": "too_large", "tool_use_id": "other"})}, false, "snapshotted"},
		{"another provider's miss", []trace.Record{snapshotRecord("codex", "failed", 3, map[string]any{"reason": "too_large", "tool_use_id": "call"})}, false, "snapshotted"},
		{"a miss with a control character in the call id", []trace.Record{snapshotRecord("claude-code", "failed", 3, map[string]any{"reason": "x", "tool_use_id": "ca\nll"})}, false, "snapshotted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, listOnly := range []bool{false, true} {
				b, err := NewBuilder(testScope, Options{ListOnly: listOnly})
				if err != nil {
					t.Fatal(err)
				}
				records := append([]trace.Record{toolRecord("claude-code", "call", "post", "succeeded"), saved}, tc.extra...)
				for i, r := range records {
					if err = b.Add(fmt.Sprintf("e1_%064x", i+1), r); err != nil {
						t.Fatal(err)
					}
				}
				activities, err := b.Build(context.Background())
				if err != nil || len(activities) != 1 {
					t.Fatalf("activities %d, %v", len(activities), err)
				}
				a := activities[0]
				if a.Item.Snapshot == nil || a.Item.Snapshot.ID != "111111111111" {
					t.Fatalf("the snapshot it has was dropped: %+v", a.Item.Snapshot)
				}
				if a.Item.SnapshotPartial != tc.partial {
					t.Fatalf("snapshot_partial = %v, want %v", a.Item.SnapshotPartial, tc.partial)
				}
				if tc.partial && a.Item.Status == "snapshotted" {
					t.Fatal("a call with work not saved reads as snapshotted")
				}
				if !tc.partial && a.Item.Status != tc.status {
					t.Fatalf("status %q, want %q", a.Item.Status, tc.status)
				}
				if tc.partial && !strings.Contains(string(mustJSON(t, a.Item)), `"snapshot_partial":true`) {
					t.Fatalf("item %s", mustJSON(t, a.Item))
				}
				if !listOnly {
					doc := map[string]any{"schema_version": 1, "projection_version": ProjectionVersion, "session_ref": testScope, "mode": "activity", "snapshot": "snapshot",
						"activity": a.Item, "content": a.Content, "checks": a.Item.Governance, "facts": a.Facts, "usage": a.Usage, "timing": a.Timing, "evidence": a.Evidence}
					var decoded any
					if err = json.Unmarshal(mustJSON(t, doc), &decoded); err != nil {
						t.Fatal(err)
					}
					if err = schema.Validate(decoded); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

// A skipped or failed snapshot alone is no snapshot: the call is not marked
// and not partial.
func TestTimelineAMissWithoutASnapshotMarksNothing(t *testing.T) {
	b, err := NewBuilder(testScope, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range []trace.Record{toolRecord("claude-code", "call", "post", "succeeded"),
		snapshotRecord("claude-code", "failed", 2, map[string]any{"reason": "too_large", "tool_use_id": "call"})} {
		if err = b.Add(fmt.Sprintf("e1_%064x", i+1), r); err != nil {
			t.Fatal(err)
		}
	}
	activities, err := b.Build(context.Background())
	if err != nil || len(activities) != 1 {
		t.Fatalf("activities %d, %v", len(activities), err)
	}
	if it := activities[0].Item; it.Snapshot != nil || it.SnapshotPartial || it.Status == "snapshotted" {
		t.Fatalf("item %+v", it)
	}
}
