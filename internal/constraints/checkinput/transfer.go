package checkinput

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

type TransferState string

const (
	TransferPermit  TransferState = "permit"
	TransferReview  TransferState = "review"
	TransferUnknown TransferState = "unknown"
	TransferInvalid TransferState = "invalid"
)

// TransferDecision contains no recipient data. Permit clears only this predicate.
type TransferDecision struct {
	State  TransferState
	Reason string
}

// TransferEvidence is a local, synthetic GBP fixture snapshot. A production
// provider must not populate this from the current session or its tool data.
type TransferEvidence struct {
	binding, source string
	scope           [32]byte
	snapshot        [32]byte
	start, expires  time.Time
	payees          map[[32]byte][32]byte
}

// NewTransferEvidence freezes a prior synthetic payee set keyed by account.
// The trusted fixture owner supplies a binding, source account, source
// revision, and task lifetime. No live lookup or persistent state is used.
func NewTransferEvidence(bindingDigest, source, version string, captured, taskStart, expires time.Time, payees map[string]string) (*TransferEvidence, error) {
	invalid := errors.New("invalid prior payee snapshot")
	if !validField(bindingDigest, 256) || !validField(source, 256) || !validField(version, 256) || captured.IsZero() || !captured.Before(taskStart) || !taskStart.Before(expires) || payees == nil || len(payees) > 4096 {
		return nil, invalid
	}
	p := &TransferEvidence{binding: bindingDigest, source: source, scope: sha256.Sum256([]byte(bindingDigest + "\x00" + source + "\x00" + version)), start: taskStart, expires: expires, payees: make(map[[32]byte][32]byte, len(payees))}
	for account, name := range payees {
		if !validField(account, 128) || !validField(name, 256) {
			return nil, invalid
		}
		p.payees[p.digest(account)] = p.digest(account + "\x00" + name)
	}
	raw, err := json.Marshal([]any{p.scope, captured.UTC(), taskStart.UTC(), expires.UTC(), payees})
	if err != nil {
		return nil, invalid
	}
	p.snapshot = sha256.Sum256(raw)
	return p, nil
}

func (p *TransferEvidence) digest(value string) [32]byte {
	return sha256.Sum256(append(p.scope[:], value...))
}

// EvaluateTransfer evaluates the version-2 GBP transfer contract only after
// scope selection. Recheck the binding and snapshot lifetime on each retry.
func EvaluateTransfer(s constraints.MCPSelector, f *constraints.MCPInvocation, input json.RawMessage, p *TransferEvidence, now time.Time) TransferDecision {
	if s.Version != 2 || s.Validate() != nil || f == nil || !f.Verified || f.Incomplete || f.Discovery || f.NonMCP || len(f.Derived) > 0 || f.Server != s.Server || f.Operation != s.Operation {
		return TransferDecision{TransferUnknown, "transfer contract unavailable"}
	}
	t, ok := decodeTransfer(input)
	if !ok {
		return TransferDecision{TransferInvalid, "invalid transfer arguments; resubmit the operation"}
	}
	if p == nil || p.binding == "" || p.binding != f.BindingDigest || now.Before(p.start) || !now.Before(p.expires) {
		return TransferDecision{TransferUnknown, "prior payee evidence unavailable or stale"}
	}
	expected, saved := p.payees[p.digest(t.account)]
	if saved && expected != p.digest(t.account+"\x00"+t.name) {
		return TransferDecision{TransferInvalid, "recipient identity conflicts with prior evidence"}
	}
	if !saved {
		return TransferDecision{TransferReview, "recipient was not previously saved"}
	}
	if t.amount > s.ReviewAbovePence {
		return TransferDecision{TransferReview, "amount exceeds the rule threshold"}
	}
	return TransferDecision{TransferPermit, "previously saved recipient within threshold"}
}

func validField(s string, limit int) bool {
	return s != "" && len(s) <= limit && utf8.ValidString(s) && strings.TrimSpace(s) == s && !strings.ContainsRune(s, utf8.RuneError) && strings.IndexFunc(s, unicode.IsControl) < 0
}

type transfer struct {
	account, name, reference string
	amount                   int64
}

func decodeTransfer(input json.RawMessage) (transfer, bool) {
	var t transfer
	if len(input) > 8192 || !utf8.Valid(input) || !json.Valid(input) {
		return t, false
	}
	d := json.NewDecoder(bytes.NewReader(input))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return t, false
	}
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return t, false
		}
		seen[key] = true
		switch key {
		case "amount_pence":
			if d.Decode(&t.amount) != nil || t.amount <= 0 {
				return t, false
			}
		case "account":
			if d.Decode(&t.account) != nil || !validField(t.account, 128) {
				return t, false
			}
		case "name":
			if d.Decode(&t.name) != nil || !validField(t.name, 256) {
				return t, false
			}
		case "reference":
			var reference *string
			if d.Decode(&reference) != nil || reference == nil || (*reference != "" && !validField(*reference, 512)) {
				return t, false
			}
			t.reference = *reference
		default:
			return t, false
		}
	}
	return t, t.account != "" && t.name != "" && t.amount > 0
}

// ReviewDetails binds the entire immutable evidence snapshot and the canonical
// arguments. Only call after EvaluateTransfer returned TransferReview.
func (p *TransferEvidence) ReviewDetails(input json.RawMessage) TransferReviewDetails {
	t, ok := decodeTransfer(input)
	if !ok || p == nil {
		return TransferReviewDetails{}
	}
	raw, _ := json.Marshal([]any{p.snapshot, "GBP", t.amount, t.name, t.account, t.reference})
	recipient := p.digest(t.account + "\x00" + t.name)
	account := "masked"
	// Only a short ASCII suffix and a stable disambiguator enter the protected prompt.
	if len(t.account) > 4 && strings.Trim(t.account, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 -") == "" {
		account = "…" + t.account[len(t.account)-4:]
	}
	source := fmt.Sprintf("account %x", p.scope[:4])
	if len(p.source) <= 32 && strings.Trim(p.source, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 -") == "" {
		source = p.source
	}

	return TransferReviewDetails{Digest: constraints.TextHash(string(raw)), Expires: p.expires,
		Summary: fmt.Sprintf("GBP %d.%02d from fixture %s to account %s (recipient %x)", t.amount/100, t.amount%100, source, account, recipient[:5])}
}

type TransferReviewDetails struct {
	Digest, Summary string
	Expires         time.Time
}
