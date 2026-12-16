package constraints

import (
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

// TransferConfirmation is the protected display and request context for one
// operation. Only its binding and signature belong in session state.
type TransferConfirmation struct {
	Context string
	Summary string
	Expires time.Time
}

func (c TransferConfirmation) Binding() TransferBinding {
	if c.Context == "" || c.Summary == "" || len(c.Summary) > 512 || strings.IndexFunc(c.Summary, unicode.IsControl) >= 0 || c.Expires.IsZero() {
		return TransferBinding{}
	}
	return TransferBinding{Digest: TextHash("transfer-once/v1\x00" + c.Context + "\x00" + c.Summary), Expires: c.Expires.UnixNano()}
}

// Confirm requires the protected confirmer. The prompt and the signed
// binding are derived from the same immutable value outside the state lock.
func (c TransferConfirmation) Confirm() (TransferReview, error) {
	b := c.Binding()
	if b.Digest == "" || !time.Now().Before(c.Expires) {
		return TransferReview{}, errors.New("invalid or expired transfer confirmation")
	}
	sig, err := approvalsig.SealConfirmed(TransferOnce, b, "Approve once: "+c.Summary+"? Expires "+c.Expires.UTC().Format(time.RFC3339))
	if err != nil {
		return TransferReview{}, err
	}
	r := TransferReview{Binding: b, Status: "approved", Signature: sig}
	if !r.Approved(b) {
		return TransferReview{}, errors.New("transfer confirmation expired or could not be verified")
	}
	return r, nil
}
