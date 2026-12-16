package constraints

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Finding results a check produces. A check yields violation or
// unavailable; suppressed is what the decision makes of a violation the
// developer has marked wrong.
const (
	ResultViolation   = "violation"
	ResultUnavailable = "unavailable"
	ResultSuppressed  = "suppressed"
)

// Finding is one check's verdict on one file change. CheckPath and
// CheckTokens fill Kind, Result, Path, Fingerprint, Match and Reason; the
// decision fills ID, ConstraintUID and DisplayID, which only it knows.
type Finding struct {
	ID            string `json:"id,omitempty"`
	ConstraintUID string `json:"constraint_uid,omitempty"`
	DisplayID     string `json:"display_id,omitempty"`
	Kind          string `json:"kind"`
	Result        string `json:"result"`
	// Path is the canonical path of the file (the given path when the
	// canonical one is unknown); empty when no path is known at all.
	Path        string `json:"path,omitempty"`
	Fingerprint string `json:"fingerprint"`
	// Match is what the developer is shown: the path relative to the
	// project root for path_scope, the offending text for design_tokens.
	Match  string `json:"match,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// Fingerprint identifies a match independent of where it sits in a file:
// 64 lowercase hex of sha256("kind|" + lower(trim(match))).
func Fingerprint(kind, match string) string {
	sum := sha256.Sum256([]byte(kind + "|" + strings.ToLower(strings.TrimSpace(match))))
	return hex.EncodeToString(sum[:])
}
