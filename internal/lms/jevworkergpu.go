package lms

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const (
	jevDipGrace         = 5 * time.Second
	jevSafeDuration     = 3 * time.Second
	jevPressureCooldown = 4 * time.Second
	jevWarmTimeout      = 45 * time.Second
	jevRetryDelay       = 10 * time.Minute
	jevWarmRequest      = `{"state":"Proposed action: Read README.md","question":"Does the action read README.md?","options":["compliant","violating","insufficient"]}`
)

// Only the worker owner starts a candidate. Its lifetime is independent of
// the first caller and the shorter deadline for the synthetic frame.
type jevGPU struct {
	ready                              <-chan *jevNativeSession
	cancel                             context.CancelFunc
	path                               string
	original                           os.FileInfo
	memory                             func() (uint64, uint64)
	residentMemory                     func() (uint64, uint64)
	warm                               func(context.Context, string, time.Duration) *jevNativeSession
	marker                             string
	now                                func() time.Time
	overflowSafe                       func() bool
	lowSince, healthySince, retryAfter time.Time
	observe                            func(jevResult)
	overflowDisabled                   bool
}

// JevGPUEligible checks the signed build, installed model and current memory
// budget. The worker repeats this check after acquiring ownership.
func JevGPUEligible(large bool) bool {
	return jevGPUSupported(large) && jevGPUHeadroom(jevGPUMemory())
}

func jevGPUSupported(large bool) bool {
	return large && len(JevGPUScorerSHA256) == 64 && jevGPUTarget(runtime.GOOS, runtime.GOARCH)
}

func startJevGPU(dir, cpu string, large bool) *jevGPU {
	if !jevGPUSupported(large) {
		return &jevGPU{}
	}
	g := newJevGPU(dir, cpu, jevGPUMemory, warmJevGPU, jevOverflowSafe)
	g.residentMemory = jevResidentMemory
	return g
}

func newJevGPU(dir, cpu string, memory func() (uint64, uint64), warm func(context.Context, string, time.Duration) *jevNativeSession, safe func() bool) *jevGPU {
	path := filepath.Join(filepath.Dir(cpu), JevGPUExecutableName())
	original, err := os.Lstat(path)
	if err != nil || !original.Mode().IsRegular() {
		return &jevGPU{}
	}
	g := &jevGPU{now: time.Now, overflowSafe: safe, path: path, original: original, memory: memory, warm: warm, marker: filepath.Join(dir, "gpu-failed")}
	g.tryStart()
	return g
}

func (g *jevGPU) unchanged() bool {
	current, err := os.Lstat(g.path)
	return err == nil && os.SameFile(g.original, current)
}

func (g *jevGPU) canOverflow(mapped bool) bool {
	if g.overflowDisabled || g.cancel == nil || g.ready != nil {
		return false
	}
	total, available := g.memory()
	// The startup reserve covers allocation. Keep 1 GiB above the primary
	// floor for a mapped Metal peer or warm CPU, still requiring normal OS and thermal signals.
	if mapped && runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		return jevHasHeadroom(total, available) && available >= 5<<30 && g.overflowSafe()
	}
	return jevGPUHeadroom(total, available) && g.overflowSafe()
}

func (g *jevGPU) cooldown() {
	g.stop()
	g.retryAfter = g.now().Add(jevPressureCooldown)
	g.healthySince = time.Time{}
}

func (g *jevGPU) recordFailure() {
	g.stop()
	g.failed()
	// Also enforce the delay in memory if marker creation fails.
	g.retryAfter = g.now().Add(jevRetryDelay)
	g.healthySince = time.Time{}
}

func (g *jevGPU) tryStart() {
	if g.path == "" || g.ready != nil || g.cancel != nil {
		return
	}
	now := g.now()
	if !jevGPUHeadroom(g.memory()) {
		g.healthySince = time.Time{}
		if g.retryAfter.IsZero() {
			g.retryAfter = now
		}
		return
	}
	// Healthy cold starts are immediate. After pressure, require separate
	// healthy observations before committing to another model allocation.
	if !g.retryAfter.IsZero() {
		if g.healthySince.IsZero() {
			g.healthySince = now
		}
		if now.Before(g.retryAfter) || now.Sub(g.healthySince) < jevSafeDuration {
			return
		}
	}
	if !g.unchanged() || !g.canTry() {
		return
	}
	g.retryAfter, g.healthySince = time.Time{}, time.Time{}
	ctx, cancel := context.WithCancel(context.Background())
	g.cancel = cancel
	ready := make(chan *jevNativeSession, 1)
	g.ready = ready
	go func() {
		ready <- g.warm(ctx, g.path, jevWarmTimeout)
	}()
}

// Cancellation leaves an outstanding warm-up in place until its result is
// drained. The next attempt must neither overlap it nor promote its result.
func (g *jevGPU) stop() {
	g.lowSince = time.Time{}
	if g.cancel != nil {
		g.cancel()
		g.cancel = nil
	}
}

func (g *jevGPU) promote(candidate *jevNativeSession, session **jevNativeSession) {
	g.ready = nil
	if candidate == nil {
		if g.cancel != nil {
			g.recordFailure()
		}
		return
	}
	if g.cancel == nil || !g.unchanged() {
		candidate.close()
		g.stop()
		return
	}
	if !jevHasHeadroom(g.memory()) {
		candidate.close()
		g.cooldown()
		return
	}
	if *session != nil {
		(*session).close()
	}
	*session = candidate
}

// A busy listener may win the accept race even when warm-up has finished.
// Always drain a completed attempt before choosing the next scorer.
func (g *jevGPU) prepare(session **jevNativeSession) {
	select {
	case candidate := <-g.ready:
		g.promote(candidate, session)
	default:
	}
	if g.cancel == nil {
		g.tryStart()
		return
	}
	if !g.unchanged() || !g.canRetain() {
		g.cooldown()
		if *session != nil && (*session).executable == g.path {
			(*session).close()
			*session = nil
		}
	}
}

// Only an already resident GPU gets grace for a brief dip. Never
// extend it to an in-progress allocation or an OS pressure indication.
func (g *jevGPU) canRetain() bool {
	read := g.memory
	if g.ready == nil && g.residentMemory != nil {
		read = g.residentMemory
	}
	total, available := read()
	if total < 15<<30 || available <= 3<<30 {
		return false
	}
	if jevHasHeadroom(total, available) {
		g.lowSince = time.Time{}
		return true
	}
	if g.ready != nil {
		return false
	}
	now := g.now()
	if g.lowSince.IsZero() {
		g.lowSince = now
	}
	return now.Sub(g.lowSince) < jevDipGrace
}

func jevGPUTarget(system, arch string) bool {
	return system == "darwin" && arch == "arm64" || system == "windows" && (arch == "amd64" || arch == "arm64")
}

// Reserve an additional 2 GiB for temporary overlap with the 2B CPU model.
func jevGPUHeadroom(total, available uint64) bool {
	return jevHasHeadroom(total, available) && available >= 6<<30
}

func warmJevGPU(lifetime context.Context, path string, timeout time.Duration) *jevNativeSession {
	ctx, cancel := context.WithTimeout(lifetime, timeout)
	defer cancel()
	candidate := &jevNativeSession{ctx: lifetime, executable: path, large: true}
	// The pinned GPU-only binary fails the frame unless it actually offloaded.
	raw, err := candidate.score(ctx, jevStyleActionJudge{executable: path, large: true, gpu: true}, []byte(jevWarmRequest))
	if err == nil {
		_, err = decodeJevStyleScore(raw)
	}
	if err != nil || ctx.Err() != nil {
		candidate.close()
		return nil
	}
	return candidate
}

func (g *jevGPU) close() {
	g.stop()
	if g.ready != nil {
		if candidate := <-g.ready; candidate != nil {
			candidate.close()
		}
	}
}

// Store only a timestamp in the private, scorer-pair-specific directory.
// Exclusive creation avoids following a link or truncating another file.
func (g *jevGPU) failed() {
	if f, err := os.OpenFile(g.marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600); err == nil {
		_ = f.Close()
	}
}

func (g *jevGPU) canTry() bool {
	info, err := os.Lstat(g.marker)
	if err != nil {
		return os.IsNotExist(err)
	}
	return info.Mode().IsRegular() && time.Since(info.ModTime()) >= jevRetryDelay && os.Remove(g.marker) == nil
}
