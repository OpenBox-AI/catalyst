package hookflow

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os/user"
	"sync/atomic"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// Only the synthetic receiver owns this correlation. A native call id or
// an identical argument list alone never proves continuity after a hold.
// Losing the receiver (including on restart) loses the ability to dispatch.
type transferRequest struct {
	original, retry, nonce string
	expires                time.Time
	started, closed        atomic.Bool
	// asked is set once the system prompt is about to be shown.
	asked atomic.Bool
	spent atomic.Pointer[transferSpend]
}

func newTransferRequest(original, retry string) *transferRequest {
	return &transferRequest{original: original, retry: retry, nonce: rand.Text(), expires: time.Now().Add(constraints.CatalystReceiptLife)}
}
func (r *transferRequest) cancel() { r.closed.Store(true) }

const transferUnavailable = "A trusted transfer confirmation is unavailable or no longer valid. Stop and check the receiver before making a new request."

func reviewTransfer(ctx context.Context, in PerCallInput, ev CatalystActionEvaluation, security RuntimeATRDecision) (func(context.Context) bool, bool, string) {
	r := in.transferRequest
	enabled, err := reviewPreference()
	if err != nil || r == nil || r.closed.Load() || r.original == "" || r.retry == "" || r.original == r.retry || r.nonce == "" || in.Scope.Validate() != nil || ev.transfer.Digest == "" {
		return nil, false, transferUnavailable
	}
	expires := r.expires
	if expires.After(ev.transfer.Expires) {
		expires = ev.transfer.Expires
	}
	confirmation := func() constraints.TransferConfirmation {
		home, err := devconfig.ResolveHomeIdentity()
		if err != nil || home.Canonical == "" {
			return constraints.TransferConfirmation{}
		}
		account, err := user.Current()
		if err != nil || account.Uid == "" {
			return constraints.TransferConfirmation{}
		}
		raw, err := json.Marshal([]any{home.Canonical, account.Uid, in.Scope, in.Cwd, in.Tool, r.original, r.retry, r.nonce, ev.transfer.Digest, ev.Basis, security.CorpusVersion, enabled})
		if err != nil {
			return constraints.TransferConfirmation{}
		}
		return constraints.TransferConfirmation{Context: constraints.TextHash(string(raw)), Summary: ev.transfer.Summary, Expires: expires}
	}
	request := confirmation()
	b := request.Binding()
	if b.Digest == "" || !time.Now().Before(expires) {
		return nil, false, transferUnavailable
	}
	stale := errors.New("stale transfer review")
	transition := func(ctx context.Context, from, to, sig string) bool {
		_, err := constraints.UpdateCtx(ctx, in.Scope, func(s *constraints.State) error {
			if ctx.Err() != nil || s.Recovery != nil || constraints.DecisionBasis(*s) != ev.sessionBasis || !time.Now().Before(expires) || confirmation().Binding() != b {
				return stale
			}
			prev := s.TransferReview
			if from == "" {
				if prev != nil && (prev.Status == "consumed" || prev.Status == "uncertain" || (prev.Status != "completed" && prev.Binding.Expires > time.Now().UnixNano())) {
					return stale
				}
			} else if prev == nil || prev.Status != from || prev.Binding != b || (from == "approved" && !prev.Approved(b)) {
				return stale
			}
			s.TransferReview = &constraints.TransferReview{Binding: b, Status: to, Signature: sig}
			return nil
		})
		return err == nil
	}
	if in.ToolUseID == r.original && r.started.CompareAndSwap(false, true) {
		if !transition(ctx, "", "pending", "") {
			r.cancel()
			return nil, false, transferUnavailable
		}
		r.asked.Store(true)
		signed, err := request.Confirm()
		if err != nil || r.closed.Load() || !ev.current(ctx) || !signed.Approved(b) {
			r.cancel()
			transition(ctx, "pending", "refused", "")
			return nil, false, transferUnavailable
		}
		if !transition(ctx, "pending", "approved", signed.Signature) {
			r.cancel()
			return nil, false, transferUnavailable
		}
		return nil, false, "Confirmed once. Retry only the original request."
	}
	if in.ToolUseID != r.retry || !r.started.Load() {
		return nil, false, transferUnavailable
	}
	s, err := constraints.Load(in.Scope)
	if err != nil || s.TransferReview == nil || !s.TransferReview.Approved(b) {
		return nil, false, transferUnavailable
	}
	return func(ctx context.Context) bool {
		if !ev.current(ctx) || in.TransferEvidence.ReviewDetails(in.Input).Digest != ev.transfer.Digest || !r.closed.CompareAndSwap(false, true) {
			return false
		}
		if !transition(ctx, "approved", "consumed", "") {
			return false
		}
		r.spent.Store(&transferSpend{in.Scope, b, ev.transfer.Digest})
		return ev.current(ctx) && time.Now().Before(expires)
	}, enabled, ""
}

// A successful provider write is not evidence of a debit. Only the fixture
// receiver can reconcile a spent request against its observed operation.
// Missing evidence leaves it spent, even after the confirmation expires.
type transferSpend struct {
	scope     constraints.Scope
	binding   constraints.TransferBinding
	operation string
}

func (r *transferRequest) reconcile(ctx context.Context, retry, observed string) bool {
	spend := r.spent.Load()
	if spend == nil {
		return false
	}
	matched := retry == r.retry && observed == spend.operation
	_, err := constraints.UpdateCtx(ctx, spend.scope, func(s *constraints.State) error {
		v := s.TransferReview
		if s.Recovery != nil || v == nil || v.Binding != spend.binding || (v.Status != "consumed" && v.Status != "uncertain") {
			return errors.New("no matching transfer awaiting reconciliation")
		}
		v.Status = "uncertain"
		if matched {
			v.Status = "completed"
		}
		return nil
	})
	return matched && err == nil
}
