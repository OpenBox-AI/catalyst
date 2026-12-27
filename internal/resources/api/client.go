package api

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

// ErrDaemonDown means nothing answered on the socket.
var ErrDaemonDown = errors.New("the OpenBox resource lane is not running")

// ErrVersion means the daemon speaks another protocol version.
var ErrVersion = errors.New("the OpenBox resource lane is a different version")

// NeedsApproval is returned when a privileged request waits for a click in the app.
type NeedsApproval struct {
	ID      string
	Message string
}

func (e *NeedsApproval) Error() string { return e.Message }

func client(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", SocketPath)
		}},
	}
}

// ErrNotDaemon: the other end of the socket did not prove it is the OpenBox resource lane.
var ErrNotDaemon = errors.New("not the OpenBox resource lane")

// Call sends req to path and decodes the answer into out (if not nil).
func Call(path string, req any, out any) error { return CallTimeout(5*time.Second, path, req, out) }

func CallTimeout(timeout time.Duration, path string, req any, out any) error {
	return call(client(timeout), timeout, path, req, out)
}

// SealTarget is a held vault request the lane offered to take a secret for: its key,
// checked against the pinned approval key for this client's challenge and approval id.
// Anything that stands on the socket in the lane's place cannot sign one, so a secret
// sealed to it reaches only the lane.
type SealTarget struct {
	challenge approvalsig.Challenge
	id        string
	offer     approvalsig.Offer
	// Held is the request as the lane holds it, signed with the offer: what a prompt shows.
	Held []byte
}

// OfferFor asks the lane for a key to seal approval id's secret to, and checks it before
// returning: nothing secret has been read or sent when it fails.
func OfferFor(timeout time.Duration, id string) (*SealTarget, error) {
	c, err := approvalsig.NewChallenge()
	if err != nil {
		return nil, err
	}
	var o OfferResp
	if err := CallTimeout(timeout, "/vault/offer", Req{Via: "cli", ApprovalID: id, Challenge: hex.EncodeToString(c[:])}, &o); err != nil {
		return nil, err
	}
	offer := approvalsig.Offer{Key: o.Key, Sig: o.Sig}
	if err := approvalsig.CheckProcessOffer(c, id, o.Held, offer); err != nil {
		return nil, fmt.Errorf("%w: the resource lane socket did not prove it is OpenBox's (%w); nothing was sent. Something may be listening in its place: run `openbox init` again", ErrNotDaemon, err)
	}
	return &SealTarget{challenge: c, id: id, offer: offer, Held: o.Held}, nil
}

// Seal seals plaintext for the lane's key alone.
func (t *SealTarget) Seal(plaintext []byte) ([]byte, error) {
	return approvalsig.SealToProcessOffer(t.challenge, t.id, t.Held, t.offer, plaintext)
}

func call(cl *http.Client, timeout time.Duration, path string, req any, out any) error {
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	hr, _ := http.NewRequest(http.MethodPost, "http://openbox-resources"+path, bytes.NewReader(b))
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set(VersionHeader, strconv.Itoa(Version))
	resp, err := cl.Do(hr)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return fmt.Errorf("the OpenBox resource lane did not answer in %s", timeout)
		}
		return ErrDaemonDown
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		if out != nil {
			return json.NewDecoder(resp.Body).Decode(out)
		}
		return nil
	case http.StatusConflict:
		var e Error
		_ = json.NewDecoder(resp.Body).Decode(&e)
		return fmt.Errorf("%w: %s", ErrVersion, e.Error)
	case http.StatusAccepted:
		var e Error
		_ = json.NewDecoder(resp.Body).Decode(&e)
		return &NeedsApproval{ID: e.ApprovalID, Message: e.Error}
	default:
		var e Error
		_ = json.NewDecoder(resp.Body).Decode(&e)
		if e.Error == "" {
			e.Error = resp.Status
		}
		return errors.New(e.Error)
	}
}

// SocketPath is the resource lane's socket. The CLI and the hooks set it from
// the OpenBox home before calling; a client with none set reaches nothing.
var SocketPath string
