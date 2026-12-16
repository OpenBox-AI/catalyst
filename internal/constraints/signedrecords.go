package constraints

import (
	"path/filepath"
	"regexp"
	"strings"
)

// The safety directory's allow file and its pending files hold only signed
// records (internal/safety/allow): an entry or grant written there by
// anything but OpenBox's own acceptance of the developer's reply does not
// check, and grants nothing. So a write to them is not self-protection's
// case: refusing it would interrupt the agent for no protection. Every other
// file in the OpenBox home stays protected, the safety settings beside them
// included, and so do the session state and the acknowledgement store, which
// also hold the goal, constraints and findings, which are not signed.

// signedRecordRel reports whether rel, a cleaned slash-separated path
// relative to the OpenBox home, is one of the signed-record files.
func signedRecordRel(rel string) bool {
	parts := strings.Split(rel, "/")
	switch {
	case len(parts) == 2 && parts[0] == "safety":
		return parts[1] == "allow.json" || parts[1] == "allow.json.lock"
	case len(parts) == 3 && parts[0] == "safety" && parts[1] == "pending":
		return parts[2] != "" && !strings.HasPrefix(parts[2], ".")
	}
	return false
}

// signedRecordPath reports whether p is a signed-record file in the OpenBox
// home, both as given and with its links resolved: a path that resolves
// anywhere else is not one.
func signedRecordPath(p, home string) bool {
	if p == "" {
		return false
	}
	forms := homeForms(home)
	in := func(q string) bool {
		for _, h := range forms {
			// Exact about case, unlike the protected-path comparisons: an
			// exception only covers the spelling OpenBox itself writes.
			rel, err := filepath.Rel(h, filepath.Clean(q))
			if err == nil && signedRecordRel(filepath.ToSlash(rel)) {
				return true
			}
		}
		return false
	}
	if !in(p) {
		return false
	}
	c := Canonical(p)
	return c == "" || c == filepath.Clean(p) || in(c)
}

// signedRecordMention is a spelled-out path to a signed-record file, ended
// by something that cannot continue a path; the end is kept.
const signedRecordTail = `/safety/(?:allow\.json(?:\.lock)?|pending/[A-Za-z0-9_-][A-Za-z0-9._-]*)([\s'"` + "`" + `;|&<>)]|$)`

var signedRecordHomeRef = regexp.MustCompile(`(?:~|\$\{?HOME\}?)/\.openbox` + signedRecordTail)

// withoutSignedRecordMentions blanks every spelled-out path to a
// signed-record file in text, so the text rules, which refuse any mention of
// the OpenBox home, do not refuse a command for naming one. A path that
// continues past the file (a further segment, `..`) is not blanked. Like
// signedRecordPath it is exact about case: the exception covers the
// spelling OpenBox writes, and any other stays a mention of the home.
func withoutSignedRecordMentions(text, home string) string {
	text = signedRecordHomeRef.ReplaceAllString(text, "$1")
	for _, h := range homeForms(home) {
		re := regexp.MustCompile(regexp.QuoteMeta(filepath.ToSlash(h)) + signedRecordTail)
		text = re.ReplaceAllString(text, "$1")
	}
	return text
}
