package constraints

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"testing"
)

func TestFingerprint_Format(t *testing.T) {
	got := Fingerprint(KindDesignTokens, "  Text-[#FF5A1F] ")
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(got) {
		t.Fatalf("Fingerprint = %q, want 64 lowercase hex", got)
	}
	sum := sha256.Sum256([]byte("design_tokens|text-[#ff5a1f]"))
	if want := hex.EncodeToString(sum[:]); got != want {
		t.Errorf("Fingerprint = %s, want sha256(kind|lower(trim(match))) = %s", got, want)
	}
	if Fingerprint(KindPathScope, "a") == Fingerprint(KindDesignTokens, "a") {
		t.Error("the kind must be part of the fingerprint")
	}
	if Fingerprint(KindPathScope, "example-backend/x.ts") != Fingerprint(KindPathScope, " EXAMPLE-BACKEND/X.TS") {
		t.Error("case and surrounding space must not change the fingerprint")
	}
}
