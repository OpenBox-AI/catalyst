package relaykey

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"os"
	"testing"
)

func TestRejectInvalidInputs(t *testing.T) {
	for _, path := range []string{"", "relaykey.dylib", "/library\x00other", t.TempDir() + "/missing.dylib"} {
		if s, ref, err := Generate(path); err == nil || s != nil || ref != nil {
			t.Fatal("accepted invalid library")
		}
	}
	for _, ref := range [][]byte{nil, make([]byte, maxReference+1)} {
		if s, err := Open("", ref); err == nil || s != nil {
			t.Fatal("accepted invalid reference")
		}
	}
	for _, opts := range []crypto.SignerOpts{nil, crypto.SHA384, crypto.SHA256} {
		if _, err := new(signer).Sign(rand.Reader, make([]byte, 31), opts); err == nil {
			t.Fatal("accepted invalid digest")
		}
	}
}

// Set OPENBOX_TEST_RELAYKEY to the absolute path of the locally compiled
// native/relaykey.swift dylib on each physical release test machine.
func TestSecureEnclave(t *testing.T) {
	path := os.Getenv("OPENBOX_TEST_RELAYKEY")
	if path == "" {
		t.Skip("requires physical Mac and relay key library")
	}
	if s, err := Open(path, []byte("invalid reference")); err == nil || s != nil {
		t.Fatal("malformed reference accepted")
	}
	original, ref, err := Generate(path)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path, ref)
	if err != nil {
		t.Fatal(err)
	}
	clear(ref)
	pub := original.Public().(*ecdsa.PublicKey)
	if !pub.Equal(reopened.Public()) {
		t.Fatal("key changed on reopen")
	}
	for _, s := range []crypto.Signer{original, reopened} {
		digest := sha256.Sum256([]byte("relay test challenge"))
		sig, err := s.Sign(rand.Reader, digest[:], crypto.SHA256)
		if err != nil || !ecdsa.VerifyASN1(pub, digest[:], sig) {
			t.Fatalf("signature verification failed (%v)", err)
		}
	}
}
