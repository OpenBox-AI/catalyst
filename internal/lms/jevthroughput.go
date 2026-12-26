package lms

import "time"

// Account for the union of the two busy intervals. Charge each lane half
// of only the time it actually shared with the other lane.
type jevOverlap struct {
	since  time.Time
	shared time.Duration
}

func (o *jevOverlap) finish(peer *jevOverlap, now time.Time, elapsed time.Duration) time.Duration {
	if !o.since.IsZero() {
		joint := now.Sub(o.since)
		o.shared += joint
		peer.shared += joint
		peer.since = time.Time{}
	}
	shared := min(elapsed, o.shared)
	*o = jevOverlap{}
	return shared
}

// Compare per-completion cost with recent solo service for the same size.
// A single slow frame cannot disable overlap. Let the primary refresh the
// baseline before probing again, and demand a clear gain to clear a strike.
type jevThroughput struct {
	solo            [3]time.Duration
	slow, remaining int
}

func (t *jevThroughput) observe(n int, elapsed, shared time.Duration) time.Duration {
	base := &t.solo[jevSize(n)]
	if shared == 0 {
		if *base == 0 {
			*base = elapsed
		} else {
			*base = (3*(*base) + elapsed) / 4
		}
		if t.remaining > 0 {
			t.remaining--
		}
		return elapsed
	}
	cost := elapsed - shared/2
	if *base == 0 || shared < elapsed/2 || t.remaining > 0 {
		return cost
	}
	switch {
	case cost*10 > 11*(*base):
		t.slow++
		if t.slow >= 4 {
			t.remaining = 8
			t.slow = 0
		}
	case cost*10 < 9*(*base):
		t.slow = 0
	}
	return cost
}
