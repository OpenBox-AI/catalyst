package capturepause

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCapturePauseExcludesOnlyRecordedIntervals(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(path(home)), 0700); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	at := func(n int) time.Time { return base.Add(time.Duration(n) * time.Second) }
	for _, err := range []error{
		Start(home, "first", at(1)), Start(home, "first", at(2)),
		Finish(home, "first", at(3)), Finish(home, "first", at(4)),
		Start(home, "second", at(5)),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	pauses := Read(home)
	for n, want := range []bool{true, false, false, true, true, false, false} {
		if got := pauses.Allows(at(n)); got != want {
			t.Errorf("second %d: allowed %v, want %v", n, got, want)
		}
	}
	if pauses.Allows(time.Time{}) {
		t.Fatal("unverified timestamp admitted after Pause")
	}
}
