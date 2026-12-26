//go:build darwin || linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

// Opt in to replay timing separately from the functional gate.
func TestStorageNativeTiming(t *testing.T) {
	if os.Getenv("OPENBOX_TEST_STORAGE_TIMING") != "1" {
		t.Skip("set OPENBOX_TEST_STORAGE_TIMING=1 to sample native hooks")
	}
	bin := buildHookIntegrationCLI(t, "openbox")
	for _, count := range []int{0, 83, 1000} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			f := newScratchReplay(t, bin)
			for i := range count {
				dir, _, err := f.store.Begin("codex", fmt.Sprintf("background-%d", i), f.repo, f.repo)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "marker"), []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			start := time.Now()
			status, err := f.store.Status()
			scan := time.Since(start)
			if err != nil || len(status.Sessions) != count || status.LiveBytes != int64(count) {
				t.Fatalf("scan count=%d bytes=%d err=%v", len(status.Sessions), status.LiveBytes, err)
			}
			t.Logf("status scan=%v", scan)
			for _, provider := range []string{"claude-code", "codex", "muse"} {
				var times []time.Duration
				var peak int64
				var cpu time.Duration
				for range 100 {
					elapsed, state := f.run(t, provider, "SessionStart", "startup")
					rss := state.SysUsage().(*syscall.Rusage).Maxrss
					if runtime.GOOS == "linux" {
						rss *= 1024
					}
					cpu += state.UserTime() + state.SystemTime()
					times = append(times, elapsed)
					peak = max(peak, rss)
					// Leave exactly count background folders for the next sample.
					if err := os.Rename(filepath.Join(f.store.ScratchBase, storage.Key(provider, scratchSession)), filepath.Join(t.TempDir(), "sample")); err != nil {
						t.Fatal(err)
					}
				}
				slices.Sort(times)
				t.Logf("%s p50=%v p95=%v peakRSS=%d meanCPU=%v min=%v max=%v", provider, times[49], times[94], peak, cpu/100, times[0], times[99])
			}
		})
	}
}
