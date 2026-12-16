package sessionstate

import (
	"bytes"
	"path"
	"strings"
)

// DecodeArchivedEntry checks the original scope and file identity while
// accepting paths from another OS. It resolves or opens no checkout paths.
func DecodeArchivedEntry(name string, raw []byte) (Entry, bool) {
	if len(raw) > MaxFileBytes {
		return Entry{}, false
	}
	env, err := decodeEnvelopeWith(raw, func(scope Scope) error {
		return scope.validate(portableCheckout(scope.Checkout))
	})
	if err != nil || env.Scope.RuleDecisionsOnly || env.Scope.Key()+".json" != name ||
		env.UpdatedAt.IsZero() || !bytes.HasPrefix(bytes.TrimSpace(env.State), []byte("{")) {
		return Entry{}, false
	}
	return Entry{Scope: env.Scope, UpdatedAt: env.UpdatedAt, State: env.State}, true
}

func portableCheckout(checkout string) bool {
	if path.IsAbs(checkout) && path.Clean(checkout) == checkout {
		return true
	}
	// Windows filepath.Clean emits backslashes. Keep them in the stored
	// identity while validating drive and UNC paths in a portable form.
	if strings.Contains(checkout, "/") {
		return false
	}
	v := strings.ReplaceAll(checkout, "\\", "/")
	if extended, ok := strings.CutPrefix(v, "//?/"); ok {
		v = extended
		if len(v) >= 4 && strings.EqualFold(v[:4], "UNC/") {
			v = "//" + v[4:]
		}
	}
	if len(v) >= 3 && v[1:3] == ":/" &&
		((v[0] >= 'A' && v[0] <= 'Z') || (v[0] >= 'a' && v[0] <= 'z')) {
		return path.Clean(v[2:]) == v[2:]
	}
	tail, ok := strings.CutPrefix(v, "//")
	if !ok || tail == "" {
		return false
	}
	host, sharePath, ok := strings.Cut(tail, "/")
	if !ok || host == "" || host == "." || host == ".." || host == "?" {
		return false
	}
	share, rest, _ := strings.Cut(sharePath, "/")
	if share == "" || share == "." || share == ".." {
		return false
	}
	return rest == "" || path.Clean("/"+rest) == "/"+rest
}
