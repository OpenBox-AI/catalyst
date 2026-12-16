package blocklist

import (
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"strings"
	"testing"
)

func signBytes(priv ed25519.PrivateKey, raw []byte) []byte {
	return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, raw)) + "\n")
}

var sampleCatalogue = []byte(`{"version":1,"checks":[]}` + "\n")

func TestVerifyCatalogueValidSignature(t *testing.T) {
	pub, priv := newKey(t)
	if err := VerifyCatalogue(sampleCatalogue, signBytes(priv, sampleCatalogue), pub); err != nil {
		t.Fatalf("VerifyCatalogue: %v", err)
	}
}

func TestVerifyCatalogueTamperedFails(t *testing.T) {
	pub, priv := newKey(t)
	sig := signBytes(priv, sampleCatalogue)
	bad := append([]byte(nil), sampleCatalogue...)
	bad[3] ^= 0x01
	err := VerifyCatalogue(bad, sig, pub)
	if err == nil || !strings.Contains(err.Error(), CatalogueFileName) {
		t.Fatalf("a tampered catalogue = %v, want a signature error naming %s", err, CatalogueFileName)
	}
}

func TestVerifyCatalogueMissingSignatureFails(t *testing.T) {
	pub, _ := newKey(t)
	for _, sig := range [][]byte{nil, []byte(""), []byte("\n"), []byte("not base64!")} {
		err := VerifyCatalogue(sampleCatalogue, sig, pub)
		if err == nil || !strings.Contains(err.Error(), CatalogueFileName+".sig") {
			t.Fatalf("signature %q = %v, want an error naming %s.sig", sig, err, CatalogueFileName)
		}
	}
}

func TestVerifyCatalogueRejectsAnotherKey(t *testing.T) {
	_, priv := newKey(t)
	other, _ := newKey(t)
	if err := VerifyCatalogue(sampleCatalogue, signBytes(priv, sampleCatalogue), other); err == nil {
		t.Fatal("a catalogue signed by another key verified")
	}
}

// The assets embedded in this binary verify against the embedded key: a
// catalogue edited without re-signing fails here, not on a developer's
// machine.
func TestVerifyEmbedded(t *testing.T) {
	if err := VerifyEmbedded(); err != nil {
		t.Fatalf("VerifyEmbedded: %v\nIn a development build, re-sign release/%s and the catalogue with a new throwaway key: "+
			"go run ./tools/blocklist-sign dev. A release build links the key and signatures from the release workflow's "+
			"sign-release-assets job; check that all three -X values reached this build.", err, FileName)
	}
}

// A catalogue that fails its signature costs the block list (the release
// assets travel and are signed together) while the built-in checks keep
// running from the hook's side.
func TestReleaseSkipsTheBlockListWhenTheCatalogueFails(t *testing.T) {
	flip := func(sig string) string {
		raw, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(sig))
		raw[0] ^= 0x01
		return base64.StdEncoding.EncodeToString(raw)
	}
	if Development() {
		saved := developmentCatalogueSig
		t.Cleanup(func() { developmentCatalogueSig = saved })
		developmentCatalogueSig = []byte(flip(string(saved)))
	} else {
		saved := releaseCatalogueSig
		t.Cleanup(func() { releaseCatalogueSig = saved })
		releaseCatalogueSig = flip(saved)
	}
	if _, err := Release(); err == nil || !strings.Contains(err.Error(), CatalogueFileName) {
		t.Fatalf("Release with a bad catalogue signature = %v, want an error naming %s", err, CatalogueFileName)
	}
	if err := VerifyEmbedded(); err == nil {
		t.Fatal("VerifyEmbedded passed with a bad catalogue signature")
	}
}

// The release pipeline runs this with EnvReleaseBuild set, so a release
// cannot ship the development list and key. Without it the binary is a
// development build and the embedded key is whatever it is.
func TestReleaseBuildDoesNotEmbedTheDevelopmentKey(t *testing.T) {
	release := os.Getenv(EnvReleaseBuild) != ""
	if err := ReleaseKeyError(release, ReleaseKeyStatus()); err != nil {
		t.Fatal(err)
	}
	if !release {
		t.Logf("%s is not set: development build (development key: %v)", EnvReleaseBuild, ReleaseKeyStatus())
	}
}

// The refusal itself: only a release build with the development key fails.
func TestReleaseKeyError(t *testing.T) {
	if err := ReleaseKeyError(true, true); err == nil || !strings.Contains(err.Error(), "development") {
		t.Fatalf("release build with the development key = %v, want a refusal", err)
	}
	if ReleaseKeyError(true, false) != nil || ReleaseKeyError(false, true) != nil || ReleaseKeyError(false, false) != nil {
		t.Fatal("only a release build with the development key is refused")
	}
	if ReleaseKeyStatus() != Development() {
		t.Fatal("ReleaseKeyStatus disagrees with Development")
	}
}
