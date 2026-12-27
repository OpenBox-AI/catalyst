package lms

import (
	"context"
	"runtime"
	"time"
)

// Independent Metal command queues can overlap without sharing attention
// state. Keep the second process optional and subordinate to the primary.
type jevMetal struct {
	jevLane
	ready           <-chan *jevNativeSession
	cancel          context.CancelFunc
	retry, lowSince time.Time
}

func (m *jevMetal) retire() {
	if m.busy {
		return
	}
	m.lowSince = time.Time{}
	m.release()
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
}

func (m *jevMetal) close() {
	m.retire()
	if m.ready != nil {
		if candidate := <-m.ready; candidate != nil {
			candidate.close()
		}
	}
}

func (m *jevMetal) promote(g *jevGPU, candidate *jevNativeSession) {
	m.ready = nil
	if delay := candidate.warmFailure(); delay > 0 {
		if m.cancel != nil {
			m.retry = g.now().Add(delay)
			m.retire()
		}
		return
	}
	m.session = candidate
	if m.cancel == nil || !g.canOverflow(true) || !g.unchanged() {
		m.retire()
	}
}

func (m *jevMetal) prepare(g *jevGPU, pending int) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" || m.busy {
		return
	}
	if m.cancel != nil {
		if !m.retain(g) || !g.unchanged() {
			m.retire()
			m.retry = g.now().Add(jevPressureCooldown)
		}
		return
	}
	if pending < 4 || m.ready != nil || !g.canOverflow(true) || g.now().Before(m.retry) || !g.unchanged() {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	ready := make(chan *jevNativeSession, 1)
	m.ready = ready
	// The primary has already proved this GPU and driver. Repeat only one
	// reference while it is busy.
	go func() { ready <- g.warm(ctx, g.path, jevWarmTimeout, jevReferences[:1]) }()
}

// Give CPU overflow a chance to release its allocation before tearing
// down a healthy Metal stream. Never extend grace to an OS warning.
func (m *jevMetal) retain(g *jevGPU) bool {
	if g.canOverflow(true) {
		m.lowSince = time.Time{}
		return true
	}
	if m.session == nil || g.cancel == nil || g.ready != nil || g.overflowDisabled || !jevHasHeadroom(g.memory()) || !g.overflowSafe() {
		return false
	}
	now := g.now()
	if m.lowSince.IsZero() {
		m.lowSince = now
	}
	return now.Sub(m.lowSince) < jevDipGrace
}
