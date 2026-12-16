// Package memhttptest serves HTTP over in-memory pipes, for hosts that deny
// bind. A panic in one test kills the whole test binary, so every test
// declared after the panicking one never runs and reports neither pass nor
// fail. Behaviour that depends on a write deadline firing against a stalled
// reader; gateway's writeIdleTimeout, for one; cannot be regression-tested
// here.
//   - A child process.
//   - Code that builds ITS OWN http.Transport.
package memhttptest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/test/bufconn"
)

// TB is the slice of *testing.T these helpers use.
type TB interface {
	Helper()
	Cleanup(func())
	Fatalf(format string, args ...any)
	Skipf(format string, args ...any)
}

// Synthetic HTTP addresses use port numbers above the TCP range. The test
// transport intercepts them before dialing, so neither a live listener nor a
// closed registry entry can shadow a real local server.
const maxTCPPort = 65535

var (
	mu          sync.RWMutex
	registry    = map[string]*bufconn.Listener{}
	seq         atomic.Uint64
	installOnce sync.Once
	installErr  error
)

// bufSize is the capacity of each direction of a connection. It is flow
// control, not a cliff: a body past it makes the writer wait for the reader,
// and both halves of an HTTP exchange are pumped concurrently, so it resolves.
// 1 MiB is above every bound the suite can put on the wire -- MaxRedactBody is
// 512 KiB, maxThinkingBytes 256 KiB, and the client itself reads at most
// io.LimitReader(resp.Body, 1<<20) -- so nothing in it ever has to wait.
const bufSize = 1 << 20

// install the default transport is a process-wide global and this never
// restores it.
func install() error {
	installOnce.Do(func() {
		base, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			installErr = fmt.Errorf("memhttptest: http.DefaultTransport is %T, not *http.Transport", http.DefaultTransport)
			return
		}
		next := base.Clone()
		fallback := next.DialContext
		if fallback == nil {
			fallback = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
		}
		next.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if c, handled, err := dialRegistered(ctx, addr); handled {
				return c, err
			}
			return fallback(ctx, network, addr)
		}
		http.DefaultTransport = next
	})
	return installErr
}

// Server is the drop-in for httptest.Server: URL, Client and Close, same
// shapes.
type Server struct {
	URL string

	addrs  []string
	lis    *bufconn.Listener
	srv    *http.Server
	closed sync.Once
	// open counts connections not yet reported closed. net/http calls
	// time.Now on a connection's goroutine after Shutdown has already
	// stopped tracking it, so Close waits for the ConnState hook, which runs
	// after that call: a test that pins time.Local next then never races a
	// connection a previous test left behind.
	open atomic.Int64
}

// NewServer starts a server on an in-memory listener and registers its
// synthetic address, so http.DefaultTransport; and therefore any client that
// did not set its own Transport; reaches it.
func NewServer(t TB, h http.Handler) *Server {
	t.Helper()
	if err := install(); err != nil {
		t.Fatalf("memhttptest: %v", err)
	}
	port := maxTCPPort + seq.Add(1)
	addrs := []string{
		fmt.Sprintf("127.0.0.1:%d", port),
		fmt.Sprintf("localhost:%d", port),
		fmt.Sprintf("[::1]:%d", port),
	}
	lis := bufconn.Listen(bufSize)

	mu.Lock()
	for _, a := range addrs {
		registry[a] = lis
	}
	mu.Unlock()

	s := &Server{
		URL:   fmt.Sprintf("http://127.0.0.1:%d", port),
		addrs: addrs,
		lis:   lis,
	}
	s.srv = &http.Server{Handler: h, ConnState: s.track}
	go func() { _ = s.srv.Serve(deadlineListener{lis}) }()
	t.Cleanup(s.Close)
	return s
}

// deadlineListener wraps each accepted conn in a deadlineConn, working around
// bufconn's asynchronous read-deadline timer.
type deadlineListener struct{ net.Listener }

func (l deadlineListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &deadlineConn{Conn: c}, nil
}

// deadlineConn drops bufconn's stale read timeouts. net/http interrupts its
// background read after every response with a deadline in the past, then
// clears it; bufconn applies a past deadline from an asynchronous timer, so
// when the keep-alive client's next request wakes the read first, that timer
// fires after the clear and leaves the conn reporting a timeout forever. The
// server reads that as the client hanging up and cancels the next request's
// context while the client is still waiting for its answer. A timeout reported
// before the current deadline has passed is that stale one: re-arming the
// current deadline resets bufconn's flag, and the read is retried.
//
// mu is held across recording a deadline and applying it, so a re-arm can
// never reinstate a deadline a concurrent setter has already replaced.
type deadlineConn struct {
	net.Conn
	mu           sync.Mutex
	readDeadline time.Time
}

func (c *deadlineConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readDeadline = t
	return c.Conn.SetDeadline(t)
}

func (c *deadlineConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readDeadline = t
	return c.Conn.SetReadDeadline(t)
}

func (c *deadlineConn) Read(b []byte) (int, error) {
	for {
		n, err := c.Conn.Read(b)
		var ne net.Error
		if err == nil || !errors.As(err, &ne) || !ne.Timeout() || !c.rearmIfStale() {
			return n, err
		}
	}
}

// rearmIfStale reports whether a timeout just read was stale, re-arming the
// current deadline if so.
func (c *deadlineConn) rearmIfStale() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.readDeadline.IsZero() && !time.Now().Before(c.readDeadline) {
		return false
	}
	return c.Conn.SetReadDeadline(c.readDeadline) == nil
}

// Client returns a client that reaches this server.
func (s *Server) Client() *http.Client {
	return &http.Client{Transport: http.DefaultTransport}
}

// Close is idempotent, because call sites use both `defer srv.Close()` and
// `t.Cleanup(srv.Close)` and NewServer registers the cleanup itself.
func (s *Server) Close() {
	s.closed.Do(func() {
		mu.Lock()
		for _, a := range s.addrs {
			registry[a] = nil
		}
		mu.Unlock()
		s.lis.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.srv.Shutdown(ctx)
		for s.open.Load() > 0 && ctx.Err() == nil {
			time.Sleep(time.Millisecond)
		}
	})
}

// track counts a connection from its first state to its last.
func (s *Server) track(_ net.Conn, state http.ConnState) {
	switch state {
	case http.StateNew:
		s.open.Add(1)
	case http.StateHijacked, http.StateClosed:
		s.open.Add(-1)
	}
}

// RequireBind skips the test when this host denies bind. Some tests genuinely
// need a real socket: the ones that compile the binary and run it as a child
// process cannot reach an in-memory listener, because the pipe lives in the
// parent's address space.
func RequireBind(t TB) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("memhttptest: host denies bind (%v); this test needs a real socket a child process can dial", err)
	}
	_ = l.Close()
}

// RequireResolvableHost skips the test when the host cannot be resolved.
func RequireResolvableHost(t TB, host string) {
	t.Helper()
	if _, err := net.LookupHost(host); err != nil {
		t.Skipf("memhttptest: %s does not resolve here (%v); this test needs real DNS", host, err)
	}
}

// DialContext resolves a registered synthetic address to its in-memory pipe,
// falling back to a real dial for anything else. Exported for the tests whose
// code under test builds its OWN http.Transport and therefore never consults
// http.DefaultTransport.
func DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if c, handled, err := dialRegistered(ctx, addr); handled {
		return c, err
	}
	// A test asserting dial latency would be measuring the wrong constant here;
	// gateway's production dialer is 10s/30s; so do not write one against this.
	return (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, network, addr)
}

// dialRegistered resolves a synthetic address to its in-memory pipe. The bool
// is whether the registry answered at all, so each caller keeps its own
// fallback dialer: a known-but-closed server is a connection refused, which is
// the state a test relies on.
func dialRegistered(ctx context.Context, addr string) (net.Conn, bool, error) {
	mu.RLock()
	l, known := registry[addr]
	mu.RUnlock()
	switch {
	case l != nil:
		c, err := l.DialContext(ctx)
		return c, true, err
	case known:
		return nil, true, fmt.Errorf("memhttptest: dial %s: connection refused (server closed)", addr)
	}
	return nil, false, nil
}
