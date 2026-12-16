package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type personalWarnTestContract struct{}

func (personalWarnTestContract) ApprovalDecision() string   { return DecisionDeny }
func (personalWarnTestContract) ContentFieldKeys() []string { return nil }
func (personalWarnTestContract) Render(decision, reason string, _ json.RawMessage) ([]byte, string) {
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"permissionDecision": decision, "permissionDecisionReason": reason,
	}})
	return b, decision
}

type personalWarnFixture struct {
	t        *testing.T
	scope    constraints.Scope
	traceDir string
}

func personalWarnFixtureFor(t *testing.T) personalWarnFixture {
	goalEnv(t, true)
	return personalWarnFixture{t, testScope(t, "warn-native", t.TempDir()), withTraceDir(t)}
}

func (f personalWarnFixture) call(nativeID, thread string) (context.Context, *PersonalWarn, TraceActivity) {
	a := NewTraceActivity(f.scope.Provider, "PreToolUse").WithScope(f.scope)
	a.Correlation = trace.Correlation{ToolCallID: nativeID, ThreadID: thread, TurnID: "turn"}
	ctx, p := WithPersonalWarn(f.t.Context(), f.scope, f.scope.Checkout, "", "default")
	return ctx, p, a
}

func (f personalWarnFixture) action(nativeID, command, revision string) (held bool, ref string) {
	ctx, p, a := f.call(nativeID, "thread")
	for _, rule := range []string{"rule_one", "rule_two"} {
		personalWarnFindingFor(ctx, a, a.decisionFindingRef("rule", rule, revision), "rule", rule, revision)
	}
	raw, _ := json.Marshal(map[string]string{"command": command})
	var wire bytes.Buffer
	_, held = p.apply(ctx, discard(), a.ObserveDecisionOutput(&wire), personalWarnTestContract{}, a, "Bash", raw)
	match := personalWarnTestRef.FindStringSubmatch(wire.String())
	if len(match) == 2 {
		return held, match[1]
	}
	return held, ""
}

var personalWarnTestRef = regexp.MustCompile(`warn-decision (F-[a-f0-9]{24})`)

func (f personalWarnFixture) answer(ref, choice, reason, thread string, withheld bool) string {
	ctx, p, a := f.call("decision-"+ref, thread)
	command := "openbox session warn-decision " + ref + " " + choice + " '" + reason + "'"
	raw, _ := json.Marshal(map[string]string{"command": command})
	var wire bytes.Buffer
	redactor := func(v string) string { return strings.ReplaceAll(v, "synthetic", "[redacted]") }
	if !p.RouteResponse(ctx, discard(), &wire, personalWarnTestContract{}, a, "Bash", raw, redactor, withheld) {
		f.t.Fatalf("response was not intercepted: %v", wire.String())
	}
	if strings.TrimSpace(reason) != "" && strings.Contains(wire.String(), reason) {
		f.t.Fatal("the refusal echoed the explanation")
	}
	return wire.String()
}

func TestPersonalWarnRequiresNewDecisionAfterOneAtomicRetry(t *testing.T) {
	f := personalWarnFixtureFor(t)
	t.Setenv(devconfig.EnvContentCapture, "true")
	const cmd = "echo original"
	held, ref := f.action("original", cmd, "revision-a")
	if !held || ref == "" {
		t.Fatal("warning did not hold")
	}
	held, fresh := f.action("silent-retry", cmd, "revision-a")
	if !held || fresh == ref {
		t.Fatal("silence did not require a fresh decision")
	}
	if got := f.answer(ref, personalProceed, "synthetic old response", "thread", false); !strings.Contains(got, "rejected") {
		t.Fatalf("superseded warning was answered: %s", got)
	}
	if got := f.answer(fresh, personalProceed, "synthetic reason", "thread", false); !strings.Contains(got, "recorded Proceed once") {
		t.Fatalf("valid response did not succeed: %s", got)
	}
	var wg sync.WaitGroup
	results := make(chan bool, 2)
	for _, id := range []string{"retry-one", "retry-two"} {
		wg.Go(func() {
			held, _ := f.action(id, cmd, "revision-a")
			results <- held
		})
	}
	wg.Wait()
	close(results)
	holds := 0
	for held := range results {
		if held {
			holds++
		}
	}
	if holds != 1 {
		t.Fatalf("concurrent retries held %d actions, want one", holds)
	}
	if held, ref := f.action("third-retry", cmd, "revision-a"); !held || ref == "" {
		t.Fatal("repeated retry should require a new decision")
	}
	rows, _, err := trace.Read(f.traceDir, func(r trace.Record) bool {
		return r.Stage == trace.StageDecisionRetry || r.Stage == trace.StageDecisionResponse
	})
	if err != nil || len(rows) != 4 {
		t.Fatalf("retry and response for two findings: %+v %v", rows, err)
	}
	for _, row := range rows {
		data, _ := json.Marshal(row)
		if strings.Contains(string(data), "synthetic") {
			t.Fatalf("raw explanation in trace: %s", data)
		}
		switch row.Stage {
		case trace.StageDecisionResponse:
			if row.Outcome != "agent_proceed_once" || !strings.Contains(string(data), "[redacted] reason") {
				t.Fatalf("recorded response: %s", data)
			}
		case trace.StageDecisionRetry:
			if !strings.HasPrefix(row.Correlation.ToolCallID, "retry-") || row.Outcome != "admitted" {
				t.Fatalf("retry attribution: %s", data)
			}
		}
	}
}

func TestPersonalWarnRejectsStopExpiryChangesAndUnknownIdentity(t *testing.T) {
	for _, name := range []string{"stop", "expired", "changed_input", "changed_rule", "wrong_thread", "blank_reason", "missing_native_id"} {
		t.Run(name, func(t *testing.T) {
			f := personalWarnFixtureFor(t)
			t.Setenv(devconfig.EnvContentCapture, "false")
			held, ref := f.action("original", "echo original", "revision-a")
			if !held || ref == "" {
				t.Fatal("warning did not hold")
			}
			cmd, revision, next := "echo original", "revision-a", "retry"
			switch name {
			case "stop":
				f.answer(ref, personalStop, "reason stays private", "thread", false)
			case "wrong_thread":
				f.answer(ref, personalProceed, "reason stays private", "other-thread", false)
			case "blank_reason":
				f.answer(ref, personalProceed, " ", "thread", false)
			case "expired":
				_, err := constraints.Update(f.scope, func(s *constraints.State) error {
					s.PersonalWarn[0].Expires = time.Now().Add(-time.Second)
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				f.answer(ref, personalProceed, "reason stays private", "thread", false)
			default:
				f.answer(ref, personalProceed, "reason stays private", "thread", false)
				switch name {
				case "changed_input":
					cmd = "echo changed"
				case "changed_rule":
					revision = "revision-b"
				case "missing_native_id":
					next = ""
				}
			}
			if held, _ := f.action(next, cmd, revision); !held {
				t.Fatal("attempt did not hold")
			}
			rows, _, err := trace.Read(f.traceDir, nil)
			data, _ := json.Marshal(rows)
			if err != nil || strings.Contains(string(data), "reason stays private") {
				t.Fatalf("private explanation in trace: %s, %v", data, err)
			}
		})
	}
}

func TestPersonalWarnInterveningUnwarnedActionInvalidatesPermission(t *testing.T) {
	f := personalWarnFixtureFor(t)
	const cmd = "echo original"
	_, ref := f.action("original", cmd, "revision-a")
	if got := f.answer(ref, personalProceed, "matching context", "thread", false); !strings.Contains(got, "recorded Proceed once") {
		t.Fatalf("initial answer: %s", got)
	}
	ctx, p, a := f.call("unrelated", "thread")
	var wire bytes.Buffer
	if _, held := p.apply(ctx, discard(), &wire, personalWarnTestContract{}, a, "Bash", json.RawMessage(`{"command":"echo unrelated"}`)); held {
		t.Fatal("unwarned intervening action was held")
	}
	if held, ref := f.action("retry", cmd, "revision-a"); !held || ref == "" {
		t.Fatal("earlier permission survived an intervening action")
	}
}

type failedPersonalWarnWriter struct{}

func (failedPersonalWarnWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestPersonalWarnFailedResponseDeliveryDoesNotAuthorizeRetry(t *testing.T) {
	f := personalWarnFixtureFor(t)
	const cmd = "echo original"
	_, ref := f.action("original", cmd, "revision-a")
	ctx, p, a := f.call("answer", "thread")
	raw, _ := json.Marshal(map[string]string{"command": "openbox session warn-decision " + ref + " proceed-once 'matching context'"})
	func() {
		defer func() {
			if _, fault := recover().(Fault); !fault {
				t.Error("broken native refusal did not raise a hook fault")
			}
		}()
		p.RouteResponse(ctx, discard(), failedPersonalWarnWriter{}, personalWarnTestContract{}, a, "Bash", raw, nil, false)
	}()
	if held, _ := f.action("retry", cmd, "revision-a"); !held {
		t.Fatal("failed refusal delivery still authorized the action")
	}
}

func TestCatalystBufferedResponseMustReachNativeWriterBeforeAuthorization(t *testing.T) {
	for _, tc := range []struct {
		name   string
		writer io.Writer
	}{
		{"closed", failedPersonalWarnWriter{}},
		{"partial", timelineShortWriter{}},
		{"delivered", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := tc.writer == nil
			f := personalWarnFixtureFor(t)
			input := json.RawMessage(`{"command":"echo original"}`)
			attempt := func(id string) (bool, string) {
				ctx, p, a := f.call(id, "thread")
				p.catalyst = true
				p.findings = []personalWarnFinding{{a.decisionFindingRef("rule", "r", ""), "rule", "r", "v1"}}
				var out bytes.Buffer
				_, held := p.apply(ctx, discard(), &out, personalWarnTestContract{}, a, "Bash", input)
				m := catalystHoldRef.FindStringSubmatch(out.String())
				if len(m) == 2 {
					return held, m[1]
				}
				return held, ""
			}
			held, ref := attempt("original")
			if !held || ref == "" {
				t.Fatal("Missing Catalyst hold")
			}
			ctx, p, a := f.call("choice", "thread")
			p.catalyst = true
			var wire bytes.Buffer
			dst := tc.writer
			if writes {
				dst = &wire
			}
			w, _, finish := WithSessionWarnings(dst, discard(), "PreToolUse", "claude-code", "thread", true)
			raw, _ := json.Marshal(map[string]string{"command": ": catalyst-review " + ref + " proceed-once 'reviewed'"})
			func() {
				defer func() {
					if _, fault := recover().(Fault); fault == writes {
						t.Error("unexpected result delivering required ACK")
					}
				}()
				p.RouteResponse(ctx, discard(), w, personalWarnTestContract{}, a, "Bash", raw, nil, false)
			}()
			if writes {
				before := wire.String()
				finish()
				if !strings.Contains(before, "recorded Proceed once") || wire.String() != before {
					t.Fatal("ACK did not reach the native writer exactly once")
				}
			}
			if held, _ := attempt("retry"); held == writes {
				t.Fatal("grant disagreed with actual native ACK delivery")
			}
		})
	}
}

func TestPersonalWarnResponseDoesNotInterceptUnrelatedToolOrCompoundCommand(t *testing.T) {
	f := personalWarnFixtureFor(t)
	_, ref := f.action("original", "echo original", "revision-a")
	action := "openbox session warn-decision " + ref + " proceed-once 'matching context'"
	ctx, p, a := f.call("answer", "thread")
	var wire bytes.Buffer
	for _, input := range []struct{ tool, command string }{
		{"Read", action},
		{"Bash", "printf '%s' hi"},
		{"Bash", action + " && printf '%s' independent"},
		{"Bash", action + " > output-file"},
	} {
		raw, _ := json.Marshal(map[string]string{"command": input.command})
		if p.RouteResponse(ctx, discard(), &wire, personalWarnTestContract{}, a, input.tool, raw, nil, false) {
			t.Fatalf("unrelated invocation consumed: %#v", input)
		}
	}
	if wire.Len() != 0 {
		t.Fatalf("unrelated invocation emitted a response: %s", &wire)
	}
}

func TestPersonalWarnCannotReplaceARequiredHumanApproval(t *testing.T) {
	for name, eval := range map[string]client.Evaluation{
		"unknown": {Verdict: client.VerdictRequireApproval},
		"unavailable": {
			Verdict: client.VerdictRequireApproval, Approval: &client.ApprovalRoute{Approver: "self"},
			ConstraintDecision: &client.ConstraintDecision{Unresolved: []client.ConstraintFinding{{Result: "unavailable", Approver: "self"}}},
		},
		"advisory explicit human": {
			Verdict:            client.VerdictAllow,
			ConstraintDecision: &client.ConstraintDecision{Advisory: []client.ConstraintFinding{{Result: "unavailable", Approver: "admin"}}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := personalWarnFixtureFor(t)
			var reply bytes.Buffer
			g := EnforceGate{Contract: personalWarnTestContract{}}
			target := localEdit{root: f.scope.Checkout, rel: "x.txt"}
			res, held := g.applyPersonalApproval(discard(), &reply, target, EvaluationDecision(eval), false)
			if !held || !res.Refused || strings.Contains(reply.String(), "warn-decision") {
				t.Fatalf("human approval became agent authorization: %+v %s", res, &reply)
			}
		})
	}
}

func TestPersonalWarnCannotPassInterveningActionWithoutInvalidating(t *testing.T) {
	f := personalWarnFixtureFor(t)
	const cmd = "echo original"
	_, ref := f.action("original", cmd, "revision-a")
	f.answer(ref, personalProceed, "reason", "thread", false)
	ctx, p, a := f.call("unrelated", "thread")
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	var wire bytes.Buffer
	raw := json.RawMessage(`{"command":"echo unrelated"}`)
	if res, held := p.apply(ctx, discard(), &wire, personalWarnTestContract{}, a, "Bash", raw); !held || !res.Refused {
		t.Fatalf("an uncleared decision window let the intervening action run: %s", &wire)
	}
}

func TestPersonalWarnReasonNeverReachesRawHookTrace(t *testing.T) {
	f := personalWarnFixtureFor(t)
	t.Setenv(devconfig.EnvContentCapture, "true")
	raw := []byte(`{"tool_input":{"command":"openbox session warn\u002ddecision F-012345678901234567890123 stop 'a private justification'"}}`)
	TraceHookIn("claude-code", "PreToolUse", f.scope.SessionID, raw, nil)
	persisted := readTraceFiles(t, f.traceDir)
	if strings.Contains(persisted, "private justification") || !strings.Contains(persisted, `"omitted":true`) {
		t.Fatalf("typed response appeared in debug trace: %s", persisted)
	}
}
