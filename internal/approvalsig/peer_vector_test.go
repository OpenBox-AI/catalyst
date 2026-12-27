package approvalsig

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/hex"
	"testing"
)

// sealVector is a box sealed with fixed keys and nonce. The Rust vault
// helper seals the same plaintext with the same inputs and must produce the
// same bytes, so a difference in key derivation or encryption between the
// two shows up here and not as a lane that cannot open its answers.
const sealVector = "5dfedd3b6bd47f6fa28ee15d969d5bb0ea53774d488bdaf9df1c6e0124b3ef2204040404040404040404040452433f612f5c999de77cddc3419d702415a46317e6fff5a5a87ac70edfb0f999"

func vectorKeys(t *testing.T) (lane, sealer *ecdh.PrivateKey) {
	t.Helper()
	lane, err := ecdh.X25519().NewPrivateKey(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sealer, err = ecdh.X25519().NewPrivateKey(bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return lane, sealer
}

func TestSealVector(t *testing.T) {
	lane, sealer := vectorKeys(t)
	plaintext := []byte("vector-" + "plaintext")
	box, err := sealWith(sealer, bytes.Repeat([]byte{4}, 12), "appr-1", lane.PublicKey().Bytes(), plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(box); got != sealVector {
		t.Fatalf("the sealed encoding changed: %s; update the Rust helper's vector with it", got)
	}
	got, err := (&Session{priv: lane}).Open("appr-1", box)
	if err != nil || !bytes.Equal(got, plaintext) {
		t.Fatalf("the vector does not open: %v", err)
	}
}

// A session opens one box. A second delivery to the same offer (anyone who
// saw the offer can seal to it) is refused, so the lane acts on at most one
// answer per held request.
func TestSessionOpensOnce(t *testing.T) {
	lane, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s := &Session{priv: lane}
	seal := func(p string) []byte {
		sealer, _ := ecdh.X25519().GenerateKey(rand.Reader)
		box, err := sealWith(sealer, bytes.Repeat([]byte{9}, 12), "appr-1", lane.PublicKey().Bytes(), []byte(p))
		if err != nil {
			t.Fatal(err)
		}
		return box
	}
	if _, err := s.Open("appr-1", seal("first")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("appr-1", seal("second")); err == nil {
		t.Fatal("a session opened a second box")
	}
}
