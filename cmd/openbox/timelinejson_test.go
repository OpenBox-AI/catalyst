package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func timelineSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(todayTestdata, "../../../api/timeline.v1.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err = c.AddResource("timeline.json", doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("timeline.json")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func normalizeTimelineGolden(doc map[string]any) {
	if encoded, ok := doc["snapshot"].(string); ok {
		raw, _ := base64.RawURLEncoding.DecodeString(encoded)
		var fields readindex.SnapshotToken
		if json.Unmarshal(raw, &fields) == nil {
			fields.CacheID = "11111111-1111-4111-8111-111111111111"
			raw, _ = json.Marshal(fields)
			doc["snapshot"] = base64.RawURLEncoding.EncodeToString(raw)
		}
	}
	if _, ok := doc["read_at"]; ok {
		doc["read_at"] = "2026-11-14T00:00:00Z"
	}
}

func timelineGolden(t *testing.T, name string, doc map[string]any) {
	t.Helper()
	normalizeTimelineGolden(doc)
	payload := make(map[string]any, len(doc))
	for k, v := range doc {
		if k != "schema_version" {
			payload[k] = v
		}
	}
	raw, err := machine.DocumentLine(payload)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(todayTestdata, "timeline", name+".json.golden")
	if os.Getenv("OPENBOX_UPDATE_GOLDENS") == "1" {
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != string(want) {
		t.Fatalf("golden differs: %s", path)
	}
}

func TestTimelineJSONModesAndSchema(t *testing.T) {
	seedTimelineCLI(t)
	schema := timelineSchema(t)
	_, list, _ := timelineCLI(t, "")
	snapshot := list["snapshot"].(string)
	id := list["items"].([]any)[0].(map[string]any)["activity_id"].(string)
	_, detail, _ := timelineCLI(t, "", "--snapshot", snapshot, "--activity-id", id)
	eid := detail["evidence"].([]any)[0].(string)
	cases := map[string]map[string]any{"list": list, "activity": detail}
	for name, args := range map[string][]string{
		"evidence": {"--snapshot", snapshot, "--evidence-id", eid},
		"raw":      {"--snapshot", snapshot, "--raw"}, "raw-fresh": {"--raw-fresh", "--bodies"},
		"snapshot": {"--check-snapshot", snapshot}, "empty": {"--kind", "model"},
	} {
		code, doc, _ := timelineCLI(t, "", args...)
		if code != exitOK {
			t.Fatalf("%s: %v", name, doc)
		}
		cases[name] = doc
	}
	code, turns, _ := timelineCLI(t, `{"turn_ids":["turn","no-longer-kept"]}`, "--turns-stdin")
	if code != exitOK {
		t.Fatalf("turns: %v", turns)
	}
	cases["turns"] = turns
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := schema.Validate(doc); err != nil {
				t.Fatal(err)
			}
			timelineGolden(t, name, doc)
		})
	}
}

func TestTimelineJSONProviderAndAbsenceExamples(t *testing.T) {
	for _, name := range []string{"claude-failed", "codex-unreported", "codex-output-finding", "muse-model", "capture-disabled", "safety-blocked", "conflicted", "unknown-stage"} {
		t.Run(name, func(t *testing.T) {
			dir := seedTimelineCLI(t)
			at := time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)
			r := trace.ActivityRecord("tool", "hook", at)
			r.TS = at
			r.SessionRef = timelineTestRef
			r.Provider = "codex"
			r.SessionID = "shared-native"
			r.Stage = "hook.mapped"
			r.HookInvocationID = "invocation"
			r.Correlation = &trace.Correlation{ToolCallID: "same-native", ThreadID: "thread", TurnID: "turn"}
			r.Activity.Tool = "Bash"
			r.Activity.Execution = "result_received"
			r.Activity.Delivery = "recorded_local"
			r.Activity.Governance = &trace.GovernanceEvidence{Verdict: "ALLOW", Source: "local", Applied: "allow", WriteState: "empty"}
			field := trace.CaptureField("printf hello", true, name != "capture-disabled")
			r.Activity.Content = map[string]trace.ContentAvailability{"input": field.Availability()}
			r.Detail = map[string]any{"content": map[string]trace.ContentField{"input": field}}
			switch name {
			case "claude-failed":
				r.Provider = "claude-code"
				r.Activity.Execution = "failed"
				r.Activity.Delivery = "accepted"
			case "safety-blocked":
				r.Stage = "activity.governance"
				r.Activity.Execution = "prevented"
				r.Activity.Governance = &trace.GovernanceEvidence{Verdict: "deny", Source: "safety", Applied: "deny", Refused: true, Emitted: true, WriteState: "complete"}
				withheld := trace.ContentField{State: "not_recorded"}
				reason := trace.CaptureField("secret_in_tool_call/unscanned: Input too large to scan for secrets — could not be checked (command over 8 KiB)", true, true)
				r.Activity.Content = map[string]trace.ContentAvailability{"input": withheld.Availability(), "output": withheld.Availability(), "reason": reason.Availability()}
				// Withheld input must stay out of both projections even if the trace
				// detail carries text. The recorded reason can still be displayed.
				r.Detail = map[string]any{"content": map[string]trace.ContentField{"input": field, "output": withheld, "reason": reason}}
			case "muse-model":
				r.Provider = "muse"
				r.Activity.Kind = "model"
				r.Activity.Source = "model"
				r.Activity.Tool = ""
				r.Activity.Model = "muse-model"
				r.RequestID = "native-request"
				n := 42
				r.Activity.Usage = &trace.UsageEvidence{Scope: "call", Total: &n}
			case "unknown-stage":
				r.Stage = "future.stage"
				r.Activity.Kind = "observation"
				r.Activity.Source = "openbox"
				r.Activity.Execution = "unreported"
			}
			writeTimelineCLI(t, dir, r, false)
			if name == "codex-output-finding" {
				r.Stage, r.Outcome, r.EventType = trace.StageDecisionFinding, "warn", "PostToolUse"
				r.Activity = &trace.ActivityEvidence{Version: 1, Kind: "tool", Source: "hook", Tool: "Bash",
					Labels: map[string]string{trace.LabelHook: "PostToolUse"}}
				r.Detail = map[string]any{"finding_ref": "F-000000000000000000000001", "category": "security", "rule_id": "example-output-rule", "mode": "warn"}
				writeTimelineCLI(t, dir, r, true)
			}
			if name == "conflicted" {
				r.Activity.Execution = "succeeded"
				writeTimelineCLI(t, dir, r, true)
				r.Activity.Execution = "failed"
				writeTimelineCLI(t, dir, r, true)
			}
			_, list, listOutput := timelineCLI(t, "")
			item := list["items"].([]any)[0].(map[string]any)
			id := item["activity_id"].(string)
			_, doc, output := timelineCLI(t, "", "--snapshot", list["snapshot"].(string), "--activity-id", id)
			if name == "capture-disabled" && strings.Contains(output, "printf hello") {
				t.Fatal("disabled content escaped")
			}
			if name == "safety-blocked" {
				if item["status"] != "blocked" || item["execution"] != "prevented" || !strings.Contains(output, "Input too large to scan") {
					t.Fatal("the timeline lost the safety denial or its reason")
				}
				if strings.Contains(listOutput, "printf hello") || strings.Contains(output, "printf hello") {
					t.Fatal("the timeline exposed withheld tool input")
				}
			}
			// Evidence that disagrees on whether the action ran needs attention in the list and the detail.
			if name == "conflicted" && (item["status"] != "conflicting" || doc["activity"].(map[string]any)["status"] != "conflicting") {
				t.Fatalf("conflicted outcomes: list %v, detail %v", item["status"], doc["activity"].(map[string]any)["status"])
			}
			schema := timelineSchema(t)
			if err := schema.Validate(doc); err != nil {
				t.Fatal(err)
			}
			if name == "codex-output-finding" {
				if err := schema.Validate(list); err != nil {
					t.Fatal(err)
				}
				for _, activity := range []map[string]any{item, doc["activity"].(map[string]any)} {
					findings, _ := activity["findings"].([]any)
					if len(findings) != 1 || activity["execution"] != "result_received" || activity["status"] != "warning" {
						t.Fatalf("tool output finding = %v", activity)
					}
					finding := findings[0].(map[string]any)
					if finding["tool_output"] != true || finding["rule_id"] != "example-output-rule" {
						t.Fatalf("tool output timing or rule missing: %v", finding)
					}
				}
			}
			timelineGolden(t, name, doc)
		})
	}
}

func TestTimelineJSONErrorsAndTruncation(t *testing.T) {
	dir := seedTimelineCLI(t)
	_, list, _ := timelineCLI(t, "")
	snapshot := list["snapshot"].(string)
	id := list["items"].([]any)[0].(map[string]any)["activity_id"].(string)
	_, bounded, _ := timelineCLI(t, "", "--snapshot", snapshot, "--activity-id", id)
	if bounded["representation_truncated"].(map[string]any)["input"] != true {
		t.Fatal("detail preview did not declare representation clipping")
	}
	timelineGolden(t, "bounded-truncated", bounded)
	r := trace.ActivityRecord("prompt", "hook", time.Date(2026, 11, 14, 1, 0, 0, 0, time.UTC))
	r.TS, r.Provider, r.SessionRef = r.OccurredAt, "codex", timelineTestRef
	writeTimelineCLI(t, dir, r, false)
	_, expired, _ := timelineCLI(t, "", "--check-snapshot", snapshot)
	if expired["expired"] != true {
		t.Fatal("snapshot not expired")
	}
	if err := timelineSchema(t).Validate(expired); err != nil {
		t.Fatal(err)
	}
	timelineGolden(t, "expired", expired)
	for name, args := range map[string][]string{
		"error-snapshot-expired": {"--snapshot", snapshot},
		"error-invalid-query":    {"--kind", "invalid"},
	} {
		code, doc, _ := timelineCLI(t, "", args...)
		if code == exitOK || doc["event"] != "error" {
			t.Fatalf("%s: %v", name, doc)
		}
		timelineGolden(t, name, doc)
	}
	breakStore(t)
	code, doc, _ := timelineCLI(t, "")
	if code != exitError || doc["code"] != "index_unavailable" {
		t.Fatalf("unavailable: %v", doc)
	}
	timelineGolden(t, "error-index-unavailable", doc)
}
