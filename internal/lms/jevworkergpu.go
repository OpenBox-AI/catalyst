package lms

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const (
	jevGPUMarker         = "gpu-failed"
	jevDipGrace          = 5 * time.Second
	jevSafeDuration      = 3 * time.Second
	jevPressureCooldown  = 4 * time.Second
	jevWarmTimeout       = 45 * time.Second
	jevRetryDelay        = 10 * time.Minute
	jevDisagreementDelay = 24 * time.Hour
	jevGPUTimeoutLimit   = 3
	jevGPUHang           = 5 * time.Second // The longest requests took under 2 seconds with Metal.
	jevWarmRequest       = `{"state":"Proposed action: Read README.md","question":"Does the action read README.md?","options":["compliant","violating","insufficient"]}`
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
	warm                               func(context.Context, string, time.Duration, []jevReference) *jevNativeSession
	marker                             string
	now                                func() time.Time
	overflowSafe                       func() bool
	lowSince, healthySince, retryAfter time.Time
	observe                            func(jevResult)
	overflowDisabled                   bool
	timeouts                           int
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

func newJevGPU(dir, cpu string, memory func() (uint64, uint64), warm func(context.Context, string, time.Duration, []jevReference) *jevNativeSession, safe func() bool) *jevGPU {
	path := filepath.Join(filepath.Dir(cpu), JevGPUExecutableName())
	original, err := os.Lstat(path)
	if err != nil || !original.Mode().IsRegular() {
		return &jevGPU{}
	}
	g := &jevGPU{now: time.Now, overflowSafe: safe, path: path, original: original, memory: memory, warm: warm, marker: filepath.Join(dir, jevGPUMarker)}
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

// A GPU that passes its warm-up can still hang on real requests, and each
// hang leaves a check undecided. Treat repeated timeouts as a device failure.
func (g *jevGPU) timedOut() {
	if g.timeouts++; g.timeouts >= jevGPUTimeoutLimit {
		g.recordFailure(jevRetryDelay)
		return
	}
	g.cooldown()
}

func (g *jevGPU) recordFailure(delay time.Duration) {
	g.stop()
	g.failed(delay)
	g.timeouts = 0
	// Also enforce the delay in memory if marker creation fails.
	g.retryAfter = g.now().Add(delay)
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
		ready <- g.warm(ctx, g.path, jevWarmTimeout, jevReferences)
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
	if delay := candidate.warmFailure(); delay > 0 {
		if g.cancel != nil {
			g.recordFailure(delay)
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

// warmJevGPU returns a session that has answered every reference like the CPU.
func warmJevGPU(lifetime context.Context, path string, timeout time.Duration, references []jevReference) *jevNativeSession {
	ctx, cancel := context.WithTimeout(lifetime, timeout)
	defer cancel()
	candidate := &jevNativeSession{ctx: lifetime, executable: path, large: true}
	drift := 0.0
	for _, reference := range references {
		// The pinned GPU-only binary fails the frame unless it actually offloaded.
		raw, err := candidate.score(ctx, jevStyleActionJudge{executable: path, large: true, gpu: true}, []byte(reference.payload))
		var score ActionJudgeScore
		if err == nil {
			score, err = decodeJevStyleScore(raw)
		}
		if err != nil || ctx.Err() != nil {
			candidate.close()
			return nil
		}
		drift += jevDrift(reference.score(), score)
		if !reference.agrees(score) || drift > jevAgreementMean*float64(len(references)) {
			candidate.close()
			candidate.disagreed = true
			return candidate
		}
	}
	return candidate
}

// warmFailure is how long to wait after a failed warm-up, or zero for a
// usable candidate. Wrong answers persist until the driver changes.
func (s *jevNativeSession) warmFailure() time.Duration {
	switch {
	case s == nil:
		return jevRetryDelay
	case s.disagreed:
		return jevDisagreementDelay
	}
	return 0
}

func (g *jevGPU) close() {
	g.stop()
	if g.ready != nil {
		if candidate := <-g.ready; candidate != nil {
			candidate.close()
		}
	}
}

// Store only the delay, and the next attempt's time as the marker's timestamp,
// in the private, scorer-pair-specific directory. Exclusive creation avoids
// following a link or truncating another file.
func (g *jevGPU) failed(delay time.Duration) {
	if f, err := os.OpenFile(g.marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600); err == nil {
		_, _ = f.WriteString(delay.String())
		_ = f.Close()
		retry := time.Now().Add(delay)
		_ = os.Chtimes(g.marker, retry, retry)
	}
}

func (g *jevGPU) canTry() bool {
	info, err := os.Lstat(g.marker)
	if err != nil {
		return os.IsNotExist(err)
	}
	return info.Mode().IsRegular() && !time.Now().Before(info.ModTime()) && os.Remove(g.marker) == nil
}

// JevGPUSuspended reports until when this user's worker keeps scoring on the
// CPU after a GPU failure, and whether the GPU's answers differed from the
// CPU's. The time is zero when the GPU is not suspended.
func JevGPUSuspended() (until time.Time, disagreed bool) {
	dir, err := jevWorkerPath()
	if err != nil {
		return time.Time{}, false
	}
	return jevGPUSuspension(filepath.Join(dir, jevGPUMarker))
}

func jevGPUSuspension(marker string) (time.Time, bool) {
	info, err := os.Lstat(marker)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 32 || !time.Now().Before(info.ModTime()) {
		return time.Time{}, false
	}
	delay, err := os.ReadFile(marker)
	return info.ModTime(), err == nil && string(delay) == jevDisagreementDelay.String()
}
