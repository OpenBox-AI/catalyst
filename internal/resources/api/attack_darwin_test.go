package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

func TestMain(m *testing.M) {
	approvalsigtest.ExecSwapMain()
	os.Exit(m.Run())
}

// A process that stands on the lane's socket and then becomes the genuine
// OpenBox must receive no secret material from a vault answer. The impostor
// speaks the protocol: a well-formed offer, signed with a key that is not the
// pinned one. The client refuses at the offer's signature, before it reads or
// seals anything.
func TestExecSwapImpostorLaneReceivesNoSecret(t *testing.T) {
	defer approvalsigtest.Use()()
	var zero approvalsig.Challenge
	impostor := laneKey(7)
	offer, _, err := approvalsig.OfferSession(impostor, zero, "a1", heldAsk)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(OfferResp{Key: offer.Key, Sig: offer.Sig, Held: heldAsk})
	sock := filepath.Join(approvalsigtest.ShortSocketDir(t), "lane.sock")
	record := approvalsigtest.ImpostorListener(t, sock,
		[]byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: "+strconv.Itoa(len(body))+"\r\n\r\n"+string(body)))
	old := SocketPath
	SocketPath = sock
	defer func() { SocketPath = old }()

	// The real sequence: ask for the lane's key, and seal and send the
	// secret only if the offer checks.
	canary := "exec" + "swap-" + "canary-" + "material"
	target, err := OfferFor(5*time.Second, "a1")
	if err == nil {
		if box, err := target.Seal([]byte(canary)); err == nil {
			_ = CallTimeout(5*time.Second, "/vault/answer", Req{ApprovalID: "a1", Sealed: box}, nil)
		}
		t.Fatal("the client accepted an offer from an exec-swap impostor")
	}
	if !errors.Is(err, ErrNotDaemon) || !errors.Is(err, approvalsig.ErrPeer) {
		t.Fatalf("refused for another reason than the offer's signature: %v", err)
	}

	// Give the impostor's helper time to write down what it received.
	deadline := time.Now().Add(5 * time.Second)
	var got []byte
	for time.Now().Before(deadline) {
		if got, err = os.ReadFile(record); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !bytes.Contains(got, []byte("/vault/offer")) {
		t.Fatalf("the offer request never reached the socket, so this test proves nothing (%d bytes received)", len(got))
	}
	if bytes.Contains(got, []byte(canary)) {
		t.Fatalf("an exec-swap impostor on the lane socket received the secret (%d bytes received)", len(got))
	}
}
