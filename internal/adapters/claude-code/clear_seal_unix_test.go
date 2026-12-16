//go:build !windows

package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// A /clear's SessionStart may begin while the old session's SessionEnd is
// still busy (reading a long transcript, draining the spool). The seal the
// new session adopts from is written before any of that, so a SessionEnd
// stuck on its transcript has already sealed.
func TestSessionEndSealsBeforeItsSlowWork(t *testing.T) {
	goalHookEnv(t, true)
	t.Setenv("OPENBOX_FINOPS", "1")
	const sid = "sess-slow-end"
	if _, err := constraints.Update(goalScopeOf(t, sid), func(s *constraints.State) error {
		constraints.SetGoal(s, "Rework the login page")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A transcript nothing writes to: opening it blocks until a writer comes.
	fifo := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	tp, _ := json.Marshal(fifo)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runHookOut(t, "SessionEnd", `{"hook_event_name":"SessionEnd","session_id":"`+sid+`","cwd":"/tmp","reason":"clear","transcript_path":`+string(tp)+`}`)
	}()
	sealed := false
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if s, _ := constraints.Load(goalScopeOf(t, sid)); !s.SealedAt.IsZero() {
			sealed = true
			break
		}
	}
	// Release the transcript read, whatever happened.
	if w, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
		w.Close()
	}
	<-done
	if !sealed {
		t.Fatal("SessionEnd had not sealed the session while it was still reading the transcript")
	}
}
