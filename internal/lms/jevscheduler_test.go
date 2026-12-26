package lms

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Use pipes so OS backlog capacity cannot be mistaken for worker admission.
type jevPipeListener struct {
	next chan net.Conn
	done chan struct{}
	once sync.Once
}

func (l *jevPipeListener) Accept() (net.Conn, error) {
	select {
	case <-l.done:
		return nil, net.ErrClosed
	case c := <-l.next:
		return c, nil
	}
}
func (l *jevPipeListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *jevPipeListener) Addr() net.Addr { return nil }

func TestJevPartialFrameLimit(t *testing.T) {
	l := &jevPipeListener{next: make(chan net.Conn), done: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- serveJevRequests(l, "", true, time.Minute, &jevGPU{}) }()
	defer func() {
		_ = l.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	var clients []net.Conn
	defer func() {
		for _, c := range clients {
			_ = c.Close()
		}
	}()
	for range jevQueueLimit {
		client, server := net.Pipe()
		clients = append(clients, client)
		select {
		case l.next <- server:
		case <-time.After(time.Second):
			t.Fatal("admission blocked below limit")
		}
	}
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	select {
	case l.next <- server:
		t.Fatal("admitted an extra incomplete frame")
	case <-time.After(40 * time.Millisecond):
	}
	_ = clients[0].Close()
	select {
	case l.next <- server:
	case <-time.After(time.Second):
		t.Fatal("capacity not released")
	}
}

func TestJevActiveAndQueuedCancellation(t *testing.T) {
	// The GPU acknowledges synthetic warm-up, signals receipt of the first real
	// frame, then blocks in read until the client cancels the active request.
	path := jevGPUFixture(t, "echo '"+jevGPUResponse+"'\nread -r next\n: > active\nread -r blocked")
	dir := filepath.Dir(path)
	l, err := listenJev(dir)
	if err != nil {
		t.Fatal(err)
	}
	cpu := filepath.Join(dir, jevExecutableName())
	g := newJevGPU(dir, cpu, func() (uint64, uint64) { return 16 << 30, 7 << 30 }, warmJevGPU, func() bool { return true })
	// Return a completed candidate to the scheduler before any real request.
	ready := make(chan *jevNativeSession, 1)
	ready <- <-g.ready
	g.ready = ready
	var calls int
	g.observe = func(result jevResult) {
		backend, err := result.backend, result.err
		calls++
		var e *Error
		if backend != "gpu" || !errors.As(err, &e) || e.Code != CodeTimeout {
			t.Errorf("unexpected dispatch %s %v", backend, err)
		}
	}
	engine, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- serveJevRequests(l, cpu, true, time.Minute, g) }()
	defer func() {
		_ = l.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if calls != 1 || g.retryAfter.IsZero() || !g.canTry() {
			t.Error("cancellation replayed a frame, skipped cooldown or blacklisted GPU")
		}
	}()
	request := func(ctx context.Context) error {
		_, err := exchangeJev(ctx, dir, engine, true, []byte("{}"), func() error { return jevNativeUnavailable() })
		return err
	}
	active, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	first := make(chan error, 1)
	go func() { first <- request(active) }()
	for {
		if _, err := os.Stat(filepath.Join(dir, "active")); err == nil {
			break
		}
		select {
		case <-active.Done():
			t.Fatal("active request never reached GPU")
		case <-time.After(5 * time.Millisecond):
		}
	}
	queued, stop := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer stop()
	if err := request(queued); err == nil {
		t.Fatal("queued request did not expire")
	}
	cancel()
	if err := <-first; err == nil {
		t.Fatal("active request did not cancel")
	}
}
