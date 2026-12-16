package weakening

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Advances of one store from several writers at once each take effect: the
// read, the change and the write are not interleaved, so no advance rolls
// another's step back. Without the lock, concurrent advancers lose steps.
func TestConcurrentAdvancersLoseNoStep(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	st := FileStore{Path: func() (string, error) { return path, nil }}
	// The writers wait for the lock as long as it takes: how fast a loaded
	// machine runs them is not what this test is about.
	prev := lockWait
	lockWait = time.Hour
	defer func() { lockWait = prev }()
	const writers, steps = 8, 25
	var wg sync.WaitGroup
	errs := make(chan error, writers*steps)
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each writer has its own store value on the same file, as two
			// processes do.
			own := FileStore{Path: st.Path}
			for range steps {
				if _, err := own.Advance("scope", []string{fmt.Sprintf("key%d", w)}); err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	doc, err := st.Read()
	if err != nil {
		t.Fatal(err)
	}
	for w := range writers {
		if got := doc["scope"].Gens[fmt.Sprintf("key%d", w)]; got != steps {
			t.Errorf("key%d is at %d after %d advances: a step was rolled back", w, got, steps)
		}
	}
}

// An advance that cannot take the lock does not happen: the generations stay
// as they were, the stricter direction.
func TestAnAdvanceFailsWhenTheLockCannotBeTaken(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	st := FileStore{Path: func() (string, error) { return path, nil }}
	if _, err := st.Advance("scope", []string{"k"}); err != nil {
		t.Fatal(err)
	}
	unlock, err := Lock(LockPath(path))
	if err != nil {
		t.Fatal(err)
	}
	prev := lockWait
	lockWait = 50 * time.Millisecond
	defer func() { lockWait = prev }()
	if _, err := st.Advance("scope", []string{"k"}); err == nil {
		t.Fatal("an advance went ahead while another process held the lock")
	}
	unlock()
	doc, err := st.Read()
	if err != nil || doc["scope"].Gens["k"] != 1 {
		t.Fatalf("the failed advance changed the generations: %v %v", doc, err)
	}
	if _, err := st.Advance("scope", []string{"k"}); err != nil {
		t.Fatalf("the lock was not released: %v", err)
	}
}
