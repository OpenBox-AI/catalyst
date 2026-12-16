package main

import (
	"strings"
	"testing"
)

// On Windows the binary is verified before it is raised to administrator:
// only a valid signature by the pinned release signer passes. Windows
// produces the facts (WinVerifyTrust, compiled for Windows only); this is the
// decision over them, which runs everywhere.
func TestElevationRefusesAnythingButThePinnedSigner(t *testing.T) {
	const pin = "0123456789ABCDEF0123456789ABCDEF01234567"
	ok := sigFacts{Status: "trusted", Thumbprint: pin}
	if err := evaluateSignature(ok, pin, false); err != nil {
		t.Fatalf("the pinned, trusted signer was refused: %v", err)
	}
	if err := evaluateSignature(sigFacts{Status: "trusted", Thumbprint: strings.ToLower(pin)}, pin, false); err != nil {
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
		err := evaluateSignature(c.facts, c.pin, c.allowTestRoot)
		if err == nil || !strings.Contains(err.Error(), c.wantInMessages) {
			t.Errorf("%s: err = %v, want one naming %q", name, err, c.wantInMessages)
		}
	}
	if err := evaluateSignature(sigFacts{Status: "untrusted_root", Thumbprint: pin}, pin, true); err != nil {
		t.Errorf("the handoff run's test certificate with the right pin was refused: %v", err)
	}
}
