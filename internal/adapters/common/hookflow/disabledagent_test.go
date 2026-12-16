package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/client/workloadauth"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// agentInactive is what Emit returns once core refuses a disabled agent: the
// bootstrap answers 403 agent_inactive, and the token acquisition wraps it.
func agentInactive() error {
	return fmt.Errorf("%w: acquire token: %w", client.ErrDelivery,
		&workloadauth.Error{Stage: workloadauth.StageBootstrap, Status: 403, Reason: "agent_inactive"})
}

// TestAGateRequeuesADisabledAgentsRecord the gate's own live escalation
// treats a disabled agent like a 401 or 429: the call is denied and its own
// recorded copy goes back to the drainers rather than being ledgered here.
func TestAGateRequeuesADisabledAgentsRecord(t *testing.T) {
	isolateConfig(t)
	t.Setenv(devconfig.EnvApprovalHold, "50")
	t.Setenv(devconfig.EnvEnforcementFile, t.TempDir()+"/enforcements.jsonl")
	t.Setenv(devconfig.EnvHaltDir, t.TempDir())
	isolateMarkers(t)
	defer devconfig.Pin()()

	var head, tail, recorded bool
	gate := EnforceGate{
		Contract: testContract{approval: "ask"},
		Evaluator: Evaluator{
			Ceiling:    provider.HookCeiling{Gating: 30 * time.Second},
			MaxTimeout: 4 * time.Second,
			NewClient: func(*log.Logger) (Governor, error) {
				return retryGovernor{err: agentInactive()}, nil
			},
		},
		Record:           func(decision.Decision, ApplyResult) { recorded = true },
		SpoolObserve:     func() { tail = true },
		SpoolObserveHead: func() { head = true },
	}
	res := gate.Run(context.Background(), discard(), &bytes.Buffer{}, shellTarget{})
	if res.Decision != DecisionDeny {
		t.Errorf("decision = %v, want deny", res.Decision)
	}
	if !head || tail {
		t.Errorf("observe copy: head=%v tail=%v, want it requeued at the head only", head, tail)
	}
	if !recorded {
		t.Error("the denial was not recorded")
	}
	if _, halted := SessionHalted("sess-1"); halted {
		t.Error("a disabled agent latched the run")
	}
}

// TestADrainDiscardsADisabledAgentsRecordAndContinues outside the gate's own
// escalation, a disabled agent is a delivery failure like any other: each
// record gets its one attempt, is recorded as a content-free finding and
// ledgered-and-discarded, the pass walks on to the next line, and no latch is
// written.
func TestADrainDiscardsADisabledAgentsRecordAndContinues(t *testing.T) {
	t.Setenv(devconfig.EnvHaltDir, t.TempDir())
	traceDir := t.TempDir()
	restore := trace.SetDefault(&trace.Writer{Dir: traceDir})
	defer restore()
	e := NewEngine(t.TempDir())
	const sessionID = "sess-disabled-drain"
	for _, id := range []string{"e1", "e2"} {
		if err := e.Spool.Append(client.DevEvent{EventID: id, EventType: client.EventToolCall, SessionID: sessionID}); err != nil {
			t.Fatal(err)
		}
	}
	attempts := 0
	n, err := e.DrainSession(context.Background(), sessionID, emitterFunc(func(context.Context, client.DevEvent) error {
		attempts++
		return agentInactive()
	}), DrainOptions{Mode: Block, AttemptTimeout: time.Second})
	if err != nil {
		t.Fatalf("DrainSession: %v (a disabled agent must not cut the pass short)", err)
	}
	if n != 0 || attempts != 2 {
		t.Errorf("delivered=%d attempts=%d, want 0 delivered and both records attempted once", n, attempts)
	}
	if got := e.Spool.PendingCount(sessionID); got != 0 {
		t.Errorf("PendingCount = %d, want 0 (discarded, not kept)", got)
	}
	if got := e.Spool.DiscardedCount(); got != 2 {
		t.Errorf("DiscardedCount = %d, want 2 (ledgered)", got)
	}
	if _, halted := SessionHalted(sessionID); halted {
		t.Error("a disabled agent latched the run")
	}
	findings := 0
	_ = filepath.WalkDir(traceDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, _ := os.ReadFile(p)
		for _, line := range strings.Split(string(raw), "\n") {
			var rec trace.Record
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Stage == trace.StageDeliveryFailed && rec.ErrClass == client.ClassAgentInactive {
				findings++
			}
		}
		return nil
	})
	if findings != 2 {
		t.Errorf("delivery-failure findings with class agent_inactive = %d, want 2", findings)
	}
}

// TestFlushAllReachesALaterSessionPastADisabledOne one disabled tool's backlog
// must not starve the sessions after it: the sweep keeps walking.
func TestFlushAllReachesALaterSessionPastADisabledOne(t *testing.T) {
	t.Setenv(devconfig.EnvHaltDir, t.TempDir())
	e := NewEngine(t.TempDir())
	for _, sess := range []string{"aaa-disabled", "zzz-later"} {
		if err := e.Spool.Append(client.DevEvent{EventID: "e-" + sess, EventType: client.EventToolCall, SessionID: sess}); err != nil {
			t.Fatal(err)
		}
	}
	reached := map[string]bool{}
	n, err := e.FlushAll(context.Background(), emitFunc(func(_ context.Context, ev client.DevEvent) (client.Evaluation, error) {
		reached[ev.SessionID] = true
		if ev.SessionID == "aaa-disabled" {
			return client.Evaluation{}, agentInactive()
		}
		return client.Evaluation{}, nil
	}))
	if errors.Is(err, errPassCutShort) {
		t.Fatalf("FlushAll stopped short: %v", err)
	}
	if !reached["zzz-later"] || n != 1 {
		t.Fatalf("reached=%v delivered=%d; want the later session delivered", reached, n)
	}
}

// TestRetirementStillRunsPastADisabledAgent a sweep that met a disabled agent
// still completed its walk, so retirement runs: a backlog that can never be
// delivered must not be kept from ageing out.
func TestRetirementStillRunsPastADisabledAgent(t *testing.T) {
	t.Setenv(devconfig.EnvHaltDir, t.TempDir())
	e := NewEngine(t.TempDir())
	var logged strings.Builder
	e.Log = func(format string, args ...any) { fmt.Fprintf(&logged, format+"\n", args...) }
	if err := e.Spool.Append(client.DevEvent{EventID: "e1", EventType: client.EventToolCall, SessionID: "sess-disabled"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.FlushOrSweep(context.Background(), "", emitFunc(func(context.Context, client.DevEvent) (client.Evaluation, error) {
		return client.Evaluation{}, agentInactive()
	})); errors.Is(err, errPassCutShort) {
		t.Fatalf("the sweep ended early: %v", err)
	}
	if strings.Contains(logged.String(), "skipping retirement") {
		t.Fatalf("retirement was skipped after a disabled agent:\n%s", logged.String())
	}
}

// TestADisabledAgentDeniesWithItsOwnReason the denial a developer sees names
// the disabled agent and the remedy, instead of the generic "no governance
// decision" sentence that reads as an outage; it writes no latch; and the gate
// verdict in the trace carries the failure class.
func TestADisabledAgentDeniesWithItsOwnReason(t *testing.T) {
	isolateConfig(t)
	t.Setenv(devconfig.EnvApprovalHold, "50")
	t.Setenv(devconfig.EnvEnforcementFile, t.TempDir()+"/enforcements.jsonl")
	haltDir := t.TempDir()
	t.Setenv(devconfig.EnvHaltDir, haltDir)
	isolateMarkers(t)
	defer devconfig.Pin()()
	traceDir := t.TempDir()
	restore := trace.SetDefault(&trace.Writer{Dir: traceDir})
	defer restore()

	// Record is wired the way every adapter wires it: the applied decision
	// goes to RecordEnforcement, which writes the gate.verdict trace record.
	var recorded decision.Decision
	var applied ApplyResult
	gate := EnforceGate{
		Contract: testContract{approval: "ask"},
		Evaluator: Evaluator{
			Ceiling:    provider.HookCeiling{Gating: 30 * time.Second},
			MaxTimeout: 4 * time.Second,
			NewClient: func(*log.Logger) (Governor, error) {
				return retryGovernor{err: agentInactive()}, nil
			},
		},
		Record: func(dec decision.Decision, res ApplyResult) {
			recorded, applied = dec, res
			RecordEnforcement(discard(), "sess-disabled", "shell", dec, res)
		},
		SpoolObserve:     func() {},
		SpoolObserveHead: func() {},
	}
	res := gate.Run(context.Background(), discard(), &bytes.Buffer{}, shellTarget{})
	if res.Decision != DecisionDeny || applied.Decision != DecisionDeny || !applied.Emitted {
		t.Fatalf("decision = %v, applied = %+v; want a rendered deny", res.Decision, applied)
	}
	// The reason every real OutputContract renders verbatim.
	reason := recorded.Evaluation.Reason
	for _, want := range []string{"OpenBox agent is disabled", "Developer role", "openbox doctor"} {
		if !strings.Contains(reason, want) {
			t.Errorf("the denial reason lacks %q: %q", want, reason)
		}
	}
	if strings.Contains(reason, "no governance decision could be obtained") {
		t.Errorf("the denial reads as an outage: %q", reason)
	}
	if entries, _ := os.ReadDir(haltDir); len(entries) != 0 {
		t.Errorf("a disabled agent wrote a halt latch: %v", entries)
	}

	// A requeued record writes no delivery.failed finding by design, so the
	// gate verdict is the record that carries the class.
	var gateVerdicts, withClass int
	_ = filepath.WalkDir(traceDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, _ := os.ReadFile(p)
		for _, line := range strings.Split(string(raw), "\n") {
			var rec trace.Record
			if json.Unmarshal([]byte(line), &rec) != nil || rec.Stage != trace.StageGateVerdict {
				continue
			}
			gateVerdicts++
			if rec.Detail["failure_class"] == client.ClassAgentInactive {
				withClass++
			}
		}
		return nil
	})
	if gateVerdicts == 0 || withClass == 0 {
		t.Fatalf("gate verdicts in the trace = %d, with failure_class agent_inactive = %d; want the class recorded", gateVerdicts, withClass)
	}
}

// TestADisabledAgentClassIsCarriedOnTheDecision runWith drops the error, so
// the class has to ride on the fail-open decision for the denial to name it.
func TestADisabledAgentClassIsCarriedOnTheDecision(t *testing.T) {
	t.Setenv(devconfig.EnvHaltDir, t.TempDir())
	var got EscalationOutcome = -1
	dec := Evaluator{OnOutcome: func(o EscalationOutcome) { got = o }}.runWith(context.Background(), nopLogger(),
		client.DevEvent{EventID: "e", EventType: client.EventToolCall, SessionID: "s"}, retryGovernor{err: agentInactive()})
	if dec.Class != client.ClassAgentInactive || !dec.FailOpen {
		t.Fatalf("decision = %+v, want a fail-open decision carrying %q", dec, client.ClassAgentInactive)
	}
	if got != EscalationUnanswered {
		t.Fatalf("outcome = %v, want EscalationUnanswered (requeued, not ledgered)", got)
	}
	reason := ApplyFailurePolicy(dec, FailClosed).Evaluation.Reason
	if !strings.Contains(reason, "OpenBox agent is disabled") {
		t.Fatalf("fail-closed reason = %q", reason)
	}
}

// TestADisabledAgentWithACachedTokenGetsTheDisabledDenial end to end through
// a real client: the cached token's 401, the cold retry's 403 agent_inactive,
// and the gate's denial naming the disabled agent rather than the generic
// "no governance decision" sentence.
func TestADisabledAgentWithACachedTokenGetsTheDisabledDenial(t *testing.T) {
	t.Setenv(devconfig.EnvHaltDir, t.TempDir())
	fc := fakecore.New(t, fakecore.Script{})
	zero := 0
	cl, err := client.New(client.Config{
		BaseURL:            fc.URL(),
		APIKey:             fakecore.APIKey(),
		WorkloadPrivateKey: fakecore.WorkloadPrivateKey(),
		TokenCachePath:     filepath.Join(t.TempDir(), "workload-token.json"),
		MaxRetries:         &zero,
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := client.DevEvent{SchemaVersion: client.SchemaVersion, EventID: "e-cached", EventType: client.EventToolCall,
		SessionID: "sess-cached", DeveloperDID: "did:aip:dev", Timestamp: "2026-11-03T00:00:00Z"}
	if _, err := cl.Emit(context.Background(), ev); err != nil {
		t.Fatalf("first Emit: %v", err)
	}
	fc.Revoke()
	fc.SetBootstrapFailure(http.StatusForbidden, client.ClassAgentInactive)

	ev.EventID = "e-cached-2"
	dec := Evaluator{}.runWith(context.Background(), nopLogger(), ev, cl)
	if dec.Class != client.ClassAgentInactive {
		t.Fatalf("decision class = %q, want %q", dec.Class, client.ClassAgentInactive)
	}
	if reason := ApplyFailurePolicy(dec, FailClosed).Evaluation.Reason; !strings.Contains(reason, "OpenBox agent is disabled") {
		t.Fatalf("denial reason = %q, want the disabled-agent sentence", reason)
	}
}
