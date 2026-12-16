package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type provenanceCapture struct {
	events []client.DevEvent
	fail   int
}

type unansweredProvenanceEmitter struct{}

func (unansweredProvenanceEmitter) Emit(ctx context.Context, _ client.DevEvent) (client.Evaluation, error) {
	<-ctx.Done()
	return client.Evaluation{}, ctx.Err()
}

type inlineProvenanceGovernor struct {
	events []client.DevEvent
	eval   client.Evaluation
	err    error
}

func (g *inlineProvenanceGovernor) Emit(_ context.Context, ev client.DevEvent) (client.Evaluation, error) {
	g.events = append(g.events, ev)
	return g.eval, g.err
}

func (*inlineProvenanceGovernor) PollApproval(context.Context, client.ApprovalKey) (client.ApprovalStatus, error) {
	return client.ApprovalStatus{}, nil
}

func (c *provenanceCapture) Emit(_ context.Context, ev client.DevEvent) (client.Evaluation, error) {
	c.events = append(c.events, ev)
	if c.fail > 0 {
		c.fail--
		return client.Evaluation{}, fmt.Errorf("%w: temporary network failure", client.ErrDelivery)
	}
	return client.Evaluation{Verdict: client.VerdictAllow}, nil
}

func provenanceActivity(t *testing.T, session string) TraceActivity {
	t.Helper()
	project := t.TempDir()
	checkout, err := sessionstate.CanonicalCheckout(project)
	if err != nil {
		t.Fatal(err)
	}
	scope := sessionstate.Scope{Provider: "claude-code", AgentID: "agent-provenance", Checkout: checkout, SessionID: session}
	activity := NewTraceActivity("claude-code", "PreToolUse").WithScope(scope)
	activity.Tool = "Bash"
	activity.RequestID = "request-original"
	activity.Correlation = trace.Correlation{
		ToolCallID: "call-original", TurnID: "turn-original", ThreadID: "thread-original",
		ParentID: "parent-original", LaunchID: "launch-original",
	}
	if activity.SessionRef == "" {
		t.Fatal("test activity did not bind a valid scope")
	}
	return activity
}

func provenanceDevEvent(session, eventID string) client.DevEvent {
	return client.DevEvent{
		SchemaVersion: client.SchemaVersion,
		EventID:       eventID,
		EventType:     client.EventToolCall,
		SessionID:     session,
		DeveloperDID:  "did:aip:provenance",
		Timestamp:     time.Date(2026, 11, 14, 4, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
		StartedAt:     time.Date(2026, 11, 14, 4, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
		Tool:          client.Tool{Name: "claude-code", Kind: client.ToolShell},
		Span:          &client.Span{OperationID: "operation-original"},
		Metadata:      map[string]any{"provider": "claude-code", "tool_name": "Bash"},
	}
}

func assertOriginalProvenance(t *testing.T, got *client.EventProvenance, activity TraceActivity, ev client.DevEvent) {
	t.Helper()
	if got == nil {
		t.Fatal("delivered event has no local provenance")
	}
	want := client.EventProvenance{
		Version: 1, Provider: activity.Provider, SessionID: ev.SessionID, SessionRef: activity.SessionRef,
		HookInvocationID: activity.InvocationID, EventID: ev.EventID, WireActivityID: client.WireActivityID(ev),
		Kind: activity.Kind, Source: "hook", Tool: activity.Tool, RequestID: activity.RequestID,
		ToolCallID: activity.Correlation.ToolCallID, TurnID: activity.Correlation.TurnID,
		ThreadID: activity.Correlation.ThreadID, ParentID: activity.Correlation.ParentID,
		LaunchID: activity.Correlation.LaunchID, RequestIdentity: activity.Correlation.RequestIdentity,
	}
	if !reflect.DeepEqual(*got, want) {
		t.Fatalf("local provenance = %+v, want %+v", *got, want)
	}
}

func TestSpoolDeliveryKeepsProducerProvenanceAcrossDrainerAndRetry(t *testing.T) {
	traceDir := withTraceDir(t)
	spoolDir := t.TempDir()
	const session = "session-provenance"
	activity := provenanceActivity(t, session)
	ev := provenanceDevEvent(session, "event-provenance")
	producer := NewEngine(spoolDir)
	producer.Advisory = nil
	if err := producer.Record(ev, activity); err != nil {
		t.Fatal(err)
	}
	if ev.LocalProvenance != nil {
		t.Fatal("Record mutated the caller's event")
	}
	spooled, err := os.ReadFile(producer.Spool.SessionPath(session))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(spooled, []byte(`"_openbox_local_provenance"`)) || !bytes.Contains(spooled, []byte(`"event_type"`)) {
		t.Fatalf("spool did not preserve the flat event plus private provenance envelope: %s", spooled)
	}

	conflict := provenanceActivity(t, "session-conflict")
	conflict.InvocationID = "invocation-conflict"
	drainContext := WithTraceActivity(context.Background(), conflict)
	drainer := NewEngine(spoolDir)
	drainer.Advisory = nil
	sink := &provenanceCapture{fail: 1}
	if n, err := drainer.Flush(drainContext, session, sink); err != nil || n != 1 {
		t.Fatalf("Flush delivered=%d err=%v", n, err)
	}
	if len(sink.events) != 2 {
		t.Fatalf("delivery attempts = %d, want retry pair", len(sink.events))
	}
	for _, delivered := range sink.events {
		assertOriginalProvenance(t, delivered.LocalProvenance, activity, ev)
	}

	records, _, err := trace.Read(traceDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var deliveries int
	for _, record := range records {
		if record.Stage != trace.StageDeliverAttempt && record.Stage != trace.StageDeliverResult {
			continue
		}
		deliveries++
		if record.Provider != activity.Provider || record.SessionID != session || record.SessionRef != activity.SessionRef || record.HookInvocationID != activity.InvocationID {
			t.Fatalf("delivery trace used ambient or unattributed scope: %+v", record)
		}
		if record.Correlation == nil || record.Correlation.ToolCallID != activity.Correlation.ToolCallID || record.Correlation.LaunchID != activity.Correlation.LaunchID {
			t.Fatalf("delivery trace lost producer correlation: %+v", record.Correlation)
		}
	}
	if deliveries != 4 {
		t.Fatalf("delivery trace rows = %d, want two attempts and two results", deliveries)
	}
}

func TestEscalateWithTracesBoundEventStructurallyWithoutContent(t *testing.T) {
	for _, tc := range []struct {
		name string
		eval client.Evaluation
		err  error
	}{
		{name: "accepted", eval: client.Evaluation{Verdict: client.VerdictAllow, Reason: "EVALUATION_REASON_CANARY"}},
		{name: "error", err: fmt.Errorf("%w: ERROR_DETAIL_CANARY", client.ErrDelivery)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := withTraceDir(t)
			const session = "session-inline-provenance"
			activity := provenanceActivity(t, session)
			ev := provenanceDevEvent(session, "event-inline-provenance")
			ev.Content = &client.Content{ToolInput: "CONTENT_CANARY"}
			bound := activity.MappedStructural(ev)
			if bound.LocalProvenance == nil {
				t.Fatal("structural mapping did not bind provenance")
			}
			governor := &inlineProvenanceGovernor{eval: tc.eval, err: tc.err}
			evaluator := Evaluator{}
			evaluator.EscalateWith(WithTraceActivity(context.Background(), activity), nopLogger(), governor, bound, time.Second)
			if len(governor.events) != 1 || !reflect.DeepEqual(governor.events[0], bound) {
				t.Fatalf("inline emitter calls=%d event changed=%t", len(governor.events), len(governor.events) == 1 && !reflect.DeepEqual(governor.events[0], bound))
			}

			records, _, err := trace.Read(dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(records)
			for _, canary := range []string{"CONTENT_CANARY", "EVALUATION_REASON_CANARY", "ERROR_DETAIL_CANARY"} {
				if bytes.Contains(raw, []byte(canary)) {
					t.Fatalf("structural inline trace leaked %q: %s", canary, raw)
				}
			}
			var mapped, attempt, result int
			for _, record := range records {
				switch record.Stage {
				case "activity.mapped":
					mapped++
				case trace.StageDeliverAttempt:
					attempt++
				case trace.StageDeliverResult:
					result++
				default:
					continue
				}
				if record.Provider != activity.Provider || record.SessionID != session || record.SessionRef != activity.SessionRef || record.HookInvocationID != activity.InvocationID || record.EventID != ev.EventID || record.ActivityID != client.WireActivityID(ev) {
					t.Fatalf("inline structural trace lost exact scope or alias: %+v", record)
				}
			}
			if mapped != 1 || attempt != 1 || result != 1 {
				t.Fatalf("structural rows mapped=%d attempt=%d result=%d", mapped, attempt, result)
			}
		})
	}
}

func TestRecordDeferredSnapshotsProvenanceBeforeClosureRuns(t *testing.T) {
	spoolDir := t.TempDir()
	const session = "session-deferred-provenance"
	activity := provenanceActivity(t, session)
	originalActivity := activity
	ev := provenanceDevEvent(session, "event-deferred-original")
	producer := NewEngine(spoolDir)
	producer.Advisory = nil
	appendEvent := producer.RecordDeferred(ev, activity)

	ev.EventID = "event-mutated-after-record-deferred"
	activity.InvocationID = "invocation-mutated-after-record-deferred"
	activity.Correlation.ToolCallID = "call-mutated-after-record-deferred"
	if err := appendEvent(); err != nil {
		t.Fatal(err)
	}
	sink := &provenanceCapture{}
	drainer := NewEngine(spoolDir)
	drainer.Advisory = nil
	if _, err := drainer.Flush(context.Background(), session, sink); err != nil {
		t.Fatal(err)
	}
	if len(sink.events) != 1 {
		t.Fatalf("delivered events = %d", len(sink.events))
	}
	originalEvent := provenanceDevEvent(session, "event-deferred-original")
	assertOriginalProvenance(t, sink.events[0].LocalProvenance, originalActivity, originalEvent)
}

func TestUnansweredHeadRequeuePreservesOrderAndProducerProvenance(t *testing.T) {
	spoolDir := t.TempDir()
	const session = "session-requeued-provenance"
	activity := provenanceActivity(t, session)
	first := provenanceDevEvent(session, "event-requeued-first")
	second := provenanceDevEvent(session, "event-requeued-second")
	producer := NewEngine(spoolDir)
	producer.Advisory = nil
	for _, ev := range []client.DevEvent{first, second} {
		if err := producer.Record(ev, activity); err != nil {
			t.Fatal(err)
		}
	}

	inline := NewEngine(spoolDir)
	inline.Advisory = nil
	n, err := inline.DrainSession(context.Background(), session, unansweredProvenanceEmitter{}, DrainOptions{
		Mode: Block, AttemptTimeout: 10 * time.Millisecond, RequeueUnanswered: true,
	})
	if n != 0 || !errors.Is(err, errPassCutShort) {
		t.Fatalf("inline drain delivered=%d err=%v, want an unanswered requeue", n, err)
	}
	if pending := inline.Spool.PendingCount(session); pending != 2 {
		t.Fatalf("requeued events = %d, want 2", pending)
	}

	later := NewEngine(spoolDir)
	later.Advisory = nil
	sink := &provenanceCapture{}
	if n, err := later.Flush(context.Background(), session, sink); err != nil || n != 2 {
		t.Fatalf("later Flush delivered=%d err=%v", n, err)
	}
	if len(sink.events) != 2 {
		t.Fatalf("later drainer events = %d", len(sink.events))
	}
	for i, want := range []client.DevEvent{first, second} {
		if sink.events[i].EventID != want.EventID {
			t.Fatalf("delivery order[%d] = %q, want %q", i, sink.events[i].EventID, want.EventID)
		}
		assertOriginalProvenance(t, sink.events[i].LocalProvenance, activity, want)
	}
}

func TestSpoolMissingOrInvalidOptionalProvenanceStillDeliversUnattributed(t *testing.T) {
	spoolDir := t.TempDir()
	const session = "session-optional-provenance"
	var lines [][]byte
	for i, private := range []any{
		nil,
		"malformed",
		map[string]any{"version": 1, "provider": "claude-code", "session_id": session, "session_ref": "sref1-wrong", "event_id": "wrong-event", "kind": "tool", "source": "hook", "request_identity": "unsupported"},
	} {
		ev := provenanceDevEvent(session, "optional-"+string(rune('a'+i)))
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if private != nil {
			var envelope map[string]any
			if err := json.Unmarshal(raw, &envelope); err != nil {
				t.Fatal(err)
			}
			envelope["_openbox_local_provenance"] = private
			raw, err = json.Marshal(envelope)
			if err != nil {
				t.Fatal(err)
			}
		}
		lines = append(lines, raw)
	}
	if err := os.MkdirAll(spoolDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := (Spool{Dir: spoolDir}).SessionPath(session)
	if err := os.WriteFile(path, append(bytes.Join(lines, []byte{'\n'}), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	sink := &provenanceCapture{}
	drainer := NewEngine(spoolDir)
	drainer.Advisory = nil
	if n, err := drainer.Flush(context.Background(), session, sink); err != nil || n != len(lines) {
		t.Fatalf("Flush delivered=%d err=%v", n, err)
	}
	if len(sink.events) != len(lines) {
		t.Fatalf("delivered events = %d", len(sink.events))
	}
	for _, delivered := range sink.events {
		if delivered.LocalProvenance != nil {
			t.Fatalf("invalid optional provenance was trusted: %+v", delivered.LocalProvenance)
		}
	}
}
