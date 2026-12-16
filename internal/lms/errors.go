package lms

import "errors"

// Unavailable means the helper could not be asked at all: it is not
// installed, not running, not this user's, not ours, or did not answer in
// time. Every caller treats it as fail-open (the hook proceeds without local
// constraints), which is why it is a distinct type from *Error, the helper's
// own refusal of a request it did receive.
//
// Do wraps it with the cause, so match it with errors.As, never ==.
type Unavailable struct{ Code string }

func (u Unavailable) Error() string { return "lms: unavailable: " + u.Code }

// Unavailable codes.
const (
	// UnavailableNoHelper: no socket, or a socket nothing is listening on.
	UnavailableNoHelper = "no_helper"
	// UnavailableUnsupportedOS: the helper exists only for macOS.
	UnavailableUnsupportedOS = "unsupported_os"
	// UnavailablePeerRejected: something listens, and it is not a helper this
	// build trusts (another uid, or a binary that fails the signature check).
	UnavailablePeerRejected = "peer_rejected"
	// UnavailableDeadline: the caller's deadline passed before an answer.
	UnavailableDeadline = "deadline"
	// UnavailableProtocol: the helper answered with something that is not a
	// v1 response to this request.
	UnavailableProtocol = "protocol_error"
	// UnavailableIncompatible: the helper refused the request as bad_request,
	// which an older helper answers for an op or schema it does not know.
	UnavailableIncompatible = "helper_incompatible"
)

// AsUnavailable reports whether err is (or wraps) an Unavailable, and which.
func AsUnavailable(err error) (Unavailable, bool) {
	var u Unavailable
	ok := errors.As(err, &u)
	return u, ok
}
