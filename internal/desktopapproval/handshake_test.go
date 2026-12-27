//go:build darwin || linux

package desktopapproval

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

// strangerKey is a key that is not the pinned one: what an impostor that
// speaks the protocol but cannot read the approval key signs with.
func strangerKey() approvalsig.Signer {
	sk := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, ed25519.SeedSize))
	return approvalsig.NewEd25519(
		func() (ed25519.PrivateKey, error) { return sk, nil },
		func() (ed25519.PublicKey, error) { return sk.Public().(ed25519.PublicKey), nil })
}

func testKey() approvalsig.Signer {
	return approvalsig.NewEd25519(
		func() (ed25519.PrivateKey, error) { return approvalsigtest.PrivateKey, nil },
		func() (ed25519.PublicKey, error) { return approvalsigtest.PublicKey, nil })
}

func peer(t *testing.T, role approvalsig.Role, key approvalsig.Signer) *approvalsig.PeerSigner {
	t.Helper()
	p, err := approvalsig.NewPeerSigner(role, key)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// listenOn serves every connection on home's approval socket with handle.
func listenOn(t *testing.T, home string, handle func(*net.UnixConn)) {
	t.Helper()
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(home, socketName), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.AcceptUnix()
			if err != nil {
				return
			}
			go handle(c)
		}
	}()
}

// genuineBroker serves home with a real broker over the process key; show
// counts the dialogs it was asked to display and answers approve.
func genuineBroker(t *testing.T, home string, approve bool) *atomic.Int32 {
	t.Helper()
	var shown atomic.Int32
	b := newBroker(approvalsig.ProcessPeerSigner(approvalsig.RoleBroker), func(context.Context, request) bool {
		shown.Add(1)
		return approve
	})
	listenOn(t, home, func(c *net.UnixConn) { b.serve(context.Background(), c) })
	return &shown
}

// fakeBroker speaks the protocol and answers every request with answer(req,
// hookChallenge), whatever the hook sent.
func fakeBroker(t *testing.T, home string, answer func(req []byte, c approvalsig.Challenge) signedReply) {
	t.Helper()
	listenOn(t, home, func(c *net.UnixConn) {
		defer c.Close()
		mine, _ := approvalsig.NewChallenge()
		_ = json.NewEncoder(c).Encode(hello{Challenge: encodeChallenge(mine)})
		in, err := frame[signedRequest](c)
		if err != nil {
			return
		}
		hc, ok := decodeChallenge(in.Challenge)
		if !ok {
			return
		}
		_ = json.NewEncoder(c).Encode(answer(in.Request, hc))
	})
}

func signAnswer(t *testing.T, key approvalsig.Signer, c approvalsig.Challenge, req []byte, result string) signedReply {
	t.Helper()
	sig, err := peer(t, approvalsig.RoleBroker, key).Sign(c, peerID, approvalsig.AnswerPayload(req, []byte(result)))
	if err != nil {
		t.Fatal(err)
	}
	return signedReply{Result: result, Sig: sig}
}

func hold(home string) bool {
	r := example()
	return (Client{Home: home}).Hold(context.Background(), r.Action, r.Attempt, r.Tool, r.Summary)
}

func TestGenuineHookAndBrokerApprove(t *testing.T) {
	defer approvalsigtest.Use()()
	home := approvalsigtest.ShortSocketDir(t)
	shown := genuineBroker(t, home, true)
	if !hold(home) {
		t.Fatal("a genuine hook and broker pair did not approve")
	}
	if shown.Load() != 1 {
		t.Fatalf("dialogs shown = %d, want 1", shown.Load())
	}
}

// The broker outlives the install: started before there is a key it blocks
// without a dialog, then serves the key an install makes, and the one a later
// install makes in its place, without a restart.
func TestBrokerFollowsTheInstalledKey(t *testing.T) {
	var key atomic.Pointer[ed25519.PrivateKey]
	var locked atomic.Bool
	load := func() (ed25519.PrivateKey, error) {
		if k := key.Load(); k != nil {
			return *k, nil
		}
		return nil, errors.New("no key")
	}
	defer approvalsig.SetSigner(approvalsig.NewEd25519(func() (ed25519.PrivateKey, error) {
		if locked.Load() {
			return nil, errors.New("locked")
		}
		return load()
	}, func() (ed25519.PublicKey, error) {
		sk, err := load()
		if err != nil {
			return nil, err
		}
		return sk.Public().(ed25519.PublicKey), nil
	}))()
	home := approvalsigtest.ShortSocketDir(t)
	shown := genuineBroker(t, home, true)
	if hold(home) || shown.Load() != 0 {
		t.Fatalf("with no key: %d dialogs", shown.Load())
	}
	for i := range 2 {
		sk, err := approvalsig.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		key.Store(&sk)
		r := example()
		r.Session = fmt.Sprintf("session-%d", i)
		// A hook is a new process each time: it holds only the key now pinned.
		hook := approvalsig.NewEd25519(func() (ed25519.PrivateKey, error) { return sk, nil },
			func() (ed25519.PublicKey, error) { return sk.Public().(ed25519.PublicKey), nil })
		// The Keychain can lock between the hook's signature and the broker's.
		locked.Store(true)
		if got := impostorHook(t, home, r, hook, nil); got != "blocked" || shown.Load() != int32(i) {
			t.Fatalf("a broker that cannot sign showed a choice: %q, %d dialogs", got, shown.Load())
		}
		locked.Store(false)
		if got := impostorHook(t, home, r, hook, nil); got != "approved" {
			t.Fatalf("install %d: the broker answered a genuine hook %q", i+1, got)
		}
	}
}

// The hook accepts an answer only when it is signed with the pinned key over
// its own challenge and its own request. The test-key fake is the control:
// it proves the fake speaks the protocol, so each refusal is the signature's.
func TestHookAcceptsOnlyAnAnswerSignedForItsRequest(t *testing.T) {
	defer approvalsigtest.Use()()
	benign := []byte(`{"Op":"hold","Summary":"ls"}`)
	for name, tc := range map[string]struct {
		answer func(t *testing.T, req []byte, c approvalsig.Challenge) signedReply
		want   bool
	}{
		"control: signed with the pinned key": {func(t *testing.T, req []byte, c approvalsig.Challenge) signedReply {
			return signAnswer(t, testKey(), c, req, "approved")
		}, true},
		"signed with another key": {func(t *testing.T, req []byte, c approvalsig.Challenge) signedReply {
			return signAnswer(t, strangerKey(), c, req, "approved")
		}, false},
		"answer to another request": {func(t *testing.T, _ []byte, c approvalsig.Challenge) signedReply {
			return signAnswer(t, testKey(), c, benign, "approved")
		}, false},
		"result changed after signing": {func(t *testing.T, req []byte, c approvalsig.Challenge) signedReply {
			r := signAnswer(t, testKey(), c, req, "blocked")
			r.Result = "approved"
			return r
		}, false},
		"unsigned": {func(*testing.T, []byte, approvalsig.Challenge) signedReply {
			return signedReply{Result: "approved"}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			home := approvalsigtest.ShortSocketDir(t)
			fakeBroker(t, home, func(req []byte, c approvalsig.Challenge) signedReply { return tc.answer(t, req, c) })
			if got := hold(home); got != tc.want {
				t.Fatalf("hold = %v, want %v", got, tc.want)
			}
		})
	}
}

// A genuine answer from an earlier exchange, replayed for the same request,
// does not verify against the new exchange's challenge.
func TestHookRefusesAReplayedAnswer(t *testing.T) {
	defer approvalsigtest.Use()()
	home := approvalsigtest.ShortSocketDir(t)
	var first atomic.Pointer[signedReply]
	fakeBroker(t, home, func(req []byte, c approvalsig.Challenge) signedReply {
		if r := first.Load(); r != nil {
			return *r
		}
		r := signAnswer(t, testKey(), c, req, "approved")
		first.Store(&r)
		return r
	})
	if !hold(home) {
		t.Fatal("control: the first, genuine exchange did not approve")
	}
	if hold(home) {
		t.Fatal("the hook accepted a replayed answer")
	}
}

// impostorHook connects to the broker, reads its challenge and sends req
// signed by key over the challenge sign returns (the broker's own, or a
// stale one), and returns the broker's result.
func impostorHook(t *testing.T, home string, req request, key approvalsig.Signer, stale *approvalsig.Challenge) string {
	t.Helper()
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: filepath.Join(home, socketName), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	h, err := frame[hello](conn)
	if err != nil {
		t.Fatal(err)
	}
	bc, ok := decodeChallenge(h.Challenge)
	if !ok {
		t.Fatal("the broker sent no challenge")
	}
	if stale != nil {
		bc = *stale
	}
	raw, _ := json.Marshal(req)
	sig, err := peer(t, approvalsig.RoleHook, key).Sign(bc, peerID, raw)
	if err != nil {
		t.Fatal(err)
	}
	mine, _ := approvalsig.NewChallenge()
	_ = json.NewEncoder(conn).Encode(signedRequest{Challenge: encodeChallenge(mine), Request: raw, Sig: sig})
	got, err := frame[signedReply](conn)
	if err != nil {
		return ""
	}
	return got.Result
}

// The broker shows a request only when it is signed with the pinned key over
// the broker's challenge for this connection.
func TestBrokerShowsOnlyASignedRequest(t *testing.T) {
	defer approvalsigtest.Use()()
	stale, _ := approvalsig.NewChallenge()
	forged := example()
	forged.Summary = "a summary the impostor chose"
	for name, tc := range map[string]struct {
		key   approvalsig.Signer
		stale *approvalsig.Challenge
		shown int32
	}{
		"control: signed with the pinned key": {testKey(), nil, 1},
		"signed with another key":             {strangerKey(), nil, 0},
		"signed over a stale challenge":       {testKey(), &stale, 0},
	} {
		t.Run(name, func(t *testing.T) {
			home := approvalsigtest.ShortSocketDir(t)
			shown := genuineBroker(t, home, false)
			impostorHook(t, home, forged, tc.key, tc.stale)
			if got := shown.Load(); got != tc.shown {
				t.Fatalf("dialogs shown = %d, want %d", got, tc.shown)
			}
		})
	}
}

// A hook still on the old protocol (a bare request, no signature) is
// refused without a dialog, and a hook facing a broker still on the old
// protocol (which waits for the request and sends no challenge) gets no
// approval.
func TestMixedVersionsFailClosed(t *testing.T) {
	defer approvalsigtest.Use()()
	home := approvalsigtest.ShortSocketDir(t)
	shown := genuineBroker(t, home, true)
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: filepath.Join(home, socketName), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_ = json.NewEncoder(conn).Encode(example())
	_, _ = frame[hello](conn)
	got, _ := frame[signedReply](conn)
	conn.Close()
	if shown.Load() != 0 || got.Result == "approved" {
		t.Fatalf("an old-protocol hook got %q with %d dialogs", got.Result, shown.Load())
	}

	old := approvalsigtest.ShortSocketDir(t)
	listenOn(t, old, func(c *net.UnixConn) {
		defer c.Close()
		if _, err := frame[request](c); err == nil {
			_ = json.NewEncoder(c).Encode(reply{Result: "allow"})
		}
	})
	r := example()
	if (Client{Home: old}).Take(context.Background(), r.Action, "retry") {
		t.Fatal("a hook took an approval from an old-protocol broker")
	}
}
