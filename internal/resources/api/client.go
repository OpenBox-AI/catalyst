//go:build darwin || linux

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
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

func client(timeout time.Duration, verify bool) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", SocketPath)
			if err != nil || !verify {
				return c, err
			}
			if err := verifyDaemon(c); err != nil {
				c.Close()
				return nil, err
			}
			return c, nil
		}},
	}
}

// ErrNotDaemon: the socket is served by something other than the OpenBox resource lane.
var ErrNotDaemon = errors.New("not the OpenBox resource lane")

// verifyDaemon checks that the process serving the socket runs this very executable: the
// daemon is the same signed binary as the helper the app runs. The socket's folder belongs to
// the user, so anything running as the user could move the socket aside and listen in its
// place, to read what the app sends.
//
// The same binary may sit at two paths: the lane runs the installed engine
// (~/.local/bin/openbox) while the app runs the copy inside its bundle, which setup installed
// from. A peer at another path is accepted only when its file holds exactly these bytes.
func verifyDaemon(c net.Conn) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if r, err := filepath.EvalSymlinks(self); err == nil {
		self = r
	}
	pid := sysinfo.PeerPID(c)
	peer := sysinfo.ExePath(pid)
	if r, err := filepath.EvalSymlinks(peer); err == nil {
		peer = r
	}
	if pid <= 0 || peer == "" || (peer != self && !sameContents(self, peer)) {
		return fmt.Errorf("%w: the resource lane socket is served by pid %d (%s), not by %s; nothing was sent. Something may be listening in its place: run `openbox init` again", ErrNotDaemon, pid, or(peer, "unknown"), self)
	}
	return nil
}

// sameContents reports whether two regular files hold the same bytes. Any error (a missing
// file, a link, a folder) compares unequal.
func sameContents(a, b string) bool {
	digest := func(path string) (int64, []byte, bool) {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return 0, nil, false
		}
		f, err := os.Open(path)
		if err != nil {
			return 0, nil, false
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return 0, nil, false
		}
		return info.Size(), h.Sum(nil), true
	}
	sa, da, ok := digest(a)
	if !ok {
		return false
	}
	sb, db, ok := digest(b)
	return ok && sa == sb && bytes.Equal(da, db)
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// Call sends req to path and decodes the answer into out (if not nil).
func Call(path string, req any, out any) error { return CallTimeout(5*time.Second, path, req, out) }

func CallTimeout(timeout time.Duration, path string, req any, out any) error {
	return call(client(timeout, false), timeout, path, req, out)
}

// CallDaemon is CallTimeout for a request that carries a secret or changes the vault: it is
// sent only to the resource lane itself (see verifyDaemon).
func CallDaemon(timeout time.Duration, path string, req any, out any) error {
	return call(client(timeout, true), timeout, path, req, out)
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
		if errors.Is(err, ErrNotDaemon) {
			var ue *url.Error
			if errors.As(err, &ue) {
				return ue.Err
			}
			return err
		}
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
