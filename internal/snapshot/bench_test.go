package snapshot

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestMeasureOnRepositories measures snapshot time and new bytes on real
// repositories. It does nothing unless OPENBOX_SNAPSHOT_BENCH names them
// (comma-separated paths): it reads those repositories and writes only to a
// temporary store. For each it takes 25 snapshots of the tree as it is
// ("unchanged": the index is already warm), and, on macOS, 25 more in a
// copy-on-write clone after a one-line edit and a new 2 KB file ("edited").
// It fails if a repository's status, refs, index or object directory changed.
func TestMeasureOnRepositories(t *testing.T) {
	list := os.Getenv("OPENBOX_SNAPSHOT_BENCH")
	if list == "" {
		t.Skip("set OPENBOX_SNAPSHOT_BENCH to measure")
	}
	t.Setenv("GIT_OPTIONAL_LOCKS", "0") // not even `git status` may refresh a measured repository's index
	for _, repo := range strings.Split(list, ",") {
		repo = strings.TrimSpace(repo)
		t.Run(filepath.Base(repo), func(t *testing.T) {
			before := fingerprintOf(t, repo)
			home := t.TempDir()
			var times []time.Duration
			var sizes []int64
			for i := 0; i < 26; i++ {
				start := time.Now()
				s, err := Take(context.Background(), Options{Home: home, Session: "bench"}, repo)
				if (errors.Is(err, ErrTooLarge) || errors.Is(err, ErrTimeout)) && i == 0 {
					t.Logf("first snapshot: over a cap (%v) after %d ms, so the gate would ask", err, time.Since(start).Milliseconds())
					if after := fingerprintOf(t, repo); after != before {
						t.Fatalf("measuring changed the repository")
					}
					return
				}
				if err != nil {
					t.Fatalf("take %d: %v", i, err)
				}
				if i == 0 {
					t.Logf("first snapshot: %d ms, %.1f MB new, %d files", time.Since(start).Milliseconds(), float64(s.NewBytes)/(1<<20), s.Files)
					continue
				}
				times = append(times, time.Since(start))
				sizes = append(sizes, s.NewBytes)
			}
			report(t, "unchanged", times, sizes)
			if after := fingerprintOf(t, repo); after != before {
				t.Fatalf("measuring changed the repository")
			}
			if runtime.GOOS != "darwin" {
				return
			}
			clone := filepath.Join(t.TempDir(), "clone")
			if out, err := exec.Command("cp", "-cR", repo, clone).CombinedOutput(); err != nil {
				t.Logf("no clone, edited scenario skipped: %v %s", err, out)
				return
			}
			// A clone's files have new inodes, which makes every stat entry of its
			// index stale; a repository in daily use has its index refreshed by
			// every git status, so refresh it as it would be.
			if out, err := exec.Command("git", "-C", clone, "update-index", "-q", "--refresh").CombinedOutput(); err != nil {
				t.Logf("refreshing the clone's index: %v %s", err, out)
			}
			if _, err := Take(context.Background(), Options{Home: home, Session: "bench-edit"}, clone); err != nil {
				t.Fatalf("take in the clone: %v", err)
			}
			times, sizes = nil, nil
			for i := 0; i < 25; i++ {
				appendLine(t, clone)
				write(t, clone, "openbox-bench-new.txt", strings.Repeat("x", 2048)+time.Now().String())
				start := time.Now()
				s, err := Take(context.Background(), Options{Home: home, Session: "bench-edit"}, clone)
				if err != nil {
					t.Fatalf("edited take %d: %v", i, err)
				}
				times = append(times, time.Since(start))
				sizes = append(sizes, s.NewBytes)
			}
			report(t, "edited", times, sizes)
		})
	}
}

// appendLine adds a line to the first tracked small file of the clone.
func appendLine(t *testing.T, dir string) {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "ls-files", "-z").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range strings.Split(string(out), "\x00") {
		p := filepath.Join(dir, f)
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() < 200<<10 &&
			(strings.HasSuffix(f, ".md") || strings.HasSuffix(f, ".txt") || strings.HasSuffix(f, ".go") || strings.HasSuffix(f, ".ts") || strings.HasSuffix(f, ".py") || strings.HasSuffix(f, ".json")) {
			fh, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				continue
			}
			_, _ = fh.WriteString("\n// edit " + time.Now().String() + "\n")
			fh.Close()
			return
		}
	}
	t.Fatal("no small tracked text file to edit")
}

func report(t *testing.T, name string, times []time.Duration, sizes []int64) {
	t.Helper()
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	sort.Slice(sizes, func(i, j int) bool { return sizes[i] < sizes[j] })
	p := func(n int, q float64) int { return int(q*float64(n)+0.999999) - 1 }
	i50, i95 := p(len(times), 0.5), p(len(times), 0.95)
	over := 0
	for k := range times {
		if times[k] > SoftTime || sizes[k] > MaxNewBytes {
			over++
		}
	}
	t.Logf("%s: p50 %d ms, p95 %d ms, max %d ms; new bytes p50 %d, max %d; %d of %d over a cap", name,
		times[i50].Milliseconds(), times[i95].Milliseconds(), times[len(times)-1].Milliseconds(), sizes[p(len(sizes), 0.5)], sizes[len(sizes)-1], over, len(times))
}
