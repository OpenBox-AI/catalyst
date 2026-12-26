package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"
)

// On Windows the binary is verified before it is raised to administrator:
// only a valid signature by the pinned release signer passes. Windows
// produces the facts (WinVerifyTrust, compiled for Windows only); this is the
// decision over them, which runs everywhere.
func TestElevationRefusesAnythingButThePinnedSigner(t *testing.T) {
	const pin = "0123456789ABCDEF0123456789ABCDEF01234567"
	ok := sigFacts{Status: "trusted", Thumbprint: pin}
	if err := evaluateSignature(ok, pin, "", false); err != nil {
		t.Fatalf("the pinned, trusted signer was refused: %v", err)
	}
	if err := evaluateSignature(sigFacts{Status: "trusted", Thumbprint: strings.ToLower(pin)}, pin, "", false); err != nil {
		t.Fatalf("a thumbprint in lower case was refused: %v", err)
	}
	for name, c := range map[string]struct {
		facts          sigFacts
		pin            string
		allowTestRoot  bool
		wantInMessages string
	}{
		"unsigned":                      {sigFacts{Status: "unsigned"}, pin, false, "not signed"},
		"altered after signing":         {sigFacts{Status: "altered", Detail: "0x80096010"}, pin, false, "altered"},
		"another signer":                {sigFacts{Status: "trusted", Thumbprint: strings.Repeat("A", 40)}, pin, false, "not OpenBox's release signer"},
		"no pin in this build":          {ok, "", false, "no signer pin"},
		"a malformed pin":               {ok, "xyz", false, "no signer pin"},
		"untrusted root without opt-in": {sigFacts{Status: "untrusted_root", Thumbprint: pin}, pin, false, "not trusted"},
		"revocation unknown":            {sigFacts{Status: "revocation_unknown"}, pin, false, "revoked"},
		"revoked or expired":            {sigFacts{Status: "untrusted"}, pin, false, "not accepted"},
		"test root, wrong signer":       {sigFacts{Status: "untrusted_root", Thumbprint: strings.Repeat("B", 40)}, pin, true, "not OpenBox's release signer"},
	} {
		err := evaluateSignature(c.facts, c.pin, "", c.allowTestRoot)
		if err == nil || !strings.Contains(err.Error(), c.wantInMessages) {
			t.Errorf("%s: err = %v, want one naming %q", name, err, c.wantInMessages)
		}
	}
	if err := evaluateSignature(sigFacts{Status: "untrusted_root", Thumbprint: pin}, pin, "", true); err != nil {
		t.Errorf("the handoff run's test certificate with the right pin was refused: %v", err)
	}
}

func TestSelfSignedReleasePinsOnlyTheConfiguredCertificate(t *testing.T) {
	const thumb = "0123456789ABCDEF0123456789ABCDEF01234567"
	hash := strings.Repeat("A0", 32)
	for _, status := range []string{"trusted", "untrusted_root"} {
		good := sigFacts{Status: status, Thumbprint: thumb, SelfSignedSHA256: hash}
		if err := evaluateSignature(good, thumb, strings.ToLower(hash), false); err != nil {
			t.Errorf("matching self-signed leaf (%s): %v", status, err)
		}
		for _, c := range []struct {
			name, pin, sha string
			allowTest      bool
		}{
			{"wrong thumbprint", strings.Repeat("B", 40), hash, false},
			{"missing thumbprint", "", hash, false},
			{"wrong fingerprint", thumb, strings.Repeat("B", 64), false},
			{"mixed test and release", thumb, hash, true},
		} {
			if err := evaluateSignature(good, c.pin, c.sha, c.allowTest); err == nil {
				t.Errorf("%s: %s was accepted", status, c.name)
			}
		}
		for _, invalid := range []string{"", "bogus", strings.Repeat("Z", 64)} {
			bad := good
			bad.SelfSignedSHA256 = invalid
			if err := evaluateSignature(bad, thumb, hash, false); err == nil {
				t.Errorf("%s: accepted missing or invalid self-signature proof", status)
			}
			if invalid != "" && evaluateSignature(bad, thumb, invalid, false) == nil {
				t.Errorf("%s: accepted malformed fingerprint", status)
			}
		}
	}
	for _, status := range []string{"unsigned", "altered", "revocation_unknown", "untrusted", "error"} {
		bad := sigFacts{Status: status, Thumbprint: thumb, SelfSignedSHA256: hash}
		if evaluateSignature(bad, thumb, hash, false) == nil {
			t.Errorf("self-signed pin allowed %s", status)
		}
	}
}

func TestSelfSignedCodeSigner(t *testing.T) {
	// Fixed keys make the synthetic certificate cases reproducible.
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	other := ed25519.NewKeyFromSeed([]byte(strings.Repeat("x", ed25519.SeedSize)))
	template := x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Example signer"},
		NotBefore: time.Unix(1000000000, 0), NotAfter: time.Unix(2000000000, 0),
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
	}
	issue := func(leaf, issuer x509.Certificate, signer ed25519.PrivateKey) []byte {
		t.Helper()
		der, err := x509.CreateCertificate(rand.Reader, &leaf, &issuer, key.Public(), signer)
		if err != nil {
			t.Fatal(err)
		}
		return der
	}
	valid := issue(template, template, key)
	if got, want := selfSignedCodeSigner(valid), fmt.Sprintf("%X", sha256.Sum256(valid)); got != want {
		t.Fatalf("got fingerprint %q, want %q", got, want)
	}
	ca, tls, wrongKeyUsage, issuer, multi := template, template, template, template, template
	multi.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning, x509.ExtKeyUsageServerAuth}
	ca.IsCA = true
	tls.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	wrongKeyUsage.KeyUsage = x509.KeyUsageKeyEncipherment
	issuer.Subject.CommonName = "Example issuer"
	for name, der := range map[string][]byte{
		"malformed":         {1, 2, 3},
		"multiple purposes": issue(multi, multi, key),
		"not self-signed":   issue(template, issuer, key),
		"matching name but different issuing key": issue(template, template, other),
		"CA":              issue(ca, ca, key),
		"wrong key usage": issue(wrongKeyUsage, wrongKeyUsage, key),
		"wrong purpose":   issue(tls, tls, key),
	} {
		if selfSignedCodeSigner(der) != "" {
			t.Errorf("accepted %s", name)
		}
	}
}
