package constraints

import (
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

func TestTransferConfirmationRequiresBoundDisplay(t *testing.T) {
	c := TransferConfirmation{Context: TextHash("request"), Summary: "GBP 25.00 from fixture business to account …1234 (recipient abcde)", Expires: time.Now().Add(time.Minute)}
	if _, err := c.Confirm(); err == nil {
		t.Fatal("missing confirmer approved")
	}
	for _, refuse := range []bool{true, false} {
		t.Run(map[bool]string{true: "refused", false: "approved"}[refuse], func(t *testing.T) {
			approvalsigtest.Confirmed(t, refuse)
			signed, err := c.Confirm()
			if refuse {
				if err == nil {
					t.Fatal("refusal ignored")
				}
				return
			}
			if err != nil || !signed.Approved(c.Binding()) {
				t.Fatal("missing approval", err)
			}
			other := c
			other.Summary += " changed"
			if signed.Approved(other.Binding()) {
				t.Fatal("changed display retained approval")
			}
			other = c
			other.Expires = time.Now().Add(-time.Second)
			if _, err := other.Confirm(); err == nil {
				t.Fatal("expired confirmation")
			}
			other = c
			other.Context = ""
			if _, err := other.Confirm(); err == nil {
				t.Fatal("empty binding")
			}
		})
	}
}

func TestTransferReviewRejectsOrdinarySigningAndResealing(t *testing.T) {
	c := TransferConfirmation{Context: TextHash("request"), Summary: "GBP 25.00 to test recipient", Expires: time.Now().Add(time.Minute)}
	b := c.Binding()
	if !approvalsig.Lasting(TransferOnce) {
		t.Fatal("transfer not protected")
	}
	if _, err := approvalsig.Seal(TransferOnce, b); err == nil {
		t.Fatal("ordinary signature approved")
	}
	msg, err := approvalsig.Message(TransferOnce, b)
	if err != nil {
		t.Fatal(err)
	}
	if err = approvalsig.CheckReseal(msg, msg); err == nil {
		t.Fatal("transfer resealed without new confirmation")
	}
}
