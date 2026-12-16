package lms

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const finopsAnswer = `{"title":"Repair login","type":"bugfix","activity":"test","continuation_id":"item-1","confidence":"high","reason":"Verifying the same login repair","evidence_ids":["turn-1"]}`

func finopsPayload() FinopsPayload {
	return FinopsPayload{Context: "Test the login repair", Candidates: []FinopsCandidate{{ID: "item-1", Title: "Repair login"}}, EvidenceIDs: []string{"turn-1"}}
}

func TestFinopsStrictOutput(t *testing.T) {
	b, err := Prepare(OpFinops, finopsPayload())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, answer string
		valid        bool
	}{
		{"valid", finopsAnswer, true},
		{"unknown", `{"title":"","type":"unknown","activity":"unknown","continuation_id":"","confidence":"low","reason":"Insufficient evidence","evidence_ids":[]}`, true},
		{"missing fields", `{}`, false},
		{"unknown property", strings.Replace(finopsAnswer, `"title":`, `"command":"rm", "title":`, 1), false},
		{"unknown type", strings.Replace(finopsAnswer, "bugfix", "fix", 1), false},
		{"numeric confidence", strings.Replace(finopsAnswer, `"high"`, `0.99`, 1), false},
		{"foreign continuation", strings.Replace(finopsAnswer, "item-1", "item-2", 1), false},
		{"foreign evidence", strings.Replace(finopsAnswer, "turn-1", "turn-2", 1), false},
		{"duplicate evidence", strings.Replace(finopsAnswer, `["turn-1"]`, `["turn-1","turn-1"]`, 1), false},
		{"no evidence", strings.Replace(finopsAnswer, `["turn-1"]`, `[]`, 1), false},
		{"unknown with continuation", strings.Replace(finopsAnswer, "bugfix", "unknown", 1), false},
		// The model picks the dominant activity; "mixed" is no longer offered.
		{"mixed activity", strings.Replace(finopsAnswer, `"activity":"test"`, `"activity":"mixed"`, 1), false},
		{"over byte limit", strings.Repeat(" ", FinopsOutputBytes) + finopsAnswer, false},
		{"trailing object", finopsAnswer + `{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := b.Normalize([]byte(tc.answer))
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
		})
	}
}

func TestFinopsBoundsAndRedaction(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*FinopsPayload)
	}{
		{"oversize", func(p *FinopsPayload) { p.Context = strings.Repeat("x", FinopsInputBytes) }},
		{"candidate count", func(p *FinopsPayload) { p.Candidates = make([]FinopsCandidate, 21) }},
		{"duplicate candidates", func(p *FinopsPayload) { p.Candidates = append(p.Candidates, p.Candidates[0]) }},
		{"duplicate evidence", func(p *FinopsPayload) { p.EvidenceIDs = append(p.EvidenceIDs, p.EvidenceIDs[0]) }},
		{"empty context", func(p *FinopsPayload) { p.Context = " " }},
		{"unbounded title", func(p *FinopsPayload) { p.CurrentTitle = strings.Repeat("x", 161) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := finopsPayload()
			tc.change(&p)
			if _, err := Prepare(OpFinops, p); err == nil {
				t.Fatal("accepted invalid input")
			}
		})
	}
	// Construct a synthetic credential-shaped canary; it is not a credential.
	canary := "ghp_" + strings.Repeat("Z", 36)
	p := finopsPayload()
	p.Context = "Remove " + canary
	p.CurrentTitle = "Rotate " + canary
	p.Candidates[0].Title = "Rotate " + canary
	b, err := Prepare(OpFinops, p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.Input, canary) {
		t.Fatal("input was not redacted")
	}
	r, err := b.Normalize([]byte(strings.Replace(finopsAnswer, "Repair login", canary, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(r, []byte(canary)) {
		t.Fatal("output was not redacted")
	}
}

func TestFinopsDeadlineAndPrivateGuard(t *testing.T) {
	called := 0
	c := Client{Respond: func(ctx context.Context, r Request) (Result, error) {
		called++
		deadline, _ := ctx.Deadline()
		if time.Until(deadline) > DefaultDeadline || r.BudgetMS > 15000 {
			t.Error("FinOps exceeded deadline")
		}
		return Result(finopsAnswer), nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()
	if _, err := c.ClassifyFinops(ctx, testSession("deadline"), finopsPayload()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ClassifyFinops(WithPrivate(ctx, true), testSession("private"), finopsPayload()); err == nil {
		t.Fatal("private evidence accepted")
	}
	if called != 1 {
		t.Fatalf("respond calls=%d", called)
	}
}

func finopsFixture(t *testing.T, answer string) *Client {
	t.Helper()
	envelope := map[string]any{"type": "result", "subtype": "success", "structured_output": json.RawMessage(answer), "model": "served-canary", "usage": map[string]any{"input_tokens": 17, "output_tokens": 4, "canary": "usage-canary"}, "total_cost_usd": 0.001}
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	fixtureCLI(t, Claude, "cat >/dev/null\nprintf '%s\\n' '"+string(raw)+"'")
	return &Client{Selection: BuiltinPair(Claude)}
}

func TestFinopsSharedTraceIsStructural(t *testing.T) {
	for _, capture := range []bool{false, true} {
		t.Run(map[bool]string{false: "capture off", true: "capture on"}[capture], func(t *testing.T) {
			c := finopsFixture(t, strings.Replace(finopsAnswer, "Repair login", "answer-canary", 1))
			trace.SetContentCapture(func() bool { return capture })
			defer trace.SetContentCapture(nil)
			home := os.Getenv("OPENBOX_HOME")
			dir := filepath.Join(home, "trace", "lms")
			config, _ := json.Marshal(lmstrace.Config{Enabled: true, Directory: dir})
			if err := os.WriteFile(filepath.Join(home, lmstrace.ConfigName), config, 0600); err != nil {
				t.Fatal(err)
			}
			p := finopsPayload()
			p.Context = "context-canary"
			p.CurrentTitle = "title-canary"
			p.Candidates[0].Title = "candidate-canary"
			if _, err := c.ClassifyFinops(t.Context(), testSession("privacy"), p); err != nil {
				t.Fatal(err)
			}
			records, skipped, err := trace.Read(filepath.Dir(dir), nil)
			if err != nil || skipped != 0 || len(records) != 2 {
				t.Fatalf("records=%d skipped=%d err=%v", len(records), skipped, err)
			}
			raw, _ := json.Marshal(records)
			for _, canary := range []string{"context-canary", "title-canary", "candidate-canary", "answer-canary", "usage-canary", "served-canary", "input_tokens", "Verifying the same login repair"} {
				if bytes.Contains(raw, []byte(canary)) {
					t.Errorf("trace retained %s", canary)
				}
			}
			for _, r := range records {
				for key := range r.Detail {
					switch key {
					case "provider", "model", "effort", "operation", "revision", "budget_ms":
					default:
						t.Errorf("unexpected structural field %q", key)
					}
				}
			}
		})
	}
}

func TestInvocationObserverAccountsInvalidOutput(t *testing.T) {
	for _, answer := range []string{finopsAnswer, `{}`} {
		t.Run(answer, func(t *testing.T) {
			c := finopsFixture(t, answer)
			var events []InvocationEvent
			identity := InvocationIdentity{Epoch: "epoch", JobID: "job", Revision: 3}
			ctx := WithInvocationObserver(t.Context(), identity, func(e InvocationEvent) error { events = append(events, e); return nil })
			_, err := c.ClassifyFinops(ctx, testSession("observed"), finopsPayload())
			if (err == nil) != (answer == finopsAnswer) {
				t.Fatalf("unexpected output error %v", err)
			}
			if len(events) != 2 {
				t.Fatalf("events=%+v", events)
			}
			start, end := events[0], events[1]
			if start.Phase != "start" || end.Phase != "finish" || start.AttemptID == "" || start.AttemptID != end.AttemptID || start.RequestID == "" || start.RequestID != end.RequestID || start.Identity != identity || end.Identity != identity || start.Attempt != 1 || end.Attempt != 1 {
				t.Fatalf("identity changed: %+v", events)
			}
			if start.UsageKnown || !end.UsageKnown || end.Invocation.Cost == nil || end.Invocation.Served != "served-canary" || !bytes.Contains(end.Invocation.Usage, []byte(`"input_tokens":17`)) {
				t.Fatalf("missing usage %+v", events)
			}
		})
	}
}

func TestInvocationObserverFailurePreventsExecution(t *testing.T) {
	home := fixtureCLI(t, Claude, "touch \"$CLAUDE_CONFIG_DIR/provider-started\"")
	c := Client{Selection: BuiltinPair(Claude)}
	ctx := WithInvocationObserver(t.Context(), InvocationIdentity{JobID: "job"}, func(InvocationEvent) error { return errors.New("disk full") })
	if _, err := c.ClassifyFinops(ctx, testSession("blocked"), finopsPayload()); err == nil {
		t.Fatal("observer failure ignored")
	}
	if _, err := os.Stat(filepath.Join(home, "provider-started")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("provider executed without durable start")
	}
}

func TestFinopsPreemptionIsBoundedAndObserved(t *testing.T) {
	fixtureCLI(t, Claude, "cat >/dev/null\nexec sleep 30")
	c := Client{Selection: BuiltinPair(Claude)}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	events := make(chan InvocationEvent, 8)
	ctx = WithInvocationObserver(ctx, InvocationIdentity{Epoch: "epoch", JobID: "preempt", Revision: 1}, func(e InvocationEvent) error { events <- e; return nil })
	done := make(chan error, 1)
	go func() { _, err := c.ClassifyFinops(ctx, testSession("preempt"), finopsPayload()); done <- err }()
	var attempts []InvocationEvent
	for i := 1; i <= 2; i++ {
		var start InvocationEvent
		select {
		case start = <-events:
		case <-ctx.Done():
			t.Fatal("attempt never started")
		}
		if start.Phase != "start" || start.Attempt != i {
			t.Fatalf("unexpected start %+v", start)
		}
		_, err := schedule(ctx, testSession("judge"), &Operation{Name: "criterion"}, func(context.Context, func(int) error) (Result, error) { return nil, nil })
		if err != nil {
			t.Fatal(err)
		}
		var end InvocationEvent
		select {
		case end = <-events:
		case <-ctx.Done():
			t.Fatal("attempt never finished")
		}
		if end.Phase != "finish" || end.AttemptID != start.AttemptID || end.RequestID != start.RequestID || end.UsageKnown || end.ErrorCode != CodeTimeout {
			t.Fatalf("lost preemption %+v %+v", start, end)
		}
		attempts = append(attempts, start)
	}
	select {
	case err := <-done:
		var failure *Error
		if !errors.As(err, &failure) || failure.Code != CodeBusy {
			t.Fatalf("attempt limit: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("third attempt dispatched")
	}
	if len(events) != 0 || attempts[0].AttemptID == attempts[1].AttemptID || attempts[0].RequestID != attempts[1].RequestID {
		t.Fatal("attempt identities or cap incorrect")
	}
}

func TestInvocationObserverConcurrentCompletions(t *testing.T) {
	var mu sync.Mutex
	var events []InvocationEvent
	observer := func(e InvocationEvent) error { mu.Lock(); defer mu.Unlock(); events = append(events, e); return nil }
	ready := make(chan string, 2)
	releaseA, releaseB := make(chan struct{}), make(chan struct{})
	done := make(chan error, 2)
	for _, job := range []string{"a", "b"} {
		go func(job string) {
			ctx := WithInvocationObserver(t.Context(), InvocationIdentity{Epoch: "e", JobID: job, Revision: 1}, observer)
			_, err := observeExecution(ctx, "request-"+job, Selection{Provider: Claude, Model: "requested"}, 1, func(ctx context.Context) (modelReply, error) {
				if err := ctx.Value(beforeExecuteKey{}).(func() error)(); err != nil {
					return modelReply{}, err
				}
				ready <- job
				if job == "a" {
					<-releaseA
				} else {
					<-releaseB
				}
				return modelReply{Served: "model-" + job, Usage: json.RawMessage(`{"input_tokens":1}`)}, nil
			})
			done <- err
		}(job)
	}
	<-ready
	<-ready
	close(releaseB)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	close(releaseA)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	starts := map[string]InvocationEvent{}
	for _, e := range events {
		if e.Phase == "start" {
			starts[e.AttemptID] = e
			continue
		}
		s, ok := starts[e.AttemptID]
		if !ok || s.RequestID != e.RequestID || s.Identity != e.Identity || e.Invocation.Served != "model-"+e.Identity.JobID || !e.UsageKnown {
			t.Fatalf("cross-request result: %+v", events)
		}
	}
	if len(events) != 4 || len(starts) != 2 {
		t.Fatalf("events=%+v", events)
	}
}

func TestFinopsAttemptOffsetAndTimeout(t *testing.T) {
	fixtureCLI(t, Claude, "cat >/dev/null\nexec sleep 30")
	c := Client{Selection: BuiltinPair(Claude)}
	var events []InvocationEvent
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	ctx = WithInvocationObserver(ctx, InvocationIdentity{Epoch: "epoch", JobID: "retry", Revision: 1, AttemptOffset: 1}, func(e InvocationEvent) error { events = append(events, e); return nil })
	_, err := c.ClassifyFinops(ctx, testSession("retry"), finopsPayload())
	if invocationCode(err) != CodeTimeout || len(events) != 2 || events[0].Attempt != 2 || events[1].UsageKnown || events[1].ErrorCode != CodeTimeout {
		t.Fatalf("timeout attempt err=%v events=%+v", err, events)
	}
	ctx = WithInvocationObserver(t.Context(), InvocationIdentity{Epoch: "epoch", JobID: "retry", Revision: 1, AttemptOffset: 2}, func(e InvocationEvent) error { t.Fatal("third attempt started"); return nil })
	if _, err := c.ClassifyFinops(ctx, testSession("retry"), finopsPayload()); invocationCode(err) != CodeBusy {
		t.Fatalf("exhausted job: %v", err)
	}
}

func TestProviderMetadataSurvivesInvalidAnswers(t *testing.T) {
	for _, raw := range []string{
		`{"type":"result","subtype":"success","usage":{"input_tokens":12},"total_cost_usd":0.03,"model":"test-model"}`,
		`{"type":"result","subtype":"error","usage":{"input_tokens":12},"total_cost_usd":0.03,"model":"test-model"}`,
		`{"type":"result","subtype":"success","stop_reason":"refusal","usage":{"input_tokens":12},"total_cost_usd":0.03,"model":"test-model"}`,
	} {
		r, err := decodeClaude([]byte(raw), true)
		if err == nil || r.Cost == nil || r.Served != "test-model" || string(r.Usage) != `{"input_tokens":12}` {
			t.Fatalf("lost Claude invocation: %+v, %v", r, err)
		}
	}
	for _, terminal := range []string{`{"type":"turn.completed","usage":{"input_tokens":12}}`, `{"type":"turn.failed","usage":{"input_tokens":12}}`} {
		r, err := decodeCodex([]byte("{\"type\":\"turn.started\",\"model\":\"test-model\"}\n" + terminal))
		if err == nil || r.Served != "test-model" || string(r.Usage) != `{"input_tokens":12}` {
			t.Fatalf("lost Codex invocation: %+v, %v", r, err)
		}
	}
}
