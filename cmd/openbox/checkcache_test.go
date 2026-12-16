package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func countingProviders(t *testing.T) *int {
	t.Helper()
	calls := new(int)
	prev := modelProviders
	t.Cleanup(func() { modelProviders = prev })
	modelProviders = func() []lms.ProviderStatus {
		*calls++
		return []lms.ProviderStatus{modelState(lms.Claude, lms.StateAvailable, "")}
	}
	return calls
}

func pinCheckClock(t *testing.T, at *time.Time) {
	t.Helper()
	prev := checkCacheNow
	t.Cleanup(func() { checkCacheNow = prev })
	checkCacheNow = func() time.Time { return *at }
}

func TestRecentModelProvidersReusesAResultForAMinute(t *testing.T) {
	isolateHome(t)
	calls := countingProviders(t)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	pinCheckClock(t, &now)

	first := recentModelProviders()
	now = now.Add(59 * time.Second)
	second := recentModelProviders()
	if *calls != 1 {
		t.Fatalf("checked %d times within a minute, want 1", *calls)
	}
	if len(second) != 1 || second[0].State != first[0].State || second[0].Selection != first[0].Selection {
		t.Fatalf("cached answer differs: %+v vs %+v", second, first)
	}
	now = now.Add(2 * time.Second)
	recentModelProviders()
	if *calls != 2 {
		t.Fatalf("checked %d times after the minute, want 2", *calls)
	}
}

func TestRecentModelProvidersRechecksWhenTheInferenceSettingsChange(t *testing.T) {
	isolateHome(t)
	calls := countingProviders(t)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	pinCheckClock(t, &now)

	recentModelProviders()
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "inference.json"), []byte(`{"changed":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	recentModelProviders()
	if *calls != 2 {
		t.Fatalf("checked %d times, want a fresh check after the settings changed", *calls)
	}
}

func TestFreshModelProvidersNeverReuse(t *testing.T) {
	isolateHome(t)
	calls := countingProviders(t)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	pinCheckClock(t, &now)

	recentModelProviders()
	inferenceFindings(modelProviders())
	if *calls != 2 {
		t.Fatalf("doctor's check reused a cached answer (%d checks)", *calls)
	}
}

func TestRecentModelProvidersRechecksOnInstallAndRemoval(t *testing.T) {
	isolateHome(t)
	exe := filepath.Join(t.TempDir(), "codex.exe")
	t.Setenv("CODEX_BIN", exe)
	calls := countingProviders(t)
	now := time.Now()
	pinCheckClock(t, &now)

	recentModelProviders()
	if err := os.WriteFile(exe, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	recentModelProviders()
	if *calls != 2 {
		t.Fatalf("install did not refresh the cached status (%d checks)", *calls)
	}
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	recentModelProviders()
	if *calls != 3 {
		t.Fatalf("removal did not refresh the cached status (%d checks)", *calls)
	}
}

func TestSameEngineIsHashedOncePerFileVersion(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for _, p := range []string{a, b} {
		if err := os.WriteFile(p, []byte("same bytes"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	isolateHome(t)
	hashes := new(int)
	prev := sameFileContents
	t.Cleanup(func() { sameFileContents = prev })
	sameFileContents = func(x, y string) (bool, error) { *hashes++; return prev(x, y) }

	if !cachedSameContents(a, b) || !cachedSameContents(a, b) {
		t.Fatal("identical files reported different")
	}
	if *hashes != 1 {
		t.Fatalf("hashed %d times for an unchanged pair, want 1", *hashes)
	}
	if err := os.WriteFile(b, []byte("other bytes"), 0o700); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(b, later, later); err != nil {
		t.Fatal(err)
	}
	if cachedSameContents(a, b) {
		t.Fatal("a changed file still reads as the same")
	}
	if *hashes != 2 {
		t.Fatalf("hashed %d times after a change, want 2", *hashes)
	}
}
