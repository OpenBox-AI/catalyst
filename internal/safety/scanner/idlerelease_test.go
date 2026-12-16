package scanner

import (
	"sync/atomic"
	"testing"
	"time"
)

// The idle release runs once after work, never with nothing done, and again
// only after more work.
func TestIdleReleaseOncePerIdlePeriod(t *testing.T) {
	var releases atomic.Int32
	_, c := running(t, demoEngine(t), func(s *Server) {
		s.IdleRelease = 40 * time.Millisecond
		s.ReleaseMemory = func() { releases.Add(1) }
	})
	time.Sleep(200 * time.Millisecond)
	if n := releases.Load(); n != 0 {
		t.Fatalf("%d releases before any work, want 0", n)
	}
	enqueue(t, c, "idle-a", "toolu_1", Block{Field: "tool_response", Text: "hello"})
	drain(t, c)
	waitReleases(t, &releases, 1)
	time.Sleep(200 * time.Millisecond)
	if n := releases.Load(); n != 1 {
		t.Fatalf("%d releases over one idle period, want 1", n)
	}
	enqueue(t, c, "idle-a", "toolu_2", Block{Field: "tool_response", Text: "hello again"})
	drain(t, c)
	waitReleases(t, &releases, 2)
}

// A server without IdleRelease never calls the release.
func TestIdleReleaseOffByDefault(t *testing.T) {
	var releases atomic.Int32
	_, c := running(t, demoEngine(t), func(s *Server) {
		s.ReleaseMemory = func() { releases.Add(1) }
	})
	enqueue(t, c, "idle-b", "toolu_1", Block{Field: "tool_response", Text: "hello"})
	drain(t, c)
	time.Sleep(150 * time.Millisecond)
	if n := releases.Load(); n != 0 {
		t.Fatalf("%d releases with IdleRelease unset, want 0", n)
	}
}

func waitReleases(t *testing.T, n *atomic.Int32, want int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for n.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("%d releases, want %d", n.Load(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
