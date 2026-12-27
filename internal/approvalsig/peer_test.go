package approvalsig_test

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

func testSigner() approvalsig.Signer {
	return approvalsig.NewEd25519(
		func() (ed25519.PrivateKey, error) { return approvalsigtest.PrivateKey, nil },
		func() (ed25519.PublicKey, error) { return approvalsigtest.PublicKey, nil })
}

func otherSigner() approvalsig.Signer {
	sk := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
	return approvalsig.NewEd25519(
		func() (ed25519.PrivateKey, error) { return sk, nil },
		func() (ed25519.PublicKey, error) { return sk.Public().(ed25519.PublicKey), nil })
}

// The pinned public key alone checks a peer: the verifier never needs the
// private key.
func pinOnly() approvalsig.Signer {
	return approvalsig.NewEd25519(nil, func() (ed25519.PublicKey, error) { return approvalsigtest.PublicKey, nil })
}

func mustChallenge(t *testing.T) approvalsig.Challenge {
	t.Helper()
	c, err := approvalsig.NewChallenge()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPeerSignatureBindsRoleChallengeIDAndPayload(t *testing.T) {
	broker, err := approvalsig.NewPeerSigner(approvalsig.RoleBroker, testSigner())
	if err != nil {
		t.Fatal(err)
	}
	c := mustChallenge(t)
	payload := []byte(`{"result":"approved"}`)
	sig, err := broker.Sign(c, "req-1", payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := approvalsig.VerifyPeer(pinOnly(), approvalsig.RoleBroker, c, "req-1", payload, sig); err != nil {
		t.Fatalf("genuine broker reply refused: %v", err)
	}
	for name, check := range map[string]func() error{
		"reflected as another role": func() error {
			return approvalsig.VerifyPeer(pinOnly(), approvalsig.RoleHook, c, "req-1", payload, sig)
		},
		"replayed against a new challenge": func() error {
			return approvalsig.VerifyPeer(pinOnly(), approvalsig.RoleBroker, mustChallenge(t), "req-1", payload, sig)
		},
		"for another request": func() error {
			return approvalsig.VerifyPeer(pinOnly(), approvalsig.RoleBroker, c, "req-2", payload, sig)
		},
		"with a changed payload": func() error {
			return approvalsig.VerifyPeer(pinOnly(), approvalsig.RoleBroker, c, "req-1", []byte(`{"result":"blocked"}`), sig)
		},
		"unsigned": func() error {
			return approvalsig.VerifyPeer(pinOnly(), approvalsig.RoleBroker, c, "req-1", payload, "")
		},
	} {
		if err := check(); err == nil {
			t.Errorf("a signature %s verified", name)
		}
	}
	wrongKey, _ := approvalsig.NewPeerSigner(approvalsig.RoleBroker, otherSigner())
	forged, err := wrongKey.Sign(c, "req-1", payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := approvalsig.VerifyPeer(pinOnly(), approvalsig.RoleBroker, c, "req-1", payload, forged); err == nil {
		t.Fatal("a signature by a key that is not the pinned one verified")
	}
}

// An answer is bound to the request it answers: a genuine broker's or
// worker's answer to a benign request, relayed under the victim's challenge
// and id, does not verify for the victim's request.
func TestAnswerBindsTheRequestItAnswers(t *testing.T) {
	for _, role := range []approvalsig.Role{approvalsig.RoleBroker, approvalsig.RoleJevVerdict} {
		s, _ := approvalsig.NewPeerSigner(role, testSigner())
		c := mustChallenge(t)
		victim := []byte(`{"tool":"Bash","command":"rm -rf ~"}`)
		benign := []byte(`{"tool":"Bash","command":"ls"}`)
		result := []byte(`{"result":"approved"}`)
		sig, err := s.Sign(c, "req-1", approvalsig.AnswerPayload(benign, result))
		if err != nil {
			t.Fatal(err)
		}
		if err := approvalsig.VerifyPeer(pinOnly(), role, c, "req-1", approvalsig.AnswerPayload(benign, result), sig); err != nil {
			t.Fatalf("%s: the genuine answer was refused: %v", role, err)
		}
		if err := approvalsig.VerifyPeer(pinOnly(), role, c, "req-1", approvalsig.AnswerPayload(victim, result), sig); err == nil {
			t.Errorf("%s: an answer to another request verified", role)
		}
	}
	// The request digest has a fixed width, so no split of request and
	// result bytes gives the same payload.
	if bytes.Equal(approvalsig.AnswerPayload([]byte("ab"), []byte("c")), approvalsig.AnswerPayload([]byte("a"), []byte("bc"))) {
		t.Fatal("two different answers share a payload")
	}
}

// A peer signer over the process's key signs with whatever signer the
// process installed, and Load reaches that signer's private key.
func TestProcessPeerUsesTheInstalledKey(t *testing.T) {
	restore := approvalsigtest.Use()
	p := approvalsig.ProcessPeerSigner(approvalsig.RoleHook)
	if err := p.Load(); err != nil {
		t.Fatalf("Load with the test key installed: %v", err)
	}
	c := mustChallenge(t)
	sig, err := p.Sign(c, "req-1", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if err := approvalsig.VerifyProcessPeer(approvalsig.RoleHook, c, "req-1", []byte("x"), sig); err != nil {
		t.Fatalf("the process key did not verify its own peer signature: %v", err)
	}
	restore()
	defer approvalsigtest.Unavailable()()
	if err := p.Load(); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("Load with no key installed = %v", err)
	}
	if err := approvalsig.VerifyProcessPeer(approvalsig.RoleHook, c, "req-1", []byte("x"), sig); err == nil {
		t.Fatal("verified with no key installed")
	}
}

// With no key reachable, nothing is signed and nothing verifies.
func TestPeerUnavailableKeyFailsClosed(t *testing.T) {
	none := approvalsig.NewEd25519(nil, nil)
	hook, err := approvalsig.NewPeerSigner(approvalsig.RoleHook, none)
	if err != nil {
		t.Fatal(err)
	}
	c := mustChallenge(t)
	if _, err := hook.Sign(c, "req-1", nil); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("signed without a key: %v", err)
	}
	if err := hook.Load(); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("Load reported a missing private key as ready: %v", err)
	}
	good, _ := approvalsig.NewPeerSigner(approvalsig.RoleHook, testSigner())
	sig, _ := good.Sign(c, "req-1", nil)
	if err := approvalsig.VerifyPeer(none, approvalsig.RoleHook, c, "req-1", nil, sig); err == nil {
		t.Fatal("verified with no pinned key")
	}
}

// Request ids are a closed alphabet so every implementation encodes the
// signed message identically.
func TestPeerRefusesUnencodableIDsAndUnknownRoles(t *testing.T) {
	s, _ := approvalsig.NewPeerSigner(approvalsig.RoleJevVerdict, testSigner())
	c := mustChallenge(t)
	for _, id := range []string{"", "a\"b", "a\x00b", "a b", "<id>", string(bytes.Repeat([]byte("a"), 129))} {
		if _, err := s.Sign(c, id, nil); err == nil {
			t.Errorf("signed id %q", id)
		}
	}
	if _, err := approvalsig.NewPeerSigner("allow.once", testSigner()); err == nil {
		t.Fatal("a peer signer was made for a grant kind")
	}
}

// No ordinary seal can produce a peer signature: Seal refuses every peer
// role, so a verb that seals a kind it was given cannot be turned into one.
func TestSealRefusesPeerKinds(t *testing.T) {
	defer approvalsigtest.Use()()
	for _, role := range []approvalsig.Role{approvalsig.RoleBroker, approvalsig.RoleHook, approvalsig.RoleLaneSession, approvalsig.RoleJevVerdict} {
		if _, err := approvalsig.Seal(string(role), struct{}{}); err == nil {
			t.Errorf("Seal produced a %s signature", role)
		}
		if _, err := approvalsig.SealConfirmed(string(role), struct{}{}, "summary"); err == nil {
			t.Errorf("SealConfirmed produced a %s signature", role)
		}
	}
}

// LaneSessionVector is a fixed lane.session signature by the tests' key. The
// Rust vault helper checks the same vector, so both sides are known to build
// the signed message byte for byte alike.
const laneSessionVector = "v2.A_-exZe3PKU0WvnFlHm3Tf74vHXMlEdoM9eju4X82o1NT8UUn-5TJxpom7yIX4dtFZlRt8TbzY3zVzSY3HfpDw"

func TestLaneSessionSignatureVector(t *testing.T) {
	lane, _ := approvalsig.NewPeerSigner(approvalsig.RoleLaneSession, testSigner())
	var c approvalsig.Challenge
	copy(c[:], bytes.Repeat([]byte{1}, 32))
	payload := append(bytes.Repeat([]byte{2}, 32), `{"account":"openai"}`...)
	if sig, err := lane.Sign(c, "appr-1", payload); err != nil || sig != laneSessionVector {
		t.Fatalf("the lane.session encoding changed: %s %v; update the Rust helper's vector with it", sig, err)
	}
}

func TestLaneSessionSealsOnlyToTheSignedKey(t *testing.T) {
	lane, _ := approvalsig.NewPeerSigner(approvalsig.RoleLaneSession, testSigner())
	c := mustChallenge(t)
	held := []byte(`{"account":"openai","agent":"codex"}`)
	offer, session, err := approvalsig.OfferSession(lane, c, "appr-1", held)
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte("sealed-" + "material")
	box, err := approvalsig.SealToSession(pinOnly(), c, "appr-1", held, offer, secret)
	if err != nil {
		t.Fatalf("a genuine offer was refused: %v", err)
	}
	if bytes.Contains(box, secret) {
		t.Fatal("the box carries the plaintext")
	}
	got, err := session.Open("appr-1", box)
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("the lane could not open its box: %v", err)
	}
	if _, err := session.Open("appr-2", box); err == nil {
		t.Fatal("a box opened for another approval")
	}
	tampered := bytes.Clone(box)
	tampered[len(tampered)-1] ^= 1
	if _, err := session.Open("appr-1", tampered); err == nil {
		t.Fatal("a tampered box opened")
	}

	// An impostor's offer: a key of its own, signed by a key that is not
	// the pinned one, or a genuine offer for other held fields or another
	// challenge. Nothing is sealed to any of them.
	impostor, _ := approvalsig.NewPeerSigner(approvalsig.RoleLaneSession, otherSigner())
	forged, _, _ := approvalsig.OfferSession(impostor, c, "appr-1", held)
	for name, try := range map[string]func() error{
		"forged offer": func() error {
			_, err := approvalsig.SealToSession(pinOnly(), c, "appr-1", held, forged, secret)
			return err
		},
		"other held fields": func() error {
			_, err := approvalsig.SealToSession(pinOnly(), c, "appr-1", []byte(`{"account":"aws"}`), offer, secret)
			return err
		},
		"replayed offer": func() error {
			_, err := approvalsig.SealToSession(pinOnly(), mustChallenge(t), "appr-1", held, offer, secret)
			return err
		},
		"other approval": func() error {
			_, err := approvalsig.SealToSession(pinOnly(), c, "appr-9", held, offer, secret)
			return err
		},
	} {
		if try() == nil {
			t.Errorf("sealed a secret to a %s", name)
		}
	}
}

// The process-key offer helpers are the explicit-signer ones over the
// installed key: an offer the process signed checks and seals; one signed by
// another key does not, and is checked before anything is sealed.
func TestProcessOfferChecksBeforeSealing(t *testing.T) {
	defer approvalsigtest.Use()()
	c := mustChallenge(t)
	held := []byte(`{"account":"openai"}`)
	offer, session, err := approvalsig.OfferProcessSession(c, "appr-1", held)
	if err != nil {
		t.Fatal(err)
	}
	if err := approvalsig.CheckProcessOffer(c, "appr-1", held, offer); err != nil {
		t.Fatalf("the process's own offer did not check: %v", err)
	}
	box, err := approvalsig.SealToProcessOffer(c, "appr-1", held, offer, []byte("s"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := session.Open("appr-1", box); err != nil || string(got) != "s" {
		t.Fatalf("open = %q, %v", got, err)
	}
	impostor, _ := approvalsig.NewPeerSigner(approvalsig.RoleLaneSession, otherSigner())
	forged, _, _ := approvalsig.OfferSession(impostor, c, "appr-1", held)
	if approvalsig.CheckProcessOffer(c, "appr-1", held, forged) == nil {
		t.Fatal("an offer signed by another key checked")
	}
	if _, err := approvalsig.SealToProcessOffer(c, "appr-1", held, forged, []byte("s")); err == nil {
		t.Fatal("sealed to an offer signed by another key")
	}
}
