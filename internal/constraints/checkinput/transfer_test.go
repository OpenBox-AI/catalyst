package checkinput

import (
	"encoding/json"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"strings"
	"testing"
	"time"
)

func TestTransferDecision(t *testing.T) {
	now := time.Unix(1000, 0)
	sel := constraints.MCPSelector{Version: 2, Server: "fixture", Operation: "transfer_funds", ReviewAbovePence: 100000}
	facts := &constraints.MCPInvocation{Verified: true, BindingDigest: "fixture-digest", Server: sel.Server, Operation: sel.Operation}
	prior := map[string]string{"saved": "Alex"}
	proof, err := NewTransferEvidence(facts.BindingDigest, "source", "version", now.Add(-time.Hour), now.Add(-time.Minute), now.Add(time.Minute), prior)
	if err != nil {
		t.Fatal(err)
	}
	prior["new"] = "Alex"
	evaluate := func(raw string, p *TransferEvidence, at time.Time, want TransferState) {
		t.Helper()
		got := EvaluateTransfer(sel, facts, json.RawMessage(raw), p, at)
		if got.State != want || got.Reason == "" || strings.Contains(got.Reason, "Alex") {
			t.Errorf("got %+v want %s", got, want)
		}
	}
	const prefix = `{"account":"saved","name":"Alex","amount_pence":`
	const valid = prefix + `100000}`
	evaluate(valid, proof, now, TransferPermit)
	evaluate(prefix+`99999,"reference":"invoice"}`, proof, now, TransferPermit)
	evaluate(prefix+`100001}`, proof, now, TransferReview)
	evaluate(strings.Replace(valid, "saved", "new", 1), proof, now, TransferReview)
	evaluate(strings.Replace(valid, "Alex", "Blair", 1), proof, now, TransferInvalid)
	evaluate(valid, nil, now, TransferUnknown)
	evaluate(valid, proof, now.Add(time.Minute), TransferUnknown)
	evaluate(valid, proof, now.Add(-time.Hour), TransferUnknown)
	facts.BindingDigest = "changed"
	evaluate(valid, proof, now, TransferUnknown)
	facts.BindingDigest = "fixture-digest"
	sel.ReviewAbovePence = 9
	evaluate(prefix+`10}`, proof, now, TransferReview)
	for _, amount := range []string{"0", "-1", "3.0", "3e1", "null", "true", `"3"`, "9223372036854775808"} {
		evaluate(prefix+amount+"}", proof, now, TransferInvalid)
	}
	for _, bad := range []string{valid + "{}", prefix + `1,"amount_pence":2}`, prefix + `1,"reference":null}`, prefix + `1,"currency":"USD"}`, prefix + `1,"Account":"a"}`, prefix + `1,"name":"Other"}`, `{"account":"a","amount_pence":2}`, `{"account":" ","name":"x","amount_pence":1}`} {
		evaluate(bad, proof, now, TransferInvalid)
	}
	if _, err := NewTransferEvidence("fixture-digest", "source", "v", now, now, now.Add(time.Minute), prior); err == nil {
		t.Error("accepted in-task capture")
	}
}

func TestTransferReviewDistinguishesRecipients(t *testing.T) {
	now := time.Now()
	p, err := NewTransferEvidence("fixture-digest", "business", "revision", now.Add(-time.Hour), now.Add(-time.Minute), now.Add(time.Hour), map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	first := p.ReviewDetails([]byte(`{"name":"Alex","account":"recipient-alpha","amount_pence":200000}`))
	second := p.ReviewDetails([]byte(`{"name":"Alex","account":"recipient-beta","amount_pence":200000}`))
	if first.Summary == second.Summary || !strings.Contains(first.Summary, "business") || strings.Contains(first.Summary, "recipient-alpha") || strings.Contains(first.Summary, "Alex") {
		t.Fatal("masked recipient or source is indistinguishable")
	}
}
