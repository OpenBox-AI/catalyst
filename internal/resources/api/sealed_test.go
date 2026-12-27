//go:build darwin || linux

package api

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

// fakeLane serves the lane socket with offer for every /vault/offer.
func fakeLane(t *testing.T, offer func(c approvalsig.Challenge, id string) OfferResp) {
	t.Helper()
	sock := filepath.Join(approvalsigtest.ShortSocketDir(t), "lane.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req Req
		_ = json.NewDecoder(r.Body).Decode(&req)
		raw, _ := hex.DecodeString(req.Challenge)
		var c approvalsig.Challenge
		copy(c[:], raw)
		_ = json.NewEncoder(w).Encode(offer(c, req.ApprovalID))
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	old := SocketPath
	SocketPath = sock
	t.Cleanup(func() { SocketPath = old })
}

func laneKey(seed byte) *approvalsig.PeerSigner {
	sk := approvalsigtest.PrivateKey
	if seed != 0 {
		sk = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
	}
	p, _ := approvalsig.NewPeerSigner(approvalsig.RoleLaneSession, approvalsig.NewEd25519(
		func() (ed25519.PrivateKey, error) { return sk, nil },
		func() (ed25519.PublicKey, error) { return sk.Public().(ed25519.PublicKey), nil }))
	return p
}

var heldAsk = []byte(`{"account":"openai","agent":"codex"}`)

// The client seals only to an offer the pinned key signed for its own
// challenge and the approval it asked about. The pinned-key fake is the
// control: it proves the fake speaks the protocol and that its session
// opens what the client sealed.
func TestOfferForChecksTheLanesKey(t *testing.T) {
	defer approvalsigtest.Use()()
	stale, _ := approvalsig.NewChallenge()
	for _, tc := range []struct {
		name string
		sign func(c approvalsig.Challenge, id string) (OfferResp, *approvalsig.Session)
		want bool
	}{
		{"control: signed with the pinned key", func(c approvalsig.Challenge, id string) (OfferResp, *approvalsig.Session) {
			o, s, _ := approvalsig.OfferSession(laneKey(0), c, id, heldAsk)
			return OfferResp{Key: o.Key, Sig: o.Sig, Held: heldAsk}, s
		}, true},
		{"signed with another key", func(c approvalsig.Challenge, id string) (OfferResp, *approvalsig.Session) {
			o, s, _ := approvalsig.OfferSession(laneKey(7), c, id, heldAsk)
			return OfferResp{Key: o.Key, Sig: o.Sig, Held: heldAsk}, s
		}, false},
		{"signed over another challenge", func(_ approvalsig.Challenge, id string) (OfferResp, *approvalsig.Session) {
			o, s, _ := approvalsig.OfferSession(laneKey(0), stale, id, heldAsk)
			return OfferResp{Key: o.Key, Sig: o.Sig, Held: heldAsk}, s
		}, false},
		{"signed for another approval", func(c approvalsig.Challenge, _ string) (OfferResp, *approvalsig.Session) {
			o, s, _ := approvalsig.OfferSession(laneKey(0), c, "other", heldAsk)
			return OfferResp{Key: o.Key, Sig: o.Sig, Held: heldAsk}, s
		}, false},
		{"held fields changed after signing", func(c approvalsig.Challenge, id string) (OfferResp, *approvalsig.Session) {
			o, s, _ := approvalsig.OfferSession(laneKey(0), c, id, heldAsk)
			return OfferResp{Key: o.Key, Sig: o.Sig, Held: []byte(`{"account":"aws","agent":"codex"}`)}, s
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var session *approvalsig.Session
			fakeLane(t, func(c approvalsig.Challenge, id string) OfferResp {
				o, s := tc.sign(c, id)
				session = s
				return o
			})
			target, err := OfferFor(5*time.Second, "a1")
			if got := err == nil; got != tc.want {
				t.Fatalf("offer accepted = %v (%v), want %v", got, err, tc.want)
			}
			if !tc.want {
				return
			}
			if !bytes.Equal(target.Held, heldAsk) {
				t.Fatalf("held = %s", target.Held)
			}
			box, err := target.Seal([]byte("sealed-" + "material"))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := session.Open("a1", box); err != nil || string(got) != "sealed-"+"material" {
				t.Fatalf("the lane's session did not open the box: %v", err)
			}
		})
	}
}
