package lms

import (
	"testing"
	"time"
)

func TestJevOverlapAccounting(t *testing.T) {
	now := time.Now()
	var a, b jevOverlap
	if a.finish(&b, now, 100) != 0 {
		t.Fatal("idle peer counted")
	}
	a.since, b.since = now, now
	if a.finish(&b, now.Add(60), 100) != 60 {
		t.Fatal("partial overlap")
	}
	a.since, b.since = now.Add(70), now.Add(70)
	if b.finish(&a, now.Add(100), 100) != 90 || a.finish(&b, now.Add(140), 70) != 30 {
		t.Fatal("overlap across frames")
	}
}

func TestJevThroughputBackoff(t *testing.T) {
	var h jevThroughput
	if h.observe(100, 100, 0) != 100 || h.observe(100, 100, 40) != 80 {
		t.Fatal("incorrect service estimate")
	}
	for range 5 {
		h.observe(4096, 500, 500)
	}
	if h.remaining != 0 {
		t.Fatal("mixed size baselines")
	}
	for range 3 {
		h.observe(100, 250, 250)
	}
	h.observe(100, 160, 160)
	for range 3 {
		h.observe(100, 250, 250)
	}
	if h.remaining != 0 {
		t.Fatal("ignored recovery")
	}
	h.observe(100, 250, 250)
	if h.remaining != 8 {
		t.Fatal("no backoff")
	}
	for range 8 {
		h.observe(100, 150, 0)
	}
	if h.remaining != 0 {
		t.Fatal("no probe")
	}
	for range 5 {
		h.observe(100, 240, 240)
	}
	if h.remaining != 0 {
		t.Fatal("stale baseline")
	}
}
