package desktopapproval

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

func TestMain(m *testing.M) {
	approvalsigtest.ExecSwapMain()
	os.Exit(m.Run())
}

// A process that stands on approval.sock and then becomes the genuine
// OpenBox must not be able to answer for the broker: the hook keeps the
// action blocked. The impostor speaks the protocol (a hello, then an
// "approved" answer signed with a key that is not the pinned one), so the
// hook gets as far as sending its signed request, and refuses at the
// answer's signature.
func TestExecSwapImpostorBrokerCannotApprove(t *testing.T) {
	defer approvalsigtest.Use()()
	home := approvalsigtest.ShortSocketDir(t)
	var zero approvalsig.Challenge
	h, _ := json.Marshal(hello{Challenge: encodeChallenge(zero)})
	forged, err := peer(t, approvalsig.RoleBroker, strangerKey()).Sign(zero, peerID, []byte("approved"))
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := json.Marshal(signedReply{Result: "approved", Sig: forged})
	record := approvalsigtest.ImpostorServer(t, filepath.Join(home, socketName), append(h, '\n'), append(answer, '\n'))
	r := example()
	if (Client{Home: home}).Hold(context.Background(), r.Action, r.Attempt, r.Tool, r.Summary) {
		t.Fatalf("the hook accepted an approval from an exec-swap impostor on %s", socketName)
	}
	got := waitRecord(t, record)
	var sent signedRequest
	if json.Unmarshal(bytes.TrimSpace(got), &sent) != nil || sent.Sig == "" {
		t.Fatalf("the hook never sent its signed request, so it refused on framing, not on the answer's signature (%d bytes)", len(got))
	}
}

func waitRecord(t *testing.T, record string) []byte {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got, err := os.ReadFile(record); err == nil {
			return got
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the impostor recorded nothing")
	return nil
}

// A process that sends a hold and then becomes the genuine OpenBox must not
// be able to choose what the approval dialog shows. Its request carries no
// signature over the broker's challenge, so the broker refuses it whatever
// process now stands at the socket's other end; TestBrokerShowsOnlyASignedRequest
// covers an impostor that speaks the protocol.
func TestExecSwapImpostorHookCannotChooseDialogText(t *testing.T) {
	defer approvalsigtest.Use()()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sock := filepath.Join(approvalsigtest.ShortSocketDir(t), socketName)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	// A well-formed signed request, signed with a key that is not the pinned
	// one: the broker can refuse it only at the signature.
	forged := example()
	forged.Summary = "a summary the impostor chose"
	raw, _ := json.Marshal(forged)
	var zero approvalsig.Challenge
	sig, err := peer(t, approvalsig.RoleHook, strangerKey()).Sign(zero, peerID, raw)
	if err != nil {
		t.Fatal(err)
	}
	line, _ := json.Marshal(signedRequest{Challenge: encodeChallenge(zero), Request: raw, Sig: sig})
	approvalsigtest.ImpostorDial(t, sock, append(line, '\n'))
	conn, err := l.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	var shown atomic.Value
	b := newBroker(approvalsig.ProcessPeerSigner(approvalsig.RoleBroker), func(_ context.Context, r request) bool {
		shown.Store(r.Summary)
		return false
	})
	b.serve(ctx, conn)
	if got, _ := shown.Load().(string); got != "" {
		t.Fatalf("the broker showed %q for an exec-swap impostor's request", got)
	}
}
