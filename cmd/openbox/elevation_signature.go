package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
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

// Only a self-signed release links a second pin, derived from the exact
// certificate in the signing job. Neither pin is read from the user's machine.
var windowsSelfSignedSHA256 = ""

var thumbprintRE = regexp.MustCompile(`^[0-9A-Fa-f]{40}$`)
var certSHA256RE = regexp.MustCompile(`^[0-9A-Fa-f]{64}$`)

// sigFacts is what Windows reports about a binary's Authenticode signature.
type sigFacts struct {
	Path             string
	Status           string // trusted | untrusted_root | unsigned | altered | untrusted | revocation_unknown | error
	Detail           string
	Thumbprint       string
	SelfSignedSHA256 string
}

// A matching issuer name alone does not prove the leaf signed itself. Do not
// grant the exception to a CA, a different purpose, or an incomplete chain.
func selfSignedCodeSigner(der []byte) string {
	cert, err := x509.ParseCertificate(der)
	if err != nil || !cert.BasicConstraintsValid || cert.IsCA || !bytes.Equal(cert.RawIssuer, cert.RawSubject) ||
		cert.KeyUsage != x509.KeyUsageDigitalSignature || len(cert.UnknownExtKeyUsage) != 0 ||
		len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageCodeSigning ||
		cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) != nil {
		return ""
	}
	return fmt.Sprintf("%X", sha256.Sum256(der))
}

// evaluateSignature decides whether a binary may be run elevated: its
// signature verified (revocation included) and its signer is the pinned one.
func evaluateSignature(f sigFacts, pin, selfSignedSHA256 string, allowTestRoot bool) error {
	if !thumbprintRE.MatchString(pin) {
		return errors.New("this build has no signer pin, so it cannot raise itself to administrator; install a signed OpenBox release")
	}
	switch f.Status {
	case "trusted":
	case "untrusted_root":
		if !allowTestRoot && selfSignedSHA256 == "" {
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
	if selfSignedSHA256 != "" && (allowTestRoot || !certSHA256RE.MatchString(selfSignedSHA256) ||
		!strings.EqualFold(f.SelfSignedSHA256, selfSignedSHA256)) {
		return errors.New("the self-signed code signing certificate does not match this build")
	}
	return nil
}
