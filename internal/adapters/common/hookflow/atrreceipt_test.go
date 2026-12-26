package hookflow

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type atrReceiptTarget struct {
	shellTarget
	input json.RawMessage
}

func (t atrReceiptTarget) ToolInput() json.RawMessage { return t.input }

func TestCatalystATRReceiptFollowsNativeDispatch(t *testing.T) {
	for _, tc := range []struct {
		name, final                     string
		consent, orgBlock, writeFailure bool
	}{
		{"approved", "allowed_once", true, false, false},
		{"organization_refuses", "blocked", true, true, false},
		{"no_answer", "blocked", false, false, false},
		{"final_write_fails", "unavailable", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, dir, root := safetyHome(t, devconfig.ModeCloud)
			useRuntimeATRCases(t)
			traceDir := t.TempDir()
			t.Cleanup(trace.SetDefault(&trace.Writer{Dir: traceDir, Proc: "hook"}))
			t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
			managed := filepath.Join(t.TempDir(), "managed.json")
			if err := os.WriteFile(managed, []byte(settingstest.WithLockedAtBlock(t, `{"local_constraints":{"enabled":true,"autonomous_judging":false},"locked":["local_constraints"]}`, append(threatChecks, builtin.CheckOrgBlockList)...)), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv(devconfig.EnvManagedConfig, managed)
			t.Setenv(devconfig.EnvTier2, "1")
			isolateMarkers(t)
			forbidSystemPrompt(t)
			const private = "synthetic-private-receipt-text"
			read := func() []store.Record {
				t.Helper()
				recs, err := store.ReadAll(dir, time.Time{})
				if err != nil {
					t.Fatal(err)
				}
				return recs
			}
			target := atrReceiptTarget{input: bashInput("echo color-code-violet " + private)}
			var output bytes.Buffer
			// invoke runs one PreToolUse hook up to the native flush.
			invoke := func(dst io.Writer, invocation string) (*CatalystReview, *[]map[string]any, func()) {
				t.Helper()
				stdout, _, finish := WithSessionWarnings(dst, discard(), "PreToolUse", "claude-code", "sess-1", true)
				in := toolCall(root, "Bash", target.ToolInput())
				in.SessionRef = target.SessionID()
				in.DeferCatalystVerdict = true
				in.Activity = TraceActivity{InvocationID: invocation, SessionID: in.SessionRef, Provider: in.Provider, ContentPrivate: true}
				before := len(read())
				checked := SafetyGate(t.Context(), discard(), stdout, in)
				if checked.CatalystSecurity == nil || checked.CatalystSecurity.Final != "DENY" || checked.Outcome != nil || len(read()) != before {
					t.Fatalf("initial security %+v, outcome %+v, records %+v", checked.CatalystSecurity, checked.Outcome, read())
				}
				observed := &[]map[string]any{}
				checked.CatalystSecurity.OnATRReceipt(func(outcome map[string]any) { *observed = append(*observed, outcome) })
				perCall := PerCallInput{Contract: denyContract{}, Scope: testScope(t, in.SessionRef, root), Cwd: root, Tool: in.Tool, Input: in.Input, ToolUseID: in.ToolUseID, Activity: in.Activity}
				review := ReviewCatalystAttempt(t.Context(), stdout, discard(), perCall, checked.CatalystSecurity)
				if review != nil {
					verdict := client.VerdictAllow
					if tc.orgBlock {
						verdict = client.VerdictBlock
					}
					gov := &orgGovernor{answers: []client.Evaluation{{Verdict: verdict, Reason: "independent organization decision"}}}
					g := EnforceGate{Contract: denyContract{}, Evaluator: Evaluator{Ceiling: provider.HookCeiling{Gating: 30 * time.Second}, MaxTimeout: 4 * time.Second, NewClient: func(*log.Logger) (Governor, error) { return gov, nil }}, Record: func(decision.Decision, ApplyResult) {}}
					got := g.RunReviewed(t.Context(), discard(), stdout, target, review)
					if got.Refused != tc.orgBlock || len(gov.events) != 1 {
						t.Fatalf("final gate %+v, org calls %d", got, len(gov.events))
					}
				}
				if len(read()) != before || len(*observed) != 0 {
					t.Fatalf("receipt recorded before native flush: %+v", read())
				}
				return review, observed, finish
			}
			// The first hold only gives a correction. The next one is asked in
			// chat, and its receipt records the block.
			if review, _, finish := invoke(io.Discard, "correction-hook"); review != nil {
				t.Fatal("the first attempt was released")
			} else {
				finish()
			}
			review, observed, finish := invoke(&output, "receipt-hook")
			if review != nil {
				t.Fatal("the held action ran before an answer")
			}
			finish()
			// The finding names the hook run its refusal is traced under.
			if recs := read(); len(recs) == 0 || recs[len(recs)-1].InvocationID != "receipt-hook" {
				t.Fatalf("finding does not name its hook run: %+v", recs)
			}
			label := askedLabel(t, output.String())
			passes := 2 // the correction and the question
			if tc.consent {
				if consumed, line := replyInChat(t, testScope(t, target.SessionID(), root), label+": Allow once"); !consumed || strings.Contains(line, private) {
					t.Fatalf("answer = %v, %s", consumed, line)
				}
				var dst io.Writer = &output
				if tc.writeFailure {
					dst = failedReceiptWriter{}
				}
				review, observed, finish = invoke(dst, "receipt-retry")
				if review == nil {
					t.Fatalf("the answered retry was held again: %s", output.String())
				}
				passes = 3
				func() {
					defer func() {
						if v := recover(); v != nil {
							if _, ok := v.(Fault); !tc.writeFailure || !ok {
								panic(v)
							}
						} else if tc.writeFailure {
							t.Error("native write failure did not fault")
						}
					}()
					finish()
				}()
			}
			recs := read()
			last := recs[len(recs)-1]
			if len(recs) != passes || last.Safety["rule_id"] != runtimeDenyRule || last.Safety["outcome"] != tc.final || recs[0].Safety["outcome"] != "blocked" {
				t.Fatalf("final receipts %+v, want %s", recs, tc.final)
			}
			if len(*observed) != 1 || (*observed)[0]["outcome"] != tc.final || (*observed)[0]["finding_id"] != last.Safety["finding_id"] {
				t.Fatalf("parent observation %+v", *observed)
			}
			rows, _, err := trace.Read(traceDir, func(row trace.Record) bool { return row.Stage == "safety.atr.verdict" })
			if err != nil || len(rows) != passes || rows[0].Outcome != "DENY" {
				t.Fatalf("first-pass ATR trace %+v, %v", rows, err)
			}
			if tc.orgBlock && !strings.Contains(output.String(), "independent organization decision") {
				t.Fatalf("organization refusal missing from native wire: %s", output.String())
			}
			b, err := json.Marshal(recs)
			if err != nil || strings.Contains(string(b), private) || strings.Contains(output.String(), private) {
				t.Fatalf("privacy failure: records %s, wire %s: %v", b, output.String(), err)
			}
		})
	}
}

type failedReceiptWriter struct{}

func (failedReceiptWriter) Write([]byte) (int, error) {
	return 0, errors.New("fixture native write failed")
}
