package lms

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// Reserve for the largest CPU scorer on this host (scorer.cpp).
// Parallel tool calls start one scorer per hook, and more scorers than the
// cores can carry slow every one of them past its deadline: on a 14-core Mac,
// twelve at once took about 11.8 s each, against 1 s alone, while the same
// twelve run three or four at a time finished in 3.7 s in all. Slots shared
// through file locks bound the scorers running at once across every hook
// process of one user.
//
// Waiting for a slot spends the caller's own deadline, so a check that cannot
// start in time ends unscored, exactly like one that could not finish. A slot
// folder that cannot be used leaves the scorer unbounded rather than failing
// the check: the slots govern speed, never a verdict.
const jevSlotPoll = 10 * time.Millisecond

var (
	jevSlotDir   = func() string { return filepath.Join(devconfig.ConfigDir(), "jev-slots") }
	jevSlotCount = func() int {
		cores := runtime.NumCPU()
		threads := 4
		if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" && cores >= 12 {
			threads = 6
		}
		return max(1, cores/threads)
	}
)

// acquireJevSlot waits for a free scorer slot and returns its release, which
// is safe to call more than once.
func acquireJevSlot(ctx context.Context) (func(), error) {
	dir := jevSlotDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return func() {}, nil
	}
	n := jevSlotCount()
	tick := time.NewTicker(jevSlotPoll)
	defer tick.Stop()
	for {
		if ctx.Err() != nil {
			return nil, &Error{Code: CodeTimeout}
		}
		usable := false
		for i := range n {
			lock := flock.New(filepath.Join(dir, "slot-"+strconv.Itoa(i)+".lock"))
			ok, err := lock.TryLock()
			if err != nil {
				continue
			}
			usable = true
			if ok {
				var once sync.Once
				return func() { once.Do(func() { _ = lock.Unlock() }) }, nil
			}
		}
		if !usable {
			return func() {}, nil
		}
		select {
		case <-ctx.Done():
			return nil, &Error{Code: CodeTimeout}
		case <-tick.C:
		}
	}
}

// auditSlot leases a CPU slot only when a second slot is free. A warm CPU
// overflow stream already owns its lease, so it needs only the reserve
// check. A busy or inaccessible slot pool means this observation is missed.
func auditSlot(alreadyLeased bool) (func(), bool) {
	dir, n := jevSlotDir(), jevSlotCount()
	if n < 2 || os.MkdirAll(dir, 0700) != nil {
		return nil, false
	}
	var held *flock.Flock
	release := func() {
		if held != nil {
			_ = held.Unlock()
		}
	}
	for i := n - 1; i >= 0; i-- {
		lock := flock.New(filepath.Join(dir, "slot-"+strconv.Itoa(i)+".lock"))
		if ok, err := lock.TryLock(); err != nil || !ok {
			continue
		}
		if held != nil || alreadyLeased {
			_ = lock.Unlock()
			return release, true
		}
		held = lock
	}
	release()
	return nil, false
}
