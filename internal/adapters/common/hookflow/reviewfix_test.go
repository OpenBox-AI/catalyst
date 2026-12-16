package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"path/filepath"
	"strings"
	"testing"
)

// A panic inside the local gate denies the call as unavailable through the
// tool contract; it never unwinds into RunHook's recover, which exits with
// no output (an allow that also skips the core gate).
func TestReviewFix_LocalGatePanicFailsClosed(t *testing.T) {
	goalEnv(t, true)
	root, _ := seedLocalChecks(t, "sess-rf-panic")
	localGateFault = func() { panic("injected fault") }
	t.Cleanup(func() { localGateFault = nil })
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, "example-fe/src/x.ts"), "content": "x"})
	var out bytes.Buffer
	var handled bool
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("the panic escaped the local gate: %v", r)
			}
		}()
		handled = LocalGate(context.Background(), &out, log.New(io.Discard, "", 0), denyContract{}, testScope(t, "sess-rf-panic", root), root, "Write", in, "tu-p").Handled
	}()
	if !handled {
		t.Fatal("a panicking local gate did not deny")
	}
	var line map[string]string
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &line); err != nil || strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("stdout = %q (%v), want one JSON line", out.String(), err)
	}
	if line["decision"] != DecisionDeny || !strings.Contains(line["reason"], "the local check failed") {
		t.Fatalf("deny line = %v", line)
	}
}

// tornWriter accepts part of a write, then fails.
type tornWriter struct{ bytes.Buffer }

func (w *tornWriter) Write(p []byte) (int, error) {
	n, _ := w.Buffer.Write(p[:len(p)/2])
	return n, errors.New("broken pipe")
}

// A deny line only partly written still owns stdout: the core gate must not
// write a second document after a torn one.
func TestReviewFix_LocalDenyTornWriteOwnsStdout(t *testing.T) {
	var w tornWriter
	if !localDeny(&w, log.New(io.Discard, "", 0), denyContract{}, "sess-rf-torn", "denied", "constraint", nil) {
		t.Fatal("a torn deny line was reported as not written; the core gate would write a second document")
	}
}
