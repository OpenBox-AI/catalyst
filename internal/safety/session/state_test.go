package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

func TestStateBoundsURLFingerprints(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < urlIdentifiersKept+5; i++ {
		if err := Update(dir, "sess-1", func(st *State) error {
			RecordURLIdentifiers(st, []string{fmt.Sprintf("fp-%d", i)})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	st, err := Load(dir, "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.URLIdentifiers) != urlIdentifiersKept || SeenInURL(st, "fp-0") || !SeenInURL(st, "fp-5") || !SeenInURL(st, fmt.Sprintf("fp-%d", urlIdentifiersKept+4)) {
		t.Fatalf("fingerprints were not bounded in FIFO order: %v", st.URLIdentifiers)
	}
	info, err := os.Stat(Path(dir, "sess-1"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode = %v, %v", info, err)
	}
}

func TestStateParallelUpdatesLoseNothing(t *testing.T) {
	dir := t.TempDir()
	LockWait = 5 * time.Second
	t.Cleanup(func() { LockWait = 500 * time.Millisecond })
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- Update(dir, "sess-par", func(st *State) error {
				RecordURLIdentifiers(st, []string{fmt.Sprintf("fp-%d", i)})
				return nil
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	st, _ := Load(dir, "sess-par")
	if len(st.URLIdentifiers) != 20 {
		t.Fatalf("got %d fingerprints, want 20", len(st.URLIdentifiers))
	}
}

func TestStateLockTimeoutIsErrLocked(t *testing.T) {
	dir := t.TempDir()
	LockWait = 50 * time.Millisecond
	t.Cleanup(func() { LockWait = 500 * time.Millisecond })
	if err := os.MkdirAll(filepath.Join(dir, DirName), 0o700); err != nil {
		t.Fatal(err)
	}
	held := flock.New(Path(dir, "sess-lock") + ".lock")
	if err := held.Lock(); err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	err := Update(dir, "sess-lock", func(*State) error { t.Fatal("fn ran without the lock"); return nil })
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("Update = %v, want ErrLocked", err)
	}
}

func TestStateDeleteAndGC(t *testing.T) {
	dir := t.TempDir()
	for _, ref := range []string{"sess-a", "sess-b"} {
		if err := Update(dir, ref, func(*State) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if err := Delete(dir, "sess-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(Path(dir, "sess-a")); !os.IsNotExist(err) {
		t.Fatalf("state of an ended session still exists: %v", err)
	}
	old := time.Now().Add(-8 * 24 * time.Hour)
	for _, p := range []string{Path(dir, "sess-b"), Path(dir, "sess-b") + ".lock"} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := Update(dir, "sess-c", func(*State) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := GC(dir, 7*24*time.Hour, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(Path(dir, "sess-b")); !os.IsNotExist(err) {
		t.Fatalf("a week-old state survived GC: %v", err)
	}
	if _, err := os.Stat(Path(dir, "sess-c")); err != nil {
		t.Fatalf("a fresh state was collected: %v", err)
	}
}

func TestStateRefusesANonCanonicalRef(t *testing.T) {
	if err := Update(t.TempDir(), "../escape", func(*State) error { return nil }); err == nil {
		t.Fatal("a path-like session ref was accepted")
	}
}

func TestStateCorruptFileStartsOver(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, DirName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(dir, "sess-bad"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var size int
	if err := Update(dir, "sess-bad", func(st *State) error { size = len(st.URLIdentifiers); return nil }); err != nil {
		t.Fatal(err)
	}
	if size != 0 {
		t.Fatalf("found %d identifier fingerprints, want a fresh state", size)
	}
}
