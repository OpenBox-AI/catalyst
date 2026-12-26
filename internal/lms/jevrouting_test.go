package lms

import (
	"context"
	"testing"
	"time"
)

func TestJevOverflowRequiresEarlierCompletion(t *testing.T) {
	now := time.Now()
	ctx, cancel := context.WithDeadline(t.Context(), now.Add(DefaultDeadline))
	defer cancel()
	queue := make([]*jevRequest, jevQueueLimit)
	for i := range queue {
		queue[i] = &jevRequest{ctx: ctx, payload: []byte("{}")}
	}
	var r jevRouting
	for range 3 {
		r.record("gpu", 2, 100*time.Millisecond, false)
	}
	if r.overflowIndex(queue, false, now) != -1 {
		t.Fatal("CPU admitted before earning four GPU completions")
	}
	r.record("gpu", 2, 100*time.Millisecond, false)
	if r.overflowIndex(queue[:8], false, now) != -1 {
		t.Fatal("shorter GPU wait bypassed")
	}
	if r.overflowIndex(queue[:12], true, now) != -1 {
		t.Fatal("ignored CPU startup")
	}
	if i := r.overflowIndex(queue, true, now); i != 12 {
		t.Fatalf("unexpected cold dispatch %d", i)
	}
	r.record("overflow", 2, 2*time.Second, true)
	if r.overflowIndex(queue[:12], false, now) < 0 || r.overflowIndex(queue[:21], true, now) != 20 {
		t.Fatal("cold start counted twice or used for warm service")
	}
	r.record("overflow", 2, 2*time.Second, false)
	if r.overflowIndex(queue[:20], false, now) != -1 {
		t.Fatal("ignored measured CPU latency")
	}
	if r.overflowIndex(queue, false, now.Add(DefaultDeadline-time.Second)) != -1 {
		t.Fatal("ignored deadline")
	}
	for _, q := range queue {
		q.payload = make([]byte, 4096)
	}
	if r.overflowIndex(queue, false, now) != -1 {
		t.Fatal("used small-request estimates for large request")
	}
}
