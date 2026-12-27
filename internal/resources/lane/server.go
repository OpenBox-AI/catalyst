// Package lane serves the resource lane's API on a unix socket. It reads each
// caller's PID from the socket, checks the protocol version, and hands the
// request to a Handler (the resource manager).
package lane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
)

// Handler answers one request. peer is the PID the kernel reports for the
// other end of the socket (0 when unknown), never what the request claims.
type Handler interface {
	HandleCtx(ctx context.Context, path string, peer int, req api.Req) (any, error)
}

// ApprovalPending is an error a Handler returns when a request waits for the
// developer: the client is told the approval to wait on.
type ApprovalPending interface {
	error
	PendingApprovalID() string
}

// ErrRunning is returned when another lane already holds dir.
var ErrRunning = errors.New("resource lane: another lane is already serving this directory")

// Serve takes the lane lock in dir and serves h on dir's socket until ctx
// ends. A second lane gets ErrRunning and leaves the first one's socket alone.
func Serve(ctx context.Context, dir string, h Handler) error {
	unlock, err := Lock(dir)
	if err != nil {
		return err
	}
	defer unlock()
	return ServeLocked(ctx, dir, h)
}

// Lock makes dir (0700) and takes the lane lock in it, for a lane that must
// hold it before it starts work of its own: the resource manager sweeps,
// pauses and writes its state only while it holds the lock. A second lane gets
// ErrRunning.
func Lock(dir string) (unlock func(), err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("resource lane: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("resource lane: %w", err)
	}
	lock := flock.New(filepath.Join(dir, LockName))
	ok, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("resource lane: lock: %w", err)
	}
	if !ok {
		return nil, ErrRunning
	}
	return func() { _ = lock.Unlock() }, nil
}

// ServeLocked serves h on dir's socket until ctx ends, for a caller that
// holds the lane lock (Lock).
func ServeLocked(ctx context.Context, dir string, h Handler) error {
	sock := SocketPath(dir)
	// Only the lock holder removes the socket: it is a dead lane's, or none.
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return fmt.Errorf("resource lane: listen %s: %w", sock, err)
	}
	// Only this user can talk to the lane. Windows takes that from the folder, and the
	// caller's account is checked too (sysinfo.PeerPID).
	if runtime.GOOS != "windows" {
		if err := os.Chmod(sock, 0o600); err != nil {
			ln.Close()
			return fmt.Errorf("resource lane: chmod socket: %w", err)
		}
	}
	defer os.Remove(sock)
	// IdleTimeout: a connection kept open between requests is how a process
	// outlives its identity check (see sysinfo.PeerFrom); none needs to idle.
	fw := newFreezeWatch(ctx)
	connCtx := func(ctx context.Context, c net.Conn) context.Context {
		ctx = sysinfo.WithPeer(ctx, c)
		if fw.justThawed() {
			ctx = sysinfo.MarkSuspect(ctx)
		}
		return ctx
	}
	srv := &http.Server{Handler: HTTPHandler(h), ConnContext: connCtx,
		ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// HTTPHandler adapts h to the wire: version check, POST with a JSON body,
// and the caller proved from the socket.
func HTTPHandler(h Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if v := r.Header.Get(api.VersionHeader); v != strconv.Itoa(api.Version) {
			writeJSON(w, http.StatusConflict, api.Error{Error: fmt.Sprintf(
				"this client speaks resource API version %s and the lane speaks %d; run `openbox init` again to restart the lane",
				orNone(v), api.Version)})
			return
		}
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, api.Error{Error: "POST only"})
			return
		}
		var req api.Req
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, api.Error{Error: "bad request: " + err.Error()})
			return
		}
		resp, err := h.HandleCtx(r.Context(), r.URL.Path, sysinfo.PeerFrom(r.Context()), req)
		var pending ApprovalPending
		switch {
		case errors.As(err, &pending):
			writeJSON(w, http.StatusAccepted, api.Error{Error: pending.Error(), ApprovalID: pending.PendingApprovalID()})
		case err != nil:
			writeJSON(w, http.StatusBadRequest, api.Error{Error: err.Error()})
		default:
			writeJSON(w, http.StatusOK, resp)
		}
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func orNone(v string) string {
	if v == "" {
		return "none"
	}
	return v
}

// freezeWatch notices the lane having been frozen (kill -STOP, or the Mac
// asleep): a beat every half second that comes late. Connections accepted just
// after are suspect (see sysinfo.PeerSuspect).
type freezeWatch struct {
	mu       sync.Mutex
	last     time.Time // the last beat (monotonic)
	thawedAt time.Time // when a late beat was last seen
}

const (
	freezeBeat  = 500 * time.Millisecond
	freezeGap   = 2 * time.Second // a beat this late means the process was not running
	freezeAfter = 2 * time.Second // how long connections stay suspect after
)

func newFreezeWatch(ctx context.Context) *freezeWatch {
	fw := &freezeWatch{last: time.Now()}
	go func() {
		t := time.NewTicker(freezeBeat)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				fw.beat(time.Now())
			}
		}
	}()
	return fw
}

func (fw *freezeWatch) beat(now time.Time) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if now.Sub(fw.last) > freezeGap {
		fw.thawedAt = now
	}
	fw.last = now
}

// justThawed: the process was frozen and has just resumed, whether or not the
// beat has run since (accepting may come first).
func (fw *freezeWatch) justThawed() bool {
	now := time.Now()
	fw.mu.Lock()
	defer fw.mu.Unlock()
	return now.Sub(fw.last) > freezeGap || (!fw.thawedAt.IsZero() && now.Sub(fw.thawedAt) < freezeAfter)
}
