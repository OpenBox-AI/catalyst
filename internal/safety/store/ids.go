package store

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
)

// sessionRefPattern is the canonical session_ref: the bare provider session id
// or conv-<16 hex>; a provider: prefix is refused by construction (no ':').
var sessionRefPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// ValidSessionRef reports whether s is a usable session_ref and file name.
func ValidSessionRef(s string) bool {
	return sessionRefPattern.MatchString(s) && s != "." && s != ".."
}

// FindingID is hex(sha256(session_ref|source|rule_id|fingerprint|locator))[:16]:
// stable for one finding, and the reference a later outcome or feedback
// report carries.
func FindingID(sessionRef, source, ruleID, fp, locator string) string {
	sum := sha256.Sum256([]byte(sessionRef + "|" + source + "|" + ruleID + "|" + fp + "|" + locator))
	return hex.EncodeToString(sum[:])[:16]
}

// DedupeKey is hex(sha256(session_ref|rule_id|fingerprint)): one finding per
// key is emitted on the device, whichever writer recorded it.
func DedupeKey(sessionRef, ruleID, fp string) string {
	sum := sha256.Sum256([]byte(sessionRef + "|" + ruleID + "|" + fp))
	return hex.EncodeToString(sum[:])
}
