package devconfig

import (
	"errors"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestRunWithTimeoutReturnsOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	out, err := RunWithTimeout(5*time.Second, "/bin/sh", "-c", "echo 1.2.3")
	if err != nil || string(out) != "1.2.3\n" {
		t.Fatalf("got %q, %v; want \"1.2.3\\n\", nil", out, err)
	}
}

// TestRunWithTimeoutKillsASlowCommandWithoutARace runs many slow probes at
// once so that the deadline lands while the command is still starting; under
// -race the old version read cmd.Process while Start was writing it.
func TestRunWithTimeoutKillsASlowCommandWithoutARace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			_, err := RunWithTimeout(time.Millisecond, "/bin/sh", "-c", "sleep 5")
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("err = %v, want os.ErrDeadlineExceeded", err)
			}
			if took := time.Since(start); took > 2*time.Second {
				t.Errorf("took %s, want the call to return soon after the deadline", took)
			}
		}()
	}
	wg.Wait()
}
