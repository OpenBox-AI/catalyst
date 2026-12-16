package constraints

import (
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

const TransferOnce = "constraints.transfer_once"

func init() { approvalsig.DeclareLasting(TransferOnce) }

// TransferReview is kept apart from chat answers. Even a signed record cannot
// release an action without the trusted fixture's live request.
type TransferReview struct {
	Binding   TransferBinding `json:"binding"`
	Status    string          `json:"status"`
	Signature string          `json:"signature,omitempty"`
}

// TransferBinding commits to the request, evidence, authority, scope and
// policy. Expiry uses Unix nanoseconds so the confirmation digest covers it.
type TransferBinding struct {
	Digest  string `json:"digest"`
	Expires int64  `json:"expires"`
}

func (r TransferReview) Approved(binding TransferBinding) bool {
	return r.Status == "approved" && r.Binding == binding && binding.Digest != "" && time.Now().UnixNano() < binding.Expires && approvalsig.Check(TransferOnce, binding, r.Signature) == nil
}

// An expired review cannot authorize a retry. Spent requests must retain
// their disposition until the receiver supplies evidence, even after expiry.
func (s *State) expireTransferReview() {
	r := s.TransferReview
	if r == nil || (r.Status != "pending" && r.Status != "approved") || nowFn().UnixNano() < r.Binding.Expires {
		return
	}
	s.TransferReview = &TransferReview{Binding: r.Binding, Status: "expired"}
}
