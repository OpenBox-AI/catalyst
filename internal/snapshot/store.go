package snapshot

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"
)

// Waits for the per-repository lock. A snapshot waits briefly (its caller is a
// hook); a prune runs in a process of its own and may wait for a snapshot that
// is still being taken.
var (
	takeLockWait  = 2 * time.Second
	pruneLockWait = 10 * time.Second
)

// lockStale is how old a lock file must be before it is taken over; a holder
// refreshes its lock well inside it, so a lock this old belongs to a process
// that is gone.
var (
	lockStale     = 30 * time.Second
	lockHeartbeat = 5 * time.Second
)

// lock serialises everything that writes one repository's private store: two
// hooks of one session can snapshot at once, and the prune removes and collects
// objects there. It waits up to takeLockWait.
func lock(home, top string) (func(), error) { return lockWait(home, top, takeLockWait) }

// lockWait is lock with its own wait limit. While the lock is held its file is
// touched every few seconds, so a long gc is never mistaken for a stale lock.
func lockWait(home, top string, wait time.Duration) (func(), error) {
	dir := filepath.Join(storeRoot(home), "locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, repoKey(top)+".lock")
	deadline := time.Now().Add(wait)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			f.Close()
			done := make(chan struct{})
			beat := lockHeartbeat
			go func() {
				t := time.NewTicker(beat)
				defer t.Stop()
				for {
					select {
					case <-done:
						return
					case now := <-t.C:
						_ = os.Chtimes(path, now, now)
					}
				}
			}()
			return func() {
				close(done)
				os.Remove(path)
			}, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if info, serr := os.Stat(path); serr == nil && time.Since(info.ModTime()) > lockStale {
			os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return nil, ErrBusy
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// PruneLockPath is the lock file that debounces the detached prune: one run an
// hour at most, started after a snapshot, never inside the hook that took it.
func PruneLockPath(home string) string { return filepath.Join(storeRoot(home), "prune.lock") }

// PruneTime bounds one prune, gc included: it runs in a process of its own,
// never inside a hook's budget, and a slow gc is abandoned rather than waited
// for.
const PruneTime = 60 * time.Second

// storeCap is MaxStoreBytes; a test lowers it.
var storeCap int64 = MaxStoreBytes

// Grace periods for the gc that follows a removal. A retention prune frees
// snapshots that are days old, so the hour's grace costs nothing and leaves any
// object younger than that alone. A prune over the store cap has to see the
// bytes it frees at once to know when to stop, so it collects with no grace;
// both run under the repository's lock, so no snapshot is being written into
// the store while the gc runs.
const (
	retentionGrace = "1.hour.ago"
	capGrace       = "now"
)

// pruneHook, when set, runs inside a repository's lock between its removals
// and its gc (tests).
var pruneHook func()

// Prune removes snapshots older than Retention, then the oldest ones while the
// store is over its cap, and returns how many it removed. keep names a
// snapshot that is never removed (the one just taken). Removing a snapshot
// drops its ref; its bytes are freed only by the gc of its private repository,
// so the size is estimated from each snapshot's own new bytes while choosing,
// the gc runs, and the store is measured again: a round that is still over
// removes more, up to four rounds, and never the snapshot named by keep. Each
// repository's removals and gc run under that repository's lock, the one a
// snapshot of it takes, so a snapshot being taken is never collected under
// itself; a repository whose lock stays busy is skipped until the next prune.
func Prune(ctx context.Context, home string, now time.Time, keep string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, PruneTime)
	defer cancel()
	all, err := List(home)
	if err != nil {
		return 0, err
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Created.Before(all[j].Created) })
	gone := map[string]bool{}

	var expired []Snapshot
	for _, s := range all {
		if s.ID != keep && now.Sub(s.Created) > Retention {
			expired = append(expired, s)
		}
	}
	collect(ctx, home, expired, retentionGrace, gone)

	for round := 0; round < 4 && ctx.Err() == nil; round++ {
		size := StoreSize(home)
		if size <= storeCap {
			break
		}
		var victims []Snapshot
		for _, s := range all {
			if size <= storeCap {
				break
			}
			if s.ID == keep || gone[s.ID] {
				continue
			}
			victims = append(victims, s)
			size -= max(s.NewBytes, 1)
		}
		if len(victims) == 0 || collect(ctx, home, victims, capGrace, gone) == 0 {
			break
		}
	}
	return len(gone), nil
}

// collect removes the snapshots, one repository at a time under its lock, and
// collects each repository's garbage with the given grace. It records what it
// removed in gone and returns how many.
func collect(ctx context.Context, home string, snaps []Snapshot, grace string, gone map[string]bool) int {
	byRepo := map[string][]Snapshot{}
	var repos []string
	for _, s := range snaps {
		if _, ok := byRepo[s.Repo]; !ok {
			repos = append(repos, s.Repo)
		}
		byRepo[s.Repo] = append(byRepo[s.Repo], s)
	}
	removed := 0
	for _, repo := range repos {
		if ctx.Err() != nil {
			break
		}
		unlock, err := lockWait(home, repo, pruneLockWait)
		if err != nil {
			continue
		}
		n := 0
		for _, s := range byRepo[repo] {
			if remove(ctx, home, s) == nil {
				gone[s.ID] = true
				n++
			}
		}
		if pruneHook != nil {
			pruneHook()
		}
		if n > 0 {
			_, _ = runGit(ctx, "", nil, "--git-dir="+privateDir(home, repo), "gc", "--prune="+grace, "-q")
		}
		unlock()
		removed += n
	}
	return removed
}

// remove drops one snapshot's ref and record.
func remove(ctx context.Context, home string, s Snapshot) error {
	pd := privateDir(home, s.Repo)
	ref := "refs/openbox/snapshots/" + safeRefPart(s.Session) + "/" + strconv.Itoa(s.N)
	if _, err := runGit(ctx, "", nil, "--git-dir="+pd, "update-ref", "-d", ref); err != nil {
		return err
	}
	return os.Remove(filepath.Join(metaDir(home, s.Repo), s.ID+".json"))
}

// StoreSize is the bytes the snapshot store occupies.
func StoreSize(home string) int64 {
	n, _ := dirSize(storeRoot(home))
	return n
}

func cooldownPath(home, top string) string {
	return filepath.Join(storeRoot(home), "cooldown", repoKey(top))
}

func cooling(home, top string, now time.Time) bool {
	info, err := os.Stat(cooldownPath(home, top))
	return err == nil && now.Sub(info.ModTime()) < Cooldown
}

func startCooldown(home, top string, now time.Time) {
	p := cooldownPath(home, top)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	if err := os.WriteFile(p, nil, 0o600); err == nil {
		_ = os.Chtimes(p, now, now)
	}
}
