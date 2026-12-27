package lms

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestJevMetalBurstLifecycle(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	available := uint64(5<<30 - 1)
	safe := true
	g := &jevGPU{
		path: path, original: info, now: func() time.Time { return now },
		cancel: func() {}, memory: func() (uint64, uint64) { return 32 << 30, available },
		overflowSafe: func() bool { return safe },
		warm: func(ctx context.Context, path string, _ time.Duration, references []jevReference) *jevNativeSession {
			if len(references) != 1 {
				t.Errorf("the second stream repeats %d references on a busy GPU", len(references))
			}
			return &jevNativeSession{ctx: ctx, executable: path, large: true}
		},
	}
	var m jevMetal
	defer m.close()
	m.prepare(g, 4)
	if m.ready != nil {
		t.Fatal("started without startup budget")
	}
	available = 5 << 30
	m.prepare(g, 3)
	if m.ready != nil {
		t.Fatal("small queue started second stream")
	}
	m.prepare(g, 4)
	if m.ready == nil {
		t.Fatal("missing burst warmup")
	}
	safe = false
	m.prepare(g, 4)
	late := <-m.ready
	m.promote(g, late)
	if m.session != nil || late.ctx.Err() == nil {
		t.Fatal("promoted canceled warmup")
	}
	safe = true
	m.prepare(g, 4)
	if m.ready != nil {
		t.Fatal("ignored pressure cooldown")
	}
	now = now.Add(jevPressureCooldown)
	m.prepare(g, 4)
	if m.ready == nil {
		t.Fatal("missing recovery")
	}
	active := <-m.ready
	m.promote(g, active)
	if m.session != active {
		t.Fatal("failed to promote")
	}
	available = 5 << 30
	m.prepare(g, 4)
	if m.session != active {
		t.Fatal("discarded resident stream at startup threshold")
	}
	available--
	m.prepare(g, 4)
	if m.session != active {
		t.Fatal("retired alongside CPU on transient dip")
	}
	now = now.Add(jevDipGrace)
	m.busy = true
	m.prepare(g, 4)
	if active.ctx.Err() != nil {
		t.Fatal("interrupted active frame")
	}
	m.busy = false
	m.prepare(g, 4)
	if active.ctx.Err() == nil || m.session != nil || g.cancel == nil {
		t.Fatal("pressure should retire only the burst stream")
	}
}
