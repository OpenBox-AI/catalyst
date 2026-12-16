//go:build !windows

package constraints

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// promptly fails the test when fn has not returned within five seconds.
func promptly(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		fn()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s blocked on a FIFO", what)
	}
}

// Files the agent can replace are read only when regular: a FIFO planted
// as a script a substitution feeds to a shell, or as a test file drift
// reads, never blocks the check.
func TestSelfProtectionNeverBlocksOnAFIFO(t *testing.T) {
	f := newTamperFixture(t)
	if err := syscall.Mkfifo(filepath.Join(f.project, "scripts", "hang.sh"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{`bash -c "$(head -n 5 scripts/hang.sh)"`, `eval "$(cat scripts/hang.sh)"`, `sh -c "$(<scripts/hang.sh)"`} {
		promptly(t, cmd, func() { SelfTamperViolation("Bash", mustJSON(bashInput(cmd)), f.project, f.openboxHome, false) })
	}
	// Drift reads the edited test file's declared tests through the same
	// bounded reader; a FIFO there reads as unreadable, so the skip counts.
	testFile := filepath.Join(f.project, "hang_test.go")
	if err := syscall.Mkfifo(testFile, 0o644); err != nil {
		t.Fatal(err)
	}
	promptly(t, "reading the tests a FIFO declares", func() {
		Normalise("Edit", mustJSON(map[string]string{"file_path": testFile, "old_string": "x", "new_string": "func TestNew(t *testing.T) {\n\tt.Skip(\"x\")"}), f.project, nil)
	})
}
