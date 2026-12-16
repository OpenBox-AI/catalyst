package hookflow

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

func transferFixture(t *testing.T) PerCallInput {
	t.Helper()
	f := newClassFixture(t, "Review the transfer.")
	r := f.rule
	r.Trigger = json.RawMessage(`{"paths":["**"],"selector":{"version":2,"server":"sandbox","operation":"transfer_funds","review_above_pence":100000}}`)
	now := time.Now()
	binding := constraints.TextHash("fixture")
	evidence, err := checkinput.NewTransferEvidence(binding, "source", "v1", now.Add(-time.Hour), now.Add(-time.Minute), now.Add(time.Hour), map[string]string{"12345678": "Alex"})
	if err != nil {
		t.Fatal(err)
	}
	return PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "mcp__sandbox__transfer_funds", ToolUseID: "original", MCP: &constraints.MCPInvocation{Verified: true, Server: "sandbox", Operation: "transfer_funds", BindingDigest: binding}, Input: json.RawMessage(`{"account":"12345678","name":"Alex","amount_pence":100001,"reference":"invoice"}`), Rules: []orgconstraints.Rule{r}, ruleCheckout: f.root, TransferEvidence: evidence, transferRequest: newTransferRequest("original", "retry")}
}

func TestTransferReviewOnce(t *testing.T) {
	in := transferFixture(t)
	c := approvalsigtest.Confirmed(t, false)
	review := func(i PerCallInput) *CatalystReview {
		var out bytes.Buffer
		r := ReviewCatalystAttempt(t.Context(), &out, discard(), i, &RuntimeATRDecision{Final: "ALLOW"})
		if strings.Contains(out.String(), "invoice") || strings.Contains(out.String(), "12345678") {
			t.Fatal("private details escaped")
		}
		return r
	}
	if review(in) != nil || len(c.Seen()) != 1 {
		t.Fatalf("hold confirmations %v", c.Seen())
	}
	if !strings.Contains(c.Seen()[0], "class-rule") || !strings.Contains(c.Seen()[0], "amount exceeds the rule threshold") || !strings.Contains(c.Seen()[0], "GBP 1000.01") || strings.Contains(c.Seen()[0], "12345678") {
		t.Fatalf("unsafe summary %v", c.Seen())
	}
	in.ToolUseID = "retry"
	a, b := review(in), review(in)
	if a == nil || b == nil {
		t.Fatal("bound retry did not reach gate")
	}
	results := make(chan bool, 2)
	for _, r := range []*CatalystReview{a, b} {
		go func() { results <- r.validate(t.Context(), nil) }()
	}
	if (<-results) == (<-results) || review(in) != nil {
		t.Fatal("expected one consumer and no replay")
	}
}

func TestTransferReviewRefusesChanges(t *testing.T) {
	for _, mode := range []string{"declined", "stale", "changed", "amount", "recipient", "account", "provider", "session", "checkout", "revision", "signature", "request", "policy", "cancel", "missing", "unbound", "wrong retry"} {
		t.Run(mode, func(t *testing.T) {
			in := transferFixture(t)
			c := approvalsigtest.Confirmed(t, mode == "declined")
			if mode == "missing" {
				in.TransferEvidence = nil
			}
			if mode == "unbound" {
				in.transferRequest = nil
			}
			review := func() *CatalystReview {
				return ReviewCatalystAttempt(t.Context(), new(bytes.Buffer), discard(), in, &RuntimeATRDecision{Final: "ALLOW"})
			}
			if review() != nil {
				t.Fatal("original dispatched")
			}
			in.ToolUseID = "retry"
			switch mode {
			case "stale":
				now := time.Now()
				in.TransferEvidence, _ = checkinput.NewTransferEvidence(in.MCP.BindingDigest, "source", "v2", now.Add(-time.Hour), now.Add(-time.Minute), now.Add(time.Hour), map[string]string{"12345678": "Alex"})
			case "amount":
				in.Input = bytes.ReplaceAll(in.Input, []byte("100001"), []byte("100002"))
			case "recipient":
				in.Input = bytes.ReplaceAll(in.Input, []byte("Alex"), []byte("Dana"))
			case "account":
				in.Input = bytes.ReplaceAll(in.Input, []byte("12345678"), []byte("87654321"))
			case "provider":
				if in.Scope.Provider == "muse" {
					in.Scope.Provider = "codex"
				} else {
					in.Scope.Provider = "muse"
				}
			case "session":
				in.Scope.SessionID = "different"
			case "checkout":
				in.Scope.Checkout = t.TempDir()
			case "revision":
				in.Rules[0].RuleRevisionUID = "updated"
			case "changed":
				in.Input = bytes.ReplaceAll(in.Input, []byte("invoice"), []byte("another"))
			case "signature":
				_, err := constraints.Update(in.Scope, func(s *constraints.State) error { s.TransferReview.Signature = "bad"; return nil })
				if err != nil {
					t.Fatal(err)
				}
			case "request":
				in.transferRequest = newTransferRequest("original", "retry")
			case "wrong retry":
				in.ToolUseID = "other"
			case "policy", "cancel":
				r := review()
				if r == nil {
					t.Fatal("missing candidate")
				}
				if mode == "policy" {
					in.MCP.BindingDigest = "other"
				} else {
					in.transferRequest.cancel()
				}
				if r.validate(t.Context(), nil) {
					t.Fatal("invalidated approval dispatched")
				}
				return
			case "unbound", "missing":
				if len(c.Seen()) != 0 {
					t.Fatal("unverified confirmation")
				}
			}
			if r := review(); r != nil && r.validate(t.Context(), nil) {
				t.Fatal("invalid retry dispatched")
			}
		})
	}
}

func TestTransferReviewNeedsMatchingReceiverEvidence(t *testing.T) {
	t.Run("without clear", func(t *testing.T) {
		checkTransferReconciliation(t, transferFixture(t), false)
	})
	for _, provider := range []string{"claude-code", "codex", "muse"} {
		t.Run(provider, func(t *testing.T) {
			in := transferFixture(t)
			in.Scope.Provider = provider
			checkTransferReconciliation(t, in, true)
		})
	}
}

func checkTransferReconciliation(t *testing.T, in PerCallInput, clearSession bool) {
	approvalsigtest.Confirmed(t, false)
	review := func() *CatalystReview {
		return ReviewCatalystAttempt(t.Context(), new(bytes.Buffer), discard(), in, &RuntimeATRDecision{Final: "ALLOW"})
	}
	if review() != nil {
		t.Fatal("original dispatched")
	}
	in.ToolUseID = "retry"
	candidate := review()
	if candidate == nil || !candidate.validate(t.Context(), nil) {
		t.Fatal("no authorized retry")
	}
	status := func(want string) {
		t.Helper()
		s, err := constraints.Load(in.Scope)
		if err != nil || s.TransferReview == nil || s.TransferReview.Status != want {
			t.Fatalf("expected %s, load error %v", want, err)
		}
	}
	status("consumed")
	if clearSession {
		constraints.Adopt(in.Scope, time.Now())
		status("consumed")
		if review() != nil {
			t.Fatal("consumed transfer was retried after clear")
		}
	}
	if in.transferRequest.reconcile(t.Context(), "retry", "wrong receiver evidence") {
		t.Fatal("wrong receiver evidence completed transfer")
	}
	status("uncertain")
	if clearSession {
		if err := constraints.ClearTemporary(in.Scope); err != nil {
			t.Fatal(err)
		}
		status("uncertain")
	}
	if review() != nil {
		t.Fatal("unknown transfer was retried")
	}
	if !in.transferRequest.reconcile(t.Context(), "retry", in.TransferEvidence.ReviewDetails(in.Input).Digest) {
		t.Fatal("matching receiver evidence rejected")
	}
	status("completed")
	if review() != nil {
		t.Fatal("completed transfer was retried")
	}
}

func TestTransferRequiresSeparateApprovals(t *testing.T) {
	in := transferFixture(t)
	other := in.Rules[0]
	other.RuleUID = "other"
	other.RuleRevisionUID = "other-rev"
	other.Label = "second-transfer-approval"
	other.ScopeType = "user"
	in.Rules = append(in.Rules, other)
	c := approvalsigtest.Confirmed(t, false)
	ev := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: "ALLOW"})
	n := 0
	for _, x := range ev.Checks {
		if x.Method == "transfer" && x.Verdict == catalystDeny {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("expected two holds, got %d", n)
	}
	run := func() *CatalystReview {
		return ReviewCatalystAttempt(t.Context(), new(bytes.Buffer), discard(), in, &RuntimeATRDecision{Final: "ALLOW"})
	}
	if run() != nil {
		t.Fatal("unexpected initial release")
	}
	in.ToolUseID = "retry"
	r := run()
	if r != nil || len(c.Seen()) != 0 || !ev.NonOverridable {
		t.Fatalf("multiple holds reached single review, prompts=%d", len(c.Seen()))
	}
}
