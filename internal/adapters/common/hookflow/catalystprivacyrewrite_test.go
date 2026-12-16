package hookflow

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

// A scope skip still binds the reviewed input. Distinguish a held rewrite
// from an independent credential denial or a failed local evaluation.
func TestCatalystPrivateWriteDispatch(t *testing.T) {
	exact, transfer := baselineRules()
	for _, tc := range []struct {
		name  string
		rules []orgconstraints.Rule
	}{
		{"none", nil}, {"exact", exact}, {"transfer", []orgconstraints.Rule{transfer}}, {"all", append(exact, transfer)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, root := safetyHome(t, devconfig.ModeStandalone)
			marker := rand.Text()[:24]
			content := "stripe_key: sk_" + "live_" + marker + "\n"
			input := toolCall(root, "Write", perCallFixture{root: root}.edit(t, "config/prod.yaml", content))
			input.DeferCatalystVerdict, input.Personal = true, true
			safety, reply := runSafetyResult(t, input)
			if !safety.Private || safety.Denied || safety.CatalystSecurity == nil || reply != "" {
				t.Fatal("expected deferred private evidence")
			}
			in := PerCallInput{
				Contract: rewriteContract{}, Scope: testScope(t, input.SessionRef, root), Cwd: root,
				Tool: input.Tool, Input: input.Input, Activity: TraceActivity{ContentPrivate: safety.Private},
				AutonomousRules: func() (string, []orgconstraints.Rule, error) { return root, tc.rules, nil },
			}
			var out bytes.Buffer
			r := ReviewCatalystAttempt(t.Context(), &out, discard(), in, safety.CatalystSecurity)
			if r == nil || out.Len() != 0 || !r.validate(t.Context(), nil) {
				t.Fatal("original input did not pass review and revalidation")
			}
			local := NewDecider().Decide(t.Context(), decision.DecisionRequest{
				EventType: client.EventToolCall, Tool: client.Tool{Name: "Write", Kind: client.ToolFile},
				Content: &client.Content{FileText: content},
			})
			dec := EvaluationDecision(client.Evaluation{Verdict: client.VerdictAllow})
			dec.RedactedContent, dec.RedactionCategories = local.RedactedContent, local.RedactionCategories
			updated := ApplyInputRedaction(dec, true, in.Input, in.Contract.ContentFieldKeys())
			if len(updated) == 0 || strings.Contains(string(updated), marker) {
				t.Fatal("expected a credential-free rewrite")
			}
			g := EnforceGate{Contract: in.Contract, catalyst: r, ValidateProceed: r.validate}
			final := g.validateProceed(t.Context(), dec, true, in.Input)
			res := ApplyDecision(&out, final, true, in.Input, in.Contract)
			var wire struct {
				Output struct {
					Updated  json.RawMessage `json:"updatedInput"`
					Decision string          `json:"permissionDecision"`
					Reason   string          `json:"permissionDecisionReason"`
				} `json:"hookSpecificOutput"`
			}
			if res.WriteState != "complete" || strings.Contains(out.String(), marker) || json.Unmarshal(out.Bytes(), &wire) != nil {
				t.Fatal("expected a complete credential-free hook response")
			}
			if len(tc.rules) == 0 {
				if final.Evaluation.Verdict != client.VerdictAllow || wire.Output.Decision != "" || !jsonEqual(wire.Output.Updated, updated) {
					t.Fatal("ungoverned rewrite blocked")
				}
			} else if final.Evaluation.Verdict != client.VerdictBlock || !strings.Contains(wire.Output.Reason, "Redaction changed the reviewed input") ||
				strings.Contains(wire.Output.Reason, "unavailable") ||
				wire.Output.Decision != DecisionDeny || len(wire.Output.Updated) != 0 {
				t.Fatal("expected final input binding refusal")
			}
		})
	}
}
