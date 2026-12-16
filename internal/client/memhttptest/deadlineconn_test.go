package memhttptest

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc/test/bufconn"
)

func bufconnPair(t *testing.T) (server, client net.Conn) {
	t.Helper()
	lis := bufconn.Listen(1 << 10)
	t.Cleanup(func() { lis.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := lis.Accept()
		accepted <- c
	}()
	client, err := lis.DialContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	server = <-accepted
	t.Cleanup(func() { server.Close(); client.Close() })
	return server, client
}

// TestDeadlineConnRetriesAStaleTimeout leaves bufconn's timed-out flag set
// behind the wrapper's back -- what a deadline timer firing after net/http
// cleared it does -- and asserts the next read still returns data.
func TestDeadlineConnRetriesAStaleTimeout(t *testing.T) {
	server, client := bufconnPair(t)
	c := &deadlineConn{Conn: server}
	if err := server.SetReadDeadline(time.Now().Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)

	got := make(chan error, 1)
	go func() {
		buf := make([]byte, 1)
		_, err := c.Read(buf)
		got <- err
	}()
	// Let the read find the conn empty first: an unwrapped bufconn returns the
	// stale timeout right there, before any data arrives.
	time.Sleep(50 * time.Millisecond)
	if _, err := client.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-got:
		if err != nil {
			t.Fatalf("Read = %v, want the byte: a stale timeout leaked through with no deadline set", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Read never returned")
	}
}

// TestDeadlineConnKeepsARealTimeout is the vacuity control: a deadline set
// through the wrapper that has passed must still time the read out, or the
// wrapper would hang net/http's abortPendingRead.
func TestDeadlineConnKeepsARealTimeout(t *testing.T) {
	server, _ := bufconnPair(t)
	c := &deadlineConn{Conn: server}
	if err := c.SetReadDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		_, err := c.Read(make([]byte, 1))
		got <- err
	}()
	select {
	case err := <-got:
		var ne net.Error
		if !errors.As(err, &ne) || !ne.Timeout() {
			t.Fatalf("Read = %v, want a timeout", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Read never returned: a genuine past deadline was swallowed")
	}
}
