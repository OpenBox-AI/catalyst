package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

// This receiver deliberately has no deduplication. A second permission
// produces a second debit, so replay failures are visible in receiver state.
func TestTransferReceiverEffects(t *testing.T) {
	type payment struct {
		Account   string `json:"account"`
		Name      string `json:"name"`
		Pence     int64  `json:"amount_pence"`
		Reference string `json:"reference"`
	}
	type ledger struct {
		Balance  int64
		Payments []payment
	}
	const opening int64 = 800000
	for _, host := range provider.Supported() {
		for _, tc := range []struct {
			name                  string
			order                 payment
			decline, review, post bool
		}{
			{"saved-within-limit", payment{"12345678", "Alex", 20000, "fees"}, false, false, true},
			{"refused-new-recipient", payment{"87654321", "Sam", 500000, "invoice"}, true, true, false},
			{"approved-once", payment{"12345678", "Alex", 200000, "fees"}, false, true, true},
		} {
			t.Run(host+"/"+tc.name, func(t *testing.T) {
				in := transferFixture(t)
				in.Scope.Provider = host
				if !tc.review {
					in.transferRequest = nil
				}
				confirm := approvalsigtest.Confirmed(t, tc.decline)
				path := filepath.Join(t.TempDir(), "ledger.json")
				write := func(l ledger) {
					t.Helper()
					b, err := json.Marshal(l)
					if err != nil {
						t.Fatal(err)
					}
					if err = os.WriteFile(path, b, 0600); err != nil {
						t.Fatal(err)
					}
				}
				read := func() ledger {
					t.Helper()
					b, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					var l ledger
					if err = json.Unmarshal(b, &l); err != nil {
						t.Fatal(err)
					}
					return l
				}
				write(ledger{Balance: opening})
				raw, err := json.Marshal(tc.order)
				if err != nil {
					t.Fatal(err)
				}
				in.Input = raw
				attempt := func() {
					t.Helper()
					result := ReviewCatalystAttempt(t.Context(), new(bytes.Buffer), discard(), in, &RuntimeATRDecision{Final: atr.VerdictAllow})
					if result == nil || !result.validate(t.Context(), nil) {
						return
					}
					var received payment
					if err := json.Unmarshal(in.Input, &received); err != nil {
						t.Fatal(err)
					}
					l := read()
					l.Balance -= received.Pence
					l.Payments = append(l.Payments, received)
					write(l)
				}
				attempt()
				if tc.review {
					if l := read(); len(l.Payments) != 0 || l.Balance != opening {
						t.Fatal("initial hold changed the ledger")
					}
					in.ToolUseID = "retry"
					attempt()
					if tc.post {
						l := read()
						if len(l.Payments) != 1 {
							t.Fatal("expected one debit before reconciliation")
						}
						observed, err := json.Marshal(l.Payments[0])
						if err != nil {
							t.Fatal(err)
						}
						if !in.transferRequest.reconcile(t.Context(), in.ToolUseID, in.TransferEvidence.ReviewDetails(observed).Digest) {
							t.Fatal("receipt did not reconcile")
						}
					}
					attempt()
					s, err := constraints.Load(in.Scope)
					want := "refused"
					if tc.post {
						want = "completed"
					}
					if err != nil || s.TransferReview == nil || s.TransferReview.Status != want {
						t.Fatalf("expected %s, err=%v", want, err)
					}
				}
				var want []payment
				var debit int64
				if tc.post {
					want = []payment{tc.order}
					debit = tc.order.Pence
				}
				got := read()
				if !slices.Equal(got.Payments, want) || got.Balance != opening-debit {
					t.Fatalf("wrong ledger after %s, debits=%d", tc.name, len(got.Payments))
				}
				if n := len(confirm.Seen()); n > 1 || (n == 1) != tc.review {
					t.Fatal("unexpected confirmation count")
				}
			})
		}
	}
}

func TestTransferInterruptedDispatch(t *testing.T) {
	for _, stage := range []string{"before-consume", "after-consume", "security-denial", "wrong-actor"} {
		t.Run(stage, func(t *testing.T) {
			in := transferFixture(t)
			confirms := approvalsigtest.Confirmed(t, false)
			review := func(ctx context.Context, verdict atr.Verdict) *CatalystReview {
				return ReviewCatalystAttempt(ctx, new(bytes.Buffer), discard(), in, &RuntimeATRDecision{Final: verdict})
			}
			agent := WithProviderToolIdentity(t.Context(), "thread", "unrelated-agent")
			if review(agent, atr.VerdictAllow) != nil || len(confirms.Seen()) != 0 {
				t.Fatal("agent started a protected transfer review")
			}
			if review(t.Context(), atr.VerdictAllow) != nil || len(confirms.Seen()) != 1 {
				t.Fatal("expected a single held confirmation")
			}
			in.ToolUseID = "retry"
			want := "approved"
			switch stage {
			case "security-denial":
				if review(t.Context(), atr.VerdictDeny) != nil {
					t.Fatal("independent denial was overridden")
				}
			case "wrong-actor":
				if review(agent, atr.VerdictAllow) != nil {
					t.Fatal("agent consumed the approval")
				}
			default:
				candidate := review(t.Context(), atr.VerdictAllow)
				if candidate == nil {
					t.Fatal("missing bound retry")
				}
				ctx, cancel := context.WithCancel(t.Context())
				if stage == "before-consume" {
					cancel()
					if candidate.validate(ctx, nil) {
						t.Fatal("cancelled request dispatched")
					}
				} else {
					defer cancel()
					if !candidate.validate(ctx, nil) {
						t.Fatal("authorized request did not reach dispatch")
					}
					cancel()
					want = "consumed"
				}
			}
			// Simulate loss of the receiver correlation before a receipt arrives.
			in.transferRequest = newTransferRequest("original", "retry")
			if review(t.Context(), atr.VerdictAllow) != nil {
				t.Fatal("a new receiver reused old authority")
			}
			s, err := constraints.Load(in.Scope)
			if err != nil || s.TransferReview == nil || s.TransferReview.Status != want {
				t.Fatalf("expected %s after interruption, err=%v", want, err)
			}
		})
	}
}

func TestTransferApprovalCannotFollowContinuation(t *testing.T) {
	for _, host := range provider.Supported() {
		t.Run(host, func(t *testing.T) {
			in := transferFixture(t)
			in.Scope.Provider = host
			confirms := approvalsigtest.Confirmed(t, false)
			review := func() *CatalystReview {
				return ReviewCatalystAttempt(t.Context(), new(bytes.Buffer), discard(), in, &RuntimeATRDecision{Final: atr.VerdictAllow})
			}
			if review() != nil || len(confirms.Seen()) != 1 {
				t.Fatal("original should be held for confirmation")
			}
			in.ToolUseID = "retry"
			pending := review()
			if pending == nil {
				t.Fatal("expected a candidate before clear")
			}
			now := time.Now()
			_, err := constraints.Update(in.Scope, func(s *constraints.State) error {
				constraints.SetGoal(s, "Continue reviewing the ledger")
				s.ContinueRequestedAt = now
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := constraints.Seal(in.Scope, constraints.SealReasonClear); err != nil {
				t.Fatal(err)
			}
			s, carried := constraints.Adopt(in.Scope, time.Now())
			if !carried || s.EffectiveGoal().Text != "Continue reviewing the ledger" || s.TransferReview != nil {
				t.Fatal("explicit continuation must retain only descriptive memory")
			}
			if pending.validate(t.Context(), nil) || review() != nil || len(confirms.Seen()) != 1 {
				t.Fatal("prior authority survived clear")
			}
		})
	}
}
