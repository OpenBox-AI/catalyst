package lms

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const (
	jevWarmTimeout = 45 * time.Second
	jevRetryDelay  = 10 * time.Minute
	jevWarmRequest = `{"state":"Proposed action: Read README.md","question":"Does the action read README.md?","options":["compliant","violating","insufficient"]}`
)

// Only the worker owner starts a candidate. Its lifetime is independent of
// the first caller and the shorter deadline for the synthetic frame.
type jevGPU struct {
	ready   <-chan *jevNativeSession
	cancel  context.CancelFunc
	healthy func() bool
	marker  string
}

// JevGPUEligible checks the signed build, installed model and current memory
// budget. The worker repeats this check after acquiring ownership.
func JevGPUEligible(large bool) bool {
	return large && len(JevGPUScorerSHA256) == 64 && jevGPUTarget(runtime.GOOS, runtime.GOARCH) && jevGPUHeadroom(jevMemory())
}

func startJevGPU(dir, cpu string, large bool) *jevGPU {
	g := &jevGPU{}
	if !JevGPUEligible(large) {
		return g
	}
	g.marker = filepath.Join(dir, "gpu-failed")
	if !g.canTry() {
		return g
	}
	path := filepath.Join(filepath.Dir(cpu), JevGPUExecutableName())
	original, err := os.Lstat(path)
	if err != nil || !original.Mode().IsRegular() {
		return g
	}
	ctx, cancel := context.WithCancel(context.Background())
	g.cancel = cancel
	g.healthy = func() bool {
		current, err := os.Lstat(path)
		return ctx.Err() == nil && err == nil && os.SameFile(original, current) && jevHasHeadroom(jevMemory())
	}
	ready := make(chan *jevNativeSession, 1)
	g.ready = ready
	go func() {
		candidate := warmJevGPU(ctx, path, jevWarmTimeout)
		if candidate != nil && !g.healthy() {
			candidate.close()
			candidate = nil
		}
		if candidate == nil && ctx.Err() == nil {
			g.failed()
		}
		ready <- candidate
	}()
	return g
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

// Promote only between requests. Neither compilation nor a slow client
// can prevent the other from completing, or extend the idle deadline.
func (g *jevGPU) accept(l net.Listener, session **jevNativeSession) (net.Conn, error) {
	if g.ready == nil {
		return l.Accept()
	}
	var conn net.Conn
	var err error
	accepted := make(chan struct{})
	go func() { conn, err = l.Accept(); close(accepted) }()
	select {
	case candidate := <-g.ready:
		g.ready = nil
		if candidate != nil && !g.healthy() {
			candidate.close()
			candidate = nil
		}
		if candidate != nil {
			if *session != nil {
				(*session).close()
			}
			*session = candidate
		}
		<-accepted
	case <-accepted:
	}
	return conn, err
}

func (g *jevGPU) close() {
	if g.cancel == nil {
		return
	}
	g.cancel()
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
