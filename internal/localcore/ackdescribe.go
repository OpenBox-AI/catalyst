package localcore

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

// How an acknowledgement's lasting records read in a consent window, and
// the one change a grant takes without a new confirmation. A describer
// reads only the record's signed fields (approvalsig.Describer).

func describeGrant(body []byte) (string, error) {
	var f grantFields
	if err := approvalsig.DecodeBody(body, &f); err != nil {
		return "", err
	}
	var b strings.Builder
	switch f.Kind {
	case grantSessionException:
		fmt.Fprintf(&b, "Exception: rule %s, revision %s, stops blocking for the rest of session %s",
			approvalsig.Quote(f.RuleUID, 0), approvalsig.Quote(f.RuleRevisionUID, 0), approvalsig.Quote(f.SessionID, 0))
	case grantOnce:
		fmt.Fprintf(&b, "Once: rule %s, revision %s, lets one retry of the call through in session %s",
			approvalsig.Quote(f.RuleUID, 0), approvalsig.Quote(f.RuleRevisionUID, 0), approvalsig.Quote(f.SessionID, 0))
	default:
		fmt.Fprintf(&b, "Grant %s: rule %s, revision %s, in session %s", approvalsig.Quote(f.Kind, 0),
			approvalsig.Quote(f.RuleUID, 0), approvalsig.Quote(f.RuleRevisionUID, 0), approvalsig.Quote(f.SessionID, 0))
	}
	fmt.Fprintf(&b, "\n  finding %s of decision %s", approvalsig.Quote(f.FindingID, 0), approvalsig.Quote(f.DecisionID, 0))
	if f.Path != "" || f.Fingerprint != "" || f.InputDigest != "" {
		fmt.Fprintf(&b, "; path %s, match %s, input %s", approvalsig.Quote(f.Path, 0), approvalsig.Quote(f.Fingerprint, 0),
			approvalsig.Quote(f.InputDigest, 0))
	}
	if !f.ExpiresAt.IsZero() {
		fmt.Fprintf(&b, "; until %s", f.ExpiresAt.UTC().Format(time.RFC3339))
	}
	return b.String(), nil
}

func describeSuppression(body []byte) (string, error) {
	var f suppressionFields
	if err := approvalsig.DecodeBody(body, &f); err != nil {
		return "", err
	}
	return fmt.Sprintf("Wrong finding: rule %s, revision %s, check %s: the match %s in %s passes in repo %s from now on, in every session\n  finding %s",
		approvalsig.Quote(f.RuleUID, 0), approvalsig.Quote(f.RuleRevisionUID, 0), approvalsig.Quote(f.CheckKind, 0),
		approvalsig.Quote(f.Fingerprint, 0), approvalsig.Quote(f.Path, 0), approvalsig.Quote(f.Repo, 0), approvalsig.Quote(f.FindingID, 0)), nil
}

// resealGrant is the one change a grant takes without a new confirmation:
// a once grant pointed at the newest continuation (Acknowledge) gets a new
// continuation hash and keeps every other field, its expiry included, so a
// later reply never lengthens or widens it.
func resealGrant(oldBody, newBody []byte) error {
	if err := approvalsig.SameExcept(oldBody, newBody, "continuation_hash"); err != nil {
		return err
	}
	var o, n grantFields
	if json.Unmarshal(oldBody, &o) != nil || json.Unmarshal(newBody, &n) != nil {
		return errors.New("not a grant")
	}
	if o.Kind != grantOnce {
		return fmt.Errorf("a %s grant has no continuation", o.Kind)
	}
	if n.ContinuationHash == "" {
		return errors.New("continuation_hash is empty")
	}
	return nil
}
