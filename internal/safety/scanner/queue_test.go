package scanner

import (
	"context"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A popped or dropped job must become garbage: previously, the queue's
// backing array kept up to its capacity of finished jobs, with their text,
// reachable after the queue had drained.
func TestQueueReleasesFinishedJobs(t *testing.T) {
	q := newQueue()
	var freed atomic.Int32
	push := func() {
		j := &job{size: 1 << 20}
		j.req.ID = strings.Repeat("x", 1<<20) // stands in for the job's text
		runtime.SetFinalizer(j, func(*job) { freed.Add(1) })
		q.push(j)
	}
	for i := 0; i < MaxQueueJobs+4; i++ { // four are dropped
		push()
	}
	for q.depth() > 0 {
		q.pop(context.Background())
	}
	want := int32(MaxQueueJobs + 4)
	deadline := time.Now().Add(5 * time.Second)
	for freed.Load() < want && time.Now().Before(deadline) {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	if got := freed.Load(); got != want {
		t.Fatalf("%d of %d finished jobs collected; the queue still holds the rest", got, want)
	}
	runtime.KeepAlive(q)
}
