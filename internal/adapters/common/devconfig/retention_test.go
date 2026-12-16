package devconfig

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRetentionDaysDefaultsToSevenWhenUnset(t *testing.T) {
	t.Setenv(EnvHome, t.TempDir())
	days, set, err := LoadRetentionDays()
	if err != nil || set || days != DefaultRetentionDays || DefaultRetentionDays != 7 {
		t.Fatalf("LoadRetentionDays() = %d, %v, %v; want 7, false, nil", days, set, err)
	}
	if RetentionWindow() != 7*24*time.Hour {
		t.Fatalf("RetentionWindow() = %v", RetentionWindow())
	}
}

func TestSetRetentionDaysRoundTripsAndIsOwnerOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv(EnvHome, home)
	if err := SetRetentionDays(30); err != nil {
		t.Fatal(err)
	}
	days, set, err := LoadRetentionDays()
	if err != nil || !set || days != 30 || RetentionDays() != 30 {
		t.Fatalf("after set: %d, %v, %v", days, set, err)
	}
	info, err := os.Stat(filepath.Join(home, retentionFileName))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 && os.PathSeparator == '/' {
		t.Fatalf("mode = %o, want 600", mode)
	}
}

func TestSetRetentionDaysRefusesOutOfRange(t *testing.T) {
	t.Setenv(EnvHome, t.TempDir())
	for _, days := range []int{0, -1, MaxRetentionDays + 1} {
		if err := SetRetentionDays(days); err == nil {
			t.Fatalf("SetRetentionDays(%d) accepted", days)
		}
	}
	if _, set, _ := LoadRetentionDays(); set {
		t.Fatal("a refused value was written")
	}
}

func TestDamagedRetentionFileReadsAsDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv(EnvHome, home)
	for _, body := range []string{"not json", `{"days":0}`, `{"days":99999}`} {
		if err := os.WriteFile(filepath.Join(home, retentionFileName), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := LoadRetentionDays(); err == nil {
			t.Fatalf("%q: want an error", body)
		}
		if got := RetentionDays(); got != DefaultRetentionDays {
			t.Fatalf("%q: RetentionDays() = %d, want default", body, got)
		}
	}
}

func TestAggregatesNeverExpireBeforeTheDetailTheySummarise(t *testing.T) {
	for days, want := range map[int]int{1: 400, 7: 400, 400: 400, 500: 500, MaxRetentionDays: MaxRetentionDays} {
		if got := AggregateRetentionDaysFor(days); got != want {
			t.Errorf("AggregateRetentionDaysFor(%d) = %d, want %d", days, got, want)
		}
	}
}
