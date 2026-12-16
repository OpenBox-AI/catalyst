package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// windowsSignerThumbprint is the SHA-1 thumbprint of the certificate that
// signs OpenBox's Windows release. A release build sets it at link time
// (-ldflags "-X main.windowsSignerThumbprint=<40 hex>"). A build without it
// cannot raise itself to administrator on Windows: "signed by somebody" is
// not an identity, so the signer must be pinned, the same reason the macOS
// app requires a team identifier.
var windowsSignerThumbprint = ""

var thumbprintRE = regexp.MustCompile(`^[0-9A-Fa-f]{40}$`)

// sigFacts is what Windows reports about a binary's Authenticode signature.
type sigFacts struct {
	Path       string
	Status     string // trusted | untrusted_root | unsigned | altered | untrusted | revocation_unknown | error
	Detail     string
	Thumbprint string
	Subject    string
}

// evaluateSignature decides whether a binary may be run elevated: its
// signature verified (revocation included) and its signer is the pinned one.
// A test certificate's untrusted root is accepted only with allowUntrusted,
// for the developer's handoff run; the pin is required either way.
func evaluateSignature(f sigFacts, pin string, allowUntrusted bool) error {
	if !thumbprintRE.MatchString(pin) {
		return errors.New("this build has no signer pin, so it cannot raise itself to administrator; install a signed OpenBox release")
	}
	switch f.Status {
	case "trusted":
	case "untrusted_root":
		if !allowUntrusted {
			return fmt.Errorf("signed, but the certificate chain is not trusted (%s)", f.Detail)
		}
	case "unsigned":
		return errors.New("the binary is not signed")
	case "altered":
		return fmt.Errorf("the binary was altered after signing (%s)", f.Detail)
	case "revocation_unknown":
		return fmt.Errorf("whether the signing certificate was revoked could not be checked (%s); connect to the network and try again", f.Detail)
	default:
		return fmt.Errorf("the signature was not accepted: %s %s", f.Status, f.Detail)
	}
	if !strings.EqualFold(f.Thumbprint, pin) {
		return fmt.Errorf("signed by %s, not OpenBox's release signer", f.Thumbprint)
	}
	return nil
}
