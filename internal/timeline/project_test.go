package timeline

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const testScope = "sref1_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

var testTime = time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)

func TestTimelineConflictsIndependentOfPreviewAndMapOrder(t *testing.T) {
	a := toolRecord("codex", "call", "first", "succeeded")
	b := toolRecord("codex", "call", "second", "succeeded")
	a.Activity.Model, b.Activity.Model = "model-a", "model-b"
	b.Activity.Tool = "Read"
	for i, r := range []*trace.Record{&a, &b} {
		fields := map[string]trace.ContentField{}
		r.Activity.Content = map[string]trace.ContentAvailability{}
		for _, name := range []string{"input", "output"} {
			field := trace.CaptureField(strings.Repeat("x", 600)+string(rune('a'+i)), true, true)
			fields[name] = field
			r.Activity.Content[name] = field.Availability()
		}
		r.Detail = map[string]any{"content": fields}
	}
	want := []string{"content:input", "content:output", "model labels", "tool labels"}
	for _, limit := range []int{512, 8192} {
		var first []byte
		for iteration := range 30 {
			builder, _ := NewBuilder(testScope, Options{BodyLimit: limit})
			order := []int{0, 1}
			if iteration%2 == 1 {
				slices.Reverse(order)
			}
			for _, i := range order {
				r := []trace.Record{a, b}[i]
				if err := builder.Add(string(rune('a'+i)), r); err != nil {
					t.Fatal(err)
				}
			}
			items, err := builder.Build(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 1 || !reflect.DeepEqual(items[0].Item.Conflicts, want) || items[0].Completeness != "partial" {
				t.Fatalf("limit %d changed semantic conflicts: %+v", limit, items)
			}
			raw, _ := json.Marshal(items)
			if first != nil && !slices.Equal(raw, first) {
				t.Fatal("same evidence produced different JSON")
			}
			first = raw
		}
	}
	a.Activity.Model, b.Activity.Model = "", ""
	b.Activity.Tool = a.Activity.Tool
	for _, limit := range []int{512, 8192} {
		builder, _ := NewBuilder(testScope, Options{BodyLimit: limit})
		for i, r := range []trace.Record{a, b} {
			if err := builder.Add(string(rune('a'+i)), r); err != nil {
				t.Fatal(err)
			}
		}
		items, err := builder.Build(context.Background())
		if err != nil || len(items) != 1 || items[0].Completeness != "partial" {
			t.Fatalf("content conflict alone must remain partial at %d: %v", limit, err)
		}
	}
}

func toolRecord(provider, call, invocation, execution string) trace.Record {
	r := trace.ActivityRecord("tool", "hook", testTime)
	r.TS = testTime
	r.SessionRef = testScope
	r.Provider = provider
	r.HookInvocationID = invocation
	r.Correlation = &trace.Correlation{ToolCallID: call, ThreadID: "thread"}
	r.Activity.Tool = "Bash"
	r.Activity.Execution = execution
	return r
}
func projectForTest(t *testing.T, records ...trace.Record) []Activity {
	t.Helper()
	b, err := NewBuilder(testScope, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range records {
		if err = b.Add(string(rune('a'+i)), r); err != nil {
			t.Fatal(err)
		}
	}
	items, err := b.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func TestTimelineNativeActionsAndIndependentFacts(t *testing.T) {
	for _, provider := range []string{"claude-code", "codex", "muse"} {
		t.Run(provider, func(t *testing.T) {
			result := toolRecord(provider, "call", "result", "result_received")
			if provider == "claude-code" {
				result.Activity.Execution = "failed"
			}
			before := projectForTest(t, result)
			start := toolRecord(provider, "call", "start", "not_observed")
			start.Activity.Governance = &trace.GovernanceEvidence{Verdict: "ALLOW", Source: "local", Applied: "allow"}
			delivery := result
			delivery.Activity = &trace.ActivityEvidence{Version: 1, Kind: "tool", Source: "hook", Delivery: "recorded_local"}
			items := projectForTest(t, result, start, delivery)
			if len(items) != 1 || items[0].Item.ID != before[0].Item.ID {
				t.Fatalf("unstable native action: %+v", items)
			}
			if items[0].Item.Execution != result.Activity.Execution || len(items[0].Item.Governance) != 1 || len(items[0].Item.Delivery) != 1 {
				t.Fatalf("independent facts: %+v", items[0])
			}
			other := toolRecord(provider, "different", "start", "not_observed")
			if got := projectForTest(t, start, other); len(got) != 2 {
				t.Fatalf("different native calls merged: %d", len(got))
			}
		})
	}
}

func TestTimelineSemanticKindsAndThreadsStaySeparate(t *testing.T) {
	a := toolRecord("muse", "call", "same-invocation", "not_observed")
	b := a
	b.Activity = &trace.ActivityEvidence{Version: 1, Kind: "lifecycle", Source: "hook"}
	c := a
	c.Correlation = &trace.Correlation{ToolCallID: "call", ThreadID: "other"}
	if items := projectForTest(t, a, b, c); len(items) != 3 {
		t.Fatalf("semantic/thread merge: %d", len(items))
	}
}

func TestTimelineSyntheticObservationsAreNotCalls(t *testing.T) {
	a := trace.ActivityRecord("model", "model", testTime)
	a.TS = testTime
	a.Provider = "codex"
	a.SessionRef = testScope
	a.Lane = "otel"
	a.RequestID = "observation1"
	a.Correlation = &trace.Correlation{RequestIdentity: "synthetic_observation", ThreadID: "thread"}
	n := 42
	a.Activity.Usage = &trace.UsageEvidence{Scope: "observation", Total: &n}
	b := a
	b.RequestID = "observation2"
	b.Activity = &trace.ActivityEvidence{Version: 1, Kind: "model", Source: "model", Timing: &trace.TimingEvidence{Scope: "observation", Unit: "ms", Value: 10}}
	items := projectForTest(t, a, a, b)
	if len(items) != 2 {
		t.Fatalf("synthetic observations merged: %d", len(items))
	}
	for _, item := range items {
		if item.Item.Execution != "unreported" {
			t.Fatal("fabricated call result")
		}
	}
	// Ungoverned telemetry is never a list line; its usage is FinOps data.
	list, err := Query(context.Background(), testScope, "snapshot", items, Filters{}, "", false)
	if err != nil || list.Page.Total != 0 || len(list.Items) != 0 {
		t.Fatalf("telemetry observations listed: %+v %v", list, err)
	}
}

func TestTimelineConflictsAndHistoricalEligibility(t *testing.T) {
	a := toolRecord("claude-code", "call", "a", "failed")
	b := toolRecord("claude-code", "call", "b", "succeeded")
	old := a
	old.Activity = nil
	old.HookInvocationID = ""
	old.Summary = "historical private text"
	items := projectForTest(t, a, b, old)
	if len(items) != 1 || len(items[0].Item.Conflicts) == 0 || items[0].Item.Execution != "unreported" {
		t.Fatalf("conflict suppressed: %+v", items)
	}
	if items[0].Item.EvidenceCount != 2 {
		t.Fatal("historical record became activity")
	}
}

func TestTimelineSupportingEvidenceNeedsUniqueInvocation(t *testing.T) {
	a := toolRecord("codex", "call", "inv", "failed")
	support := trace.Record{SessionRef: testScope, Provider: "codex", HookInvocationID: "inv", Stage: "hook.out", Summary: "private-support-content", Detail: map[string]any{"stdout": "private-support-content"}}
	items := projectForTest(t, a, support)
	if len(items) != 1 || items[0].Item.EvidenceCount != 2 || items[0].Item.Execution != "failed" || len(items[0].Facts) != 1 {
		t.Fatalf("unique support lost or promoted: %+v", items)
	}
	raw, _ := json.Marshal(items)
	if strings.Contains(string(raw), "private-support-content") {
		t.Fatal("support content became projected fact")
	}
	lifecycle := a
	lifecycle.Activity = &trace.ActivityEvidence{Version: 1, Kind: "lifecycle", Source: "hook"}
	items = projectForTest(t, a, lifecycle, support)
	if len(items) != 2 {
		t.Fatal("support created activity")
	}
	for _, item := range items {
		if item.Item.EvidenceCount != 1 {
			t.Fatal("ambiguous invocation support attached")
		}
	}
}

func TestTimelinePrivacyAvailabilityAndSearch(t *testing.T) {
	for _, state := range []string{"capture_disabled", "provider_unreported", "not_recorded", "unreadable"} {
		t.Run(state, func(t *testing.T) {
			r := toolRecord("codex", "call", "inv", "not_observed")
			secret := "unique-private-canary"
			r.Summary = secret
			r.Err = secret
			r.Detail = map[string]any{"content": map[string]trace.ContentField{"input": {State: state, Value: &secret}}, "headers": secret}
			r.Activity.Content = map[string]trace.ContentAvailability{"input": {State: state}}
			b, _ := NewBuilder(testScope, Options{Query: secret})
			if err := b.Add("evidence", r); err != nil {
				t.Fatal(err)
			}
			items, err := b.Build(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			encoded, _ := json.Marshal(items)
			if strings.Contains(string(encoded), secret) || items[0].Matches {
				t.Fatal("disabled content leaked into output/search")
			}
		})
	}
	r := toolRecord("codex", "call", "inv", "not_observed")
	field := trace.CaptureField("", true, true)
	r.Activity.Content = map[string]trace.ContentAvailability{"input": field.Availability()}
	r.Detail = map[string]any{"content": map[string]trace.ContentField{"input": field}}
	items := projectForTest(t, r)
	if items[0].Content["input"].Value == nil || *items[0].Content["input"].Value != "" {
		t.Fatal("lost captured empty")
	}
}

func TestTimelineOutputAvailabilityWireContract(t *testing.T) {
	for _, tc := range []struct {
		name         string
		state        string
		hasDetail    bool
		availability string
		content      string
	}{
		{
			name:         "missing captured output",
			state:        "captured",
			availability: `{"state":"unreadable","bytes":6}`,
			content:      `{"state":"unreadable","bytes":6}`,
		},
		{
			name:         "already unreadable output",
			state:        "unreadable",
			availability: `{"state":"unreadable","bytes":6}`,
			content:      `{"state":"unreadable","bytes":6}`,
		},
		{
			name:         "captured output",
			state:        "captured",
			hasDetail:    true,
			availability: `{"state":"captured","bytes":6,"redacted":false,"truncated":false}`,
			content:      `{"state":"captured","value":"output","bytes":6,"redacted":false,"truncated":false}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := toolRecord("codex", "call", "inv", "succeeded")
			field := trace.CaptureField("output", true, true)
			availability := field.Availability()
			availability.State = tc.state
			r.Activity.Content = map[string]trace.ContentAvailability{"output": availability}
			if tc.hasDetail {
				r.Detail = map[string]any{"content": map[string]trace.ContentField{"output": field}}
			}
			assertJSON := func(surface string, field any, want string) {
				t.Helper()
				raw, err := json.Marshal(field)
				if err != nil {
					t.Fatal(err)
				}
				if string(raw) != want {
					t.Errorf("%s output = %s, want %s", surface, raw, want)
				}
			}
			for _, listOnly := range []bool{true, false} {
				b, err := NewBuilder(testScope, Options{ListOnly: listOnly})
				if err != nil {
					t.Fatal(err)
				}
				if err := b.Add("evidence", r); err != nil {
					t.Fatal(err)
				}
				items, err := b.Build(context.Background())
				if err != nil || len(items) != 1 {
					t.Fatalf("build (listOnly=%t): got %d activities, error %v", listOnly, len(items), err)
				}
				item := items[0]
				if listOnly {
					assertJSON("list availability", item.Item.ContentAvailability["output"], tc.availability)
				} else {
					assertJSON("detail availability", item.Item.ContentAvailability["output"], tc.availability)
					assertJSON("detail content", item.Content["output"], tc.content)
					if len(item.Facts) != 1 {
						t.Fatalf("got %d detail facts, want 1", len(item.Facts))
					}
					assertJSON("detail evidence", item.Facts[0].Content["output"], tc.content)
				}
			}
		})
	}
}

func TestTimelinePreventionRequiresAppliedCompleteRefusal(t *testing.T) {
	for _, state := range []string{"failed", "partial", "empty"} {
		r := toolRecord("codex", "call", "inv", "prevented")
		r.Activity.Governance = &trace.GovernanceEvidence{Verdict: "BLOCK", Applied: "deny", Emitted: true, Refused: true, WriteState: state}
		if got := projectForTest(t, r)[0].Item.Execution; got == "prevented" {
			t.Fatalf("%s write claimed prevention", state)
		}
	}
	r := toolRecord("codex", "call", "inv", "prevented")
	r.Activity.Governance = &trace.GovernanceEvidence{Verdict: "BLOCK", Applied: "deny", Emitted: true, Refused: true, WriteState: "complete"}
	if got := projectForTest(t, r)[0].Item.Execution; got != "prevented" {
		t.Fatal("lost applied prevention")
	}
}

func TestTimelinePrivacyMissingAvailabilityNeverEnablesContent(t *testing.T) {
	r := toolRecord("codex", "call", "inv", "not_observed")
	r.Detail = map[string]any{"content": map[string]trace.ContentField{"input": trace.CaptureField("missing-availability-canary", true, true)}}
	b, err := NewBuilder(testScope, Options{Query: "missing-availability-canary"})
	if err != nil {
		t.Fatal(err)
	}
	if err = b.Add("evidence", r); err != nil {
		t.Fatal(err)
	}
	items, err := b.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if items[0].Matches || items[0].Content["input"].Value != nil || items[0].Content["input"].State != "not_recorded" {
		t.Fatal("missing availability enabled content")
	}
}

func TestTimelineWireAliasesRespectLaneIdentity(t *testing.T) {
	a := trace.ActivityRecord("model", "model", testTime)
	a.Provider = "muse"
	a.SessionRef = testScope
	a.TS = testTime
	a.Lane = "otel"
	a.Correlation = &trace.Correlation{WireActivityID: "same-wire"}
	b := a
	b.Lane = "proxy"
	if got := projectForTest(t, a, b); len(got) != 2 {
		t.Fatalf("wire-only cross-lane merge: %d", len(got))
	}
	b = a
	b.Activity = &trace.ActivityEvidence{Version: 1, Kind: "model", Source: "model", Delivery: "queued"}
	if got := projectForTest(t, a, b); len(got) != 1 || len(got[0].Item.Delivery) != 1 {
		t.Fatal("same-lane delivery lost")
	}
	a.RequestID = "exact-request"
	b = a
	b.Lane = "proxy"
	if got := projectForTest(t, a, b); len(got) != 1 {
		t.Fatal("exact shared request no longer joins")
	}
}

func TestTimelineConflictingLabelsRetainTheirEvidence(t *testing.T) {
	for _, kind := range []string{"tool", "model"} {
		t.Run(kind, func(t *testing.T) {
			a := toolRecord("muse", "call", "a", "not_observed")
			b := toolRecord("muse", "call", "b", "result_received")
			if kind == "tool" {
				b.Activity.Tool = "Read"
			} else {
				a.Activity.Kind = "model"
				b.Activity.Kind = "model"
				a.Activity.Tool = ""
				b.Activity.Tool = ""
				a.RequestID = "request"
				b.RequestID = "request"
				a.Activity.Model = "model-a"
				b.Activity.Model = "model-b"
			}
			items := projectForTest(t, a, b)
			if len(items) != 1 || len(items[0].Item.Conflicts) == 0 {
				t.Fatal("label conflict hidden")
			}
			encoded, _ := json.Marshal(items[0])
			for _, label := range []string{a.Activity.Tool, b.Activity.Tool, a.Activity.Model, b.Activity.Model} {
				if label != "" && !strings.Contains(string(encoded), label) {
					t.Fatalf("lost label %s", label)
				}
			}
		})
	}
}

func TestWorktreeMembersOnlySupportUniqueToolActions(t *testing.T) {
	one := toolRecord("codex", "same-call", "one", "succeeded")
	two := toolRecord("codex", "same-call", "two", "failed")
	two.Correlation.ThreadID = "other"
	member := toolRecord("codex", "same-call", "one", "unreported")
	member.Stage = "goal.worktree_member"
	member.Correlation.ThreadID = ""
	member.Activity.Tool = "shell"
	orphan := toolRecord("codex", "orphan", "", "unreported")
	orphan.Stage = member.Stage
	real := toolRecord("codex", "actual", "", "unreported")
	real.Activity.Tool = "shell"
	real.Correlation.ThreadID = ""
	for _, tc := range []struct {
		name                     string
		records                  []trace.Record
		wantActions, wantMembers int
	}{
		{"only member", []trace.Record{orphan}, 0, 0},
		{"one action", []trace.Record{one, member, orphan}, 1, 1},
		{"matching invocation resolves repeated id", []trace.Record{one, two, member}, 2, 1},
		{"genuine shell attempt", []trace.Record{real}, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := projectForTest(t, tc.records...)
			if len(items) != tc.wantActions {
				t.Fatalf("got %d actions, want %d", len(items), tc.wantActions)
			}
			var supported int
			for _, a := range items {
				supported += len(a.Item.Provenance["supporting"])
				if len(a.Item.Conflicts) != 0 {
					t.Fatal(a.Item.Conflicts)
				}
			}
			if supported != tc.wantMembers {
				t.Fatalf("got %d members, want %d", supported, tc.wantMembers)
			}
		})
	}
	invocationOnly := member
	invocationOnly.Correlation = nil
	if got := projectForTest(t, one, two, invocationOnly); len(got) != 2 ||
		len(got[0].Item.Provenance["supporting"])+len(got[1].Item.Provenance["supporting"]) != 1 {
		t.Fatal("unique invocation was not attached")
	}
	member.HookInvocationID = ""
	if got := projectForTest(t, one, two, member); len(got) != 2 || len(got[0].Evidence) != 1 || len(got[1].Evidence) != 1 {
		t.Fatal("ambiguous member was attached")
	}
	if got := projectForTest(t, one, member); len(got) != 1 || len(got[0].Evidence) != 2 {
		t.Fatal("unique native tool ID was not attached")
	}
}

func TestClaudeFailureEchoOnAllowedRetry(t *testing.T) {
	const failureText = "Exit code 1\nfile was removed"
	result := func(hook, execution, text string) trace.Record {
		r := toolRecord("claude-code", "retry", hook, execution)
		r.Stage, r.EventType = "activity.local", "ToolResult"
		r.Activity.Labels = map[string]string{trace.LabelHook: hook}
		f := trace.CaptureField(text, true, true)
		r.Activity.Content = map[string]trace.ContentAvailability{"output": f.Availability()}
		r.Detail = map[string]any{"content": map[string]trace.ContentField{"output": f}}
		return r
	}
	fail := result("PostToolUseFailure", "failed", failureText)
	allow := toolRecord("claude-code", "retry", "pre", "not_observed")
	allow.Activity.Governance = &trace.GovernanceEvidence{Verdict: "ALLOW", Emitted: true, WriteState: "complete"}
	for _, tc := range []struct{ name, output, status string }{
		{"corroborated failure", "Error: " + failureText, "failed"},
		{"independent success", "removed the file", "conflicting"},
		{"different error text", "Error: another process failed", "conflicting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			post := result("PostToolUse", "succeeded", tc.output)
			post.TS = fail.TS.Add(time.Second)
			a := projectForTest(t, post, allow, fail)[0]
			if a.Item.Status != tc.status || len(a.Evidence) != 3 {
				t.Fatalf("status %q, conflicts %v, evidence %v", a.Item.Status, a.Item.Conflicts, a.Evidence)
			}
			if tc.status == "failed" && (a.Item.Execution != "failed" || len(a.Item.Conflicts) != 0) {
				t.Fatalf("execution %q, conflicts %v", a.Item.Execution, a.Item.Conflicts)
			}
		})
	}
	for _, variant := range []string{"unproven order", "capture disabled", "truncated evidence", "redacted evidence", "another provider"} {
		t.Run(variant, func(t *testing.T) {
			early := result("PostToolUseFailure", "failed", failureText)
			post := result("PostToolUse", "succeeded", "Error: "+failureText)
			post.TS = early.TS.Add(time.Second)
			switch variant {
			case "unproven order":
				post.TS = early.TS
			case "capture disabled":
				early.Activity.Content["output"] = trace.ContentAvailability{State: "capture_disabled"}
			case "truncated evidence":
				truncated := true
				v := post.Activity.Content["output"]
				v.Truncated = &truncated
				post.Activity.Content["output"] = v
			case "redacted evidence":
				redacted := true
				v := post.Activity.Content["output"]
				v.Redacted = &redacted
				post.Activity.Content["output"] = v
			case "another provider":
				post.Provider, early.Provider = "codex", "codex"
			}
			if got := projectForTest(t, early, post)[0].Item.Status; got != "conflicting" {
				t.Fatalf("unproven failure echo got %s", got)
			}
		})
	}
}

func TestShellInputWithheldAcrossResult(t *testing.T) {
	for _, reason := range []string{"private_session", "private_response", "redaction_failed", "safety_check_incomplete", "command_unavailable", "untrusted-text"} {
		t.Run(reason, func(t *testing.T) {
			pre := toolRecord("codex", "call", "pre", "not_observed")
			pre.Activity.Content = map[string]trace.ContentAvailability{"input": {State: "not_recorded", WithheldReason: reason}}
			post := toolRecord("codex", "call", "post", "succeeded")
			post.TS = testTime.Add(time.Second)
			post.Activity.Content = map[string]trace.ContentAvailability{"input": {State: "provider_unreported"}}
			items := projectForTest(t, post, pre)
			if len(items) != 1 {
				t.Fatalf("expected one paired activity, got %d", len(items))
			}
			item := items[0]
			want := reason
			if reason == "untrusted-text" {
				want = ""
			}
			if item.Content["input"].WithheldReason != want || item.Item.ContentAvailability["input"].WithheldReason != want {
				t.Fatalf("unexpected input evidence %+v", item.Content["input"])
			}
		})
	}
}
