package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// Doctor warns past the store's soft limit and suggests a shorter window;
// under it, doctor prints no store row at all. Nothing is deleted for size.
func TestDoctorWarnsPastTheStoreSoftLimit(t *testing.T) {
	isolateHome(t)
	for _, tc := range []struct {
		name  string
		bytes int64
		warn  bool
	}{
		{"under", devconfig.StoreSoftLimitBytes - 1, false},
		{"over", devconfig.StoreSoftLimitBytes + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeStoreBytes(t, tc.bytes)
			a, out, _ := testApp(nil)
			a.reportStoreSize()
			got := out.String()
			if !tc.warn {
				if got != "" {
					t.Fatalf("doctor printed a store row under the soft limit:\n%s", got)
				}
				return
			}
			flat := strings.Join(strings.Fields(got), " ") // the row wraps
			for _, want := range []string{"local store", "WARNING", "1024 MiB soft limit", "retention_days", "nothing is deleted early"} {
				if !strings.Contains(flat, want) {
					t.Fatalf("doctor's soft-limit row lacks %q:\n%s", want, got)
				}
			}
		})
	}
}

// An older index set aside because it could not be read is named, with what
// it means; without one, doctor prints nothing about it.
func TestDoctorNamesAnUnreadableOlderIndexSetAside(t *testing.T) {
	isolateHome(t)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	a, out, _ := testApp(nil)
	a.reportSetAsideIndex()
	if out.String() != "" {
		t.Fatalf("doctor reported a set-aside index that does not exist:\n%s", out.String())
	}
	aside := filepath.Join(home, "index", "index.db.unreadable-1795155420485999000")
	if err := os.MkdirAll(filepath.Dir(aside), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(aside, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, out, _ = testApp(nil)
	a.reportSetAsideIndex()
	flat := strings.Join(strings.Fields(out.String()), " ")
	for _, want := range []string{"local store", aside, "could not be read", "history"} {
		if !strings.Contains(flat, want) {
			t.Fatalf("doctor's set-aside row lacks %q:\n%s", want, out.String())
		}
	}
}

func TestDoctorSaysWhenTheStoreSizeIsUnknown(t *testing.T) {
	isolateHome(t)
	prev := storeBytes
	storeBytes = func(string) (int64, error) { return 0, errors.New("denied") }
	t.Cleanup(func() { storeBytes = prev })
	a, out, _ := testApp(nil)
	a.reportStoreSize()
	if !strings.Contains(out.String(), "size unknown") {
		t.Fatalf("doctor did not report an unreadable store size:\n%s", out.String())
	}
}
